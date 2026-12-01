// Package outcome reads the lines of an implementation's outcome command
// (suite/README.md) and compares them.
package outcome

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Line is one line of an outcome command.
type Line struct {
	Name     string
	Type     string // the type the check gave; "" when absent
	HasType  bool
	Sites    []any // the sites the check gave, each {"class", "span"}
	HasSites bool
	Phase    string // "" when phase is null or absent
	HasPhase bool
	Value    any
	HasValue bool
	// Large is set when the line has "large": true: the run gave a value too
	// large to write, and the line has no value (suite/README.md, item 4).
	Large bool
	Diags []map[string]any
	// Description (package F1) and Analysis (package F2), when the
	// implementation writes them; Has* is false when it does not.
	Description, Analysis       any
	HasDescription, HasAnalysis bool
	Steps                       any // nil when absent
	Units                       any
	// Fields holds every decoded top-level JSON field on the line so Diff
	// compares every field emitted by any outcome line shape (conform, render,
	// runner, tools, etc.).
	Fields map[string]any
	Raw    string
}

// BigField is the size past which a field of a line is not decoded. A value
// can be 64 MB, the most the default text limit lets an outcome command write
// (03-host.md 3.2.4 item 2), and the sites and the analysis of a large
// program take tens of megabytes as decoded values. Such a field is kept as a
// digest of its value, and the line's Raw is cut. The diagnostics are always
// decoded.
//
// The size is not of the text but of the value's canonical form (see digest),
// which every spelling of one value shares: so 2 and 2.0, a and \u0061, and
// keys in any order fall on the same side, and compare equal.
const BigField = 64 << 10

// Big is the digest of a field whose canonical form is longer than BigField.
// Two fields with one value have one digest.
type Big string

// nonPhaseKeys are top-level keys that identify valid outcome lines without a
// phase field: render (F8), runner (F9), and successful tools cases (F12).
var nonPhaseKeys = []string{"line", "invalid", "verdicts", "formatted", "completion", "hover"}

// Parse reads one line.
func Parse(raw string) (*Line, error) {
	var m map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(raw))
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("not a JSON object: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("text after the object")
	}
	l := &Line{Fields: make(map[string]any, len(m)), Raw: raw}
	if len(raw) > BigField {
		l.Raw = Cut(raw, 2000)
	}
	for k, v := range m {
		// A canonical form is at most three times its text (a number 1e5 is
		// 100000; a byte that is not UTF-8 is U+FFFD), so a text up to a
		// fourth of BigField is surely small.
		if len(v) > BigField/4 && k != "diagnostics" {
			// The decoder of the line has checked v is JSON. Its kind is
			// checked here: a digest would hide it.
			if err := fieldKind(k, v); err != nil {
				return nil, err
			}
			size, d, err := digest(v)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", k, err)
			}
			if size > BigField {
				l.Fields[k] = d
				continue
			}
		}
		var val any
		if err := json.Unmarshal(v, &val); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		l.Fields[k] = val
	}
	get := func(k string, into any) error {
		v, ok := m[k]
		if !ok {
			return nil
		}
		return json.Unmarshal(v, into)
	}
	if err := get("name", &l.Name); err != nil {
		return nil, fmt.Errorf("name: %w", err)
	}
	if _, ok := m["name"]; !ok {
		return nil, fmt.Errorf("no name")
	}
	if v, ok := l.Fields["type"]; ok {
		l.HasType = true
		switch t := v.(type) {
		case string:
			l.Type = t
		case Big:
			// Too large to read: IsBig("type") says so.
		default:
			return nil, fmt.Errorf("type: not a string")
		}
	}
	if v, ok := l.Fields["sites"]; ok {
		l.HasSites = true
		sites, isList := v.([]any)
		if _, big := v.(Big); !isList && !big && v != nil {
			return nil, fmt.Errorf("sites: not an array")
		}
		l.Sites = sites
	}
	var phase *string
	if err := get("phase", &phase); err != nil {
		return nil, fmt.Errorf("phase: %w", err)
	}
	if _, ok := m["phase"]; ok {
		l.HasPhase = true
		if phase != nil {
			l.Phase = *phase
		}
	} else {
		valid := false
		for _, k := range nonPhaseKeys {
			if _, ok := m[k]; ok {
				valid = true
				break
			}
		}
		if !valid {
			return nil, fmt.Errorf("no phase")
		}
	}
	if v, ok := l.Fields["value"]; ok {
		l.HasValue = true
		l.Value = v
	}
	if v, ok := m["large"]; ok {
		if err := json.Unmarshal(v, &l.Large); err != nil {
			return nil, fmt.Errorf("large: %w", err)
		}
	}
	if err := get("diagnostics", &l.Diags); err != nil {
		return nil, fmt.Errorf("diagnostics: %w", err)
	}
	if v, ok := l.Fields["description"]; ok {
		l.HasDescription = true
		l.Description = v
	}
	if v, ok := l.Fields["analysis"]; ok {
		l.HasAnalysis = true
		l.Analysis = v
	}
	if err := get("steps", &l.Steps); err != nil {
		return nil, err
	}
	if err := get("units", &l.Units); err != nil {
		return nil, err
	}
	return l, nil
}

