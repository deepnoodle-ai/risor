package risor

import (
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/deepnoodle-ai/risor/go/v3/internal/diag"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
	"github.com/deepnoodle-ai/risor/go/v3/internal/messages"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
	"github.com/deepnoodle-ai/risor/go/v3/internal/value"
)

// This file is package F10: the load of a config file and the decode of
// its value into Go types (spec/packages/f10-config.md 5 and 6).

// The steps of a load (F10 5.2).
const (
	StepDeclare = 0
	StepParse   = 1
	StepCheck   = 2
	StepRun     = 3
	StepConform = 4
	StepDecode  = 5
)

// LoadError is the failure of a load: the step that failed, its
// diagnostics, and the usage of the run when step 3 was reached. It
// unwraps to an *Error with the same diagnostics.
type LoadError struct {
	// Step is the load step that failed: StepDeclare through StepDecode.
	Step int
	// Diagnostics are the diagnostics reported at Step.
	Diagnostics []Diagnostic
	// Usage is the usage of the run; HasUsage is false when the load
	// stopped before step 3.
	Usage    Usage
	HasUsage bool
}

// Error returns the step and the first diagnostic as text.
func (e *LoadError) Error() string {
	return fmt.Sprintf("load: step %d: %v", e.Step, &Error{Diagnostics: e.Diagnostics})
}

// Unwrap gives the diagnostics as an *Error.
func (e *LoadError) Unwrap() error { return &Error{Diagnostics: e.Diagnostics} }

// LoadOption is an option of a load.
type LoadOption interface{ loadOption() }

type loadType struct {
	text   string
	schema any
	isText bool
	t      *Type
}

func (loadType) loadOption() {}

type loadMax int

func (loadMax) loadOption() {}

// LoadType gives the expected type of LoadValue as type text, resolved in
// the environment.
func LoadType(text string) LoadOption { return loadType{text: text, isText: true} }

// LoadSchema gives the expected type of LoadValue as a JSON Schema, mapped
// with the option Closed and no other (F10 5.6).
func LoadSchema(schema any) LoadOption { return loadType{schema: schema} }

// LoadTypeOf gives the expected type of LoadValue as a type: from TypeOf,
// TypeFromSchema or Env.ParseType.
func LoadTypeOf(t Type) LoadOption { return loadType{t: &t} }

// MaxFailures is the most failures step 4 reports (F10 5.2 item 1). The
// default is 1; a maximum below 1 is read as 1.
func MaxFailures(n int) LoadOption { return loadMax(n) }

// Load loads a config file into dst, a value of a Go type: the steps 0 to 5
// of F10 5.2 with the expected type TypeOf[T]. A field the value lacks
// keeps what dst held, so a host fills its defaults into dst first. A
// failure is a *LoadError.
func Load[T any](ctx context.Context, env *Env, source string, vars Vars, dst *T, opts ...LoadOption) error {
	t, err := TypeOf[T]()
	if err != nil {
		return &LoadError{Step: StepDeclare, Diagnostics: err.(*Error).Diagnostics}
	}
	v, u, err := load(ctx, env, source, vars, &t, opts)
	if err != nil {
		return err
	}
	if err := Decode(v, dst); err != nil {
		var e *Error
		errors.As(err, &e)
		return &LoadError{Step: StepDecode, Diagnostics: e.Diagnostics, Usage: u, HasUsage: true}
	}
	return nil
}

