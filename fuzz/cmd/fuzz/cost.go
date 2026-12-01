package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/deepnoodle-ai/risor/fuzz/internal/gen"
	"github.com/deepnoodle-ai/risor/fuzz/internal/impl"
	"github.com/deepnoodle-ai/risor/fuzz/internal/outcome"
	"github.com/deepnoodle-ai/risor/fuzz/internal/shrink"
)

// The cost mode (-cost) measures what each implementation spends on each
// case: wall time and peak memory, one case in one process, net of what the
// implementation spends on a trivial case. It reports a case that passes a
// budget, that one implementation spends far more on than the others, or
// that costs far more than its source and its run's charge. It compares the
// outcomes as the differential mode does.
//
// Most cases are cheap, and node takes a tenth of a second to start, so the
// cases are first run in batches, one process for each batch. A batch that
// stays under the screen (half the least threshold) clears every case in it:
// a case alone costs no more than the batch it is in. A batch over the
// screen is split in two, down to single cases, which are measured alone.
// So every number in a finding belongs to one case in one process.

// costConfig holds the thresholds of the cost mode.
type costConfig struct {
	budget    time.Duration // the time budget of one case, net of start
	budgetMem int64         // the memory budget, net of the start
	ratio     float64       // how far out of line with the cheapest is a finding
	floor     time.Duration // the least time the ratio rule looks at
	floorMem  int64         // the least memory the ratio and charge rules look at
	charge    time.Duration // the least time the charge rule looks at
	rate      time.Duration // the time allowed for each unit of work
	memRate   int64         // the memory allowed for each unit of work
	kill      time.Duration // the time guard of one case alone
	maxRSS    int64         // the memory guard of every run
	batch     int           // cases in one batch of the screen
	logPath   string
}

// The units of work of a case are the code points of its source, the bytes
// of its host values, and the steps and units its run reports.
const (
	defaultRate    = 5 * time.Microsecond
	defaultMemRate = 4096
	slack          = 50 * time.Millisecond
	mb             = 1 << 20
)

type baseline struct {
	wall time.Duration
	rss  int64
}

// meas is what one implementation spent on one case. wall and rss are net
// of the baseline. When alone is false they are the batch's numbers, an
// upper bound under the screen.
type meas struct {
	r      res
	wall   time.Duration
	rss    int64
	alone  bool
	killed string // "timeout", "memory" or "output" when a guard stopped the run
}

// violation is one rule a case broke in one implementation.
type violation struct {
	rule         string // budget:time, budget:memory, budget:output, ratio:time, ratio:memory, charge:time, charge:memory
	impl         int
	value, limit float64 // seconds or bytes
}

func (v violation) isTime() bool { return strings.HasSuffix(v.rule, ":time") }

func (cs *costState) describe(v violation) string {
	name := cs.cfg.impls[v.impl].Name
	if v.isTime() {
		return fmt.Sprintf("%s %s %.2fs > %.2fs", v.rule, name, v.value, v.limit)
	}
	if v.rule == "budget:output" {
		return fmt.Sprintf("%s %s wrote more than %.0fMB", v.rule, name, v.limit/mb)
	}
	return fmt.Sprintf("%s %s %.0fMB > %.0fMB", v.rule, name, v.value/mb, v.limit/mb)
}

type costState struct {
	cfg    *config
	cc     *costConfig
	base   []baseline
	log    io.WriteCloser
	logErr error // the first error of a write to log
	mu     sync.Mutex
	// one runs one case alone at a time: its numbers are not shared with
	// another heavy run, and at most one child is past the screen's memory.
	one sync.Mutex
	n   int // files written, for unique names
	// nAlone counts the cases measured alone, for each implementation;
	// top keeps the costliest of them.
	nAlone []int
	top    [][]topCase
	// shrunk groups the findings written by their rule and the shape left
	// after shrinking: composed shapes that shrink to one cause meet here.
	shrunk      map[string][]string
	shrunkOrder []string
}

type topCase struct {
	wall  time.Duration
	rss   int64
	name  string
	shape string
}

func (cs *costState) file(cases []*gen.Case) string {
	cs.mu.Lock()
	cs.n++
	n := cs.n
	cs.mu.Unlock()
	path := filepath.Join(cs.cfg.tmp, fmt.Sprintf("cost-%d.json", n))
	if err := os.WriteFile(path, gen.File(cases), 0o644); err != nil {
		panic(err)
	}
	return path
}

