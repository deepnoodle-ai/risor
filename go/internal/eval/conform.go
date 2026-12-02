package eval

import (
	"math"
	"strconv"
	"strings"

	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/messages"
	"github.com/deepnoodle-ai/risor/go/v3/internal/syntax"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// This file is the conformance walk of package F4, sections 4 and 5
// (spec/packages/f04-conversion.md).

// cfail is a failure of the walk: a path and a template with its
// parameters. The message is built only when it is asked for.
type cfail struct {
	path     []any
	template string // wrong, missing or extra; depth for depth-exceeded
	expected *types.Type
	found    any
	number   bool // found is a host number that cannot enter
	key      string
	limit    int64 // the step limit, for steps-exceeded
}

func stepsMessage(limit int64) string {
	return messages.Build("steps-exceeded", "", messages.Word("limit", strconv.FormatInt(limit, 10)))
}

// meter is the step count of the conformance function and of ConformAll
// outside a run (F4 7.3, F8 6.4): the steps a run's walk charges, against a
// limit. Past the limit it panics with stepStop, which the function
// recovers.
type meter struct {
	limit int64 // NoLimit for none
	count int64
}

// stepStop is the panic of a meter whose limit is passed.
type stepStop struct{}

func (m *meter) charge(n int64) {
	if n <= 0 {
		return
	}
	if m.limit >= 0 && n > m.limit-m.count {
		panic(stepStop{})
	}
	m.count += n
}

// metered runs f, and reports whether it passed the meter's limit.
func metered(f func()) (stopped bool) {
	defer func() {
		if x := recover(); x != nil {
			if _, ok := x.(stepStop); !ok {
				panic(x)
			}
			stopped = true
		}
	}()
	f()
	return false
}

func (f *cfail) params() []messages.Param {
	switch f.template {
	case "wrong":
		found := messages.Val("found", f.found)
		if f.number {
			found = messages.Word("found", "number")
		}
		// The message cuts the type: only its start is printed.
		return []messages.Param{messages.Word("expected", types.CutText(f.expected)), found}
	}
	return []messages.Param{messages.Val("key", f.key)}
}

func (f *cfail) message() string {
	switch f.template {
	case "depth":
		return messages.Build("depth-exceeded", "", messages.Word("limit", strconv.Itoa(DefaultLimits.Depth)))
	case "steps":
		return stepsMessage(f.limit)
	}
	return messages.Build("not-conforming", f.template, f.params()...)
}

// walker tests values against a type. With a run it charges steps and
// tests the depth limit (5.3, 5.4); without one it is the conformance
// function of 7, which charges the same steps to its meter (7.3).
type walker struct {
	r *run
	m *meter
	// noPath is set for is, which builds no path (5.2 item 3).
	noPath bool
	// level counts the levels the conformance function has entered: past
	// the default depth limit it fails with depth-exceeded (F17 12.7).
	level int
}

// errDepth is the failure of the conformance function past the default
// depth limit: no path.
var errDepth = &cfail{template: "depth"}

func (w *walker) step(n int64) {
	if w.r != nil && n > 0 {
		w.r.step(n)
		return
	}
	if w.m != nil {
		w.m.charge(n)
	}
}

func (w *walker) extend(path []any, k any) []any {
	if w.noPath {
		return nil
	}
	out := make([]any, len(path)+1)
	copy(out, path)
	out[len(path)] = k
	return out
}

// test is Test(v, T, path) of 4.2. looked is set for the value of a
// declared field, whose step 3 is the lookup already charged.
func (w *walker) test(v any, t *types.Type, path []any, looked bool) *cfail {
	if t.IsAny() {
		return nil
	}
	v, rerr := w.read(v)
	k := value.KindOf(v)
	if rerr != value.ReadOK {
		w.step(boolStep(!looked))
		return &cfail{path: path, template: "wrong", expected: t, number: true}
	}
	entered := (k == value.List && t.Elem() != nil) || (k == value.Map && t.Record() != nil)
	if entered && w.r != nil {
		w.r.enterWalk()
		defer func() { w.r.walk-- }()
	}
	if entered && w.r == nil {
		if w.level+1 > DefaultLimits.Depth {
			return errDepth
		}
		w.level++
		defer func() { w.level-- }()
	}
	if !looked {
		w.step(1)
	}
	wrong := func() *cfail { return &cfail{path: path, template: "wrong", expected: t, found: v} }
	switch k {
	case value.Null:
		if !t.HasNull() {
			return wrong()
		}
	case value.Bool:
		if !t.HasBool() {
			return wrong()
		}
	case value.Number:
		if !t.HasNumber() {
			return wrong()
		}
		if t.IsInt() && !value.IsWhole(v.(float64)) {
			return wrong()
		}
	case value.String:
		if !t.HasString() {
			return wrong()
		}
		if !t.IsStringAll() {
			s := v.(string)
			if w.r != nil {
				w.step(w.r.sizeOf(s))
			} else {
				w.step(value.Size(s))
			}
			if !hasLit(t.Lits(), s) {
				return wrong()
			}
		}
	case value.OpaqueKind:
		name := value.OpaqueTypeName(v)
		found := false
		for _, n := range t.OpaqueNames() {
			if n == name {
				found = true
			}
		}
		if !found {
			return wrong()
		}
	case value.List:
		el := t.Elem()
		if el == nil {
			return wrong()
		}
		n := value.Len(v)
		for i := 0; i < n; i++ {
			if f := w.test(value.At(v, i), el, w.extend(path, float64(i)), false); f != nil {
				return f
			}
		}
	case value.Map:
		r := t.Record()
		if r == nil {
			return wrong()
		}
		if u := t.Union(); u != nil {
			return w.union(v, u, path)
		}
		return w.record(v, r, path, "", false)
	default:
		return wrong()
	}
	return nil
}

// read reads a value as Test does (value.Read). In a run, a string is read
// through the run's kept read, so a long string is validated once in the
// run and not at each test.
func (w *walker) read(v any) (any, value.ReadError) {
	if s, ok := v.(string); ok && w.r != nil {
		return w.r.readString(s), value.ReadOK
	}
	return value.Read(v)
}

func boolStep(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func hasLit(lits []string, s string) bool {
	lo, hi := 0, len(lits)
	for lo < hi {
		m := (lo + hi) / 2
		switch {
		case lits[m] == s:
			return true
		case lits[m] < s:
			lo = m + 1
		default:
			hi = m
		}
	}
	return false
}

// record is 4.3.
// tag is the tag of a union's variant, passed over among the fields;
// hasTag says there is one (a key may be any string, "" among them).
func (w *walker) record(v any, r *types.Record, path []any, tag string, hasTag bool) *cfail {
	present := 0
	if hasTag {
		present = 1 // the tag: already looked up and tested (F5 7.2 step 3)
	}
	for _, f := range r.Fields {
		if hasTag && f.Key == tag {
			continue
		}
		w.step(1 + value.Size(f.Key))
		fv, ok := value.Get(v, f.Key)
		if !ok {
			if !f.Optional {
				return &cfail{path: w.extend(path, f.Key), template: "missing", key: f.Key}
			}
			continue
		}
		present++
		if c := w.test(fv, f.Type, w.extend(path, f.Key), true); c != nil {
			return c
		}
	}
	m := value.Len(v) - present
	if r.Rest.IsAny() || m == 0 {
		return nil
	}
	var others []string
	var weight int64
	for _, k := range value.KeysValid(v) {
		if _, listed := r.Field(value.Valid(k)); !listed {
			others = append(others, k)
			weight += value.Weight(k)
		}
	}
	if r.Rest.IsNever() {
		w.step(int64(m) + weight/64)
		vk := value.Valid(others[0])
		return &cfail{path: w.extend(path, vk), template: "extra", key: vk}
	}
	w.step(weight / 64)
	var first *cfail
	for _, k := range others {
		fv, _ := value.Get(v, k)
		vk := value.Valid(k)
		c := w.test(fv, r.Rest, w.extend(path, vk), false)
		if c == errDepth {
			// Past the depth limit the conformance function ends, as a
			// run's walk does (F17 12.7 item 3).
			return c
		}
		if c != nil && first == nil {
			first = c
		}
	}
	return first
}

// union is the walk of a map against a tagged union (F5 7.2): the tag
// first, then the variant its value names, by the rows of a record.
func (w *walker) union(v any, u *types.Union, path []any) *cfail {
	w.step(1 + value.Size(u.Tag))
	tv, ok := value.Get(v, u.Tag)
	if !ok {
		return &cfail{path: w.extend(path, u.Tag), template: "missing", key: u.Tag}
	}
	if c := w.test(tv, types.TagType(u), w.extend(path, u.Tag), true); c != nil {
		return c
	}
	s, _ := w.read(tv)
	return w.record(v, types.VariantOf(u, s.(string)), path, u.Tag, true)
}

// Conform is the conformance function of F4 7 with the default step
// limit: nil when v conforms to t, else the failure's path and message.
//
// Its depth is bounded by the default depth limit: a value it would enter
// past it is the failure depth-exceeded, with no path (F17 12.7). Its work
// is bounded by the step limit (7.3): past it, steps-exceeded.
func Conform(v any, t *types.Type) (path []any, msg string, ok bool) {
	path, _, msg, ok = ConformCode(v, t, DefaultLimits.Steps)
	return path, msg, ok
}

// ConformCode is Conform with a step limit (NoLimit for none) and the
// failure's code: not-conforming, depth-exceeded or steps-exceeded.
func ConformCode(v any, t *types.Type, limit int64) (path []any, code, msg string, ok bool) {
	w := &walker{m: &meter{limit: limit}}
	var f *cfail
	if metered(func() { f = w.test(v, t, []any{}, false) }) {
		return nil, "steps-exceeded", stepsMessage(limit), false
	}
	if f == nil {
		return nil, "", "", true
	}
	if f == errDepth {
		return nil, "depth-exceeded", f.message(), false
	}
	return f.path, "not-conforming", f.message(), false
}

// as compiles an As node (F4 5.1, 5.2).
func (c *compiler) as(n *syntax.As) code {
	x := c.expr(n.X)
	t := c.res.AsTypes[n]
	sp := n.Span()
	if n.Form == "is" {
		return func(r *run) any {
			v := x(r)
			w := walker{r: r, noPath: true}
			return w.test(v, t, nil, false) == nil
		}
	}
	return func(r *run) any {
		v := x(r)
		w := walker{r: r}
		if f := w.test(v, t, []any{}, false); f != nil {
			r.raise(&failure{code: "not-conforming", template: f.template, params: f.params(),
				span: sp, hasSpan: true, path: f.path, hasPath: true})
		}
		return v
	}
}

// TextOptions are the options of Text.
type TextOptions struct {
	// Depth is the depth limit of the walk.
	Depth int
	// Limit is the text limit in units (03-host.md 3.2.4 item 1), or
	// NoLimit for none.
	Limit int64
	// Render makes the rendering of 01-language.md 12: empty for null, the
	// string itself for a string, the JSON form otherwise.
	Render bool
	// Indent, when not empty, writes the JSON form indented as Go's
	// json.Indent does with no prefix: each element on its own line, a space
	// after each colon, and an empty list or map as [] or {}. The text
	// limit counts the indented text.
	Indent string
}

// JSONText is the JSON text of 03-host.md 3.2.4: the JSON form of a value a
// run returned, keys in code point order, under the text limit limit (units,
// or NoLimit). It fails, with no span, with wrong-kind on an opaque value,
// number-range on a host number that cannot enter the language,
// depth-exceeded past the default depth limit, and allocation-exceeded when
// the size of the text passes the limit.
func JSONText(v any, limit int64) (string, *diag.Diagnostic) {
	return Text(v, TextOptions{Depth: DefaultLimits.Depth, Limit: limit})
}

// RenderText is the rendering of a value a run returned (01-language.md 12)
// under the depth limit maxDepth and the text limit limit: empty for null,
// the string itself for a string, and the JSON form otherwise. It fails as
// JSONText does, with the opaque value's message of string(x).
func RenderText(v any, maxDepth int, limit int64) (string, *diag.Diagnostic) {
	return Text(v, TextOptions{Depth: maxDepth, Limit: limit, Render: true})
}

// Text writes a value a run returned as o says, in two passes. The first
// weighs the text and writes nothing: it stops as soon as the size of the
// text passes the limit (03-host.md 3.2.4 item 2), and it refuses a string
// by its length before it scans it. So the work and memory of a refusal
// are bounded by the limit and not by the value, though the value share its
// parts or hold a host string of any length. The second pass writes the
// text, into a builder of the length the first found, and holds what it
// writes to the same limit: host data read twice may not give the same
// text twice.
func Text(v any, o TextOptions) (string, *diag.Diagnostic) {
	room := textRoom(o.Limit)
	fail := func(f *failure) (string, *diag.Diagnostic) {
		d := f.diagnostic(nil, syntax.Span{})
		return "", &d
	}
	if o.Render {
		if r, rerr := value.ReadRaw(v); rerr == value.ReadOK {
			switch value.KindOf(r) {
			case value.Null:
				return "", nil
			case value.String:
				// A string is rendered as itself, of its own weight, which
				// is at least a third of its length in bytes; reading makes
				// it no shorter.
				s := r.(string)
				if room >= 0 && (int64(len(s))+2)/3 > room {
					return fail(textTooLarge(o.Limit))
				}
				s = value.Valid(s)
				if room >= 0 {
					if _, ok := value.WeightTo(s, room); !ok {
						return fail(textTooLarge(o.Limit))
					}
				}
				return s, nil
			}
		}
	}
	t := &textWriter{limit: o.Limit, room: room, sorted: true, maxDepth: o.Depth, render: o.Render, indent: o.Indent}
	if room >= 0 {
		// The weight of a text and whether it can be written do not depend
		// on the order of a map's keys, so the first pass does not sort
		// them. Which failure a value meets first does: a value that fails
		// is weighed again in key order, and the failure met first in that
		// order is the one reported.
		m := &textWriter{limit: o.Limit, room: room, exact: true, weigh: true, maxDepth: o.Depth, render: o.Render, indent: o.Indent}
		if !m.walk(v, 0) {
			if !m.shuffled {
				return fail(m.fail) // the pass was in key order
			}
			m = &textWriter{limit: o.Limit, room: room, exact: true, weigh: true, sorted: true, maxDepth: o.Depth, render: o.Render, indent: o.Indent}
			if !m.walk(v, 0) {
				return fail(m.fail)
			}
		}
		t.b.Grow(int(m.n))
	}
	if !t.walk(v, 0) {
		return fail(t.fail)
	}
	return t.b.String(), nil
}

// textRoom is the most weight a text may have under the text limit: 64 *
// limit + 63, since its size is its weight divided by 64, rounded down
// (02-evaluation.md 4). It is -1 for no limit, and for a limit so large
// that no text in memory reaches it.
func textRoom(limit int64) int64 {
	if limit < 0 || limit > (math.MaxInt64-63)/64 {
		return -1
	}
	return 64*limit + 63
}

// textTooLarge is the failure of a text past the limit: the diagnostic of a
// run past its allocation limit, with the text limit as its limit
// (03-host.md 3.2.4 item 2).
func textTooLarge(limit int64) *failure {
	return &failure{code: "allocation-exceeded", params: []messages.Param{messages.Word("limit", strconv.FormatInt(limit, 10))}}
}

// textWriter is a pass of Text. room is the most weight the text may have,
// in UTF-16 code units, or -1 for none. When weigh is set the pass writes
// nothing, w is the weight of the text and n its length in bytes. Else it
// writes the text; while exact is false w is the number of bytes written,
// which is never less than their weight, so the text cannot pass the room
// while w does not and no string is weighed. The first time w would pass
// the room, settle weighs what is written once, and w is its weight from
// then on.
type textWriter struct {
	b        strings.Builder
	weigh    bool
	exact    bool
	sorted   bool // a map's entries are visited in key order
	shuffled bool // some map of two entries or more was not
	w, room  int64
	n        int64
	limit    int64
	maxDepth int
	render   bool
	indent   string
	fail     *failure
}

// fits reports whether n more units of weight fit in the room.
func (t *textWriter) fits(n int64) bool {
	if t.room < 0 || n <= t.room-t.w {
		return true
	}
	return t.settle() && n <= t.room-t.w
}

// settle makes w the weight of the text written so far, once. It reports
// whether w changed. What is written weighs at most the room, so its bytes
// are at most three times that, and the pass is bounded by the limit.
func (t *textWriter) settle() bool {
	if t.exact {
		return false
	}
	t.exact = true
	t.w = value.Weight(t.b.String())
	return true
}

// add counts n more units of ASCII text, each of weight 1 and one byte, or
// fails when they pass the room.
func (t *textWriter) add(n int64) bool {
	if t.room < 0 || n <= t.room-t.w {
		t.w += n
		t.n += n
		return true
	}
	return t.addSlow(n)
}

// addSlow is add when n passes the room counted so far.
func (t *textWriter) addSlow(n int64) bool {
	if t.fits(n) {
		t.w += n
		t.n += n
		return true
	}
	t.fail = textTooLarge(t.limit)
	return false
}

// ascii writes text of ASCII characters.
func (t *textWriter) ascii(s string) bool {
	if !t.add(int64(len(s))) {
		return false
	}
	if !t.weigh {
		t.b.WriteString(s)
	}
	return true
}

func (t *textWriter) char(c byte) bool {
	if !t.add(1) {
		return false
	}
	if !t.weigh {
		t.b.WriteByte(c)
	}
	return true
}

// number writes a number, made with no string allocated for it: a whole
// number under 10^15 is its digits.
func (t *textWriter) number(x float64) bool {
	var buf [32]byte
	var d []byte
	if x == math.Trunc(x) && math.Abs(x) < 1e15 {
		d = strconv.AppendInt(buf[:0], int64(x), 10)
	} else {
		d = value.AppendNumber(buf[:0], x)
	}
	if !t.add(int64(len(d))) {
		return false
	}
	if !t.weigh {
		t.b.Write(d)
	}
	return true
}

// quoted writes the JSON form of a string or a key, raw as the host has it.
// Its length is tested first: making a string valid UTF-8 makes it no
// shorter, and a valid string weighs at least a third of its bytes, so a
// string refused here is too large whatever its bytes are, and is refused
// before they are scanned. Then the string is made valid, and both passes
// weigh and write that one form. Its weight is the string's, the two
// quotes, and what the escapes add, each of which is ASCII.
func (t *textWriter) quoted(raw string) bool {
	if !t.fits((int64(len(raw))+2)/3 + 2) {
		t.fail = textTooLarge(t.limit)
		return false
	}
	s := value.Valid(raw)
	if t.weigh {
		w, x, ok := value.EscapedWeightTo(s, t.room-t.w-2)
		if !ok {
			t.fail = textTooLarge(t.limit)
			return false
		}
		t.w += 2 + w
		t.n += 2 + int64(len(s)) + x
		return true
	}
	// No escape writes more than six bytes for a byte of the string: while
	// that much room is left, the bytes written are counted. Else the
	// string is weighed before it is written.
	switch {
	case t.room < 0:
	case !t.exact && int64(len(s)) <= (t.room-t.w-2)/6:
		n := t.b.Len()
		t.writeQuoted(s)
		t.w += int64(t.b.Len() - n)
		return true
	default:
		t.settle()
		w, _, ok := value.EscapedWeightTo(s, t.room-t.w-2)
		if !ok {
			t.fail = textTooLarge(t.limit)
			return false
		}
		t.w += 2 + w
	}
	t.writeQuoted(s)
	return true
}

func (t *textWriter) writeQuoted(s string) {
	t.b.WriteByte('"')
	value.WriteEscaped(&t.b, s)
	t.b.WriteByte('"')
}

// newline starts a line at depth, when the text is indented.
func (t *textWriter) newline(depth int) bool {
	if !t.add(1 + int64(len(t.indent))*int64(depth)) {
		return false
	}
	if !t.weigh {
		t.b.WriteByte('\n')
		for i := 0; i < depth; i++ {
			t.b.WriteString(t.indent)
		}
	}
	return true
}

// keysFit reports whether the entries of a map can fit by a lower bound of
// their weight: each writes at least its quotes, a colon, one character
// and its key, which weighs at least a third of its bytes. It is tested
// before the keys are sorted, which compares them.
func (t *textWriter) keysFit(v any) bool {
	var lb int64
	value.ForEachKey(v, func(k string) { lb += 4 + (int64(len(k))+2)/3 })
	return t.fits(lb)
}

func (t *textWriter) walk(v any, depth int) bool {
	switch x := v.(type) {
	case float64: // as value.Read reads it, with no call
		if math.IsNaN(x) || math.IsInf(x, 0) {
			t.fail = &failure{code: "number-range", template: "host", host: true}
			return false
		}
		return t.number(x)
	case []any:
		if depth+1 > t.maxDepth {
			t.fail = &failure{code: "depth-exceeded", params: []messages.Param{messages.Word("limit", strconv.Itoa(t.maxDepth))}}
			return false
		}
		if !t.char('[') {
			return false
		}
		for i, e := range x {
			if i > 0 && !t.char(',') {
				return false
			}
			if t.indent != "" && !t.newline(depth+1) {
				return false
			}
			if !t.walk(e, depth+1) {
				return false
			}
		}
		if len(x) > 0 && t.indent != "" && !t.newline(depth) {
			return false
		}
		return t.char(']')
	}
	// A string is read raw: quoted tests its length before its bytes.
	var rerr value.ReadError
	if v, rerr = value.ReadRaw(v); rerr == value.ReadRange {
		t.fail = &failure{code: "number-range", template: "host", host: true}
		return false
	}
	switch value.KindOf(v) {
	case value.Null:
		return t.ascii("null")
	case value.Bool:
		if v.(bool) {
			return t.ascii("true")
		}
		return t.ascii("false")
	case value.Number:
		return t.number(v.(float64))
	case value.String:
		return t.quoted(v.(string))
	case value.List, value.Map:
		if depth+1 > t.maxDepth {
			t.fail = &failure{code: "depth-exceeded", params: []messages.Param{messages.Word("limit", strconv.Itoa(t.maxDepth))}}
			return false
		}
		n := value.Len(v)
		if value.KindOf(v) == value.List {
			if !t.char('[') {
				return false
			}
			for i := 0; i < n; i++ {
				if i > 0 && !t.char(',') {
					return false
				}
				if t.indent != "" && !t.newline(depth+1) {
					return false
				}
				if !t.walk(value.At(v, i), depth+1) {
					return false
				}
			}
			if n > 0 && t.indent != "" && !t.newline(depth) {
				return false
			}
			return t.char(']')
		}
		if !t.char('{') {
			return false
		}
		// Each entry writes at least its quotes, a colon and one character,
		// each of weight 1: a map that cannot fit fails before its keys are
		// read (03-host.md 3.2.4 item 2).
		if !t.fits(4 * int64(n)) {
			t.fail = textTooLarge(t.limit)
			return false
		}
		colon := ":"
		if t.indent != "" {
			colon = ": "
		}
		entry := func(i int, k string, x any) bool {
			if i > 0 && !t.char(',') {
				return false
			}
			if (t.indent != "" && !t.newline(depth+1)) || !t.quoted(k) || !t.ascii(colon) {
				return false
			}
			return t.walk(x, depth+1)
		}
		m, plain := v.(map[string]any)
		if plain && !t.sorted {
			t.shuffled = t.shuffled || len(m) > 1
			i := 0
			for k, x := range m {
				if !entry(i, k, x) {
					return false
				}
				i++
			}
		} else {
			if t.weigh && !t.keysFit(v) {
				t.fail = textTooLarge(t.limit)
				return false
			}
			for i, k := range value.KeysValid(v) {
				x, _ := value.Get(v, k)
				if !entry(i, k, x) {
					return false
				}
			}
		}
		if n > 0 && t.indent != "" && !t.newline(depth) {
			return false
		}
		return t.char('}')
	}
	t.fail = &failure{code: "wrong-kind", template: "json"}
	if t.render {
		t.fail.template = "text"
	}
	return false
}
