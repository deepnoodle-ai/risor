// Command fuzz is the differential fuzzer of Risor v3. It generates case
// files, runs each in every implementation through its outcome command
// (suite/README.md), and reports every difference. See ../../README.md.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/deepnoodle-ai/risor/fuzz/internal/gen"
	"github.com/deepnoodle-ai/risor/fuzz/internal/impl"
	"github.com/deepnoodle-ai/risor/fuzz/internal/outcome"
	"github.com/deepnoodle-ai/risor/fuzz/internal/shrink"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ";") }
func (m *multiFlag) Set(s string) error { *m = append(*m, s); return nil }

type config struct {
	seed       uint64
	cases      int
	rounds     int
	impls      []*impl.Impl
	timeout    time.Duration
	out        string
	shrink     bool
	maxPerKind int
	opts       gen.Options
	lib        *gen.Library
	libNames   map[string]bool
	tmp        string
	verbose    bool
	useKnown   bool
	lacks      bool // the probe found an entry that an implementation lacks
	onlyRound  int
	onlyIndex  int
	until      time.Duration // stop starting rounds after this long; 0 for no limit
}

func main() {
	// Scaled cases and their outcome lines are large; a soft limit keeps
	// the fuzzer's own heap from doubling past what it holds (GOMEMLIMIT
	// in the environment overrides it).
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(512 << 20)
	}
	os.Exit(run())
}

