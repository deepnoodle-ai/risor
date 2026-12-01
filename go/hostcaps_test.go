package risor_test

import (
	"errors"
	"strings"
	"testing"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
)

// The chain length, union variant and map merge limits a host may lower
// (03-host.md 3.6.1 item 7, 05-types.md 20.9).

func TestHostCapsBadLimit(t *testing.T) {
	for name, l := range map[string]risor.Limits{
		"chain below 1":     {Chain: -1},
		"chain past 256":    {Chain: 257},
		"variants below 1":  {Variants: -5},
		"variants past 256": {Variants: 257},
		"merges below 0":    {Merges: -1},
		"merges past 32":    {Merges: 33},
		"merges NoLimit":    {Merges: risor.NoLimit},
	} {
		_, err := risor.NewEnv(l)
		var e *risor.Error
		assert.True(t, errors.As(err, &e), name)
		assert.Equal(t, e.Diagnostics[0].Phase, risor.PhaseDeclare, name)
		assert.Equal(t, e.Diagnostics[0].Code, "bad-limit", name)
	}
	for name, l := range map[string]risor.Limits{
		"chain 1":      {Chain: 1},
		"chain 256":    {Chain: 256},
		"variants 1":   {Variants: 1},
		"variants 256": {Variants: 256},
		"merges 0":     {Merges: risor.ZeroLimit},
		"merges 32":    {Merges: 32},
	} {
		_, err := risor.NewEnv(l)
		assert.NoError(t, err, name)
	}
}

// capFails checks src in env and gives its one diagnostic.
func capFails(t *testing.T, env *risor.Env, src string) risor.Diagnostic {
	t.Helper()
	x, err := risor.Parse(src)
	assert.NoError(t, err)
	_, err = env.Check(x)
	var e *risor.Error
	if !errors.As(err, &e) {
		t.Fatalf("%s: the check passed", src)
	}
	assert.Equal(t, len(e.Diagnostics), 1, src)
	return e.Diagnostics[0]
}

func TestHostCapsChain(t *testing.T) {
	env, err := risor.NewEnv(risor.Limits{Chain: 2})
	assert.NoError(t, err)
	x, err := risor.Parse("1 + 2 + 3")
	assert.NoError(t, err)
	_, err = env.Check(x)
	assert.NoError(t, err)
	// Link 3 is reported, and it is the only diagnostic, before a type
	// error of the program.
	d := capFails(t, env, `const a = 1 + 2 + 3 + 4; a + "s"`)
	assert.Equal(t, d.Phase, risor.PhaseCheck)
	assert.Equal(t, d.Code, "check-limit")
	assert.Equal(t, d.Message, "this chain has more than 2 links")
	assert.Equal(t, d.Span.Array(), [4]int{1, 11, 1, 24})
	// Without a check the default holds.
	x, err = risor.Parse("1 + 2 + 3 + 4")
	assert.NoError(t, err)
	_, err = env.Compile(x, risor.NoCheck)
	assert.NoError(t, err)
	// A child keeps the parent's limit, and may lower it again.
	child, err := env.With(risor.Limits{Chain: 1})
	assert.NoError(t, err)
	d = capFails(t, child, "1 + 2 + 3")
	assert.Equal(t, d.Message, "this chain has more than 1 links")
	same, err := env.With(risor.Limits{Depth: 10})
	assert.NoError(t, err)
	d = capFails(t, same, "1 + 2 + 3 + 4")
	assert.Equal(t, d.Message, "this chain has more than 2 links")
}

func TestHostCapsMerges(t *testing.T) {
	env, err := risor.NewEnv(risor.Var("m", "map<int>"), risor.Limits{Merges: 1})
	assert.NoError(t, err)
	d := capFails(t, env, "{...m, ...m}")
	assert.Equal(t, d.Code, "check-limit")
	assert.Equal(t, d.Message, "this map literal has more than 1 spreads and computed keys")
	zero, err := env.With(risor.Limits{Merges: risor.ZeroLimit})
	assert.NoError(t, err)
	d = capFails(t, zero, "{...m}")
	assert.Equal(t, d.Message, "this map literal has more than 0 spreads and computed keys")
	// The default message carries the default limit.
	def, err := risor.NewEnv(risor.Var("m", "map<int>"))
	assert.NoError(t, err)
	d = capFails(t, def, "{"+strings.Repeat("...m, ", 33)+"}")
	assert.Equal(t, d.Message, "this map literal has more than 32 spreads and computed keys")
}

