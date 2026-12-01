package eval_test

import (
	"context"
	"fmt"
	"testing"

	risor "github.com/deepnoodle-ai/risor/go/v3"
	"github.com/deepnoodle-ai/risor/go/v3/internal/assert"
	"github.com/deepnoodle-ai/risor/go/v3/internal/eval"
)

// A weight cut short at the cap changes no count (weight.go): with each pair
// of limits near what a program needs, the run has the same outcome and the
// same usage with the cap as without it. The limits are those under which
// the cap cuts: few steps and few units left at a charge of a long string.
func TestWeightCapSameCounts(t *testing.T) {
	ctx := context.Background()
	defer eval.SetWeightCap(true)
	const pre = "const s = \"é\".repeat(5000);\nconst xs = range(40).map(_ => s);\n" +
		"const m = range(40).map(i => {key: s + string(i), value: i}).toMap();\n"
	offsets := []int64{0, 1, 2, 5, 10, 30, 80, 200, 600, 2000, 6000}
	for _, src := range []string{
		`xs.join("-")`, `xs.sort()[0] == s`, `xs.sortBy(x => x)[0] == s`, `xs.unique()`,
		`xs.min() == s`, `len(xs.groupBy(x => x))`, `len(xs.countBy(x => x))`,
		`len(xs.map(x => {key: x, value: 1}).toMap())`, `len(string(xs))`, "len(`${xs}`)",
		`s.repeat(30)`, `s + s + s`, `len(s + "x")`, `xs.map(x => x + "y").join("")`,
		`xs.map(x => x.slice(1)).join("")`, `xs.map(x => x.padEnd(20000, "ab")).join("")`,
		`xs.map(x => x.replaceAll("é", "")).join("")`, `max(s, s + "", s) == s`, `xs.map(x => len(x))`,
		`len(m.keys())`, `len(m.values())`, `len(m.entries())`, `len(m.mapValues(v => v + 1))`,
	} {
		x, err := risor.Parse(pre + src)
		assert.NoError(t, err)
		free, err := risor.NewEnv(risor.Limits{Steps: risor.NoLimit, Allocation: risor.NoLimit})
		assert.NoError(t, err)
		p, err := free.Compile(x)
		assert.NoError(t, err, src)
		_, full, err := p.Measure(ctx, nil)
		assert.NoError(t, err, src)
		for _, ds := range offsets {
			for _, du := range offsets {
				env, err := risor.NewEnv(risor.Limits{Steps: max(full.Steps-ds, 0), Allocation: max(full.Allocated-du, 0)})
				assert.NoError(t, err)
				p, err := env.Compile(x)
				assert.NoError(t, err)
				var out [2]string
				for i, on := range []bool{true, false} {
					eval.SetWeightCap(on)
					v, u, err := p.Measure(ctx, nil)
					out[i] = fmt.Sprintf("%v %d %d %v", v, u.Steps, u.Allocated, err)
				}
				assert.Equal(t, out[0], out[1], src)
			}
		}
	}
}
