package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/deepnoodle-ai/risor/fuzz/internal/gen"
	"github.com/deepnoodle-ai/risor/fuzz/internal/impl"
)

// The test binary is also a fake outcome command: with FUZZ_HELPER set to a
// value it reads the case file named last and writes, for each case, a line
// whose value is that value; with FUZZ_HELPER=crash it fails, and with
// FUZZ_HELPER=sleep it sleeps a minute, for a guard to stop it.
func TestMain(m *testing.M) {
	if v := os.Getenv("FUZZ_HELPER"); v != "" {
		if v == "crash" {
			os.Exit(3)
		}
		if v == "sleep" {
			time.Sleep(time.Minute)
		}
		data, err := os.ReadFile(os.Args[len(os.Args)-1])
		if err != nil {
			os.Exit(4)
		}
		var cases []struct {
			Name string `json:"name"`
		}
		if json.Unmarshal(data, &cases) != nil {
			var f struct {
				Cases []struct {
					Name string `json:"name"`
				} `json:"cases"`
			}
			if json.Unmarshal(data, &f) != nil {
				os.Exit(5)
			}
			cases = f.Cases
		}
		for _, c := range cases {
			fmt.Printf(`{"name":%q,"phase":null,"value":%s,"steps":0,"units":0}`+"\n", c.Name, v)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fake(name, value string) *impl.Impl {
	return &impl.Impl{Name: name, Dir: ".", Cmd: []string{os.Args[0]}, Env: []string{"FUZZ_HELPER=" + value}}
}

func TestFailKindOutput(t *testing.T) {
	for f, want := range map[string]string{"output": "output", "memory": "memory", "timeout": "timeout", "status 1: x": "status"} {
		if got := failKind(f); got != want {
			t.Errorf("failKind(%q) = %q, want %q", f, got, want)
		}
	}
}

// A difference signed over the implementations a cost guard did not stop is
// matched by candidates signed over the same ones, so it shrinks; signed
// over all of them it never matches.
func TestSigTestSubset(t *testing.T) {
	cfg := &config{tmp: t.TempDir(), timeout: 20 * time.Second,
		impls: []*impl.Impl{fake("a", "1"), fake("b", "crash"), fake("c", "2")}}
	cases := []*gen.Case{{Name: "x", Source: "1"}}
	saved := sigTest(cfg, []int{0, 2})(cases)[0]
	if saved != "a-c=value" {
		t.Fatalf("over a and c: %q", saved)
	}
	if all := sigTest(cfg, allImpls(cfg))(cases)[0]; all == saved {
		t.Fatalf("over all three it matched: %q", all)
	}
	// shrinkDiff keeps a smaller case that shows the saved difference.
	c := &gen.Case{Name: "x", Source: "[1, 2, 3]", Prog: nil, Mode: gen.Mangled}
	small := shrinkDiff(cfg, c, saved, []int{0, 2})
	if len(small.Source) >= len(c.Source) {
		t.Errorf("nothing shrank: %q", small.Source)
	}
}

func TestNeedsBuild(t *testing.T) {
	tmp := t.TempDir()
	def := func() *impl.Impl {
		return &impl.Impl{Name: "go", Cmd: []string{filepath.Join(tmp, "outcome-go")}}
	}
	im := def()
	if !needsBuild(im, false, false, tmp) {
		t.Error("no build without -nobuild")
	}
	im = def()
	if needsBuild(im, true, false, tmp) || im.Cmd[0] != "go" {
		t.Errorf("-nobuild: %v", im.Cmd)
	}
	im = def()
	if !needsBuild(im, true, true, tmp) || launcher(im.Cmd) != "" {
		t.Errorf("-nobuild -cost: %v", im.Cmd)
	}
	im = &impl.Impl{Name: "go", Cmd: []string{"/bin/outcome"}}
	if needsBuild(im, true, true, tmp) || im.Cmd[0] != "/bin/outcome" {
		t.Errorf("-nobuild with -cmd: %v", im.Cmd)
	}
	for cmd, want := range map[string]string{"go run ./cmd/outcome": "go run", "/usr/bin/cargo run --bin outcome": "cargo run", "npx tsx x.ts": "npx", "node scripts/outcome.ts": "", "/tmp/outcome-go": ""} {
		if got := launcher(strings.Fields(cmd)); got != want {
			t.Errorf("launcher(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func TestReplayCase(t *testing.T) {
	c, note := replayCase([]byte(`{"confirmed": false, "case": {"name": "small"}, "original": {"name": "big"}}`))
	if !strings.Contains(string(c), "big") || note == "" {
		t.Errorf("an unconfirmed finding replays %s", c)
	}
	c, note = replayCase([]byte(`{"confirmed": true, "case": {"name": "small"}, "original": {"name": "big"}}`))
	if !strings.Contains(string(c), "small") || note != "" {
		t.Errorf("a confirmed finding replays %s", c)
	}
	if c, _ := replayCase([]byte(`{"difference": "x", "case": {"name": "small"}, "original": {"name": "big"}}`)); !strings.Contains(string(c), "small") {
		t.Errorf("a differential finding replays %s", c)
	}
	if c, _ := replayCase([]byte(`[{"name": "a"}]`)); c != nil {
		t.Errorf("a case file replays %s", c)
	}
}

func TestGuardClamps(t *testing.T) {
	cs := testState()
	cs.base = []baseline{{wall: 100 * time.Millisecond, rss: 40 * mb}, {}, {}}
	c := &gen.Case{Name: "x", Source: "1"}
	cs.cc.budget = 20 * time.Second
	if g := cs.guardFor(violation{rule: "budget:time"}, c); g.Timeout != cs.cc.kill {
		t.Errorf("a budget probe past -costkill: %v", g.Timeout)
	}
	cs.cc.maxRSS = 128 * mb
	if g := cs.guardFor(violation{rule: "budget:memory"}, c); g.MaxRSS != 128*mb {
		t.Errorf("a memory probe past -maxrss: %d MB", g.MaxRSS/mb)
	}
	cs.cc.maxRSS = 0
	if g := cs.guardFor(violation{rule: "budget:memory"}, c); g.MaxRSS != 340*mb {
		t.Errorf("with no -maxrss: %d MB", g.MaxRSS/mb)
	}
	if capRSS(140*mb, 128*mb) != 128*mb || capRSS(140*mb, 0) != 140*mb || capRSS(100*mb, 128*mb) != 100*mb {
		t.Error("capRSS")
	}
}

// A rule is judged on the numbers a run reached: a stop by a guard set
// under the rule's threshold decides nothing.
func TestRatioStops(t *testing.T) {
	cs := testState()
	stop := func(killed string, wall time.Duration, rss int64) meas {
		return meas{killed: killed, wall: wall, rss: rss, r: res{fail: killed}}
	}
	for _, tc := range []struct {
		name   string
		isTime bool
		m      meas
		least  int64
		over   bool
	}{
		{"time stop past the threshold", true, stop("timeout", 2*time.Second+slack, 0), int64(100 * time.Millisecond), true},
		{"time stop under it", true, stop("timeout", 1500*time.Millisecond, 0), int64(100 * time.Millisecond), false},
		{"memory stop by a guard -maxrss lowered", false, stop("memory", 0, 984*mb), 100 * mb, false},
		{"memory stop past the threshold", false, stop("memory", 0, 2100*mb), 100 * mb, true},
		{"time past it on a memory stop", true, stop("memory", 2*time.Second+slack, 0), int64(100 * time.Millisecond), true},
	} {
		if got := cs.ratioOver(tc.isTime, tc.m, tc.least); got != tc.over {
			t.Errorf("%s: over %v", tc.name, got)
		}
	}
	c := &gen.Case{Name: "x", Source: "1"}
	if !cs.over(violation{rule: "budget:output", impl: 1}, c, stop("output", 0, 0)) || cs.over(violation{rule: "budget:output", impl: 1}, c, stop("memory", 0, 2000*mb)) {
		t.Error("budget:output")
	}
	// budget:memory under a guard -maxrss set below the budget.
	if cs.over(violation{rule: "budget:memory", impl: 1}, c, stop("memory", 0, 250*mb)) {
		t.Error("a memory stop under the budget is over")
	}
}

// A run a guard stopped and a run that crashed are not references of the
// ratio rule, and a stopped run is charged the most work it could do.
func TestJudgeStoppedReference(t *testing.T) {
	cs := testState()
	c := &gen.Case{Name: "x", Source: strings.Repeat("1+", 500) + "1"}
	// A million steps: no charge for 800 ms.
	done := func(wall time.Duration) meas {
		return meas{r: lineWith(t, 1_000_000), wall: wall, rss: mb, alone: true}
	}
	ms := []meas{
		{killed: "memory", r: res{fail: "memory"}, wall: 30 * time.Millisecond, rss: 2100 * mb, alone: true},
		done(800 * time.Millisecond),
		{r: res{fail: "status 134: abort"}, wall: 10 * time.Millisecond, rss: mb, alone: true},
	}
	var got []string
	for _, v := range cs.judge(c, ms) {
		got = append(got, v.rule+" "+cs.cfg.impls[v.impl].Name)
	}
	if strings.Join(got, "; ") != "budget:memory go" {
		t.Errorf("got %q, want only budget:memory go", got)
	}
	// With a reference that completed, the ratio rule applies.
	ms[2] = done(30 * time.Millisecond)
	got = nil
	for _, v := range cs.judge(c, ms) {
		got = append(got, v.rule+" "+cs.cfg.impls[v.impl].Name)
	}
	if strings.Join(got, "; ") != "budget:memory go; ratio:time ts" {
		t.Errorf("got %q", got)
	}
	// A stopped run 600 ms in is not charged by the work its source shows.
	stopped := meas{killed: "memory", r: res{fail: "memory"}, wall: 600 * time.Millisecond, rss: 250 * mb, alone: true}
	if cs.over(violation{rule: "charge:time", impl: 0}, c, stopped) {
		t.Error("a stopped run was charged for its source alone")
	}
}

// With no implementation but the target that completes, the ratio rule is
// undecided: least says so, over and still say no.
func TestRatioNoReference(t *testing.T) {
	cs := testState()
	cs.cfg.impls = []*impl.Impl{fake("go", "1"), fake("ts", "sleep"), fake("rust", "crash")}
	cs.cfg.tmp = t.TempDir()
	cs.cc.kill = 300 * time.Millisecond
	cs.base = make([]baseline, 3)
	cs.nAlone, cs.top = make([]int, 3), make([][]topCase, 3)
	c := &gen.Case{Name: "x", Source: "1"}
	v := violation{rule: "ratio:time", impl: 0}
	if _, ok := cs.least(v, c); ok {
		t.Error("a stopped run or a crash gave a reference")
	}
	if cs.over(v, c, meas{wall: 10 * time.Minute, r: lineWith(t, 1)}) {
		t.Error("over with no reference")
	}
	if cs.still(v, c) {
		t.Error("still with no reference")
	}
	cs.cfg.impls[2] = fake("rust", "1")
	if _, ok := cs.least(v, c); !ok {
		t.Error("a run that completed is not a reference")
	}
	if !cs.over(v, c, meas{wall: 10 * time.Minute, r: lineWith(t, 1)}) {
		t.Error("ten minutes is not over twenty times a trivial run")
	}
}

type failWriter struct{ closed bool }

func (f *failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }
func (f *failWriter) Close() error              { f.closed = true; return nil }

func TestCostLogErrors(t *testing.T) {
	cs := testState()
	w := &failWriter{}
	cs.log = w
	c := &gen.Case{Name: "x", Source: "1"}
	cs.logCase(c, []meas{{}, {}, {}}, nil)
	if err := cs.closeLog(); err == nil || !strings.Contains(err.Error(), "disk full") || !w.closed {
		t.Errorf("closeLog: %v, closed %v", err, w.closed)
	}
	if cs.closeLog() != nil {
		t.Error("no log is no error")
	}
}

// A finding file holds the case as generated beside the shrunk one.
func TestWriteCostKeepsOriginal(t *testing.T) {
	cs := testState()
	cs.base = make([]baseline, 3)
	orig := &gen.Case{Name: "big", Source: "[1, 2, 3, 4]"}
	small := &gen.Case{Name: "small", Source: "[1]"}
	path := filepath.Join(t.TempDir(), "f.json")
	v := violation{rule: "budget:time", impl: 1, value: 2, limit: 1}
	ms := []meas{{r: lineWith(t, 1)}, {r: lineWith(t, 1)}, {r: lineWith(t, 1)}}
	cs.writeCost(path, 0, 0, v, orig, ms, []violation{v}, small, ms, nil)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]any
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if f["confirmed"] != false || f["original"].(map[string]any)["name"] != "big" || f["case"].(map[string]any)["name"] != "small" {
		t.Errorf("confirmed %v, original %v, case %v", f["confirmed"], f["original"], f["case"])
	}
	if c, _ := replayCase(data); !strings.Contains(string(c), `"big"`) {
		t.Errorf("replay runs %s", c)
	}
}
