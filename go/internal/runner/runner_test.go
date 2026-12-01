package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deepnoodle-ai/risor/go/v3/internal/casefile"

	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

func TestVerdicts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cases.json")
	assert.NoError(t, os.WriteFile(path, []byte(`[
		{"name": "right code and span", "source": "1 +",
		 "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token", "span": [1, 4, 1, 4]}]}},
		{"name": "wrong span", "source": "1 +",
		 "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token", "span": [1, 3, 1, 4]}]}},
		{"name": "parses but a failure is expected", "source": "1",
		 "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token"}]}},
		{"name": "a value from text that does not parse", "source": "1 +",
		 "expect": {"value": 1}},
		{"name": "a value", "source": "1 + 1", "expect": {"value": 2}},
		{"name": "only checks", "source": "1 + 1", "expect": {}},
		{"name": "needs the checker", "source": "1", "expect": {"type": "int"}},
		{"name": "skipped", "source": "1", "skip": "why", "expect": {}},
		{"name": "bad env", "source": "1", "env": "{a: number}",
		 "expect": {"phase": "parse", "diagnostics": [{"code": "unexpected-token"}]}}
	]`), 0o644))
	rs := RunFile(path)
	got := map[string]Verdict{}
	for _, r := range rs {
		got[r.Case] = r.Verdict
	}
	assert.Equal(t, got, map[string]Verdict{
		"right code and span":                   Pass,
		"wrong span":                            Fail,
		"parses but a failure is expected":      Fail,
		"a value from text that does not parse": Fail,
		"a value":                               Pass,
		"only checks":                           Pass,
		"needs the checker":                     Pass,
		"skipped":                               Skip,
		"bad env":                               Fail,
	})
	assert.Equal(t, rs[1].Diffs[0].Name, "diagnostics")
	assert.Equal(t, rs[2].Diffs[0].Name, "outcome")
	assert.Equal(t, Counts(rs), map[Verdict]int{Pass: 4, Fail: 4, Skip: 1, Invalid: 0})

	assert.NoError(t, os.WriteFile(path, []byte(`[{"name": "a"}, {"name": "b"}]`), 0o644))
	rs = RunFile(path)
	assert.Equal(t, len(rs), 2)
	assert.Equal(t, rs[0].Verdict, Invalid)
}

// 03-host 3.10.7 item 6: a declare case that expects a name error does not
// compare further reported errors; one that expects any other code does.
func TestDeclareExtraDiagnostics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cases.json")
	assert.NoError(t, os.WriteFile(path, []byte(`[
		{"name": "a name error beside another error", "source": "1", "env": "{if: int}", "functions": {"f": "(x: Nope) => int"},
		 "expect": {"phase": "declare", "diagnostics": [{"code": "bad-name"}]}},
		{"name": "a type error beside another error", "source": "1", "env": "{a: Nope}", "functions": {"f": "(x: Nope) => int"},
		 "expect": {"phase": "declare", "diagnostics": [{"code": "bad-type"}]}},
		{"name": "one type error", "source": "1", "env": "{a: number}",
		 "expect": {"phase": "declare", "diagnostics": [{"code": "bad-type"}]}}
	]`), 0o644))
	got := map[string]Verdict{}
	for _, r := range RunFile(path) {
		got[r.Case] = r.Verdict
	}
	assert.Equal(t, got, map[string]Verdict{
		"a name error beside another error": Pass,
		"a type error beside another error": Fail,
		"one type error":                    Pass,
	})
}

func TestOutcomeDescriptionWithEmptyFacts(t *testing.T) {
	// F14 10.4: a case with facts, even an empty list, in the case or in
	// the header, writes description after name; a case without does not.
	path := filepath.Join(t.TempDir(), "facts.json")
	assert.NoError(t, os.WriteFile(path, []byte(`[
		{"name": "empty", "env": "{a: int}", "facts": [], "source": "1"},
		{"name": "none", "env": "{a: int}", "source": "1"}
	]`), 0o644))
	f, err := casefile.LoadNoExpect(path)
	assert.NoError(t, err)
	assert.True(t, strings.HasPrefix(Outcome(f.Cases[0]), `{"name":"empty","description":`), Outcome(f.Cases[0]))
	assert.False(t, strings.Contains(Outcome(f.Cases[1]), `"description"`), Outcome(f.Cases[1]))
	head := filepath.Join(t.TempDir(), "head.json")
	assert.NoError(t, os.WriteFile(head, []byte(`{"facts": [], "cases": [
		{"name": "from the header", "env": "{a: int}", "source": "1"}
	]}`), 0o644))
	f, err = casefile.LoadNoExpect(head)
	assert.NoError(t, err)
	assert.True(t, strings.HasPrefix(Outcome(f.Cases[0]), `{"name":"from the header","description":`), Outcome(f.Cases[0]))
}