// LoadValue loads a config file and gives its value and usage: steps 0 to
// 4 of F10 5.2, with the expected type of LoadType, LoadSchema or
// LoadTypeOf. With none, the check has no expected result and step 4 is
// not made. A failure is a *LoadError.
func LoadValue(ctx context.Context, env *Env, source string, vars Vars, opts ...LoadOption) (any, Usage, error) {
	if env == nil {
		var err error
		if env, err = NewEnv(); err != nil {
			return nil, Usage{}, &LoadError{Step: StepDeclare, Diagnostics: err.(*Error).Diagnostics}
		}
	}
	var t *Type
	for _, o := range opts {
		lt, ok := o.(loadType)
		if !ok {
			continue
		}
		switch {
		case lt.t != nil:
			t = lt.t
		case lt.isText:
			tt, err := env.ParseType(lt.text)
			if err != nil {
				return nil, Usage{}, &LoadError{Step: StepDeclare, Diagnostics: err.(*Error).Diagnostics}
			}
			t = &tt
		default:
			tt, err := TypeFromSchema(lt.schema, Closed)
			if err != nil {
				return nil, Usage{}, &LoadError{Step: StepDeclare, Diagnostics: err.(*Error).Diagnostics}
			}
			t = &tt
		}
	}
	return load(ctx, env, source, vars, t, opts)
}

func load(ctx context.Context, env *Env, source string, vars Vars, t *Type, opts []LoadOption) (any, Usage, error) {
	max := 1
	for _, o := range opts {
		if m, ok := o.(loadMax); ok {
			max = int(m)
		}
	}
	if env == nil {
		var err error
		if env, err = NewEnv(); err != nil {
			return nil, Usage{}, &LoadError{Step: StepDeclare, Diagnostics: err.(*Error).Diagnostics}
		}
	}
	if t != nil && t.problem() != "" {
		return nil, Usage{}, &LoadError{Step: StepDeclare, Diagnostics: []Diagnostic{{Phase: PhaseDeclare,
			Code: diag.CodeBadType, Message: "the expected result: " + t.problem()}}}
	}
	limit, err := sourceLimit(opts)
	if err != nil {
		return nil, Usage{}, &LoadError{Step: StepDeclare, Diagnostics: err.(*Error).Diagnostics}
	}
	x, err := Parse(source, SourceLimit(limit))
	if err != nil {
		return nil, Usage{}, &LoadError{Step: StepParse, Diagnostics: err.(*Error).Diagnostics}
	}
	if x.tree.Result == nil {
		return nil, Usage{}, &LoadError{Step: StepDeclare, Diagnostics: []Diagnostic{{
			Phase: PhaseDeclare, Code: diag.CodeNoResult, Message: "the program has no result expression",
		}}}
	}
	var copts []CheckOption
	if t != nil {
		copts = append(copts, ExpectType(*t))
	}
	prog, err := env.CompileContext(ctx, x, copts...)
	if err != nil {
		e := err.(*Error)
		step := StepCheck
		if e.Phase() == PhaseDeclare {
			step = StepDeclare
		}
		return nil, Usage{}, &LoadError{Step: step, Diagnostics: e.Diagnostics}
	}
	v, u, err := prog.Measure(ctx, vars)
	if err != nil {
		return nil, u, &LoadError{Step: StepRun, Diagnostics: err.(*Error).Diagnostics, Usage: u, HasUsage: true}
	}
	if t != nil {
		if ds := ConformAll(v, *t, max); len(ds) > 0 {
			return nil, u, &LoadError{Step: StepConform, Diagnostics: ds, Usage: u, HasUsage: true}
		}
	}
	return v, u, nil
}

