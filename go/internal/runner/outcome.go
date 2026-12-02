package runner

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/casefile"
	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// Outcome runs one case and writes the line of the outcome command of the
// differential fuzzer: one JSON object with name, phase, value or diagnostics, and usage.
// Every expect is ignored, and every case that gets as far is run. A program
// that checks has its type and sites after its name (stage S4).
func Outcome(c *casefile.Case) string {
	// F2 4.8: the report is the last field, for every case whose text
	// parses. An analysis case has name, phase and analysis.
	if c.Tools != nil { // F12 7.7
		return toolsLine(c)
	}
	var x *risor.Expr
	var perr error
	if c.Conform == nil {
		x, perr = parseCase(c)
	}
	if c.Expect != nil && c.Expect.Analysis != nil {
		var b strings.Builder
		b.WriteString(`{"name":` + value.QuoteJSON(c.Name))
		if perr != nil {
			d := perr.(*risor.Error).Diagnostics[0]
			fmt.Fprintf(&b, `,"phase":"parse","diagnostics":[{"code":%s,"span":%s,"message":%s}]}`, value.QuoteJSON(d.Code), spanOrNull(d.Span), value.QuoteJSON(d.Message))
			return b.String()
		}
		b.WriteString(`,"phase":null,"analysis":` + x.Analyze().JSON() + "}")
		return b.String()
	}
	if c.Conform != nil {
		return conformLine(c)
	}
	if c.Expect != nil && c.Expect.Runner != nil { // F9 9.4
		return runnerLine(c)
	}
	if c.Render != nil { // F8 8: name, then the three forms
		r := c.Render
		detail := risor.RenderDetail(r.Diagnostics)
		if r.Source != nil {
			detail = risor.RenderDetail(r.Diagnostics, *r.Source)
		}
		return `{"name":` + value.QuoteJSON(c.Name) + `,"line":` + value.QuoteJSON(risor.RenderLine(r.Diagnostics)) +
			`,"detail":` + value.QuoteJSON(detail) + `,"json":` + value.QuoteJSON(risor.RenderJSON(r.Diagnostics)) + "}"
	}
	line := outcome(c, x, perr)
	if perr == nil {
		line = line[:len(line)-1] + `,"analysis":` + x.Analyze().JSON() + "}"
	}
	return line
}

// spanOrNull writes a span as a JSON array, or null when there is none, as
// for source-too-large (01-language.md 2.1).
func spanOrNull(s *risor.Span) string {
	if s == nil {
		return "null"
	}
	a := s.Array()
	return fmt.Sprintf("[%d,%d,%d,%d]", a[0], a[1], a[2], a[3])
}

