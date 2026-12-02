package runner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/bridge"
	"github.com/deepnoodle-ai/risor/go/v3/internal/casefile"
	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
	"github.com/deepnoodle-ai/risor/go/v3/internal/render"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// The additions of package F9 to the runner: the fixture test, runner
// cases, update mode, program case files and the report.

// Ctx is what the cases of a run share beyond the case file: the base
// environment, the host's variables, and update mode (F9 7.1).
type Ctx struct {
	// Base is the base environment; nil is the default environment.
	Base *risor.Env
	// Vars gives the variables a case does not supply.
	Vars risor.Vars
	// Update runs the cases in update mode (F9 4).
	Update bool
	// Context is the context of each run; nil is the background.
	Context context.Context
}

func (c *Ctx) context() context.Context {
	if c.Context == nil {
		return context.Background()
	}
	return c.Context
}

var defaultCtx = &Ctx{}

// caseRun is the state of one case across its runs.
type caseRun struct {
	ctx *Ctx
	c   *casefile.Case
	// tested is set once the fixture test is made (F9 2.2).
	tested bool
	// first is the outcome of the first run: the checked one, or the run
	// with the static rules alone under "check": false.
	first *runOutcome
	// forceRun takes the case through every stage (F9 4.4).
	forceRun bool
	conf     *conformOutcome
}

// vars are the case's variables, then the host's.
func (cr *caseRun) vars() risor.Vars {
	m := risor.Map(cr.c.Vars)
	if cr.ctx.Vars == nil {
		return m
	}
	return layered{m, cr.ctx.Vars}
}

type layered struct {
	top  risor.Map
	base risor.Vars
}

func (l layered) Var(name string) (any, bool) {
	if v, ok := l.top[name]; ok {
		return v, true
	}
	return l.base.Var(name)
}

// runOutcome is what one run of a case gave (F9 1.1).
type runOutcome struct {
	checked bool
	env     *risor.Env
	err     *risor.Error
	cr      *risor.CheckResult
	v       any
	ran     bool
	usage   risor.Usage
}

// whole is the outcome with the fields of an expect written whole (4.4).
func (o *runOutcome) whole() any {
	if o.err != nil {
		return failureData(o.err)
	}
	m := map[string]any{}
	if o.cr != nil {
		m["type"] = o.cr.Type.String()
	}
	if o.ran {
		m["value"] = o.v
		m["steps"] = float64(o.usage.Steps)
		m["allocated"] = float64(o.usage.Allocated)
	}
	return m
}

// wholeColumns are the columns a failure written whole has (4.4).
var wholeColumns = map[string][]string{
	"declare": {"code"},
	"parse":   {"code", "span", "message"},
	"check":   {"code", "class", "span", "message"},
	"run":     {"code", "class", "span", "path", "message", "data"},
}

func columns(names ...string) map[string]bool {
	m := map[string]bool{}
	for _, n := range names {
		m[n] = true
	}
	return m
}

func failureData(err *risor.Error) map[string]any {
	ph := string(err.Phase())
	return map[string]any{"phase": ph, "diagnostics": diagsData(err.Diagnostics, columns(wholeColumns[ph]...), ph)}
}

// expectedColumns are code and every field some expected diagnostic has.
func expectedColumns(c *casefile.Case) map[string]bool {
	cols := map[string]bool{"code": true}
	for _, d := range c.Expect.Diagnostics {
		if d.Class != nil {
			cols["class"] = true
		}
		if d.Span != nil || d.SpanNull {
			cols["span"] = true
		}
		if d.HasPath {
			cols["path"] = true
		}
		if d.Message != nil {
			cols["message"] = true
		}
		if d.HasData {
			cols["data"] = true
		}
		if d.Trace != nil {
			cols["trace"] = true
		}
	}
	return cols
}

