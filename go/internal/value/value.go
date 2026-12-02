// Package value holds the value model of the evaluator. Values are plain Go
// values, read in place (spec/core/03-host.md 3.4):
//
//	null    nil
//	bool    bool
//	number  float64 once read; a host may supply any Go integer or float type
//	string  string, valid UTF-8 once read
//	list    []any, or a host slice or array of another element type
//	map     map[string]any, or a host map with string keys
//	opaque  any other value; a value that implements Opaque names its type
//
// A nil pointer is null, whatever its type implements.
//
// A value the language builds is always one of nil, bool, float64, string,
// []any and map[string]any.
package value

import (
	"encoding"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"
)

// Kind is one of the seven kinds of value (01-language.md 6.1).
type Kind uint8

// The seven kinds.
const (
	Null Kind = iota
	Bool
	Number
	String
	List
	Map
	OpaqueKind
)

var kindNames = [...]string{"null", "bool", "number", "string", "list", "map", "opaque"}

// String returns the name of the kind as type() gives it.
func (k Kind) String() string { return kindNames[k] }

// Opaque is implemented by a host value that is an opaque value of a declared
// opaque type. OpaqueType returns the type's name.
type Opaque interface {
	OpaqueType() string
}

// MaxWhole is 2^53 - 1, the largest whole number.
const MaxWhole = 9007199254740991

// maxPtrDepth bounds pointer dereferencing in KindOf and Read so a cyclic
// Go pointer (e.g., var x any; x = &x) cannot overflow the stack.
const maxPtrDepth = 64

// deepPointer wraps a pointer that reached maxPtrDepth in Read so subsequent
// KindOf / Equal / typed dispatch sees OpaqueKind directly instead of
// dereferencing the remaining pointer chain again. It holds the original host
// pointer so Unwrap restores it at the host boundary.
type deepPointer struct {
	v any
}

// Unwrap removes any internal deepPointer wrapper before a value crosses back
// to the host.
func Unwrap(v any) any {
	if d, ok := v.(deepPointer); ok {
		return d.v
	}
	return v
}

// IsDeepPointer reports whether v is wrapped in a deepPointer.
func IsDeepPointer(v any) bool {
	_, ok := v.(deepPointer)
	return ok
}

type containerKey struct {
	ptr uintptr
	n   int // -1 for map[string]any, len(s) for []any
}

type unwrapEntry struct {
	v       any
	changed bool
}

// UnwrapDeep removes deepPointer wrappers from v and, copy-on-write, from any
// []any or map[string]any containers reachable from v. Containers without a
// deepPointer are returned untouched; cyclic containers are visited once.
func UnwrapDeep(v any) any {
	switch x := v.(type) {
	case deepPointer:
		return x.v
	case []any, map[string]any:
		u, _ := unwrapDeep(v, map[containerKey]unwrapEntry{})
		return u
	default:
		return v
	}
}

func unwrapDeep(v any, seen map[containerKey]unwrapEntry) (any, bool) {
	switch x := v.(type) {
	case deepPointer:
		return x.v, true
	case []any:
		if len(x) == 0 {
			return v, false
		}
		key := containerKey{ptr: uintptr(unsafe.Pointer(unsafe.SliceData(x))), n: len(x)}
		if prev, ok := seen[key]; ok {
			return prev.v, prev.changed
		}
		seen[key] = unwrapEntry{v: v}
		var cp []any
		for i, elem := range x {
			u, changed := unwrapDeep(elem, seen)
			if cp != nil {
				cp[i] = u
			} else if changed {
				cp = make([]any, len(x))
				copy(cp, x[:i])
				cp[i] = u
			}
		}
		if cp != nil {
			seen[key] = unwrapEntry{v: cp, changed: true}
			return cp, true
		}
		return v, false
	case map[string]any:
		if len(x) == 0 {
			return v, false
		}
		key := containerKey{ptr: reflect.ValueOf(x).Pointer(), n: -1}
		if prev, ok := seen[key]; ok {
			return prev.v, prev.changed
		}
		seen[key] = unwrapEntry{v: v}
		var cp map[string]any
		for k, elem := range x {
			u, changed := unwrapDeep(elem, seen)
			if cp != nil {
				cp[k] = u
			} else if changed {
				cp = make(map[string]any, len(x))
				for k2, v2 := range x {
					cp[k2] = v2
				}
				cp[k] = u
			}
		}
		if cp != nil {
			seen[key] = unwrapEntry{v: cp, changed: true}
			return cp, true
		}
		return v, false
	default:
		return v, false
	}
}

