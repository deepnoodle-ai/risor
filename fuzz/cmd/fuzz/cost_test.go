package main

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/deepnoodle-ai/risor/fuzz/internal/gen"
	"github.com/deepnoodle-ai/risor/fuzz/internal/impl"
	"github.com/deepnoodle-ai/risor/fuzz/internal/outcome"
)

func testState() *costState {
	cfg := &config{impls: []*impl.Impl{{Name: "go"}, {Name: "ts"}, {Name: "rust"}}}
	cc := &costConfig{
		budget: time.Second, budgetMem: 300 * mb, ratio: 20, floor: 500 * time.Millisecond,
		floorMem: 200 * mb, charge: 500 * time.Millisecond, rate: defaultRate, memRate: defaultMemRate,
		kill: 5 * time.Second, maxRSS: 1024 * mb,
	}
	return &costState{cfg: cfg, cc: cc}
}

func lineWith(t *testing.T, steps int) res {
	t.Helper()
	l, err := outcome.Parse(`{"name":"x","phase":null,"value":1,"steps":` + strconv.Itoa(steps) + `,"units":0}`)
	if err != nil {
		t.Fatal(err)
	}
	return res{line: l}
}

func TestJudge(t *testing.T) {
	cs := testState()
	c := &gen.Case{Name: "x", Source: strings.Repeat("1+", 500) + "1"} // about 1,000 code points
	ms := func(walls []time.Duration, rss []int64, steps int) []meas {
		out := make([]meas, len(walls))
		for k := range walls {
			out[k] = meas{r: lineWith(t, steps), wall: walls[k], rss: rss[k], alone: true}
		}
		return out
	}
	ms10 := time.Millisecond * 10
	cases := []struct {
		name  string
		ms    []meas
		rules []string
	}{
		{"cheap everywhere", ms([]time.Duration{ms10, ms10, ms10}, []int64{mb, mb, mb}, 100), nil},
		{"over the time budget", ms([]time.Duration{ms10, 1500 * time.Millisecond, 100 * time.Millisecond}, []int64{mb, mb, mb}, 100_000_000),
			[]string{"budget:time ts"}},
		{"over the memory budget", ms([]time.Duration{ms10, ms10, ms10}, []int64{mb, 400 * mb, mb}, 100_000_000),
			[]string{"budget:memory ts"}},
		{"far out of line with the others", ms([]time.Duration{ms10, 700 * time.Millisecond, ms10}, []int64{mb, mb, mb}, 100_000_000),
			[]string{"ratio:time ts"}},
		{"slow for the work asked, everywhere", ms([]time.Duration{600 * time.Millisecond, 700 * time.Millisecond, 600 * time.Millisecond}, []int64{mb, mb, mb}, 2000),
			[]string{"charge:time go", "charge:time ts", "charge:time rust"}},
		{"slow, but for a run of many steps", ms([]time.Duration{600 * time.Millisecond, 700 * time.Millisecond, 600 * time.Millisecond}, []int64{mb, mb, mb}, 1_000_000), nil},
		{"under the floor, whatever the ratio", ms([]time.Duration{time.Millisecond, 400 * time.Millisecond, time.Millisecond}, []int64{mb, 150 * mb, mb}, 100_000_000), nil},
	}
	for _, tc := range cases {
		var got []string
		for _, v := range cs.judge(c, tc.ms) {
			got = append(got, v.rule+" "+cs.cfg.impls[v.impl].Name)
		}
		if strings.Join(got, "; ") != strings.Join(tc.rules, "; ") {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.rules)
		}
	}
	// A run the guard stopped is over budget; a crash is an outcome.
	killed := ms([]time.Duration{ms10, 5 * time.Second, ms10}, []int64{mb, mb, mb}, 10)
	killed[1] = meas{r: res{fail: "timeout"}, wall: 5 * time.Second, alone: true, killed: "timeout"}
	if vs := cs.judge(c, killed); len(vs) != 1 || vs[0].rule != "budget:time" || vs[0].impl != 1 {
		t.Errorf("a stopped run: %+v", vs)
	}
	wrote := ms([]time.Duration{ms10, ms10, ms10}, []int64{mb, mb, mb}, 10)
	wrote[2] = meas{r: res{fail: "output"}, wall: ms10, rss: mb, alone: true, killed: "output"}
	if vs := cs.judge(c, wrote); len(vs) != 1 || vs[0].rule != "budget:output" || vs[0].impl != 2 {
		t.Errorf("a run past the output guard: %+v", vs)
	}
	crashed := ms([]time.Duration{ms10, 3 * time.Second, ms10}, []int64{mb, mb, mb}, 10)
	crashed[1].r = res{fail: "status 134: abort"}
	if vs := cs.judge(c, crashed); len(vs) != 0 {
		t.Errorf("a crash was judged for cost: %+v", vs)
	}
}

func TestOverEarlyGuard(t *testing.T) {
	cs := testState()
	c := &gen.Case{Name: "x", Source: "1"}
	v := violation{rule: "budget:time", impl: 1}
	if !cs.over(v, c, meas{killed: "timeout", wall: time.Second + slack, r: res{fail: "timeout"}}) {
		t.Error("a run stopped at the budget is not over")
	}
	if cs.over(v, c, meas{killed: "timeout", wall: 800 * time.Millisecond, r: res{fail: "timeout"}}) {
		t.Error("a run stopped by a guard under the budget is over")
	}
	if cs.over(v, c, meas{wall: 900 * time.Millisecond, r: lineWith(t, 1)}) {
		t.Error("a run under the budget is over")
	}
	cs.base = []baseline{{}, {wall: 100 * time.Millisecond}, {}}
	if g := cs.guardFor(v, c); g.Timeout != 100*time.Millisecond+time.Second+slack {
		t.Errorf("the guard of budget:time is %v", g.Timeout)
	}
}
