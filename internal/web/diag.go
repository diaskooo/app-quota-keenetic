package web

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Diag is process and system memory for the settings page (AC12 budget: RSS ≤ 10 MB on the router).
type Diag struct {
	GoVersion       string `json:"go_version"`
	Goroutines      int    `json:"goroutines"`
	HeapKB          uint64 `json:"heap_kb"`
	SysKB           uint64 `json:"go_sys_kb"`
	RSSKB           int64  `json:"rss_kb,omitempty"`           // Linux only
	MemAvailableKB  int64  `json:"mem_available_kb,omitempty"` // router-wide, Linux only
	MemTotalKB      int64  `json:"mem_total_kb,omitempty"`
	NumGC           uint32 `json:"num_gc"`
	GOMEMLIMITBytes int64  `json:"gomemlimit_bytes,omitempty"`
}

func diagnostics() Diag {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	d := Diag{
		GoVersion: runtime.Version(), Goroutines: runtime.NumGoroutine(),
		HeapKB: ms.HeapAlloc >> 10, SysKB: ms.Sys >> 10, NumGC: ms.NumGC,
	}
	d.RSSKB = procField("/proc/self/status", "VmRSS:")
	d.MemAvailableKB = procField("/proc/meminfo", "MemAvailable:")
	d.MemTotalKB = procField("/proc/meminfo", "MemTotal:")
	return d
}

// procField returns the kB value of a "Name:   123 kB" line, or 0.
func procField(path, name string) int64 {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, name) {
			continue
		}
		fields := strings.Fields(line[len(name):])
		if len(fields) == 0 {
			return 0
		}
		n, _ := strconv.ParseInt(fields[0], 10, 64)
		return n
	}
	return 0
}