// fieldKind checks the JSON kind of a field whose kind is fixed, from its
// text: type is a string, sites an array or null. A field decoded is checked
// as it is read.
func fieldKind(k string, v []byte) error {
	t := bytes.TrimLeft(v, " \t\r\n")
	if len(t) == 0 {
		return fmt.Errorf("%s: empty", k)
	}
	switch {
	case k == "type" && t[0] != '"':
		return fmt.Errorf("type: not a string")
	case k == "sites" && t[0] != '[' && t[0] != 'n':
		return fmt.Errorf("sites: not an array")
	}
	return nil
}

// IsBig says whether field k of the line was too large to decode: it is kept
// as a digest, which can be compared but not read.
func (l *Line) IsBig(k string) bool {
	_, big := l.Fields[k].(Big)
	return big
}

// Cut gives a long line as a JSON object {"cut": text} that holds its first
// n bytes, ending at a whole character; a line of n bytes or fewer is given
// as it is.
func Cut(raw string, n int) string {
	if len(raw) <= n {
		return raw
	}
	for n > 0 && !utf8.RuneStart(raw[n]) {
		n--
	}
	j, _ := json.Marshal(map[string]string{"cut": raw[:n]})
	return string(j)
}

// ParseAll reads the standard output of one run of a command.
func ParseAll(out []byte) ([]*Line, error) {
	var lines []*Line
	for i, raw := range bytes.Split(out, []byte("\n")) {
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		l, err := Parse(string(raw))
		if err != nil {
			return lines, fmt.Errorf("line %d: %w", i+1, err)
		}
		lines = append(lines, l)
	}
	return lines, nil
}

var limitCodes = map[string]bool{
	"steps-exceeded": true, "allocation-exceeded": true, "depth-exceeded": true,
	"deadline-exceeded": true, "cancelled": true,
}

// IsLimit says whether a line is a run failure of class limit.
func (l *Line) IsLimit() bool {
	if l.Phase != "run" || len(l.Diags) != 1 {
		return false
	}
	code, _ := l.Diags[0]["code"].(string)
	class, _ := l.Diags[0]["class"].(string)
	return limitCodes[code] || class == "limit"
}

// Code gives the code of the first diagnostic, or "".
func (l *Line) Code() string {
	if len(l.Diags) == 0 {
		return ""
	}
	c, _ := l.Diags[0]["code"].(string)
	return c
}

// Kind names the outcome: "value", "large" for a value too large to write,
// or the phase and the first code.
func (l *Line) Kind() string {
	if l.Phase == "" {
		if l.Large {
			return "large"
		}
		return "value"
	}
	return l.Phase + ":" + l.Code()
}

// canonicalDiagFields is the order in which known diagnostic fields are compared.
var canonicalDiagFields = []string{"code", "span", "class", "message", "path", "trace"}

// canonicalExtraTopFields are known top-level fields beyond the core program
// fields, compared in deterministic order (conform, render, runner, tools).
var canonicalExtraTopFields = []string{
	"conforms", "path", "message", "agree", "failures",
	"line", "detail", "json",
	"invalid", "verdicts", "report", "text",
	"formatted", "completion", "hover",
}

