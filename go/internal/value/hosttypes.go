package value

import (
	"encoding"
	"reflect"
	"sort"
	"strings"
	"sync"
)

// This file presents Go host values by the binding rules of package F1 6.2
// (spec/packages/f01-host-types.md): a type that implements
// encoding.TextMarshaler as the string MarshalText gives, a pointer as its
// target, and a struct as a map of the fields encoding/json would write. A
// type that implements Opaque is opaque, and that test comes first. These
// rules are reached only on the reflection path, after the fast cases.

var textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()

// StructField is one field a struct presents (6.2 items 1 to 4).
type StructField struct {
	Key string
	// Index is the path of the field through embedded structs.
	Index []int
	// Type is the field's Go type.
	Type reflect.Type
	// OmitEmpty and OmitZero mark a field that is absent when it holds what
	// encoding/json would leave out.
	OmitEmpty, OmitZero bool
	// ViaPointer is set when the path crosses an embedded pointer, which may
	// be nil: the field is then absent.
	ViaPointer bool
}

// Optional reports whether the field may be presented as absent.
func (f *StructField) Optional() bool { return f.OmitEmpty || f.OmitZero || f.ViaPointer }

type structInfo struct {
	fields []StructField
	byKey  map[string]int
}

var structCache sync.Map // reflect.Type -> *structInfo

// StructFields returns the fields a struct type presents, sorted by key.
func StructFields(t reflect.Type) []StructField { return structOf(t).fields }

func structOf(t reflect.Type) *structInfo {
	if si, ok := structCache.Load(t); ok {
		return si.(*structInfo)
	}
	si := &structInfo{byKey: map[string]int{}}
	si.fields = collectFields(t)
	sort.Slice(si.fields, func(i, j int) bool { return si.fields[i].Key < si.fields[j].Key })
	for i, f := range si.fields {
		si.byKey[f.Key] = i
	}
	actual, _ := structCache.LoadOrStore(t, si)
	return actual.(*structInfo)
}

type fieldCand struct {
	StructField
	depth  int
	tagged bool
	// unreadable marks a field reached through an unexported embedded
	// pointer. encoding/json writes it, but reflect reads it only as a
	// read-only value, which cannot become a Go value without unsafe; it
	// takes part in dominance, and is not presented if it wins (F1 6.2 item 5).
	unreadable bool
}

// collectFields follows encoding/json: exported fields; the fields of an
// embedded struct promoted, the shallower winning, and of two at one depth
// the tagged one, else neither.
func collectFields(t reflect.Type) []StructField {
	var cands []fieldCand
	type level struct {
		t          reflect.Type
		index      []int
		ptr        bool
		unreadable bool
	}
	queue := []level{{t: t}}
	visited := map[reflect.Type]bool{}
	for depth := 0; len(queue) > 0; depth++ {
		var next []level
		for _, lv := range queue {
			if visited[lv.t] {
				continue
			}
			visited[lv.t] = true
			for i := 0; i < lv.t.NumField(); i++ {
				sf := lv.t.Field(i)
				name, opts, tagged, skip := fieldName(sf)
				if skip {
					continue
				}
				index := append(append([]int(nil), lv.index...), i)
				ft := sf.Type
				if sf.Anonymous && !tagged {
					et := ft
					ptr := lv.ptr
					unreadable := lv.unreadable || (!sf.IsExported() && et.Kind() == reflect.Pointer)
					if et.Kind() == reflect.Pointer {
						et = et.Elem()
						ptr = true
					}
					if et.Kind() == reflect.Struct && !implementsHost(et) {
						next = append(next, level{t: et, index: index, ptr: ptr, unreadable: unreadable})
						continue
					}
				}
				if !sf.IsExported() {
					continue
				}
				cands = append(cands, fieldCand{StructField: StructField{
					Key: name, Index: index, Type: ft,
					OmitEmpty: strings.Contains(opts, ",omitempty"), OmitZero: strings.Contains(opts, ",omitzero"),
					ViaPointer: lv.ptr,
				}, depth: depth, tagged: tagged, unreadable: lv.unreadable})
			}
		}
		queue = next
	}
	byName := map[string][]fieldCand{}
	var order []string
	for _, c := range cands {
		if _, ok := byName[c.Key]; !ok {
			order = append(order, c.Key)
		}
		byName[c.Key] = append(byName[c.Key], c)
	}
	var out []StructField
	for _, name := range order {
		cs := byName[name]
		best := cs[0].depth
		var top []fieldCand
		for _, c := range cs {
			if c.depth < best {
				best, top = c.depth, nil
			}
			if c.depth == best {
				top = append(top, c)
			}
		}
		win := -1
		if len(top) == 1 {
			win = 0
		} else {
			for i, c := range top {
				if c.tagged {
					if win >= 0 {
						win = -1
						break
					}
					win = i
				}
			}
		}
		if win >= 0 && !top[win].unreadable {
			out = append(out, top[win].StructField)
		}
	}
	return out
}

