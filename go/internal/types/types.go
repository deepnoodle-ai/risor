// Package types holds the types of spec/core/05-types.md 2 and the
// operations of section 4: Join, Fits, Merge, Truthy, Falsy and the helpers,
// with printing (3.9) and conversion from type text (3.3).
//
// A Type is immutable. Operations return new types and never change their
// inputs.
package types

import (
	"slices"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// Number alternatives.
const (
	numNone uint8 = iota
	numInt
	numFloat
)

// String alternatives.
const (
	strNone uint8 = iota
	strAll
	strLits
)

// Type is any, or a set of alternatives with at most one of each kind
// (2.1, 2.3). The empty set is never.
type Type struct {
	any     bool
	null    bool
	boolean bool
	num     uint8
	str     uint8
	// lit0 is the literal set, sorted and unique, when str is strLits and
	// less is nil; less is a set taken from another (litset.go). Read the
	// strings through lits, litLen, hasLit or eachLit.
	lit0 []string
	less *litLess
	list *Type   // the element type, or nil
	rec  *Record // or nil; flat(U) when uni is set
	// uni is a tagged union of package F5 (f05-unions.md 2.2), the map
	// alternative, with rec its flat record. Nil for a record alone.
	uni *Union
	// tested marks a type that a test of a field narrowed (F5 5.2 item 3).
	tested bool
	opaque []string // sorted and unique
	vars   []string // type variables of a signature, sorted
	// refs are the references to recursive names among the alternatives
	// (F17 12), sorted by name. Their kinds are disjoint from those of the
	// other alternatives but null.
	refs []*Named
	// unf caches the unfolding of a type with references.
	unf atomic.Pointer[Type]

	// size and depth cache Size and Depth (0: not yet known; depth is
	// stored plus one). A type is immutable once built, so each is
	// computed once, from the cached values of its parts. They are read
	// and written atomically: a type of an environment is shared by
	// compiles that run at once.
	size, depth int32
	// litx caches the text the strings of lits add to the size, plus one
	// (0: not yet known). A clone that keeps lits keeps it, and a Join
	// makes it from those of its two sets (unionText), so a set grown one
	// string at a time is never weighed again whole.
	litx int32
	// deep caches hasDeepRefs: 0 not yet known, 1 no, 2 yes.
	deep int32
	// docs caches hasDocs the same way, and odd caches oddNames.
	docs int32
	odd  int32
	// open caches HasDeepRest the same way, and vover OverVariants.
	open  int32
	vover int32
}

// Field is one field of a record.
type Field struct {
	Key      string
	Type     *Type
	Optional bool
	// Base and Fill are kept while a schema is mapped (package F1 4.4): a
	// field that absent-is-null or defaults-applied fills has its type before
	// the fill and the fill apart, and Type is their Join. Fill is nil for a
	// field with no fill.
	Base, Fill *Type
	// Doc is the field's description (F16 11.4), or "". No rule that
	// compares or prints types reads it, and a field that a Join or a Meet
	// builds from two records has none.
	Doc string
}

// BaseOf is a field's base: its type when it has no fill.
func (f Field) BaseOf() *Type {
	if f.Fill != nil {
		return f.Base
	}
	return f.Type
}

// Record is a record type (2.2). Rest is never for an exact record.
type Record struct {
	Fields []Field // sorted by key
	Rest   *Type
	// Closable is the mark of package F1 4.1, used only while a schema is
	// mapped. A Join keeps it when both records have it.
	Closable bool
	// keyx caches the text the keys add to the size, plus one (0: not yet
	// known), as litx does for a literal set. A record is not changed once
	// built.
	keyx int32
	// docx caches the text the field descriptions add to the size, plus one
	// (0: not yet known), as keyx does for keys (05-types.md 20.7, R436).
	docx int32
	// alt caches the type of the record alone, made when first asked for
	// (alts): a narrowing that takes the variants of a union one at a time
	// then makes no type for each.
	alt atomic.Pointer[Type]
}

// altType is the type whose one alternative is r, made once for r.
func (r *Record) altType() *Type {
	if t := r.alt.Load(); t != nil {
		return t
	}
	t := &Type{rec: r}
	if !r.alt.CompareAndSwap(nil, t) {
		return r.alt.Load()
	}
	return t
}

// The basic types.
var (
	Never  = &Type{}
	Any    = &Type{any: true}
	Null   = &Type{null: true}
	Bool   = &Type{boolean: true}
	Int    = &Type{num: numInt}
	Float  = &Type{num: numFloat}
	String = &Type{str: strAll}
)

// Lit is the literal set of the given strings.
func Lit(ss ...string) *Type { return (*Meter)(nil).lit(ss) }

// lit is Lit, metered: the sort and the pass that drops repeats test the
// meter, so a set of many strings is not built past a stop.
func (m *Meter) lit(ss []string) *Type {
	l := append([]string(nil), ss...)
	sortStrings(m, l)
	return &Type{str: strLits, lit0: uniq(m, l)}
}

// sortStrings sorts ss in code point order, testing the meter at each
// comparison.
func sortStrings(m *Meter, ss []string) {
	if m == nil {
		sort.Strings(ss)
		return
	}
	slices.SortFunc(ss, func(a, b string) int { m.Tick(); return strings.Compare(a, b) })
}

// SortStrings sorts ss in code point order, testing the meter at each
// comparison.
func (m *Meter) SortStrings(ss []string) { sortStrings(m, ss) }

// SortFields sorts fields by key, testing the meter at each comparison.
func (m *Meter) SortFields(fs []Field) { sortKeys(m, fs) }

// sortKeys sorts fields by key, testing the meter at each comparison.
func sortKeys(m *Meter, fs []Field) {
	slices.SortFunc(fs, func(a, b Field) int { m.Tick(); return strings.Compare(a.Key, b.Key) })
}

// List is T[].
func List(elem *Type) *Type { return &Type{list: elem} }

// Opaque is the opaque type of a name.
func Opaque(name string) *Type { return &Type{opaque: []string{name}} }

// Var is a type variable of a signature.
func Var(name string) *Type { return &Type{vars: []string{name}} }

// Rec is a record type. The fields need not be sorted. A nil rest is never.
func Rec(fields []Field, rest *Type) *Type {
	fs := append([]Field(nil), fields...)
	sort.Slice(fs, func(i, j int) bool { return fs[i].Key < fs[j].Key })
	if rest == nil {
		rest = Never
	}
	return &Type{rec: &Record{Fields: fs, Rest: rest}}
}

// MapOf is map<T>: the record with no fields and rest T.
func MapOf(t *Type) *Type { return Rec(nil, t) }

func uniq(m *Meter, s []string) []string {
	out := s[:0]
	for i, x := range s {
		if i&1023 == 0 {
			m.Tick()
		}
		if i == 0 || x != s[i-1] {
			out = append(out, x)
		}
	}
	return out
}

func (t *Type) clone() *Type {
	c := &Type{any: t.any, null: t.null, boolean: t.boolean, num: t.num, str: t.str, lit0: t.lit0, less: t.less,
		list: t.list, rec: t.rec, uni: t.uni, opaque: t.opaque, vars: t.vars, tested: t.tested, refs: t.refs,
		litx: atomic.LoadInt32(&t.litx)}
	return c
}

// IsAny reports whether t is any. A reference whose definition is any is.
func (t *Type) IsAny() bool { return t.any || (len(t.refs) > 0 && !t.incomplete() && t.u().any) }

// IsNever reports whether t is the empty set.
func (t *Type) IsNever() bool {
	return !t.any && !t.null && !t.boolean && t.num == numNone && t.str == strNone &&
		t.list == nil && t.rec == nil && len(t.opaque) == 0 && len(t.vars) == 0 && len(t.refs) == 0
}

// HasNull reports whether t has the null alternative, in its unfolding.
func (t *Type) HasNull() bool { return t.null || (len(t.refs) > 0 && t.u().null) }

// IsExactlyNull reports whether t is the type null and nothing else.
func (t *Type) IsExactlyNull() bool { return isNullOnly(t) }

// Elem is the element type of t's list alternative, or nil. A reference is
// unfolded.
func (t *Type) Elem() *Type { return t.u().list }

// Record is t's record alternative, or nil. A reference is unfolded.
func (t *Type) Record() *Record { return t.u().rec }

// OpaqueNames are t's opaque alternatives.
func (t *Type) OpaqueNames() []string { return t.u().opaque }

// Vars are the type variables in t, at the top only.
func (t *Type) Vars() []string { return t.vars }

// Lits are the strings of a literal set, or nil.
func (t *Type) Lits() []string { return (*Meter)(nil).Lits(t) }

// Lits is t.Lits, metered: a set taken from a larger one is made whole
// once, a test of the meter in each 1,024 strings.
func (m *Meter) Lits(t *Type) []string {
	t = t.u()
	if t.str == strLits {
		return t.litsM(m)
	}
	return nil
}

// IsStringAll reports whether t has the alternative string.
func (t *Type) IsStringAll() bool { return t.u().str == strAll }

// HasString reports whether t has a string or a literal set.
func (t *Type) HasString() bool { return t.u().str != strNone }

// HasBool reports whether t has bool.
func (t *Type) HasBool() bool { return t.u().boolean }

// IsInt reports whether t's number alternative is int.
func (t *Type) IsInt() bool { return t.u().num == numInt }

// HasNumber reports whether t has a number alternative.
func (t *Type) HasNumber() bool { return t.u().num != numNone }

// Kinds returns the number of kinds of t (each opaque name is a kind).
// Null counts. any and never have none.
func (t *Type) Kinds() int {
	t = t.u()
	if t.any {
		return 0
	}
	n := len(t.opaque)
	for _, b := range []bool{t.null, t.boolean, t.num != numNone, t.str != strNone, t.list != nil, t.rec != nil} {
		if b {
			n++
		}
	}
	return n
}

func (t *Type) withoutNull() *Type { return withoutNull(nil, t) }

func withoutNull(m *Meter, t *Type) *Type {
	if len(t.refs) > 0 {
		// A reference whose definition has null is unfolded; the others
		// stay by name (F17 12.5 item 8).
		for _, n := range t.refs {
			if n.def != nil && n.def.null {
				return unfoldSome(m, t, func(d *Type) bool { return d.null }, func(t *Type) *Type { return withoutNull(m, t) })
			}
		}
	}
	if !t.null {
		return t
	}
	c := t.clone()
	c.null = false
	return c
}

// unfoldSome applies rule to t with each reference whose definition unfold
// selects replaced by that definition, and the other references kept beside
// the result. A definition has no reference at its top, and the kinds of a
// reference are disjoint from the other alternatives' but null, so the
// references kept stand beside the rule's result unchanged.
func unfoldSome(m *Meter, t *Type, unfold func(def *Type) bool, rule func(*Type) *Type) *Type {
	base := t.plain()
	var kept []*Named
	for _, n := range t.refs {
		m.Tick()
		if n.def == nil {
			panic(&Incomplete{Name: n.Name})
		}
		if unfold(n.def) {
			base = mergeKinds(m, base, n.def)
		} else {
			kept = append(kept, n)
		}
	}
	return withRefs(rule(base), kept)
}

// Nonnull is t without null; nonnull(any) is any (4.5).
func Nonnull(t *Type) *Type { return withoutNull(nil, t) }

// Nonnull is Nonnull, metered.
func (m *Meter) Nonnull(t *Type) *Type { return withoutNull(m, t) }

// WithNull is t with the null alternative added. Beside a reference null is
// kept as written, whatever its definition holds (F17 12.4).
func WithNull(t *Type) *Type {
	if t.any || t.null {
		return t
	}
	c := t.clone()
	c.null = true
	return c
}

// mergeStrings merges two sorted sets of strings, in time linear in both,
// and gives the text (StrSize) of the strings both sets hold.
func mergeStrings(m *Meter, a, b []string) ([]string, int) {
	if len(a) == 0 {
		return b, 0
	}
	if len(b) == 0 {
		return a, 0
	}
	out := make([]string, 0, len(a)+len(b))
	shared := 0
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		m.Tick()
		switch {
		case a[i] < b[j]:
			out = append(out, a[i])
			i++
		case a[i] > b[j]:
			out = append(out, b[j])
			j++
		default:
			out = append(out, a[i])
			shared += StrSize(a[i])
			i, j = i+1, j+1
		}
	}
	out = append(out, a[i:]...)
	return append(out, b[j:]...), shared
}