// diagsData writes the diagnostics a phase writes, with the columns given
// that each one has (4.4).
func diagsData(ds []risor.Diagnostic, cols map[string]bool, phase string) []any {
	if (phase == "parse" || phase == "run" || phase == "declare") && len(ds) > 1 {
		ds = ds[:1]
	}
	out := make([]any, 0, len(ds))
	for _, d := range ds {
		m := map[string]any{"code": d.Code}
		limit := diag.LimitCodes[d.Code]
		if cols["class"] && d.Class != "" {
			m["class"] = d.Class
		}
		if cols["span"] && d.Span != nil && !limit {
			m["span"] = spanData(*d.Span)
		}
		if cols["path"] && d.Code == "not-conforming" {
			m["path"] = append([]any{}, d.Path...)
		}
		if cols["message"] && d.Phase != diag.PhaseDeclare {
			m["message"] = d.Message
		}
		if cols["data"] && d.Code == "failed" && d.HasData {
			m["data"] = d.Data
		}
		if cols["trace"] && d.Phase == diag.PhaseRun && !limit {
			tr := make([]any, len(d.Trace))
			for i, t := range d.Trace {
				var idx any
				if t.Index >= 0 {
					idx = float64(t.Index)
				}
				tr[i] = map[string]any{"index": idx, "name": t.Name, "span": spanData(t.Span)}
			}
			m["trace"] = tr
		}
		out = append(out, m)
	}
	return out
}

func spanData(s diag.Span) []any {
	a := s.Array()
	return []any{float64(a[0]), float64(a[1]), float64(a[2]), float64(a[3])}
}

func sitesData(ss []risor.Site) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = map[string]any{"class": s.Class, "span": spanData(s.Span)}
	}
	return out
}

func sameSites(want []casefile.Site, got []risor.Site) bool {
	if len(want) != len(got) {
		return false
	}
	for i := range want {
		if want[i].Class != got[i].Class || want[i].Span != got[i].Span.Array() {
			return false
		}
	}
	return true
}

// jsonForm writes a value in its JSON form (F9 1.1): a value of the
// language, or of a case file. An opaque value is written as a case file
// writes one.
//
// A run can build, for a few units, a value whose parts are shared and
// whose form is larger than any memory, and the runner writes values a run
// gave into its reports. So the form is written up to the size of the
// default text limit (03-host.md 3.2.4 item 1) and no further: a larger
// one is the words of 6.2 item 4. A value of a case is written by
// valueForm, under the case's own limit.
func jsonForm(v any) string {
	s, ok := formWithin(v, defaultRoom)
	if !ok {
		return tooLarge
	}
	return s
}

// tooLarge stands, in a report, for a value too large to write (6.2 item
// 4): the words, with no quotation marks.
const tooLarge = "a value too large to write"

// defaultRoom is the most weight the form of a value may have under the
// default text limit, 1,000,000.
const defaultRoom = 64*1_000_000 + 63

// caseRoom is the most weight the form of a value of the case may have: the
// room of its text limit, its jsonLimit or the default (6.2 item 4). It is
// -1 for a limit so large that no form in memory reaches it.
func caseRoom(c *casefile.Case) int64 {
	if c == nil || c.JSONLimit == nil {
		return defaultRoom
	}
	if l := *c.JSONLimit; l <= (math.MaxInt64-63)/64 {
		return 64*l + 63
	}
	return -1
}

// valueForm writes a value of the case's run for a report: its JSON form,
// or the words of 6.2 item 4 when the size of the form passes the case's
// text limit. The writer stops at the limit.
func valueForm(c *casefile.Case, v any) string {
	s, ok := formWithin(v, caseRoom(c))
	if !ok {
		return tooLarge
	}
	return s
}

// fits reports whether the form of v is within the case's text limit and
// nests no deeper than maxFormDepth. It weighs the form and does not make
// it.
func fits(c *casefile.Case, v any) bool {
	f := formWriter{room: caseRoom(c), maxDepth: maxFormDepth}
	return f.write(v)
}

