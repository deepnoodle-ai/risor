package risor

import (
	"context"
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/deepnoodle-ai/risor/go/v3/internal/check"
	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
	"github.com/deepnoodle-ai/risor/go/v3/internal/hooks"
	"github.com/deepnoodle-ai/risor/go/v3/internal/library"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/typetext"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// NoLimit turns off a step or allocation limit.
const NoLimit = eval.NoLimit

// ZeroLimit in Limits.Steps, Limits.Allocation or Limits.Merges sets a limit
// of zero, since a zero field keeps the default.
const ZeroLimit = -2

// DefaultCheckDeadline is the check deadline of an environment that gives
// none (05-types.md 20.8): a check of a program over host data takes
// milliseconds, and one that takes a second is better refused than waited
// for.
const DefaultCheckDeadline = time.Second

// Call is the call handle a host function receives: Context, Charge,
// Allocate and Remaining (spec/core/03-host.md 3.5.2). When Charge or
// Allocate returns an error, return it: the run then ends with the limit
// failure. Remaining gives the steps and units left, or NoLimit; Budget
// declares them as the limits of a nested run (3.2.5).
type Call = eval.Call

// ErrCallEnded is returned by Charge and Allocate of a call handle used after
// its function returned (03-host.md 3.5.2 item 6). Such a use charges nothing
// and changes no run; Context then gives a cancelled context.
var ErrCallEnded = eval.ErrCallEnded

// Native is the implementation of a host function. For a method of an
// opaque type, args[0] is the receiver. An error it returns fails the run
// with function-error; a panic fails it with function-panic.
type Native func(c *Call, args []any) (any, error)

// Opaque is implemented by a host value that is an opaque value of a
// declared opaque type. OpaqueType returns the type's name. Two opaque
// values are == when they are == in Go.
//
// TypeOf asks the name of the type's zero value (for a pointer receiver, a
// nil pointer), so OpaqueType must return a constant and must not read its
// receiver (F1 6.2).
type Opaque interface {
	OpaqueType() string
}

// Usage is what a run charged: steps and allocation units.
type Usage = eval.Usage

// Vars supplies the values of variables to a run. A run asks for each name
// at most once, and only for the names it reads.
type Vars = eval.Vars

// Map is a Vars backed by a Go map.
type Map map[string]any

// Var returns the value of a variable.
func (m Map) Var(name string) (any, bool) {
	v, ok := m[name]
	return v, ok
}

// Decl is one declaration of an environment.
type Decl interface{ apply(*Env) }

type declFunc func(*Env)

func (f declFunc) apply(e *Env) { f(e) }

// Version declares the specification version the environment wants. Only
// "3.0" is offered.
func Version(v string) Decl { return declFunc(func(e *Env) { e.version = v; e.versionSet = true }) }

// Var declares one variable with its type, in type text.
func Var(name, typeText string) Decl {
	return declFunc(func(e *Env) { e.addVar(name, typeText) })
}

// VarRecord declares one variable for each field of a record type written in
// type text, as a case file's env does: "{order: {total: float}, n: int}".
func VarRecord(recordType string) Decl {
	return declFunc(func(e *Env) { e.declare(recordType) })
}

// Function declares a host function. Name is "slug", or "geo.distance" in a
// namespace. Type is its signature in type text. Func makes one from a Go
// function (bind.go).
type Function struct {
	// Name is the function's name, optionally with one namespace prefix
	// ("geo.distance"). For a method of an OpaqueType or Method, Name is
	// ignored.
	Name string
	// Type is the function's signature in type text, such as
	// "(s: string, n?: int) => string !".
	Type string
	// Impl is the synchronous Go implementation called during a run.
	Impl Native
	// Doc documents the function (package F16, slice D3): hover gives it.
	// It is not in the environment's description.
	Doc string
	// bind is set by Func and Methods.
	bind *derivation
}

func (f Function) apply(e *Env) { e.addFunc(f) }

// OpaqueType declares an opaque type and its methods. Each method's Type is
// its signature in type text, without the receiver. Methods makes one from
// a Go type (bind.go).
type OpaqueType struct {
	// Name is the opaque type name: an upper-case letter followed by one or
	// more ASCII letters, digits or underscores.
	Name string
	// Methods maps each method name to its signature and implementation.
	Methods map[string]Function
	// Doc documents the type (package F16, slice D3): hover on its name
	// gives it.
	Doc string
	// bind is set by Methods.
	bind *opaqueBinding
}

func (o OpaqueType) apply(e *Env) { e.addOpaque(o) }

// Limits declares the limits of a run (03-host.md 3.6), the check deadline
// and the three counts of a check. A zero field keeps the default, or what a
// parent environment set: 1,000,000 steps, 1,000,000 units, no deadline,
// depth 200, a check deadline of 1 second, 256 links in a chain, 256
// variants in a union, 32 map merges. NoLimit turns the step or allocation
// limit or the check deadline off; ZeroLimit sets a limit of 0.
type Limits struct {
	// Steps is the step limit (0 keeps the default 1,000,000; NoLimit turns
	// it off; ZeroLimit sets 0).
	Steps int64
	// Allocation is the allocation-unit limit (0 keeps the default
	// 1,000,000; NoLimit turns it off; ZeroLimit sets 0).
	Allocation int64
	// Deadline is the wall-clock time a run may take, from its start (0 for
	// no deadline).
	Deadline time.Duration
	// Depth is the maximum call and value-walk depth, from 1 to 400 (0 keeps
	// the default 200).
	Depth int
	// CheckDeadline is the wall-clock time each check may take, from its
	// start (05-types.md 20.8): Check, Compile, Load, Complete and Hover.
	// Past it a check fails with one check-limit diagnostic, of phase check
	// and with no span; Complete and Hover give their empty result. It is
	// 1 second by default (DefaultCheckDeadline). 0 keeps the default or
	// the parent's; NoLimit turns it off; ZeroLimit sets 0, which fails
	// every check. A run does not read it. A host whose programs are large
	// sets a longer one or turns it off.
	CheckDeadline time.Duration
	// Chain is the most links of one chain (01-language.md 13.3), from 1 to
	// 256 (0 keeps the default 256 or the parent's). It cannot be raised
	// past 256. The check applies a lower limit: a chain past it fails the
	// check with one check-limit diagnostic, template chain, and nothing
	// else. The parse applies 256 alone, so NoCheck keeps 256.
	Chain int
	// Variants is the most variants of one union in a type the program
	// writes, and of the Unite of facts (package F5 2.6), from 1 to 256 (0
	// keeps the default 256 or the parent's). Past it the check reports
	// check-limit, template variants. Type text and schemas the host
	// declares are held to 256 whatever it is.
	Variants int
	// Merges is the most spreads and computed keys of one map literal
	// (05-types.md 20.9), from 0 to 32 (0 keeps the default 32 or the
	// parent's; ZeroLimit sets 0). Past it the check reports check-limit,
	// template merges.
	Merges int
}

func (l Limits) apply(e *Env) {
	if l.Steps < ZeroLimit || l.Steps > value.MaxWhole || l.Allocation < ZeroLimit || l.Allocation > value.MaxWhole || l.Deadline < 0 {
		e.errf(diag.CodeBadLimit, "a limit must be a whole number of 0 or more")
		return
	}
	switch l.Steps {
	case 0:
	case ZeroLimit:
		e.limits.Steps = 0
	default:
		e.limits.Steps = l.Steps
	}
	switch l.Allocation {
	case 0:
	case ZeroLimit:
		e.limits.Alloc = 0
	default:
		e.limits.Alloc = l.Allocation
	}
	if l.Deadline != 0 {
		e.limits.Timeout = l.Deadline
	}
	if l.Depth != 0 {
		if l.Depth < 1 || l.Depth > diag.MaxDepth {
			e.errf(diag.CodeBadLimit, fmt.Sprintf("the depth limit must be from 1 to %d", diag.MaxDepth))
		}
		e.limits.Depth = l.Depth
	}
	if l.Chain != 0 {
		if l.Chain < 1 || l.Chain > syntax.MaxLinks {
			e.errf(diag.CodeBadLimit, fmt.Sprintf("the chain length must be from 1 to %d", syntax.MaxLinks))
		} else {
			e.caps.chain = l.Chain
		}
	}
	if l.Variants != 0 {
		if l.Variants < 1 || l.Variants > types.MaxVariants {
			e.errf(diag.CodeBadLimit, fmt.Sprintf("the union variant limit must be from 1 to %d", types.MaxVariants))
		} else {
			e.caps.variants = l.Variants
		}
	}
	switch m := l.Merges; {
	case m == 0:
	case m == ZeroLimit:
		e.caps.merges = 0
	case m < 0 || m > check.MaxMerges:
		e.errf(diag.CodeBadLimit, fmt.Sprintf("the map merge limit must be from 0 to %d", check.MaxMerges))
	default:
		e.caps.merges = m
	}
	switch d := l.CheckDeadline; {
	case d == 0:
	case d == NoLimit:
		e.checkTimed, e.checkDeadline = false, 0
	case d == ZeroLimit:
		e.checkTimed, e.checkDeadline = true, 0
	case d < 0:
		e.errf(diag.CodeBadLimit, "the check deadline must be 0 or more")
	default:
		e.checkTimed, e.checkDeadline = true, d
	}
}

// Budget declares the step and allocation limits in the form that
// Call.Remaining gives them: a count of 0 or more, or NoLimit to turn the
// limit off. Unlike a field of Limits, 0 is a limit of zero, not the
// default. The depth and the deadline are kept. A host that runs a nested
// program from a host function compiles it in env.With(risor.Budget(
// c.Remaining())), so the nested run cannot pass what the caller has left
// (03-host.md 3.2.5).
func Budget(steps, units int64) Decl {
	return declFunc(func(e *Env) {
		if (steps < 0 && steps != NoLimit) || (units < 0 && units != NoLimit) {
			e.errf(diag.CodeBadLimit, "a limit must be a whole number of 0 or more")
			return
		}
		l := Limits{Steps: steps, Allocation: units}
		if steps == 0 {
			l.Steps = ZeroLimit
		}
		if units == 0 {
			l.Allocation = ZeroLimit
		}
		l.apply(e)
	})
}

// Without removes library entries from the environment (03-host.md 3.3.1): a function by its name, as len, and a method by its
// receiver's kind word, a dot and its name, as string.repeat, list.map or
// map.keys. A name that names no entry is the declare error bad-name.
// Removing an entry twice is no error, and a child cannot bring back what
// its parent removed.
func Without(names ...string) Decl {
	return declFunc(func(e *Env) {
		for _, n := range names {
			if !library.IsEntryName(n) {
				e.errf(diag.CodeBadName, fmt.Sprintf("%q names no library entry", n))
				continue
			}
			e.removed[n] = true
		}
	})
}

// Reject sets the whole set of rejected check classes, replacing the default
// ("constant-condition") or the parent's set. Pass no arguments to reject
// none. Valid classes are constant-condition, dynamic, index, divide, value
// and host; any other name is the declare error bad-class.
func Reject(classes ...string) Decl {
	return declFunc(func(e *Env) {
		for _, c := range classes {
			if !checkClasses[c] {
				e.errf(diag.CodeBadClass, fmt.Sprintf("%q is not a check class", c))
			}
		}
		e.reject = append(make([]string, 0, len(classes)), classes...)
	})
}

var checkClasses = map[string]bool{"constant-condition": true, "dynamic": true, "index": true,
	"divide": true, "value": true, "host": true}

type varDecl struct {
	name string
	typ  *typetext.Type
	ty   *types.Type // a type given whole: by schema or by TypeOf (F1)
	// rt is the Go type behind a variable declared from TypeOf, for the
	// typed layer (package F11).
	rt reflect.Type
}

type funcDecl struct {
	name, ns string
	sig      *typetext.Sig
	impl     Native
	doc      string // F16 11.6
}

type opaqueDecl struct {
	name    string
	methods map[string]*funcDecl
	doc     string // F16 11.6
}

// Env is an environment: the declarations a program is compiled and run
// against. It does not change after NewEnv, and may be shared.
type Env struct {
	version    string
	versionSet bool
	vars       map[string]*varDecl
	funcs      map[string]*funcDecl
	opaque     map[string]*opaqueDecl
	// named holds the named types (package F4 3), in the order declared.
	named []*namedDecl
	// groups holds the opt-in groups that are on (package F6 2.1).
	groups  map[string]bool
	removed map[string]bool
	reject  []string
	limits  eval.Limits
	// checkDeadline is the check deadline (05-types.md 20.8), set when
	// checkTimed is: DefaultCheckDeadline unless the host gave another or
	// turned it off.
	checkDeadline time.Duration
	checkTimed    bool
	// caps are the chain length, union variant and map merge limits a check
	// applies (03-host.md 3.6.1).
	caps caps
	// untyped turns the typed layer off (package F11).
	untyped bool
	// parent is the environment a child was made from; scopeKeys holds
	// whether the child declared an opaque type or a named type.
	parent *Env
	// cache holds what every compile of this environment reads, made once.
	cache *envCache
	// facts are the host facts (package F14); ownFacts those declared while
	// the environment is built.
	facts, ownFacts []hostFact
	envTypes        // the declarations as types, for the checker (check.go)

	// while building
	own  map[string]bool
	errs []Diagnostic
}

// NewEnv builds an environment. A declaration error is an *Error of phase
// declare.
func NewEnv(decls ...Decl) (*Env, error) {
	e := &Env{
		version: "3.0", vars: map[string]*varDecl{}, funcs: map[string]*funcDecl{},
		opaque: map[string]*opaqueDecl{}, removed: map[string]bool{}, limits: eval.DefaultLimits,
		checkDeadline: DefaultCheckDeadline, checkTimed: true, caps: defaultCaps,
	}
	return e.build(decls)
}

// caps are the three counts of 05-types.md 20.9 an environment sets.
type caps struct{ chain, variants, merges int }

// defaultCaps are the defaults, which are also the most.
var defaultCaps = caps{chain: syntax.MaxLinks, variants: types.MaxVariants, merges: check.MaxMerges}

// checkCaps are the limits of variants and merges for the type rules, or
// nil at the defaults.
func (c caps) checkCaps() *check.Caps {
	if c.variants == defaultCaps.variants && c.merges == defaultCaps.merges {
		return nil
	}
	return &check.Caps{Variants: c.variants, Merges: c.merges}
}

// With returns a child environment: its declarations replace the parent's
// of the same name (03-host.md 3.3.2). The child shares its parent's
// declarations and the types made of them, so its cost is about that of
// what it adds; declare its variables with VarType to parse nothing. The
// parent does not change.
func (e *Env) With(decls ...Decl) (*Env, error) {
	c := &Env{version: e.version, versionSet: e.versionSet, reject: e.reject, limits: e.limits, untyped: e.untyped, parent: e,
		checkDeadline: e.checkDeadline, checkTimed: e.checkTimed, caps: e.caps,
		facts: e.facts,
		vars:  map[string]*varDecl{}, funcs: map[string]*funcDecl{}, opaque: map[string]*opaqueDecl{},
		removed: map[string]bool{}}
	for k, v := range e.vars {
		c.vars[k] = v
	}
	for k, v := range e.funcs {
		c.funcs[k] = v
	}
	c.named = append([]*namedDecl(nil), e.named...)
	for g := range e.groups {
		if c.groups == nil {
			c.groups = map[string]bool{}
		}
		c.groups[g] = true
	}
	for k, v := range e.opaque {
		c.opaque[k] = v
	}
	for k, v := range e.removed {
		c.removed[k] = v
	}
	return c.build(decls)
}

func (e *Env) build(decls []Decl) (*Env, error) {
	e.own = map[string]bool{}
	for _, d := range decls {
		d.apply(e)
	}
	if e.version != "3.0" {
		e.errf(diag.CodeUnsupportedVersion, fmt.Sprintf("version %q is not offered", e.version))
	}
	e.replaceInherited()
	e.buildFacts()
	e.checkClashes()
	e.namedEnv()
	e.typeEnv()
	e.own = nil
	e.cache = &envCache{}
	// A child with its parent's removed entries and groups shares the
	// parent's table of library names.
	if p := e.parent; p != nil && len(p.removed) == len(e.removed) && len(p.groups) == len(e.groups) {
		e.cache.libFrom = p.cached()
	}
	e.parent = nil
	if len(e.errs) > 0 {
		errs := e.errs
		e.errs = nil
		return nil, &Error{Diagnostics: errs}
	}
	return e, nil
}

// replaceInherited applies 03-host.md 3.3.2 item 1: a
// declaration of this environment replaces an inherited declaration of the
// same name in the same space of names. A variable and a function replace
// each other; an opaque type, whose name is in the other space (3.3.4 item
// 1), replaces only an opaque type, which a later declaration of it does
// already. The clash rules then see the whole environment as it stands.
func (e *Env) replaceInherited() {
	for key := range e.own {
		kind, n, _ := strings.Cut(key, ":")
		switch kind {
		case "v":
			if !e.own["f:"+n] {
				delete(e.funcs, n)
			}
		case "f":
			if !e.own["v:"+n] {
				delete(e.vars, n)
			}
		}
	}
}

func (e *Env) errf(code, msg string) {
	e.errs = append(e.errs, Diagnostic{Phase: PhaseDeclare, Code: code, Message: msg})
}

var reservedNamespaces = map[string]bool{"json": true, "time": true, "math": true, "base64": true, "regexp": true}

var opaqueNameRe = regexp.MustCompile(`^[A-Z][A-Za-z0-9_]+$`)

func (e *Env) checkName(n, what string) bool {
	if !syntax.IsName(n) {
		e.errf(diag.CodeBadName, fmt.Sprintf("%q is not a name for a %s", n, what))
		return false
	}
	return true
}

func (e *Env) addVar(name, text string) {
	t, err := typetext.ParseType(text)
	if err != nil {
		e.errf(diag.CodeBadType, fmt.Sprintf("variable %s: %v", name, err))
		return
	}
	e.putVar(name, t)
}

func (e *Env) putVar(name string, t *typetext.Type) {
	if !e.checkName(name, "variable") {
		return
	}
	if e.own["v:"+name] {
		e.errf(diag.CodeNameClash, fmt.Sprintf("variable %s is declared twice", name))
		return
	}
	e.own["v:"+name] = true
	e.vars[name] = &varDecl{name: name, typ: t}
}

func (e *Env) declare(text string) {
	t, err := typetext.ParseType(text)
	if err != nil {
		e.errf(diag.CodeBadType, fmt.Sprintf("env: %v", err))
		return
	}
	rec, ok := t.RecordFields()
	if !ok {
		e.errf(diag.CodeBadType, "env is not one record type")
		return
	}
	if rec.HasRest {
		e.errf(diag.CodeBadType, "the record of env has no rest")
		return
	}
	for _, f := range rec.Fields {
		if f.Optional {
			e.errf(diag.CodeBadType, "the record of env has no optional field")
			return
		}
	}
	for _, f := range rec.Fields {
		e.putVar(f.Key, f.Type)
	}
}

func (e *Env) parseFuncName(full string) (ns, name string, ok bool) {
	parts := strings.Split(full, ".")
	if len(parts) > 2 {
		e.errf(diag.CodeBadName, fmt.Sprintf("%q has more than one namespace", full))
		return "", "", false
	}
	for _, p := range parts {
		if !e.checkName(p, "function") {
			return "", "", false
		}
	}
	if len(parts) == 2 {
		if reservedNamespaces[parts[0]] {
			e.errf(diag.CodeReservedNamespace, fmt.Sprintf("namespace %s is reserved for the library", parts[0]))
			return "", "", false
		}
		return parts[0], parts[1], true
	}
	return "", parts[0], true
}

func (e *Env) parseSig(what, text string) (*typetext.Sig, bool) {
	sig, err := typetext.ParseSig(text)
	if err != nil {
		e.errf(diag.CodeBadSignature, fmt.Sprintf("%s: %v", what, err))
		return nil, false
	}
	optional := false
	for i, p := range sig.Params {
		if p.Fn != nil {
			e.errf(diag.CodeBadSignature, fmt.Sprintf("%s: a host function takes no function", what))
			return nil, false
		}
		// 05-types.md 3.6: optional parameters follow required ones; a rest
		// parameter is last and its type is a list.
		switch {
		case p.Rest:
			isList := len(p.Type.Alts) == 1 && p.Type.Alts[0].Lists > 0
			if i != len(sig.Params)-1 || p.Optional || !isList {
				e.errf(diag.CodeBadSignature, fmt.Sprintf("%s: a rest parameter is last and is a list", what))
				return nil, false
			}
		case p.Optional:
			optional = true
		case optional:
			e.errf(diag.CodeBadSignature, fmt.Sprintf("%s: an optional parameter comes before a required one", what))
			return nil, false
		}
	}
	return sig, true
}

func (e *Env) addFunc(f Function) {
	if !e.bound(f.Name, f) {
		return
	}
	ns, name, ok := e.parseFuncName(f.Name)
	if !ok {
		return
	}
	sig, ok := e.parseSig(f.Name, f.Type)
	if !ok {
		return
	}
	if e.own["f:"+f.Name] {
		e.errf(diag.CodeNameClash, fmt.Sprintf("function %s is declared twice", f.Name))
		return
	}
	e.own["f:"+f.Name] = true
	e.funcs[f.Name] = &funcDecl{name: name, ns: ns, sig: sig, impl: f.Impl, doc: f.Doc}
}

func (e *Env) addOpaque(o OpaqueType) {
	if !opaqueNameRe.MatchString(o.Name) {
		e.errf(diag.CodeBadName, fmt.Sprintf("%q is not an opaque type name", o.Name))
		return
	}
	if e.own["o:"+o.Name] {
		e.errf(diag.CodeNameClash, fmt.Sprintf("opaque type %s is declared twice", o.Name))
		return
	}
	e.own["o:"+o.Name] = true
	if o.bind != nil {
		for _, x := range o.bind.errs {
			e.errf(x.code, x.msg)
		}
	}
	od := &opaqueDecl{name: o.Name, methods: map[string]*funcDecl{}, doc: o.Doc}
	for m, f := range o.Methods {
		if !e.bound(o.Name+"."+m, f) {
			continue
		}
		sig, ok := e.parseSig(o.Name+"."+m, f.Type)
		if !ok {
			continue
		}
		od.methods[m] = &funcDecl{name: m, sig: sig, impl: f.Impl, doc: f.Doc}
	}
	e.opaque[o.Name] = od
}

// Method declares a method of an opaque type declared in the same
// environment, as a case file's methods field does.
func Method(typeName, method string, f Function) Decl {
	return declFunc(func(e *Env) {
		od, ok := e.opaque[typeName]
		if !ok {
			e.errf(diag.CodeBadSignature, fmt.Sprintf("%s.%s: %s is not a declared opaque type", typeName, method, typeName))
			return
		}
		if !e.bound(typeName+"."+method, f) {
			return
		}
		sig, ok := e.parseSig(typeName+"."+method, f.Type)
		if !ok {
			return
		}
		cp := &opaqueDecl{name: od.name, methods: map[string]*funcDecl{}, doc: od.doc}
		for k, v := range od.methods {
			cp.methods[k] = v
		}
		cp.methods[method] = &funcDecl{name: method, sig: sig, impl: f.Impl, doc: f.Doc}
		e.opaque[typeName] = cp
	})
}

// checkClashes applies the clashes of 03-host.md 3.3.4 between kinds.
func (e *Env) checkClashes() {
	namespaces := map[string]bool{}
	for _, f := range e.funcs {
		if f.ns != "" {
			namespaces[f.ns] = true
		}
	}
	names := make([]string, 0, len(e.funcs))
	for n := range e.funcs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		f := e.funcs[n]
		if f.ns != "" {
			continue
		}
		if _, ok := e.vars[n]; ok {
			e.errf(diag.CodeNameClash, fmt.Sprintf("%s is a variable and a function", n))
		}
		if _, ok := library.Functions[n]; ok && !e.removed[n] {
			e.errf(diag.CodeNameClash, fmt.Sprintf("function %s has the name of a library function", n))
		}
		if namespaces[n] {
			e.errf(diag.CodeNameClash, fmt.Sprintf("%s is a function and a namespace", n))
		}
	}
	for g := range e.groups { // F6 2.2
		if _, ok := e.vars[g]; ok {
			e.errf(diag.CodeNameClash, fmt.Sprintf("variable %s has the name of a group that is on", g))
		}
		if f, ok := e.funcs[g]; ok && f.ns == "" {
			e.errf(diag.CodeNameClash, fmt.Sprintf("function %s has the name of a group that is on", g))
		}
	}
	for ns := range namespaces {
		if _, ok := e.vars[ns]; ok {
			e.errf(diag.CodeNameClash, fmt.Sprintf("variable %s has the name of a namespace", ns))
		}
	}
}