func netDur(d, base time.Duration) time.Duration { return max(0, d-base) }
func netMem(m, base int64) int64                 { return max(0, m-base) }

// measureBase runs a trivial case alone five times in each implementation,
// and keeps the median time and memory: the start of the process, which no
// case is charged for.
func (cs *costState) measureBase() error {
	triv := &gen.Case{Name: "base", Mode: gen.Typed, Source: "1"}
	cs.base = make([]baseline, len(cs.cfg.impls))
	for k, im := range cs.cfg.impls {
		path := cs.file([]*gen.Case{triv})
		var walls []time.Duration
		var rsss []int64
		for range 5 {
			r, err := im.RunGuarded(path, impl.Guard{Timeout: 30 * time.Second})
			if err != nil {
				return err
			}
			if r.Failed() {
				return fmt.Errorf("%s: the trivial case failed: %s", im.Name, r.Describe())
			}
			walls = append(walls, r.Wall)
			rsss = append(rsss, r.PeakRSS)
		}
		sort.Slice(walls, func(i, j int) bool { return walls[i] < walls[j] })
		sort.Slice(rsss, func(i, j int) bool { return rsss[i] < rsss[j] })
		cs.base[k] = baseline{wall: walls[2], rss: rsss[2]}
	}
	return nil
}

// screenTime and screenMem are half the least threshold of any rule.
func (cs *costState) screenTime() time.Duration {
	return min(cs.cc.budget, cs.cc.floor, cs.cc.charge) / 2
}
func (cs *costState) screenMem() int64 { return min(cs.cc.budgetMem, cs.cc.floorMem) / 2 }

// alone measures one case alone in implementation k, within a guard.
func (cs *costState) aloneGuarded(k int, c *gen.Case, g impl.Guard) meas {
	im := cs.cfg.impls[k]
	path := cs.file([]*gen.Case{c})
	defer os.Remove(path)
	cs.one.Lock()
	r, err := im.RunGuarded(path, g)
	cs.one.Unlock()
	m := meas{alone: true}
	if err != nil {
		m.r.fail = err.Error()
		return m
	}
	b := cs.base[k]
	m.wall, m.rss = netDur(r.Wall, b.wall), netMem(r.PeakRSS, b.rss)
	switch {
	case r.Timeout:
		m.killed, m.r.fail = "timeout", "timeout"
	case r.Memory:
		m.killed, m.r.fail = "memory", "memory"
	case r.Output:
		m.killed, m.r.fail = "output", "output"
	case r.Failed():
		m.r.fail = r.Describe()
	default:
		lines, perr := outcome.ParseAll(r.Stdout)
		switch {
		case perr != nil:
			m.r.fail = "bad line: " + perr.Error()
		case len(lines) != 1 || lines[0].Name != c.Name:
			m.r.fail = "missing line"
		default:
			m.r.line = lines[0]
		}
	}
	cs.mu.Lock()
	cs.nAlone[k]++
	t := topCase{wall: m.wall, rss: m.rss, name: c.Name, shape: shapeOf(c)}
	seen := false
	for i, o := range cs.top[k] {
		if o.name == t.name && o.shape == t.shape {
			cs.top[k][i].wall, cs.top[k][i].rss = max(o.wall, t.wall), max(o.rss, t.rss)
			seen = true
		}
	}
	if !seen {
		cs.top[k] = append(cs.top[k], t)
	}
	sort.Slice(cs.top[k], func(i, j int) bool { return cs.top[k][i].wall > cs.top[k][j].wall })
	if len(cs.top[k]) > 5 {
		cs.top[k] = cs.top[k][:5]
	}
	cs.mu.Unlock()
	return m
}

func (cs *costState) alone(k int, c *gen.Case) meas {
	return cs.aloneGuarded(k, c, impl.Guard{Timeout: cs.cc.kill})
}

