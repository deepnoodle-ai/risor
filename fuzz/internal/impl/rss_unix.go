//go:build unix

package impl

import (
	"bytes"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
)

// canPoll says whether residentMemory can read another process's memory.
var canPoll = runtime.GOOS == "linux" || runtime.GOOS == "darwin"

// residentMemory gives the resident memory of a running process in bytes,
// or 0 when it cannot be read. Linux reads /proc; macOS asks ps, which is
// part of the base system.
func residentMemory(pid int) int64 {
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/statm")
		if err != nil {
			return 0
		}
		f := bytes.Fields(b)
		if len(f) < 2 {
			return 0
		}
		pages, _ := strconv.ParseInt(string(f[1]), 10, 64)
		return pages * int64(os.Getpagesize())
	}
	out, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	kb, _ := strconv.ParseInt(string(bytes.TrimSpace(out)), 10, 64)
	return kb * 1024
}

// peakRSS gives the largest resident memory of a process that has ended, in
// bytes. macOS gives ru_maxrss in bytes, the other systems in kilobytes.
func peakRSS(ps *os.ProcessState) int64 {
	ru, ok := ps.SysUsage().(*syscall.Rusage)
	if !ok {
		return 0
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		return int64(ru.Maxrss)
	}
	return int64(ru.Maxrss) * 1024
}