// JoinAll is the Join of several types (4.1), in time n log n in their
// number and the strings of their literal sets: the literal
// sets are gathered and sorted once, and the rest is joined as a balanced
// tree, so no set is copied once for each type joined.
func JoinAll(ts []*Type) *Type { return (*Meter)(nil).JoinAll(ts) }

// JoinAll is JoinAll, metered.
func (m *Meter) JoinAll(ts []*Type) *Type {
	for _, t := range ts {
		m.Tick()
		if hasDeepRefs(m, t) {
			// With a reference the types are joined from the left, in order
			// (F17 12.5 item 4): a Join of references is not associative as
			// written, and the pairs it enters depend on the order. That
			// holds for a reference inside a list or a record too.
			r := Never
			for _, t := range ts {
				r = m.Join(r, t)
			}
			return r
		}
	}
	var lits []string
	all := false
	rest := make([]*Type, 0, len(ts))
	for _, t := range ts {
		m.Tick()
		if t.any {
			return Any
		}
		switch t.str {
		case strAll:
			all = true
		case strLits:
			lits = append(lits, t.litsM(m)...)
		}
		if t.str != strNone {
			c := t.clone()
			c.str, c.litx = strNone, 0
			c.setLits(nil)
			if c.IsNever() {
				continue
			}
			t = c
		}
		rest = append(rest, t)
	}
	r := m.joinTree(rest)
	switch {
	case all:
		r = m.Join(r, String)
	case len(lits) > 0:
		r = m.Join(r, m.lit(lits))
	}
	return r
}

// hasDocs reports whether a field of t, at any depth outside references,
// has a description.
func hasDocs(m *Meter, t *Type) bool {
	switch atomic.LoadInt32(&t.docs) {
	case 1:
		return false
	case 2:
		return true
	}
	found := false
	if t.list != nil && hasDocs(m, t.list) {
		found = true
	}
	recs := []*Record{}
	if t.rec != nil {
		recs = append(recs, t.rec)
	}
	if t.uni != nil {
		recs = append(recs, ownVariants(t)...)
	}
	for _, r := range recs {
		if found {
			break
		}
		for _, f := range r.Fields {
			m.Tick()
			if f.Doc != "" || hasDocs(m, f.Type) {
				found = true
				break
			}
		}
		if !found && r.Rest != nil && hasDocs(m, r.Rest) {
			found = true
		}
	}
	if found {
		atomic.StoreInt32(&t.docs, 2)
	} else {
		atomic.StoreInt32(&t.docs, 1)
	}
	return found
}

// HasDeepRefs reports whether t has a reference at any depth of its parts,
// not looking into the definitions.
func HasDeepRefs(t *Type) bool { return hasDeepRefs(nil, t) }

// HasDeepRefs is HasDeepRefs, metered.
func (m *Meter) HasDeepRefs(t *Type) bool { return hasDeepRefs(m, t) }

// hasDeepRefs reports whether t has a reference at any depth of its parts,
// not looking into the definitions. It is cached, as Size is.
func hasDeepRefs(m *Meter, t *Type) bool {
	switch atomic.LoadInt32(&t.deep) {
	case 1:
		return false
	case 2:
		return true
	}
	has := len(t.refs) > 0
	if !has && t.list != nil {
		has = hasDeepRefs(m, t.list)
	}
	if !has && t.rec != nil {
	recs:
		for _, r := range ownVariants(t) {
			for _, f := range r.Fields {
				m.Tick()
				if hasDeepRefs(m, f.Type) {
					has = true
					break recs
				}
			}
			if r.Rest != nil && hasDeepRefs(m, r.Rest) {
				has = true
				break
			}
		}
	}
	v := int32(1)
	if has {
		v = 2
	}
	atomic.StoreInt32(&t.deep, v)
	return has
}

// HasDeepRest reports whether t has a record with a rest other than never
// at any depth of its parts: an element, a field (its base and fill too),
// a rest, a variant of a union or its flat. It does not look into the
// definitions of references, and it is cached, as Size is.
//
// A Join joins a field of one record with the rest of the other, so a rest
// can be counted once for each field the Join makes. With no rest at any
// depth and no reference, a Join is no larger than its two types together:
// Size(Join(a, b)) <= Size(a) + Size(b), and Depth(Join(a, b)) <=
// max(Depth(a), Depth(b)). Every part of the Join is one part of a or b,
// or the Join of a part of each; a flat record is no larger than the
// variants of its union.
func HasDeepRest(t *Type) bool { return (*Meter)(nil).HasDeepRest(t) }