// screen measures cases in implementation k: in a batch while the batch
// stays under the screen, else in halves, down to one case alone.
func (cs *costState) screen(k int, cases []*gen.Case) []meas {
	if len(cases) == 1 {
		return []meas{cs.alone(k, cases[0])}
	}
	b := cs.base[k]
	path := cs.file(cases)
	r, err := cs.cfg.impls[k].RunGuarded(path, impl.Guard{Timeout: b.wall + cs.screenTime(), MaxRSS: capRSS(b.rss+cs.screenMem(), cs.cc.maxRSS)})
	os.Remove(path)
	out := make([]meas, len(cases))
	if err != nil {
		for i := range out {
			out[i].r.fail = err.Error()
		}
		return out
	}
	lines, perr := outcome.ParseAll(r.Stdout)
	wall, rss := netDur(r.Wall, b.wall), netMem(r.PeakRSS, b.rss)
	if r.Failed() || perr != nil || wall > cs.screenTime() || rss > cs.screenMem() {
		h := len(cases) / 2
		return append(cs.screen(k, cases[:h]), cs.screen(k, cases[h:])...)
	}
	byName := map[string]*outcome.Line{}
	for _, l := range lines {
		byName[l.Name] = l
	}
	for i, c := range cases {
		out[i] = meas{wall: wall, rss: rss}
		if l := byName[c.Name]; l != nil {
			out[i].r.line = l
		} else {
			out[i].r.fail = "missing line"
		}
	}
	return out
}

// screenAll screens cases in every implementation at once.
func (cs *costState) screenAll(cases []*gen.Case) [][]meas {
	out := make([][]meas, len(cs.cfg.impls))
	var wg sync.WaitGroup
	for k := range cs.cfg.impls {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out[k] = cs.screen(k, cases)
		}()
	}
	wg.Wait()
	return out
}

// work gives the units of work of a case in one implementation's run.
func work(c *gen.Case, m meas) float64 {
	w := float64(utf8.RuneCountInString(c.Text()))
	for _, v := range c.Vars {
		if !v.Missing {
			b, _ := json.Marshal(v.Value)
			w += float64(len(b))
		}
	}
	if m.r.line != nil {
		if s, ok := m.r.line.Steps.(float64); ok {
			w += s
		}
		if u, ok := m.r.line.Units.(float64); ok {
			w += u
		}
	}
	return w
}

// workMax is the most units of work a case's run can report: the source,
// the host values, and the step and unit limits.
func workMax(c *gen.Case) float64 {
	w := work(c, meas{})
	steps, units := 1_000_000, 1_000_000
	if c.Limits != nil {
		if c.Limits.Steps != nil {
			steps = *c.Limits.Steps
		}
		if c.Limits.Allocation != nil {
			units = *c.Limits.Allocation
		}
	}
	return w + float64(steps+units)
}

// judge applies the rules to one case's measurements. Every implementation
// over the screen has been measured alone.
//
// A rule is judged on the numbers a run reached. A run a guard stopped
// reached at least them, so a stop breaks a rule only when its numbers are
// over the rule's threshold: a stop by a guard set below the threshold, by
// -costkill or -maxrss, decides nothing.
func (cs *costState) judge(c *gen.Case, ms []meas) []violation {
	cc := cs.cc
	var out []violation
	for k, m := range ms {
		if m.r.fail != "" && m.killed == "" {
			continue // a crash is an outcome, compared below
		}
		add := func(rule string, value, limit float64) {
			out = append(out, violation{rule: rule, impl: k, value: value, limit: limit})
		}
		fastest, smallest, ok := reference(ms, k)
		w := workOf(c, m)
		switch {
		case m.wall > cc.budget:
			add("budget:time", m.wall.Seconds(), cc.budget.Seconds())
		case ok && cs.ratioOver(true, m, int64(fastest)):
			add("ratio:time", m.wall.Seconds(), max(cc.floor.Seconds(), cc.ratio*max(fastest, time.Millisecond).Seconds()))
		case m.wall > cc.charge && m.wall > time.Duration(float64(cc.rate)*w):
			add("charge:time", m.wall.Seconds(), max(cc.charge.Seconds(), cc.rate.Seconds()*w))
		}
		if m.killed == "output" {
			add("budget:output", float64(impl.MaxOutput), float64(impl.MaxOutput))
		}
		switch {
		case m.rss > cc.budgetMem:
			add("budget:memory", float64(m.rss), float64(cc.budgetMem))
		case ok && cs.ratioOver(false, m, smallest):
			add("ratio:memory", float64(m.rss), max(float64(cc.floorMem), cc.ratio*float64(max(smallest, mb))))
		case m.rss > cc.floorMem && float64(m.rss) > float64(cc.memRate)*w:
			add("charge:memory", float64(m.rss), max(float64(cc.floorMem), float64(cc.memRate)*w))
		}
	}
	return out
}