// formWithin is the JSON form of v, or false when its weight (02-evaluation.md
// 4) passes room, -1 for none, or it nests deeper than maxFormDepth. The
// writer stops there.
func formWithin(v any, room int64) (string, bool) {
	var b strings.Builder
	f := formWriter{b: &b, room: room, maxDepth: maxFormDepth}
	if !f.write(v) {
		return "", false
	}
	return b.String(), true
}

// wholeForm writes m, an expect or a report the runner made, whole. The
// values of a run in m passed fits, and m holds them at most wrapDepth
// levels down, so it fails only for a value that changed since.
func wholeForm(m any) (string, bool) {
	var b strings.Builder
	f := formWriter{b: &b, room: -1, maxDepth: maxFormDepth + wrapDepth}
	if !f.write(m) || b.Len() == 0 {
		return "", false
	}
	return b.String(), true
}

// formWriter writes a form, or with no builder only weighs it. w is the
// weight written; room the most it may reach, or -1. depth is the nesting
// of the value being written, and maxDepth the most it may reach.
type formWriter struct {
	b        *strings.Builder
	w, room  int64
	depth    int
	maxDepth int
}

// maxFormDepth is the deepest a value of a run can be under the largest
// depth limit (03-host.md 3.6.1). A host value deeper than that, or one
// that holds itself, is too large to write.
const maxFormDepth = 400

// wrapDepth is the most levels an expect or a report puts around a value of
// a run: an expect's value is 1 down, the data of its diagnostic 3 (the
// list, the diagnostic, data).
const wrapDepth = 3

// fit reports whether n more units of weight fit, and counts them.
func (f *formWriter) fit(n int64) bool {
	if f.room >= 0 {
		if n > f.room-f.w {
			return false
		}
		f.w += n
	}
	return true
}

// put writes s, whose weight is n, or reports that it does not fit.
func (f *formWriter) put(s string, n int64) bool {
	if !f.fit(n) {
		return false
	}
	if f.b != nil {
		f.b.WriteString(s)
	}
	return true
}

func (f *formWriter) ascii(s string) bool { return f.put(s, int64(len(s))) }

// quoted writes the JSON form of a string or a key, raw as the host has
// it. Its length is tested first, without a pass over its bytes: a string
// weighs at least a third of its bytes, and making it valid UTF-8 makes it
// no shorter. Then it is made valid, and that form is weighed, by a pass
// that stops at the room left, and written.
func (f *formWriter) quoted(raw string) bool {
	if f.room >= 0 && (int64(len(raw))+2)/3+2 > f.room-f.w {
		return false
	}
	s := value.Valid(raw)
	if f.room >= 0 {
		w, _, ok := value.EscapedWeightTo(s, f.room-f.w-2)
		if !ok || !f.fit(2+w) {
			return false
		}
	}
	if f.b != nil {
		f.b.WriteByte('"')
		value.WriteEscaped(f.b, s)
		f.b.WriteByte('"')
	}
	return true
}

// number writes a number. A whole number of fewer than 16 digits is
// written as its digits, which is its form, without a string made for it.
func (f *formWriter) number(x float64) bool {
	if x == math.Trunc(x) && math.Abs(x) < 1e15 {
		var buf [24]byte
		d := strconv.AppendInt(buf[:0], int64(x), 10)
		if !f.fit(int64(len(d))) {
			return false
		}
		if f.b != nil {
			f.b.Write(d)
		}
		return true
	}
	return f.ascii(value.FormatNumber(x))
}

