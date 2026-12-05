// Package builtins defines a default set of built-in functions.
package builtins

import (
	"context"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/deepnoodle-ai/risor/v2/pkg/object"
)

func Len(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("len: expected 1 argument, got %d", len(args))
	}
	switch arg := args[0].(type) {
	case object.Container:
		return arg.Len(), nil
	default:
		return nil, object.TypeErrorf("len() unsupported argument (%s given)", args[0].Type())
	}
}

func Sprintf(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) < 1 || len(args) > 64 {
		return nil, fmt.Errorf("sprintf: expected 1-64 arguments, got %d", len(args))
	}
	fs, err := object.AsString(args[0])
	if err != nil {
		return nil, err
	}
	fmtArgs, err := formatArgs(ctx, args[1:])
	if err != nil {
		return nil, err
	}
	result := fmt.Sprintf(fs, fmtArgs...)
	if err := object.CheckBytesSize(ctx, "sprintf", len(result)); err != nil {
		return nil, err
	}
	return object.NewString(result), nil
}

// Error creates an error value without throwing it. Use throw to raise the error.
// Example: let err = error("file %s not found", filename)
func Error(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) < 1 || len(args) > 64 {
		return nil, fmt.Errorf("error: expected 1-64 arguments, got %d", len(args))
	}
	fs, err := object.AsString(args[0])
	if err != nil {
		return nil, err
	}
	fmtArgs, err := formatArgs(ctx, args[1:])
	if err != nil {
		return nil, err
	}
	return object.NewError(fmt.Errorf(fs, fmtArgs...)), nil
}

// formatArgs converts args to Go values for use with fmt-style formatting.
// The arguments share one element budget.
func formatArgs(ctx context.Context, args []object.Object) ([]interface{}, error) {
	return object.ToInterfaces(ctx, args)
}

func List(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("list: expected 0-1 arguments, got %d", len(args))
	}
	if len(args) == 0 {
		return object.NewList(nil), nil
	}
	// Reject int arguments explicitly
	if _, ok := args[0].(*object.Int); ok {
		return nil, object.TypeErrorf("list() expected an enumerable (int given)")
	}
	enumerable, ok := args[0].(object.Enumerable)
	if !ok {
		return nil, object.TypeErrorf("list() expected an enumerable (%s given)", args[0].Type())
	}
	items, err := object.CollectValues(ctx, enumerable)
	if err != nil {
		return nil, err
	}
	return object.NewList(items), nil
}

func String(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("string: expected 0-1 arguments, got %d", len(args))
	}
	if len(args) == 0 {
		return object.NewString(""), nil
	}
	arg := args[0]
	switch arg := arg.(type) {
	case *object.String:
		return object.NewString(arg.Value()), nil
	case io.Reader:
		bytes, err := io.ReadAll(arg)
		if err != nil {
			return nil, err
		}
		return object.NewString(string(bytes)), nil
	case *object.Byte:
		return object.NewString(string(rune(arg.Value()))), nil
	case *object.Bytes:
		return object.NewString(string(arg.Value())), nil
	case *object.Error:
		// The message already exists, so there is no size to check
		return object.NewString(arg.String()), nil
	default:
		// Formatting a container can produce a string much larger than
		// the container, such as a list that holds one string many times.
		// Check before the string is built.
		if err := object.CheckFormatSize(ctx, "string", arg); err != nil {
			return nil, err
		}
		var s string
		switch v := arg.(type) {
		case *object.List, *object.Map, *object.Cell, *object.Partial:
			// Apply the byte limit in ctx, not the default of Inspect
			s = object.InspectWithLimits(ctx, arg)
		case fmt.Stringer:
			s = v.String()
		default:
			s = arg.Inspect()
		}
		if _, ok := arg.(object.Container); ok {
			if err := object.CheckBytesSize(ctx, "string", len(s)); err != nil {
				return nil, err
			}
		}
		return object.NewString(s), nil
	}
}

func Type(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("type: expected 1 argument, got %d", len(args))
	}
	return object.NewString(string(args[0].Type())), nil
}

func Assert(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("assert: expected 1-2 arguments, got %d", len(args))
	}
	if !args[0].IsTruthy() {
		if len(args) == 2 {
			switch arg := args[1].(type) {
			case *object.String:
				return nil, fmt.Errorf("%s", arg.Value())
			default:
				return nil, fmt.Errorf("%s", object.InspectMessage(args[1]))
			}
		}
		return nil, fmt.Errorf("assertion failed")
	}
	return object.Nil, nil
}