// reference gives the least time and the least memory among the runs other
// than k that completed. A run a guard stopped has only a lower bound of its
// numbers, and a run that crashed may have stopped early: neither is a
// reference. With none, ok is false and the ratio rule is undecided.
func reference(ms []meas, k int) (fastest time.Duration, smallest int64, ok bool) {
	fastest, smallest = time.Duration(1<<62), int64(1<<62)
	for j, m := range ms {
		if j == k || m.r.fail != "" {
			continue
		}
		fastest, smallest, ok = min(fastest, m.wall), min(smallest, m.rss), true
	}
	return fastest, smallest, ok
}

// workOf is the work a run is charged for: work, from the steps and units
// its line reports. A run with no line, one a guard stopped, did an unknown
// amount, so it is charged the most it could have done, workMax.
func workOf(c *gen.Case, m meas) float64 {
	if m.r.line == nil {
		return workMax(c)
	}
	return work(c, m)
}

// ratioOver says whether run m is over the ratio rule of time (isTime) or
// memory, against least, the reference: past the floor and past ratio times
// least.
func (cs *costState) ratioOver(isTime bool, m meas, least int64) bool {
	cc := cs.cc
	if isTime {
		return m.wall > cc.floor && float64(m.wall) > cc.ratio*float64(max(time.Duration(least), time.Millisecond))
	}
	return m.rss > cc.floorMem && float64(m.rss) > cc.ratio*float64(max(least, mb))
}

// over says whether measurement m of implementation v.impl on case c still
// breaks the rule of v, on the numbers it reached (see judge). For a ratio
// rule it measures the other implementations alone.
func (cs *costState) over(v violation, c *gen.Case, m meas) bool {
	cc := cs.cc
	if m.r.fail != "" && m.killed == "" {
		return false
	}
	switch v.rule {
	case "budget:time":
		return m.wall > cc.budget
	case "budget:memory":
		return m.rss > cc.budgetMem
	case "budget:output":
		return m.killed == "output"
	case "charge:time":
		return m.wall > cc.charge && m.wall > time.Duration(float64(cc.rate)*workOf(c, m))
	case "charge:memory":
		return m.rss > cc.floorMem && float64(m.rss) > float64(cc.memRate)*workOf(c, m)
	}
	least, ok := cs.least(v, c)
	return ok && cs.ratioOver(v.isTime(), m, least)
}

// least measures the implementations other than v.impl alone, and gives the
// least time or memory among the runs that completed (see reference). With
// none, ok is false.
func (cs *costState) least(v violation, c *gen.Case) (least int64, ok bool) {
	ms := make([]meas, len(cs.cfg.impls))
	for k := range cs.cfg.impls {
		if k != v.impl {
			ms[k] = cs.alone(k, c)
		}
	}
	fastest, smallest, ok := reference(ms, v.impl)
	if v.isTime() {
		return int64(fastest), ok
	}
	return smallest, ok
}

// capRSS gives a memory limit no higher than the guard of -maxrss, when
// there is one (cap > 0).
func capRSS(limit, cap int64) int64 {
	if cap > 0 {
		return min(limit, cap)
	}
	return limit
}

// guardFor gives the guard of a test of rule v on case c: the run is
// stopped as soon as it is surely over, which bounds the cost of shrinking.
// -costkill and -maxrss clamp it; a run stopped by a clamped guard is not
// over (see judge).
func (cs *costState) guardFor(v violation, c *gen.Case) impl.Guard {
	cc := cs.cc
	b := cs.base[v.impl]
	g := impl.Guard{Timeout: cc.kill}
	switch v.rule {
	case "budget:time":
		g.Timeout = min(cc.kill, b.wall+cc.budget+slack)
	case "budget:memory":
		g.MaxRSS = capRSS(b.rss+cc.budgetMem, cc.maxRSS)
	case "charge:time":
		g.Timeout = min(cc.kill, b.wall+max(cc.charge, time.Duration(float64(cc.rate)*workMax(c)))+slack)
	case "charge:memory":
		g.MaxRSS = capRSS(b.rss+max(cc.floorMem, int64(float64(cc.memRate)*workMax(c))), cc.maxRSS)
	}
	return g
}

