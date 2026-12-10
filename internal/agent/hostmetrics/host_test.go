package hostmetrics

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCollectFakeProc(t *testing.T) {
	d := t.TempDir()
	w := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(d, p)), 0o755)
		os.WriteFile(filepath.Join(d, p), []byte(s), 0o644)
	}
	w("stat", "cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 100 0 100 800 0 0 0 0 0 0\n")
	w("loadavg", "0.50 0.40 0.30 1/100 123\n")
	w("meminfo", "MemTotal: 1000 kB\nMemAvailable: 400 kB\nCached: 100 kB\nSwapTotal: 50 kB\nSwapFree: 50 kB\n")
	w("uptime", "123.4 0\n")
	w("net/dev", "Inter-|\n face |\n  eth0: 10 2 0 0 0 0 0 0 20 4 0 0 0 0 0 0\n    lo: 1 1 0 0 0 0 0 0 1 1 0 0 0 0 0 0\n")
	w("diskstats", "   8       0 sda 10 0 8 0 20 0 16 0 0 5 0 0 0 0 0 0 0\n")
	w("42/comm", "freeswitch\n")
	w("42/stat", "42 (freeswitch) S 1 1 1 0 -1 0 0 0 0 0 100 50 0 0 20 0 30 0 0 0 1000 0 0\n")
	os.MkdirAll(filepath.Join(d, "42/fd"), 0o755)
	os.WriteFile(filepath.Join(d, "42/fd/0"), nil, 0o644)
	c, err := New([]Group{{Name: "freeswitch", Comm: "^freeswitch$"}, {Name: "heplify", Comm: "^heplify$"}}, []string{"/"})
	if err != nil {
		t.Fatal(err)
	}
	c.Proc = d
	c.Collect()
	w("stat", "cpu  150 0 150 900 0 0 0 0 0 0\ncpu0 150 0 150 900 0 0 0 0 0 0\n")
	w("42/stat", "42 (freeswitch) S 1 1 1 0 -1 0 0 0 0 0 200 50 0 0 20 0 30 0 0 0 1000 0 0\n")
	s := c.Collect()
	if s.CPUPercent == nil || *s.CPUPercent != 50 {
		t.Fatalf("cpu %v", s.CPUPercent)
	}
	if *s.MemUsed != 600*1024 || *s.Load1 != 0.5 || len(s.Net) != 1 || s.Net[0].TxBytes != 20 || len(s.DiskIO) != 1 {
		t.Fatalf("%+v", s)
	}
	fs := s.Groups[0]
	if fs.Procs != 1 || fs.Threads != 30 || fs.CPUPercent == nil || fs.FDs == nil || *fs.FDs != 1 {
		t.Fatalf("%+v", fs)
	}
	if s.Groups[1].Procs != 0 || s.Groups[1].CPUPercent != nil {
		t.Fatalf("missing group must be null CPU: %+v", s.Groups[1])
	}
}

func TestMissingProcIsNull(t *testing.T) {
	c, _ := New(nil, nil)
	c.Proc = t.TempDir()
	s := c.Collect()
	if s.CPUPercent != nil || s.MemTotal != nil || s.Load1 != nil {
		t.Fatal("invented values")
	}
}

func TestRealProc(t *testing.T) {
	c, _ := New([]Group{{Name: "self", Cmdline: "test"}}, nil)
	c.Collect()
	s := c.Collect()
	if s.MemTotal == nil || s.Procs == nil || *s.Procs == 0 {
		t.Fatalf("%+v", s)
	}
}
