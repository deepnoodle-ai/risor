package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/casefile"
	"github.com/deepnoodle-ai/risor/go/v3/internal/types"
)

// A runner turns the check deadline off in every environment it builds
// (05-types.md 20.8 item 5): its checks start no timer, under the default
// environment as the base and under a host's base that sets a deadline,
// and for a case file written as a program. The timer is replaced so that
// a deadline, if one were started, would pass at once.
func TestRunnerTurnsCheckDeadlineOff(t *testing.T) {
	var started int
	old := types.AfterFunc
	types.AfterFunc = func(d time.Duration, f func()) *time.Timer {
		started++
		f()
		return time.AfterFunc(time.Hour, func() {})
	}
	defer func() { types.AfterFunc = old }()

	text := []byte(`[
		{"name": "a value", "env": "{a: int}", "vars": {"a": 1}, "source": "a + 1", "expect": {"value": 2}},
		{"name": "a type", "env": "{a: int}", "source": "a + 1", "expect": {"type": "int"}},
		{"name": "a completion", "env": "{user: int}", "complete": "us‸",
		 "expect": {"completion": {"span": [1, 1, 1, 3], "items": [{"label": "user", "kind": "variable", "detail": "int"}]}}}
	]`)
	path := filepath.Join(t.TempDir(), "cases.json")
	assert.NoError(t, os.WriteFile(path, text, 0o644))
	for _, r := range RunFile(path) {
		assert.Equal(t, r.Verdict, Pass, r.Case, r.Reason, r.Diffs)
	}
	f, err := casefile.LoadNoExpect(path)
	assert.NoError(t, err)
	for _, c := range f.Cases {
		assert.False(t, strings.Contains(Outcome(c), "check-limit"), c.Name)
	}
	// A host's base with a deadline of its own: the cases' environments are
	// its children, with the deadline off.
	base, err := risor.NewEnv(risor.Limits{CheckDeadline: 5 * time.Second})
	assert.NoError(t, err)
	pf, err := casefile.ParseWith(text, path, casefile.Options{})
	assert.NoError(t, err)
	for _, r := range RunLoaded(&Ctx{Base: base}, &LoadedFile{File: pf, Text: text}, nil) {
		assert.Equal(t, r.Verdict, Pass, r.Case, r.Reason, r.Diffs)
	}
	// A case file written as a program is read by a check of its own.
	_, err = LoadProgram([]byte(`[{name: "p", source: "1 + 1", expect: {value: 2}}]`), "cases.risor", casefile.Options{})
	assert.NoError(t, err)
	assert.Equal(t, started, 0)
	// The same base outside a runner starts its timer.
	x, err := risor.Parse("1")
	assert.NoError(t, err)
	_, err = base.Check(x)
	assert.Error(t, err)
	assert.Equal(t, started, 1)
}