// KindOf returns the kind of a value.
func KindOf(v any) Kind {
	return kindOf(v, 0)
}

func kindOf(v any, ptrDepth int) Kind {
	switch v := v.(type) {
	case nil:
		return Null
	case bool:
		return Bool
	case float64, int, int64, int32, int16, int8, uint, uint64, uint32, uint16, uint8, float32:
		return Number
	case string:
		return String
	case []any:
		return List
	case map[string]any:
		return Map
	case Opaque:
		if nilPointer(v) {
			return Null // R411: a nil pointer is null, an opaque type's among them
		}
		return OpaqueKind
	case deepPointer:
		return OpaqueKind
	default:
		return reflectKind(v, ptrDepth)
	}
}

// nilPointer reports whether v is a nil pointer of some type.
func nilPointer(v any) bool {
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

func reflectKind(v any, ptrDepth int) Kind {
	if m, ok := v.(encoding.TextMarshaler); ok {
		// F1 6.2: a text type, and null when MarshalText fails.
		if _, ok := marshalText(m); ok {
			return String
		}
		return Null
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Bool: // F1 6.2: a named type is presented by its kind
		return Bool
	case reflect.String:
		return String
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64:
		return Number
	case reflect.Slice, reflect.Array:
		return List // F1 6.2: a nil slice is an empty list
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return OpaqueKind
		}
		return Map // F1 6.2: a nil map is an empty map
	case reflect.Struct:
		return Map // F1 6.2: a struct presents its fields
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return Null
		}
		if rv.Kind() == reflect.Pointer {
			if ptrDepth >= maxPtrDepth {
				return OpaqueKind
			}
			return kindOf(rv.Elem().Interface(), ptrDepth+1) // F1 6.2: *T is T or null
		}
	}
	return OpaqueKind
}

// ReadError is the reason a host value cannot enter the language.
type ReadError uint8

// The reasons.
const (
	ReadOK ReadError = iota
	ReadRange
)

// Read turns a host value into the form the evaluator works on: a number to
// float64, a string to valid UTF-8 (03-host.md 3.4.5), a nil slice, map or pointer to
// nil. Containers are left as they are; their elements are read when an
// operation yields them. A host integer whose magnitude is over 2^53 - 1, a
// NaN and an infinity give ReadRange (03-host.md 3.4.4).
func Read(v any) (any, ReadError) {
	return readAt(v, v, 0, false)
}

// ReadRaw is Read, but a string is given as the host has it, not yet made
// valid UTF-8: a writer can test its length before it scans its bytes.
// Valid then gives the string Read gives.
func ReadRaw(v any) (any, ReadError) {
	return readAt(v, v, 0, true)
}

// Valid is s made valid UTF-8, as Read makes a string (03-host.md 3.4.5).
func Valid(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return ReplaceInvalid(s)
}

