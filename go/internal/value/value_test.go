package value

import (
	"math"
	"math/rand"
	"strings"
	"testing"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

// EscapeExtra measures what WriteEscaped writes: the renderer charges a long
// string by the one and builds it with the other.
func TestEscapeExtraMatchesWriteEscaped(t *testing.T) {
	var cases []string
	for c := 0; c < 0x80; c++ {
		cases = append(cases, string(rune(c)), "a"+string(rune(c))+"b")
	}
	cases = append(cases, "é😀", "\xff\xfe", "a\xc3", "\"\\\n\x01é\x7f", "")
	for _, s := range cases {
		var b strings.Builder
		WriteEscaped(&b, s)
		assert.Equal(t, b.Len(), len(s)+EscapeExtra(s), "%q", s)
	}
}

func TestFormatNumber(t *testing.T) {
	for f, s := range map[float64]string{
		0: "0", 100: "100", 123456789012345680000: "123456789012345680000",
		123456.789: "123456.789", 4.35: "4.35", 0.5: "0.5", 0.000001: "0.000001",
		0.30000000000000004: "0.30000000000000004", 1e21: "1e+21", 1.5e-7: "1.5e-7",
		5e-324: "5e-324", -2.5: "-2.5", 1e20: "100000000000000000000",
		math.MaxFloat64: "1.7976931348623157e+308", 9007199254740991: "9007199254740991",
	} {
		assert.Equal(t, FormatNumber(f), s)
	}
}

func TestReplaceInvalid(t *testing.T) {
	for in, out := range map[string]string{
		"\xe2\x82A":        "�A",
		"\xff":             "�",
		"\xf0\x9f\x98":     "�",
		"\xed\xa0\x80":     "���",
		"\xe0\x80\x80":     "���",
		"a\xc0\xafb":       "a��b",
		"\xf4\x90\x80\x80": "����",
		"ok é 😀":           "ok é 😀",
	} {
		assert.Equal(t, ReplaceInvalid(in), out, "%q", in)
	}
}

func TestWeight(t *testing.T) {
	assert.Equal(t, Weight("a😀"), int64(3))
	assert.Equal(t, Size(string(make([]byte, 64))), int64(1))
	assert.Equal(t, CommonPrefix("héllo", "hélp"), "hél")
	assert.Equal(t, CommonPrefix("é", "è"), "")
	assert.Equal(t, Cut(string(make([]rune, 65))) != "", true)
}

// WeightTo gives the whole weight up to its limit, and past the limit a
// weight that is past it and no more than the whole.
func TestWeightTo(t *testing.T) {
	for _, s := range []string{"", "abc", strings.Repeat("a", 10000), strings.Repeat("é😀a", 3000),
		strings.Repeat("a", 4095) + "😀" + strings.Repeat("é", 5000), "a\xf0", strings.Repeat("\xff", 9000)} {
		whole := Weight(s)
		for _, limit := range []int64{0, 1, 2, whole / 2, whole - 1, whole, whole + 1, int64(len(s)), math.MaxInt64} {
			w, ok := WeightTo(s, limit)
			if whole <= limit {
				assert.True(t, ok && w == whole, "%q %d", s, limit)
			} else {
				assert.True(t, !ok && w > limit && w <= whole, "%q %d", s, limit)
			}
		}
	}
}

func makePtrChain(leaf any, depth int) any {
	cur := leaf
	for range depth {
		p := new(any)
		*p = cur
		cur = p
	}
	return cur
}

func TestPointerCutoffConsistentKindAndEqual(t *testing.T) {
	p64 := makePtrChain(int(1), 64)
	assert.Equal(t, KindOf(p64), Number)
	v64, rerr := Read(p64)
	assert.Equal(t, rerr, ReadOK)
	assert.Equal(t, v64, float64(1))
	assert.True(t, Equal(p64, 1))

	// Past maxPtrDepth (65 indirections ending at int(1)): Read wraps the
	// cutoff pointer as an opaque value so KindOf and Equal never disagree or panic.
	p65 := makePtrChain(int(1), 65)
	assert.Equal(t, KindOf(p65), OpaqueKind)
	v65, rerr := Read(p65)
	assert.Equal(t, rerr, ReadOK)
	assert.Equal(t, KindOf(v65), OpaqueKind)
	assert.True(t, Equal(p65, p65))
	assert.False(t, Equal(p65, 1))
	assert.False(t, Equal(p65, p64))
	assert.True(t, Truthy(v65))
	assert.Equal(t, Debug(p65), "opaque()")
	assert.True(t, IsDeepPointer(v65))
	assert.True(t, Unwrap(v65) == p65)
	assert.True(t, Unwrap(v64) == v64)

	// UnwrapDeep unwraps nested containers copy-on-write and handles cycles.
	origSlice := []any{v65, "ok"}
	unwrappedSlice := UnwrapDeep(origSlice).([]any)
	assert.True(t, unwrappedSlice[0] == p65)
	assert.Equal(t, unwrappedSlice[1], "ok")
	assert.True(t, IsDeepPointer(origSlice[0]))

	origMap := map[string]any{"p": v65, "s": "ok"}
	unwrappedMap := UnwrapDeep(origMap).(map[string]any)
	assert.True(t, unwrappedMap["p"] == p65)
	assert.Equal(t, unwrappedMap["s"], "ok")
	assert.True(t, IsDeepPointer(origMap["p"]))

	cycMap := map[string]any{}
	cycMap["self"] = cycMap
	gotCyc := UnwrapDeep(cycMap).(map[string]any)
	assert.True(t, gotCyc["self"] != nil)
}

// AppendNumber gives the text FormatNumber gives.
func TestAppendNumber(t *testing.T) {
	r := rand.New(rand.NewSource(749))
	check := func(f float64) {
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return
		}
		if got, want := string(AppendNumber(nil, f)), FormatNumber(f); got != want {
			t.Fatalf("%v: got %q, want %q", f, got, want)
		}
	}
	for _, f := range []float64{0, math.Copysign(0, -1), 1, -1, 0.5, 1.5, 1e21, 1e20, 123456789012345680000, 1e-6, 1e-7, 1.234e-7, 5e-324, math.MaxFloat64, 0.1 + 0.2, 100, 1e15, 2.5e-5} {
		check(f)
		check(-f)
	}
	for i := 0; i < 200_000; i++ {
		check(math.Float64frombits(r.Uint64()))
		check(float64(r.Int63n(1<<53)) / math.Pow(10, float64(r.Intn(30))))
	}
}