// Compile checks a parsed program against the environment and compiles it
// (03-host.md 3.2.1): the static rules (05-types.md 22) and the type rules,
// with the expected result of the options, then the program. With NoCheck it
// applies the static rules alone. A diagnostic of either fails the compile
// with an *Error of phase check; an error of the options or of the
// environment's declarations, of phase declare (a function with no
// implementation is no-implementation). The returned program may be run by
// many goroutines at once; its CheckResult gives the check's result.
//
// A program compiled in a child environment keeps nothing of the child but
// what it read: it runs against any variables (Vars) that hold the values it
// reads, so a host may compile many programs in short-lived children and run
// them later.
func (e *Env) Compile(x *Expr, opts ...CheckOption) (*Program, error) {
	return e.compile(context.Background(), x, opts, nil)
}

// CompileContext is Compile with a cancellation signal for its check
// (05-types.md 20.8): when ctx is done before the check ends, the compile
// fails with check-limit, of phase check and with no span, the only
// diagnostic. The check deadline of Limits applies to Compile and
// CompileContext alike. The program does not keep ctx: Run takes its own.
func (e *Env) CompileContext(ctx context.Context, x *Expr, opts ...CheckOption) (*Program, error) {
	return e.compile(ctx, x, opts, nil)
}

// compile compiles x. entry, when not nil, adjusts the run's configuration
// for a REPL entry.
func (e *Env) compile(ctx context.Context, x *Expr, opts []CheckOption, entry func(*eval.Config)) (*Program, error) {
	c := e.cached()
	if len(c.missing) > 0 {
		return nil, &Error{Diagnostics: c.missing}
	}
	cfg := new(eval.Config)
	*cfg = c.cfg
	names, varNames := c.names, c.varNames
	res, cr, err := e.analyze(ctx, x, names, varNames, opts)
	if err != nil {
		return nil, err
	}
	if cr != nil && !e.untyped { // F11: only a checked program
		cfg.GoTypes = c.goTypes
	}
	if entry != nil {
		entry(cfg)
	}
	p, err := eval.Compile(x.tree, x.file, res, cfg)
	if err != nil {
		return nil, &Error{Diagnostics: []Diagnostic{{Phase: PhaseRun, Code: "internal-error", Message: err.Error()}}}
	}
	entries, entryMap := buildEntries(x.tree, res, cr)
	prog := &Program{p: p, dynamic: dynamicSpans(x, cr), host: hostSpans(x, cr), val: valueSpans(x, cr),
		entries: entries, entryMap: entryMap}
	if cr != nil {
		// The program keeps only what its check result is made from, not
		// the check's sets of spans, which the maps above hold already.
		kept := &check.Result{Type: cr.Type, Sites: cr.Sites, EntryTypes: cr.EntryTypes}
		prog.result = sync.OnceValue(func() *CheckResult { return checkResult(x, res, kept) })
	}
	return prog, nil
}