func (f *formWriter) write(v any) bool {
	if o, ok := v.(casefile.OpaqueValue); ok {
		s := fmt.Sprintf(`{"$opaque":{"id":%d,"type":%s}}`, o.ID, value.QuoteJSON(o.Type))
		return f.put(s, value.Weight(s))
	}
	switch x := v.(type) {
	case int:
		return f.ascii(strconv.Itoa(x))
	case int64:
		return f.ascii(strconv.FormatInt(x, 10))
	}
	// A string is read raw: quoted tests its length before its bytes.
	v, _ = value.ReadRaw(v)
	if k := value.KindOf(v); k == value.List || k == value.Map {
		if f.depth >= f.maxDepth {
			return false
		}
		f.depth++
		defer func() { f.depth-- }()
	}
	switch value.KindOf(v) {
	case value.Null:
		return f.ascii("null")
	case value.Bool:
		return f.ascii(strconv.FormatBool(v.(bool)))
	case value.Number:
		return f.number(v.(float64))
	case value.String:
		return f.quoted(v.(string))
	case value.List:
		if !f.ascii("[") {
			return false
		}
		for i, n := 0, value.Len(v); i < n; i++ {
			if i > 0 && !f.ascii(",") {
				return false
			}
			if !f.write(value.At(v, i)) {
				return false
			}
		}
		return f.ascii("]")
	case value.Map:
		// Each entry is at least four characters and its key, which weighs
		// at least a third of its bytes: a map that cannot fit stops before
		// its keys are sorted, which compares them.
		if !f.ascii("{") || (f.room >= 0 && int64(value.Len(v)) > (f.room-f.w)/4) {
			return false
		}
		if f.room >= 0 {
			var lb int64
			value.ForEachKey(v, func(k string) { lb += 4 + (int64(len(k))+2)/3 })
			if lb > f.room-f.w {
				return false
			}
		}
		for i, k := range value.KeysValid(v) {
			if i > 0 && !f.ascii(",") {
				return false
			}
			x, _ := value.Get(v, k)
			if !f.quoted(k) || !f.ascii(":") || !f.write(x) {
				return false
			}
		}
		return f.ascii("}")
	case value.OpaqueKind:
		s := fmt.Sprintf(`{"$opaque":{"id":0,"type":%s}}`, value.QuoteJSON(value.OpaqueTypeName(v)))
		return f.put(s, value.Weight(s))
	}
	return f.ascii("null")
}

// form is the JSON form of the outcome for a report. A value too large to
// write is left out, and the outcome has "large": true instead, as the line
// of the outcome command has it (6.2 item 4, suite/README.md).
func (o *runOutcome) form(c *casefile.Case) string {
	w := o.whole()
	m, ok := w.(map[string]any)
	if !ok {
		return jsonForm(w)
	}
	if v, has := m["value"]; has && !fits(c, v) {
		delete(m, "value")
		m["large"] = true
	}
	return failureForm(c, m)
}

// boundData bounds the data of each diagnostic a report writes (6.2 item
// 4: another value of a run is bounded the same way). Data whose form
// passes the case's text limit is left out, and the diagnostic has
// "large": true in its place, as an outcome has for its value.
func boundData(c *casefile.Case, ds []any) {
	for _, d := range ds {
		if m, ok := d.(map[string]any); ok {
			if x, has := m["data"]; has && !fits(c, x) {
				delete(m, "data")
				m["large"] = true
			}
		}
	}
}

// failureForm writes a report's outcome or failure, m, with the data of
// its diagnostics bounded. The values of a run left in m are within the
// case's text limit, and its other parts are as large as values the run
// holds: it is written whole.
func failureForm(c *casefile.Case, m map[string]any) string {
	ds, _ := m["diagnostics"].([]any)
	boundData(c, ds)
	if s, ok := wholeForm(m); ok {
		return s
	}
	return tooLarge
}

// diagsForm writes a report's list of diagnostics, with their data bounded.
func diagsForm(c *casefile.Case, ds []any) string {
	boundData(c, ds)
	if s, ok := wholeForm(ds); ok {
		return s
	}
	return tooLarge
}

