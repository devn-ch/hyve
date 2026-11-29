package main

import (
	"errors"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/devn-ch/hyve/internal/stats"
)

// StatsResponse is the reply of hyved to the "stats" command.
type StatsResponse struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Stats *stats.Snapshot `json:"stats,omitempty"`
}

type dashboardOptions struct {
	interval time.Duration
	warn     float64
	crit     float64
	once     bool
}

func parseDashboardArgs(args []string) (dashboardOptions, error) {
	opts := dashboardOptions{
		interval: 2 * time.Second,
		warn:     75,
		crit:     90,
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, hasValue := strings.Cut(arg, "=")

		next := func() (string, error) {
			if hasValue {
				return value, nil
			}

			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", name)
			}

			i++

			return args[i], nil
		}

		switch name {
		case "--interval":
			v, err := next()
			if err != nil {
				return opts, err
			}

			d, err := time.ParseDuration(v)
			if err != nil || d < 500*time.Millisecond {
				return opts, fmt.Errorf("invalid interval %q (minimum 500ms)", v)
			}

			opts.interval = d

		case "--warn", "--crit":
			v, err := next()
			if err != nil {
				return opts, err
			}

			p, err := strconv.ParseFloat(strings.TrimSuffix(v, "%"), 64)
			if err != nil || p <= 0 || p > 100 {
				return opts, fmt.Errorf("invalid %s threshold %q", name, v)
			}

			if name == "--warn" {
				opts.warn = p
			} else {
				opts.crit = p
			}

		case "--once":
			if hasValue {
				return opts, fmt.Errorf("--once takes no value")
			}

			opts.once = true

		default:
			return opts, fmt.Errorf("unknown option %q", arg)
		}
	}

	if opts.warn >= opts.crit {
		return opts, fmt.Errorf("--warn (%g) must be lower than --crit (%g)", opts.warn, opts.crit)
	}

	return opts, nil
}

func dashboard() {
	opts, err := parseDashboardArgs(os.Args[2:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "hyve: %v\n", err)
		os.Exit(1)
	}

	if opts.once {
		snapshot, err := fetchStats()
		if err != nil {
			fmt.Fprintf(os.Stderr, "hyve: %v\n", err)
			os.Exit(1)
		}

		fmt.Println(renderDashboard(snapshot, opts, 100, 0, sortByPressure, 0))

		return
	}

	program := tea.NewProgram(newDashboardModel(opts), tea.WithAltScreen())

	if _, err := program.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: dashboard: %v\n", err)
		os.Exit(1)
	}
}

func fetchStats() (*stats.Snapshot, error) {
	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		return nil, errors.New(connectError(err))
	}
	defer conn.Close()

	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	if err := json.NewEncoder(conn).Encode(Request{Command: "stats"}); err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}

	var response StatsResponse

	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}

	if !response.OK {
		if response.Error == "" {
			response.Error = "stats failed"
		}

		return nil, fmt.Errorf("%s", response.Error)
	}

	if response.Stats == nil {
		return nil, fmt.Errorf("daemon returned no stats")
	}

	return response.Stats, nil
}

// ---------------------------------------------------------------------------
// Bubbletea model

type sortMode int

const (
	sortByPressure sortMode = iota
	sortByName
	sortByCPU
	sortByMemory
	sortByDisk
	sortModeCount
)

func (s sortMode) String() string {
	switch s {
	case sortByName:
		return "name"
	case sortByCPU:
		return "cpu"
	case sortByMemory:
		return "memory"
	case sortByDisk:
		return "disk"
	default:
		return "usage"
	}
}

type statsMsg struct {
	snapshot *stats.Snapshot
	err      error
}

type tickMsg struct{}

type dashboardModel struct {
	opts     dashboardOptions
	snapshot *stats.Snapshot
	err      error
	width    int
	height   int
	sort     sortMode
	scroll   int
	loading  bool
}

func newDashboardModel(opts dashboardOptions) dashboardModel {
	return dashboardModel{
		opts:    opts,
		loading: true,
		width:   100,
	}
}

func fetchStatsCmd() tea.Msg {
	snapshot, err := fetchStats()
	return statsMsg{snapshot: snapshot, err: err}
}

func (m dashboardModel) Init() tea.Cmd {
	return fetchStatsCmd
}

