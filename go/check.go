package risor

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/deepnoodle-ai/risor/go/v3/internal/check"
	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/messages"
	"github.com/deepnoodle-ai/risor/go/v3/internal/static"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/typetext"
)

// CheckOption is an option of Check and Compile: the expected result
// (03-host.md 3.2.3), or NoCheck.
type CheckOption interface{ checkOption() }

type expectOption struct {
	text      string
	condition bool
}

func (expectOption) checkOption() {}

type noCheck struct{}

func (noCheck) checkOption() {}

// Expect states the expected type of the result, in type text. The result
// must fit it through its form (05-types.md 15).
func Expect(typeText string) CheckOption { return expectOption{text: typeText} }

// ExpectSchema gives the expected result by a JSON Schema (package F10
// 2.1): its type is the schema's mapping with the options given. Only
// Closed is accepted; AbsentIsNull and DefaultsApplied, and any error of
// the schema, are the declare error bad-type. A compile without a check
// still maps the schema.
func ExpectSchema(schema any, opts ...SchemaOption) CheckOption {
	return expectSchemaOption{schema: schema, opts: opts}
}

// ExpectType gives the expected result as a type: from TypeOf,
// TypeFromSchema or Env.ParseType.
func ExpectType(t Type) CheckOption { return expectTypeOption{t: t} }

// ExpectEntry states the expected result type of the named entry point, in
// type text (package F16 slice D2, 12.3).
func ExpectEntry(name, typeText string) CheckOption {
	return expectEntryOption{name: name, text: typeText}
}

// ExpectEntryType states the expected result type of the named entry point
// as a Type (F16 12.3).
func ExpectEntryType(name string, t Type) CheckOption {
	return expectEntryTypeOption{name: name, t: t}
}

// ExpectEntrySchema states the expected result type of the named entry
// point by JSON Schema, with the options of F10 2.1 (F16 12.3).
func ExpectEntrySchema(name string, schema any, opts ...SchemaOption) CheckOption {
	return expectEntrySchemaOption{name: name, schema: schema, opts: opts}
}

type expectSchemaOption struct {
	schema any
	opts   []SchemaOption
}

func (expectSchemaOption) checkOption() {}

type expectTypeOption struct{ t Type }

func (expectTypeOption) checkOption() {}

type expectEntryOption struct{ name, text string }

func (expectEntryOption) checkOption() {}

type expectEntryTypeOption struct {
	name string
	t    Type
}

func (expectEntryTypeOption) checkOption() {}

type expectEntrySchemaOption struct {
	name   string
	schema any
	opts   []SchemaOption
}

func (expectEntrySchemaOption) checkOption() {}

// resultSchemaType maps a schema given as the expected result (F10 2.1).
func resultSchemaType(schema any, opts []SchemaOption) (*types.Type, error) {
	for _, o := range opts {
		if o == AbsentIsNull || o == DefaultsApplied {
			return nil, fmt.Errorf("the option %s does not apply to an expected result", string(o))
		}
	}
	return mapSchema(schema, opts, "")
}

// Condition states that the result will be tested by truthiness (15.3).
var Condition CheckOption = expectOption{condition: true}

// NoCheck compiles without the type rules: the static rules still apply
// (03-host.md 3.2.1 item 4), and a run failure has the class of a program
// compiled without a check (3.7.6).
var NoCheck CheckOption = noCheck{}

// Site is a place where a checked program can still fail on a value
// (05-types.md 18.3).
type Site struct {
	// Class is the check class of the site: dynamic, index, divide, value or host.
	Class string
	// Span is the source span of the operation that may fail.
	Span Span
}

// CheckResult is what a check gives for a program that checks.
type CheckResult struct {
	// Type is the result type, the checker's own. Its String method prints
	// it by 05-types.md 3.9. For a program with no result expression (F16
	// 12.3), it is never.
	Type Type
	// Sites are the places where the program can still fail on a value.
	Sites []Site
	// Entries are the program's exported entry points, in text order
	// (package F16 slice D2, 12.6).
	Entries []Entry
}