// stubType is a stub's signature text: its own, or the base's (03-host.md
// 3.10.4).
func stubType(base *risor.Env, name string, s *casefile.Stub) string {
	if s.Type != nil {
		return *s.Type
	}
	if base != nil {
		if t, ok := bridge.FuncText(base, name); ok {
			return t
		}
	}
	return ""
}

const noBangMessage = "the signature has no !, so the stub may not return an error"

// fixtures is the fixture test of F9 2: the first fixture that fails, its
// place with the conformance path, and the message.
func fixtures(env *risor.Env, c *casefile.Case) ([]any, string, bool) {
	vars, funcs, methods := bridge.EnvTypes(env)
	keys := make([]string, 0, len(c.Vars))
	for k := range c.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t := vars[k]
		if t == nil {
			continue
		}
		if p, msg, ok := eval.Conform(c.Vars[k], t); !ok {
			return append([]any{"vars", k}, p...), msg, true
		}
	}
	// F14 10.2: each host fact whose members vars all supplies.
	for i, f := range c.Facts {
		all, nulls := true, 0
		for _, m := range f {
			v, ok := c.Vars[m]
			if !ok {
				all = false
				break
			}
			if v == nil {
				nulls++
			}
		}
		if all && len(f) > 0 && nulls == len(f) {
			return []any{"facts", float64(i)}, "at least one of " + strings.Join(f, ", ") + " must not be null", true
		}
	}
	rows := func(kind string, names []string, stubs map[string]*casefile.Stub, sig func(string) *types.Sig) ([]any, string, bool) {
		sort.Strings(names)
		for _, n := range names {
			s := sig(n)
			if s == nil {
				continue
			}
			res := anyVars(s.Result)
			for i, row := range stubs[n].Calls {
				place := []any{kind, n, "calls", float64(i)}
				if row.HasError() {
					if !s.Fails {
						return append(place, "error"), noBangMessage, true
					}
					continue
				}
				if p, msg, ok := eval.Conform(row.Result, res); !ok {
					return append(append(place, "result"), p...), msg, true
				}
			}
		}
		return nil, "", false
	}
	fn := make([]string, 0, len(c.Functions))
	for k := range c.Functions {
		fn = append(fn, k)
	}
	if p, m, bad := rows("functions", fn, c.Functions, func(n string) *types.Sig { return funcs[n] }); bad {
		return p, m, bad
	}
	mn := make([]string, 0, len(c.Methods))
	for k := range c.Methods {
		mn = append(mn, k)
	}
	return rows("methods", mn, c.Methods, func(n string) *types.Sig {
		t, m, _ := strings.Cut(n, ".")
		return methods[t][m]
	})
}

// anyVars replaces each type variable of t by any (F9 2.1 item 5).
func anyVars(t *types.Type) *types.Type {
	vs := map[string]bool{}
	types.VarsIn(t, vs)
	if len(vs) == 0 {
		return t
	}
	sol := map[string]*types.Type{}
	for v := range vs {
		sol[v] = types.Any
	}
	return types.Subst(t, sol)
}

// renderPath is the path text of a list of keys and indexes (F9 1.1).
func renderPath(p []any) string { return render.Path(p) }

// Report is the lines of F9 6.1 for the results of one file's cases.
func Report(rs []Result) string {
	var b strings.Builder
	for _, r := range rs {
		reportCase(&b, r)
	}
	return b.String()
}

// CaseReport is the lines of F9 6.1 for one case.
func CaseReport(r Result) string {
	var b strings.Builder
	reportCase(&b, r)
	return b.String()
}