// HasDeepRest is HasDeepRest, metered.
func (m *Meter) HasDeepRest(t *Type) bool {
	switch atomic.LoadInt32(&t.open) {
	case 1:
		return false
	case 2:
		return true
	}
	has := t.list != nil && m.HasDeepRest(t.list)
	if !has && t.rec != nil {
		recs := ownVariants(t)
		if t.uni != nil {
			recs = append(recs[:len(recs):len(recs)], t.rec)
		}
	recs:
		for _, r := range recs {
			if r.Rest != nil && !r.Rest.IsNever() {
				has = true
				break
			}
			for _, f := range r.Fields {
				m.Tick()
				if m.HasDeepRest(f.Type) || (f.Base != nil && m.HasDeepRest(f.Base)) || (f.Fill != nil && m.HasDeepRest(f.Fill)) {
					has = true
					break recs
				}
			}
		}
	}
	v := int32(1)
	if has {
		v = 2
	}
	atomic.StoreInt32(&t.open, v)
	return has
}

func (m *Meter) joinTree(ts []*Type) *Type {
	switch len(ts) {
	case 0:
		return Never
	case 1:
		return ts[0]
	}
	h := len(ts) / 2
	return m.Join(m.joinTree(ts[:h]), m.joinTree(ts[h:]))
}

// Join is the type of a value of type a or b (4.1). With references it is
// one computation of F17 12.5.
func Join(a, b *Type) *Type { return (*Meter)(nil).Join(a, b) }

// Join is Join, metered.
func (m *Meter) Join(a, b *Type) *Type {
	c := newRctx(m)
	r := c.join(a, b)
	c.done()
	return r
}

func (c *rctx) join(a, b *Type) *Type {
	c.m.Tick()
	if a.any || b.any {
		return Any
	}
	if a == b && !hasDocs(c.m, a) {
		// A type with descriptions is joined by the rules below, so that
		// the records Core's Join builds have none, as for two types that
		// are not one (F16 11.4).
		return a
	}
	if a.IsNever() {
		return b
	}
	if b.IsNever() {
		return a
	}
	if len(a.refs) > 0 || len(b.refs) > 0 {
		return c.joinRefs(a, b)
	}
	if !memoOK(c.m, a, b) || c.memoFirst() {
		return c.joinPlain(a, b)
	}
	k := pairT{a, b}
	if r, ok := c.joinMemo[k]; ok {
		return r
	}
	r := c.joinPlain(a, b)
	if c.joinMemo == nil {
		c.joinMemo = map[pairT]*Type{}
	}
	c.joinMemo[k] = r
	return r
}

// joinPlain is the Join of Core by kind, for types with no reference at the
// top. Their parts are joined in the computation c.
func (c *rctx) joinPlain(a, b *Type) *Type {
	if a.any || b.any {
		return Any
	}
	if a.IsNever() {
		return b
	}
	if b.IsNever() {
		return a
	}
	r := &Type{
		null:    a.null || b.null,
		boolean: a.boolean || b.boolean,
		num:     max(a.num, b.num),
	}
	switch {
	case a.str == strAll || b.str == strAll:
		r.str = strAll
	case a.str == strLits || b.str == strLits:
		r.str = strLits
		var shared int
		var l []string
		l, shared = mergeStrings(c.m, a.litsM(c.m), b.litsM(c.m))
		r.setLits(l)
		r.litx = unionText(c.m, a, b, shared)
	}
	switch {
	case a.list != nil && b.list != nil:
		r.list = c.join(a.list, b.list)
	case a.list != nil:
		r.list = a.list
	default:
		r.list = b.list
	}
	switch {
	case a.rec != nil && b.rec != nil:
		// F5 4.1: a union survives only beside the same union; otherwise the
		// Join of the flats. A Join never makes a union.
		if a.uni != nil && b.uni != nil && c.sameUnion(a.uni, b.uni) {
			r.rec, r.uni = a.rec, a.uni
		} else {
			r.rec = c.joinRec(a.rec, b.rec)
		}
	case a.rec != nil:
		r.rec, r.uni = a.rec, a.uni
	default:
		r.rec, r.uni = b.rec, b.uni
	}
	r.opaque, _ = mergeStrings(c.m, a.opaque, b.opaque)
	r.vars, _ = mergeStrings(c.m, a.vars, b.vars)
	if len(r.opaque) == 0 {
		r.opaque = nil
	}
	if len(r.vars) == 0 {
		r.vars = nil
	}
	return r
}

func (r *Record) field(k string) (Field, bool) {
	i := sort.Search(len(r.Fields), func(i int) bool { return r.Fields[i].Key >= k })
	if i < len(r.Fields) && r.Fields[i].Key == k {
		return r.Fields[i], true
	}
	return Field{}, false
}

// Field returns the field of key k.
func (r *Record) Field(k string) (Field, bool) { return r.field(k) }

func joinRec(m *Meter, a, b *Record) *Record {
	c := newRctx(m)
	r := c.joinRec(a, b)
	c.done()
	return r
}

func (c *rctx) joinRec(a, b *Record) *Record {
	// A fill is kept apart through a Join (F1 4.4 item 3): a key in both has
	// the Join of the bases and of the fills; a key in one only has its base
	// joined with the other's rest, and keeps its fill. A field with a fill
	// is required.
	field := func(k string, base, fill *Type, optional bool) Field {
		if fill == nil {
			return Field{Key: k, Type: base, Optional: optional}
		}
		return Field{Key: k, Type: c.join(base, fill), Base: base, Fill: fill}
	}
	// The keys in code point order (F17 12.5): each key of either record,
	// then the rests. The merge holds the field of each record at the key,
	// so no key is looked up.
	fs := make([]Field, 0, len(a.Fields)+len(b.Fields))
	both := func(f, g *Field) {
		var fill *Type
		if f.Fill != nil || g.Fill != nil {
			fill = c.join(orNever(f.Fill), orNever(g.Fill))
		}
		fs = append(fs, field(f.Key, c.join(f.BaseOf(), g.BaseOf()), fill, f.Optional || g.Optional))
	}
	one := func(f *Field, otherRest *Type) {
		t := f.BaseOf()
		if !otherRest.IsNever() {
			t = c.join(t, otherRest)
		}
		fs = append(fs, field(f.Key, t, f.Fill, true))
	}
	i, j := 0, 0
	shared := 0
	for i < len(a.Fields) || j < len(b.Fields) {
		c.m.Tick()
		switch {
		case j >= len(b.Fields) || (i < len(a.Fields) && a.Fields[i].Key < b.Fields[j].Key):
			one(&a.Fields[i], b.Rest)
			i++
		case i >= len(a.Fields) || b.Fields[j].Key < a.Fields[i].Key:
			one(&b.Fields[j], a.Rest)
			j++
		default:
			both(&a.Fields[i], &b.Fields[j])
			shared += StrSize(a.Fields[i].Key)
			i, j = i+1, j+1
		}
	}
	// F1 3.6 item 8: closable when one is closable and the other is closable
	// or exact.
	exact := func(r *Record) bool { return r.Rest.IsNever() && !r.Closable }
	cl := (a.Closable && (b.Closable || exact(b))) || (b.Closable && exact(a))
	return &Record{Fields: fs, Rest: c.join(a.Rest, b.Rest), Closable: cl, keyx: joinKeyText(c.m, a, b, shared), docx: 1}
}

// joinKeyText is the text of the keys of the Join of two records, from the
// text of each and of the keys they share, as unionText is for strings.
func joinKeyText(m *Meter, a, b *Record, shared int) int32 {
	ta, tb := keyText(m, a), keyText(m, b)
	if ta > MaxSize || tb > MaxSize {
		return 0
	}
	return int32(sat(ta+tb-shared)) + 1
}

func orNever(t *Type) *Type {
	if t == nil {
		return Never
	}
	return t
}

// Fits is the assignability relation (4.2). It also reports whether the
// fit used any.
func Fits(s, t *Type) (ok, usedAny bool) { return (*Meter)(nil).Fits(s, t) }

// Fits is Fits, metered.
func (m *Meter) Fits(s, t *Type) (ok, usedAny bool) {
	c := newRctx(m)
	f := fitter{c: c}
	ok = f.fits(s, t)
	c.done()
	return ok, f.used
}

type fitter struct {
	used bool
	c    *rctx
}