// typeEnv converts the type text of the environment's declarations into
// types (05-types.md 19), reporting the errors that need the checker
// (19.5, second table).
func (e *Env) typeEnv() {
	// A child keeps the parent's types of every inherited declaration, also
	// when it declares a named type of a name they use (F4 3.4 item 1): the
	// child's named type applies in the child only. Only the child's own
	// declarations are resolved against its names.
	p := e.parent
	if p != nil && !e.scopeChanged() {
		e.opaqueSet = p.opaqueSet
	} else {
		opaque := make(map[string]bool, len(e.opaque))
		for n := range e.opaque {
			opaque[n] = true
		}
		e.opaqueSet = opaque
	}
	opaque := e.opaqueSet
	sc := e.scope()
	e.varTypes = make(map[string]*types.Type, len(e.vars))
	names := make([]string, 0, 8)
	for n, d := range e.vars {
		if p != nil && p.vars[n] == d {
			if t, ok := p.varTypes[n]; ok {
				e.varTypes[n] = t
				continue
			}
		}
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if t := e.vars[n].ty; t != nil {
			if name, ok := undeclaredOpaque(t, opaque); !ok {
				e.errf(diag.CodeBadType, fmt.Sprintf("variable %s: %s is not a declared opaque type", n, name))
				continue
			}
			e.varTypes[n] = t
			continue
		}
		t, err := types.FromTextIn(e.vars[n].typ, sc, false)
		if err != nil {
			e.errf(diag.CodeBadType, fmt.Sprintf("variable %s: %v", n, err))
			continue
		}
		e.varTypes[n] = t
	}
	e.hostSigs = map[string]*types.Sig{}
	fnames := make([]string, 0, len(e.funcs))
	for n := range e.funcs {
		fnames = append(fnames, n)
	}
	sort.Strings(fnames)
	for _, n := range fnames {
		if p != nil && p.funcs[n] == e.funcs[n] {
			if s, ok := p.hostSigs[n]; ok {
				e.hostSigs[n] = s
				continue
			}
		}
		s, err := types.FromHostSigIn(nil, e.funcs[n].sig, sc)
		if err != nil {
			e.errf(diag.CodeBadSignature, fmt.Sprintf("function %s: %v", n, err))
			continue
		}
		e.hostSigs[n] = s
	}
	e.methodSigs = map[string]map[string]*types.Sig{}
	opNames := make([]string, 0, len(e.opaque))
	for tn := range e.opaque {
		opNames = append(opNames, tn)
	}
	sort.Strings(opNames)
	for _, tn := range opNames {
		o := e.opaque[tn]
		if p != nil && p.opaque[tn] == o {
			if ms, ok := p.methodSigs[tn]; ok {
				e.methodSigs[tn] = ms
				continue
			}
		}
		ms := map[string]*types.Sig{}
		var po *opaqueDecl
		var pms map[string]*types.Sig
		if p != nil {
			po = p.opaque[tn]
			pms = p.methodSigs[tn]
		}
		mnames := make([]string, 0, len(o.methods))
		for m := range o.methods {
			mnames = append(mnames, m)
		}
		sort.Strings(mnames)
		for _, m := range mnames {
			f := o.methods[m]
			if po != nil && po.methods[m] == f {
				if s, ok := pms[m]; ok {
					ms[m] = s
					continue
				}
			}
			s, err := types.FromHostSigIn(&typetext.Alt{Prim: &typetext.Prim{Kind: typetext.PrimName, Text: tn}}, f.sig, sc)
			if err != nil {
				e.errf(diag.CodeBadSignature, fmt.Sprintf("method %s.%s: %v", tn, m, err))
				continue
			}
			ms[m] = s
		}
		e.methodSigs[tn] = ms
	}
	e.recNames()
}