// Decode decodes a value a run returned into dst, a non-nil pointer, as
// for json.Unmarshal (F10 6.1, 6.4). The value must conform to TypeOf of
// the destination's type: a key with no field, a missing key of a required
// field, null where the Go type cannot hold it, and a value of another
// kind are each a failure at its path, as is a number the Go type cannot
// hold, text its UnmarshalText refuses, and an opaque value. A field whose
// key the value lacks keeps what dst held. What Decode gives shares no
// memory with v. A failure is an *Error of phase run; a dst that is not a
// non-nil pointer, or whose type has no derived type, is of phase declare.
//
// Decode copies v at the size of its tree, and a run can build a value
// whose parts are shared for a few units, so it counts what it copies
// against a copy limit (F10 6.1 item 12): 1 + n units for a list of n
// elements, 1 + n and the size of each key for a map of n entries, the
// size of each string, and nothing for null, a bool or a number, at each
// place a value stands. A string counts though Go shares its bytes, so the
// count of a value is the same in every binding. It charges before it
// copies; past the limit it stops and fails with allocation-exceeded, of
// class limit, with no path and no span, after any failure found before.
// The limit is 1,000,000 units unless CopyLimit gives another; Load uses
// the default whatever the limits of its environment.
func Decode(v any, dst any, opts ...DecodeOption) error {
	rv := reflect.ValueOf(dst)
	if !rv.IsValid() || rv.Kind() != reflect.Pointer || rv.IsNil() {
		return &Error{Diagnostics: []Diagnostic{{Phase: PhaseDeclare, Code: diag.CodeBadType,
			Message: fmt.Sprintf("the destination of a decode is a non-nil pointer, not %T", dst)}}}
	}
	if _, err := typeOfReflect(rv.Elem().Type()); err != nil {
		return err
	}
	limit := eval.DefaultLimits.Alloc
	for _, o := range opts {
		if l, ok := o.(copyLimit); ok {
			limit = int64(l)
		}
	}
	if limit < 0 && limit != NoLimit {
		limit = 0
	}
	d := &decoder{deriver: newDeriver(), m: &copyMeter{limit: limit}}
	d.decode(v, rv.Elem(), nil, 0)
	if len(d.fails) > 0 {
		return &Error{Diagnostics: d.fails}
	}
	return nil
}

// DecodeOption is an option of Decode. CopyLimit is the one option.
type DecodeOption interface{ decodeOption() }

type copyLimit int64

func (copyLimit) decodeOption() {}

// CopyLimit sets the copy limit of Decode (F10 6.1 item 12): n units, or
// NoLimit for none. 0 is a limit of 0; any other number below 0 is read as
// 0. Without it the limit is the default allocation limit, 1,000,000 units.
func CopyLimit(n int64) DecodeOption { return copyLimit(n) }

// The most failures a decode reports, and its depth (F10 6.1 items 8, 10).
const (
	decodeMaxFailures = 100
	decodeMaxDepth    = 200
)

type decoder struct {
	deriver *deriver
	fails   []Diagnostic
	// args is set for the arguments of an adapted function (bind.go): a
	// value of the destination's Go type is taken as it is, opaque values
	// among them, and an any destination takes a value with no copy.
	args bool
	// max is the most failures to report; 0 is decodeMaxFailures.
	max int
	// m counts what the decode copies, or is nil for a decode that counts
	// nothing (an argument that is not a list or a map).
	m *copyMeter
	// top is the depth of the values that are arguments, for the copy of
	// arguments: 1 when the rest arguments are gathered into one list, else
	// 0. That list is the binding's own and counts nothing, and an argument
	// that is not a list or a map counts nothing (03-host.md 3.5.2 item 10).
	top int
	// stopped is set when a count passed the limit: the decode stops.
	stopped bool
}

// copyMeter counts what a decode copies, in units (F10 6.1 item 12): for
// Decode against the copy limit, NoLimit for none; for the copy of an
// argument, charged to the run of call (03-host.md 3.5.2 item 10).
type copyMeter struct {
	limit, used int64
	call        *Call
	// err is the run's limit failure, once a charge to the run failed.
	err error
	// values counts the values copied, for the test of the deadline.
	values int
}

var (
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	jsonUnmarshaler = reflect.TypeFor[json.Unmarshaler]()
)

func (d *decoder) full() bool {
	if d.stopped {
		return true
	}
	if d.max > 0 {
		return len(d.fails) >= d.max
	}
	return len(d.fails) >= decodeMaxFailures
}

// charge counts n units before they are copied. Past the copy limit the
// decode fails with allocation-exceeded, with no path, and stops; for an
// argument, the run's charge fails and the call ends with it.
func (d *decoder) charge(n int64) bool {
	if d.stopped {
		return false
	}
	m := d.m
	if m == nil || n <= 0 {
		return true
	}
	if m.call != nil {
		if err := eval.CopyCharge(m.call, n, false); err != nil {
			m.err, d.stopped = err, true
			return false
		}
		return true
	}
	if m.limit < 0 {
		return true
	}
	if n > m.limit-m.used {
		d.stopped = true
		d.fails = append(d.fails, limitDiagnostic("allocation-exceeded",
			messages.Build("allocation-exceeded", "", messages.Word("limit", strconv.FormatInt(m.limit, 10)))))
		return false
	}
	m.used += n
	return true
}