func reportCase(b *strings.Builder, r Result) {
	name := render.Visible(r.Case)
	switch {
	case r.FileInvalid:
		b.WriteString("  INVALID\n    " + render.Visible(r.Reason) + "\n")
	case r.Updated:
		b.WriteString("  UPDATED " + name + "\n")
	case r.Verdict == Fail:
		b.WriteString("  FAIL " + name + "\n")
		for _, d := range r.Diffs {
			if d.Name == "functions" {
				b.WriteString("    functions: no row of " + d.Expected + " matches " + d.Found + "\n")
				continue
			}
			b.WriteString("    " + d.Name + ": expected " + d.Expected + ", found " + d.Found + "\n")
		}
	case r.Verdict == Invalid:
		b.WriteString("  INVALID " + name + "\n")
		if r.Fixture != nil {
			b.WriteString("    fixture " + renderPath(r.Fixture) + ": " + render.Visible(r.Message) + "\n")
		} else if r.Reason != "" {
			b.WriteString("    " + render.Visible(r.Reason) + "\n")
		}
	case r.Verdict == Skip:
		b.WriteString("  SKIP " + name + ": " + render.Visible(r.Reason) + "\n")
	}
}

// LoadProgram loads a program case file (F9 5.2): parse, check in the
// default environment, run, and read the value as the JSON of a case file.
func LoadProgram(text []byte, path string, o casefile.Options) (*casefile.File, error) {
	invalid := func(err error) error {
		var e *risor.Error
		if errors.As(err, &e) {
			return &casefile.InvalidError{Path: path, Reason: strings.TrimSuffix(risor.RenderLine(e.Diagnostics), "\n")}
		}
		return &casefile.InvalidError{Path: path, Reason: err.Error()}
	}
	x, err := risor.Parse(string(text))
	if err != nil {
		return nil, invalid(err)
	}
	// The check deadline is off, as in each environment a runner builds
	// (05-types.md 20.8 item 5).
	env, err := risor.NewEnv(risor.Limits{CheckDeadline: risor.NoLimit})
	if err != nil {
		return nil, invalid(err)
	}
	prog, err := env.Compile(x)
	if err != nil {
		return nil, invalid(err)
	}
	v, err := prog.Run(context.Background(), nil)
	if err != nil {
		return nil, invalid(err)
	}
	// F9 5.2 item 4 (R437): bound the value by the JSONText default text limit
	// (1,000,000 units = 64,000,063 UTF-16 code units) before expanding any
	// shared structure in toData.
	lw := &lineWriter{room: defaultRoom, maxDepth: casefile.MaxDepth, memo: map[shared]weighed{}}
	if !lw.value(v) {
		if lw.depthExceeded {
			return nil, &casefile.InvalidError{Path: path, Reason: fmt.Sprintf("the value nests deeper than %d levels", casefile.MaxDepth)}
		}
		return nil, &casefile.InvalidError{Path: path, Reason: "the value exceeds the text limit"}
	}
	raw, err := toData(v, 1)
	if err != nil {
		return nil, &casefile.InvalidError{Path: path, Reason: err.Error()}
	}
	return casefile.FromValueWith(raw, path, o)
}

// toData reads a value of the language as JSON data (F9 5.3).
func toData(v any, depth int) (any, error) {
	v, _ = value.Read(v)
	switch value.KindOf(v) {
	case value.List, value.Map:
		if depth > casefile.MaxDepth {
			return nil, fmt.Errorf("the value nests deeper than %d levels", casefile.MaxDepth)
		}
	}
	switch value.KindOf(v) {
	case value.Null, value.Bool, value.String:
		return v, nil
	case value.Number:
		f := v.(float64)
		if f == 0 {
			f = 0
		}
		return f, nil
	case value.List:
		n := value.Len(v)
		out := make([]any, n)
		for i := 0; i < n; i++ {
			x, err := toData(value.At(v, i), depth+1)
			if err != nil {
				return nil, err
			}
			out[i] = x
		}
		return out, nil
	case value.Map:
		out := map[string]any{}
		for _, k := range value.KeysValid(v) {
			x, _ := value.Get(v, k)
			d, err := toData(x, depth+1)
			if err != nil {
				return nil, err
			}
			out[value.Valid(k)] = d
		}
		return out, nil
	}
	return nil, fmt.Errorf("the value holds a %s, which a case file cannot hold", value.KindOf(v))
}