func Any(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("any: expected 1 argument, got %d", len(args))
	}
	switch arg := args[0].(type) {
	case *object.List:
		for _, val := range arg.Value() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if val.IsTruthy() {
				return object.True, nil
			}
		}
	case object.Enumerable:
		found := false
		arg.Enumerate(ctx, func(key, value object.Object) bool {
			// Some types, such as strings, enumerate without checking ctx
			if ctx.Err() != nil {
				return false
			}
			if value.IsTruthy() {
				found = true
				return false
			}
			return true
		})
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if found {
			return object.True, nil
		}
	default:
		return nil, object.TypeErrorf("any() argument must be a container (%s given)", args[0].Type())
	}
	return object.False, nil
}

func All(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("all: expected 1 argument, got %d", len(args))
	}
	switch arg := args[0].(type) {
	case *object.List:
		for _, val := range arg.Value() {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if !val.IsTruthy() {
				return object.False, nil
			}
		}
	case object.Enumerable:
		allTruthy := true
		arg.Enumerate(ctx, func(key, value object.Object) bool {
			// Some types, such as strings, enumerate without checking ctx
			if ctx.Err() != nil {
				return false
			}
			if !value.IsTruthy() {
				allTruthy = false
				return false
			}
			return true
		})
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !allTruthy {
			return object.False, nil
		}
	default:
		return nil, object.TypeErrorf("all() argument must be a container (%s given)", args[0].Type())
	}
	return object.True, nil
}

func Filter(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("filter: expected 2 arguments, got %d", len(args))
	}
	fn, ok := args[1].(object.Callable)
	if !ok {
		return nil, object.TypeErrorf("filter() expected a callable (%s given)", args[1].Type())
	}
	var result []object.Object
	switch container := args[0].(type) {
	case *object.List:
		// The callback may mutate the list, which List.Filter handles
		return container.Filter(ctx, args[1])
	case object.Enumerable:
		var filterErr error
		container.Enumerate(ctx, func(key, value object.Object) bool {
			decision, err := fn.Call(ctx, value)
			if err != nil {
				filterErr = err
				return false
			}
			if decision.IsTruthy() {
				if err := object.CheckListLength(ctx, len(result)+1); err != nil {
					filterErr = err
					return false
				}
				result = append(result, value)
			}
			return true
		})
		if filterErr != nil {
			return nil, filterErr
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	default:
		return nil, object.TypeErrorf("filter() argument must be a container (%s given)", args[0].Type())
	}
	return object.NewList(result), nil
}

func Bool(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("bool: expected 0-1 arguments, got %d", len(args))
	}
	if len(args) == 0 {
		return object.False, nil
	}
	if args[0].IsTruthy() {
		return object.True, nil
	}
	return object.False, nil
}

func Sorted(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) < 1 || len(args) > 2 {
		return nil, fmt.Errorf("sorted: expected 1-2 arguments, got %d", len(args))
	}
	arg := args[0]
	var items []object.Object
	switch arg := arg.(type) {
	case *object.List:
		items = arg.Value()
	case *object.Map:
		items = arg.Keys().Value()
	case *object.String:
		items = arg.Runes()
	default:
		return nil, object.TypeErrorf("sorted() unsupported argument (%s given)", arg.Type())
	}
	resultItems := make([]object.Object, len(items))
	copy(resultItems, items)
	if len(args) == 2 {
		callable, ok := args[1].(object.Callable)
		if !ok {
			return nil, object.TypeErrorf("sorted() expected a function as the second argument (%s given)", args[1].Type())
		}
		var sortErr error
		sort.SliceStable(resultItems, func(i, j int) bool {
			if sortErr != nil {
				return false
			}
			if err := ctx.Err(); err != nil {
				sortErr = err
				return false
			}
			result, err := callable.Call(ctx, resultItems[i], resultItems[j])
			if err != nil {
				sortErr = err
				return false
			}
			return result.IsTruthy()
		})
		if sortErr != nil {
			return nil, sortErr
		}
	} else {
		if err := object.SortContext(ctx, resultItems); err != nil {
			return nil, err
		}
	}
	return object.NewList(resultItems), nil
}

func Reversed(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("reversed: expected 1 argument, got %d", len(args))
	}
	arg := args[0]
	switch arg := arg.(type) {
	case *object.List:
		return arg.Reversed(), nil
	case *object.String:
		return arg.Reversed(), nil
	default:
		return nil, object.TypeErrorf("reversed() unsupported argument (%s given)", arg.Type())
	}
}