func run() int {
	var (
		seed       = flag.Uint64("seed", 1, "the seed; the same seed gives the same cases")
		cases      = flag.Int("cases", 100, "cases in each round (one case file a round)")
		rounds     = flag.Int("rounds", 10, "rounds")
		implList   = flag.String("impls", "go,ts,rust", "implementations to run, by name")
		typed      = flag.Int("typed", 5, "weight of the typed mode")
		loose      = flag.Int("loose", 3, "weight of the loose mode")
		mangled    = flag.Int("mangled", 2, "weight of the mangled mode")
		limitShare = flag.Int("limits", 25, "percent of cases with a small limit; -1 for none")
		noCheck    = flag.Int("nocheck", 20, "percent of cases with \"check\": false")
		flatShare  = flag.Int("flat", 2, "percent of cases whose result is wrapped in a long flat chain; -1 for none")
		timeout    = flag.Duration("timeout", 60*time.Second, "timeout of one command on one file")
		out        = flag.String("out", "findings", "directory for findings")
		root       = flag.String("root", "", "repository root (found from the working directory)")
		emit       = flag.String("emit", "", "write the case files to this directory and run nothing")
		replay     = flag.String("replay", "", "run one finding, or one case file, and print each line")
		noShrink   = flag.Bool("noshrink", false, "do not shrink findings")
		noProbe    = flag.Bool("noprobe", false, "do not probe which library entries each implementation has")
		maxPerKind = flag.Int("max", 3, "findings written for each distinct difference")
		exclude    = flag.String("exclude", "", "library entries not to call, by name, comma separated")
		useKnown   = flag.Bool("known", true, "count the known differences apart (see known.go)")
		noF3       = flag.Bool("nof3", false, "leave out the string forms of package F3")
		noF4       = flag.Bool("nof4", false, "leave out the forms of packages F4 and F5")
		noF6       = flag.Bool("nof6", false, "leave out the opt-in groups of package F6")
		noF7       = flag.Bool("nof7", false, "leave out the projection and the methods of package F7")
		noF17      = flag.Bool("nof17", false, "leave out the guards and the calls of walk of package F17")
		noF16      = flag.Bool("nof16", false, "leave out the type lines and annotations of package F16")
		noE1       = flag.Bool("noe1", false, "leave out the typed recursive lambdas of package F17, step E1")
		noE2       = flag.Bool("noe2", false, "leave out the recursive type lines of package F17, step E2")
		noE3       = flag.Bool("noe3", false, "leave out the function parameters of package F17, step E3")
		noD2       = flag.Bool("nod2", false, "leave out the export const entry points and Call stage of package F16, slice D2")
		soundMode  = flag.Bool("sound", false, "the soundness mode: test the promise of 05-types.md 18.4 (-cases is programs a round)")
		scaled     = flag.Int("scaled", -1, "percent of cases made by the generator of scaled shapes; -1 means 100 in the cost mode and 0 otherwise")
		familyList = flag.String("families", "", "families of scaled shapes to draw from, comma separated; empty for all")
		only       = flag.String("case", "", "R:I: make and run only case I of round R (with -seed and the mode weights)")
		verbose    = flag.Bool("v", false, "print each round, and the outcomes by code")
		noBuild    = flag.Bool("nobuild", false, "do not build; run the programs built before")
		until      = flag.Duration("for", 0, "start no round after this long; 0 for no limit")
		maxRSS     = flag.Int64("maxrss", 2048, "memory guard of every run of an outcome command, in MB; 0 for none")
		costMode   = flag.Bool("cost", false, "the cost mode: measure time and memory, one case in one process")
		budget     = flag.Duration("budget", time.Second, "cost mode: the time budget of one case, net of the trivial case")
		budgetMem  = flag.Int64("budgetmem", 300, "cost mode: the memory budget of one case in MB, net of the trivial case")
		ratio      = flag.Float64("ratio", 20, "cost mode: an implementation this many times costlier than the cheapest is a finding")
		floor      = flag.Duration("floor", 500*time.Millisecond, "cost mode: the least time the ratio and charge rules look at")
		floorMem   = flag.Int64("floormem", 200, "cost mode: the least memory in MB the ratio and charge rules look at")
		rate       = flag.Duration("rate", defaultRate, "cost mode: the time allowed for each unit of work (code point, host byte, step, unit)")
		memRate    = flag.Int64("memrate", defaultMemRate, "cost mode: the memory in bytes allowed for each unit of work")
		costKill   = flag.Duration("costkill", 5*time.Second, "cost mode: the time guard of one case alone")
		costBatch  = flag.Int("costbatch", 50, "cost mode: cases in one batch of the screen; 1 runs every case alone")
		costLog    = flag.String("costlog", "", "cost mode: write each case's numbers to this file, one JSON line a case")
		cmds       multiFlag
		builds     multiFlag
	)
	flag.Var(&cmds, "cmd", "name=command: the outcome command of an implementation, run in its directory (repeatable)")
	flag.Var(&builds, "build", "name=command: a build command run once first; empty for none (repeatable)")
	flag.Parse()

	libPath, err := gen.FindLibrary(".")
	if *root != "" {
		libPath = filepath.Join(*root, "suite", "library.json")
	}
	if err != nil && *root == "" {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	repo := filepath.Dir(filepath.Dir(libPath))
	lib, err := gen.LoadLibrary(libPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	cfg := &config{
		seed: *seed, cases: *cases, rounds: *rounds, timeout: *timeout,
		out: *out, shrink: !*noShrink, maxPerKind: *maxPerKind, lib: lib,
		verbose: *verbose, libNames: map[string]bool{}, useKnown: *useKnown,
		opts: gen.Options{Typed: *typed, Loose: *loose, Mangled: *mangled, LimitShare: *limitShare, NoCheckShare: *noCheck, FlatShare: *flatShare, NoF3: *noF3, NoF4: *noF4, NoF6: *noF6, NoF7: *noF7, NoF17: *noF17, NoF16: *noF16, NoE1: *noE1, NoE2: *noE2, NoE3: *noE3, NoD2: *noD2, Exclude: map[string]bool{}},
	}
	for _, e := range lib.Entries {
		cfg.libNames[e.Name] = true
	}
	cfg.onlyRound = -1
	if *only != "" {
		if _, err := fmt.Sscanf(*only, "%d:%d", &cfg.onlyRound, &cfg.onlyIndex); err != nil {
			fmt.Fprintln(os.Stderr, "fuzz: -case wants R:I")
			return 2
		}
		cfg.rounds = cfg.onlyRound + 1
	}
	cfg.until = *until
	if cfg.opts.ScaledShare = *scaled; *scaled < 0 {
		cfg.opts.ScaledShare = 0
		if *costMode {
			cfg.opts.ScaledShare = 100
		}
	}
	for _, n := range strings.Split(*familyList, ",") {
		if n = strings.TrimSpace(n); n != "" {
			cfg.opts.Families = append(cfg.opts.Families, n)
		}
	}
	if _, err := gen.Families(cfg.opts.Families); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz: -families:", err)
		return 2
	}
	for _, n := range strings.Split(*exclude, ",") {
		if n = strings.TrimSpace(n); n != "" {
			cfg.opts.Exclude[n] = true
		}
	}
	if code := checkScaled(cfg); code != 0 {
		return code
	}

	if *emit != "" {
		return emitFiles(cfg, *emit)
	}

	cfg.tmp, err = os.MkdirTemp("", "risor-fuzz-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	defer os.RemoveAll(cfg.tmp)
	defs := impl.Defaults(repo, cfg.tmp)
	for _, c := range cmds {
		name, cmd, _ := strings.Cut(c, "=")
		if defs[name] == nil {
			defs[name] = &impl.Impl{Name: name, Dir: repo}
		}
		defs[name].Cmd = strings.Fields(cmd)
	}
	for _, b := range builds {
		name, cmd, _ := strings.Cut(b, "=")
		if defs[name] != nil {
			defs[name].Build = strings.Fields(cmd)
		}
	}
	for _, n := range strings.Split(*implList, ",") {
		n = strings.TrimSpace(n)
		if defs[n] == nil {
			fmt.Fprintf(os.Stderr, "fuzz: no implementation %q\n", n)
			return 2
		}
		defs[n].MaxRSS = *maxRSS * mb
		cfg.impls = append(cfg.impls, defs[n])
	}
	for _, im := range cfg.impls {
		if !needsBuild(im, *noBuild, *costMode, cfg.tmp) {
			continue
		}
		if err := im.Prepare(10 * time.Minute); err != nil {
			if _, serr := os.Stat(im.Cmd[0]); serr == nil && filepath.IsAbs(im.Cmd[0]) {
				fmt.Fprintf(os.Stderr, "fuzz: %s did not build; running the program built before\n", im.Name)
				continue
			}
			fmt.Fprintln(os.Stderr, "fuzz:", err)
			return 2
		}
	}
	if *costMode {
		for _, im := range cfg.impls {
			if l := launcher(im.Cmd); l != "" {
				fmt.Fprintf(os.Stderr, "fuzz: -cost measures the outcome process itself, and %s runs it through %s, whose child the guards do not see: give a built program with -cmd %s=PATH\n", im.Name, l, im.Name)
				return 2
			}
		}
	}
	if *replay != "" {
		return replayFile(cfg, *replay)
	}
	if !*noProbe {
		probe(cfg, libPath)
		// The probe may leave out an entry a family needs.
		if code := checkScaled(cfg); code != 0 {
			return code
		}
	}
	if *soundMode {
		return soundness(cfg)
	}
	if *costMode {
		return costFuzz(cfg, &costConfig{
			budget: *budget, budgetMem: *budgetMem * mb, ratio: *ratio, floor: *floor,
			floorMem: *floorMem * mb, charge: *floor, rate: *rate, memRate: *memRate,
			kill: *costKill, maxRSS: *maxRSS * mb, batch: max(*costBatch, 1), logPath: *costLog,
		})
	}
	return fuzz(cfg)
}

func emitFiles(cfg *config, dir string) int {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	for r := range cfg.rounds {
		cases := generateRound(cfg, r)
		path := filepath.Join(dir, fmt.Sprintf("%d-%d.json", cfg.seed, r))
		if err := os.WriteFile(path, gen.File(cases), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, "fuzz:", err)
			return 2
		}
	}
	return 0
}

func generateRound(cfg *config, round int) []*gen.Case {
	if cfg.onlyRound >= 0 {
		if round != cfg.onlyRound {
			return nil
		}
		return []*gen.Case{gen.Generate(cfg.lib, cfg.opts, cfg.seed, round, cfg.onlyIndex)}
	}
	out := make([]*gen.Case, cfg.cases)
	for i := range out {
		out[i] = gen.Generate(cfg.lib, cfg.opts, cfg.seed, round, i)
	}
	return out
}

// res is what one implementation gave for one case: a line, or a failure.
type res struct {
	line *outcome.Line
	fail string
}

// runImpl runs one implementation on a set of cases. When the command
// fails as a whole, it splits the set in two and runs each half, down to
// the one case that fails.
func runImpl(cfg *config, im *impl.Impl, cases []*gen.Case) []res {
	out := make([]res, len(cases))
	path := filepath.Join(cfg.tmp, fmt.Sprintf("%s-%d.json", im.Name, time.Now().UnixNano()))
	if err := os.WriteFile(path, gen.File(cases), 0o644); err != nil {
		panic(err)
	}
	defer os.Remove(path)
	r, err := im.Run(path, cfg.timeout)
	if err != nil {
		for i := range out {
			out[i].fail = err.Error()
		}
		return out
	}
	lines, perr := outcome.ParseAll(r.Stdout)
	if r.Failed() || perr != nil {
		if len(cases) == 1 {
			switch {
			case r.Failed():
				out[0].fail = r.Describe()
			default:
				out[0].fail = "bad line: " + perr.Error()
			}
			return out
		}
		h := len(cases) / 2
		return append(runImpl(cfg, im, cases[:h]), runImpl(cfg, im, cases[h:])...)
	}
	byName := map[string]*outcome.Line{}
	for _, l := range lines {
		byName[l.Name] = l
	}
	for i, c := range cases {
		if l := byName[c.Name]; l != nil {
			out[i].line = l
		} else {
			out[i].fail = "missing line"
		}
	}
	return out
}

func runAll(cfg *config, cases []*gen.Case) [][]res {
	return runSome(cfg, allImpls(cfg), cases)
}

// allImpls gives the index of every implementation.
func allImpls(cfg *config) []int {
	ks := make([]int, len(cfg.impls))
	for k := range ks {
		ks[k] = k
	}
	return ks
}

// runSome is runAll for the implementations whose index ks gives, in the
// order of ks.
func runSome(cfg *config, ks []int, cases []*gen.Case) [][]res {
	out := make([][]res, len(ks))
	done := make(chan int)
	for i, k := range ks {
		go func() {
			out[i] = runImpl(cfg, cfg.impls[k], cases)
			done <- i
		}()
	}
	for range ks {
		<-done
	}
	return out
}

// signature names a difference: for each pair of implementations, the
// first field where their lines differ. It is "" when all agree.
func signature(cfg *config, rs []res) string {
	names := make([]string, len(cfg.impls))
	for i, im := range cfg.impls {
		names[i] = im.Name
	}
	return signatureOf(names, rs)
}

func failKind(f string) string {
	switch {
	case f == "timeout", f == "missing line", f == "memory", f == "output":
		return f
	case strings.HasPrefix(f, "bad line"):
		return "bad-line"
	}
	return "status"
}

// kindKey names a difference for grouping. When every implementation
// failed the check, the key names, for each implementation, the codes of
// the diagnostics that no other implementation gave: that is closer to a
// cause than the counts. Otherwise it names what each implementation gave.
func kindKey(cfg *config, rs []res, sig string) string {
	allCheck := true
	for _, r := range rs {
		if r.line == nil || r.line.Phase != "check" {
			allCheck = false
		}
	}
	if allCheck {
		var parts []string
		for i, r := range rs {
			var codes []string
			seen := map[string]bool{}
			for _, d := range r.line.Diags {
				alone := true
				for j, o := range rs {
					if j == i {
						continue
					}
					for _, e := range o.line.Diags {
						if outcome.Equal(d["code"], e["code"]) && outcome.Equal(d["span"], e["span"]) {
							alone = false
						}
					}
				}
				c, _ := d["code"].(string)
				if alone && !seen[c] {
					seen[c] = true
					codes = append(codes, c)
				}
			}
			if len(codes) > 0 {
				sort.Strings(codes)
				parts = append(parts, cfg.impls[i].Name+" alone: "+strings.Join(codes, ","))
			}
		}
		if len(parts) > 0 {
			return "check | " + strings.Join(parts, "; ")
		}
	}
	var parts []string
	for i, r := range rs {
		k := "fail:" + failKind(r.fail)
		if r.fail == "" {
			k = r.line.Kind()
		}
		parts = append(parts, cfg.impls[i].Name+"="+k)
	}
	return strings.Join(parts, " ") + " | " + sig
}

// missing says whether a difference comes from a library entry that one
// implementation does not have yet.
func missing(cfg *config, c *gen.Case, rs []res) string {
	for _, r := range rs {
		if r.line != nil {
			if n := r.line.MissingEntry(c.Text(), cfg.libNames); n != "" {
				return n
			}
		}
	}
	return ""
}

type stats map[gen.Mode]map[string]map[string]int

func (s stats) add(m gen.Mode, im, kind string) {
	if s[m] == nil {
		s[m] = map[string]map[string]int{}
	}
	if s[m][im] == nil {
		s[m][im] = map[string]int{}
	}
	s[m][im][kind]++
}

func fuzz(cfg *config) int {
	st := stats{}
	groups := map[string]int{}
	var order []string
	missingCount := map[string]int{}
	codes := map[string]int{}
	knownCount := map[string]int{}
	findings := 0
	total := 0
	if err := os.MkdirAll(cfg.out, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	start := time.Now()
	for round := range cfg.rounds {
		if cfg.until > 0 && time.Since(start) > cfg.until {
			fmt.Printf("stopped after %v, before round %d\n", cfg.until.Round(time.Second), round)
			break
		}
		cases := generateRound(cfg, round)
		if len(cases) == 0 {
			continue
		}
		results := runAll(cfg, cases)
		for i, c := range cases {
			total++
			rs := make([]res, len(cfg.impls))
			for k := range cfg.impls {
				rs[k] = results[k][i]
				kind := "fail"
				if rs[k].line != nil {
					kind = rs[k].line.Phase
					if kind == "" {
						kind = "value"
					}
				}
				st.add(c.Mode, cfg.impls[k].Name, kind)
				if k == 0 && rs[k].line != nil {
					codes[string(c.Mode)+" "+rs[k].line.Kind()]++
				}
			}
			sig := signature(cfg, rs)
			if sig == "" {
				continue
			}
			if n := missing(cfg, c, rs); cfg.lacks && n != "" {
				missingCount[n]++
				continue
			}
			if cfg.useKnown {
				if k := known(cfg, c, rs); k != "" {
					knownCount[k]++
					continue
				}
			}
			key := kindKey(cfg, rs, sig)
			groups[key]++
			if groups[key] == 1 {
				order = append(order, key)
			}
			findings++
			if groups[key] > cfg.maxPerKind {
				continue
			}
			small := c
			if cfg.shrink {
				small = shrinkDiff(cfg, c, sig, allImpls(cfg))
			}
			final := runAll(cfg, []*gen.Case{small})
			row := make([]res, len(cfg.impls))
			for k := range cfg.impls {
				row[k] = final[k][0]
			}
			path := filepath.Join(cfg.out, fmt.Sprintf("%d-%d.json", cfg.seed, findings))
			writeFinding(cfg, path, round, i, c, small, row, sig, nil)
			fmt.Printf("finding %s: %s %s: %s\n", path, c.Mode, oneLine(small.Text(), 60), key)
		}
		if cfg.verbose {
			fmt.Printf("round %d: %d cases, %d findings so far\n", round, total, findings)
		}
	}
	printStats(cfg, st)
	if cfg.verbose {
		var ks []string
		for k := range codes {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		fmt.Printf("outcomes in %s:\n", cfg.impls[0].Name)
		for _, k := range ks {
			fmt.Printf("  %6d  %s\n", codes[k], k)
		}
	}
	if len(missingCount) > 0 {
		var names []string
		for n := range missingCount {
			names = append(names, n)
		}
		sort.Strings(names)
		fmt.Println("differences from a library entry one implementation lacks (not findings):")
		for _, n := range names {
			fmt.Printf("  %-12s %d\n", n, missingCount[n])
		}
	}
	if len(knownCount) > 0 {
		var ks []string
		for k := range knownCount {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		fmt.Println("known differences, by package offered (not findings):")
		for _, k := range ks {
			fmt.Printf("  %6d  %s\n", knownCount[k], k)
		}
	}
	if len(order) > 0 {
		fmt.Println("distinct differences:")
		for _, k := range order {
			fmt.Printf("  %5d  %s\n", groups[k], k)
		}
	}
	fmt.Printf("%d cases, %d findings, %d distinct\n", total, findings, len(order))
	if findings > 0 {
		return 1
	}
	return 0
}

// sigTest runs a batch of candidates in the implementations whose index ks
// gives, and gives each one's signature over those implementations.
func sigTest(cfg *config, ks []int) shrink.Test {
	names := make([]string, len(ks))
	for i, k := range ks {
		names[i] = cfg.impls[k].Name
	}
	return func(cands []*gen.Case) []string {
		for j, k := range cands {
			k.Name = fmt.Sprintf("s%d", j)
		}
		rr := runSome(cfg, ks, cands)
		out := make([]string, len(cands))
		for j := range cands {
			row := make([]res, len(ks))
			for i := range ks {
				row[i] = rr[i][j]
			}
			out[j] = signatureOf(names, row)
		}
		return out
	}
}

// shrinkDiff makes a case smaller while it shows the difference sig among
// the implementations whose index ks gives (sig was signed over them). A
// scaled case is shrunk by its sizes first, since its text may be a
// mebibyte; then a text under 4,096 code points is shrunk as a tree or text.
func shrinkDiff(cfg *config, c *gen.Case, sig string, ks []int) *gen.Case {
	test := sigTest(cfg, ks)
	small := shrink.Sizes(c, func(k *gen.Case) bool { return test([]*gen.Case{k})[0] == sig }, 40, 0)
	if utf8.RuneCountInString(small.Text()) <= 4096 {
		small = shrink.Shrink(small, sig, test, shrink.Options{})
	}
	small.Name = c.Name
	return small
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return fmt.Sprintf("%q...", string(r[:n]))
	}
	return fmt.Sprintf("%q", s)
}

func printStats(cfg *config, st stats) {
	kinds := []string{"value", "run", "check", "parse", "declare", "fail"}
	fmt.Printf("%-8s %-5s", "mode", "impl")
	for _, k := range kinds {
		fmt.Printf(" %8s", k)
	}
	fmt.Println()
	for _, m := range []gen.Mode{gen.Typed, gen.Loose, gen.Mangled} {
		for _, im := range cfg.impls {
			c := st[m][im.Name]
			n := 0
			for _, v := range c {
				n += v
			}
			if n == 0 {
				continue
			}
			fmt.Printf("%-8s %-5s", m, im.Name)
			for _, k := range kinds {
				fmt.Printf(" %7.1f%%", 100*float64(c[k])/float64(n))
			}
			fmt.Printf("  of %d\n", n)
		}
	}
}

// writeFinding writes a finding of a difference. compared, when not nil,
// names the implementations the difference was signed over, when it is not
// all of them.
func writeFinding(cfg *config, path string, round, index int, orig, small *gen.Case, rs []res, sig string, compared []string) {
	var b bytes.Buffer
	b.WriteString("{\n")
	fmt.Fprintf(&b, "  \"seed\": %d,\n  \"round\": %d,\n  \"index\": %d,\n  \"mode\": %q,\n", cfg.seed, round, index, orig.Mode)
	sj, _ := json.Marshal(sig)
	fmt.Fprintf(&b, "  \"difference\": %s,\n", sj)
	if compared != nil {
		cj, _ := json.Marshal(compared)
		fmt.Fprintf(&b, "  \"compared\": %s,\n", cj)
	}
	fmt.Fprintf(&b, "  \"case\": %s,\n", small.JSON())
	b.WriteString("  \"lines\": {\n")
	for i, r := range rs {
		raw := r.fail
		if r.line != nil {
			raw = r.line.Raw
		} else {
			j, _ := json.Marshal(map[string]string{"failure": r.fail})
			raw = string(j)
		}
		sep := ","
		if i == len(rs)-1 {
			sep = ""
		}
		fmt.Fprintf(&b, "    %q: %s%s\n", cfg.impls[i].Name, raw, sep)
	}
	b.WriteString("  },\n")
	fmt.Fprintf(&b, "  \"original\": %s\n}\n", orig.JSON())
	if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
	}
}

// checkScaled checks that the generator of scaled shapes, when it is used,
// has a family to draw from that needs nothing the switches leave out, and
// that no family named by -families needs what they leave out. It gives the
// status to exit with, or 0.
func checkScaled(cfg *config) int {
	if cfg.opts.ScaledShare <= 0 {
		return 0
	}
	if _, err := gen.ScaledPool(cfg.opts); err != nil {
		fmt.Fprintln(os.Stderr, "fuzz: scaled shapes:", err)
		return 2
	}
	return 0
}

// needsBuild says whether im is to be built before the run, and with
// -nobuild sets how the Go program runs. The Go program is built into the
// temporary directory tmp; with -nobuild it runs from source with go run,
// unless -cmd named another program. The cost mode measures the outcome
// process itself, and go run is a launcher whose child the guards do not
// see, so there the Go program is built even with -nobuild.
func needsBuild(im *impl.Impl, noBuild, cost bool, tmp string) bool {
	if !noBuild {
		return true
	}
	if im.Name != "go" || len(im.Cmd) == 0 || im.Cmd[0] != filepath.Join(tmp, "outcome-go") {
		return false
	}
	if cost {
		return true
	}
	im.Cmd = []string{"go", "run", "./cmd/outcome"}
	return false
}

// launcher names the program of a command that runs the outcome program as
// a child of its own (go run, cargo run, npx), or "".
func launcher(cmd []string) string {
	if len(cmd) == 0 {
		return ""
	}
	base := filepath.Base(cmd[0])
	switch {
	case (base == "go" || base == "cargo") && len(cmd) > 1 && cmd[1] == "run":
		return base + " run"
	case base == "npx" || base == "npm" || base == "pnpm" || base == "yarn":
		return base
	}
	return ""
}

// replayCase gives the case of a finding to replay, or nil for a case file:
// the shrunk case; or, for a finding of the cost mode whose shrunk case was
// not confirmed, the case as generated, with a note that says so.
func replayCase(data []byte) (json.RawMessage, string) {
	var probe map[string]json.RawMessage
	if json.Unmarshal(data, &probe) != nil || probe["case"] == nil {
		return nil, ""
	}
	if string(probe["confirmed"]) == "false" && probe["original"] != nil {
		return probe["original"], "the shrunk case was not confirmed: running the case as generated"
	}
	return probe["case"], ""
}

// replayFile runs a finding's case, or a whole case file, in each
// implementation and prints each line.
func replayFile(cfg *config, path string) int {
	data, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "fuzz:", err)
		return 2
	}
	file := path
	if c, note := replayCase(data); c != nil {
		if note != "" {
			fmt.Println(note)
		}
		file = filepath.Join(cfg.tmp, "replay.json")
		_ = os.WriteFile(file, append(append([]byte("["), c...), ']'), 0o644)
	}
	status := 0
	var all [][]*outcome.Line
	for _, im := range cfg.impls {
		r, err := im.Run(file, cfg.timeout)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fuzz:", err)
			return 2
		}
		fmt.Printf("== %s (%.2fs, %dMB)\n%s", im.Name, r.Wall.Seconds(), r.PeakRSS>>20, r.Stdout)
		if r.Failed() {
			fmt.Printf("(%s)\n", r.Describe())
			status = 1
		}
		lines, perr := outcome.ParseAll(r.Stdout)
		if perr != nil {
			fmt.Printf("(bad line: %v)\n", perr)
			status = 1
		}
		all = append(all, lines)
	}
	for i := 0; i < len(all); i++ {
		for j := i + 1; j < len(all); j++ {
			if len(all[i]) != len(all[j]) {
				fmt.Printf("%s and %s differ in line count (%d vs %d)\n", cfg.impls[i].Name, cfg.impls[j].Name, len(all[i]), len(all[j]))
				status = 1
			}
			n := len(all[i])
			if len(all[j]) < n {
				n = len(all[j])
			}
			for k := range n {
				if d := outcome.Diff(all[i][k], all[j][k]); d != "" {
					fmt.Printf("%s: %s and %s differ in %s\n", all[i][k].Name, cfg.impls[i].Name, cfg.impls[j].Name, d)
					status = 1
				}
			}
		}
	}
	return status
}