func readAt(orig, v any, ptrDepth int, raw bool) (any, ReadError) {
	switch x := v.(type) {
	case nil, bool, []any, map[string]any:
		return v, ReadOK
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, ReadRange
		}
		if x == 0 {
			return 0.0, ReadOK
		}
		return x, ReadOK
	case string:
		if raw || utf8.ValidString(x) {
			return x, ReadOK
		}
		return ReplaceInvalid(x), ReadOK
	case int:
		return readInt(int64(x))
	case int64:
		return readInt(x)
	case int32:
		return Num(float64(x)), ReadOK
	case int16:
		return Num(float64(x)), ReadOK
	case int8:
		return Num(float64(x)), ReadOK
	case uint:
		return readUint(uint64(x))
	case uint64:
		return readUint(x)
	case uint32:
		return Num(float64(x)), ReadOK
	case uint16:
		return Num(float64(x)), ReadOK
	case uint8:
		return Num(float64(x)), ReadOK
	case float32:
		return readAt(orig, float64(x), ptrDepth, raw)
	case Opaque:
		if nilPointer(v) {
			return nil, ReadOK // R411: a nil pointer is null
		}
		return v, ReadOK
	case deepPointer:
		return v, ReadOK
	case encoding.TextMarshaler:
		if s, ok := marshalText(x); ok {
			return readAt(s, s, 0, raw)
		}
		return nil, ReadOK // null when MarshalText fails (F1 6.2)
	}
	switch rv := reflect.ValueOf(v); rv.Kind() {
	case reflect.Pointer:
		if rv.IsNil() {
			return nil, ReadOK
		}
		if ptrDepth >= maxPtrDepth {
			return deepPointer{orig}, ReadOK
		}
		return readAt(orig, rv.Elem().Interface(), ptrDepth+1, raw)
	// F1 6.2: a value of a named bool, string or number type, such as
	// time.Duration, is read as one of its kind.
	case reflect.Bool:
		return rv.Bool(), ReadOK
	case reflect.String:
		return readAt(orig, rv.String(), ptrDepth, raw)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return readInt(rv.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return readUint(rv.Uint())
	case reflect.Float32, reflect.Float64:
		return readAt(orig, rv.Float(), ptrDepth, raw)
	}
	if KindOf(v) == Null {
		return nil, ReadOK
	}
	return v, ReadOK
}

func readInt(x int64) (any, ReadError) {
	if x > MaxWhole || x < -MaxWhole {
		return nil, ReadRange
	}
	return Num(float64(x)), ReadOK
}

func readUint(x uint64) (any, ReadError) {
	if x > MaxWhole {
		return nil, ReadRange
	}
	return Num(float64(x)), ReadOK
}

// smallNums holds the whole numbers 0 to 1023 as values, so that making one
// of them a value allocates nothing.
var smallNums = func() (t [1024]any) {
	for i := range t {
		t[i] = float64(i)
	}
	return
}()

// midNums holds the whole numbers 1024 to 16383 as values, each made the
// first time it is needed. The table's size is fixed, so it does not grow
// with what a host passes; it is safe for many goroutines.
var midNums [16384 - 1024]atomic.Pointer[any]

// Num makes a number a value. A whole number from 0 to 16383 is taken from
// a table and allocates nothing after its first use; -0 gives 0, as the
// language has one zero.
func Num(f float64) any {
	if f >= 0 && f < 1024 {
		if i := int(f); float64(i) == f {
			return smallNums[i]
		}
	} else if f >= 1024 && f < 16384 {
		if i := int(f); float64(i) == f {
			return midNum(i)
		}
	}
	return f
}

func midNum(i int) any {
	slot := &midNums[i-1024]
	if p := slot.Load(); p != nil {
		return *p
	}
	p := new(any)
	*p = float64(i)
	if !slot.CompareAndSwap(nil, p) {
		p = slot.Load()
	}
	return *p
}

// ReplaceInvalid replaces each maximal subpart of an ill-formed UTF-8
// sequence with one U+FFFD, as Unicode recommends (03-host.md 3.4.5).
func ReplaceInvalid(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c < 0x80 {
			b.WriteByte(c)
			i++
			continue
		}
		n, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			n = 1
		case c == 0xE0:
			n, lo = 2, 0xA0
		case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
			n = 2
		case c == 0xED:
			n, hi = 2, 0x9F
		case c == 0xF0:
			n, lo = 3, 0x90
		case c >= 0xF1 && c <= 0xF3:
			n = 3
		case c == 0xF4:
			n, hi = 3, 0x8F
		default:
			b.WriteRune(utf8.RuneError)
			i++
			continue
		}
		j := i + 1
		ok := true
		for k := 0; k < n; k++ {
			if j >= len(s) {
				ok = false
				break
			}
			d := s[j]
			l, h := byte(0x80), byte(0xBF)
			if k == 0 {
				l, h = lo, hi
			}
			if d < l || d > h {
				ok = false
				break
			}
			j++
		}
		if ok {
			b.WriteString(s[i:j])
		} else {
			b.WriteRune(utf8.RuneError)
		}
		i = j
	}
	return b.String()
}