func (f *fitter) fits(s, t *Type) bool {
	f.c.m.Tick()
	if s.IsNever() || t.any {
		return true
	}
	if s.any {
		f.used = true
		return true
	}
	if len(s.refs) == 0 && len(t.refs) == 0 {
		if memoOK(f.c.m, s, t) {
			return f.memoPlain(s, t)
		}
		return f.plain(s, t)
	}
	// F17 12.4: a reference that both sides hold fits at once; otherwise the
	// pair is entered, unless it is in progress, and both are unfolded.
	s2 := dropShared(s, t)
	if s2.IsNever() {
		return true
	}
	if s2.incomplete() {
		s2.u() // panics Incomplete with the name
	}
	if t.incomplete() {
		t.u()
	}
	if f.c.find(f.c.fit, s2, t) {
		return true
	}
	if f.c.find(f.c.fitFail, s2, t) {
		return false
	}
	f.c.enter()
	f.c.fit = append(f.c.fit, pairT{s2, t})
	ok := f.plain(s2.u(), t.u())
	f.c.fit = f.c.fit[:len(f.c.fit)-1]
	if !ok {
		f.c.fitFail = append(f.c.fitFail, pairT{s2, t})
	}
	return ok
}

// memoPlain is plain through the memo of the computation: the fit and
// whether it used any are kept for the pair.
func (f *fitter) memoPlain(s, t *Type) bool {
	if f.c.memoFirst() {
		return f.plain(s, t)
	}
	k := pairT{s, t}
	if r, ok := f.c.fitMemo[k]; ok {
		f.used = f.used || r.used
		return r.ok
	}
	sub := &fitter{c: f.c}
	ok := sub.plain(s, t)
	if f.c.fitMemo == nil {
		f.c.fitMemo = map[pairT]fitRes{}
	}
	f.c.fitMemo[k] = fitRes{ok, sub.used}
	f.used = f.used || sub.used
	return ok
}

// plain is the fit of Core, alternative by alternative, in the order of
// printing (F17 12.5): bool, number, string, list, map, opaque names, null.
// It stops at the first that does not fit.
func (f *fitter) plain(s, t *Type) bool {
	if s.IsNever() || t.any {
		return true
	}
	if s.any {
		f.used = true
		return true
	}
	if s.boolean && !t.boolean {
		return false
	}
	switch s.num {
	case numInt:
		if t.num == numNone {
			return false
		}
	case numFloat:
		if t.num != numFloat {
			return false
		}
	}
	switch s.str {
	case strAll:
		if t.str != strAll {
			return false
		}
	case strLits:
		switch t.str {
		case strNone:
			return false
		case strLits:
			if litLen(s) > litLen(t) {
				return false // a string of s is not in t
			}
			if !eachLit(s, func(l string) bool { f.c.m.Tick(); return hasLit(t, l) }) {
				return false
			}
		}
	}
	if s.list != nil && (t.list == nil || !f.fits(s.list, t.list)) {
		return false
	}
	if s.rec != nil && (t.rec == nil || !f.fitsMap(s, t)) {
		return false
	}
	for _, o := range s.opaque {
		f.c.m.Tick()
		if !contains(t.opaque, o) {
			return false
		}
	}
	if s.null && !t.null {
		return false
	}
	return true
}

// fitsMap is the map row of 4.2 with F5 4.2: each variant of S fits some
// variant of T; the fit uses any when some variant of S fits none without
// using any.
func (f *fitter) fitsMap(s, t *Type) bool {
	if s.uni == nil && t.uni == nil {
		return f.fitsRec(s.rec, t.rec)
	}
	sub := &fitter{c: f.c} // one for each pair in turn
	if tu := t.uni; tu != nil && tu.ordered && !plainOnly && !hasDeepRefs(f.c.m, s) && !hasDeepRefs(f.c.m, t) {
		// A variant of S that requires T's tag with a set of strings can
		// fit only the variant of T whose tag set holds them all: any
		// other fails the fit at the tag. With no reference no fit enters
		// a pair, so the ones not made cannot pass the bound.
		// TestFitsMapByTag compares it with the fit of each pair.
		ok := true
		for _, sv := range variants(s) {
			g, has := sv.field(tu.Tag)
			if !has || g.Optional || !litOnly(g.Type) || litLen(g.Type) == 0 {
				ok = false
				break
			}
		}
		if ok {
			for _, sv := range variants(s) {
				f.c.m.Tick()
				g, _ := sv.field(tu.Tag)
				i := findVariant(tu, firstLit(g.Type))
				if i < 0 {
					return false
				}
				sub.used = false
				if !sub.fitsRec(sv, tu.Variants[i]) {
					return false
				}
				if sub.used {
					f.used = true
				}
			}
			return true
		}
	}
	for _, sv := range variants(s) {
		found, clean := false, false
		for _, tv := range variants(t) {
			f.c.m.Tick()
			sub.used = false
			if sub.fitsRec(sv, tv) {
				found = true
				if !sub.used {
					clean = true
					break
				}
			}
		}
		if !found {
			return false
		}
		if !clean {
			f.used = true
		}
	}
	return true
}

func (f *fitter) fitsRec(s, t *Record) bool {
	for _, tf := range t.Fields {
		f.c.m.Tick()
		if sf, ok := s.field(tf.Key); ok {
			// The mark first, then the type (F17 12.5).
			if (sf.Optional && !tf.Optional) || !f.fits(sf.Type, tf.Type) {
				return false
			}
		} else if !tf.Optional || !f.fits(s.Rest, tf.Type) {
			return false
		}
	}
	for _, sf := range s.Fields {
		f.c.m.Tick()
		if _, ok := t.field(sf.Key); !ok && !f.fits(sf.Type, t.Rest) {
			return false
		}
	}
	return f.fits(s.Rest, t.Rest)
}

func contains(s []string, x string) bool {
	i := sort.SearchStrings(s, x)
	return i < len(s) && s[i] == x
}

// Merge writes the entries of a map of record type m over a map of record
// type r (4.3). m may be any.
func Merge(r *Record, m *Type) *Record { return (*Meter)(nil).Merge(r, m) }

// Merge is Merge, metered.
func (me *Meter) Merge(r *Record, m *Type) *Record {
	m = m.u()
	if m.any {
		fs := make([]Field, len(r.Fields))
		for i, f := range r.Fields {
			me.Tick()
			fs[i] = Field{Key: f.Key, Type: Any, Optional: f.Optional}
		}
		return &Record{Fields: fs, Rest: Any}
	}
	mr := m.rec
	var fs []Field
	for _, mf := range mr.Fields {
		me.Tick()
		if !mf.Optional {
			fs = append(fs, Field{Key: mf.Key, Type: mf.Type, Optional: false, Doc: mf.Doc})
			continue
		}
		rt := r.Rest
		req := false
		rf, inR := r.field(mf.Key)
		if inR {
			rt, req = rf.Type, !rf.Optional
		}
		f := Field{Key: mf.Key, Type: me.Join(mf.Type, rt), Optional: !req}
		if !inR && r.Rest.IsNever() {
			// The right operand gives the field alone (F16 11.4).
			f.Doc = mf.Doc
		}
		fs = append(fs, f)
	}
	for _, rf := range r.Fields {
		me.Tick()
		if _, ok := mr.field(rf.Key); ok {
			continue
		}
		if mr.Rest.IsNever() {
			fs = append(fs, rf)
		} else {
			fs = append(fs, Field{Key: rf.Key, Type: me.Join(rf.Type, mr.Rest), Optional: rf.Optional})
		}
	}
	sortKeys(me, fs)
	return &Record{Fields: fs, Rest: me.Join(r.Rest, mr.Rest)}
}

// RecType wraps a record as a type.
func RecType(r *Record) *Type { return &Type{rec: r} }

// SetField returns the record with field k set, required, to t.
func SetField(r *Record, k string, t *Type) *Record {
	var fs []Field
	for _, f := range r.Fields {
		if f.Key != k {
			fs = append(fs, f)
		}
	}
	fs = append(fs, Field{Key: k, Type: t})
	sort.Slice(fs, func(i, j int) bool { return fs[i].Key < fs[j].Key })
	return &Record{Fields: fs, Rest: r.Rest}
}