// probe runs the cases of library.json in each implementation and leaves
// out of generation every entry that one implementation reports it does
// not have.
func probe(cfg *config, libPath string) {
	data, err := os.ReadFile(libPath)
	if err != nil {
		return
	}
	var raw []struct {
		Name  string            `json:"name"`
		Cases []json.RawMessage `json:"cases"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	var b bytes.Buffer
	b.WriteString("[")
	var srcs []string
	var owner []string
	n := 0
	for ei, e := range raw {
		for ci, c := range e.Cases {
			var m map[string]any
			if json.Unmarshal(c, &m) != nil {
				continue
			}
			m["name"] = fmt.Sprintf("probe-%d-%d", ei, ci)
			delete(m, "skip")
			j, _ := json.Marshal(m)
			if n > 0 {
				b.WriteString(",\n")
			}
			b.Write(j)
			src, _ := m["source"].(string)
			srcs = append(srcs, src)
			owner = append(owner, e.Name)
			n++
		}
	}
	b.WriteString("]\n")
	path := filepath.Join(cfg.tmp, "probe.json")
	_ = os.WriteFile(path, b.Bytes(), 0o644)
	lacks := map[string][]string{}
	// per[i][k] is the entry case k says implementation i lacks, or "".
	per := make([][]string, len(cfg.impls))
	ran := make([]bool, len(cfg.impls))
	for i, im := range cfg.impls {
		per[i] = make([]string, len(srcs))
		r, err := im.Run(path, cfg.timeout)
		if err != nil || r.Failed() {
			fmt.Printf("probe: %s could not run the library cases; no entry left out for it\n", im.Name)
			continue
		}
		ran[i] = true
		lines, _ := outcome.ParseAll(r.Stdout)
		for k, l := range lines {
			if k < len(srcs) {
				per[i][k] = l.MissingEntry(srcs[k], cfg.libNames)
			}
		}
	}
	// A case that every implementation reports the same way is the suite's
	// own (trim on a number); a case only some report shows a lack.
	for k := range srcs {
		for i := range cfg.impls {
			name := per[i][k]
			if !ran[i] || name == "" || name != owner[k] {
				continue
			}
			agree := true
			for j := range cfg.impls {
				if ran[j] && per[j][k] != name {
					agree = false
				}
			}
			if !agree {
				cfg.lacks = true
			}
			if !agree && !cfg.opts.Exclude[name] {
				cfg.opts.Exclude[name] = true
				lacks[cfg.impls[i].Name] = append(lacks[cfg.impls[i].Name], name)
			}
		}
	}
	for _, im := range cfg.impls {
		if len(lacks[im.Name]) > 0 {
			fmt.Printf("probe: %s lacks %s; left out of generation\n", im.Name, strings.Join(lacks[im.Name], " "))
		}
	}
}
