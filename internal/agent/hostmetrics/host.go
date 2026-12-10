// Package hostmetrics reads host and process-group metrics from procfs and
// sysfs only (no shell commands, no docker socket). Missing values stay nil.
package hostmetrics

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Group selects processes.
type Group struct {
	Name    string `yaml:"name" json:"name"`
	Comm    string `yaml:"comm" json:"comm,omitempty"`       // regexp on /proc/<pid>/comm
	Cmdline string `yaml:"cmdline" json:"cmdline,omitempty"` // regexp on cmdline
	Cgroup  string `yaml:"cgroup" json:"cgroup,omitempty"`   // regexp on /proc/<pid>/cgroup
}

type compiledGroup struct {
	name                string
	comm, cmdline, cgrp *regexp.Regexp
}

// Collector keeps previous samples to compute rates.
type Collector struct {
	Proc, Sys string
	Disks     []string // mount points for capacity; default "/"
	groups    []compiledGroup
	prevCPU   map[string][]uint64
	prevProc  map[int]uint64
	prevAt    time.Time
	clkTck    float64
}

// New returns a collector.
func New(groups []Group, mounts []string) (*Collector, error) {
	c := &Collector{Proc: "/proc", Sys: "/sys", Disks: mounts, clkTck: 100,
		prevCPU: map[string][]uint64{}, prevProc: map[int]uint64{}}
	if len(c.Disks) == 0 {
		c.Disks = []string{"/"}
	}
	for _, g := range groups {
		cg := compiledGroup{name: g.Name}
		var err error
		if g.Comm != "" {
			if cg.comm, err = regexp.Compile(g.Comm); err != nil {
				return nil, err
			}
		}
		if g.Cmdline != "" {
			if cg.cmdline, err = regexp.Compile(g.Cmdline); err != nil {
				return nil, err
			}
		}
		if g.Cgroup != "" {
			if cg.cgrp, err = regexp.Compile(g.Cgroup); err != nil {
				return nil, err
			}
		}
		c.groups = append(c.groups, cg)
	}
	return c, nil
}

// Snapshot is one sample.
type Snapshot struct {
	CPUPercent    *float64     `json:"cpu_percent"`
	CPUPerCore    []float64    `json:"cpu_per_core,omitempty"`
	Load1         *float64     `json:"load1"`
	Load5         *float64     `json:"load5"`
	Load15        *float64     `json:"load15"`
	MemTotal      *uint64      `json:"mem_total_bytes"`
	MemAvailable  *uint64      `json:"mem_available_bytes"`
	MemUsed       *uint64      `json:"mem_used_bytes"`
	MemCached     *uint64      `json:"mem_cached_bytes"`
	SwapTotal     *uint64      `json:"swap_total_bytes"`
	SwapUsed      *uint64      `json:"swap_used_bytes"`
	UptimeSeconds *float64     `json:"uptime_seconds"`
	Procs         *int         `json:"procs"`
	FDsAllocated  *uint64      `json:"fds_allocated"`
	Filesystems   []FS         `json:"filesystems,omitempty"`
	DiskIO        []DiskIO     `json:"disk_io,omitempty"`
	Net           []NetIf      `json:"net,omitempty"`
	Groups        []GroupStats `json:"groups,omitempty"`
}

// FS capacity.
type FS struct {
	Mount      string `json:"mount"`
	TotalBytes uint64 `json:"total_bytes"`
	AvailBytes uint64 `json:"avail_bytes"`
}

// DiskIO counters (cumulative).
type DiskIO struct {
	Device       string `json:"device"`
	ReadsDone    uint64 `json:"reads"`
	WritesDone   uint64 `json:"writes"`
	ReadBytes    uint64 `json:"read_bytes"`
	WrittenBytes uint64 `json:"written_bytes"`
	IOTimeMs     uint64 `json:"io_time_ms"`
}

// NetIf counters (cumulative).
type NetIf struct {
	Name      string `json:"name"`
	RxBytes   uint64 `json:"rx_bytes"`
	RxPackets uint64 `json:"rx_packets"`
	RxErrs    uint64 `json:"rx_errs"`
	RxDrop    uint64 `json:"rx_drop"`
	TxBytes   uint64 `json:"tx_bytes"`
	TxPackets uint64 `json:"tx_packets"`
	TxErrs    uint64 `json:"tx_errs"`
	TxDrop    uint64 `json:"tx_drop"`
}