// LoadedFile is a case file read for a run, with its text when it has one.
type LoadedFile struct {
	File *casefile.File
	// Text is the file's text, for update mode; nil for data.
	Text []byte
	// Program is set for a program case file, which update never writes.
	Program bool
}

// RunLoaded runs the cases of a loaded file. selected, when not nil,
// reports whether a case is run (F9 8.1 --run); a case not run has no
// result.
func RunLoaded(ctx *Ctx, lf *LoadedFile, selected func(name string) bool) []Result {
	saved := CheckedOnly
	CheckedOnly = false
	defer func() { CheckedOnly = saved }()
	run := ctx
	if lf.Program && ctx.Update {
		cp := *ctx
		cp.Update = false
		run = &cp
	}
	var out []Result
	for _, c := range lf.File.Cases {
		if selected != nil && !selected(c.Name) {
			continue
		}
		out = append(out, RunCaseWith(run, c))
	}
	return out
}

// UpdatedText is the text update mode writes for a file (F9 4.5), and
// whether it writes one: only when a case is updated.
func UpdatedText(lf *LoadedFile, rs []Result) ([]byte, bool, error) {
	if lf.Program || lf.Text == nil {
		return nil, false, nil
	}
	byName := map[string]Result{}
	any := false
	for _, r := range rs {
		if r.Updated {
			byName[r.Case] = r
			any = true
		}
	}
	if !any {
		return nil, false, nil
	}
	spans, err := casefile.CaseSpans(lf.Text)
	if err != nil {
		return nil, false, err
	}
	if len(spans) != len(lf.File.Cases) {
		return nil, false, fmt.Errorf("the text has %d cases, the file %d", len(spans), len(lf.File.Cases))
	}
	text := append([]byte{}, lf.Text...)
	for i := len(spans) - 1; i >= 0; i-- {
		r, ok := byName[lf.File.Cases[i].Name]
		if !ok {
			continue
		}
		sp := spans[i]
		var piece []byte
		var start, end int
		if sp.ExpectStart >= 0 {
			start, end, piece = sp.ExpectStart, sp.ExpectEnd, []byte(r.NewExpect)
		} else {
			start, end, piece = sp.LastEnd, sp.LastEnd, []byte(`, "expect": `+r.NewExpect)
		}
		text = append(text[:start], append(piece, text[end:]...)...)
	}
	return text, true, nil
}

// innerRun reads and runs the inner file of a runner case (F9 3.2). err
// is set when the inner file is invalid.
func innerRun(ctx *Ctx, c *casefile.Case) (*LoadedFile, []Result, error) {
	path := filepath.Join(c.Dir, "runner-case.json")
	opts := casefile.Options{Update: c.Update && !c.Program}
	if ctx.Base != nil {
		opts.BaseVar, opts.BaseFunc = BaseNames(ctx.Base)
	}
	lf := &LoadedFile{Program: c.Program}
	var err error
	switch {
	case c.RunnerText != nil && c.Program:
		lf.Text = []byte(*c.RunnerText)
		lf.File, err = LoadProgram(lf.Text, path, opts)
	case c.RunnerText != nil:
		lf.Text = []byte(*c.RunnerText)
		lf.File, err = casefile.ParseWith(lf.Text, path, opts)
	default:
		lf.File, err = casefile.FromValueWith(c.Runner, path, opts)
	}
	if err != nil {
		return nil, nil, err
	}
	inner := &Ctx{Base: ctx.Base, Vars: ctx.Vars, Update: c.Update, Context: ctx.Context}
	return lf, RunLoaded(inner, lf, nil), nil
}

// RunnerText is the text of a runner case's inner file after update mode
// (F9 3.3): its text unchanged when nothing is written.
func RunnerText(lf *LoadedFile, rs []Result) string {
	text, written, err := UpdatedText(lf, rs)
	if err != nil {
		return "an error: " + err.Error()
	}
	if written {
		return string(text)
	}
	return string(lf.Text)
}