// IsWhole reports whether a number is whole: no fractional part and a
// magnitude of at most 2^53 - 1.
func IsWhole(f float64) bool {
	return f == math.Trunc(f) && f <= MaxWhole && f >= -MaxWhole
}

// Truthy is the truthiness test (01-language.md 6.5).
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	}
	switch KindOf(v) {
	case Null:
		return false
	case Number:
		f, _ := Read(v)
		return f != nil && f.(float64) != 0
	case Bool, String: // a named type (F1 6.2), or a text type
		x, _ := Read(v)
		return Truthy(x)
	case List, Map:
		return Len(v) > 0
	}
	return true
}

// Len returns the number of elements of a list or entries of a map.
func Len(v any) int {
	switch x := v.(type) {
	case []any:
		return len(x)
	case map[string]any:
		return len(x)
	}
	if rv, si, ok := isStruct(v); ok {
		return structLen(rv, si)
	}
	return reflect.ValueOf(v).Len()
}

// At returns element i of a list, unread.
func At(v any, i int) any {
	if x, ok := v.([]any); ok {
		return x[i]
	}
	return reflect.ValueOf(v).Index(i).Interface()
}

// Get returns the value under key k of a map, unread.
func Get(v any, k string) (any, bool) {
	if m, ok := v.(map[string]any); ok {
		x, ok := m[k]
		return x, ok
	}
	if rv, si, ok := isStruct(v); ok {
		return structGet(rv, si, k)
	}
	rv := reflect.ValueOf(v)
	kv := reflect.ValueOf(k).Convert(rv.Type().Key())
	x := rv.MapIndex(kv)
	if !x.IsValid() {
		return nil, false
	}
	return x.Interface(), true
}

// Keys returns the keys of a map in code point order.
func Keys(v any) []string {
	var keys []string
	if m, ok := v.(map[string]any); ok {
		keys = make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
	} else if rv, si, ok := isStruct(v); ok {
		keys = structKeys(rv, si)
	} else {
		rv := reflect.ValueOf(v)
		keys = make([]string, 0, rv.Len())
		for _, k := range rv.MapKeys() {
			keys = append(keys, k.String())
		}
	}
	// Byte order of valid UTF-8 is code point order. A host key that is not
	// valid UTF-8 is compared as written.
	sort.Strings(keys)
	return keys
}

// KeysValid gives the keys of a map in the order a text writes them: code
// point order of each key made valid UTF-8 (03-host.md 3.4.5), keys of one
// valid form in the order of Keys. Each is the key as the host has it, for
// the lookup. When every key is valid, as is usual, this is Keys, and no
// key is copied.
func KeysValid(v any) []string {
	keys := Keys(v)
	for _, k := range keys {
		if !utf8.ValidString(k) {
			return sortValid(keys)
		}
	}
	return keys
}

func sortValid(keys []string) []string {
	valid := make([]string, len(keys))
	order := make([]int, len(keys))
	for i, k := range keys {
		valid[i], order[i] = Valid(k), i
	}
	sort.SliceStable(order, func(a, b int) bool { return valid[order[a]] < valid[order[b]] })
	out := make([]string, len(keys))
	for i, j := range order {
		out[i] = keys[j]
	}
	return out
}

