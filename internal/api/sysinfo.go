package api

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type cpuTimes struct {
	total, idle []uint64
	self        uint64
	at          time.Time
}

func readCPU() cpuTimes {
	c := cpuTimes{at: time.Now()}
	b, _ := os.ReadFile("/proc/stat")
	for _, l := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(l, "cpu") {
			continue
		}
		f := strings.Fields(l)
		var t, idle uint64
		for i, x := range f[1:] {
			v, _ := strconv.ParseUint(x, 10, 64)
			t += v
			if i == 3 || i == 4 {
				idle += v
			}
		}
		c.total = append(c.total, t)
		c.idle = append(c.idle, idle)
	}
	if b, err := os.ReadFile("/proc/self/stat"); err == nil {
		s := string(b)
		if i := strings.LastIndex(s, ")"); i > 0 {
			f := strings.Fields(s[i+1:])
			if len(f) > 13 {
				u, _ := strconv.ParseUint(f[11], 10, 64)
				k, _ := strconv.ParseUint(f[12], 10, 64)
				c.self = u + k
			}
		}
	}
	return c
}

func pct(a, b cpuTimes, i int) int {
	if i >= len(a.total) || i >= len(b.total) || b.total[i] <= a.total[i] {
		return 0
	}
	dt := b.total[i] - a.total[i]
	di := b.idle[i] - a.idle[i]
	return int((dt - di) * 100 / dt)
}

func meminfo() (total, avail uint64) {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			total = v
		case "MemAvailable:":
			avail = v
		}
	}
	return
}

func sysinfo(a, b cpuTimes, started time.Time) map[string]any {
	var per []int
	for i := 1; i < len(b.total); i++ {
		per = append(per, pct(a, b, i))
	}
	mt, ma := meminfo()
	la := []int{}
	if bb, err := os.ReadFile("/proc/loadavg"); err == nil {
		for _, x := range strings.Fields(string(bb))[:3] {
			f, _ := strconv.ParseFloat(x, 64)
			la = append(la, int(f*100))
		}
	}
	up := 0
	if bb, err := os.ReadFile("/proc/uptime"); err == nil {
		f, _ := strconv.ParseFloat(strings.Fields(string(bb))[0], 64)
		up = int(f)
	}
	selfPct := 0
	if dt := b.at.Sub(a.at).Seconds(); dt > 0 && b.self >= a.self && a.self > 0 {
		selfPct = int(float64(b.self-a.self) / 100 / dt * 100 / float64(runtime.NumCPU()))
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return map[string]any{
		"scope": "sysinfo",
		"system": map[string]any{
			"cpu_total_usage": pct(a, b, 0), "cpu_cores": runtime.NumCPU(), "cpu_usage": per,
			"mem_total": mt, "mem_available": ma, "loadavg": la, "uptime": up,
		},
		"app": map[string]any{"mem": ms.Sys >> 20, "uptime": int(time.Since(started).Seconds()), "threads": runtime.NumGoroutine(), "cpu_usage": selfPct},
	}
}