func TestKeysValid(t *testing.T) {
	// All valid: the order of Keys.
	assert.Equal(t, KeysValid(map[string]any{"b": 1, "a": 2, "é": 3}), []string{"a", "b", "é"})
	// Ordered by the valid form, the key kept as the host has it; keys of
	// one valid form keep the order of Keys.
	assert.Equal(t, KeysValid(map[string]any{"\x81": 1, "é": 2, "\x80": 3, "z": 4}),
		[]string{"z", "é", "\x80", "\x81"})
}

func TestWeightInvalidUTF8(t *testing.T) {
	// Weight must measure the well-formed text (each maximal ill-formed
	// subpart is one U+FFFD, weight 1).
	for _, s := range []string{
		"\xffabc",
		"\xff",
		"\xe2\x82A",
		"\xf0\x9f\x98",
		"\xf0\x9f\x98\x80",
		"\xed\xa0\x80",
		"a\xc0\xafb",
		"\xf4\x90\x80\x80",
		strings.Repeat("\xff", 64),
	} {
		want := Weight(Valid(s))
		assert.Equal(t, Weight(s), want, "%q", s)
	}
	assert.Equal(t, Weight("\xffabc"), int64(4))
	assert.Equal(t, Weight("\xe2\x82A"), int64(2))
	assert.Equal(t, Weight("\xf0\x9f\x98"), int64(1))
	assert.Equal(t, Size(strings.Repeat("\xff", 64)), int64(1))
	w, ok := WeightTo("\xffabc", 3)
	assert.True(t, !ok && w == 4)
}