// SetFields sets each field of set in turn, required, at its type and with
// its description, in time n log n: the record r with the fields of set
// over its own, the last of set for each key. A map literal's fields are set
// this way, so the record is not copied and sorted once for each field. A
// field of set made by SetField's caller has no description, so a run of
// SetField calls is one SetFields; so is a run of Merge calls whose right
// operands are exact records with required fields only, given their fields.
func SetFields(r *Record, set []Field) *Record { return (*Meter)(nil).SetFields(r, set) }

// SetFields is SetFields, metered.
func (m *Meter) SetFields(r *Record, set []Field) *Record {
	last := make(map[string]int, len(set))
	for i, f := range set {
		m.Tick()
		last[f.Key] = i
	}
	fs := make([]Field, 0, len(r.Fields)+len(last))
	for _, f := range r.Fields {
		m.Tick()
		if _, ok := last[f.Key]; !ok {
			fs = append(fs, f)
		}
	}
	for i, f := range set {
		m.Tick()
		if last[f.Key] == i {
			fs = append(fs, Field{Key: f.Key, Type: f.Type, Doc: f.Doc})
		}
	}
	sortKeys(m, fs)
	return &Record{Fields: fs, Rest: r.Rest}
}

// SetsFields reports whether Merge(r, t) for a map of record type t is
// SetFields with t's fields: t's record is exact and its fields are all
// required, so each is set over r's and r's rest is kept.
func SetsFields(t *Type) bool { return (*Meter)(nil).SetsFields(t) }

// SetsFields is SetsFields, metered.
func (me *Meter) SetsFields(t *Type) bool {
	m := t.u()
	if m.any || m.rec == nil || !m.rec.Rest.IsNever() {
		return false
	}
	for _, f := range m.rec.Fields {
		me.Tick()
		if f.Optional {
			return false
		}
	}
	return true
}

// Without returns the record without the fields of the given keys.
func Without(r *Record, keys map[string]bool) *Record { return (*Meter)(nil).Without(r, keys) }

// Without is Without, metered.
func (m *Meter) Without(r *Record, keys map[string]bool) *Record {
	var fs []Field
	for _, f := range r.Fields {
		m.Tick()
		if !keys[f.Key] {
			fs = append(fs, f)
		}
	}
	return &Record{Fields: fs, Rest: r.Rest}
}

// Truthy is the type of the truthy values of t (4.4). A reference stays
// when Truthy keeps its definition whole (F17 12.4).
func Truthy(t *Type) *Type { return (*Meter)(nil).Truthy(t) }

// Truthy is Truthy, metered.
func (m *Meter) Truthy(t *Type) *Type {
	if len(t.refs) > 0 {
		// Each reference that Truthy would not keep whole is unfolded; the
		// others stay by name (F17 12.5 item 8).
		return unfoldSome(m, t, func(d *Type) bool { return !truthyWhole(m, d) }, m.Truthy)
	}
	if t.any || t.IsNever() {
		return t
	}
	r := &Type{boolean: t.boolean, num: t.num, opaque: t.opaque, vars: t.vars}
	switch t.str {
	case strAll:
		r.str = strAll
	case strLits:
		switch {
		case !hasLit(t, ""):
			r.str, r.litx = strLits, atomic.LoadInt32(&t.litx)
			r.sameLits(t)
		case t.less == nil:
			// The strings are sorted, so "" is the first, and the rest of
			// the set is shared. Only "" is dropped, and it has no text.
			if l := t.lit0[1:]; len(l) > 0 {
				r.str, r.litx = strLits, atomic.LoadInt32(&t.litx)
				r.setLits(l)
			}
		default:
			if w := withoutLits(m, t, []string{""}); w != nil {
				r.str, r.litx = strLits, atomic.LoadInt32(&w.litx)
				r.sameLits(w)
			}
		}
	}
	if t.list != nil && !t.list.IsNever() {
		r.list = t.list
	}
	if t.rec != nil && !(len(t.rec.Fields) == 0 && t.rec.Rest.IsNever()) {
		r.rec, r.uni = t.rec, t.uni
	}
	return r
}

// TruthyKeeps reports whether Truthy(t) has every value of t: t has no
// reference at the top, no null, no "" in a literal set, no never[] and no
// record that is only {}. Then Truthy(t) is t by structure.
func TruthyKeeps(t *Type) bool {
	if len(t.refs) > 0 {
		return false
	}
	if t.any || t.IsNever() {
		return true
	}
	if t.null || (t.str == strLits && hasLit(t, "")) || (t.list != nil && t.list.IsNever()) {
		return false
	}
	return t.rec == nil || len(t.rec.Fields) > 0 || !t.rec.Rest.IsNever()
}

// truthyWhole reports whether a reference stays whole under Truthy (F17
// 12.5 item 8): its definition has no null, no literal set with "", no
// never[] and no record that can be empty, one with no required field. A
// union cannot be empty: each variant requires its tag.
func truthyWhole(m *Meter, d *Type) bool {
	if d.any || d.null || (d.str == strLits && hasLit(d, "")) || (d.list != nil && d.list.IsNever()) {
		return false
	}
	if d.rec == nil || d.uni != nil {
		return true
	}
	for _, f := range d.rec.Fields {
		m.Tick()
		if !f.Optional {
			return true
		}
	}
	return false
}

// Falsy is the type of the falsy values of t (4.4).
func Falsy(t *Type) *Type { return (*Meter)(nil).Falsy(t) }

// Falsy is Falsy, metered.
func (m *Meter) Falsy(t *Type) *Type {
	t = t.u()
	if t.any || t.IsNever() {
		return t
	}
	r := &Type{null: t.null, boolean: t.boolean, num: t.num}
	switch t.str {
	case strAll:
		r.str, r.lit0 = strLits, []string{""}
	case strLits:
		if hasLit(t, "") {
			r.str, r.lit0 = strLits, []string{""}
		}
	}
	if t.list != nil {
		r.list = Never
	}
	if t.rec != nil {
		req := false
		for _, f := range t.rec.Fields {
			m.Tick()
			if !f.Optional {
				req = true
				break
			}
		}
		if !req {
			r.rec = &Record{Rest: Never}
		}
	}
	return r
}

// Overlap is overlap(a, b) of 4.5.
func Overlap(a, b *Type) bool { return (*Meter)(nil).Overlap(a, b) }

// Overlap is Overlap, metered.
func (m *Meter) Overlap(a, b *Type) bool {
	a, b = a.u(), b.u()
	if a.IsNever() || b.IsNever() {
		return false
	}
	if a.any || b.any {
		return true
	}
	if (a.null && b.null) || (a.boolean && b.boolean) || (a.num != numNone && b.num != numNone) ||
		(a.list != nil && b.list != nil) || (a.rec != nil && b.rec != nil) {
		return true
	}
	if a.str != strNone && b.str != strNone {
		if a.str == strLits && b.str == strLits {
			small, large := a, b
			if litLen(small) > litLen(large) {
				small, large = large, small
			}
			if !eachLit(small, func(l string) bool { m.Tick(); return !hasLit(large, l) }) {
				return true
			}
		} else {
			return true
		}
	}
	for _, o := range a.opaque {
		m.Tick()
		if contains(b.opaque, o) {
			return true
		}
	}
	return false
}

// HasOpaque is has-opaque(t) of 4.5. A definition is looked at once.
func HasOpaque(t *Type) bool { return (*Meter)(nil).HasOpaque(t) }

// HasOpaque is HasOpaque, metered.
func (m *Meter) HasOpaque(t *Type) bool { return hasOpaque(t, &walkSeen{names: visited{}, m: m}) }

// walkSeen is what a walk that looks for a part has looked at: the names
// whose definitions it entered, and the lists and records it walked to the
// end. A part met again is not walked again: it held nothing the first time,
// or the walk would have stopped. So a part shared at many places is walked
// once.
type walkSeen struct {
	names visited
	types map[*Type]bool
	m     *Meter
}

// enter reports whether t is to be walked: false for a list or a record
// walked before.
func (w *walkSeen) enter(t *Type) bool {
	w.m.Tick()
	if t.list == nil && t.rec == nil {
		return true
	}
	if w.types[t] {
		return false
	}
	if w.types == nil {
		w.types = map[*Type]bool{}
	}
	w.types[t] = true
	return true
}