func (m dashboardModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height

	case tea.KeyMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit

		case "r":
			if !m.loading {
				m.loading = true
				return m, fetchStatsCmd
			}

		case "s":
			m.sort = (m.sort + 1) % sortModeCount
			m.scroll = 0

		case "down", "j":
			if m.snapshot != nil && m.scroll < len(m.snapshot.VMs)-1 {
				m.scroll++
			}

		case "up", "k":
			if m.scroll > 0 {
				m.scroll--
			}

		case "home", "g":
			m.scroll = 0
		}

	case statsMsg:
		m.loading = false
		m.err = msg.err

		if msg.err == nil {
			m.snapshot = msg.snapshot
		}

		return m, tea.Tick(m.opts.interval, func(time.Time) tea.Msg {
			return tickMsg{}
		})

	case tickMsg:
		m.loading = true
		return m, fetchStatsCmd
	}

	return m, nil
}

func (m dashboardModel) View() string {
	if m.snapshot == nil {
		if m.err != nil {
			return styleCrit.Render("hyve: "+m.err.Error()) +
				"\n\nretrying every " + m.opts.interval.String() + " · q quit\n"
		}

		return "Loading statistics from hyved...\n"
	}

	view := renderDashboard(m.snapshot, m.opts, m.width, m.height, m.sort, m.scroll)

	if m.err != nil {
		view += "\n" + styleCrit.Render("update failed: "+m.err.Error())
	}

	return view
}

// ---------------------------------------------------------------------------
// Rendering

type level int

const (
	levelOK level = iota
	levelWarn
	levelCrit
)

var (
	styleTitle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#F5A623"))
	styleSection = lipgloss.NewStyle().Bold(true).Underline(true)
	styleDim     = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	styleHeader  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("8"))
	styleOK      = lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	styleWarn    = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	styleCrit    = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
)

func (o dashboardOptions) level(percent float64) level {
	switch {
	case percent >= o.crit:
		return levelCrit
	case percent >= o.warn:
		return levelWarn
	default:
		return levelOK
	}
}

func (l level) style() lipgloss.Style {
	switch l {
	case levelCrit:
		return styleCrit
	case levelWarn:
		return styleWarn
	default:
		return styleOK
	}
}

func (l level) label() string {
	switch l {
	case levelCrit:
		return "CRIT"
	case levelWarn:
		return "WARN"
	default:
		return "OK"
	}
}

// bar renders a usage bar of the given width coloured by level.
func (o dashboardOptions) bar(percent float64, width int) string {
	if width < 1 {
		return ""
	}

	filled := int(percent/100*float64(width) + 0.5)
	filled = max(0, min(width, filled))

	return o.level(percent).style().Render(strings.Repeat("█", filled)) +
		styleDim.Render(strings.Repeat("░", width-filled))
}

func (o dashboardOptions) percent(percent float64) string {
	return o.level(percent).style().Render(fmt.Sprintf("%5.1f%%", percent))
}

func humanBytes(b uint64) string {
	const unit = 1024

	if b < unit {
		return fmt.Sprintf("%d B", b)
	}

	div, exp := uint64(unit), 0

	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}

	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTP"[exp])
}