// GroupStats per process group.
type GroupStats struct {
	Name       string   `json:"name"`
	Procs      int      `json:"procs"`
	CPUPercent *float64 `json:"cpu_percent"` // percent of one core
	RSSBytes   uint64   `json:"rss_bytes"`
	Threads    int      `json:"threads"`
	FDs        *int     `json:"fds"` // nil when not readable (permissions)
}

func pf(v float64) *float64 { return &v }
func pu(v uint64) *uint64   { return &v }

// Collect takes one sample.
func (c *Collector) Collect() Snapshot {
	var s Snapshot
	now := time.Now()
	c.cpu(&s)
	c.load(&s)
	c.mem(&s)
	if b, err := os.ReadFile(filepath.Join(c.Proc, "uptime")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if v, err := strconv.ParseFloat(f[0], 64); err == nil {
				s.UptimeSeconds = pf(v)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(c.Proc, "sys/fs/file-nr")); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			if v, err := strconv.ParseUint(f[0], 10, 64); err == nil {
				s.FDsAllocated = pu(v)
			}
		}
	}
	for _, m := range c.Disks {
		var st syscall.Statfs_t
		if syscall.Statfs(m, &st) == nil {
			s.Filesystems = append(s.Filesystems, FS{Mount: m, TotalBytes: st.Blocks * uint64(st.Bsize), AvailBytes: st.Bavail * uint64(st.Bsize)})
		}
	}
	c.diskIO(&s)
	c.net(&s)
	c.procs(&s, now)
	c.prevAt = now
	return s
}

func (c *Collector) cpu(s *Snapshot) {
	f, err := os.Open(filepath.Join(c.Proc, "stat"))
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "cpu") {
			continue
		}
		fs := strings.Fields(line)
		vals := make([]uint64, 0, 8)
		for _, x := range fs[1:] {
			v, _ := strconv.ParseUint(x, 10, 64)
			vals = append(vals, v)
		}
		if len(vals) < 4 {
			continue
		}
		prev, ok := c.prevCPU[fs[0]]
		c.prevCPU[fs[0]] = vals
		if !ok || len(prev) != len(vals) {
			continue
		}
		var tot, idle uint64
		for i, v := range vals {
			if i >= 8 { // guest time already in user
				break
			}
			tot += v - min(v, prev[i])
		}
		idle = (vals[3] - min(vals[3], prev[3]))
		if len(vals) > 4 {
			idle += vals[4] - min(vals[4], prev[4])
		}
		if tot == 0 {
			continue
		}
		pct := 100 * float64(tot-idle) / float64(tot)
		if fs[0] == "cpu" {
			s.CPUPercent = pf(pct)
		} else {
			s.CPUPerCore = append(s.CPUPerCore, pct)
		}
	}
}

func (c *Collector) load(s *Snapshot) {
	b, err := os.ReadFile(filepath.Join(c.Proc, "loadavg"))
	if err != nil {
		return
	}
	f := strings.Fields(string(b))
	if len(f) < 3 {
		return
	}
	for i, p := range []**float64{&s.Load1, &s.Load5, &s.Load15} {
		if v, err := strconv.ParseFloat(f[i], 64); err == nil {
			*p = pf(v)
		}
	}
}

func (c *Collector) mem(s *Snapshot) {
	b, err := os.ReadFile(filepath.Join(c.Proc, "meminfo"))
	if err != nil {
		return
	}
	m := map[string]uint64{}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		f := strings.Fields(v)
		if len(f) == 0 {
			continue
		}
		n, _ := strconv.ParseUint(f[0], 10, 64)
		m[k] = n * 1024
	}
	if v, ok := m["MemTotal"]; ok {
		s.MemTotal = pu(v)
	}
	if v, ok := m["MemAvailable"]; ok {
		s.MemAvailable = pu(v)
		if s.MemTotal != nil {
			s.MemUsed = pu(*s.MemTotal - min(v, *s.MemTotal))
		}
	}
	if v, ok := m["Cached"]; ok {
		s.MemCached = pu(v)
	}
	if v, ok := m["SwapTotal"]; ok {
		s.SwapTotal = pu(v)
		s.SwapUsed = pu(v - min(m["SwapFree"], v))
	}
}

var diskRe = regexp.MustCompile(`^(sd[a-z]+|vd[a-z]+|xvd[a-z]+|nvme\d+n\d+|md\d+|dm-\d+)$`)