// MapLookupValid looks up key k (possibly ill-formed UTF-8) in map b under
// normalized UTF-8 key equivalence (03-host.md 3.4.5 item 4, R439). index
// caches Valid(bk) -> bk for invalid keys of b across lookups on b.
func MapLookupValid(b any, k string, index *map[string]string) (any, bool) {
	if v, ok := Get(b, k); ok {
		return v, true
	}
	vk := Valid(k)
	if vk != k {
		if v, ok := Get(b, vk); ok {
			return v, true
		}
	}
	if !strings.ContainsRune(vk, utf8.RuneError) {
		return nil, false
	}
	if *index == nil {
		m := map[string]string{}
		ForEachKey(b, func(bk string) {
			if !utf8.ValidString(bk) {
				m[Valid(bk)] = bk
			}
		})
		*index = m
	}
	if bk, ok := (*index)[vk]; ok {
		return Get(b, bk)
	}
	return nil, false
}

// ForEachKey calls fn for each key of a map, in no particular order.
func ForEachKey(v any, fn func(k string)) {
	if m, ok := v.(map[string]any); ok {
		for k := range m {
			fn(k)
		}
		return
	}
	if rv, si, ok := isStruct(v); ok {
		for _, k := range structKeys(rv, si) {
			fn(k)
		}
		return
	}
	for _, k := range reflect.ValueOf(v).MapKeys() {
		fn(k.String())
	}
}

// SameOpaque is the identity test of 03-host.md 3.4.6.
// A struct type may report Comparable() == true while holding an uncomparable
// dynamic value in an interface field (e.g. a slice or map); 3.4.6 item 4
// requires the identity test never to fail, so a runtime comparison panic
// returns false.
func SameOpaque(a, b any) (same bool) {
	ta, tb := reflect.TypeOf(a), reflect.TypeOf(b)
	if ta != tb || !ta.Comparable() {
		return false
	}
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}

// OpaqueTypeName returns the declared type name of an opaque value, or "".
func OpaqueTypeName(v any) string {
	if o, ok := v.(Opaque); ok {
		return o.OpaqueType()
	}
	return ""
}

// Weight returns the weight of a string: its code points, those above
// U+FFFF counted twice (02-evaluation.md 4).
func Weight(s string) int64 {
	w, _ := weigh(s, 0, len(s))
	return w
}

// WeightTo is Weight, with a pass that stops once the weight is past limit.
// It gives the weight and true when the weight is at most limit; else a
// weight past limit and false, found without passing the whole string. A
// string no longer than limit is passed whole.
func WeightTo(s string, limit int64) (int64, bool) {
	if int64(len(s)) <= limit {
		w := Weight(s)
		return w, w <= limit
	}
	var w int64
	for i := 0; i < len(s); {
		n, next := weigh(s, i, min(i+4096, len(s)))
		w, i = w+n, next
		if w > limit {
			return w, false
		}
	}
	return w, w <= limit
}

// weigh counts the weight of s (as normalized UTF-8 by ReplaceInvalid,
// 03-host.md 3.4.5, R439) from byte i, a code point or maximal subpart start,
// to byte end or just past it. It gives the weight and the byte where it
// stopped.
func weigh(s string, i, end int) (int64, int) {
	var w int64
	for i < end {
		c := s[i]
		if c < 0x80 {
			i++
			w++
			continue
		}
		n, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			n = 1
		case c == 0xE0:
			n, lo = 2, 0xA0
		case c >= 0xE1 && c <= 0xEC, c == 0xEE, c == 0xEF:
			n = 2
		case c == 0xED:
			n, hi = 2, 0x9F
		case c == 0xF0:
			n, lo = 3, 0x90
		case c >= 0xF1 && c <= 0xF3:
			n = 3
		case c == 0xF4:
			n, hi = 3, 0x8F
		default:
			i++
			w++
			continue
		}
		j := i + 1
		ok := true
		for k := 0; k < n; k++ {
			if j >= len(s) {
				ok = false
				break
			}
			d := s[j]
			l, h := byte(0x80), byte(0xBF)
			if k == 0 {
				l, h = lo, hi
			}
			if d < l || d > h {
				ok = false
				break
			}
			j++
		}
		i = j
		if ok && n == 3 {
			w += 2
		} else {
			w++
		}
	}
	return w, i
}