func humanDuration(seconds uint64) string {
	d := seconds / 86400
	h := seconds % 86400 / 3600
	m := seconds % 3600 / 60

	switch {
	case d > 0:
		return fmt.Sprintf("%dd %dh", d, h)
	case h > 0:
		return fmt.Sprintf("%dh %dm", h, m)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// padRight pads s (which may contain ANSI sequences) to width cells.
func padRight(s string, width int) string {
	if w := lipgloss.Width(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}

	return s
}

func truncate(s string, width int) string {
	if width <= 0 {
		return ""
	}

	runes := []rune(s)
	if len(runes) <= width {
		return s
	}

	if width == 1 {
		return "…"
	}

	return string(runes[:width-1]) + "…"
}

// vmUsage holds the derived per-VM utilisation figures.
type vmUsage struct {
	cpu float64

	mem      float64
	memUsed  uint64
	memTotal uint64
	memGuest bool

	disk      float64
	diskLabel string
	diskGuest bool

	imageAlloc   uint64
	imageVirtual uint64
}

func usageOf(vm stats.VM) vmUsage {
	u := vmUsage{cpu: vm.CPUPercent}

	if vm.GuestMemTotal > 0 {
		u.memGuest = true
		u.memUsed = vm.GuestMemUsed()
		u.memTotal = vm.GuestMemTotal
	} else {
		u.memUsed = vm.MemRSS
		u.memTotal = vm.MemConfigured
	}

	u.mem = stats.Percent(u.memUsed, u.memTotal)

	for _, disk := range vm.Disks {
		u.imageAlloc += disk.Allocated
		u.imageVirtual += disk.Virtual
	}

	// Prefer the fullest guest filesystem; fall back to how much of the
	// virtual disk size the images occupy on the host.
	for _, fs := range vm.GuestFS {
		if p := fs.UsedPercent(); !u.diskGuest || p > u.disk {
			u.disk = p
			u.diskLabel = fs.Path
			u.diskGuest = true
		}
	}

	if !u.diskGuest {
		u.disk = stats.Percent(u.imageAlloc, u.imageVirtual)
		u.diskLabel = "image"
	}

	return u
}

// pressure is the highest utilisation of a VM, used for sorting.
func (u vmUsage) pressure() float64 {
	p := u.cpu

	if u.memGuest {
		p = max(p, u.mem)
	}

	return max(p, u.disk)
}

type alert struct {
	level   level
	subject string
	message string
}

func (o dashboardOptions) collectAlerts(s *stats.Snapshot) []alert {
	var alerts []alert

	add := func(percent float64, subject, format string, args ...any) {
		if l := o.level(percent); l > levelOK {
			alerts = append(alerts, alert{
				level:   l,
				subject: subject,
				message: fmt.Sprintf(format, args...),
			})
		}
	}

	h := s.Host

	add(h.CPUPercent, "host", "CPU at %.0f%%", h.CPUPercent)

	memPercent := stats.Percent(h.MemUsed(), h.MemTotal)
	add(memPercent, "host", "memory at %.0f%% (%s free)", memPercent, humanBytes(h.MemAvailable))

	swapPercent := stats.Percent(h.SwapUsed(), h.SwapTotal)
	add(swapPercent, "host", "swap at %.0f%%", swapPercent)

	storagePercent := h.Storage.UsedPercent()
	add(storagePercent, "host", "storage %s at %.0f%% (%s free)",
		h.Storage.Path, storagePercent, humanBytes(h.Storage.Free))

	if h.MemTotal > 0 && h.MemAllocated > h.MemTotal {
		alerts = append(alerts, alert{
			level:   levelWarn,
			subject: "host",
			message: fmt.Sprintf("memory overcommitted: running VMs have %s of %s",
				humanBytes(h.MemAllocated), humanBytes(h.MemTotal)),
		})
	}

	// Thin-provisioned images may still grow by virtual - allocated.
	var growth uint64

	for _, vm := range s.VMs {
		for _, disk := range vm.Disks {
			if disk.Virtual > disk.Allocated {
				growth += disk.Virtual - disk.Allocated
			}
		}
	}

	if h.Storage.Total > 0 && growth > h.Storage.Free {
		alerts = append(alerts, alert{
			level:   levelWarn,
			subject: "host",
			message: fmt.Sprintf("disk images can still grow by %s but only %s is free",
				humanBytes(growth), humanBytes(h.Storage.Free)),
		})
	}

	for _, vm := range s.VMs {
		if vm.State != "running" {
			continue
		}

		u := usageOf(vm)

		add(u.cpu, vm.Name, "CPU at %.0f%% of %d vCPU", u.cpu, vm.VCPUs)

		// Host RSS close to the configured size is normal for a VM, so only
		// alert on memory reported from inside the guest.
		if u.memGuest {
			add(u.mem, vm.Name, "guest memory at %.0f%% (%s / %s)",
				u.mem, humanBytes(u.memUsed), humanBytes(u.memTotal))
		}

		for _, fs := range vm.GuestFS {
			p := fs.UsedPercent()
			add(p, vm.Name, "filesystem %s at %.0f%% (%s free)", fs.Path, p, humanBytes(fs.Free))
		}
	}

	sort.SliceStable(alerts, func(i, j int) bool {
		return alerts[i].level > alerts[j].level
	})

	return alerts
}

func sortVMs(vms []stats.VM, mode sortMode) []stats.VM {
	sorted := append([]stats.VM(nil), vms...)

	type keyed struct {
		vm    stats.VM
		usage vmUsage
	}

	items := make([]keyed, len(sorted))
	for i, vm := range sorted {
		items[i] = keyed{vm: vm, usage: usageOf(vm)}
	}

	running := func(vm stats.VM) bool { return vm.State == "running" }

	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i], items[j]

		if mode != sortByName && running(a.vm) != running(b.vm) {
			return running(a.vm)
		}

		var ka, kb float64

		switch mode {
		case sortByName:
			return a.vm.Name < b.vm.Name
		case sortByCPU:
			ka, kb = a.usage.cpu, b.usage.cpu
		case sortByMemory:
			ka, kb = a.usage.mem, b.usage.mem
		case sortByDisk:
			ka, kb = a.usage.disk, b.usage.disk
		default:
			ka, kb = a.usage.pressure(), b.usage.pressure()
		}

		if ka != kb {
			return ka > kb
		}

		return a.vm.Name < b.vm.Name
	})

	for i := range items {
		sorted[i] = items[i].vm
	}

	return sorted
}