func hasOpaque(t *Type, seen *walkSeen) bool {
	if t.any {
		return false
	}
	if len(t.opaque) > 0 {
		return true
	}
	if !seen.enter(t) {
		return false
	}
	for _, n := range t.refs {
		if !seen.names[n] {
			seen.names[n] = true
			if hasOpaque(n.def, seen) {
				return true
			}
		}
	}
	if t.list != nil && hasOpaque(t.list, seen) {
		return true
	}
	for _, r := range variants(t.plain()) {
		for _, f := range r.Fields {
			seen.m.Tick() // a field of a kind with no part is not entered
			if hasOpaque(f.Type, seen) {
				return true
			}
		}
		if hasOpaque(r.Rest, seen) {
			return true
		}
	}
	return false
}

// HasAny is has-any(t) of 05-types.md 4.5: t is any, or an element, field or
// rest type of t has any, at any depth. A definition is looked at once.
func HasAny(t *Type) bool { return (*Meter)(nil).HasAny(t) }

// HasAny is HasAny, metered.
func (m *Meter) HasAny(t *Type) bool { return hasAny(t, &walkSeen{names: visited{}, m: m}) }

func hasAny(t *Type, seen *walkSeen) bool {
	if t.any {
		return true
	}
	if !seen.enter(t) {
		return false
	}
	for _, n := range t.refs {
		if !seen.names[n] {
			seen.names[n] = true
			if hasAny(n.def, seen) {
				return true
			}
		}
	}
	if t.list != nil && hasAny(t.list, seen) {
		return true
	}
	for _, r := range variants(t.plain()) {
		for _, f := range r.Fields {
			seen.m.Tick() // a field of any is not entered
			if hasAny(f.Type, seen) {
				return true
			}
		}
		if hasAny(r.Rest, seen) {
			return true
		}
	}
	return false
}

// Finite reports whether t is finite (4.5). A reference is not: its
// definition has a list or a record.
func Finite(t *Type) bool {
	return !t.any && len(t.refs) == 0 && t.num == numNone && t.str != strAll && t.list == nil && t.rec == nil &&
		len(t.opaque) == 0 && len(t.vars) == 0
}

// Depth is the depth of a type (2.5). A type shared at many places, as a
// schema's $ref gives, is measured once.
func Depth(t *Type) int { return (*Meter)(nil).Depth(t) }

// Depth is Depth, metered: a part not measured before is a turn.
func (m *Meter) Depth(t *Type) int {
	if t.any || (t.list == nil && t.rec == nil) {
		return 0
	}
	if d := atomic.LoadInt32(&t.depth); d > 0 {
		return int(d - 1)
	}
	m.Tick()
	d := -1
	if t.list != nil {
		d = max(d, m.Depth(t.list))
	}
	if t.rec != nil {
		for _, f := range t.rec.Fields {
			m.Tick() // a field's depth may be known already
			d = max(d, m.Depth(f.Type))
		}
		d = max(d, m.Depth(t.rec.Rest))
	}
	atomic.StoreInt32(&t.depth, int32(d+2))
	return d + 1
}

// MaxSize is the limit on the size of a type (05-types.md 20.7).
// The specification fixes it.
const MaxSize = 100000

// MaxVariants is the most variants of one tagged union (package F5 2.6
// item 3, 05-types.md 20.9): the default and the most. A host may set a
// lower limit for program types and the Unite of facts (03-host.md 3.6.1).
const MaxVariants = 256

// UniteBound is a bound on the variants of the map alternative of a Unite
// of a and b, plain types: the variants of each side, which uniteMap takes
// or drops, never adds to (4.5).
func UniteBound(a, b *Type) int { return len(ownVariants(a)) + len(ownVariants(b)) }

// UnionOver reports whether the map alternative of t, a Unite, is a union
// of more than MaxVariants variants: a Unite of two facts that gives no
// fact (F5 5.4 item 4). The parts of t, from types within the limit, are
// within it.
func UnionOver(t *Type) bool { return t.uni != nil && len(t.uni.Variants) > MaxVariants }

// UnionOverLimit is UnionOver with the environment's limit of variants,
// from 1 to MaxVariants (F5 2.6 item 5).
func UnionOverLimit(t *Type, limit int) bool {
	return t.uni != nil && len(t.uni.Variants) > min(limit, MaxVariants)
}

// OverVariants reports whether a union in t, at any depth of its parts, has
// more than MaxVariants variants (F5 2.6 item 3). Each union is counted
// alone. As for Size, the variants of a union are its parts and its flat is
// not, and a reference's definition is not entered: it was tested where it
// was declared.
func OverVariants(t *Type) bool { return (*Meter)(nil).OverVariants(t) }

// OverVariants is OverVariants, metered: a part not measured before is a
// turn. The answer is kept with each type, as the size is.
func (m *Meter) OverVariants(t *Type) bool {
	if t.list == nil && t.rec == nil {
		return false
	}
	switch atomic.LoadInt32(&t.vover) {
	case 1:
		return false
	case 2:
		return true
	}
	m.Tick()
	over := len(ownVariants(t)) > MaxVariants
	if !over && t.list != nil {
		over = m.OverVariants(t.list)
	}
	if !over && t.rec != nil {
	recs:
		for _, r := range ownVariants(t) {
			m.Tick()
			for _, f := range r.Fields {
				m.Tick() // a field's answer may be known already
				if m.OverVariants(f.Type) {
					over = true
					break recs
				}
			}
			if m.OverVariants(r.Rest) {
				over = true
				break
			}
		}
	}
	v := int32(1)
	if over {
		v = 2
	}
	atomic.StoreInt32(&t.vover, v)
	return over
}

// OverVariantsLimit is OverVariants with a limit from 1 to MaxVariants: a
// host's lower limit of variants, for a program type (F5 2.6 item 3). At
// MaxVariants it is OverVariants. Below it, the answer is not kept with the
// type, and each part is walked once.
func (m *Meter) OverVariantsLimit(t *Type, limit int) bool {
	if m.OverVariants(t) {
		return true
	}
	if limit >= MaxVariants {
		return false
	}
	seen := map[*Type]bool{}
	var over func(t *Type) bool
	over = func(t *Type) bool {
		if t == nil || (t.list == nil && t.rec == nil) || seen[t] {
			return false
		}
		seen[t] = true
		m.Tick()
		if len(ownVariants(t)) > limit {
			return true
		}
		if t.list != nil && over(t.list) {
			return true
		}
		if t.rec != nil {
			for _, r := range ownVariants(t) {
				m.Tick()
				for _, f := range r.Fields {
					if over(f.Type) {
						return true
					}
				}
				if over(r.Rest) {
					return true
				}
			}
		}
		return false
	}
	return over(t)
}

// Size is the size of a type written out with no sharing (20.7), saturated
// at MaxSize + 1. It is computed once per type from the sizes of its parts,
// so it never expands the type.
func Size(t *Type) int { return (*Meter)(nil).Size(t) }

// Size is Size, metered: a part not measured before is a turn.
func (m *Meter) Size(t *Type) int {
	if s := atomic.LoadInt32(&t.size); s > 0 {
		return int(s)
	}
	m.Tick()
	n := 0
	add := func(k int) {
		n += k
		if n > MaxSize {
			n = MaxSize + 1
		}
	}
	if t.any {
		n = 1
	} else {
		if t.null {
			add(1)
		}
		if t.boolean {
			add(1)
		}
		if t.num != numNone {
			add(1)
		}
		switch t.str {
		case strAll:
			add(1)
		case strLits:
			// Each string counts 1 and its text (20.7).
			add(litLen(t))
			add(litText(m, t))
		}
		if t.list != nil {
			add(1 + m.Size(t.list))
		}
		if t.rec != nil {
			// F5 2.6: a union is the sum of its variants; flat is not counted.
			for _, r := range ownVariants(t) {
				m.Tick()
				add(1 + keyText(m, r) + docText(m, r))
				for _, f := range r.Fields {
					m.Tick() // a field's size may be known already
					add(m.Size(f.Type))
				}
				if !r.Rest.IsNever() {
					add(m.Size(r.Rest))
				}
			}
		}
		// An opaque name and a reference count 1 and the text of the name
		// (20.7, F17 12.6); a type variable counts 1.
		add(len(t.opaque) + len(t.vars) + len(t.refs))
		for _, o := range t.opaque {
			add(StrSize(o))
		}
		for _, r := range t.refs {
			add(StrSize(r.Name))
		}
		if n == 0 {
			n = 1 // never
		}
	}
	atomic.StoreInt32(&t.size, int32(n))
	return n
}

// StrSize is the size a string adds to a type as its text (20.7): its
// weight in UTF-16 code units (02-evaluation.md 4 item 2) divided by 64,
// rounded down. A string of fewer than 64 bytes has a weight under 64, so
// it adds nothing and is not read.
func StrSize(s string) int {
	if len(s) < 64 {
		return 0
	}
	return int(value.Weight(s) / 64)
}

