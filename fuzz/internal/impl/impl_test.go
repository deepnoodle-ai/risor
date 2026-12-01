package impl

import (
	"os"
	"testing"
	"time"
)

// The test binary is its own child: with IMPL_HELPER set it sleeps, or
// takes memory and then sleeps, and never runs the tests.
func TestMain(m *testing.M) {
	switch os.Getenv("IMPL_HELPER") {
	case "sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)
	case "memory":
		b := make([]byte, 400<<20)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		time.Sleep(10 * time.Second)
		os.Exit(int(b[len(b)-4096]) - 1)
	case "ok":
		os.Stdout.WriteString("{}\n")
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helper(mode string) *Impl {
	return &Impl{Name: mode, Dir: ".", Cmd: []string{os.Args[0]}, Env: []string{"IMPL_HELPER=" + mode}}
}

func TestRunTimeout(t *testing.T) {
	start := time.Now()
	r, err := helper("sleep").Run("file", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Timeout || !r.Failed() || r.Describe() != "timeout" {
		t.Errorf("not a timeout: %+v", r)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("the guard took %v", time.Since(start))
	}
}

func TestRunMemoryGuard(t *testing.T) {
	if !canPoll {
		t.Skip("no way to read another process's memory here")
	}
	im := helper("memory")
	im.MaxRSS = 100 << 20
	start := time.Now()
	r, err := im.Run("file", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Memory || r.Timeout || r.Describe() != "memory" {
		t.Errorf("not stopped by the memory guard: timeout %v, memory %v, status %d", r.Timeout, r.Memory, r.Status)
	}
	if time.Since(start) > 8*time.Second {
		t.Errorf("the guard took %v", time.Since(start))
	}
}

func TestRunMeasures(t *testing.T) {
	r, err := helper("ok").Run("file", 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if r.Failed() || string(r.Stdout) != "{}\n" {
		t.Fatalf("failed: %s", r.Describe())
	}
	if r.Wall <= 0 {
		t.Errorf("no wall time")
	}
	if canPoll && r.PeakRSS <= 0 {
		t.Errorf("no peak memory")
	}
}