// recNames collects the recursive types the environment's declarations
// reach: those of its named types, variables and signatures (F17 12.4).
// Two that are not one type may not share a name, and none may take the
// name of an opaque type or of a named type that is not it: name-clash. The description lists
// each in types.
func (e *Env) recNames() {
	var ts []*types.Type
	for _, n := range sortedTypeKeys(e.namedTypes) {
		ts = append(ts, e.namedTypes[n])
	}
	for _, n := range sortedTypeKeys(e.varTypes) {
		ts = append(ts, e.varTypes[n])
	}
	sigTypes := func(s *types.Sig) {
		for _, p := range s.Params {
			ts = append(ts, p.Type)
		}
		ts = append(ts, s.Result)
	}
	for _, n := range sortedSigKeys(e.hostSigs) {
		sigTypes(e.hostSigs[n])
	}
	for _, tn := range sortedSigMapKeys(e.methodSigs) {
		for _, m := range sortedSigKeys(e.methodSigs[tn]) {
			sigTypes(e.methodSigs[tn][m])
		}
	}
	e.recTypes = nil
	// F17 12.4: a name whose recursive types, and named type, are not all
	// one type is name-clash, once for the name, however many types bear
	// it. An Equal past the bound of pairs counts as not equal.
	byName := map[string]*types.Named{}
	clashed := map[string]bool{}
	for _, n := range types.RecNames(ts...) {
		if m, ok := byName[n.Name]; ok {
			if !clashed[n.Name] && !types.SameDef(m, n) {
				clashed[n.Name] = true
				e.errf(diag.CodeNameClash, fmt.Sprintf("two recursive types are named %s", n.Name))
			}
			continue
		}
		byName[n.Name] = n
		if _, ok := e.opaque[n.Name]; ok {
			// As a named type with an opaque type's name is (F4 3.2; R315).
			clashed[n.Name] = true
			e.errf(diag.CodeNameClash, fmt.Sprintf("the recursive type %s has the name of an opaque type", n.Name))
			continue
		}
		if t, ok := e.namedTypes[n.Name]; ok {
			// Only the named type that is this recursive type may bear its
			// name: one whose type is another name, even of the same
			// structure, is not (R315).
			if r, ok := t.RefOnly(); !ok || r.Name != n.Name || !types.SameDef(r, n) {
				clashed[n.Name] = true
				e.errf(diag.CodeNameClash, fmt.Sprintf("the recursive type %s and the named type %s are not one type", n.Name, n.Name))
				continue
			}
		}
		e.recTypes = append(e.recTypes, n)
	}
}

func sortedSigKeys(m map[string]*types.Sig) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sortedSigMapKeys(m map[string]map[string]*types.Sig) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// expected reads the expected result of the options.
func (e *Env) expected(opts []CheckOption) (check.Expect, bool, error) {
	exp := check.Expect{}
	checked := true
	for _, o := range opts {
		switch o := o.(type) {
		case noCheck:
			checked = false
		case expectOption:
			if o.condition {
				exp.Kind = check.ExpectCondition
				exp.Type = nil
				continue
			}
			tt, err := typetext.ParseType(o.text)
			var t *types.Type
			if err == nil {
				t, err = types.FromTextIn(tt, e.scope(), false)
			}
			if err != nil {
				return exp, checked, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadType,
					Message: "the expected result: " + err.Error()}}}
			}
			exp.Kind = check.ExpectType
			exp.Type = t
		case expectSchemaOption:
			t, err := resultSchemaType(o.schema, o.opts)
			if err != nil {
				return exp, checked, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadType,
					Message: "the expected result: " + err.Error()}}}
			}
			exp.Kind = check.ExpectType
			exp.Type = t
		case expectTypeOption:
			if p := o.t.problem(); p != "" {
				return exp, checked, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadType,
					Message: "the expected result: " + p}}}
			}
			exp.Kind = check.ExpectType
			exp.Type = o.t.t
		case expectEntryOption:
			tt, err := typetext.ParseType(o.text)
			var t *types.Type
			if err == nil {
				t, err = types.FromTextIn(tt, e.scope(), false)
			}
			if err != nil {
				return exp, checked, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadType,
					Message: fmt.Sprintf("the expected result of entry point %s: %v", o.name, err)}}}
			}
			if exp.Entries == nil {
				exp.Entries = map[string]*types.Type{}
			}
			exp.Entries[o.name] = t
		case expectEntrySchemaOption:
			t, err := resultSchemaType(o.schema, o.opts)
			if err != nil {
				return exp, checked, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadType,
					Message: fmt.Sprintf("the expected result of entry point %s: %v", o.name, err)}}}
			}
			if exp.Entries == nil {
				exp.Entries = map[string]*types.Type{}
			}
			exp.Entries[o.name] = t
		case expectEntryTypeOption:
			if p := o.t.problem(); p != "" {
				return exp, checked, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadType,
					Message: fmt.Sprintf("the expected result of entry point %s: %s", o.name, p)}}}
			}
			if exp.Entries == nil {
				exp.Entries = map[string]*types.Type{}
			}
			exp.Entries[o.name] = o.t.t
		}
	}
	return exp, checked, nil
}