// Size returns the size of a string: its weight divided by 64. A weight is
// at most the length in bytes, so a string of fewer than 64 bytes has size
// 0.
func Size(s string) int64 {
	if len(s) < 64 {
		return 0
	}
	return Weight(s) / 64
}

// CommonPrefix returns the longest common prefix of two strings, by code
// point.
func CommonPrefix(a, b string) string {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	// Back up to the start of a code point.
	for i > 0 && i < len(a) && !utf8.RuneStart(a[i]) {
		i--
	}
	return a[:i]
}

// RuneCount returns the number of code points of a string.
func RuneCount(s string) int { return utf8.RuneCountInString(s) }

// FormatNumber is number to text (01-language.md 6.3), ECMAScript's
// Number::toString with radix 10.
func FormatNumber(f float64) string {
	if f == 0 {
		return "0"
	}
	if f < 0 {
		return "-" + FormatNumber(-f)
	}
	// Shortest digits that read back: d.ddddde±x.
	e := strconv.FormatFloat(f, 'e', -1, 64)
	mant, exp, _ := strings.Cut(e, "e")
	digits := strings.Replace(mant, ".", "", 1)
	x, _ := strconv.Atoi(exp)
	k := len(digits)
	n := x + 1
	switch {
	case k <= n && n <= 21:
		return digits + strings.Repeat("0", n-k)
	case 0 < n && n < k:
		return digits[:n] + "." + digits[n:]
	case -6 < n && n <= 0:
		return "0." + strings.Repeat("0", -n) + digits
	}
	s := digits[:1]
	if k > 1 {
		s += "." + digits[1:]
	}
	if n-1 >= 0 {
		return s + "e+" + strconv.Itoa(n-1)
	}
	return s + "e-" + strconv.Itoa(1-n)
}

// AppendNumber appends the text FormatNumber gives for f to dst, with no
// allocation of its own.
func AppendNumber(dst []byte, f float64) []byte {
	if f == 0 {
		return append(dst, '0')
	}
	if f < 0 {
		dst = append(dst, '-')
		f = -f
	}
	// Shortest digits that read back: d.ddddde±x.
	var buf [32]byte
	e := strconv.AppendFloat(buf[:0], f, 'e', -1, 64)
	var digits [24]byte
	k, i := 0, 0
	for ; e[i] != 'e'; i++ {
		if e[i] != '.' {
			digits[k] = e[i]
			k++
		}
	}
	neg := e[i+1] == '-'
	x := 0
	for _, c := range e[i+2:] {
		x = x*10 + int(c-'0')
	}
	if neg {
		x = -x
	}
	n := x + 1
	switch {
	case k <= n && n <= 21:
		dst = append(dst, digits[:k]...)
		for j := k; j < n; j++ {
			dst = append(dst, '0')
		}
		return dst
	case 0 < n && n < k:
		dst = append(dst, digits[:n]...)
		dst = append(dst, '.')
		return append(dst, digits[n:k]...)
	case -6 < n && n <= 0:
		dst = append(dst, '0', '.')
		for j := n; j < 0; j++ {
			dst = append(dst, '0')
		}
		return append(dst, digits[:k]...)
	}
	dst = append(dst, digits[0])
	if k > 1 {
		dst = append(dst, '.')
		dst = append(dst, digits[1:k]...)
	}
	if n-1 >= 0 {
		dst = append(dst, 'e', '+')
		return strconv.AppendInt(dst, int64(n-1), 10)
	}
	dst = append(dst, 'e', '-')
	return strconv.AppendInt(dst, int64(1-n), 10)
}

// QuoteJSON returns the JSON form of a string (01-language.md 12).
func QuoteJSON(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	writeEscaped(&b, s)
	b.WriteByte('"')
	return b.String()
}

func writeEscaped(b *strings.Builder, s string) {
	const hex = "0123456789abcdef"
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if c < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hex[c>>4])
				b.WriteByte(hex[c&15])
			} else {
				b.WriteByte(c)
			}
		}
	}
}

