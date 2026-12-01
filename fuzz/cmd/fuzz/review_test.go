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
// whose value is that value; with FUZZ_HELPER=crash it fails.
func TestMain(m *testing.M) {
	if v := os.Getenv("FUZZ_HELPER"); v != "" {
		if v == "crash" {
			os.Exit(3)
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

// A ratio rule is over only when the guard stopped the run for the
// resource the rule measures.
func TestRatioStops(t *testing.T) {
	cs := testState()
	c := &gen.Case{Name: "x", Source: "1"}
	for _, tc := range []struct {
		rule, killed string
		over         bool
	}{
		{"ratio:time", "timeout", true}, {"ratio:time", "memory", false}, {"ratio:time", "output", false},
		{"ratio:memory", "memory", true}, {"ratio:memory", "timeout", false},
		{"budget:output", "output", true}, {"budget:output", "memory", false},
	} {
		m := meas{killed: tc.killed, r: res{fail: tc.killed}}
		if got := cs.over(violation{rule: tc.rule, impl: 1}, c, m); got != tc.over {
			t.Errorf("%s stopped by %s: over %v", tc.rule, tc.killed, got)
		}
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