// Diff compares two lines as suite/README.md says: equal apart from the
// spelling of a number, across every field written on the line. For a run
// failure of class limit the span, trace and usage are not fixed (03-host.md
// 3.6.1 item 4, 3.6.3 item 3; suite/README.md; f08-errors.md 8), so only the
// fixed fields are compared. It gives "" when the lines agree, else the name
// of the first field that differs.
func Diff(a, b *Line) string {
	if a.Name != b.Name {
		return "name"
	}
	if a.HasDescription != b.HasDescription || (a.HasDescription && !Equal(a.Description, b.Description)) {
		return "description"
	}
	// The field, not Line.Type, which is empty for a type too large to
	// decode: two such types compare by their digests.
	if a.HasType != b.HasType || !sameField(a.Fields, b.Fields, "type") {
		return "type"
	}
	if a.HasSites != b.HasSites || !sameField(a.Fields, b.Fields, "sites") {
		return "sites"
	}
	if a.HasPhase != b.HasPhase || a.Phase != b.Phase {
		return "phase"
	}
	if !sameField(a.Fields, b.Fields, "large") {
		return "large"
	}
	if a.HasValue != b.HasValue || !Equal(a.Value, b.Value) {
		return "value"
	}
	diagA, hasDiagsA := a.Fields["diagnostics"]
	diagB, hasDiagsB := b.Fields["diagnostics"]
	da, db := a.Diags, b.Diags
	if a.Phase == "declare" && b.Phase == "declare" {
		da, db = declareCodes(da), declareCodes(db)
	}
	if hasDiagsA != hasDiagsB || (diagA == nil) != (diagB == nil) || len(da) != len(db) {
		return "diagnostics.count"
	}
	limit := a.IsLimit() || b.IsLimit()
	for i := range da {
		if d := diffDiag(da[i], db[i], limit); d != "" {
			return "diagnostics." + d
		}
	}
	checked := map[string]bool{
		"name": true, "description": true, "type": true, "sites": true,
		"phase": true, "value": true, "large": true, "diagnostics": true,
		"steps": true, "units": true, "analysis": true,
	}
	for _, k := range canonicalExtraTopFields {
		checked[k] = true
		if !sameField(a.Fields, b.Fields, k) {
			return k
		}
	}
	if !limit {
		if !sameField(a.Fields, b.Fields, "steps") {
			return "steps"
		}
		if !sameField(a.Fields, b.Fields, "units") {
			return "units"
		}
	}
	if a.HasAnalysis != b.HasAnalysis || (a.HasAnalysis && !Equal(a.Analysis, b.Analysis)) {
		return "analysis"
	}
	var other []string
	for k := range a.Fields {
		if !checked[k] {
			other = append(other, k)
		}
	}
	for k := range b.Fields {
		if !checked[k] {
			if _, inA := a.Fields[k]; !inA {
				other = append(other, k)
			}
		}
	}
	sort.Strings(other)
	for _, k := range other {
		if !sameField(a.Fields, b.Fields, k) {
			return k
		}
	}
	return ""
}

// declareCodes gives the diagnostics of a declare failure as their codes
// alone, each code once, sorted. A declare failure is compared by its codes:
// for an environment with several bad types, 03-host.md 3.3.4 allows one
// bad-type for each component or one for each named type ("one or more"),
// with no rule on their messages; and suite/README.md writes a declare
// diagnostic with its code only.
func declareCodes(ds []map[string]any) []map[string]any {
	seen := map[string]bool{}
	var codes []string
	for _, d := range ds {
		c, _ := d["code"].(string)
		if !seen[c] {
			seen[c] = true
			codes = append(codes, c)
		}
	}
	sort.Strings(codes)
	out := make([]map[string]any, len(codes))
	for i, c := range codes {
		out[i] = map[string]any{"code": c}
	}
	return out
}

func sameField(a, b map[string]any, k string) bool {
	va, okA := a[k]
	vb, okB := b[k]
	if okA != okB {
		return false
	}
	if !okA {
		return true
	}
	return Equal(va, vb)
}

func diffDiag(a, b map[string]any, limit bool) string {
	checked := make(map[string]bool, len(canonicalDiagFields))
	for _, f := range canonicalDiagFields {
		checked[f] = true
		if limit && (f == "span" || f == "trace") {
			continue
		}
		if !sameField(a, b, f) {
			return f
		}
	}
	var other []string
	for k := range a {
		if !checked[k] {
			other = append(other, k)
		}
	}
	for k := range b {
		if !checked[k] {
			if _, inA := a[k]; !inA {
				other = append(other, k)
			}
		}
	}
	sort.Strings(other)
	for _, k := range other {
		if !sameField(a, b, k) {
			return k
		}
	}
	return ""
}