// fieldName gives a field's key (6.2 item 2) and its json options.
func fieldName(sf reflect.StructField) (name, opts string, tagged, skip bool) {
	if tag, ok := sf.Tag.Lookup("risor"); ok {
		n, _, _ := strings.Cut(tag, ",")
		if n == "-" {
			return "", "", false, true
		}
		if n != "" {
			name, tagged = n, true
		}
	}
	if tag, ok := sf.Tag.Lookup("json"); ok {
		n, rest, _ := strings.Cut(tag, ",")
		if n == "-" && rest == "" {
			return "", "", false, true
		}
		opts = "," + rest
		if name == "" && n != "" {
			name, tagged = n, true
		}
	}
	if name == "" {
		name = sf.Name
	}
	return name, opts, tagged, false
}

// implementsHost reports whether a type is presented by a rule before the
// struct rule: opaque, or a text type.
func implementsHost(t reflect.Type) bool {
	return t.Implements(opaqueType) || t.Implements(textMarshaler)
}

var opaqueType = reflect.TypeFor[Opaque]()

// field returns a struct value's field, and whether it is present.
func field(rv reflect.Value, f *StructField) (reflect.Value, bool) {
	v := rv

	for i, x := range f.Index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return reflect.Value{}, false
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}

	if (f.OmitEmpty && isEmptyValue(v)) || (f.OmitZero && isZeroValue(v)) {
		return reflect.Value{}, false
	}
	return v, true
}

// isEmptyValue is what encoding/json leaves out under omitempty.
func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

type zeroer interface{ IsZero() bool }

var zeroerType = reflect.TypeFor[zeroer]()

// isZeroValue is what encoding/json leaves out under omitzero. As there,
// the field's declared type decides whether its IsZero method is asked:
//
//   - An interface type that declares IsZero: a nil interface, or one that
//     holds a nil pointer, is zero, and IsZero is not called on it.
//   - A pointer type with IsZero: a nil pointer is zero.
//   - Another type with IsZero, through its pointer when only the pointer
//     has the method.
//   - Every other type, any among them: the zero value of the type. An any
//     that holds a nil pointer is not zero.
func isZeroValue(v reflect.Value) bool {
	t := v.Type()
	switch {
	case t.Kind() == reflect.Interface && t.Implements(zeroerType):
		return v.IsNil() || (v.Elem().Kind() == reflect.Pointer && v.Elem().IsNil()) ||
			v.Interface().(zeroer).IsZero()
	case t.Kind() == reflect.Pointer && t.Implements(zeroerType):
		return v.IsNil() || v.Interface().(zeroer).IsZero()
	case t.Implements(zeroerType):
		return v.Interface().(zeroer).IsZero()
	case reflect.PointerTo(t).Implements(zeroerType):
		if !v.CanAddr() {
			c := reflect.New(t).Elem()
			c.Set(v)
			v = c
		}
		return v.Addr().Interface().(zeroer).IsZero()
	}
	return v.IsZero()
}

func isStruct(v any) (reflect.Value, *structInfo, bool) {
	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Struct {
		return rv, nil, false
	}
	return rv, structOf(rv.Type()), true
}

func structLen(rv reflect.Value, si *structInfo) int {
	n := 0
	for i := range si.fields {
		if _, ok := field(rv, &si.fields[i]); ok {
			n++
		}
	}
	return n
}

func structGet(rv reflect.Value, si *structInfo, k string) (any, bool) {
	i, ok := si.byKey[k]
	if !ok {
		return nil, false
	}
	fv, ok := field(rv, &si.fields[i])
	if !ok {
		return nil, false
	}
	return fv.Interface(), true
}

func structKeys(rv reflect.Value, si *structInfo) []string {
	var keys []string
	for i := range si.fields {
		if _, ok := field(rv, &si.fields[i]); ok {
			keys = append(keys, si.fields[i].Key)
		}
	}
	return keys
}

// marshalText presents a text type (6.2): the text MarshalText gives. It
// reports false when MarshalText fails, and for a nil pointer, which the
// value is then presented as null (F1 6.2).
func marshalText(m encoding.TextMarshaler) (string, bool) {
	if rv := reflect.ValueOf(m); rv.Kind() == reflect.Pointer && rv.IsNil() {
		return "", false
	}
	b, err := m.MarshalText()
	if err != nil {
		return "", false
	}
	return string(b), true
}

// FieldOf returns a struct value's field, and whether it is present: not
// behind a nil embedded pointer, and not left out by omitempty or omitzero.
// It is what a read of the field's key finds (package F11).
func FieldOf(rv reflect.Value, f *StructField) (reflect.Value, bool) { return field(rv, f) }

// FieldByKey returns the field a struct type presents under a key.
func FieldByKey(t reflect.Type, key string) (*StructField, bool) {
	si := structOf(t)
	i, ok := si.byKey[key]
	if !ok {
		return nil, false
	}
	return &si.fields[i], true
}

// PlainStruct reports whether a type is a struct presented by the struct
// rule: neither it nor a pointer to it is opaque or a text type.
func PlainStruct(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && !implementsHost(t) && !implementsHost(reflect.PointerTo(t))
}