// textTooLarge stops a decode whose JSON text for UnmarshalJSON passed its
// limit. For Decode it is allocation-exceeded at the copy limit, with
// message msg. For an argument the text passed what the run may still
// allocate: the run fails with its own allocation-exceeded, which no catch
// catches, and the function is not called.
func (d *decoder) textTooLarge(msg string) {
	d.stopped = true
	if m := d.m; m.call != nil {
		if left := m.left(); left >= 0 {
			if err := eval.CopyCharge(m.call, left+1, false); err != nil {
				m.err = err
				return
			}
		}
		msg = messages.Build("allocation-exceeded", "", messages.Word("limit", strconv.FormatInt(m.left(), 10)))
	}
	d.fails = append(d.fails, limitDiagnostic("allocation-exceeded", msg))
}

// tick counts one value copied for an argument, and tests the run's
// deadline and cancellation signal once in every 1,024 (02-evaluation.md
// 8.3). A decode outside a run cannot be cancelled.
func (d *decoder) tick() bool {
	if d.stopped {
		return false
	}
	m := d.m
	if m == nil || m.call == nil {
		return true
	}
	m.values++
	if m.values&1023 != 0 {
		return true
	}
	if err := eval.CopyCharge(m.call, 0, true); err != nil {
		m.err, d.stopped = err, true
		return false
	}
	return true
}

// left is the units the count may still reach, or -1 for no bound.
func (m *copyMeter) left() int64 {
	if m.call != nil {
		_, u := m.call.Remaining()
		return u
	}
	if m.limit < 0 {
		return -1
	}
	return m.limit - m.used
}

// sizeOf is the size of s for a charge (02-evaluation.md 4), by a pass that
// stops once it is past what the count may still reach.
func (d *decoder) sizeOf(s string) int64 {
	if len(s) < 64 || d.m == nil || (d.m.call == nil && d.m.limit < 0) {
		return 0
	}
	left := d.m.left()
	if left < 0 || left > (math.MaxInt64-63)/64 {
		return value.Weight(s) / 64
	}
	w, ok := value.WeightTo(s, 64*left+63)
	if !ok {
		return left + 1
	}
	return w / 64
}

// tooLong refuses a string whose length alone shows that its size passes
// what the count may still reach: a string weighs at least a third of its
// bytes, and reading it makes it no shorter. The charge fails as the
// string's own would, before the string is read, so a host string of any
// length is not scanned. The caller knows the string's copy is counted.
func (d *decoder) tooLong(s string) bool {
	if d.m == nil || len(s) < 192 {
		return false
	}
	left := d.m.left()
	if lb := int64(len(s)) / 3 / 64; left >= 0 && lb > left {
		d.charge(lb)
		return true
	}
	return false
}

// copiesInto reports whether a string decoded into a value of type rt at
// depth is copied and counted: into a string, an interface or a type with
// UnmarshalText or UnmarshalJSON for Decode; into one of the last two
// below the arguments, for an argument.
func (d *decoder) copiesInto(rt reflect.Type, depth int) bool {
	if !d.copiesString(depth) {
		return false
	}
	if pt := reflect.PointerTo(rt); pt.Implements(textUnmarshaler) || pt.Implements(jsonUnmarshaler) {
		return true
	}
	k := rt.Kind()
	return !d.args && (k == reflect.String || k == reflect.Interface)
}

// copiesString reports whether a string at depth counts: always for
// Decode; for an argument only a string the binding copies, below the
// arguments (a string it shares counts nothing).
func (d *decoder) copiesString(depth int) bool { return !d.args || depth > d.top }

// chargeList counts a list of n elements, 1 + n, before it is copied.
func (d *decoder) chargeList(n, depth int) bool {
	if d.args && depth < d.top {
		return true // the rest arguments, gathered by the binding
	}
	return d.charge(1 + int64(n))
}