func GetAttr(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) < 2 || len(args) > 3 {
		return nil, fmt.Errorf("getattr: expected 2-3 arguments, got %d", len(args))
	}
	attrName, err := object.AsString(args[1])
	if err != nil {
		return nil, err
	}
	// Pass ctx as the VM does for obj.name, so that a Go struct field
	// converts with the limits in ctx. Like the VM, getattr calls ResolveAttr
	// on a value that implements AttrResolver, such as a DynamicAttr.
	var attr object.Object
	var found bool
	switch obj := args[0].(type) {
	case *object.GoStruct:
		attr, found, err = obj.GetAttrContext(ctx, attrName)
	case object.AttrReader:
		attr, found, err = obj.ReadAttr(ctx, attrName)
	default:
		attr, found = obj.GetAttr(attrName)
	}
	if err != nil {
		return nil, err
	}
	if found {
		if resolver, ok := attr.(object.AttrResolver); ok {
			return resolver.ResolveAttr(ctx, attrName)
		}
		return attr, nil
	}
	if len(args) == 3 {
		return args[2], nil
	}
	return nil, object.TypeErrorf("getattr() %s object has no attribute %s",
		args[0].Type(), object.QuoteMessage(attrName))
}

func Call(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) < 1 || len(args) > 64 {
		return nil, fmt.Errorf("call: expected 1-64 arguments, got %d", len(args))
	}
	callable, ok := args[0].(object.Callable)
	if !ok {
		return nil, object.TypeErrorf("call() unsupported argument (%s given)", args[0].Type())
	}
	return callable.Call(ctx, args[1:]...)
}

func Keys(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 1 {
		return nil, fmt.Errorf("keys: expected 1 argument, got %d", len(args))
	}
	switch arg := args[0].(type) {
	case *object.Map:
		return arg.Keys(), nil
	case *object.List:
		return arg.Keys(), nil
	case object.Enumerable:
		keys, err := object.CollectKeys(ctx, arg)
		if err != nil {
			return nil, err
		}
		return object.NewList(keys), nil
	default:
		return nil, object.TypeErrorf("keys() unsupported argument (%s given)", args[0].Type())
	}
}

func Byte(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("byte: expected 0-1 arguments, got %d", len(args))
	}
	if len(args) == 0 {
		return object.NewByte(0), nil
	}
	switch obj := args[0].(type) {
	case *object.Int:
		return object.NewByte(byte(obj.Value())), nil
	case *object.Byte:
		return object.NewByte(obj.Value()), nil
	case *object.Float:
		b, err := object.AsByte(obj)
		if err != nil {
			return nil, err
		}
		return object.NewByte(b), nil
	case *object.String:
		// ParseUint rejects a sign, so allow a leading "+" as ParseInt did
		if i, err := strconv.ParseUint(strings.TrimPrefix(obj.Value(), "+"), 0, 8); err == nil {
			return object.NewByte(byte(i)), nil
		}
		return nil, object.ValueErrorf("invalid literal for byte(): %s", object.QuoteMessage(obj.Value()))
	default:
		return nil, object.TypeErrorf("byte() unsupported argument (%s given)", args[0].Type())
	}
}

func Bytes(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("bytes: expected 0-1 arguments, got %d", len(args))
	}
	if len(args) == 0 {
		return object.NewBytes(nil), nil
	}
	switch obj := args[0].(type) {
	case *object.Bytes:
		return obj.Clone(), nil
	case *object.String:
		return object.NewBytes([]byte(obj.Value())), nil
	case *object.List:
		data := make([]byte, len(obj.Value()))
		for i, item := range obj.Value() {
			b, err := object.AsByte(item)
			if err != nil {
				return nil, object.TypeErrorf("bytes() list items must be integers 0-255 (got %s at index %d)", item.Type(), i)
			}
			data[i] = b
		}
		return object.NewBytes(data), nil
	default:
		return nil, object.TypeErrorf("bytes() unsupported argument (%s given)", args[0].Type())
	}
}

func Int(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("int: expected 0-1 arguments, got %d", len(args))
	}
	if len(args) == 0 {
		return object.NewInt(0), nil
	}
	switch obj := args[0].(type) {
	case *object.Int:
		return obj, nil
	case *object.Byte:
		return object.NewInt(int64(obj.Value())), nil
	case *object.Float:
		f := obj.Value()
		// Go leaves out-of-range float-to-integer conversion to the
		// platform, so reject values that have no int64 representation.
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, object.ValueErrorf("cannot convert %v to int", f)
		}
		if f >= 1<<63 || f < -(1<<63) {
			return nil, object.ValueErrorf("float %v is out of range for int", f)
		}
		return object.NewInt(int64(f)), nil
	case *object.String:
		if i, err := strconv.ParseInt(obj.Value(), 0, 64); err == nil {
			return object.NewInt(i), nil
		}
		return nil, object.ValueErrorf("invalid literal for int(): %s", object.QuoteMessage(obj.Value()))
	default:
		return nil, object.TypeErrorf("int() unsupported argument (%s given)", args[0].Type())
	}
}

