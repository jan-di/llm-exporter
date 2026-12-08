//go:build !darwin

package main

import "github.com/shirou/gopsutil/v4/process"

// processMemory returns RSS on non-macOS systems.
func processMemory(p *process.Process) (uint64, error) {
	m, err := p.MemoryInfo()
	if err != nil {
		return 0, err
	}
	return m.RSS, nil
}