func (c *Collector) diskIO(s *Snapshot) {
	b, err := os.ReadFile(filepath.Join(c.Proc, "diskstats"))
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 14 || !diskRe.MatchString(f[2]) {
			continue
		}
		u := func(i int) uint64 { v, _ := strconv.ParseUint(f[i], 10, 64); return v }
		s.DiskIO = append(s.DiskIO, DiskIO{Device: f[2], ReadsDone: u(3), ReadBytes: u(5) * 512,
			WritesDone: u(7), WrittenBytes: u(9) * 512, IOTimeMs: u(12)})
	}
}

func (c *Collector) net(s *Snapshot) {
	b, err := os.ReadFile(filepath.Join(c.Proc, "net/dev"))
	if err != nil {
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "lo" || strings.HasPrefix(name, "veth") || strings.HasPrefix(name, "br-") || name == "docker0" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 16 {
			continue
		}
		u := func(i int) uint64 { v, _ := strconv.ParseUint(f[i], 10, 64); return v }
		s.Net = append(s.Net, NetIf{Name: name, RxBytes: u(0), RxPackets: u(1), RxErrs: u(2), RxDrop: u(3),
			TxBytes: u(8), TxPackets: u(9), TxErrs: u(10), TxDrop: u(11)})
	}
}

func (c *Collector) procs(s *Snapshot, now time.Time) {
	ents, err := os.ReadDir(c.Proc)
	if err != nil {
		return
	}
	count := 0
	stats := make([]GroupStats, len(c.groups))
	cpuTicks := make([]uint64, len(c.groups))
	prevTicks := make([]uint64, len(c.groups))
	havePrev := make([]bool, len(c.groups))
	fdOK := make([]bool, len(c.groups))
	for i := range stats {
		stats[i].Name = c.groups[i].name
		fdOK[i] = true
	}
	cur := map[int]uint64{}
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		count++
		if len(c.groups) == 0 {
			continue
		}
		dir := filepath.Join(c.Proc, e.Name())
		comm, _ := os.ReadFile(filepath.Join(dir, "comm"))
		comm = bytes.TrimSpace(comm)
		var cmdline, cgrp []byte
		gi := -1
		for i, g := range c.groups {
			if g.comm != nil && g.comm.Match(comm) {
				gi = i
			} else if g.cmdline != nil {
				if cmdline == nil {
					cmdline, _ = os.ReadFile(filepath.Join(dir, "cmdline"))
					cmdline = bytes.ReplaceAll(cmdline, []byte{0}, []byte{' '})
				}
				if g.cmdline.Match(cmdline) {
					gi = i
				}
			} else if g.cgrp != nil {
				if cgrp == nil {
					cgrp, _ = os.ReadFile(filepath.Join(dir, "cgroup"))
				}
				if g.cgrp.Match(cgrp) {
					gi = i
				}
			}
			if gi >= 0 {
				break
			}
		}
		if gi < 0 {
			continue
		}
		st, err := os.ReadFile(filepath.Join(dir, "stat"))
		if err != nil {
			continue
		}
		// fields after the ")" of comm
		r := bytes.LastIndexByte(st, ')')
		if r < 0 {
			continue
		}
		f := strings.Fields(string(st[r+1:]))
		if len(f) < 22 {
			continue
		}
		ut, _ := strconv.ParseUint(f[11], 10, 64)
		stt, _ := strconv.ParseUint(f[12], 10, 64)
		thr, _ := strconv.Atoi(f[17])
		rssPages, _ := strconv.ParseUint(f[21], 10, 64)
		ticks := ut + stt
		cur[pid] = ticks
		stats[gi].Procs++
		stats[gi].Threads += thr
		stats[gi].RSSBytes += rssPages * uint64(os.Getpagesize())
		cpuTicks[gi] += ticks
		if p, ok := c.prevProc[pid]; ok {
			prevTicks[gi] += min(p, ticks)
			havePrev[gi] = true
		} else {
			prevTicks[gi] += ticks // new process: no rate contribution this round
		}
		if fds, err := os.ReadDir(filepath.Join(dir, "fd")); err == nil {
			if stats[gi].FDs == nil {
				z := 0
				stats[gi].FDs = &z
			}
			*stats[gi].FDs += len(fds)
		} else {
			fdOK[gi] = false
		}
	}
	dt := now.Sub(c.prevAt).Seconds()
	for i := range stats {
		if havePrev[i] && dt > 0 && !c.prevAt.IsZero() {
			stats[i].CPUPercent = pf(100 * float64(cpuTicks[i]-prevTicks[i]) / c.clkTck / dt)
		}
		if !fdOK[i] {
			stats[i].FDs = nil
		}
	}
	c.prevProc = cur
	s.Procs = &count
	s.Groups = stats
}
