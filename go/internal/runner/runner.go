// Package runner runs case files (spec/core/03-host.md 3.10) against the
// implementation and gives each case a verdict.
//
// It is a runner with a type checker (03-host.md 3.10.8 item 5). A case
// with "check": false is run once, with the static rules alone. A case of
// core-check, and a case that states type or sites or expects a check code
// that is not static, is run once, checked. Every other case is run twice,
// checked and with the static rules alone, and passes only when both runs
// pass; class is compared as 3.10.7 item 8 says. The files of a package
// directory are run by the same rules, with the additions each package's
// chapter makes, and the until- files of an offered package are not run
// (3.11 item 4).
package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/casefile"
	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
	"github.com/deepnoodle-ai/risor/go/v3/internal/hooks"
	"github.com/deepnoodle-ai/risor/go/v3/internal/library"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/typetext"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// Verdict is the verdict of a case (3.10.8).
type Verdict string

// The four verdicts.
const (
	Pass    Verdict = "pass"
	Fail    Verdict = "fail"
	Skip    Verdict = "skip"
	Invalid Verdict = "invalid"
)

// Diff is one difference of a failed case. Expected and Found are E and F
// of package F9 6.2, each in its JSON form. For functions, Expected is the
// stub's name and Found the arguments of the first call no row matched.
type Diff struct {
	Name     string // outcome, type, sites, value, truthy, diagnostics, steps, allocated, functions
	Expected string
	Found    string
}

// Result is the verdict of one case.
type Result struct {
	File    string
	Case    string
	Verdict Verdict
	// Reason says why a case was skipped or why its file is invalid.
	Reason string
	Diffs  []Diff
	// Fixture and Message are the facts of a case whose fixture failed
	// (package F9 2.4); Fixture is nil otherwise.
	Fixture []any
	Message string
	// Updated is set for a case update mode writes, and NewExpect is the
	// JSON form it writes (F9 4).
	Updated   bool
	NewExpect string
	// FileInvalid is set for the one result of an invalid file.
	FileInvalid bool
}

// Status is the verdict, or updated (F9 4.3).
func (r Result) Status() string {
	if r.Updated {
		return "updated"
	}
	return string(r.Verdict)
}

// String formats the result for people, with its differences.
func (r Result) String() string {
	s := fmt.Sprintf("%s: %s: %s", filepath.Base(r.File), r.Case, r.Verdict)
	if r.Reason != "" {
		s += " (" + r.Reason + ")"
	}
	for _, d := range r.Diffs {
		s += fmt.Sprintf("\n    %s: expected %s, found %s", d.Name, d.Expected, d.Found)
	}
	return s
}

// RunFile reads a case file and runs every case of it.
func RunFile(path string) []Result {
	f, err := casefile.Load(path)
	if err != nil {
		inv, _ := err.(*casefile.InvalidError)
		reason := err.Error()
		var names []string
		if inv != nil {
			reason, names = inv.Reason, inv.Names
		}
		if len(names) == 0 {
			names = []string{"(file)"}
		}
		out := make([]Result, len(names))
		for i, n := range names {
			out[i] = Result{File: path, Case: n, Verdict: Invalid, Reason: reason}
		}
		return out
	}
	// 03-host.md 3.11 item 7: a file of a package directory
	// whose name ends -check.json is run checked only, as core-check is.
	if CheckOnlyFile(path) && !CheckedOnly {
		CheckedOnly = true
		defer func() { CheckedOnly = false }()
	}
	out := make([]Result, 0, len(f.Cases))
	for _, c := range f.Cases {
		r := RunCase(c)
		r.File = path
		out = append(out, r)
	}
	return out
}

// CheckOnlyFile reports whether a case file is run checked only by its
// name (03-host.md 3.11 item 7).
func CheckOnlyFile(path string) bool { return strings.HasSuffix(filepath.Base(path), "-check.json") }

// Files returns the case files a path names: the path itself if it is a
// file, else every .json file under the directory, in order.
// Offered is the one list of the follow-on packages this implementation
// offers (03-host.md 3.11 item 2: F3, F1, F2, F4, F5, F6, F7, F8, F9, F10,
// F11, F13, F14, F16 slice D1, F17, F12, in that order, each with all
// before it).
var Offered = map[string]bool{"F1": true, "F2": true, "F3": true, "F4": true, "F5": true, "F6": true, "F7": true, "F8": true, "F9": true, "F10": true, "F11": true, "F13": true, "F14": true, "F16": true, "F17": true, "F12": true}

// Skipped returns whether a case file is one a runner of this
// implementation does not run: its name begins until-fNN- and package NN is
// offered (03-host.md 3.11 item 4).
func Skipped(path string) bool {
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "until-f") {
		return false
	}
	rest := base[len("until-f"):]
	i := strings.IndexByte(rest, '-')
	if i <= 0 {
		return false
	}
	return Offered["F"+strings.TrimLeft(rest[:i], "0")]
}

// SkippedFiles lists the until- files of a directory that Files leaves
// out.
func SkippedFiles(path string) []string {
	var out []string
	_ = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".json") && Skipped(p) {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out
}