// runRunner runs a runner case (F9 3).
func runRunner(ctx *Ctx, c *casefile.Case) Result {
	re := c.Expect.Runner
	lf, rs, err := innerRun(ctx, c)
	invalid := err != nil
	if invalid != re.Invalid {
		found := "a valid file"
		if invalid {
			found = value.QuoteJSON(err.Error())
		}
		return Result{Verdict: Fail, Diffs: []Diff{{"invalid", strconv.FormatBool(re.Invalid), found}}}
	}
	if invalid {
		return Result{Verdict: Pass}
	}
	var diffs []Diff
	if !verdictsMatch(re.Verdicts, rs) {
		diffs = append(diffs, Diff{"verdicts", expVerdictsForm(re.Verdicts), verdictsForm(rs)})
	}
	if re.Report != nil {
		if got := Report(rs); got != *re.Report {
			diffs = append(diffs, Diff{"report", value.QuoteJSON(*re.Report), value.QuoteJSON(got)})
		}
	}
	if re.Text != nil {
		if got := RunnerText(lf, rs); got != *re.Text {
			diffs = append(diffs, Diff{"text", value.QuoteJSON(*re.Text), value.QuoteJSON(got)})
		}
	}
	if len(diffs) > 0 {
		return Result{Verdict: Fail, Diffs: diffs}
	}
	return Result{Verdict: Pass}
}

// BaseNames reports what a base environment declares.
func BaseNames(base *risor.Env) (vars, funcs func(string) bool) {
	vs, fs, ms := bridge.EnvTypes(base)
	vars = func(n string) bool { _, ok := vs[n]; return ok }
	funcs = func(n string) bool {
		if _, ok := fs[n]; ok {
			return true
		}
		if t, m, ok := strings.Cut(n, "."); ok {
			_, ok := ms[t][m]
			return ok
		}
		return false
	}
	return vars, funcs
}

func verdictsMatch(want []casefile.ExpVerdict, got []Result) bool {
	if len(want) != len(got) {
		return false
	}
	for i, w := range want {
		g := got[i]
		if w.Name != g.Case || w.Status != g.Status() {
			return false
		}
		if w.Differs != nil {
			names := make([]string, len(g.Diffs))
			for j, d := range g.Diffs {
				names[j] = d.Name
			}
			if strings.Join(names, "\x00") != strings.Join(w.Differs, "\x00") || len(names) != len(w.Differs) {
				return false
			}
		}
		if w.Fixture != nil && !value.Equal(w.Fixture, g.Fixture) {
			return false
		}
		if w.Message != nil && *w.Message != g.Message {
			return false
		}
	}
	return true
}

func expVerdictsForm(vs []casefile.ExpVerdict) string {
	out := make([]any, len(vs))
	for i, v := range vs {
		m := map[string]any{"name": v.Name, "status": v.Status}
		if v.Differs != nil {
			ds := make([]any, len(v.Differs))
			for j, d := range v.Differs {
				ds[j] = d
			}
			m["differs"] = ds
		}
		if v.Fixture != nil {
			m["fixture"] = v.Fixture
		}
		if v.Message != nil {
			m["message"] = *v.Message
		}
		out[i] = m
	}
	return jsonForm(out)
}

func verdictsForm(rs []Result) string {
	out := make([]any, len(rs))
	for i, r := range rs {
		m := map[string]any{"name": r.Case, "status": r.Status()}
		if r.Verdict == Fail && !r.Updated {
			ds := make([]any, len(r.Diffs))
			for j, d := range r.Diffs {
				ds[j] = d.Name
			}
			m["differs"] = ds
		}
		if r.Fixture != nil {
			m["fixture"] = r.Fixture
			m["message"] = r.Message
		}
		out[i] = m
	}
	return jsonForm(out)
}