// sat saturates a count of text at MaxSize + 1.
func sat(n int) int { return min(n, MaxSize+1) }

// litText is the text the strings of t's literal set add to its size,
// saturated at MaxSize + 1, kept with t. A type with no literal set has
// none, whatever a clone it was made from kept.
func litText(m *Meter, t *Type) int {
	if t.str != strLits {
		return 0
	}
	if x := atomic.LoadInt32(&t.litx); x > 0 {
		return int(x - 1)
	}
	n := 0
	eachLit(t, func(l string) bool {
		m.Tick()
		n = sat(n + StrSize(l))
		return true
	})
	atomic.StoreInt32(&t.litx, int32(n+1))
	return n
}

// keyText is the text the keys of r add to its size, saturated at MaxSize
// + 1, kept with r.
func keyText(m *Meter, r *Record) int {
	if x := atomic.LoadInt32(&r.keyx); x > 0 {
		return int(x - 1)
	}
	n := 0
	for _, f := range r.Fields {
		m.Tick()
		n = sat(n + StrSize(f.Key))
	}
	atomic.StoreInt32(&r.keyx, int32(n+1))
	return n
}

// docText is the text the field descriptions of r add to its size,
// saturated at MaxSize + 1, kept with r (05-types.md 20.7, R436).
func docText(m *Meter, r *Record) int {
	if x := atomic.LoadInt32(&r.docx); x > 0 {
		return int(x - 1)
	}
	n := 0
	for _, f := range r.Fields {
		m.Tick()
		n = sat(n + StrSize(f.Doc))
	}
	atomic.StoreInt32(&r.docx, int32(n+1))
	return n
}

// unionText is the text of the union of two literal sets, from the text of
// each and the strings they share: shared names the strings found in both.
// A set at the saturation bound gives 0, not known, and the union is weighed
// when its size is asked.
func unionText(m *Meter, a, b *Type, shared int) int32 {
	ta, tb := litText(m, a), litText(m, b)
	if ta > MaxSize || tb > MaxSize {
		return 0
	}
	return int32(ta+tb-shared) + 1
}

// Equal reports whether two types are the same type: the same by structure
// (F5 2.5), coinductive over references (F17 12.4). One computation.
func Equal(a, b *Type) bool { return (*Meter)(nil).Equal(a, b) }

// Equal is Equal, metered.
func (m *Meter) Equal(a, b *Type) bool {
	c := newRctx(m)
	r := c.equal(a, b)
	c.done()
	return r
}

// equalPlain compares two types with no reference at the top, alternative
// by alternative in the order of printing (F17 12.5 item 6): bool, number,
// string, list, map, the opaque names, null. It stops at the first that
// differs, so a list or map compared before a null that differs still
// counts its pairs.
func (c *rctx) equalPlain(a, b *Type) bool {
	if a.any != b.any || a.boolean != b.boolean || a.num != b.num || a.str != b.str || !eqLits(c.m, a, b) {
		return false
	}
	if (a.list == nil) != (b.list == nil) || (a.list != nil && !c.equal(a.list, b.list)) {
		return false
	}
	if (a.rec == nil) != (b.rec == nil) || (a.uni == nil) != (b.uni == nil) {
		return false
	}
	switch {
	case a.uni != nil:
		if !c.sameUnion(a.uni, b.uni) {
			return false
		}
	case a.rec != nil:
		if !c.sameRec(a.rec, b.rec) {
			return false
		}
	}
	return eqStrings(c.m, a.opaque, b.opaque) && eqStrings(c.m, a.vars, b.vars) && a.null == b.null
}

func eqStrings(m *Meter, a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 || &a[0] == &b[0] {
		return true // one set, shared
	}
	for i := range a {
		m.Tick()
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Subst replaces each type variable by its solution, an unbound one by
// never (13.5 steps 5 and 6).
func Subst(t *Type, sol map[string]*Type) *Type { return (*Meter)(nil).Subst(t, sol) }

// Subst is Subst, metered.
func (m *Meter) Subst(t *Type, sol map[string]*Type) *Type {
	if t.any {
		return t
	}
	if len(t.vars) == 0 && !hasVars(m, t) {
		return t
	}
	c := t.clone()
	c.vars = nil
	if c.list != nil {
		c.list = m.Subst(c.list, sol)
	}
	if c.rec != nil {
		fs := make([]Field, len(c.rec.Fields))
		for i, f := range c.rec.Fields {
			m.Tick()
			fs[i] = Field{Key: f.Key, Type: m.Subst(f.Type, sol), Optional: f.Optional, Doc: f.Doc}
		}
		c.rec = &Record{Fields: fs, Rest: m.Subst(c.rec.Rest, sol)}
	}
	var r *Type = c
	for _, v := range t.vars {
		s := sol[v]
		if s == nil {
			s = Never
		}
		r = m.Join(r, s)
	}
	return r
}

func hasVars(m *Meter, t *Type) bool {
	m.Tick()
	if len(t.vars) > 0 {
		return true
	}
	if t.list != nil && hasVars(m, t.list) {
		return true
	}
	if t.rec != nil {
		for _, f := range t.rec.Fields {
			if hasVars(m, f.Type) {
				return true
			}
		}
		return hasVars(m, t.rec.Rest)
	}
	return false
}

// HasVars reports whether t holds a type variable at any depth.
func HasVars(t *Type) bool { return hasVars(nil, t) }

// VarsIn lists the type variables in t at any depth.
func VarsIn(t *Type, into map[string]bool) { (*Meter)(nil).VarsIn(t, into) }

// VarsIn is VarsIn, metered.
func (m *Meter) VarsIn(t *Type, into map[string]bool) {
	m.Tick()
	for _, v := range t.vars {
		into[v] = true
	}
	if t.list != nil {
		m.VarsIn(t.list, into)
	}
	if t.rec != nil {
		for _, f := range t.rec.Fields {
			m.VarsIn(f.Type, into)
		}
		m.VarsIn(t.rec.Rest, into)
	}
}

// String prints a type by 3.9.
func (t *Type) String() string { return (*Meter)(nil).String(t) }

// String prints t by 3.9, metered.
func (m *Meter) String(t *Type) string {
	w := &textBuf{limit: -1, m: m}
	t.writeText(w)
	return string(w.b)
}

// CutLimit is the bytes of printed text that CutText keeps. A message cuts
// a parameter at 64 code points (03-host.md 3.8.3); any 272 bytes or more
// of the start of a text hold more than 64 code points and decide the cut
// as the whole text does, a code point being at most 4 bytes.
const CutLimit = 512

// CutText is the start of the printed text of t: all of it when it is at
// most CutLimit bytes, else its first CutLimit bytes, which may end inside
// a code point. A message's cut of it is the cut of the whole text, and the
// type is never written out whole, however large its text.
func CutText(t *Type) string {
	return CutTextBytes(t, CutLimit)
}

// CutTextBytes is the start of the printed text of t, stopping once limit
// bytes have been written.
func CutTextBytes(t *Type, limit int) string {
	if limit <= 0 {
		return ""
	}
	w := &textBuf{limit: limit}
	t.writeText(w)
	return string(w.b)
}

// textBuf collects printed type text. With a limit of 0 or more it keeps
// that many bytes at most, and the printer stops once it is full. The
// printer ticks m at each part it prints.
type textBuf struct {
	b     []byte
	limit int
	m     *Meter
}

func (w *textBuf) full() bool { return w.limit >= 0 && len(w.b) >= w.limit }

func (w *textBuf) str(s string) {
	if w.full() {
		return
	}
	if w.limit >= 0 && len(w.b)+len(s) > w.limit {
		s = s[:w.limit-len(w.b)]
	}
	w.b = append(w.b, s...)
}

func (w *textBuf) byte(c byte) {
	if !w.full() {
		w.b = append(w.b, c)
	}
}

// writeText prints t by 3.9: its parts in order, joined by " | ".
func (t *Type) writeText(w *textBuf) {
	w.m.Tick()
	if t.any {
		w.str("any")
		return
	}
	n := 0
	sep := func() bool {
		w.m.Tick()
		if n > 0 {
			w.str(" | ")
		}
		n++
		return !w.full()
	}
	if t.boolean && sep() {
		w.str("bool")
	}
	switch t.num {
	case numInt:
		if sep() {
			w.str("int")
		}
	case numFloat:
		if sep() {
			w.str("float")
		}
	}
	switch t.str {
	case strAll:
		if sep() {
			w.str("string")
		}
	case strLits:
		for _, l := range t.litsM(w.m) {
			if !sep() {
				return
			}
			quoteTo(w, l)
		}
	}
	if t.list != nil && sep() {
		paren := t.list.listParen(w.m)
		if paren {
			w.byte('(')
		}
		t.list.writeText(w)
		if paren {
			w.byte(')')
		}
		w.str("[]")
	}
	switch {
	case t.uni != nil: // F5 2.4: the variants, by the least string of each tag set
		for _, v := range t.uni.Variants {
			if !sep() {
				return
			}
			v.writeText(w)
		}
	case t.rec != nil:
		if sep() {
			t.rec.writeText(w)
		}
	}
	for _, o := range t.opaque {
		if sep() {
			w.str(o)
		}
	}
	// F17 12.7: a reference prints by its name, after the opaque names.
	for _, r := range t.refs {
		if sep() {
			w.str(r.Name)
		}
	}
	for _, v := range t.vars {
		if sep() {
			w.str(v)
		}
	}
	if t.null && sep() {
		w.str("null")
	}
	if n == 0 {
		w.str("never")
	}
}

// listParen reports whether t, printed as a list's element, is put in
// parentheses: when its text has " | " outside brackets and strings. When
// every name printed in t is a plain word, as the rules for names make it
// (03-host.md 3.3.3 item 4, type text), that is when t has two parts or
// more, each part's own text having brackets that match; otherwise the text
// itself is looked at.
func (t *Type) listParen(m *Meter) bool {
	if oddNames(m, t) {
		return strings.Contains(topLevel(m.String(t)), " | ")
	}
	if t.any {
		return false
	}
	k := len(t.opaque) + len(t.refs) + len(t.vars)
	for _, b := range []bool{t.null, t.boolean, t.num != numNone, t.str == strAll, t.list != nil, t.rec != nil && t.uni == nil} {
		if b {
			k++
		}
	}
	if t.str == strLits {
		k += litLen(t)
	}
	if t.uni != nil {
		k += len(t.uni.Variants)
	}
	return k >= 2
}

// oddNames reports whether a name printed bare in t, at any depth, has a
// character that topLevel reads: a quote, a bracket, a bar, a backslash or
// a space. It is cached, as hasDeepRefs is.
func oddNames(m *Meter, t *Type) bool {
	switch atomic.LoadInt32(&t.odd) {
	case 1:
		return false
	case 2:
		return true
	}
	odd := func(s string) bool { return strings.ContainsAny(s, "\"(){}<>[]|\\ ") }
	has := false
	for _, s := range t.opaque {
		m.Tick()
		has = has || odd(s)
	}
	for _, s := range t.vars {
		m.Tick()
		has = has || odd(s)
	}
	for _, r := range t.refs {
		m.Tick()
		has = has || odd(r.Name)
	}
	if !has && t.list != nil {
		has = oddNames(m, t.list)
	}
	recs := ownVariants(t)
	if t.rec != nil {
		recs = append(recs[:len(recs):len(recs)], t.rec)
	}
	for _, r := range recs {
		for _, f := range r.Fields {
			m.Tick()
			has = has || oddNames(m, f.Type)
		}
		if r.Rest != nil {
			has = has || oddNames(m, r.Rest)
		}
	}
	v := int32(1)
	if has {
		v = 2
	}
	atomic.StoreInt32(&t.odd, v)
	return has
}

// topLevel blanks out the bracketed parts of printed text, so that a " | "
// inside them is not seen.
func topLevel(s string) string {
	b := []byte(s)
	depth := 0
	inStr := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case inStr:
			if c == '\\' {
				b[i] = 'x'
				i++
				if i < len(b) {
					b[i] = 'x'
				}
				continue
			}
			if c == '"' {
				inStr = false
			}
			b[i] = 'x'
		case c == '"':
			inStr = true
			if depth > 0 {
				b[i] = 'x'
			}
		case c == '(' || c == '{' || c == '<' || c == '[':
			depth++
		case c == ')' || c == '}' || c == '>' || c == ']':
			depth--
		default:
			if depth > 0 {
				b[i] = 'x'
			}
		}
	}
	return string(b)
}