// chargeMap counts a map, 1 + n and, when keys counts, the size of each
// key, before it is copied. The 1 + n is charged first, so a map of more
// entries than the count may reach is refused before its keys are read;
// each key is then charged as it is weighed.
func (d *decoder) chargeMap(v any, keys bool) bool {
	if !d.charge(1 + int64(value.Len(v))) {
		return false
	}
	if keys && d.m != nil {
		value.ForEachKey(v, func(k string) {
			if len(k) >= 64 && !d.stopped && !d.tooLong(k) {
				d.charge(d.sizeOf(k))
			}
		})
	}
	return !d.stopped
}

// chargeTree counts the whole of v by the table of F10 6.1 item 12, for a
// copy made as one piece: the JSON text an UnmarshalJSON is given, which
// copies its strings and keys.
func (d *decoder) chargeTree(v any, depth int) bool {
	if d.m == nil {
		return true
	}
	if depth > decodeMaxDepth {
		return true // the JSON text fails with depth-exceeded
	}
	if s, ok := v.(string); ok && d.tooLong(s) {
		return false
	}
	v, _ = value.Read(v)
	switch value.KindOf(v) {
	case value.String:
		return d.charge(d.sizeOf(v.(string)))
	case value.List:
		n := value.Len(v)
		if !d.charge(1 + int64(n)) {
			return false
		}
		for i := 0; i < n; i++ {
			if !d.tick() || !d.chargeTree(value.At(v, i), depth+1) {
				return false
			}
		}
	case value.Map:
		if !d.chargeMap(v, true) {
			return false
		}
		// The count does not depend on the order of the entries.
		if m, ok := v.(map[string]any); ok {
			for _, x := range m {
				if !d.tick() || !d.chargeTree(x, depth+1) {
					return false
				}
			}
			return true
		}
		for _, k := range value.Keys(v) {
			x, _ := value.Get(v, k)
			if !d.tick() || !d.chargeTree(x, depth+1) {
				return false
			}
		}
	}
	return true
}

func (d *decoder) fail(path *vpath, code, msg string) {
	if d.full() {
		return
	}
	d.fails = append(d.fails, Diagnostic{Phase: PhaseRun, Code: code, Class: "value", Message: msg, Path: path.list(), Trace: []TraceEntry{}})
}

// failNoPath records a failure at a limit: class limit, no path.
func (d *decoder) failNoPath(code, msg string) {
	if d.full() {
		return
	}
	d.fails = append(d.fails, limitDiagnostic(code, msg))
}

// wrong is the template wrong of F4 4.4 against the type derived from rt.
func (d *decoder) wrong(path *vpath, rt reflect.Type, v any) {
	if d.deriver == nil {
		d.deriver = newDeriver()
	}
	t, err := d.deriver.nested(rt)
	expected := rt.String()
	if err == nil && !(d.args && rt.Kind() == reflect.Interface && rt.NumMethod() > 0) {
		expected = types.CutText(t) // the message cuts it: only its start is printed
	}
	d.fail(path, "not-conforming", messages.Build("not-conforming", "wrong", messages.Word("expected", expected), messages.Val("found", v)))
}

// vpath is the path of a value in a decode, as a chain from its last step
// up to the root, which is nil. It is made into a list only for a failure,
// so a decode that succeeds builds no list for each value it copies.
type vpath struct {
	up    *vpath
	name  string
	i     int
	isKey bool
}

// key is the path of the entry k of the map at p.
func (p *vpath) key(k string) *vpath { return &vpath{up: p, name: k, isKey: true} }

// index is the path of the element i of the list at p.
func (p *vpath) index(i int) *vpath { return &vpath{up: p, i: i} }

// list is the path as a diagnostic gives it: keys and indexes, from the
// root; an empty list for the root.
func (p *vpath) list() []any {
	n := 0
	for q := p; q != nil; q = q.up {
		n++
	}
	out := make([]any, n)
	for q := p; q != nil; q = q.up {
		n--
		if q.isKey {
			out[n] = q.name
		} else {
			out[n] = float64(q.i)
		}
	}
	return out
}

