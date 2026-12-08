//go:build darwin

package main

import (
	"fmt"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/shirou/gopsutil/v4/process"
)

// No cgo: libproc is part of libSystem, loaded at runtime with purego, so the
// darwin binaries can be cross-compiled from any OS.

const (
	rusageInfoV2     = 2 // RUSAGE_INFO_V2
	rusageV2Size     = 16 + 18*8
	physFootprintOff = 16 + 7*8 // offsetof(struct rusage_info_v2, ri_phys_footprint)
)

var (
	procOnce      sync.Once
	procPidRusage func(pid int32, flavor int32, buf unsafe.Pointer) int32
	procErr       error
)

func loadLibproc() {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		procErr = err
		return
	}
	purego.RegisterLibFunc(&procPidRusage, lib, "proc_pid_rusage")
}

// processMemory returns phys_footprint ("Memory" in Activity Monitor, incl. Metal allocations).
func processMemory(p *process.Process) (uint64, error) {
	procOnce.Do(loadLibproc)
	if procErr != nil {
		return 0, procErr
	}
	var buf [rusageV2Size]byte
	if rc := procPidRusage(p.Pid, rusageInfoV2, unsafe.Pointer(&buf[0])); rc != 0 {
		return 0, fmt.Errorf("proc_pid_rusage(%d) failed: %d", p.Pid, rc)
	}
	return *(*uint64)(unsafe.Pointer(&buf[physFootprintOff])), nil
}