// String prints a record by 3.9.
func (r *Record) String() string {
	w := &textBuf{limit: -1}
	r.writeText(w)
	return string(w.b)
}

func (r *Record) writeText(w *textBuf) {
	if len(r.Fields) == 0 {
		if r.Rest.IsNever() {
			w.str("{}")
			return
		}
		w.str("map<")
		r.Rest.writeText(w)
		w.byte('>')
		return
	}
	w.byte('{')
	for i, f := range r.Fields {
		w.m.Tick()
		if w.full() {
			return
		}
		if i > 0 {
			w.str(", ")
		}
		if isWord(f.Key) {
			w.str(f.Key)
		} else {
			quoteTo(w, f.Key)
		}
		if f.Optional {
			w.byte('?')
		}
		w.str(": ")
		f.Type.writeText(w)
	}
	switch {
	case r.Rest.any:
		w.str(", ...")
	case !r.Rest.IsNever():
		w.str(", ...")
		r.Rest.writeText(w)
	}
	w.byte('}')
}

func isWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !ok {
			return false
		}
	}
	return true
}

// quote is the JSON form of a string (01-language.md 12).
func quote(s string) string {
	w := &textBuf{limit: -1}
	quoteTo(w, s)
	return string(w.b)
}

// quoteTo writes the JSON form of a string, and stops once w is full.
func quoteTo(w *textBuf, s string) {
	w.byte('"')
	const hex = "0123456789abcdef"
	for i := 0; i < len(s); i++ {
		if w.full() {
			return
		}
		if i&1023 == 1023 {
			w.m.Tick()
		}
		c := s[i]
		switch c {
		case '"':
			w.str(`\"`)
		case '\\':
			w.str(`\\`)
		case '\b':
			w.str(`\b`)
		case '\f':
			w.str(`\f`)
		case '\n':
			w.str(`\n`)
		case '\r':
			w.str(`\r`)
		case '\t':
			w.str(`\t`)
		default:
			if c < 0x20 {
				w.str(`\u00`)
				w.byte(hex[c>>4])
				w.byte(hex[c&15])
			} else {
				w.byte(c)
			}
		}
	}
	w.byte('"')
}

// Close makes the rest of each closable record of t never and drops its
// mark, at every depth (package F1 4.1 item 3). A recursive name gets a
// closed name of its own, with the same name.
func Close(t *Type) *Type {
	return (&closer{memo: map[*Type]*Type{}, names: map[*Named]*Named{}}).closeT(t)
}

type closer struct {
	memo  map[*Type]*Type
	names map[*Named]*Named
}

func (k *closer) name(n *Named) *Named {
	if m, ok := k.names[n]; ok {
		return m
	}
	m := &Named{Name: n.Name, seq: n.seq}
	k.names[n] = m
	m.def = k.closeT(n.def)
	return m
}

func (k *closer) closeT(t *Type) *Type {
	if t.any || (t.list == nil && t.rec == nil && len(t.refs) == 0) {
		return t
	}
	if c, ok := k.memo[t]; ok {
		return c
	}
	c := t.clone()
	if len(t.refs) > 0 {
		rs := make([]*Named, len(t.refs))
		for i, n := range t.refs {
			rs[i] = k.name(n)
		}
		c.refs = rs
	}
	if c.list != nil {
		c.list = k.closeT(c.list)
	}
	closeRec := func(r *Record) *Record {
		fs := make([]Field, len(r.Fields))
		for i, f := range r.Fields {
			fs[i] = Field{Key: f.Key, Type: k.closeT(f.Type), Optional: f.Optional, Doc: f.Doc}
		}
		rest := k.closeT(r.Rest)
		if r.Closable {
			rest = Never
		}
		return &Record{Fields: fs, Rest: rest}
	}
	switch {
	case c.uni != nil: // F5 8.2: Close closes each variant
		vs := make([]*Record, len(c.uni.Variants))
		for i, v := range c.uni.Variants {
			vs[i] = closeRec(v)
		}
		u := MapOfVariants(vs)
		c.rec, c.uni = u.rec, u.uni
	case c.rec != nil:
		c.rec = closeRec(c.rec)
	}
	k.memo[t] = c
	return c
}
