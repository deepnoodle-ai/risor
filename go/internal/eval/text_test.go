package eval_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
)

// The text limit of 03-host.md 3.2.4: a text of size L passes a limit of L,
// one of size L + 1 does not, and the failure is the run's
// allocation-exceeded with the text limit as its limit.
func TestTextLimitBoundary(t *testing.T) {
	for _, c := range []struct {
		v     any
		limit int64
		ok    bool
	}{
		{strings.Repeat("a", 61), 0, true},   // weight 63, size 0
		{strings.Repeat("a", 62), 0, false},  // weight 64, size 1
		{strings.Repeat("a", 125), 1, true},  // weight 127
		{strings.Repeat("a", 126), 1, false}, // weight 128
		{strings.Repeat("😀", 62), 1, true},   // 2 each: 124 + 2
		{strings.Repeat("😀", 63), 1, false},
		{strings.Repeat("\n", 62), 1, true}, // each written as \n: 124 + 2
		{strings.Repeat("\n", 63), 1, false},
		{map[string]any{strings.Repeat("k", 120): 10.0}, 1, true}, // {"k…":10}: 127
		{map[string]any{strings.Repeat("k", 121): 10.0}, 1, false},
		{[]any{}, 0, true},
		{nil, 0, true},
	} {
		text, d := eval.JSONText(c.v, c.limit)
		if c.ok {
			assert.True(t, d == nil, c.v)
			want, _ := eval.JSONText(c.v, eval.NoLimit)
			assert.Equal(t, text, want)
			continue
		}
		assert.True(t, d != nil, c.v)
		assert.Equal(t, d.Code, "allocation-exceeded")
		assert.Equal(t, d.Class, "limit")
		assert.True(t, d.Span == nil)
		assert.Contains(t, d.Message, "limit of "+map[int64]string{0: "0", 1: "1"}[c.limit]+" allocation units")
	}
}

// shared is a list shared at each of n levels: 2^(n+1) leaves for a few
// values.
func shared(n int) any {
	v := any([]any{1.0, 2.0})
	for i := 0; i < n; i++ {
		v = []any{v, v}
	}
	return v
}

// The writer stops at the limit: a value of 2^31 leaves fails in a time and
// memory bounded by the limit, not by the value.
func TestTextLimitStopsEarly(t *testing.T) {
	v := shared(30)
	start := time.Now()
	_, d := eval.JSONText(v, 10)
	assert.True(t, d != nil)
	assert.Equal(t, d.Code, "allocation-exceeded")
	_, d = eval.RenderText(v, 200, 10)
	assert.True(t, d != nil)
	assert.Equal(t, d.Code, "allocation-exceeded")
	_, d = eval.Text(v, eval.TextOptions{Depth: 200, Limit: 10, Indent: "  "})
	assert.True(t, d != nil)
	assert.True(t, time.Since(start) < time.Second, time.Since(start))
	// Five levels fit a limit of 10: the text of 253 characters has size 3.
	text, d := eval.JSONText(shared(5), 10)
	assert.True(t, d == nil)
	assert.Equal(t, len(text), 253)
}

// The rendering of a string is the string, counted as its own text.
func TestRenderTextLimit(t *testing.T) {
	s, d := eval.RenderText(strings.Repeat("a", 127), 200, 1)
	assert.True(t, d == nil)
	assert.Equal(t, len(s), 127)
	_, d = eval.RenderText(strings.Repeat("a", 128), 200, 1)
	assert.True(t, d != nil)
	assert.Equal(t, d.Code, "allocation-exceeded")
	s, d = eval.RenderText(nil, 200, 0)
	assert.True(t, d == nil)
	assert.Equal(t, s, "")
}

// The indented text is the one json.Indent makes of the JSON text, and the
// limit counts its own characters.
func TestTextIndent(t *testing.T) {
	v := map[string]any{"a": []any{}, "b": map[string]any{}, "c": []any{1.0, map[string]any{"d": "e"}}, "f": nil}
	compact, d := eval.JSONText(v, eval.NoLimit)
	assert.True(t, d == nil)
	var want bytes.Buffer
	assert.NoError(t, json.Indent(&want, []byte(compact), "", "  "))
	got, d := eval.Text(v, eval.TextOptions{Depth: 200, Limit: eval.NoLimit, Indent: "  "})
	assert.True(t, d == nil)
	assert.Equal(t, got, want.String())
	// The compact text has size 0; the indented one, of 64 characters or
	// more, does not fit a limit of 0.
	assert.True(t, len(compact) < 64 && len(got) >= 64)
	_, d = eval.Text(v, eval.TextOptions{Depth: 200, Limit: 0, Indent: "  "})
	assert.True(t, d != nil)
	assert.Equal(t, d.Code, "allocation-exceeded")
}