// Files returns the case files of a path, less the until- files of the
// packages this implementation offers.
func Files(path string) ([]string, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return []string{path}, nil
	}
	var out []string
	err = filepath.WalkDir(path, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(p, ".json") && !Skipped(p) {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// Counts returns the number of results of each verdict.
func Counts(rs []Result) map[Verdict]int {
	m := map[Verdict]int{Pass: 0, Fail: 0, Skip: 0, Invalid: 0}
	for _, r := range rs {
		m[r.Verdict]++
	}
	return m
}

// FormatCounts formats counts in the order pass, fail, skip, invalid.
func FormatCounts(m map[Verdict]int) string {
	return fmt.Sprintf("pass %d, fail %d, skip %d, invalid %d", m[Pass], m[Fail], m[Skip], m[Invalid])
}

func skip(reason string) Result { return Result{Verdict: Skip, Reason: reason} }

// RunCase runs one valid case (3.10.5).
func RunCase(c *casefile.Case) Result { return RunCaseWith(defaultCtx, c) }

// RunCaseWith runs one valid case with a context: in update mode it gives
// the case its update status (package F9 4.3).
func RunCaseWith(ctx *Ctx, c *casefile.Case) Result {
	cr := &caseRun{ctx: ctx, c: c}
	var r Result
	if ctx.Update {
		r = cr.update()
	} else {
		r = runCase(cr)
	}
	r.Case = c.Name
	return r
}

// staticCodes are the eleven static codes (05-types.md 22.1).
var staticCodes = casefile.StaticCodes

// checkedClass are the codes whose class differs between a checked and an
// unchecked program (03-host.md 3.7.6).
var checkedClass = map[string]bool{"null-operand": true, "wrong-kind": true,
	"missing-field": true, "no-match": true, "not-conforming": true, "function-error": true}

// stubState records whether a call of a stub matched no row (3.10.4).
type stubState struct {
	unmatched []string
	firstArgs []any // the arguments of the first call that no row matched
	checked   bool
	// c is the case, whose text limit bounds the arguments a report writes
	// (F9 6.2 item 4); nil for the default.
	c *casefile.Case
}

func (st *stubState) native(name string, s *casefile.Stub) risor.Native {
	return func(call *risor.Call, args []any) (any, error) {
		for _, row := range s.Calls {
			if row.HasArgs {
				if len(row.Args) != len(args) {
					continue
				}
				match := true
				for i := range args {
					if !value.Equal(args[i], row.Args[i]) {
						match = false
						break
					}
				}
				if !match {
					continue
				}
			}
			if err := call.Charge(row.Charge); err != nil {
				return nil, err
			}
			if err := call.Allocate(row.Allocate); err != nil {
				return nil, err
			}
			if row.Error != nil {
				return nil, errors.New(*row.Error)
			}
			if d := row.Diag; d != nil {
				// 3.10.4 item 5: the failure of a nested run. A failed one has
				// data, null when the object has none (F19 5.3).
				dd := risor.Diagnostic{Phase: risor.PhaseRun, Code: d.Code, Message: d.Message}
				if d.Code == "failed" {
					dd.Data, dd.HasData = d.Data, true
				}
				return nil, &risor.Error{Diagnostics: []risor.Diagnostic{dd}}
			}
			return row.Result, nil
		}
		if len(st.unmatched) == 0 {
			st.firstArgs = append([]any{}, args...)
		}
		st.unmatched = append(st.unmatched, name)
		return nil, fmt.Errorf("no row of the stub %s matches the call", name)
	}
}

// buildEnv builds the case's environment as a child of the base (3.10.9).
func buildEnv(base *risor.Env, c *casefile.Case, st *stubState) (*risor.Env, error) {
	if base == nil {
		var err error
		if base, err = risor.NewEnv(); err != nil {
			return nil, err
		}
	}
	// A case cannot give a check deadline, and its result does not depend on
	// the machine: the deadline is off in each environment a runner builds
	// (05-types.md 20.8 item 5).
	decls := []risor.Decl{risor.Limits{CheckDeadline: risor.NoLimit}}
	if c.Version != "" {
		decls = append(decls, risor.Version(c.Version))
	}
	if c.Env != nil {
		decls = append(decls, risor.VarRecord(*c.Env))
	}
	for _, f := range c.Facts { // F14 10.1
		decls = append(decls, risor.SomeNotNull(f...))
	}
	schemaNames := make([]string, 0, len(c.Schemas))
	for k := range c.Schemas {
		schemaNames = append(schemaNames, k)
	}
	sort.Strings(schemaNames)
	for _, k := range schemaNames {
		sv := c.Schemas[k]
		opts := make([]risor.SchemaOption, len(sv.Options))
		for i, o := range sv.Options {
			opts[i] = risor.SchemaOption(o)
		}
		decls = append(decls, risor.VarSchema(k, sv.Schema, opts...))
	}
	for _, o := range c.Opaque {
		decls = append(decls, risor.OpaqueType{Name: o, Doc: c.Docs[o]})
	}
	if c.Groups != nil { // F6 11.1
		decls = append(decls, risor.Groups(c.Groups...))
	}
	for _, nt := range c.Types { // F4 9.1, in order
		if nt.Type != nil {
			decls = append(decls, risor.NamedType(nt.Name, *nt.Type))
			continue
		}
		opts := make([]risor.SchemaOption, len(nt.Options))
		for i, o := range nt.Options {
			opts[i] = risor.SchemaOption(o)
		}
		decls = append(decls, risor.NamedTypeSchema(nt.Name, nt.Schema, opts...))
	}
	names := make([]string, 0, len(c.Methods))
	for k := range c.Methods {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		typ, m, _ := strings.Cut(k, ".")
		s := c.Methods[k]
		decls = append(decls, risor.Method(typ, m, risor.Function{Type: stubType(base, k, s), Impl: st.native(k, s), Doc: c.Docs[k]}))
	}
	names = names[:0]
	for k := range c.Functions {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		s := c.Functions[k]
		decls = append(decls, risor.Function{Name: k, Type: stubType(base, k, s), Impl: st.native(k, s), Doc: c.Docs[k]})
	}
	if c.HasReject {
		decls = append(decls, risor.Reject(c.Reject...))
	}
	if len(c.Removed) > 0 {
		decls = append(decls, risor.Without(c.Removed...))
	}
	if c.Limits != nil {
		l := risor.Limits{}
		if c.Limits.Steps != nil {
			l.Steps = *c.Limits.Steps
			if l.Steps == 0 {
				l.Steps = zeroLimit
			}
		}
		if c.Limits.Allocation != nil {
			l.Allocation = *c.Limits.Allocation
			if l.Allocation == 0 {
				l.Allocation = zeroLimit
			}
		}
		if c.Limits.Depth != nil {
			l.Depth = int(*c.Limits.Depth)
		}
		if c.Limits.Chain != nil {
			l.Chain = int(*c.Limits.Chain)
		}
		if c.Limits.Variants != nil {
			l.Variants = int(*c.Limits.Variants)
		}
		if c.Limits.Merges != nil {
			l.Merges = int(*c.Limits.Merges)
			if l.Merges == 0 {
				l.Merges = int(zeroLimit)
			}
		}
		decls = append(decls, l)
	}
	if c.Returns != nil && *c.Returns != "condition" {
		if _, err := typetext.ParseType(*c.Returns); err != nil {
			return nil, &risor.Error{Diagnostics: []risor.Diagnostic{{Phase: diag.PhaseDeclare, Code: diag.CodeBadType, Message: err.Error()}}}
		}
	}
	env, err := base.With(decls...)
	if err != nil {
		return nil, err
	}
	// The expected result is resolved at declare, in every run: records that
	// form no union there are bad-type (F5 3.2 item 2).
	if c.Returns != nil && *c.Returns != "condition" {
		if _, err := env.ParseType(*c.Returns); err != nil {
			return nil, err
		}
	}
	if c.ReturnsSchema != nil { // F10 2.1: mapped at declare, checked or not
		if _, err := resultType(env, c); err != nil {
			return nil, err
		}
	}
	return env, nil
}

// zeroLimit stands for a limit of 0, since a zero field of risor.Limits
// keeps the default.
const zeroLimit = risor.ZeroLimit

// missingEntries lists the library entries a program calls that this
// implementation does not have yet.
func missingEntries(x *risor.Expr, c *casefile.Case) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	syntax.Walk(hooks.Tree(x), func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.MethodCall:
			for _, k := range []value.Kind{value.String, value.List, value.Map} {
				if e, ok := library.Method(k, n.Name); ok && !eval.Implemented(e) {
					add(k.String() + "." + n.Name)
				}
			}
		case *syntax.Call:
			if _, host := c.Functions[n.Name]; host {
				break
			}
			if e, ok := library.Functions[n.Name]; ok && !eval.Implemented(e) {
				add(n.Name)
			}
		}
		return true
	})
	sort.Strings(out)
	return out
}

