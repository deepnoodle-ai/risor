//go:build !unix

package impl

import "os"

var canPoll = false

func residentMemory(pid int) int64 { return 0 }

func peakRSS(ps *os.ProcessState) int64 { return 0 }