// still says whether case c still breaks the rule of v. With no reference,
// a ratio rule is undecided, and the case is not kept.
func (cs *costState) still(v violation, c *gen.Case) bool {
	if !strings.HasPrefix(v.rule, "ratio:") {
		return cs.over(v, c, cs.aloneGuarded(v.impl, c, cs.guardFor(v, c)))
	}
	least, ok := cs.least(v, c)
	if !ok {
		return false
	}
	cc := cs.cc
	g := impl.Guard{Timeout: cc.kill}
	b := cs.base[v.impl]
	if v.isTime() {
		g.Timeout = min(cc.kill, b.wall+max(cc.floor, time.Duration(cc.ratio*float64(max(time.Duration(least), time.Millisecond))))+slack)
	} else {
		g.MaxRSS = capRSS(b.rss+max(cc.floorMem, int64(cc.ratio*float64(max(least, mb)))), cc.maxRSS)
	}
	m := cs.aloneGuarded(v.impl, c, g)
	if m.r.fail != "" && m.killed == "" {
		return false
	}
	return cs.ratioOver(v.isTime(), m, least)
}

// confirm measures again, twice and alone, an implementation whose number
// is within twice its limit, keeps the least of the three, and judges
// again. A number noise can explain does not make a finding.
func (cs *costState) confirm(c *gen.Case, ms []meas, vs []violation) ([]meas, []violation) {
	again := map[int]bool{}
	for _, v := range vs {
		if v.value < 2*v.limit {
			again[v.impl] = true
		}
	}
	if len(again) == 0 {
		return ms, vs
	}
	ms = append([]meas(nil), ms...)
	for k := range again {
		best := ms[k]
		for range 2 {
			m := cs.alone(k, c)
			switch {
			case m.r.fail != "" && m.killed == "":
				// A crash is an outcome; the numbers stand as they were.
			case best.killed != "" && m.killed == "":
				best = m
			case best.killed == "" && m.killed == "":
				best.wall, best.rss = min(best.wall, m.wall), min(best.rss, m.rss)
			}
		}
		ms[k] = best
	}
	return ms, cs.judge(c, ms)
}

func shapeOf(c *gen.Case) string {
	if c.Shape != nil {
		return c.Shape.String()
	}
	return string(c.Mode) + " " + oneLine(c.Text(), 50)
}

// clip cuts a shape to n characters for a line of the summary.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

func shapeKey(c *gen.Case) string {
	if c.Shape != nil {
		return c.Shape.Key()
	}
	return string(c.Mode)
}

// costFuzz runs the cost mode.
func costFuzz(cfg *config, cc *costConfig) int {
	cs := &costState{cfg: cfg, cc: cc, nAlone: make([]int, len(cfg.impls)), top: make([][]topCase, len(cfg.impls)), shrunk: map[string][]string{}}
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	if cc.logPath != "" {
		f, err := os.Create(cc.logPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fuzz:", err)
			return 2
		}
		cs.log = f
		defer func() {
			if cs.log != nil {
				cs.log.Close()
			}
		}()
	}
	if err := cs.measureBase(); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	fmt.Print("baseline (a trivial case, the median of five):")
	for k, im := range cfg.impls {
		fmt.Printf(" %s %dms %dMB;", im.Name, cs.base[k].wall.Milliseconds(), cs.base[k].rss/mb)
	}
	fmt.Printf("\nbudget %v and %dMB net of the baseline; ratio %.0fx above %v and %dMB; charge above %v at %v and %dB a unit of work\n",
		cc.budget, cc.budgetMem/mb, cc.ratio, cc.floor, cc.floorMem/mb, cc.charge, cc.rate, cc.memRate)
	groups := map[string]int{}
	var order []string
	modes := map[gen.Mode]int{}
	findings, total := 0, 0
	start := time.Now()
	stop := func() bool { return cfg.until > 0 && time.Since(start) > cfg.until }
	for round := range cfg.rounds {
		if stop() {
			break
		}
		cases := generateRound(cfg, round)
		for lo := 0; lo < len(cases) && !stop(); lo += cc.batch {
			chunk := cases[lo:min(lo+cc.batch, len(cases))]
			ms := cs.screenAll(chunk)
			for i, c := range chunk {
				total++
				modes[c.Mode]++
				row := make([]meas, len(cfg.impls))
				for k := range cfg.impls {
					row[k] = ms[k][i]
				}
				index := lo + i
				if cfg.onlyRound >= 0 {
					index = cfg.onlyIndex
				}
				findings += cs.oneCase(round, index, c, row, groups, &order)
			}
		}
		if cfg.verbose {
			fmt.Printf("round %d: %d cases, %d findings so far, %v\n", round, total, findings, time.Since(start).Round(time.Second))
		}
	}
	fmt.Printf("cases:")
	for _, m := range []gen.Mode{gen.Scaled, gen.Typed, gen.Loose, gen.Mangled} {
		if modes[m] > 0 {
			fmt.Printf(" %s %d;", m, modes[m])
		}
	}
	fmt.Printf(" in %v", time.Since(start).Round(time.Second))
	if stop() {
		fmt.Printf(", stopped by -for %v", cfg.until)
	}
	fmt.Println()
	for k, im := range cfg.impls {
		fmt.Printf("%s: %d measured alone; the costliest, net:\n", im.Name, cs.nAlone[k])
		for _, t := range cs.top[k] {
			fmt.Printf("  %7.2fs %6dMB  %s  %s\n", t.wall.Seconds(), t.rss/mb, t.name, clip(t.shape, 90))
		}
	}
	if len(order) > 0 {
		fmt.Println("distinct findings:")
		for _, k := range order {
			fmt.Printf("  %5d  %s\n", groups[k], k)
		}
	}
	if len(cs.shrunkOrder) > 0 {
		fmt.Println("findings written, by the shape left after shrinking:")
		for _, k := range cs.shrunkOrder {
			fmt.Printf("  %5d  %s  (%s)\n", len(cs.shrunk[k]), k, strings.Join(cs.shrunk[k], ", "))
		}
	}
	fmt.Printf("%d cases, %d findings, %d distinct\n", total, findings, len(order))
	if err := cs.closeLog(); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz: -costlog:", err)
		return 2
	}
	if findings > 0 {
		return 1
	}
	return 0
}