// WriteEscaped writes the inside of the JSON form of a string to b.
func WriteEscaped(b *strings.Builder, s string) { writeEscaped(b, s) }

// EscapeExtra is the number of bytes that WriteEscaped adds to s.
func EscapeExtra(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\\', '\b', '\f', '\n', '\r', '\t':
			n++
		default:
			if c < 0x20 {
				n += 5
			}
		}
	}
	return n
}

// EscapedWeightTo weighs the inside of the JSON form of s, as WriteEscaped
// writes it: the weight of s and what its escapes add, each of which is
// ASCII. It gives that weight, the bytes the escapes add, and true when the
// weight is at most limit; else false, found without passing the rest of
// the string. s is valid UTF-8.
func EscapedWeightTo(s string, limit int64) (w, extra int64, ok bool) {
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c < 0x20:
			switch c {
			case '\b', '\f', '\n', '\r', '\t':
				extra++
			default:
				extra += 5
			}
			w++
			i++
		case c == '"' || c == '\\':
			extra++
			w++
			i++
		case c < 0x80:
			w++
			i++
		case c < 0xE0:
			w++
			i += 2
		case c < 0xF0:
			w++
			i += 3
		default:
			w += 2
			i += 4
		}
		if w+extra > limit {
			return w + extra, extra, false
		}
	}
	return w + extra, extra, true
}

// IsWord reports whether s is a word of 01-language.md 2.4.
func IsWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		if !letter && !(i > 0 && c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// Cut cuts a rendering longer than 64 code points to its first 61 code
// points and "..." (03-host.md 3.8.3 item 1).
func Cut(s string) string {
	if utf8.RuneCountInString(s) <= 64 {
		return s
	}
	n := 0
	for i := range s {
		if n == 61 {
			return s[:i] + "..."
		}
		n++
	}
	return s
}

// Equal is the language's == without charges, for a runner and tests. A host
// value is read as a run reads it.
func Equal(a, b any) bool {
	a, _ = Read(a)
	b, _ = Read(b)
	ka, kb := KindOf(a), KindOf(b)
	if ka != kb {
		return false
	}
	switch ka {
	case Null:
		return true
	case Bool:
		return a.(bool) == b.(bool)
	case Number:
		return a.(float64) == b.(float64)
	case String:
		return a.(string) == b.(string)
	case OpaqueKind:
		return SameOpaque(a, b)
	case List:
		n := Len(a)
		if n != Len(b) {
			return false
		}
		for i := 0; i < n; i++ {
			if !Equal(At(a, i), At(b, i)) {
				return false
			}
		}
		return true
	case Map:
		if Len(a) != Len(b) {
			return false
		}
		var bIdx map[string]string
		for _, k := range KeysValid(a) {
			bv, ok := MapLookupValid(b, k, &bIdx)
			if !ok {
				return false
			}
			av, _ := Get(a, k)
			if !Equal(av, bv) {
				return false
			}
		}
		return true
	}
	return false
}

// Debug formats a value for people: the JSON form, with an opaque value as
// opaque(Type).
func Debug(v any) string {
	v, _ = Read(v)
	switch KindOf(v) {
	case Null:
		return "null"
	case Bool:
		if v.(bool) {
			return "true"
		}
		return "false"
	case Number:
		return FormatNumber(v.(float64))
	case String:
		return QuoteJSON(v.(string))
	case List:
		var b strings.Builder
		b.WriteByte('[')
		for i := 0; i < Len(v); i++ {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(Debug(At(v, i)))
		}
		b.WriteByte(']')
		return b.String()
	case Map:
		var b strings.Builder
		b.WriteByte('{')
		for i, k := range KeysValid(v) {
			if i > 0 {
				b.WriteByte(',')
			}
			x, _ := Get(v, k)
			b.WriteString(QuoteJSON(Valid(k)) + ":" + Debug(x))
		}
		b.WriteByte('}')
		return b.String()
	}
	return "opaque(" + OpaqueTypeName(v) + ")"
}