type vmTableLayout struct {
	bar        int // width of a usage bar
	usage      int // bar + " " + percentage
	memDetail  int // width of "used/total" after the memory bar
	diskDetail int // width of the mountpoint after the disk bar
	images     bool
}

// tableLayout fits the VM table into the terminal width by shrinking the
// bars first and then dropping optional detail columns.
func tableLayout(width, nameWidth int) vmTableLayout {
	const (
		pctWidth    = 8 // " 100.0% "
		imagesWidth = 2 + 19
	)

	fixed := 2 + nameWidth + 1 + 8 + 1 + 4 + 2 + 2 // separators included

	layout := vmTableLayout{memDetail: 19, diskDetail: 12, images: true}

	fit := func() bool {
		rest := width - fixed - layout.memDetail - layout.diskDetail
		if layout.images {
			rest -= imagesWidth
		}

		layout.bar = min(12, rest/3-pctWidth)

		return layout.bar >= 5
	}

	switch {
	case fit():
	case func() bool { layout.images = false; return fit() }():
	case func() bool { layout.diskDetail = 0; return fit() }():
	default:
		layout.memDetail = 0
		fit()
		layout.bar = max(3, layout.bar)
	}

	layout.usage = layout.bar + pctWidth

	return layout
}

func renderDashboard(
	s *stats.Snapshot,
	opts dashboardOptions,
	width, height int,
	mode sortMode,
	scroll int,
) string {
	if width <= 0 {
		width = 100
	}

	var lines []string

	h := s.Host

	// Title
	title := styleTitle.Render("HYVE dashboard")
	info := fmt.Sprintf(" %s · up %s · %d/%d VMs running",
		h.Hostname, humanDuration(h.Uptime), h.RunningVMs, h.DefinedVMs)
	clock := s.Time.Local().Format("15:04:05")
	gap := width - lipgloss.Width(title) - len(info) - len(clock)
	lines = append(lines, title+styleDim.Render(info)+strings.Repeat(" ", max(1, gap))+clock)
	lines = append(lines, "")

	// Host section
	barWidth := max(10, min(30, width-60))

	hostRow := func(name string, percent float64, detail string) string {
		return fmt.Sprintf("  %-9s %s %s  %s",
			name, opts.bar(percent, barWidth), opts.percent(percent), styleDim.Render(detail))
	}

	lines = append(lines, styleSection.Render("HOST"))
	lines = append(lines, hostRow("CPU", h.CPUPercent,
		fmt.Sprintf("%d cores · load %.2f %.2f %.2f", h.CPUCores, h.Load[0], h.Load[1], h.Load[2])))
	lines = append(lines, hostRow("Memory", stats.Percent(h.MemUsed(), h.MemTotal),
		fmt.Sprintf("%s / %s", humanBytes(h.MemUsed()), humanBytes(h.MemTotal))))

	if h.SwapTotal > 0 {
		lines = append(lines, hostRow("Swap", stats.Percent(h.SwapUsed(), h.SwapTotal),
			fmt.Sprintf("%s / %s", humanBytes(h.SwapUsed()), humanBytes(h.SwapTotal))))
	}

	lines = append(lines, hostRow("Storage", h.Storage.UsedPercent(),
		fmt.Sprintf("%s / %s free · %s", humanBytes(h.Storage.Free),
			humanBytes(h.Storage.Used+h.Storage.Free), h.Storage.Path)))

	// Allocation / overcommit
	alloc := func(label string, used, total float64, text string) string {
		p := 0.0
		if total > 0 {
			p = used / total * 100
		}

		style := styleDim
		if p > 100 {
			style = styleWarn
		}

		return style.Render(fmt.Sprintf("%s %s (%.0f%%)", label, text, p))
	}

	lines = append(lines, fmt.Sprintf("  %-9s %s  %s  %s", "Allocated",
		alloc("vCPU", float64(h.VCPUsAllocated), float64(h.CPUCores),
			fmt.Sprintf("%d/%d", h.VCPUsAllocated, h.CPUCores)),
		alloc("RAM", float64(h.MemAllocated), float64(h.MemTotal),
			humanBytes(h.MemAllocated)+"/"+humanBytes(h.MemTotal)),
		alloc("Disk", float64(h.DiskProvisioned), float64(h.Storage.Used+h.Storage.Free),
			humanBytes(h.DiskProvisioned)+" provisioned"),
	))
	lines = append(lines, "")

	// Alerts
	alerts := opts.collectAlerts(s)

	if len(alerts) == 0 {
		lines = append(lines, styleSection.Render("ALERTS")+"  "+
			styleOK.Render(fmt.Sprintf("✔ everything below %.0f%%", opts.warn)))
	} else {
		lines = append(lines, styleSection.Render(fmt.Sprintf("ALERTS (%d)", len(alerts))))

		maxAlerts := len(alerts)
		if height > 0 {
			// Keep room for the VM table.
			maxAlerts = max(3, min(maxAlerts, (height-len(lines)-8)/2))
		}

		for i, a := range alerts {
			if i >= maxAlerts {
				lines = append(lines, styleDim.Render(fmt.Sprintf("  … %d more", len(alerts)-maxAlerts)))
				break
			}

			icon := "▲"
			if a.level == levelCrit {
				icon = "✖"
			}

			lines = append(lines, fmt.Sprintf("  %s %-14s %s",
				a.level.style().Render(icon+" "+a.level.label()),
				truncate(a.subject, 14), a.message))
		}
	}

	lines = append(lines, "")

	// VM table
	lines = append(lines, styleSection.Render("VMS")+styleDim.Render(fmt.Sprintf("  sorted by %s", mode)))

	nameWidth := 12
	for _, vm := range s.VMs {
		nameWidth = max(nameWidth, min(24, len([]rune(vm.Name))))
	}

	layout := tableLayout(width, nameWidth)

	header := "  " + padRight("NAME", nameWidth) + " " + padRight("STATE", 8) + " vCPU  " +
		padRight("CPU", layout.usage) + " " +
		padRight("MEMORY", layout.usage+layout.memDetail) + " " +
		padRight("DISK", layout.usage+layout.diskDetail)

	if layout.images {
		header += "  IMAGES"
	}

	lines = append(lines, styleHeader.Render(strings.TrimRight(header, " ")))

	vms := sortVMs(s.VMs, mode)

	var rows []string

	for _, vm := range vms {
		u := usageOf(vm)
		running := vm.State == "running"

		stateStyle := styleDim

		switch vm.State {
		case "running":
			stateStyle = styleOK
		case "exited":
			stateStyle = styleCrit
		case "starting", "stopping":
			stateStyle = styleWarn
		}

		// cell renders a usage bar plus an optional detail text.
		cell := func(percent float64, detail string, detailWidth int) string {
			w := layout.usage + detailWidth
			if !running {
				return padRight(styleDim.Render("-"), w)
			}

			text := opts.bar(percent, layout.bar) + " " + opts.percent(percent)
			if detailWidth > 0 {
				text += " " + styleDim.Render(truncate(detail, detailWidth-1))
			}

			return padRight(text, w)
		}

		memDetail := humanBytes(u.memUsed) + "/" + humanBytes(u.memTotal)
		if !u.memGuest {
			memDetail += "*"
		}

		memCell := cell(u.mem, memDetail, layout.memDetail)
		if !running {
			memCell = padRight(styleDim.Render(humanBytes(u.memTotal)), layout.usage+layout.memDetail)
		}

		row := "  " + padRight(truncate(vm.Name, nameWidth), nameWidth) + " " +
			stateStyle.Render(padRight(truncate(vm.State, 8), 8)) + " " +
			fmt.Sprintf("%4d", vm.VCPUs) + "  " +
			cell(u.cpu, "", 0) + " " +
			memCell + " " +
			cell(u.disk, u.diskLabel, layout.diskDetail)

		if layout.images {
			row += "  " + styleDim.Render(humanBytes(u.imageAlloc)+"/"+humanBytes(u.imageVirtual))
		}

		rows = append(rows, strings.TrimRight(row, " "))
	}

	if len(rows) == 0 {
		rows = append(rows, styleDim.Render("  No VMs defined."))
	}

	footer := []string{
		"",
		styleDim.Render(fmt.Sprintf(
			"  * host RSS (no guest balloon stats) · warn ≥%.0f%% crit ≥%.0f%% · refresh %s",
			opts.warn, opts.crit, opts.interval)),
		styleDim.Render("  q quit · r refresh · s sort · ↑/↓ scroll"),
	}

	// Scroll the VM list if it does not fit.
	if height > 0 {
		available := height - len(lines) - len(footer)
		if available < 1 {
			available = 1
		}

		if len(rows) > available {
			maxScroll := len(rows) - available
			scroll = max(0, min(scroll, maxScroll))
			rows = rows[scroll : scroll+available]
		}
	}

	lines = append(lines, rows...)
	lines = append(lines, footer...)

	// Never wrap: wrapped lines would break the layout of the alt screen.
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "…")
	}

	return strings.Join(lines, "\n")
}
