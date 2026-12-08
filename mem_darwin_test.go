package main

import (
	"os"
	"testing"

	"github.com/shirou/gopsutil/v4/process"
)

func TestProcessMemorySelf(t *testing.T) {
	p, _ := process.NewProcess(int32(os.Getpid()))
	n, err := processMemory(p)
	if err != nil || n < 1<<20 {
		t.Fatalf("got %d, %v", n, err)
	}
	t.Logf("footprint %d MB", n>>20)
}