func (e *Env) checkEnv(names *static.Names, varNames []string) *check.Env {
	ce := &check.Env{Hosts: e.hostSigs, Methods: e.methodSigs, Reject: map[string]bool{}, Removed: e.removed, Library: names.Library,
		Facts: e.factIndexes(varNames)}
	for _, n := range varNames {
		ce.VarTypes = append(ce.VarTypes, e.varTypes[n])
	}
	rej := e.reject
	if rej == nil {
		rej = []string{"constant-condition"}
	}
	for _, r := range rej {
		ce.Reject[r] = true
	}
	return ce
}

// analyze applies the static rules and, when checked, the type rules. It
// returns the names' resolution, the check's result (nil when not checked)
// and the check's failure.
//
// ctx is the cancellation signal of the check, or nil (05-types.md 20.8).
func (e *Env) analyze(ctx context.Context, x *Expr, names *static.Names, varNames []string, opts []CheckOption) (*static.Result, *check.Result, error) {
	// The check deadline is measured from the start of the check.
	m := e.meter(ctx)
	defer m.Close()
	exp, checked, err := e.expected(opts)
	if err != nil {
		return nil, nil, err
	}
	if exp.Kind != check.ExpectNone && x.tree.Result == nil {
		return nil, nil, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeNoResult,
			Message: "the program has no result expression"}}}
	}
	if len(exp.Entries) > 0 {
		known := map[string]bool{}
		for _, k := range x.tree.Consts {
			if !k.Exported || k.Type != nil {
				continue
			}
			if _, ok := k.Value.(*syntax.Lambda); !ok {
				continue
			}
			if np, ok := k.Pattern.(*syntax.NamePat); ok && !np.Discard {
				known[np.Name] = true
			}
		}
		var names []string
		for n := range exp.Entries {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if !known[n] {
				return nil, nil, &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadName,
					Message: fmt.Sprintf("unknown entry point %s", n)}}}
			}
		}
	}
	// Test cancellation and check deadline before host cap limits (ChainOver)
	// so a pre-cancelled context or elapsed deadline reports cancelled/deadline
	// rather than chain.
	if checked {
		if tmpl := m.Stopped(); tmpl != "" {
			return nil, nil, &Error{Diagnostics: []Diagnostic{stoppedDiag(tmpl)}}
		}
	}
	// A host's lower chain length: a chain past it is the one diagnostic of
	// the check, tested before any other rule (05-types.md 20.9). The parse
	// applied 256; without a check that is the only limit.
	if checked && e.caps.chain < syntax.MaxLinks {
		if n := syntax.ChainOver(e.caps.chain, x.tree); n != nil {
			sp := n.Span()
			fs := x.file.Span(sp.Start, sp.End)
			return nil, nil, &Error{Diagnostics: []Diagnostic{{Phase: PhaseCheck, Code: "check-limit", Span: &fs,
				Message: messages.Build("check-limit", "chain", messages.Word("limit", strconv.Itoa(e.caps.chain)))}}}
		}
	}
	variants := types.MaxVariants
	if checked {
		variants = e.caps.variants
	}
	res := static.CheckVariants(x.tree, names, variants)
	var ds []Diagnostic
	// The message is built only when the check fails (package F8 3.5).
	add := func(code string, s, end int, class, tmpl string, ps []messages.Param) {
		sp := x.file.Span(s, end)
		// The message cuts the text at 64 code points (03-host.md 3.8.3),
		// and visible text has at least one code point for each code point
		// of the source: the first 65 decide the cut, so a long span is not
		// copied whole for each diagnostic.
		te := end
		if te-s > messages.CutRead {
			te = s + messages.CutRead
		}
		ps = append(ps, messages.Word("text", syntax.Visible(x.file.Text(s, te))))
		ds = append(ds, Diagnostic{Phase: PhaseCheck, Code: code, Span: &sp, Class: class,
			Message: messages.Build(code, tmpl, ps...)})
	}
	for _, d := range res.Diags {
		add(d.Code, d.Span.Start, d.Span.End, "", d.Tmpl, d.Params)
	}
	var cr *check.Result
	if checked {
		cr = check.Check(x.tree, res, e.cached().checkEnv(e), exp, m)
		if cr.Stopped != "" {
			// Past the deadline, or cancelled: check-limit is the one
			// diagnostic of the check, and has no span (20.8 item 4).
			return nil, nil, &Error{Diagnostics: []Diagnostic{stoppedDiag(cr.Stopped)}}
		}
		for _, d := range cr.Diags {
			add(d.Code, d.Span.Start, d.Span.End, d.Class, d.Tmpl, d.Params)
		}
	}
	if len(ds) > 0 {
		return nil, nil, &Error{Diagnostics: sortDiags(ds)}
	}
	return res, cr, nil
}