func runCase(cr *caseRun) Result {
	c := cr.c
	if c.Tools != nil { // F12 7
		return runTools(c)
	}
	if c.Skip != nil {
		return skip(*c.Skip)
	}
	if c.Expect.Runner != nil { // F9 3
		return runRunner(cr.ctx, c)
	}
	if c.Expect.Analysis != nil {
		return runAnalysis(c)
	}
	if c.Conform != nil {
		return runConform(cr)
	}
	if c.Render != nil { // F8 7.8 item 3
		return runRender(c)
	}
	// 03-host.md 3.10.8 item 5: a case with "check": false is compiled with
	// the static rules alone, and its class is compared for every code.
	if c.Check != nil && !*c.Check {
		return cr.runMode(false, true)
	}
	if c.Load { // F10 10.2 item 3: run once, checked
		return cr.runMode(true, true)
	}
	// Checked, then with the static rules alone; one verdict (03-host.md
	// 3.10.8 item 5).
	r := cr.runMode(true, true)
	if r.Verdict != Pass || CheckedOnly {
		return r
	}
	// The case is also run with the static rules alone (3.10.8 item 5),
	// unless it needs the checker.
	e := c.Expect
	if e.Type != nil || e.HasSites || c.Schemas != nil || e.HasDescription || e.HasSchema || e.HasEntries { // F5 11.2 item 2; F16 11.8, 12.10
		return r
	}
	if e.Phase == "check" {
		for _, d := range e.Diagnostics {
			if !staticCodes[d.Code] && !casefile.ExtraStatic[d.Code] {
				return r
			}
		}
	}
	return cr.runMode(false, false)
}

// CheckedOnly makes RunCase run each case with the checker only, as the
// directory suite/core-check is run.
var CheckedOnly bool