func TestOutcomeEntryConformanceIncludesTraceAndLoadOmitsTrace(t *testing.T) {
	path := filepath.Join(t.TempDir(), "entry-and-load.json")
	assert.NoError(t, os.WriteFile(path, []byte(`[
		{"name": "entry conformance", "source": "export const f = (x: int) => x;", "entry": "f", "args": ["bad"]},
		{"name": "load conformance", "env": "{s: string}", "vars": {"s": "{\"port\": \"80\"}"}, "groups": ["json"], "returns": "{port: int}", "load": true, "source": "json.parse(s)"}
	]`), 0o644))
	f, err := casefile.LoadNoExpect(path)
	assert.NoError(t, err)

	entryLine := Outcome(f.Cases[0])
	assert.True(t, strings.Contains(entryLine, `"path":[0],"trace":[]`), entryLine)

	loadLine := Outcome(f.Cases[1])
	assert.True(t, strings.Contains(loadLine, `"path":["port"]}`), loadLine)
	assert.False(t, strings.Contains(loadLine, `"trace"`), loadLine)
}

func TestEntrySpanNullOnlyAllowedForRunPhase(t *testing.T) {
	dir := t.TempDir()
	badPath := filepath.Join(dir, "bad.json")
	assert.NoError(t, os.WriteFile(badPath, []byte(`[
		{"name": "declare null span", "source": "export const f = (x: int) => x;", "entry": "missing",
		 "expect": {"phase": "declare", "diagnostics": [{"code": "bad-name", "span": null}]}}
	]`), 0o644))
	_, err := casefile.Load(badPath)
	assert.Error(t, err)

	goodPath := filepath.Join(dir, "good.json")
	assert.NoError(t, os.WriteFile(goodPath, []byte(`[
		{"name": "run null span", "source": "export const f = (x: int) => x;", "entry": "f", "args": ["bad"],
		 "expect": {"phase": "run", "diagnostics": [{"code": "not-conforming", "span": null, "path": [0]}]}}
	]`), 0o644))
	_, err = casefile.Load(goodPath)
	assert.NoError(t, err)
}

// A report bounds every value of a run by the case's text limit (F9 6.2
// item 4): the data of a failure, in an outcome and in a list of
// diagnostics, and the arguments of a stub's call. Under a jsonLimit of 0,
// a string of 100 characters is too large to write.
func TestReportBoundsRunValues(t *testing.T) {
	long := strings.Repeat("a", 100)
	path := filepath.Join(t.TempDir(), "cases.json")
	assert.NoError(t, os.WriteFile(path, []byte(`[
		{"name": "outcome", "source": "fail(\"x\", \"`+long+`\")", "jsonLimit": 0, "expect": {"value": 1}},
		{"name": "outcome, default", "source": "fail(\"x\", \"`+long+`\")", "expect": {"value": 1}},
		{"name": "diagnostics", "source": "fail(\"x\", \"`+long+`\")", "jsonLimit": 0,
		 "expect": {"phase": "run", "diagnostics": [{"code": "failed", "data": 1}]}},
		{"name": "stub", "source": "f(\"`+long+`\")", "jsonLimit": 0,
		 "functions": {"f": {"type": "(s: string) => int", "calls": [{"args": ["b"], "result": 1}]}},
		 "expect": {"value": 1}}
	]`), 0o644))
	rs := RunFile(path)
	found := map[string]string{}
	for _, r := range rs {
		assert.Equal(t, r.Verdict, Fail, r.Case)
		found[r.Case] = r.Diffs[len(r.Diffs)-1].Found
	}
	assert.Equal(t, found["outcome"], `{"diagnostics":[{"class":"value","code":"failed","large":true,"message":"x","span":[1,1,1,114]}],"phase":"run"}`)
	assert.Contains(t, found["outcome, default"], `"data":"`+long+`"`)
	assert.Equal(t, found["diagnostics"], `[{"code":"failed","large":true}]`)
	assert.Equal(t, found["stub"], "a value too large to write")
}

// Update mode does not write jsonFails beside a value (F9 4.3): the old
// expect has value and json, and the value is now opaque.
func TestUpdateJSONFailsBesideValue(t *testing.T) {
	text := []byte(`[{"name": "x", "source": "t", "env": "{t: Time}", "opaque": ["Time"], "vars": {"t": {"$opaque": {"type": "Time", "id": 1}}}, "expect": {"value": 1, "json": "1"}}]`)
	f, err := casefile.ParseWith(text, filepath.Join(t.TempDir(), "cases.json"), casefile.Options{Update: true})
	assert.NoError(t, err)
	rs := RunLoaded(&Ctx{Update: true}, &LoadedFile{File: f, Text: text}, nil)
	assert.Equal(t, len(rs), 1)
	assert.Equal(t, rs[0].Verdict, Fail)
	assert.False(t, rs[0].Updated)
}