// closeLog closes the per-case log, and gives the first error of a write or
// of the close.
func (cs *costState) closeLog() error {
	if cs.log == nil {
		return nil
	}
	err := cs.log.Close()
	cs.log = nil
	if cs.logErr != nil {
		return cs.logErr
	}
	return err
}

// oneCase judges one case, and shrinks and writes its findings. It gives
// the count of findings.
func (cs *costState) oneCase(round, index int, c *gen.Case, row []meas, groups map[string]int, order *[]string) int {
	cfg := cs.cfg
	// An implementation over the screen was measured alone; measure the
	// others alone too, so the ratio rule compares numbers of one case.
	heavy := false
	for _, m := range row {
		if m.alone && (m.wall > cs.screenTime() || m.rss > cs.screenMem() || m.killed != "") {
			heavy = true
		}
	}
	if heavy {
		for k := range row {
			if !row[k].alone {
				row[k] = cs.alone(k, c)
			}
		}
	}
	vs := cs.judge(c, row)
	if len(vs) > 0 {
		row, vs = cs.confirm(c, row, vs)
	}
	cs.logCase(c, row, vs)
	found := 0
	// Outcomes are compared among the implementations the guard did not
	// stop.
	var names []string
	var rs []res
	var ks []int
	for k, m := range row {
		if m.killed == "" {
			names = append(names, cfg.impls[k].Name)
			rs = append(rs, m.r)
			ks = append(ks, k)
		}
	}
	if sig := signatureOf(names, rs); sig != "" && len(rs) > 1 {
		skip := false
		if n := missing(cfg, c, rs); cfg.lacks && n != "" {
			skip = true
		}
		if !skip {
			key := "outcome | " + shapeKey(c) + " | " + sig
			found++
			groups[key]++
			if groups[key] == 1 {
				*order = append(*order, key)
			}
			if groups[key] <= cfg.maxPerKind {
				cs.writeOutcome(round, index, c, sig, ks)
			}
		}
	}
	if len(vs) == 0 {
		return found
	}
	// One finding a case, named by its worst violation; the others are
	// listed in the file.
	worst := vs[0]
	for _, v := range vs[1:] {
		if v.value/v.limit > worst.value/worst.limit {
			worst = v
		}
	}
	var who []string
	for _, v := range vs {
		if v.rule == worst.rule {
			who = append(who, cfg.impls[v.impl].Name)
		}
	}
	key := worst.rule + " " + strings.Join(who, ",") + " | " + shapeKey(c)
	found++
	groups[key]++
	if groups[key] == 1 {
		*order = append(*order, key)
	}
	if groups[key] > cfg.maxPerKind {
		return found
	}
	small := c
	if cfg.shrink {
		small = cs.shrinkCost(worst, c)
	}
	final := make([]meas, len(cfg.impls))
	for k := range cfg.impls {
		final[k] = cs.alone(k, small)
	}
	fvs := cs.judge(small, final)
	final, fvs = cs.confirm(small, final, fvs)
	path := filepath.Join(cfg.out, fmt.Sprintf("cost-%d-%d-%d.json", cfg.seed, round, index))
	cs.writeCost(path, round, index, worst, c, row, vs, small, final, fvs)
	fmt.Printf("finding %s: %s: %s\n", path, cs.describe(worst), clip(shapeOf(small), 100))
	sk := worst.rule + " " + strings.Join(who, ",") + " | " + shapeKey(small)
	if cs.shrunk[sk] == nil {
		cs.shrunkOrder = append(cs.shrunkOrder, sk)
	}
	cs.shrunk[sk] = append(cs.shrunk[sk], filepath.Base(path))
	return found
}