// runMode runs a case with the checker, or with the static rules alone.
// allClasses compares class for every code.
func (cr *caseRun) runMode(checked, allClasses bool) Result {
	c := cr.c
	e := c.Expect
	st := &stubState{checked: allClasses, c: c}
	o := &runOutcome{checked: checked}
	if cr.first == nil {
		cr.first = o
	}
	fail := func(err error, u *risor.Usage) Result {
		o.err = err.(*risor.Error)
		if u != nil {
			o.usage = *u
		}
		return compareFailure(c, o.err, u, st, o)
	}
	env, err := buildEnv(cr.ctx.Base, c, st)
	if err != nil {
		return fail(err, nil)
	}
	o.env = env
	x, err := parseCase(c)
	if err != nil {
		return fail(err, nil)
	}
	var opts []risor.CheckOption
	if !checked {
		opts = append(opts, risor.NoCheck)
	}
	if c.Returns != nil {
		if *c.Returns == "condition" {
			opts = append(opts, risor.Condition)
		} else {
			opts = append(opts, risor.Expect(*c.Returns))
		}
	}
	if rs := c.ReturnsSchema; rs != nil {
		opts = append(opts, risor.ExpectSchema(rs.Schema, schemaOpts(rs.Options)...))
	}
	if len(c.EntryReturns) > 0 {
		names := make([]string, 0, len(c.EntryReturns))
		for n := range c.EntryReturns {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			opts = append(opts, risor.ExpectEntry(n, c.EntryReturns[n]))
		}
	}
	if checked {
		o.cr, err = env.CheckContext(cr.ctx.context(), x, opts...)
		if err != nil {
			return fail(err, nil)
		}
	}
	prog, err := env.CompileContext(cr.ctx.context(), x, opts...)
	if err != nil {
		return fail(err, nil)
	}
	needRun := cr.forceRun || c.Entry != nil || c.Load || c.Vars != nil || e.HasValue || e.JSON != nil || e.JSONFails != nil || e.Truthy != nil || e.Steps != nil || e.Allocated != nil || e.Phase == "run" || (!prog.HasResult() && e.Phase == "declare")
	if !needRun {
		return compareResult(c, env, nil, false, nil, st, o)
	}
	// F9 2.2: the fixtures are tested once, before the first run that
	// reaches this step.
	if !cr.tested && (c.Precondition == nil || *c.Precondition) {
		cr.tested = true
		if path, msg, bad := fixtures(env, c); bad {
			return Result{Verdict: Invalid, Fixture: path, Message: msg, Reason: "fixture " + renderPath(path) + ": " + msg}
		}
	}
	var v any
	var usage risor.Usage
	if c.Entry != nil {
		if c.HasInput {
			v, usage, err = prog.CallRecordMeasure(cr.ctx.context(), *c.Entry, c.Input, cr.vars())
		} else {
			v, usage, err = prog.CallMeasure(cr.ctx.context(), *c.Entry, c.Args, cr.vars())
		}
	} else {
		v, usage, err = prog.Measure(cr.ctx.context(), cr.vars())
	}
	if err != nil {
		return fail(err, &usage)
	}
	if c.Load { // F10 10.2 item 4: step 5a
		t, err := resultType(env, c)
		if err != nil {
			return fail(err, &usage)
		}
		if err := risor.Conform(v, t); err != nil {
			return fail(err, &usage)
		}
	}
	o.v, o.ran, o.usage = v, true, usage
	return compareResult(c, env, v, true, &usage, st, o)
}

// caseText is the JSON text of a case's value, made by the binding's own
// function with the text limit of the case's jsonLimit, or none (F6 11.2
// items 1 and 6).
func caseText(c *casefile.Case, v any) (string, error) {
	if c.JSONLimit != nil {
		return risor.JSONText(v, risor.TextLimit(*c.JSONLimit))
	}
	return risor.JSONText(v)
}

// textFails applies the JSON text function to a case's value and reports
// whether it fails with code (F6 11.2 item 7). Else it gives F of the
// difference json (F9 6.2 item 5): the text the function gave, which is
// within the text limit, or the code it failed with.
func textFails(c *casefile.Case, v any, code string) (string, bool) {
	text, err := caseText(c, v)
	if err == nil {
		return text, false
	}
	var e *risor.Error
	if !errors.As(err, &e) || len(e.Diagnostics) == 0 {
		return err.Error(), false
	}
	got := e.Diagnostics[0].Code
	return got, got == code
}

// fmtValue writes a value for a report. The data of a failure is a value of
// the run, which can be larger than any memory once written: its size is
// tested first, by a writer that stops at formRoom.
func fmtValue(v any) (s string) {
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	if _, ok := formWithin(v, defaultRoom); !ok {
		return tooLarge
	}
	return value.Debug(v)
}

func countDiff(name string, want *int64, got int64, raw any) *Diff {
	if want == nil || *want == got {
		return nil
	}
	return &Diff{name, jsonForm(raw), strconv.FormatInt(got, 10)}
}

func finish(diffs []Diff, st *stubState) Result {
	if len(st.unmatched) > 0 {
		diffs = append(diffs, Diff{"functions", st.unmatched[0], valueForm(st.c, st.firstArgs)})
	}
	if len(diffs) > 0 {
		return Result{Verdict: Fail, Diffs: diffs}
	}
	return Result{Verdict: Pass}
}

// rawField is a field of the case's expect as the file gives it.
func rawField(c *casefile.Case, name string) any {
	m, _ := c.ExpectRaw.(map[string]any)
	return m[name]
}

// expectedOutcome is E of the difference outcome (F9 6.2).
func expectedOutcome(c *casefile.Case) string {
	if c.NoExpect {
		return "nothing"
	}
	return jsonForm(c.ExpectRaw)
}