// sortDiags makes the check diagnostics a set, ordered by start, end and
// code (05-types.md 6.1).
func sortDiags(ds []Diagnostic) []Diagnostic {
	seen := map[[5]any]bool{}
	var out []Diagnostic
	for _, d := range ds {
		a := d.Span.Array()
		k := [5]any{a[0], a[1], a[2], a[3], d.Code}
		if !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	less := func(a, b [4]int) int {
		for i := range a {
			if a[i] != b[i] {
				return a[i] - b[i]
			}
		}
		return 0
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Span.Array(), out[j].Span.Array()
		start := less([4]int{a[0], a[1]}, [4]int{b[0], b[1]})
		if start != 0 {
			return start < 0
		}
		end := less([4]int{a[2], a[3]}, [4]int{b[2], b[3]})
		if end != 0 {
			return end < 0
		}
		return out[i].Code < out[j].Code
	})
	return out
}

// Check checks a program against the environment (03-host.md 3.2): its
// result type, its residual sites and its exported entry points, or an
// *Error of phase check (or phase declare for invalid options).
func (e *Env) Check(x *Expr, opts ...CheckOption) (*CheckResult, error) {
	return e.CheckContext(context.Background(), x, opts...)
}

// CheckContext is Check with a cancellation signal (05-types.md 20.8): when
// ctx is done before the check ends, the check fails with check-limit, of
// phase check and with no span, the only diagnostic. The check deadline of
// Limits applies to Check and CheckContext alike.
func (e *Env) CheckContext(ctx context.Context, x *Expr, opts ...CheckOption) (*CheckResult, error) {
	names, varNames := e.staticNames()
	res, cr, err := e.analyze(ctx, x, names, varNames, opts)
	if err != nil {
		return nil, err
	}
	return checkResult(x, res, cr), nil
}

