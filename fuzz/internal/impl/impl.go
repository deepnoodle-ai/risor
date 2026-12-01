// Package impl runs the outcome command of each implementation.
package impl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// Impl is one implementation and how to run its outcome command.
type Impl struct {
	Name  string
	Dir   string   // the directory the commands run in
	Build []string // run once before the first case; may be empty
	Cmd   []string // the command; the case file's path is appended
	Env   []string // added to the environment of both commands
	// MaxRSS is the memory guard of every run of the command, in bytes: a
	// run whose resident memory passes it is killed. Zero means no guard.
	MaxRSS int64
}

// Defaults gives the three implementations of suite/README.md, under the
// repository root. Go and Rust are built once into bin, and the built
// program is run for each file.
func Defaults(root, bin string) map[string]*Impl {
	return map[string]*Impl{
		"go": {
			Name:  "go",
			Dir:   filepath.Join(root, "go"),
			Build: []string{"go", "build", "-o", filepath.Join(bin, "outcome-go"), "./cmd/outcome"},
			Cmd:   []string{filepath.Join(bin, "outcome-go")},
			Env:   []string{"GOWORK=off"},
		},
		"ts": {
			Name: "ts",
			Dir:  filepath.Join(root, "ts"),
			Cmd:  []string{"node", "scripts/outcome.ts"},
		},
		"rust": {
			Name:  "rust",
			Dir:   filepath.Join(root, "rust"),
			Build: []string{"cargo", "build", "--quiet", "--release", "--bin", "outcome"},
			Cmd:   []string{filepath.Join(root, "rust", "target", "release", "outcome")},
		},
	}
}

// Prepare runs the build command, if there is one.
func (i *Impl) Prepare(timeout time.Duration) error {
	if len(i.Build) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, i.Build[0], i.Build[1:]...)
	cmd.Dir = i.Dir
	cmd.Env = append(os.Environ(), i.Env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: build %s: %v\n%s", i.Name, strings.Join(i.Build, " "), err, out)
	}
	return nil
}

// Result is what one run of the command gave.
type Result struct {
	Stdout  []byte
	Stderr  []byte
	Status  int
	Timeout bool
	// Memory is set when the memory guard killed the run.
	Memory bool
	// Output is set when the run wrote more than MaxOutput and was killed.
	Output bool
	// Wall is the time from the start of the process to its end.
	Wall time.Duration
	// PeakRSS is the largest resident memory of the process, in bytes, from
	// its resource usage; 0 when the platform does not give it.
	PeakRSS int64
}

// Failed says whether the run is itself a finding: a crash, a timeout, a
// run past the memory guard or the output guard, or a status other than 0.
func (r *Result) Failed() bool { return r.Timeout || r.Memory || r.Output || r.Status != 0 }

// Describe says in a few words how the run failed.
func (r *Result) Describe() string {
	if r.Timeout {
		return "timeout"
	}
	if r.Memory {
		return "memory"
	}
	if r.Output {
		return "output"
	}
	msg := strings.TrimSpace(string(r.Stderr))
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	return fmt.Sprintf("status %d: %s", r.Status, msg)
}

// Guard bounds one run: its time, and its resident memory in bytes. A zero
// MaxRSS means the Impl's own guard.
type Guard struct {
	Timeout time.Duration
	MaxRSS  int64
}

// Run runs the command on one case file, within the time given and the
// Impl's memory guard.
func (i *Impl) Run(file string, timeout time.Duration) (*Result, error) {
	return i.RunGuarded(file, Guard{Timeout: timeout})
}

// MaxOutput bounds what one run may write to standard output. The most an
// outcome command writes for a value is about 64 MB (03-host.md 3.2.4 item
// 2); a run that writes more is stopped, as a run past the memory guard.
const MaxOutput = 256 << 20

// maxOutput is MaxOutput, but in a test.
var maxOutput = MaxOutput

// capped is a buffer that calls full, once, when it passes its limit, and
// keeps nothing past it.
type capped struct {
	buf   bytes.Buffer
	limit int
	over  atomic.Bool
	full  func()
}

func (c *capped) Write(p []byte) (int, error) {
	if c.buf.Len()+len(p) > c.limit {
		if !c.over.Swap(true) {
			c.full()
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// pollStart and pollEvery pace the memory guard: most runs end before the
// first poll, so they cost no poll.
const (
	pollStart = 60 * time.Millisecond
	pollEvery = 100 * time.Millisecond
)

// RunGuarded runs the command on one case file within a guard.
func (i *Impl) RunGuarded(file string, g Guard) (*Result, error) {
	maxRSS := g.MaxRSS
	if maxRSS == 0 {
		maxRSS = i.MaxRSS
	}
	ctx, cancel := context.WithTimeout(context.Background(), g.Timeout)
	defer cancel()
	args := append(append([]string(nil), i.Cmd[1:]...), file)
	cmd := exec.CommandContext(ctx, i.Cmd[0], args...)
	cmd.Dir = i.Dir
	cmd.Env = append(os.Environ(), i.Env...)
	stdout := &capped{limit: maxOutput, full: cancel}
	stderr := &capped{limit: 1 << 20, full: func() {}}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = time.Second
	dieWithParent(cmd)
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("%s: %w", i.Name, err)
	}
	var overMem atomic.Bool
	done := make(chan struct{})
	if maxRSS > 0 && canPoll {
		pid := cmd.Process.Pid
		go func() {
			t := time.NewTimer(pollStart)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-t.C:
				}
				if rss := residentMemory(pid); rss > maxRSS {
					overMem.Store(true)
					cancel()
					return
				}
				t.Reset(pollEvery)
			}
		}()
	}
	err := cmd.Wait()
	close(done)
	res := &Result{Stdout: stdout.buf.Bytes(), Stderr: stderr.buf.Bytes(), Wall: time.Since(start)}
	if cmd.ProcessState != nil {
		res.PeakRSS = peakRSS(cmd.ProcessState)
	}
	if stdout.over.Load() {
		res.Output = true
		return res, nil
	}
	if overMem.Load() || maxRSS > 0 && res.PeakRSS > maxRSS {
		res.Memory = true
		return res, nil
	}
	if ctx.Err() != nil {
		res.Timeout = true
		return res, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		res.Status = ee.ExitCode()
		if res.Status < 0 {
			res.Status = 128 // killed by a signal
		}
		return res, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", i.Name, err)
	}
	return res, nil
}