// The writer counts bytes, which are never fewer than the weight, until the
// bytes would pass the room; then it weighs the text once. A text of more
// bytes than the room, but no more weight, is written.
func TestTextLimitBytesAndWeight(t *testing.T) {
	strs := func(n int, s string) any {
		xs := make([]any, n)
		for i := range xs {
			xs[i] = s
		}
		return xs
	}
	// Under a limit of 1 the room is 127. Each "é" is 4 bytes and weighs 3:
	// 30 of them are 151 bytes and weigh 121; 31 weigh 125; 32 weigh 129.
	for n, ok := range map[int]bool{30: true, 31: true, 32: false} {
		text, d := eval.JSONText(strs(n, "é"), 1)
		assert.Equal(t, d == nil, ok, n)
		if ok {
			assert.Equal(t, len(text), 2+5*n-1)
		} else {
			assert.Equal(t, d.Code, "allocation-exceeded")
		}
	}
	// A code point above U+FFFF is 4 bytes and weighs 2; a control
	// character is 1 byte and is written as \u0001, 6 bytes.
	// 61 of them and "a" weigh 127 with the quotes and brackets.
	_, d := eval.JSONText(strs(1, strings.Repeat("😀", 61)+"a"), 1)
	assert.True(t, d == nil)
	_, d = eval.JSONText(strs(1, strings.Repeat("😀", 61)+"aa"), 1)
	assert.True(t, d != nil)
	text, d := eval.JSONText(strs(1, strings.Repeat("\x01", 20)), 1)
	assert.True(t, d == nil)
	assert.Equal(t, len(text), 124)
	_, d = eval.JSONText(strs(1, strings.Repeat("\x01", 21)), 1)
	assert.True(t, d != nil)
	// A map of keys that weigh less than their bytes: 217 bytes, weight 139,
	// under a room of 191.
	m := map[string]any{}
	for i := 0; i < 12; i++ {
		m[strings.Repeat("é", i+1)] = 0.0
	}
	text, d = eval.JSONText(m, 2)
	assert.True(t, d == nil)
	assert.Equal(t, len(text), 217)
}

// A string whose length alone shows it cannot fit is refused before it is
// read; one that might fit is weighed. "€" is 3 bytes and weighs 1, so the
// two meet at the boundary: under a limit of 0 (a room of 63) the JSON form
// of 61 of them weighs 63 and fits, and 62 are refused by their length.
func TestTextLongString(t *testing.T) {
	text, d := eval.JSONText(strings.Repeat("€", 61), 0)
	assert.True(t, d == nil)
	assert.Equal(t, len(text), 185)
	_, d = eval.JSONText(strings.Repeat("€", 62), 0)
	assert.Equal(t, d.Code, "allocation-exceeded")
	_, d = eval.JSONText([]any{strings.Repeat("€", 62)}, 0)
	assert.Equal(t, d.Code, "allocation-exceeded")
	// Rendered as itself, a string has no quotes: 63 fit and 64 do not.
	text, d = eval.RenderText(strings.Repeat("€", 63), 200, 0)
	assert.True(t, d == nil)
	assert.Equal(t, len(text), 189)
	_, d = eval.RenderText(strings.Repeat("€", 64), 200, 0)
	assert.Equal(t, d.Code, "allocation-exceeded")
	// A string of invalid UTF-8 is read as U+FFFD for each bad byte, which
	// makes it longer: 62 bad bytes are a form of weight 64.
	_, d = eval.JSONText(strings.Repeat("\xff", 61), 0)
	assert.True(t, d == nil)
	_, d = eval.JSONText(strings.Repeat("\xff", 62), 0)
	assert.Equal(t, d.Code, "allocation-exceeded")
	// A string of 64 MB under a small limit is refused at once.
	big := strings.Repeat("a", 64<<20)
	start := time.Now()
	_, d = eval.JSONText([]any{big}, 1)
	assert.Equal(t, d.Code, "allocation-exceeded")
	assert.True(t, time.Since(start) < time.Second, time.Since(start))
}