func compareResult(c *casefile.Case, env *risor.Env, v any, ran bool, u *risor.Usage, st *stubState, o *runOutcome) Result {
	e := c.Expect
	cr := o.cr
	if e.IsFailure() {
		return finish([]Diff{{"outcome", expectedOutcome(c), o.form(c)}}, st)
	}
	var diffs []Diff
	if e.HasDescription {
		// F1 7.2: compared as JSON data.
		text, err := env.Describe()
		var got any
		if err == nil {
			got, err = casefile.DecodeJSON(text)
		}
		if err != nil || !value.Equal(got, e.Description) {
			diffs = append(diffs, Diff{"description", jsonForm(rawField(c, "description")), jsonForm(got)})
		}
	}
	if e.Type != nil {
		found := "null"
		if cr != nil {
			found = value.QuoteJSON(cr.Type.String())
		}
		if cr == nil || !sameType(*e.Type, cr.Type.String(), c.Opaque) {
			diffs = append(diffs, Diff{"type", jsonForm(rawField(c, "type")), found})
		}
	}
	if e.HasSchema {
		if d := compareSchema(e.Schema, cr); d != nil {
			diffs = append(diffs, *d)
		}
	}
	if e.HasEntries {
		if d := compareEntries(c, e.Entries, cr); d != nil {
			diffs = append(diffs, *d)
		}
	}
	if e.HasSites {
		var got []risor.Site
		if cr != nil {
			got = cr.Sites
		}
		if !sameSites(e.Sites, got) {
			diffs = append(diffs, Diff{"sites", jsonForm(rawField(c, "sites")), jsonForm(sitesData(got))})
		}
	}
	if e.HasValue && !value.Equal(v, e.Value) {
		diffs = append(diffs, Diff{"value", jsonForm(rawField(c, "value")), valueForm(c, v)})
	}
	if e.JSON != nil { // F6 11.2: after value
		// F9 6.2 item 5: F is the text the function gave, or the code it
		// failed with.
		got, err := caseText(c, v)
		if err != nil {
			got = err.Error()
			var fe *risor.Error
			if errors.As(err, &fe) && len(fe.Diagnostics) > 0 {
				got = fe.Diagnostics[0].Code
			}
		}
		if err != nil || got != *e.JSON {
			diffs = append(diffs, Diff{"json", value.QuoteJSON(*e.JSON), value.QuoteJSON(got)})
		}
	}
	if e.JSONFails != nil { // F6 11.2 items 7 and 8: the value goes to the JSON text function and to nothing else
		if found, ok := textFails(c, v, *e.JSONFails); !ok {
			diffs = append(diffs, Diff{"json", value.QuoteJSON(*e.JSONFails), value.QuoteJSON(found)})
		}
	}
	if e.Truthy != nil && *e.Truthy != value.Truthy(v) {
		diffs = append(diffs, Diff{"truthy", strconv.FormatBool(*e.Truthy), strconv.FormatBool(value.Truthy(v))})
	}
	if u != nil {
		if d := countDiff("steps", e.Steps, u.Steps, rawField(c, "steps")); d != nil {
			diffs = append(diffs, *d)
		}
		if d := countDiff("allocated", e.Allocated, u.Allocated, rawField(c, "allocated")); d != nil {
			diffs = append(diffs, *d)
		}
	}
	return finish(diffs, st)
}

func compareFailure(c *casefile.Case, err *risor.Error, u *risor.Usage, st *stubState, o *runOutcome) Result {
	e := c.Expect
	ph := string(err.Phase())
	if !e.IsFailure() || e.Phase != ph {
		return finish([]Diff{{"outcome", expectedOutcome(c), o.form(c)}}, st)
	}
	var diffs []Diff
	if d := compareDiagnostics(c, err.Diagnostics, st.checked); d != nil {
		diffs = append(diffs, *d)
	}
	diffs = append(diffs, renderedDiffs(c, err)...)
	if u != nil && ph == "run" && !diag.LimitCodes[err.Diagnostics[0].Code] {
		if d := countDiff("steps", e.Steps, u.Steps, rawField(c, "steps")); d != nil {
			diffs = append(diffs, *d)
		}
		if d := countDiff("allocated", e.Allocated, u.Allocated, rawField(c, "allocated")); d != nil {
			diffs = append(diffs, *d)
		}
	}
	return finish(diffs, st)
}