// meter is the meter of a check that starts now: the environment's check
// deadline and the signal ctx (05-types.md 20.8). It is nil, and costs
// nothing, when there is neither.
func (e *Env) meter(ctx context.Context) *types.Meter {
	return types.NewMeter(ctx, e.checkDeadline, e.checkTimed)
}

// stoppedDiag is the one diagnostic of a check that passed its deadline or
// was cancelled: check-limit, of phase check, with no span (20.8 item 4).
func stoppedDiag(tmpl string) Diagnostic {
	return Diagnostic{Phase: PhaseCheck, Code: "check-limit", Message: messages.Build("check-limit", tmpl)}
}

// checkResult is the binding's form of a check's result, or nil.
func checkResult(x *Expr, res *static.Result, cr *check.Result) *CheckResult {
	if cr == nil {
		return nil
	}
	entries, _ := buildEntries(x.tree, res, cr)
	out := &CheckResult{Type: Type{t: cr.Type}, Entries: entries}
	if len(cr.Sites) > 0 {
		out.Sites = make([]Site, 0, len(cr.Sites))
	}
	for _, s := range cr.Sites {
		out.Sites = append(out.Sites, Site{Class: s.Class, Span: x.file.Span(s.Span.Start, s.Span.End)})
	}
	return out
}

// dynamicSpans turns the check's dynamic spans into source spans.
func dynamicSpans(x *Expr, cr *check.Result) map[[4]int]bool {
	if cr == nil {
		return nil
	}
	out := map[[4]int]bool{}
	for sp := range cr.Dynamic {
		out[x.file.Span(sp.Start, sp.End).Array()] = true
	}
	return out
}

// hostSpans turns the check's host-site spans into source spans.
func hostSpans(x *Expr, cr *check.Result) map[[4]int]bool {
	if cr == nil {
		return nil
	}
	out := map[[4]int]bool{}
	for sp := range cr.Host {
		out[x.file.Span(sp.Start, sp.End).Array()] = true
	}
	return out
}

// valueSpans turns the check's value-site spans into source spans.
func valueSpans(x *Expr, cr *check.Result) map[[4]int]bool {
	if cr == nil {
		return nil
	}
	out := map[[4]int]bool{}
	for sp := range cr.Value {
		out[x.file.Span(sp.Start, sp.End).Array()] = true
	}
	return out
}

// checkedClass sets the class of a run failure in a checked program, by
// the checked column of 03-host.md 3.7.6.
func checkedClass(d *Diagnostic, dynamic, host, val map[[4]int]bool) {
	switch d.Code {
	case "function-error":
		// The mark ! is a promise (05-types.md 18.5).
		if d.Span == nil || !host[d.Span.Array()] {
			d.Class = "environment"
		}
	case "null-operand", "wrong-kind", "missing-field":
		if d.Span != nil && dynamic[d.Span.Array()] {
			d.Class = "dynamic"
		} else {
			d.Class = "environment"
		}
	case "no-match":
		d.Class = "environment"
	case "not-conforming":
		// F4 6.6: value at a value site, environment elsewhere.
		if d.Span != nil && val[d.Span.Array()] {
			d.Class = "value"
		} else {
			d.Class = "environment"
		}
	}
}

// envTypes are an environment's declarations as types.
type envTypes struct {
	opaqueSet  map[string]bool
	namedTypes map[string]*types.Type // the resolved named types (F4 3)
	varTypes   map[string]*types.Type
	hostSigs   map[string]*types.Sig
	methodSigs map[string]map[string]*types.Sig
	// recTypes are the recursive types the declarations reach, one for
	// each name (F17 12.4).
	recTypes []*types.Named
}

// staticNames are the names the static rules read (05-types.md 22.2),
// made once for the environment.
func (e *Env) staticNames() (*static.Names, []string) {
	c := e.cached()
	return c.names, c.varNames
}
