package stats

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCollector(t *testing.T) {
	proc := fakeProc(t)
	stateDir := t.TempDir()

	diskPath := filepath.Join(stateDir, "web", "disk-0.qcow2")
	writeFile(t, diskPath, "raw-image-content")

	collector := NewCollector(stateDir)
	collector.Proc = proc

	fsCalls := 0
	sources := []VMSource{
		{
			Name:   "web",
			State:  "running",
			VCPUs:  2,
			Memory: "1G",
			PID:    42,
			Disks:  []string{diskPath},
			GuestFS: func() ([]Filesystem, error) {
				fsCalls++
				return []Filesystem{{Path: "/", Total: 100, Used: 95, Free: 5}}, nil
			},
			GuestMemory: func() (GuestMemory, error) {
				return GuestMemory{Total: 1 << 30, Available: 256 << 20}, nil
			},
		},
		{
			Name:   "db",
			State:  "stopped",
			VCPUs:  4,
			Memory: "2G",
			GuestMemory: func() (GuestMemory, error) {
				return GuestMemory{}, fmt.Errorf("must not be called")
			},
		},
	}

	first := collector.Collect(sources)

	h := first.Host
	if h.CPUCores != 2 || h.MemTotal != 16000000*1024 || h.Uptime != 3725 {
		t.Errorf("unexpected host stats: %+v", h)
	}

	if h.RunningVMs != 1 || h.DefinedVMs != 2 || h.VCPUsAllocated != 2 || h.MemAllocated != 1<<30 {
		t.Errorf("unexpected allocation: %+v", h)
	}

	if h.Storage.Total == 0 {
		t.Errorf("storage not collected: %+v", h.Storage)
	}

	if len(first.VMs) != 2 {
		t.Fatalf("got %d VMs, want 2", len(first.VMs))
	}

	if first.VMs[0].MemRSS != 512<<20 {
		t.Errorf("rss = %d", first.VMs[0].MemRSS)
	}

	if first.VMs[1].MemConfigured != 2<<30 || first.VMs[1].CPUPercent != 0 {
		t.Errorf("stopped VM = %+v", first.VMs[1])
	}

	// Simulate CPU progress: host 75% busy, QEMU used 1 CPU second.
	writeFile(t, filepath.Join(proc.Root, "stat"), "cpu  250 0 100 750 100 0 0 0 0 0\ncpu0 1\ncpu1 1\n")
	writeFile(t, filepath.Join(proc.Root, "42", "stat"),
		"42 (qemu) S 1 42 42 0 -1 4194560 100 0 0 0 300 100 0 0 20 0 3 0 100 0 0\n")

	collector.mu.Lock()
	collector.prevAt = collector.prevAt.Add(-time.Second)
	sample := collector.procs[42]
	sample.at = sample.at.Add(-time.Second)
	collector.procs[42] = sample
	collector.mu.Unlock()

	// Guest queries run in the background.
	deadline := time.Now().Add(2 * time.Second)

	var second Snapshot

	for time.Now().Before(deadline) {
		second = collector.Collect(sources)
		if len(second.VMs[0].GuestFS) > 0 && second.VMs[0].GuestMemTotal > 0 {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	if got := second.Host.CPUPercent; got < 74 || got > 76 {
		t.Errorf("host CPU = %v, want ~75", got)
	}

	vm := second.VMs[0]

	// 1 CPU second in ~1.5s on 2 vCPUs = ~33%.
	if vm.CPUPercent < 25 || vm.CPUPercent > 50 {
		t.Errorf("VM CPU = %v, want ~33", vm.CPUPercent)
	}

	if len(vm.GuestFS) != 1 || vm.GuestFS[0].UsedPercent() != 95 {
		t.Errorf("guest fs = %+v", vm.GuestFS)
	}

	if vm.GuestMemUsed() != 768<<20 {
		t.Errorf("guest mem used = %d", vm.GuestMemUsed())
	}

	if len(vm.Disks) != 1 || vm.Disks[0].Virtual != uint64(len("raw-image-content")) {
		t.Errorf("disks = %+v", vm.Disks)
	}

	if fsCalls != 1 {
		t.Errorf("guest fs queried %d times, want 1 (cached)", fsCalls)
	}
}

func TestCollectorStoragePathFallsBackToParent(t *testing.T) {
	dir := t.TempDir()

	collector := NewCollector(filepath.Join(dir, "missing", "vms"))

	if got := collector.storagePath(); got != dir {
		t.Errorf("storagePath = %q, want %q", got, dir)
	}

	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}