// Program is a compiled program. It does not change, and several goroutines
// may run it at once.
type Program struct {
	p *eval.Program
	// result gives the check's result; nil for a program compiled with
	// NoCheck. It is made on first use.
	result func() *CheckResult
	// dynamic is set for a checked program: the spans at a dynamic site.
	dynamic map[[4]int]bool
	// host is set for a checked program: the calls with a host site.
	host map[[4]int]bool
	// val is set for a checked program: the nodes with a value site.
	val map[[4]int]bool
	// entries and entryMap are the program's exported entry points (F16 12.6).
	entries  []Entry
	entryMap map[string]*entryMeta
}

// CheckResult gives the result of the check the compile made, as Check
// gives it: the result type, the residual sites and the exported entry
// points. It is nil for a program compiled with NoCheck.
func (p *Program) CheckResult() *CheckResult {
	if p.result == nil {
		return nil
	}
	return p.result()
}

// Run runs the program with the values of its variables. vars may be nil
// when the program reads none. The variables need only hold the names the
// program reads, whatever environment, parent or child, it was compiled
// in; a value must have the type its declaration gave (03-host.md 3.4.1).
func (p *Program) Run(ctx context.Context, vars Vars) (any, error) {
	v, _, err := p.Measure(ctx, vars)
	return v, err
}