// decode decodes v into dst, which is settable, at path.
func (d *decoder) decode(v any, dst reflect.Value, path *vpath, depth int) {
	if d.full() || !d.tick() {
		return
	}
	if depth > decodeMaxDepth {
		d.failNoPath("depth-exceeded", messages.Build("depth-exceeded", "", messages.Word("limit", strconv.Itoa(decodeMaxDepth))))
		return
	}
	rt := dst.Type()
	if s, ok := v.(string); ok && len(s) >= 192 && d.copiesInto(rt, depth) && d.tooLong(s) {
		return
	}
	v, rerr := value.Read(v)
	if rerr != value.ReadOK {
		d.fail(path, "number-range", "the host number cannot enter the language")
		return
	}
	if d.args {
		uv := value.Unwrap(v)
		if uv != nil {
			xv := reflect.ValueOf(uv)
			if xv.Type().AssignableTo(rt) {
				dst.Set(xv)
				return
			}
			if rt.Kind() == reflect.Pointer && xv.Type().AssignableTo(rt.Elem()) {
				p := reflect.New(rt.Elem())
				p.Elem().Set(xv)
				dst.Set(p)
				return
			}
		}
		if rt.Kind() == reflect.Interface && rt.NumMethod() == 0 {
			if uv == nil {
				dst.Set(reflect.Zero(rt))
			} else {
				dst.Set(reflect.ValueOf(uv))
			}
			return
		}
	}
	k := value.KindOf(v)
	if k == value.OpaqueKind {
		if d.args {
			d.wrong(path, rt, v)
			return
		}
		d.fail(path, "not-conforming", fmt.Sprintf("an opaque value of type %s is not data, and is not decoded", value.OpaqueTypeName(v)))
		return
	}
	// Null is a nil pointer, whatever the pointer type implements (R411).
	if k == value.Null && rt.Kind() == reflect.Pointer {
		dst.Set(reflect.Zero(rt))
		return
	}
	// An opaque Go type refuses every value (6.4 item 8).
	if rt.Implements(opaqueIface) && !(rt.Kind() == reflect.Pointer && rt.Elem().Implements(opaqueIface)) {
		if d.args {
			d.wrong(path, rt, v)
			return
		}
		d.fail(path, "not-conforming", fmt.Sprintf("%v is an opaque type, and no value is decoded into it", rt))
		return
	}
	switch rt.Kind() {
	case reflect.Interface:
		if k == value.Null {
			dst.Set(reflect.Zero(rt))
			return
		}
		x, ok := d.plain(v, path, depth)
		if !ok {
			return
		}
		xv := reflect.ValueOf(x)
		if !xv.Type().AssignableTo(rt) {
			d.wrong(path, rt, v)
			return
		}
		dst.Set(xv)
		return
	case reflect.Pointer:
		if k == value.Null {
			dst.Set(reflect.Zero(rt))
			return
		}
		if dst.IsNil() {
			n := reflect.New(rt.Elem())
			d.decode(v, n.Elem(), path, depth)
			dst.Set(n)
			return
		}
		d.decode(v, dst.Elem(), path, depth)
		return
	}
	pt := reflect.PointerTo(rt)
	if pt.Implements(textUnmarshaler) {
		s, ok := v.(string)
		if !ok {
			d.wrong(path, rt, v)
			return
		}
		// The text is copied into bytes, so it counts even for an argument,
		// unless it is the argument itself.
		if d.copiesString(depth) && !d.charge(d.sizeOf(s)) {
			return
		}
		if err := dst.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s)); err != nil {
			d.fail(path, "not-conforming", fmt.Sprintf("%v refuses the text: %v", rt, err))
		}
		return
	}
	if pt.Implements(jsonUnmarshaler) {
		// The JSON text copies the whole value: it counts by the table, as a
		// list or a map, before it is made. Its text limit is the copy limit
		// for Decode, and for an argument what the run may still allocate.
		var opts []TextOption
		if !d.args || depth > d.top || k == value.List || k == value.Map {
			if !d.chargeTree(v, depth) {
				return
			}
		}
		switch {
		case d.m != nil && d.m.call != nil:
			opts = append(opts, TextLimit(d.m.left()))
		case d.m != nil:
			opts = append(opts, TextLimit(d.m.limit))
		}
		text, err := JSONText(v, opts...)
		if e, ok := err.(*Error); ok && d.m != nil && e.Diagnostics[0].Code == "allocation-exceeded" {
			d.textTooLarge(e.Diagnostics[0].Message)
			return
		}
		if err != nil {
			d.fail(path, "not-conforming", err.Error())
			return
		}
		if err := dst.Addr().Interface().(json.Unmarshaler).UnmarshalJSON([]byte(text)); err != nil {
			d.fail(path, "not-conforming", fmt.Sprintf("%v refuses the value: %v", rt, err))
		}
		return
	}
	switch rt.Kind() {
	case reflect.Bool:
		b, ok := v.(bool)
		if !ok {
			d.wrong(path, rt, v)
			return
		}
		dst.SetBool(b)
	case reflect.String:
		s, ok := v.(string)
		if !ok {
			d.wrong(path, rt, v)
			return
		}
		// Go shares the bytes; for Decode the string counts all the same.
		if !d.args && !d.charge(d.sizeOf(s)) {
			return
		}
		dst.SetString(s)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		f, ok := v.(float64)
		if !ok || !value.IsWhole(f) {
			d.wrong(path, rt, v)
			return
		}
		lim := math.Ldexp(1, rt.Bits()-1)
		if f < -lim || f >= lim || dst.OverflowInt(int64(f)) {
			d.fail(path, "not-conforming", fmt.Sprintf("%s does not fit %v", value.FormatNumber(f), rt))
			return
		}
		dst.SetInt(int64(f))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		f, ok := v.(float64)
		if !ok || !value.IsWhole(f) {
			d.wrong(path, rt, v)
			return
		}
		if f < 0 || f >= math.Ldexp(1, rt.Bits()) || dst.OverflowUint(uint64(f)) {
			d.fail(path, "not-conforming", fmt.Sprintf("%s does not fit %v", value.FormatNumber(f), rt))
			return
		}
		dst.SetUint(uint64(f))
	case reflect.Float32:
		f, ok := v.(float64)
		if !ok {
			d.wrong(path, rt, v)
			return
		}
		if math.Abs(f) > math.MaxFloat32 {
			d.fail(path, "not-conforming", fmt.Sprintf("%s does not fit %v", value.FormatNumber(f), rt))
			return
		}
		dst.SetFloat(float64(float32(f)))
	case reflect.Float64:
		f, ok := v.(float64)
		if !ok {
			d.wrong(path, rt, v)
			return
		}
		dst.SetFloat(f)
	case reflect.Slice, reflect.Array:
		if k != value.List {
			d.wrong(path, rt, v)
			return
		}
		n := value.Len(v)
		if rt.Kind() == reflect.Array && n != rt.Len() {
			d.fail(path, "not-conforming", fmt.Sprintf("%v holds %d elements, found a list of %d", rt, rt.Len(), n))
			return
		}
		if !d.chargeList(n, depth) {
			return
		}
		var out reflect.Value
		if rt.Kind() == reflect.Slice {
			out = reflect.MakeSlice(rt, n, n)
		} else {
			out = reflect.New(rt).Elem()
		}
		for i := 0; i < n && !d.full(); i++ {
			d.decode(value.At(v, i), out.Index(i), path.index(i), depth+1)
		}
		dst.Set(out)
	case reflect.Map:
		if k != value.Map {
			d.wrong(path, rt, v)
			return
		}
		if !d.chargeMap(v, !d.args) {
			return
		}
		out := reflect.MakeMapWithSize(rt, value.Len(v))
		for _, key := range value.Keys(v) {
			if d.full() {
				break
			}
			x, _ := value.Get(v, key)
			ev := reflect.New(rt.Elem()).Elem()
			d.decode(x, ev, path.key(key), depth+1)
			kv := reflect.New(rt.Key()).Elem()
			kv.SetString(key)
			out.SetMapIndex(kv, ev)
		}
		dst.Set(out)
	case reflect.Struct:
		if k != value.Map {
			d.wrong(path, rt, v)
			return
		}
		// A struct filled from a map counts as the map (F10 6.1 item 12).
		if !d.chargeMap(v, !d.args) {
			return
		}
		d.decodeStruct(v, dst, path, depth)
	default:
		d.wrong(path, rt, v)
	}
}