// shrinkCost makes a case smaller while it breaks the rule of v: by its
// sizes when it has a shape, and then by its text or tree when that is
// small.
func (cs *costState) shrinkCost(v violation, c *gen.Case) *gen.Case {
	// A measured cost is noisy near its limit: each size is kept a fourth
	// above the least size that was over once.
	small := shrink.Sizes(c, func(k *gen.Case) bool { return cs.still(v, k) }, 24, 0.25)
	if utf8.RuneCountInString(small.Text()) > 4096 {
		return small
	}
	return shrink.Shrink(small, "over", func(cands []*gen.Case) []string {
		for j, k := range cands {
			k.Name = fmt.Sprintf("s%d", j)
		}
		ms := cs.screen(v.impl, cands)
		out := make([]string, len(cands))
		for j := range cands {
			if ms[j].alone && cs.over(v, cands[j], ms[j]) {
				out[j] = "over"
			}
		}
		return out
	}, shrink.Options{Rounds: 30, Batch: 100})
}

// signatureOf is signature with the names of the implementations given.
func signatureOf(names []string, rs []res) string {
	var parts []string
	any := false
	for i := range rs {
		for j := i + 1; j < len(rs); j++ {
			d := ""
			switch {
			case rs[i].fail != "" || rs[j].fail != "":
				if rs[i].fail != "" {
					d = "fail:" + failKind(rs[i].fail)
				}
				if rs[j].fail != "" {
					d += "/fail:" + failKind(rs[j].fail)
				}
			default:
				d = outcome.Diff(rs[i].line, rs[j].line)
			}
			if d != "" {
				any = true
			}
			parts = append(parts, names[i]+"-"+names[j]+"="+d)
		}
	}
	if !any {
		return ""
	}
	return strings.Join(parts, " ")
}

// writeOutcome shrinks a case whose outcomes differ, by its sizes and then
// as the differential mode does, and writes it. sig was signed over the
// implementations of index ks, those no cost guard stopped; the shrinking
// signs each candidate over the same ones, and runs only them. The case left
// is then run once in every implementation, under the guards of the
// differential mode (-timeout and -maxrss), so that the file holds a line
// of each; the difference written is still the one over ks.
func (cs *costState) writeOutcome(round, index int, c *gen.Case, sig string, ks []int) {
	cfg := cs.cfg
	small := c
	if cfg.shrink {
		small = shrinkDiff(cfg, c, sig, ks)
	}
	final := runAll(cfg, []*gen.Case{small})
	row := make([]res, len(cfg.impls))
	for k := range cfg.impls {
		row[k] = final[k][0]
	}
	var compared []string
	if len(ks) < len(cfg.impls) {
		for _, k := range ks {
			compared = append(compared, cfg.impls[k].Name)
		}
	}
	path := filepath.Join(cfg.out, fmt.Sprintf("cost-%d-%d-%d-outcome.json", cfg.seed, round, index))
	writeFinding(cfg, path, round, index, c, small, row, sig, compared)
	fmt.Printf("finding %s: outcomes differ: %s: %s\n", path, clip(shapeOf(small), 80), sig)
}

// numbers writes the measurements of one case as a JSON object, by
// implementation.
func (cs *costState) numbers(ms []meas) []byte {
	var b bytes.Buffer
	b.WriteString("{")
	for k, m := range ms {
		if k > 0 {
			b.WriteString(", ")
		}
		o := map[string]any{"ms": m.wall.Milliseconds(), "mb": m.rss / mb, "alone": m.alone}
		if m.killed != "" {
			o["killed"] = m.killed
		}
		if m.r.line != nil {
			o["outcome"] = m.r.line.Kind()
			if m.r.line.Steps != nil {
				o["steps"] = m.r.line.Steps
			}
			if m.r.line.Units != nil {
				o["units"] = m.r.line.Units
			}
		} else if m.r.fail != "" {
			o["outcome"] = "fail: " + m.r.fail
		}
		j, _ := json.Marshal(o)
		fmt.Fprintf(&b, "%q: %s", cs.cfg.impls[k].Name, j)
	}
	b.WriteString("}")
	return b.Bytes()
}