// Measure runs the program and also returns its usage, for a run that fails
// as for one that succeeds. On a program with no result expression (F16
// 12.4), it fails with the declare error no-result and charges nothing.
func (p *Program) Measure(ctx context.Context, vars Vars) (any, Usage, error) {
	if !p.p.HasResult() {
		return nil, Usage{}, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeNoResult,
			Message: "the program has no result expression"}}}
	}
	if vars == nil {
		vars = Map(nil)
	}
	v, u, d := p.p.Run(ctx, vars)
	if d != nil {
		return nil, u, p.fail(d)
	}
	return value.Unwrap(v), u, nil
}

// fail is the error of a run diagnostic, with its checked class.
func (p *Program) fail(d *Diagnostic) error {
	if p.dynamic != nil {
		checkedClass(d, p.dynamic, p.host, p.val)
	}
	return &Error{Diagnostics: []Diagnostic{*d}}
}

func init() {
	hooks.RunEntry = runEntry
	hooks.Tree = func(x any) *syntax.Program { return x.(*Expr).tree }
}

// runEntry checks, compiles and runs x as an entry of a REPL session that
// holds held (package F12 5 item 6), for internal/replrun through
// internal/hooks. The first len(held) const lines of x must be the held
// lines, unchanged: they take the values held keeps, and are not run, so the
// usage is the entry's own.
// On success it gives the value and the values of all of x's const lines,
// to hold for the next entry.
func runEntry(ctx context.Context, env, expr any, vars eval.Vars, held [][]any) (any, [][]any, error) {
	e, x := env.(*Env), expr.(*Expr)
	p, err := e.compile(ctx, x, nil, func(cfg *eval.Config) {
		cfg.Entry, cfg.Held = true, held
	})
	if err != nil {
		return nil, nil, err
	}
	if vars == nil {
		vars = Map(nil)
	}
	v, _, next, d := p.p.RunEntry(ctx, vars)
	if d != nil {
		return nil, nil, p.fail(d)
	}
	return value.Unwrap(v), next, nil
}

// TypedLayer turns the typed layer on or off (package F11). It is on by
// default: when a program is checked, a field read on a variable declared
// from a Go type with TypeOf, and on the structs of its lists, reads the
// field by an index path planned at compile time. It changes no result,
// only speed; a value that does not have the declared Go type takes the
// general path.
func TypedLayer(on bool) Decl { return declFunc(func(e *Env) { e.untyped = !on }) }
