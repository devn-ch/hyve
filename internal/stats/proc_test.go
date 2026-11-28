package stats

import (
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func fakeProc(t *testing.T) Proc {
	t.Helper()

	root := t.TempDir()

	writeFile(t, filepath.Join(root, "stat"), `cpu  100 0 100 700 100 0 0 0 0 0
cpu0 50 0 50 350 50 0 0 0 0 0
cpu1 50 0 50 350 50 0 0 0 0 0
intr 12345
`)
	writeFile(t, filepath.Join(root, "meminfo"), `MemTotal:       16000000 kB
MemFree:         1000000 kB
MemAvailable:    4000000 kB
SwapTotal:       2000000 kB
SwapFree:        1500000 kB
`)
	writeFile(t, filepath.Join(root, "loadavg"), "1.50 0.75 0.25 2/345 6789\n")
	writeFile(t, filepath.Join(root, "uptime"), "3725.42 7000.00\n")
	writeFile(t, filepath.Join(root, "42", "stat"),
		"42 (qemu system (x86)) S 1 42 42 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 3 0 100 0 0\n")
	writeFile(t, filepath.Join(root, "42", "status"), "Name:\tqemu\nVmRSS:\t  524288 kB\n")

	return Proc{Root: root}
}

func TestProcCPU(t *testing.T) {
	proc := fakeProc(t)

	times, cores, err := proc.CPU()
	if err != nil {
		t.Fatal(err)
	}

	if cores != 2 {
		t.Errorf("cores = %d, want 2", cores)
	}

	if times.Total != 1000 || times.Idle != 800 {
		t.Errorf("times = %+v, want total 1000 idle 800", times)
	}
}

func TestCPUPercent(t *testing.T) {
	prev := CPUTimes{Idle: 800, Total: 1000}
	cur := CPUTimes{Idle: 850, Total: 1200}

	if got := CPUPercent(prev, cur); math.Abs(got-75) > 0.001 {
		t.Errorf("CPUPercent = %v, want 75", got)
	}

	if got := CPUPercent(cur, prev); got != 0 {
		t.Errorf("CPUPercent with counter reset = %v, want 0", got)
	}
}

func TestProcMemInfo(t *testing.T) {
	mem, err := fakeProc(t).MemInfo()
	if err != nil {
		t.Fatal(err)
	}

	want := MemInfo{
		Total:     16000000 * 1024,
		Available: 4000000 * 1024,
		SwapTotal: 2000000 * 1024,
		SwapFree:  1500000 * 1024,
	}

	if mem != want {
		t.Errorf("MemInfo = %+v, want %+v", mem, want)
	}
}

func TestProcLoadAndUptime(t *testing.T) {
	proc := fakeProc(t)

	load, err := proc.LoadAvg()
	if err != nil {
		t.Fatal(err)
	}

	if load != [3]float64{1.5, 0.75, 0.25} {
		t.Errorf("LoadAvg = %v", load)
	}

	uptime, err := proc.Uptime()
	if err != nil {
		t.Fatal(err)
	}

	if uptime != 3725 {
		t.Errorf("Uptime = %d, want 3725", uptime)
	}
}

func TestProcProcess(t *testing.T) {
	proc := fakeProc(t)

	ticks, err := proc.ProcessCPUTicks(42)
	if err != nil {
		t.Fatal(err)
	}

	if ticks != 300 {
		t.Errorf("ticks = %d, want 300", ticks)
	}

	rss, err := proc.ProcessRSS(42)
	if err != nil {
		t.Fatal(err)
	}

	if rss != 512<<20 {
		t.Errorf("rss = %d, want %d", rss, 512<<20)
	}
}

func TestParseSize(t *testing.T) {
	tests := []struct {
		in   string
		want uint64
	}{
		{"512", 512 << 20},
		{"512M", 512 << 20},
		{"2G", 2 << 30},
		{"2g", 2 << 30},
		{"1.5G", 3 << 29},
		{"4GiB", 4 << 30},
		{"4GB", 4 << 30},
		{"1T", 1 << 40},
		{"64K", 64 << 10},
		{"100B", 100},
	}

	for _, tt := range tests {
		got, err := ParseSize(tt.in, 1<<20)
		if err != nil {
			t.Errorf("ParseSize(%q): %v", tt.in, err)
			continue
		}

		if got != tt.want {
			t.Errorf("ParseSize(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}

	for _, in := range []string{"", "abc", "-1G", "G"} {
		if _, err := ParseSize(in, 1<<20); err == nil {
			t.Errorf("ParseSize(%q) succeeded, want error", in)
		}
	}
}

func TestDiskImageQCOW2(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.qcow2")

	header := make([]byte, 512)
	copy(header, "QFI\xfb")
	binary.BigEndian.PutUint32(header[4:8], 3)
	binary.BigEndian.PutUint64(header[24:32], 20<<30)

	if err := os.WriteFile(path, header, 0644); err != nil {
		t.Fatal(err)
	}

	disk, err := DiskImage(path)
	if err != nil {
		t.Fatal(err)
	}

	if disk.Virtual != 20<<30 {
		t.Errorf("virtual = %d, want %d", disk.Virtual, uint64(20<<30))
	}

	if disk.Allocated == 0 || disk.Allocated > 1<<20 {
		t.Errorf("allocated = %d, want a small non-zero value", disk.Allocated)
	}
}

func TestDiskImageRaw(t *testing.T) {
	path := filepath.Join(t.TempDir(), "disk.raw")

	if err := os.WriteFile(path, make([]byte, 4096), 0644); err != nil {
		t.Fatal(err)
	}

	disk, err := DiskImage(path)
	if err != nil {
		t.Fatal(err)
	}

	if disk.Virtual != 4096 {
		t.Errorf("virtual = %d, want 4096", disk.Virtual)
	}
}

func TestFilesystemUsedPercent(t *testing.T) {
	// Reserved blocks: used + free < total, df reports used/(used+avail).
	fs := Filesystem{Total: 1000, Used: 450, Free: 450}

	if got := fs.UsedPercent(); got != 50 {
		t.Errorf("UsedPercent = %v, want 50", got)
	}
}