// Equal compares two decoded JSON values. Numbers compare as doubles, so 2
// and 2.0 are equal, and so are 0 and -0; keys compare as sets.
func Equal(a, b any) bool {
	switch a := a.(type) {
	case Big:
		y, ok := b.(Big)
		return ok && a == y
	case nil:
		return b == nil
	case bool:
		y, ok := b.(bool)
		return ok && a == y
	case float64:
		y, ok := b.(float64)
		return ok && a == y
	case string:
		y, ok := b.(string)
		return ok && a == y
	case []any:
		y, ok := b.([]any)
		if !ok || len(a) != len(y) {
			return false
		}
		for i := range a {
			if !Equal(a[i], y[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(a) != len(y) {
			return false
		}
		for k, v := range a {
			w, ok := y[k]
			if !ok || !Equal(v, w) {
				return false
			}
		}
		return true
	}
	return false
}

// digest reads one JSON value and gives the size of its canonical form and
// a digest of it, without decoding the value into Go values. The canonical
// form is what Equal compares: a number is the double it reads as (so 2,
// 2.0 and 2e0 are one number, and -0 is 0), a string is its decoded text
// (so a and \u0061 are one string), and an object is a set of keys (so the
// order of keys does not matter, and of two equal keys the last counts, as
// json.Unmarshal does). The size counts the value written as compact JSON in
// that form, with a string counted as its bytes and two quotes.
func digest(text []byte) (int, Big, error) {
	c := &canon{s: text}
	h := sha256.New()
	size, err := c.value(h)
	if err != nil {
		return 0, "", err
	}
	if c.ws(); c.i != len(c.s) {
		return 0, "", fmt.Errorf("text after the value")
	}
	return size, Big(fmt.Sprintf("sha256:%x", h.Sum(nil))), nil
}

// canon is a reader of the canonical form of a JSON text. It writes to the
// hash a stream that two values share only when they are equal: each part
// starts with a tag, a string carries its length, a number ends with ';',
// and an object is its count and the sorted digests of its members.
type canon struct {
	s     []byte
	i     int
	num   []byte
	depth int
	hs    []hash.Hash // a hash of members for each depth, reused
}

type member struct {
	key  string
	d    [sha256.Size]byte
	size int
}

var errJSON = fmt.Errorf("not valid JSON")

func (c *canon) ws() {
	for c.i < len(c.s) && (c.s[c.i] == ' ' || c.s[c.i] == '\n' || c.s[c.i] == '\t' || c.s[c.i] == '\r') {
		c.i++
	}
}

func (c *canon) next(b byte) bool {
	c.ws()
	if c.i < len(c.s) && c.s[c.i] == b {
		c.i++
		return true
	}
	return false
}

func writeString(h hash.Hash, s string) {
	var n [binary.MaxVarintLen64 + 1]byte
	n[0] = 's'
	k := binary.PutUvarint(n[1:], uint64(len(s)))
	h.Write(n[:1+k])
	io.WriteString(h, s)
}

func (c *canon) value(h hash.Hash) (int, error) {
	c.ws()
	if c.i >= len(c.s) {
		return 0, errJSON
	}
	switch ch := c.s[c.i]; {
	case ch == '{':
		c.i++
		if c.depth == len(c.hs) {
			c.hs = append(c.hs, sha256.New())
		}
		mh := c.hs[c.depth]
		c.depth++
		defer func() { c.depth-- }()
		var ms []member
		if !c.next('}') {
			for {
				c.ws()
				key, err := c.str()
				if err != nil {
					return 0, err
				}
				if !c.next(':') {
					return 0, errJSON
				}
				mh.Reset()
				writeString(mh, key)
				n, err := c.value(mh)
				if err != nil {
					return 0, err
				}
				m := member{key: key, size: len(key) + 3 + n}
				mh.Sum(m.d[:0])
				ms = append(ms, m)
				if c.next('}') {
					break
				}
				if !c.next(',') {
					return 0, errJSON
				}
			}
		}
		// Of two equal keys the last counts; then the members are a set.
		sort.SliceStable(ms, func(i, j int) bool { return ms[i].key < ms[j].key })
		kept := ms[:0]
		for i, m := range ms {
			if i+1 < len(ms) && ms[i+1].key == m.key {
				continue
			}
			kept = append(kept, m)
		}
		sort.Slice(kept, func(i, j int) bool { return bytes.Compare(kept[i].d[:], kept[j].d[:]) < 0 })
		size := 2 + max(len(kept)-1, 0)
		var n [binary.MaxVarintLen64 + 1]byte
		n[0] = '{'
		k := binary.PutUvarint(n[1:], uint64(len(kept)))
		h.Write(n[:1+k])
		for _, m := range kept {
			h.Write(m.d[:])
			size += m.size
		}
		return size, nil
	case ch == '[':
		c.i++
		h.Write([]byte{'['})
		size := 2
		if !c.next(']') {
			for first := true; ; first = false {
				if !first {
					size++
				}
				n, err := c.value(h)
				if err != nil {
					return 0, err
				}
				size += n
				if c.next(']') {
					break
				}
				if !c.next(',') {
					return 0, errJSON
				}
			}
		}
		h.Write([]byte{']'})
		return size, nil
	case ch == '"':
		s, err := c.str()
		if err != nil {
			return 0, err
		}
		writeString(h, s)
		return len(s) + 2, nil
	case ch == 't' || ch == 'f' || ch == 'n':
		for _, w := range []string{"true", "false", "null"} {
			if bytes.HasPrefix(c.s[c.i:], []byte(w)) {
				c.i += len(w)
				h.Write([]byte{w[0]})
				return len(w), nil
			}
		}
		return 0, errJSON
	}
	j := c.i
	for j < len(c.s) && strings.IndexByte("-0123456789.eE+", c.s[j]) >= 0 {
		j++
	}
	if j == c.i {
		return 0, errJSON
	}
	f, err := strconv.ParseFloat(string(c.s[c.i:j]), 64)
	if err != nil {
		return 0, fmt.Errorf("number %s: %w", c.s[c.i:j], err)
	}
	c.i = j
	c.num = append(c.num[:0], 'n')
	if f == 0 {
		c.num = append(c.num, '0')
	} else {
		c.num = strconv.AppendFloat(c.num, f, 'g', -1, 64)
	}
	c.num = append(c.num, ';')
	h.Write(c.num)
	return len(c.num) - 2, nil
}

// str reads a JSON string and gives its decoded text, as json.Unmarshal
// decodes it.
func (c *canon) str() (string, error) {
	if c.i >= len(c.s) || c.s[c.i] != '"' {
		return "", errJSON
	}
	j := c.i + 1
	plain := true
	for j < len(c.s) && c.s[j] != '"' {
		if c.s[j] == '\\' {
			plain = false
			j++
		}
		j++
	}
	if j >= len(c.s) {
		return "", errJSON
	}
	tok := c.s[c.i : j+1]
	c.i = j + 1
	if plain && utf8.Valid(tok) {
		return string(tok[1 : len(tok)-1]), nil
	}
	var s string
	if err := json.Unmarshal(tok, &s); err != nil {
		return "", err
	}
	return s, nil
}

var noMethod = regexp.MustCompile(`has no method (\w+)$`)

// MissingEntry gives the name of a library entry a line says the
// implementation does not have, or "". It reads the name of an
// undefined-function from the source text at its span, and the name of a
// method from the message of a wrong-kind failure.
func (l *Line) MissingEntry(source string, lib map[string]bool) string {
	if len(l.Diags) == 0 {
		return ""
	}
	d := l.Diags[0]
	switch {
	case l.Phase == "check" && d["code"] == "undefined-function":
		name := spanText(source, d["span"])
		if i := strings.IndexByte(name, '('); i >= 0 {
			name = name[:i]
		}
		if lib[name] {
			return name
		}
	case l.Phase == "run" && d["code"] == "wrong-kind":
		msg, _ := d["message"].(string)
		if m := noMethod.FindStringSubmatch(msg); m != nil && lib[m[1]] {
			return m[1]
		}
	}
	return ""
}

// spanText gives the text of a span [l1, c1, l2, c2]: lines end at U+000A,
// columns count code points (03-host.md 3.7.7).
func spanText(src string, span any) string {
	s, ok := span.([]any)
	if !ok || len(s) != 4 {
		return ""
	}
	n := make([]int, 4)
	for i := range s {
		f, ok := s[i].(float64)
		if !ok {
			return ""
		}
		n[i] = int(f)
	}
	var out []rune
	line, col := 1, 1
	for _, r := range src {
		after := line > n[0] || line == n[0] && col >= n[1]
		before := line < n[2] || line == n[2] && col < n[3]
		if after && before {
			out = append(out, r)
		}
		if r == '\n' {
			line, col = line+1, 1
		} else {
			col++
		}
	}
	return strings.TrimSpace(string(out))
}