// decodeStruct is the walk of a record (F8 6.2 step 6) over the fields a
// struct presents: the declared fields in key order, then every other key.
func (d *decoder) decodeStruct(v any, dst reflect.Value, path *vpath, depth int) {
	fields := value.StructFields(dst.Type())
	listed := map[string]bool{}
	for _, f := range fields {
		listed[f.Key] = true
		if d.full() {
			return
		}
		x, ok := value.Get(v, f.Key)
		if !ok {
			if !f.Optional() {
				d.fail(path.key(f.Key), "not-conforming", messages.Build("not-conforming", "missing", messages.Val("key", f.Key)))
			}
			continue
		}
		fv, ok := fieldAlloc(dst, f.Index)
		if !ok {
			d.fail(path.key(f.Key), "not-conforming", fmt.Sprintf("the field %s cannot be set", f.Key))
			continue
		}
		d.decode(x, fv, path.key(f.Key), depth+1)
	}
	for _, key := range value.Keys(v) {
		if d.full() {
			return
		}
		if !listed[key] {
			d.fail(path.key(key), "not-conforming", messages.Build("not-conforming", "extra", messages.Val("key", key)))
		}
	}
}

// fieldAlloc is the field at index, allocating embedded pointers on the
// way.
func fieldAlloc(v reflect.Value, index []int) (reflect.Value, bool) {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				if !v.CanSet() {
					return reflect.Value{}, false
				}
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}
	return v, v.CanSet()
}