// A host value that holds itself, or one nested deeper than any depth
// limit, is too large to write; a long host string is refused by its
// length.
func TestFormBounds(t *testing.T) {
	cyc := []any{nil}
	cyc[0] = cyc
	assert.False(t, fits(nil, cyc))
	assert.Equal(t, valueForm(nil, cyc), tooLarge)
	var lw strings.Builder
	assert.False(t, (&lineWriter{b: &lw, room: 1000}).value(cyc))
	deep := any(1.0)
	for i := 0; i < 400; i++ {
		deep = []any{deep}
	}
	assert.True(t, fits(nil, deep))
	assert.False(t, fits(nil, []any{deep}))
	jl := int64(0)
	c := &casefile.Case{JSONLimit: &jl}
	assert.True(t, fits(c, strings.Repeat("€", 61)))
	assert.False(t, fits(c, strings.Repeat("€", 62)))
}

// The second review of the size limits (round 4): a value as deep as any
// depth limit allows is written inside its expect; an expect that cannot be
// written is never updated to nothing; the writers make a key valid UTF-8,
// do not wrap on a large limit, and test a host string by its length.
func TestFormReview(t *testing.T) {
	deep := any(1.0)
	for i := 0; i < 400; i++ {
		deep = []any{deep}
	}
	assert.True(t, fits(nil, deep))
	assert.False(t, fits(nil, []any{deep}))
	r := written(Result{Case: "x"}, map[string]any{"value": deep}, func() Result { return Result{Verdict: Fail} })
	assert.True(t, r.Updated)
	assert.Equal(t, r.NewExpect, `{"value":`+strings.Repeat("[", 400)+"1"+strings.Repeat("]", 400)+"}")
	cyc := []any{nil}
	cyc[0] = cyc
	r = written(Result{Case: "x"}, map[string]any{"value": cyc}, func() Result { return Result{Verdict: Fail} })
	assert.False(t, r.Updated)
	assert.Equal(t, r.Verdict, Fail)

	s, ok := formWithin(map[string]any{"\xff\n": 0.0}, 63)
	assert.True(t, ok)
	assert.Equal(t, s, "{\"�\\n\":0}")
	var lw strings.Builder
	assert.True(t, (&lineWriter{b: &lw, room: 63}).value(map[string]any{"\xff\n": 0.0}))
	assert.Equal(t, lw.String(), "{\"�\\n\":0}")

	// Keys are in code point order of the form written: U+FFFD after é.
	order := map[string]any{"\x80": 1.0, "é": 2.0}
	s, ok = formWithin(order, 63)
	assert.True(t, ok)
	assert.Equal(t, s, `{"é":2,"�":1}`)
	lw.Reset()
	assert.True(t, (&lineWriter{b: &lw, room: 63}).value(order))
	assert.Equal(t, lw.String(), `{"é":2,"�":1}`)

	huge := int64(1) << 56
	assert.True(t, fits(&casefile.Case{JSONLimit: &huge}, "x"))
	lw.Reset()
	assert.True(t, (&lineWriter{b: &lw, room: 64*huge + 63}).value("x"))

	zero := int64(0)
	c0 := &casefile.Case{JSONLimit: &zero}
	big := strings.Repeat("\xff", 64<<20)
	type named string
	start := time.Now()
	assert.False(t, fits(c0, &big))
	assert.False(t, fits(c0, named(big)))
	prefix := strings.Repeat("k", 1<<20)
	assert.False(t, fits(c0, map[string]any{prefix + "a": 0.0, prefix + "b": 0.0}))
	assert.True(t, time.Since(start) < 300*time.Millisecond, time.Since(start))
}

// Update mode writes a value as deep as the largest depth limit allows,
// 400 lists, inside its expect (F9 4.3).
func TestUpdateDeepValue(t *testing.T) {
	text := []byte(`[{"name": "x", "source": "range(400).reduce((acc, _) => [acc], 1 as any)", "limits": {"depth": 400}, "expect": {"value": 1}}]`)
	f, err := casefile.ParseWith(text, filepath.Join(t.TempDir(), "cases.json"), casefile.Options{Update: true})
	assert.NoError(t, err)
	rs := RunLoaded(&Ctx{Update: true}, &LoadedFile{File: f, Text: text}, nil)
	assert.Equal(t, len(rs), 1)
	assert.True(t, rs[0].Updated, rs[0].String())
	assert.True(t, strings.HasPrefix(rs[0].NewExpect, `{"value":[[[`), rs[0].NewExpect)
}