func (cs *costState) writeCost(path string, round, index int, worst violation, orig *gen.Case, row []meas, vs []violation, small *gen.Case, final []meas, fvs []violation) {
	cfg := cs.cfg
	var b bytes.Buffer
	b.WriteString("{\n")
	fmt.Fprintf(&b, "  \"seed\": %d,\n  \"round\": %d,\n  \"index\": %d,\n  \"mode\": %q,\n", cfg.seed, round, index, orig.Mode)
	j, _ := json.Marshal(cs.describe(worst))
	fmt.Fprintf(&b, "  \"finding\": %s,\n", j)
	var rules []string
	for _, v := range fvs {
		rules = append(rules, cs.describe(v))
	}
	j, _ = json.Marshal(rules)
	fmt.Fprintf(&b, "  \"rules\": %s,\n", j)
	confirmed := false
	for _, v := range fvs {
		if v.rule == worst.rule && v.impl == worst.impl {
			confirmed = true
		}
	}
	j, _ = json.Marshal(confirmed)
	fmt.Fprintf(&b, "  \"confirmed\": %s,\n", j)
	j, _ = json.Marshal(shapeOf(small))
	fmt.Fprintf(&b, "  \"shape\": %s,\n", j)
	fmt.Fprintf(&b, "  \"source_size\": %d,\n", utf8.RuneCountInString(small.Text()))
	fmt.Fprintf(&b, "  \"cost\": %s,\n", cs.numbers(final))
	j, _ = json.Marshal(shapeOf(orig))
	fmt.Fprintf(&b, "  \"original_shape\": %s,\n", j)
	fmt.Fprintf(&b, "  \"original_source_size\": %d,\n", utf8.RuneCountInString(orig.Text()))
	var orules []string
	for _, v := range vs {
		orules = append(orules, cs.describe(v))
	}
	j, _ = json.Marshal(orules)
	fmt.Fprintf(&b, "  \"original_rules\": %s,\n", j)
	fmt.Fprintf(&b, "  \"original_cost\": %s,\n", cs.numbers(row))
	b.WriteString("  \"baseline\": {")
	for k, im := range cfg.impls {
		if k > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%q: {\"ms\": %d, \"mb\": %d}", im.Name, cs.base[k].wall.Milliseconds(), cs.base[k].rss/mb)
	}
	b.WriteString("},\n")
	b.WriteString("  \"lines\": {\n")
	for k, m := range final {
		raw := ""
		if m.r.line != nil {
			raw = outcome.Cut(m.r.line.Raw, 2000)
		} else {
			jj, _ := json.Marshal(map[string]string{"failure": m.r.fail})
			raw = string(jj)
		}
		sep := ","
		if k == len(final)-1 {
			sep = ""
		}
		fmt.Fprintf(&b, "    %q: %s%s\n", cfg.impls[k].Name, raw, sep)
	}
	b.WriteString("  },\n")
	fmt.Fprintf(&b, "  \"case\": %s,\n", small.JSON())
	// The case as generated, so -replay runs it when the shrunk case was
	// not confirmed.
	fmt.Fprintf(&b, "  \"original\": %s\n}\n", orig.JSON())
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
	}
}

// logCase writes one line of the per-case log. The first error of a write
// is kept, and costFuzz reports it.
func (cs *costState) logCase(c *gen.Case, row []meas, vs []violation) {
	if cs.log == nil || cs.logErr != nil {
		return
	}
	var rules []string
	for _, v := range vs {
		rules = append(rules, cs.describe(v))
	}
	rj, _ := json.Marshal(rules)
	sj, _ := json.Marshal(shapeOf(c))
	if _, err := fmt.Fprintf(cs.log, "{\"name\": %q, \"mode\": %q, \"shape\": %s, \"source_size\": %d, \"cost\": %s, \"rules\": %s}\n",
		c.Name, c.Mode, sj, utf8.RuneCountInString(c.Text()), cs.numbers(row), rj); err != nil {
		cs.logErr = err
	}
}
