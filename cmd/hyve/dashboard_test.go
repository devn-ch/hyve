package main

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"

	"github.com/devn-ch/hyve/internal/stats"
)

func testSnapshot() *stats.Snapshot {
	return &stats.Snapshot{
		Time: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC),
		Host: stats.Host{
			Hostname:     "node1",
			Uptime:       90000,
			CPUCores:     8,
			CPUPercent:   42,
			MemTotal:     32 << 30,
			MemAvailable: 2 << 30, // 93.75% used -> CRIT
			Storage: stats.Filesystem{
				Path:  "/var/lib/hyve/vms",
				Total: 100 << 30,
				Used:  80 << 30, // 80% -> WARN
				Free:  20 << 30,
			},
			VCPUsAllocated:  6,
			MemAllocated:    24 << 30,
			DiskProvisioned: 150 << 30,
			RunningVMs:      2,
			DefinedVMs:      3,
		},
		VMs: []stats.VM{
			{
				Name: "idle", State: "running", VCPUs: 2, CPUPercent: 5,
				MemConfigured: 4 << 30, MemRSS: 1 << 30,
				Disks: []stats.Disk{{Virtual: 50 << 30, Allocated: 10 << 30}},
			},
			{
				Name: "busy", State: "running", VCPUs: 4, CPUPercent: 97,
				MemConfigured: 8 << 30, MemRSS: 8 << 30,
				GuestMemTotal: 8 << 30, GuestMemAvailable: 4 << 30,
				Disks:   []stats.Disk{{Virtual: 50 << 30, Allocated: 40 << 30}},
				GuestFS: []stats.Filesystem{{Path: "/", Total: 50 << 30, Used: 46 << 30, Free: 4 << 30}},
			},
			{
				Name: "off", State: "stopped", VCPUs: 1, MemConfigured: 1 << 30,
				Disks: []stats.Disk{{Virtual: 50 << 30, Allocated: 1 << 30}},
			},
		},
	}
}

func defaultOpts() dashboardOptions {
	opts, _ := parseDashboardArgs(nil)
	return opts
}

func TestParseDashboardArgs(t *testing.T) {
	opts, err := parseDashboardArgs([]string{"--interval", "5s", "--warn=60", "--crit", "80%", "--once"})
	if err != nil {
		t.Fatal(err)
	}

	if opts.interval != 5*time.Second || opts.warn != 60 || opts.crit != 80 || !opts.once {
		t.Errorf("unexpected options: %+v", opts)
	}

	for _, args := range [][]string{
		{"--warn", "95"},
		{"--interval", "10ms"},
		{"--crit"},
		{"--bogus"},
		{"--warn", "abc"},
	} {
		if _, err := parseDashboardArgs(args); err == nil {
			t.Errorf("parseDashboardArgs(%v) succeeded, want error", args)
		}
	}
}

func TestCollectAlerts(t *testing.T) {
	alerts := defaultOpts().collectAlerts(testSnapshot())

	var got []string
	for _, a := range alerts {
		got = append(got, a.level.label()+" "+a.subject+" "+a.message)
	}

	joined := strings.Join(got, "\n")

	for _, want := range []string{
		"CRIT host memory at 94%",
		"WARN host storage /var/lib/hyve/vms at 80%",
		"CRIT busy CPU at 97% of 4 vCPU",
		"CRIT busy filesystem / at 92%",
		"WARN host disk images can still grow by 99.0 GiB but only 20.0 GiB is free",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing alert %q in:\n%s", want, joined)
		}
	}

	// Host RSS of "idle" must not raise an alert, guest memory of "busy" is 50%.
	if strings.Contains(joined, "idle") || strings.Contains(joined, "guest memory") {
		t.Errorf("unexpected alert in:\n%s", joined)
	}

	// Critical alerts come first.
	if alerts[0].level != levelCrit || alerts[len(alerts)-1].level != levelWarn {
		t.Errorf("alerts not sorted by severity:\n%s", joined)
	}
}

func TestSortVMs(t *testing.T) {
	names := func(vms []stats.VM) string {
		var n []string
		for _, vm := range vms {
			n = append(n, vm.Name)
		}

		return strings.Join(n, ",")
	}

	vms := testSnapshot().VMs

	if got := names(sortVMs(vms, sortByPressure)); got != "busy,idle,off" {
		t.Errorf("pressure sort = %s", got)
	}

	if got := names(sortVMs(vms, sortByName)); got != "busy,idle,off" {
		t.Errorf("name sort = %s", got)
	}

	if got := names(sortVMs(vms, sortByCPU)); got != "busy,idle,off" {
		t.Errorf("cpu sort = %s", got)
	}
}

func TestRenderDashboard(t *testing.T) {
	lipgloss.SetColorProfile(termenv.Ascii)

	out := renderDashboard(testSnapshot(), defaultOpts(), 120, 0, sortByPressure, 0)

	for _, want := range []string{
		"HYVE dashboard",
		"node1",
		"2/3 VMs running",
		"CPU",
		"Memory",
		"Storage",
		"ALERTS (",
		"busy",
		"stopped",
		"/var/lib/hyve/vms",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	for _, width := range []int{60, 80, 100, 120, 160} {
		rendered := renderDashboard(testSnapshot(), defaultOpts(), width, 0, sortByPressure, 0)

		for i, line := range strings.Split(rendered, "\n") {
			if w := lipgloss.Width(line); w > width {
				t.Errorf("width %d: line %d is %d cells wide: %q", width, i, w, line)
			}
		}
	}

	// A small terminal must still render and scroll the VM list.
	small := renderDashboard(testSnapshot(), defaultOpts(), 80, 24, sortByPressure, 10)
	if lines := strings.Count(small, "\n") + 1; lines > 24 {
		t.Errorf("rendered %d lines for height 24", lines)
	}
}

func TestHumanBytes(t *testing.T) {
	tests := map[uint64]string{
		0:          "0 B",
		1023:       "1023 B",
		1024:       "1.0 KiB",
		1536 << 20: "1.5 GiB",
		3 << 40:    "3.0 TiB",
	}

	for in, want := range tests {
		if got := humanBytes(in); got != want {
			t.Errorf("humanBytes(%d) = %q, want %q", in, got, want)
		}
	}
}