func TestHostCapsVariants(t *testing.T) {
	env, err := risor.NewEnv(risor.Var("blob", "any"),
		risor.Var("u", `{k: "a"} | {k: "b"} | {k: "c"}`), risor.Limits{Variants: 2})
	assert.NoError(t, err)
	d := capFails(t, env, `blob as {k: "a"} | {k: "b"} | {k: "c"}`)
	assert.Equal(t, d.Code, "check-limit")
	assert.Equal(t, d.Message, "the union here has more than 2 variants")
	// A type line is a program type too.
	d = capFails(t, env, `type Tk = {k: "a"} | {k: "b"} | {k: "c"}; 1`)
	assert.Equal(t, d.Message, "the union here has more than 2 variants")
	// A host type is held to 256.
	x, err := risor.Parse("u")
	assert.NoError(t, err)
	_, err = env.Check(x)
	assert.NoError(t, err)
	// Without a check the default holds.
	x, err = risor.Parse(`blob as {k: "a"} | {k: "b"} | {k: "c"}`)
	assert.NoError(t, err)
	_, err = env.Compile(x, risor.NoCheck)
	assert.NoError(t, err)
}

func TestHostCapsDescription(t *testing.T) {
	env, err := risor.NewEnv(risor.Limits{Chain: 8, Variants: 16, Merges: risor.ZeroLimit})
	assert.NoError(t, err)
	d, err := env.Describe()
	assert.NoError(t, err)
	assert.Contains(t, string(d), `"limits":{"allocation":1000000,"chain":8,"depth":200,"merges":0,"steps":1000000,"variants":16}`)
	decl, err := risor.FromDescription(d)
	assert.NoError(t, err)
	env2, err := risor.NewEnv(decl)
	assert.NoError(t, err)
	d2, err := env2.Describe()
	assert.NoError(t, err)
	assert.Equal(t, string(d2), string(d))
	dg := capFails(t, env2, "1 + 2 + 3 + 4 + 5 + 6 + 7 + 8 + 9 + 10")
	assert.Equal(t, dg.Message, "this chain has more than 8 links")

	base := `{"functions":{},"limits":{"allocation":1,"chain":%s,"depth":200,"merges":%s,"steps":1,"variants":%s},"opaque":{},"reject":[],"removed":[],"variables":{},"version":"3.0"}`
	form := func(chain, merges, variants string) []byte {
		s := strings.Replace(base, "%s", chain, 1)
		s = strings.Replace(s, "%s", merges, 1)
		return []byte(strings.Replace(s, "%s", variants, 1))
	}
	// Out of range: bad-limit, at declare.
	for _, b := range [][]byte{
		form("0", "32", "256"), form("257", "32", "256"), form("256", "33", "256"),
		form("256", "32", "0"), form("256", "32", "257"), form("1.5", "32", "256"),
		form("256", "-1", "256"),
	} {
		decl, err := risor.FromDescription(b)
		assert.NoError(t, err, string(b))
		_, err = risor.NewEnv(decl)
		var e *risor.Error
		assert.True(t, errors.As(err, &e), string(b))
		assert.Equal(t, e.Diagnostics[0].Code, "bad-limit", string(b))
	}
	// Not of the form of F1 5.3: a count that is null, or missing.
	for _, b := range [][]byte{
		form("null", "32", "256"), form("256", "null", "256"), form("256", "32", "null"),
		[]byte(`{"functions":{},"limits":{"allocation":1,"depth":200,"steps":1},"opaque":{},"reject":[],"removed":[],"variables":{},"version":"3.0"}`),
	} {
		_, err := risor.FromDescription(b)
		assert.NotNil(t, err, string(b))
	}
}