func formatDiags(ds []risor.Diagnostic) string {
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = d.Code
		if d.Class != "" {
			parts[i] += " (" + d.Class + ")"
		}
		if d.Span != nil {
			parts[i] += " " + d.Span.String()
		}
		if d.Message != "" {
			parts[i] += fmt.Sprintf(" %q", d.Message)
		}
		if d.HasData {
			parts[i] += " data " + fmtValue(d.Data)
		}
		if d.Phase == diag.PhaseRun && len(d.Trace) > 0 {
			parts[i] += " " + formatTrace(d.Trace)
		}
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func formatExp(ds []*casefile.ExpDiag) string {
	parts := make([]string, len(ds))
	for i, d := range ds {
		parts[i] = d.Code
		if d.Span != nil {
			parts[i] += fmt.Sprintf(" [%d, %d, %d, %d]", d.Span[0], d.Span[1], d.Span[2], d.Span[3])
		}
		if d.Class != nil {
			parts[i] += " (" + *d.Class + ")"
		}
		if d.Message != nil {
			parts[i] += fmt.Sprintf(" %q", *d.Message)
		}
		if d.HasData {
			parts[i] += " data " + fmtValue(d.Data)
		}
		if len(d.Trace) > 0 {
			parts[i] += " " + formatTrace(d.Trace)
		}
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func diagMatches(want *casefile.ExpDiag, got risor.Diagnostic, checked bool) bool {
	if want.Code != got.Code {
		return false
	}
	// Class is compared where the two columns of 03-host.md 3.7.6 agree.
	// For the codes below the class depends on the check (3.10.7 item 8),
	// and this implementation compiles without one.
	if want.Class != nil && (checked || !checkedClass[got.Code]) && *want.Class != got.Class {
		return false
	}
	if want.SpanNull && got.Span != nil { // F10 10.2 item 5
		return false
	}
	if want.Span != nil && !diag.LimitCodes[got.Code] {
		if got.Span == nil || got.Span.Array() != *want.Span {
			return false
		}
	}
	if want.Message != nil && *want.Message != got.Message {
		return false
	}
	if want.HasPath {
		if len(want.Path) != len(got.Path) {
			return false
		}
		for i := range want.Path {
			if fmt.Sprint(want.Path[i]) != fmt.Sprint(got.Path[i]) {
				return false
			}
		}
	}
	if want.HasData && (!got.HasData || !value.Equal(want.Data, got.Data)) {
		return false
	}
	if want.Trace != nil && !diag.LimitCodes[got.Code] && !traceMatches(want.Trace, got.Trace) { // F8 7.2
		return false
	}
	return true
}

func compareDiagnostics(c *casefile.Case, got []risor.Diagnostic, checked bool) *Diff {
	e := c.Expect
	d := &Diff{Name: "diagnostics", Expected: jsonForm(rawField(c, "diagnostics")), Found: diagsForm(c, diagsData(got, expectedColumns(c), e.Phase))}
	switch e.Phase {
	case "parse": // compared with the start of what the parser reported
		if len(got) < len(e.Diagnostics) {
			return d
		}
		for i, w := range e.Diagnostics {
			if !diagMatches(w, got[i], checked) {
				return d
			}
		}
	case "declare": // without regard to order (03-host 3.10.7 item 6)
		// A name error may come with errors in type text that are not
		// specified, so further reported ones are not compared for it.
		if len(got) < len(e.Diagnostics) || (len(got) != len(e.Diagnostics) && (len(e.Diagnostics) == 0 || !declareNameCodes[e.Diagnostics[0].Code])) {
			return d
		}
		used := make([]bool, len(got))
		for _, w := range e.Diagnostics {
			found := false
			for j, g := range got {
				if !used[j] && diagMatches(w, g, checked) {
					used[j], found = true, true
					break
				}
			}
			if !found {
				return d
			}
		}
	default: // whole, in order
		if len(got) != len(e.Diagnostics) {
			return d
		}
		for i, w := range e.Diagnostics {
			if !diagMatches(w, got[i], checked) {
				return d
			}
		}
	}
	return nil
}

// RunEntries runs the cases of a catalog file whose entries each carry a
// list of cases with no header: suite/library.json and suite/messages.json
// (3.10.1 item 3). key names the field that names an entry.
func RunEntries(path, key string) []Result {
	data, err := os.ReadFile(path)
	if err != nil {
		return []Result{{File: path, Case: "(file)", Verdict: Invalid, Reason: err.Error()}}
	}
	v, err := casefile.DecodeJSON(data)
	if err != nil {
		return []Result{{File: path, Case: "(file)", Verdict: Invalid, Reason: err.Error()}}
	}
	entries, _ := v.([]any)
	var out []Result
	for _, e := range entries {
		m, _ := e.(map[string]any)
		name, _ := m[key].(string)
		cases, ok := m["cases"]
		if !ok {
			continue
		}
		f, err := casefile.FromValue(cases, path)
		if err != nil {
			out = append(out, Result{File: path, Case: name, Verdict: Invalid, Reason: err.Error()})
			continue
		}
		for _, c := range f.Cases {
			r := RunCase(c)
			r.File = path
			r.Case = name + ": " + r.Case
			out = append(out, r)
		}
	}
	return out
}

// compareSchema compares SchemaOf of the checked type with the expected
// schema, and tests the law (package F16 11.8): the schema found maps back
// to an Equal type with the same schema. Nil when they agree.
func compareSchema(want any, cr *risor.CheckResult) *Diff {
	if cr == nil {
		return &Diff{"schema", jsonForm(want), "no type"}
	}
	return compareTypeSchema(want, cr.Type)
}

// inlineDefs replaces in s each $ref to an entry of its $defs that back's
// $defs does not hold by that entry, and drops those entries.
func inlineDefs(s, back any) any {
	sm, ok := s.(map[string]any)
	if !ok {
		return s
	}
	defs, _ := sm["$defs"].(map[string]any)
	keep := map[string]bool{}
	if bm, ok := back.(map[string]any); ok {
		if bd, ok := bm["$defs"].(map[string]any); ok {
			for k := range bd {
				keep[k] = true
			}
		}
	}
	var walk func(v any) any
	walk = func(v any) any {
		if m, ok := v.(map[string]any); ok && m["properties"] != nil {
			// A property named $defs is a field: walk its schema as any.
			out := map[string]any{}
			for k, e := range m {
				if k == "properties" {
					ps := map[string]any{}
					for pk, pv := range e.(map[string]any) {
						ps[pk] = walk(pv)
					}
					out[k] = ps
				} else {
					out[k] = walk(e)
				}
			}
			return out
		}
		switch x := v.(type) {
		case []any:
			out := make([]any, len(x))
			for i, e := range x {
				out[i] = walk(e)
			}
			return out
		case map[string]any:
			if r, ok := x["$ref"].(string); ok {
				name := strings.TrimPrefix(r, "#/$defs/")
				if d, ok := defs[name]; ok && !keep[name] {
					in := walk(d)
					if desc, ok := x["description"]; ok {
						if im, ok := in.(map[string]any); ok {
							c := map[string]any{}
							for k, v := range im {
								c[k] = v
							}
							c["description"] = desc
							in = c
						}
					}
					return in
				}
			}
			out := map[string]any{}
			for k, e := range x {
				out[k] = walk(e)
			}
			return out
		}
		return v
	}
	root := map[string]any{}
	for k, e := range sm {
		if k != "$defs" { // only the root's $defs
			root[k] = e
		}
	}
	out := walk(root).(map[string]any)
	if len(keep) > 0 {
		nd := map[string]any{}
		for k := range keep {
			if d, ok := defs[k]; ok {
				nd[k] = walk(d)
			}
		}
		out["$defs"] = nd
	}
	return out
}

// sortAnyOf puts the alternatives of each anyOf in the order of their JSON
// text, so that two schemas are compared with their alternatives in any
// order (F16 11.8 item 2).
func sortAnyOf(v any) any {
	switch x := v.(type) {
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = sortAnyOf(e)
		}
		return out
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = sortAnyOf(e)
		}
		if alts, ok := out["anyOf"].([]any); ok {
			sort.Slice(alts, func(i, j int) bool { return jsonForm(alts[i]) < jsonForm(alts[j]) })
		}
		return out
	}
	return v
}

// sameType compares two type texts by structure (3.10.6).
func sameType(want, got string, opaque []string) bool {
	set := map[string]bool{}
	for _, o := range opaque {
		set[o] = true
	}
	parse := func(s string) *types.Type {
		tt, err := typetext.ParseType(s)
		if err != nil {
			return nil
		}
		// A name that is not an opaque type of the case, such as a
		// recursive type printed by its name, is compared by its spelling,
		// as an atom (03-host.md 3.10.6; F17 12.8).
		names := map[string]bool{}
		for k := range set {
			names[k] = true
		}
		types.TextUses(tt, func(name string, _ bool) { names[name] = true })
		t, err := types.FromText(tt, names, false)
		if err != nil {
			return nil
		}
		return t
	}
	a, b := parse(want), parse(got)
	return a != nil && b != nil && types.Equal(a, b)
}

func formatSites(ss []casefile.Site) string {
	parts := make([]string, len(ss))
	for i, s := range ss {
		parts[i] = fmt.Sprintf("%s [%d, %d, %d, %d]", s.Class, s.Span[0], s.Span[1], s.Span[2], s.Span[3])
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

func formatGot(ss []risor.Site) string {
	parts := make([]string, len(ss))
	for i, s := range ss {
		a := s.Span.Array()
		parts[i] = fmt.Sprintf("%s [%d, %d, %d, %d]", s.Class, a[0], a[1], a[2], a[3])
	}
	return "[" + strings.Join(parts, "; ") + "]"
}

// sourceOpts gives the case's source limit as a parse option, when the
// case's limits give one (03-host.md 3.10.3).
func sourceOpts(c *casefile.Case) []risor.ParseOption {
	if c.Limits == nil || c.Limits.Source == nil {
		return nil
	}
	return []risor.ParseOption{risor.SourceLimit(*c.Limits.Source)}
}

// parseCase is step 3 of 3.10.5: the text as a program, or as a template in
// the case's mode (F2 4.1).
func parseCase(c *casefile.Case) (*risor.Expr, error) {
	if c.Template == "" {
		return risor.Parse(c.Source, sourceOpts(c)...)
	}
	t, err := risor.ParseTemplate(c.Source, sourceOpts(c)...)
	if err != nil {
		return nil, err
	}
	return t.Program(risor.TemplateMode(c.Template)), nil
}

// runAnalysis runs an analysis case (F2 4.2): Read, Parse, Analyze. Each
// field the case states is compared whole.
func runAnalysis(c *casefile.Case) Result {
	x, err := parseCase(c)
	if err != nil {
		return Result{Verdict: Fail, Diffs: []Diff{{"outcome", jsonForm(c.ExpectRaw), failureForm(c, failureData(err.(*risor.Error)))}}}
	}
	text := x.Analyze().JSON()
	got, err := casefile.DecodeJSON([]byte(text))
	if err != nil {
		panic(err)
	}
	gm := got.(map[string]any)
	keys := make([]string, 0, len(c.Expect.Analysis))
	for k := range c.Expect.Analysis {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !value.Equal(gm[k], c.Expect.Analysis[k]) {
			return Result{Verdict: Fail, Diffs: []Diff{{"analysis", jsonForm(rawField(c, "analysis")), jsonForm(got)}}}
		}
	}
	return Result{Verdict: Pass}
}

// conformOutcome is what the three ways of F4 9.3 give for a conform case.
type conformOutcome struct {
	declare  *risor.Error
	limit    *risor.Error // the function's steps-exceeded (F4 9.3 item 6)
	conforms bool
	path     []any
	message  string
	steps    int64
	agree    bool
	why      string             // the first disagreement
	all      []risor.Diagnostic // ConformAll's list, with max (F8 7.5)
}

// doConform runs a conform case by F4 9.3: declare, resolve, the function,
// and the runs of v as T and v is T with the static rules alone.
func doConform(base *risor.Env, c *casefile.Case) conformOutcome {
	var o conformOutcome
	env, err := buildEnv(base, c, &stubState{})
	if err != nil {
		o.declare = err.(*risor.Error)
		return o
	}
	t, err := env.ParseType(c.Conform.Type)
	if err != nil {
		o.declare = err.(*risor.Error)
		return o
	}
	var opts []risor.ConformOption
	if c.Conform.Limit != nil { // F4 9.2: the function's step limit
		opts = append(opts, risor.ConformSteps(*c.Conform.Limit))
	}
	ferr := risor.Conform(c.Conform.Value, t, opts...)
	if c.Conform.Max != nil {
		o.all = risor.ConformAll(c.Conform.Value, t, int(*c.Conform.Max), opts...)
	}
	if e, ok := ferr.(*risor.Error); ok && e.Diagnostics[0].Code == "steps-exceeded" {
		// F4 9.3 item 6: no run is made. With max, ConformAll gives that
		// one diagnostic (F8 6.4 step 1, 7.5 item 4).
		o.limit = e
		if c.Conform.Max != nil && (len(o.all) != 1 || o.all[0].Code != "steps-exceeded") {
			o.agree, o.why = false, "ConformAll does not end with the function's steps-exceeded alone"
		} else {
			o.agree = true
		}
		return o
	}
	o.conforms = ferr == nil
	if ferr != nil {
		d := ferr.(*risor.Error).Diagnostics[0]
		o.path, o.message = d.Path, d.Message
	}
	o.agree = true
	disagree := func(why string) {
		if o.agree {
			o.agree, o.why = false, why
		}
	}
	child, err := env.With(risor.Var("v", "any"))
	if err != nil {
		disagree("the child environment: " + err.Error())
		return o
	}
	run := func(src string) (any, risor.Usage, error) {
		x, err := risor.Parse(src)
		if err != nil {
			return nil, risor.Usage{}, err
		}
		p, err := child.Compile(x, risor.NoCheck)
		if err != nil {
			return nil, risor.Usage{}, err
		}
		return p.Measure(context.Background(), risor.Map{"v": c.Conform.Value})
	}
	av, au, aerr := run("v as " + c.Conform.Type)
	o.steps = au.Steps
	if aerr != nil {
		e, ok := aerr.(*risor.Error)
		if !ok || e.Diagnostics[0].Code != "not-conforming" {
			disagree("v as T: " + aerr.Error())
		} else {
			d := e.Diagnostics[0]
			if o.conforms {
				disagree("v as T fails where the function passes")
			} else if !value.Equal(d.Path, o.path) || d.Message != o.message {
				disagree("v as T: path or message differs from the function")
			}
		}
	} else if !o.conforms {
		disagree("v as T passes where the function fails")
	} else if !value.Equal(av, c.Conform.Value) {
		disagree("v as T gives another value")
	}
	iv, iu, ierr := run("v is " + c.Conform.Type)
	switch {
	case ierr != nil:
		disagree("v is T: " + ierr.Error())
	case iv != o.conforms:
		disagree("v is T gives " + fmt.Sprint(iv))
	case iu.Steps != au.Steps:
		disagree(fmt.Sprintf("v is T charges %d steps, v as T %d", iu.Steps, au.Steps))
	}
	return o
}

// runConform runs and compares a conform case (F4 9.2, 9.3).
func runConform(cr *caseRun) Result {
	c := cr.c
	o := doConform(cr.ctx.Base, c)
	cr.conf = &o
	e := c.Expect
	if o.declare != nil {
		return compareFailure(c, o.declare, nil, &stubState{}, &runOutcome{err: o.declare})
	}
	if o.limit != nil { // F4 9.3 item 6: the outcome alone
		r := compareFailure(c, o.limit, nil, &stubState{}, &runOutcome{err: o.limit})
		if !o.agree {
			r.Verdict = Fail
			r.Diffs = append(r.Diffs, Diff{"outcome", expectedOutcome(c), value.QuoteJSON(o.why)})
		}
		return r
	}
	if e.IsFailure() || c.NoExpect {
		return Result{Verdict: Fail, Diffs: []Diff{{"outcome", expectedOutcome(c), jsonForm(o.whole())}}}
	}
	r := e.Conform
	var diffs []Diff
	if !o.agree {
		diffs = append(diffs, Diff{"conforms", jsonForm(rawField(c, "conforms")), value.QuoteJSON(o.why)})
	}
	if r.Conforms != o.conforms {
		diffs = append(diffs, Diff{"conforms", strconv.FormatBool(r.Conforms), strconv.FormatBool(o.conforms)})
	}
	if r.HasPath && !value.Equal(r.Path, o.path) {
		diffs = append(diffs, Diff{"path", jsonForm(rawField(c, "path")), jsonForm(o.path)})
	}
	if r.Message != nil && *r.Message != o.message {
		diffs = append(diffs, Diff{"message", value.QuoteJSON(*r.Message), value.QuoteJSON(o.message)})
	}
	var list *Diff
	if c.Conform.Max != nil { // F8 7.5
		var agree *Diff
		agree, list = conformAllDiffs(c, o, o.all)
		if agree != nil {
			diffs = append([]Diff{*agree}, diffs...)
		}
	}
	if d := countDiff("steps", r.Steps, o.steps, rawField(c, "steps")); d != nil {
		diffs = append(diffs, *d)
	}
	if list != nil {
		diffs = append(diffs, *list)
	}
	if len(diffs) > 0 {
		return Result{Verdict: Fail, Diffs: diffs}
	}
	return Result{Verdict: Pass}
}

// declareNameCodes are the declare codes of a refused name (03-host 3.3.4
// item 4). A case that expects one does not compare further diagnostics.
var declareNameCodes = map[string]bool{"reserved-namespace": true, "bad-name": true, "name-clash": true}