// outcome is the line of a case whose text Outcome parsed already: x, or
// the error perr.
func outcome(c *casefile.Case, x *risor.Expr, perr error) string {
	var b strings.Builder
	b.WriteString(`{"name":`)
	b.WriteString(value.QuoteJSON(c.Name))
	st := &stubState{}
	fail := func(err error, u *risor.Usage) string {
		e := err.(*risor.Error)
		ph := string(e.Phase())
		b.WriteString(`,"phase":` + value.QuoteJSON(ph) + `,"diagnostics":[`)
		ds := e.Diagnostics
		if ph == "parse" {
			ds = ds[:1]
		}
		if ph == "declare" {
			ds = append([]risor.Diagnostic(nil), ds...)
			sort.Slice(ds, func(i, j int) bool { return ds[i].Code < ds[j].Code })
		}
		for i, d := range ds {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"code":` + value.QuoteJSON(d.Code))
			if ph != "declare" {
				b.WriteString(`,"span":`)
				if d.Span != nil && !diag.LimitCodes[d.Code] {
					a := d.Span.Array()
					fmt.Fprintf(&b, "[%d,%d,%d,%d]", a[0], a[1], a[2], a[3])
				} else {
					b.WriteString("null")
				}
			}
			if ph == "run" {
				b.WriteString(`,"class":`)
				if d.Class != "" {
					b.WriteString(value.QuoteJSON(d.Class))
				} else {
					b.WriteString("null")
				}
				b.WriteString(`,"message":` + value.QuoteJSON(d.Message))
				if d.Span == nil && d.Code == "not-conforming" { // F10 10.4: step 5a; F16 12.5: entry conformance
					b.WriteString(`,"path":`)
					writeJSON(&b, d.Path)
				}
				if !(c.Load && d.Span == nil && d.Code == "not-conforming") && !diag.LimitCodes[d.Code] { // F8 8; F10 10.4 keeps load path-only
					b.WriteString(`,"trace":[`)
					for j, t := range d.Trace {
						if j > 0 {
							b.WriteByte(',')
						}
						a := t.Span.Array()
						fmt.Fprintf(&b, `{"span":[%d,%d,%d,%d],"name":%s,"index":`, a[0], a[1], a[2], a[3], value.QuoteJSON(t.Name))
						if t.Index < 0 {
							b.WriteString("null}")
						} else {
							fmt.Fprintf(&b, "%d}", t.Index)
						}
					}
					b.WriteByte(']')
				}
			} else if ph == "parse" || ph == "check" { // F8 8
				b.WriteString(`,"message":` + value.QuoteJSON(d.Message))
			}
			b.WriteByte('}')
		}
		b.WriteByte(']')
		// A declare failure did not reach a run, and a limit failure has no fixed usage.
		if u != nil && ph != "declare" && !(ph == "run" && diag.LimitCodes[ds[0].Code]) {
			fmt.Fprintf(&b, `,"steps":%d,"units":%d`, u.Steps, u.Allocated)
		}
		b.WriteByte('}')
		return b.String()
	}
	env, err := buildEnv(nil, c, st)
	if err != nil {
		return fail(err, nil)
	}
	if c.Schemas != nil || c.Types != nil || c.Facts != nil { // F14 10.4
		// F1 7.4: after name, before type.
		if d, err := env.Describe(); err == nil {
			b.WriteString(`,"description":`)
			b.Write(d)
		}
	}
	if perr != nil {
		return fail(perr, nil)
	}
	var opts []risor.CheckOption
	unchecked := c.Check != nil && !*c.Check
	if unchecked {
		// "check": false (03-host.md 3.10.8 item 5): compiled without a check; no type and no sites.
		opts = append(opts, risor.NoCheck)
	}
	if c.Returns != nil {
		if *c.Returns == "condition" {
			opts = append(opts, risor.Condition)
		} else {
			opts = append(opts, risor.Expect(*c.Returns))
		}
	} else if rs := c.ReturnsSchema; rs != nil {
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
	if !unchecked {
		cr, err := env.Check(x, opts...)
		if err != nil {
			return fail(err, nil)
		}
		b.WriteString(`,"type":` + value.QuoteJSON(cr.Type.String()) + `,"sites":[`)
		for i, st := range cr.Sites {
			if i > 0 {
				b.WriteByte(',')
			}
			a := st.Span.Array()
			fmt.Fprintf(&b, `{"class":%s,"span":[%d,%d,%d,%d]}`, value.QuoteJSON(st.Class), a[0], a[1], a[2], a[3])
		}
		b.WriteByte(']')
	}
	prog, err := env.Compile(x, opts...)
	if err != nil {
		return fail(err, nil)
	}
	var v any
	var u risor.Usage
	if c.Entry != nil {
		if c.HasInput {
			v, u, err = prog.CallRecordMeasure(context.Background(), *c.Entry, c.Input, risor.Map(c.Vars))
		} else {
			v, u, err = prog.CallMeasure(context.Background(), *c.Entry, c.Args, risor.Map(c.Vars))
		}
	} else {
		v, u, err = prog.Measure(context.Background(), risor.Map(c.Vars))
	}
	if err != nil {
		return fail(err, &u)
	}
	if c.Load { // F10 10.2 item 4
		t, err := resultType(env, c)
		if err == nil {
			err = risor.Conform(v, t)
		}
		if err != nil {
			return fail(err, &u)
		}
	}
	b.WriteString(`,"phase":null`)
	// suite/README.md, item 4 of the lines: a value whose text passes the
	// text limit is not written. The writer stops at the limit, so a value
	// too large for memory is never walked whole.
	limit := int64(1_000_000) // the default of 03-host.md 3.2.4 item 1
	if c.JSONLimit != nil {
		limit = *c.JSONLimit
	}
	// The value is weighed first, and written only when it fits: a value
	// that shares its parts weighs each shared part once (weigher).
	room := 64*limit + 63
	var vb strings.Builder
	if (&lineWriter{room: room, memo: map[shared]weighed{}}).value(v) &&
		(&lineWriter{b: &vb, room: room}).value(v) {
		b.WriteString(`,"value":`)
		b.WriteString(vb.String())
	} else {
		b.WriteString(`,"large":true`)
	}
	fmt.Fprintf(&b, `,"steps":%d,"units":%d}`, u.Steps, u.Allocated)
	return b.String()
}

func writeJSON(b *strings.Builder, v any) {
	(&lineWriter{b: b, room: -1}).value(v)
}

// lineWriter writes a value as a line writes it, and counts its weight as
// the JSON text function does (03-host.md 3.2.4), an opaque value as the
// text written for it. It stops when the weight passes room (-1 for none).
//
// With memo and no b it weighs the value and writes nothing. A list or map
// of the language's own (a []any or a map[string]any) that the value holds
// in more than one place is weighed once: its text is the same in each
// place, so the memo keeps its weight and the depth it nests to, and each
// other place adds them. A value of 30 levels that each hold the level
// below twice is then weighed in 30 steps, where its text is gigabytes.
type lineWriter struct {
	b       *strings.Builder
	w, room int64
	depth   int // the nesting of the value being written
	// maxDepth is the most nesting allowed; 0 uses maxFormDepth.
	maxDepth int
	// depthExceeded reports that the weighing stopped at limitDepth.
	depthExceeded bool
	// peak is the deepest nesting reached, for memo.
	peak int
	memo map[shared]weighed
}

func (lw *lineWriter) limitDepth() int {
	if lw.maxDepth > 0 {
		return lw.maxDepth
	}
	return maxFormDepth
}

// shared is the identity of a list or map of the language's own: its
// elements' address and length, or its map's address.
type shared struct {
	p uintptr
	n int
}

// weighed is what the weighing of a shared list or map found: the weight
// of its text, and how deep it nests below the place it is in (1 for one
// with no list or map inside).
type weighed struct {
	w int64
	h int
}

// sharedKey gives the identity of v when it is a list or map of the
// language's own that is not empty.
func sharedKey(v any) (shared, bool) {
	switch x := v.(type) {
	case []any:
		if len(x) > 0 {
			return shared{reflect.ValueOf(x).Pointer(), len(x)}, true
		}
	case map[string]any:
		if len(x) > 0 {
			return shared{reflect.ValueOf(x).Pointer(), -1}, true
		}
	}
	return shared{}, false
}

// put writes s, whose weight is n, or reports that it does not fit.
func (lw *lineWriter) put(s string, n int64) bool {
	if lw.room >= 0 {
		if n > lw.room-lw.w {
			return false
		}
		lw.w += n
	}
	if lw.b != nil {
		lw.b.WriteString(s)
	}
	return true
}

func (lw *lineWriter) ascii(s string) bool { return lw.put(s, int64(len(s))) }

// quoted writes the JSON form of a string or a key, raw as the host has
// it: tested by its length first (it weighs at least a third of its bytes,
// and making it valid UTF-8 makes it no shorter), then made valid, and
// that form weighed, before it is made, and written.
//
// The pass that only weighs (no builder) makes no JSON form: the weight is
// that of the escaped text and its two quotes.
func (lw *lineWriter) quoted(raw string) bool {
	if lw.room < 0 {
		if lw.b == nil {
			return true
		}
		return lw.put(value.QuoteJSON(value.Valid(raw)), 0)
	}
	if (int64(len(raw))+2)/3+2 > lw.room-lw.w {
		return false
	}
	s := value.Valid(raw)
	w, _, ok := value.EscapedWeightTo(s, lw.room-lw.w-2)
	if !ok {
		return false
	}
	if lw.b == nil {
		return lw.put("", 2+w)
	}
	return lw.put(value.QuoteJSON(s), 2+w)
}

func (lw *lineWriter) value(v any) bool {
	// A string is read raw: quoted tests its length before its bytes. A
	// value deeper than any depth limit, or one that holds itself, does not
	// fit.
	v, _ = value.ReadRaw(v)
	switch value.KindOf(v) {
	case value.List, value.Map:
		if lw.depth >= lw.limitDepth() {
			lw.depthExceeded = true
			return false
		}
		if lw.memo != nil {
			if key, ok := sharedKey(v); ok {
				return lw.weighShared(key, v)
			}
		}
		lw.depth++
		lw.peak = max(lw.peak, lw.depth)
		ok := lw.parts(v)
		lw.depth--
		return ok
	case value.OpaqueKind:
		o, _ := v.(casefile.OpaqueValue)
		s := `{"$opaque":{"type":` + value.QuoteJSON(o.Type) + `,"id":` + strconv.FormatInt(o.ID, 10) + `}}`
		return lw.put(s, value.Weight(s))
	case value.String:
		return lw.quoted(v.(string))
	}
	return lw.ascii(value.Debug(v))
}

// parts writes a list or a map, inside the nesting lw counts.
func (lw *lineWriter) parts(v any) bool {
	if value.KindOf(v) == value.List {
		if !lw.ascii("[") {
			return false
		}
		for i, n := 0, value.Len(v); i < n; i++ {
			if i > 0 && !lw.ascii(",") {
				return false
			}
			if !lw.value(value.At(v, i)) {
				return false
			}
		}
		return lw.ascii("]")
	}
	if !lw.ascii("{") {
		return false
	}
	// Each entry writes at least its quotes, a colon, one character and
	// its key, which weighs at least a third of its bytes: a map that
	// cannot fit stops before its keys are sorted, which compares them.
	if lw.room >= 0 && int64(value.Len(v)) > (lw.room-lw.w)/4 {
		return false
	}
	if lw.room >= 0 {
		var lb int64
		value.ForEachKey(v, func(k string) { lb += 4 + (int64(len(k))+2)/3 })
		if lb > lw.room-lw.w {
			return false
		}
	}
	for i, k := range value.KeysValid(v) {
		if i > 0 && !lw.ascii(",") {
			return false
		}
		x, _ := value.Get(v, k)
		if !lw.quoted(k) || !lw.ascii(":") || !lw.value(x) {
			return false
		}
	}
	return lw.ascii("}")
}

// weighShared weighs the shared list or map v, whose identity is key, at
// the place lw is at: from the memo when it has been weighed before, as
// its weight and the depth it nests to do not depend on the place. The
// memo keeps only what a whole weighing found, so a part that does not
// fit ends the weighing at once, as writing it would.
func (lw *lineWriter) weighShared(key shared, v any) bool {
	if s, ok := lw.memo[key]; ok {
		if lw.depth+s.h > lw.limitDepth() {
			lw.depthExceeded = true
			return false
		}
		if lw.room >= 0 && s.w > lw.room-lw.w {
			return false
		}
		lw.w += s.w
		lw.peak = max(lw.peak, lw.depth+s.h)
		return true
	}
	w0, peak0 := lw.w, lw.peak
	lw.depth++
	lw.peak = lw.depth
	ok := lw.parts(v)
	lw.depth--
	if !ok {
		return false
	}
	lw.memo[key] = weighed{w: lw.w - w0, h: lw.peak - lw.depth}
	lw.peak = max(peak0, lw.peak)
	return true
}

// conformLine is the outcome line of a conform case (F4 9.5).
func conformLine(c *casefile.Case) string {
	var b strings.Builder
	b.WriteString(`{"name":` + value.QuoteJSON(c.Name))
	o := doConform(nil, c)
	if o.declare != nil {
		ds := append([]risor.Diagnostic(nil), o.declare.Diagnostics...)
		sort.Slice(ds, func(i, j int) bool { return ds[i].Code < ds[j].Code })
		b.WriteString(`,"phase":"declare","diagnostics":[`)
		for i, d := range ds {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(`{"code":` + value.QuoteJSON(d.Code) + `}`)
		}
		b.WriteString("]}")
		return b.String()
	}
	if o.limit != nil { // F4 9.5: the function's steps-exceeded
		d := o.limit.Diagnostics[0]
		fmt.Fprintf(&b, `,"phase":"run","diagnostics":[{"code":%s,"span":null,"class":%s,"message":%s}]}`,
			value.QuoteJSON(d.Code), value.QuoteJSON(d.Class), value.QuoteJSON(d.Message))
		return b.String()
	}
	fmt.Fprintf(&b, `,"phase":null,"conforms":%t`, o.conforms)
	if !o.conforms {
		b.WriteString(`,"path":`)
		writeJSON(&b, o.path)
		b.WriteString(`,"message":` + value.QuoteJSON(o.message))
	}
	fmt.Fprintf(&b, `,"steps":%d,"agree":%t`, o.steps, o.agree)
	if c.Conform.Max != nil { // F8 8
		b.WriteString(`,"failures":[`)
		for i, f := range o.all {
			if i > 0 {
				b.WriteByte(',')
			}
			if f.Path == nil { // the limit diagnostic (F8 8)
				b.WriteString(`{"code":` + value.QuoteJSON(f.Code))
			} else {
				b.WriteString(`{"path":`)
				writeJSON(&b, f.Path)
			}
			b.WriteString(`,"message":` + value.QuoteJSON(f.Message) + `}`)
		}
		b.WriteByte(']')
	}
	b.WriteByte('}')
	return b.String()
}

// runnerLine is the outcome line of a runner case (F9 9.4): name, then
// invalid or verdicts, then report, then text with update.
func runnerLine(c *casefile.Case) string {
	var b strings.Builder
	b.WriteString(`{"name":` + value.QuoteJSON(c.Name))
	lf, rs, err := innerRun(defaultCtx, c)
	if err != nil {
		b.WriteString(`,"invalid":true}`)
		return b.String()
	}
	b.WriteString(`,"verdicts":` + verdictsForm(rs))
	b.WriteString(`,"report":` + value.QuoteJSON(Report(rs)))
	if c.Update {
		b.WriteString(`,"text":` + value.QuoteJSON(RunnerText(lf, rs)))
	}
	b.WriteByte('}')
	return b.String()
}
