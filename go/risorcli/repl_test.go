package risorcli

import (
	"strconv"
	"testing"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

func TestSessionHeldInvariants(t *testing.T) {
	env, err := risor.NewEnv()
	assert.NoError(t, err)
	s := NewSession(env, risor.Map{})

	assert.Equal(t, s.Eval("const a = 7;"), EntryResult{})
	held := s.held
	assert.Equal(t, s.heldVals.Lines(), 1)

	// A failing entry holds nothing.
	r := s.Eval("const z = 1 / 0;")
	assert.True(t, len(r.Diagnostics) > 0)
	assert.Equal(t, s.held, held)
	assert.Equal(t, s.heldVals.Lines(), 1)

	// An export-only entry holds its const lines.
	const exportLine = "export const g = (x: int): int => x + 1;"
	assert.Equal(t, s.Eval(exportLine), EntryResult{})
	assert.Equal(t, s.held, held+"\n"+exportLine)
	assert.Equal(t, s.Eval("g(41)").Value, "42\n")

	// A companion const + export-only entry holds both.
	const multiExport = "const inc = 5;\nexport const addInc = (x: int): int => x + inc;"
	heldWithG := s.held
	assert.Equal(t, s.Eval(multiExport), EntryResult{})
	assert.Equal(t, s.held, heldWithG+"\n"+multiExport)
	assert.Equal(t, s.Eval("addInc(37)").Value, "42\n")

	// A runtime-failing export-only entry holds nothing.
	heldBeforeFail := s.held
	heldLinesBeforeFail := s.heldVals.Lines()
	r = s.Eval("export const bad = (x: int): int => x;\nconst boom = 1 / (a - 7);")
	assert.True(t, len(r.Diagnostics) > 0 && r.Diagnostics[0].Code == "divide-by-zero")
	assert.Equal(t, s.held, heldBeforeFail)
	assert.Equal(t, s.heldVals.Lines(), heldLinesBeforeFail)

	// Reset forgets all held lines and cached values.
	s.Reset()
	assert.Equal(t, s.held, "")
	assert.Equal(t, s.heldVals.Lines(), 0)
}

func TestStandaloneParseErrorsDoNotUsePriorShadowMap(t *testing.T) {
	env, err := risor.NewEnv()
	assert.NoError(t, err)
	s := NewSession(env, risor.Map{})

	// Shadowing `a` rewrites `const a = 2;` to `const a__1 = 2;`.
	assert.Equal(t, s.Eval("const a = 2;"), EntryResult{})
	assert.Equal(t, s.Eval("const a = 10;"), EntryResult{})

	// EOFError parses the pending input standalone and must report coordinates
	// in the pending input, not shifted by the previous entry's rename map.
	ds, err := s.EOFError("12345 +")
	assert.NoError(t, err)
	assert.True(t, len(ds) > 0 && ds[0].Span != nil)
	assert.Equal(t, ds[0].Span.Start, risor.Pos{Line: 1, Column: 8})

	// Immediate standalone parse errors in Eval must also keep their own coordinates.
	r := s.Eval("12345 + )")
	assert.NoError(t, r.Err)
	assert.True(t, len(r.Diagnostics) > 0 && r.Diagnostics[0].Span != nil)
	assert.Equal(t, r.Diagnostics[0].Span.Start, risor.Pos{Line: 1, Column: 9})
}

// The REPL writes a value with the allocation limit of its environment as
// the text limit (03-host.md 3.2.4 item 3): a value too large to write is
// allocation-exceeded, with no value, and what it held stays held.
func TestSessionTextLimit(t *testing.T) {
	env, err := risor.NewEnv(risor.Limits{Allocation: 1000})
	assert.NoError(t, err)
	s := NewSession(env, risor.Map{})
	src := "const a0 = [1, 2];\n"
	for i := 1; i <= 30; i++ {
		p := "a" + strconv.Itoa(i-1)
		src += "const a" + strconv.Itoa(i) + " = [" + p + ", " + p + "];\n"
	}
	assert.Equal(t, s.Eval(src), EntryResult{})
	r := s.Eval("a30")
	assert.Equal(t, r.Value, "")
	assert.Equal(t, len(r.Diagnostics), 1)
	assert.Equal(t, r.Diagnostics[0].Code, "allocation-exceeded")
	assert.Contains(t, r.Diagnostics[0].Message, "limit of 1000 allocation units")
	assert.Equal(t, s.Eval("a2").Value, "[[[1,2],[1,2]],[[1,2],[1,2]]]\n")
	// With the limit off, nothing limits the text.
	off, err := risor.NewEnv(risor.Limits{Allocation: risor.NoLimit})
	assert.NoError(t, err)
	assert.Equal(t, NewSession(off, nil).textLimit, int64(risor.NoLimit))
	assert.Equal(t, AllocationLimit(nil), int64(1_000_000))
}