func Float(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 1 {
		return nil, fmt.Errorf("float: expected 0-1 arguments, got %d", len(args))
	}
	if len(args) == 0 {
		return object.NewFloat(0), nil
	}
	switch obj := args[0].(type) {
	case *object.Int:
		return object.NewFloat(float64(obj.Value())), nil
	case *object.Byte:
		return object.NewFloat(float64(obj.Value())), nil
	case *object.Float:
		return obj, nil
	case *object.String:
		if f, err := strconv.ParseFloat(obj.Value(), 64); err == nil {
			return object.NewFloat(f), nil
		}
		return nil, object.ValueErrorf("invalid literal for float(): %s", object.QuoteMessage(obj.Value()))
	default:
		return nil, object.TypeErrorf("float() unsupported argument (%s given)", args[0].Type())
	}
}

func Coalesce(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) > 64 {
		return nil, fmt.Errorf("coalesce: expected 0-64 arguments, got %d", len(args))
	}
	for _, arg := range args {
		if arg != object.Nil {
			return arg, nil
		}
	}
	return object.Nil, nil
}

func Chunk(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) != 2 {
		return nil, fmt.Errorf("chunk: expected 2 arguments, got %d", len(args))
	}
	list, ok := args[0].(*object.List)
	if !ok {
		return nil, object.TypeErrorf("chunk() expected a list (%s given)", args[0].Type())
	}
	listSize := int64(list.Size())
	chunkSizeObj, ok := args[1].(*object.Int)
	if !ok {
		return nil, object.TypeErrorf("chunk() expected an int (%s given)", args[1].Type())
	}
	chunkSize := chunkSizeObj.Value()
	if chunkSize <= 0 {
		return nil, object.ValueErrorf("chunk() size must be > 0 (%d given)", chunkSize)
	}
	items := list.Value()
	nChunks := listSize / chunkSize
	if listSize%chunkSize != 0 {
		nChunks++
	}
	chunks := make([]object.Object, nChunks)
	for i := int64(0); i < nChunks; i++ {
		start := i * chunkSize
		end := start + chunkSize
		if end > listSize {
			end = listSize
		}
		chunk := make([]object.Object, end-start)
		copy(chunk, items[start:end])
		chunks[i] = object.NewList(chunk)
	}
	return object.NewList(chunks), nil
}

// Range creates a range object that generates integers lazily.
// range(stop) - generates 0, 1, 2, ..., stop-1
// range(start, stop) - generates start, start+1, ..., stop-1
// range(start, stop, step) - generates start, start+step, start+2*step, ...
func Range(ctx context.Context, args ...object.Object) (object.Object, error) {
	if len(args) < 1 || len(args) > 3 {
		return nil, fmt.Errorf("range: expected 1-3 arguments, got %d", len(args))
	}

	var start, stop, step int64

	switch len(args) {
	case 1:
		// range(stop)
		stopObj, ok := args[0].(*object.Int)
		if !ok {
			return nil, object.TypeErrorf("range() integer expected, got %s", args[0].Type())
		}
		start = 0
		stop = stopObj.Value()
		step = 1
	case 2:
		// range(start, stop)
		startObj, ok := args[0].(*object.Int)
		if !ok {
			return nil, object.TypeErrorf("range() integer expected, got %s", args[0].Type())
		}
		stopObj, ok := args[1].(*object.Int)
		if !ok {
			return nil, object.TypeErrorf("range() integer expected, got %s", args[1].Type())
		}
		start = startObj.Value()
		stop = stopObj.Value()
		step = 1
	case 3:
		// range(start, stop, step)
		startObj, ok := args[0].(*object.Int)
		if !ok {
			return nil, object.TypeErrorf("range() integer expected, got %s", args[0].Type())
		}
		stopObj, ok := args[1].(*object.Int)
		if !ok {
			return nil, object.TypeErrorf("range() integer expected, got %s", args[1].Type())
		}
		stepObj, ok := args[2].(*object.Int)
		if !ok {
			return nil, object.TypeErrorf("range() integer expected, got %s", args[2].Type())
		}
		start = startObj.Value()
		stop = stopObj.Value()
		step = stepObj.Value()
		if step == 0 {
			return nil, object.ValueErrorf("range() step argument must not be zero")
		}
	}

	return object.NewRange(start, stop, step), nil
}