// plain copies a value into plain Go data: nil, bool, float64, string,
// []any or map[string]any (6.4 item 9).
func (d *decoder) plain(v any, path *vpath, depth int) (any, bool) {
	if !d.tick() {
		return nil, false
	}
	if depth > decodeMaxDepth {
		d.failNoPath("depth-exceeded", messages.Build("depth-exceeded", "", messages.Word("limit", strconv.Itoa(decodeMaxDepth))))
		return nil, false
	}
	if s, ok := v.(string); ok && !d.args && d.tooLong(s) {
		return nil, false
	}
	v, rerr := value.Read(v)
	if rerr != value.ReadOK {
		d.fail(path, "number-range", "the host number cannot enter the language")
		return nil, false
	}
	switch value.KindOf(v) {
	case value.Null:
		return nil, true
	case value.Bool, value.Number:
		return v, true
	case value.String:
		if d.args {
			return v, true // an argument shares the run's string
		}
		s := v.(string)
		if !d.charge(d.sizeOf(s)) {
			return nil, false
		}
		return strings.Clone(s), true
	case value.List:
		n := value.Len(v)
		if !d.chargeList(n, depth) {
			return nil, false
		}
		out := make([]any, n)
		for i := 0; i < n; i++ {
			x, ok := d.plain(value.At(v, i), path.index(i), depth+1)
			if !ok {
				return nil, false
			}
			out[i] = x
		}
		return out, true
	case value.Map:
		if !d.chargeMap(v, !d.args) {
			return nil, false
		}
		out := make(map[string]any, value.Len(v))
		for _, k := range value.Keys(v) {
			x, _ := value.Get(v, k)
			y, ok := d.plain(x, path.key(k), depth+1)
			if !ok {
				return nil, false
			}
			out[k] = y
		}
		return out, true
	}
	d.fail(path, "not-conforming", fmt.Sprintf("an opaque value of type %s is not data, and is not decoded", value.OpaqueTypeName(v)))
	return nil, false
}
