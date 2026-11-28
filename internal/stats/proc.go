package stats

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// clockTicks is USER_HZ, which is 100 on all Linux architectures we target.
const clockTicks = 100

// CPUTimes is an aggregated line of /proc/stat.
type CPUTimes struct {
	Idle  uint64
	Total uint64
}

// Proc reads kernel statistics from a procfs mount. Root defaults to /proc
// and can be replaced in tests.
type Proc struct {
	Root string
}

func (p Proc) path(elem ...string) string {
	root := p.Root
	if root == "" {
		root = "/proc"
	}

	return filepath.Join(append([]string{root}, elem...)...)
}

// CPU returns the aggregated CPU times and the number of CPU cores.
func (p Proc) CPU() (CPUTimes, int, error) {
	file, err := os.Open(p.path("stat"))
	if err != nil {
		return CPUTimes{}, 0, err
	}
	defer file.Close()

	var (
		times CPUTimes
		cores int
		found bool
	)

	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 5 || !strings.HasPrefix(fields[0], "cpu") {
			continue
		}

		if fields[0] != "cpu" {
			cores++
			continue
		}

		found = true

		// user nice system idle iowait irq softirq steal guest guest_nice
		// guest and guest_nice are already included in user and nice.
		for i, field := range fields[1:] {
			if i >= 8 {
				break
			}

			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return CPUTimes{}, 0, fmt.Errorf("parse /proc/stat: %w", err)
			}

			times.Total += value

			if i == 3 || i == 4 { // idle, iowait
				times.Idle += value
			}
		}
	}

	if err := scanner.Err(); err != nil {
		return CPUTimes{}, 0, err
	}

	if !found {
		return CPUTimes{}, 0, fmt.Errorf("no cpu line in /proc/stat")
	}

	return times, cores, nil
}

// CPUPercent computes the busy percentage between two samples.
func CPUPercent(prev, cur CPUTimes) float64 {
	if cur.Total <= prev.Total {
		return 0
	}

	total := cur.Total - prev.Total

	var idle uint64
	if cur.Idle > prev.Idle {
		idle = cur.Idle - prev.Idle
	}

	if idle > total {
		return 0
	}

	return float64(total-idle) / float64(total) * 100
}

// MemInfo holds the relevant fields of /proc/meminfo in bytes.
type MemInfo struct {
	Total     uint64
	Available uint64
	SwapTotal uint64
	SwapFree  uint64
}

// MemInfo parses /proc/meminfo.
func (p Proc) MemInfo() (MemInfo, error) {
	file, err := os.Open(p.path("meminfo"))
	if err != nil {
		return MemInfo{}, err
	}
	defer file.Close()

	var info MemInfo

	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		key, value, ok := parseKB(scanner.Text())
		if !ok {
			continue
		}

		switch key {
		case "MemTotal":
			info.Total = value
		case "MemAvailable":
			info.Available = value
		case "SwapTotal":
			info.SwapTotal = value
		case "SwapFree":
			info.SwapFree = value
		}
	}

	return info, scanner.Err()
}

// parseKB parses lines like "MemTotal:   16318420 kB".
func parseKB(line string) (string, uint64, bool) {
	key, rest, ok := strings.Cut(line, ":")
	if !ok {
		return "", 0, false
	}

	fields := strings.Fields(rest)
	if len(fields) == 0 {
		return "", 0, false
	}

	value, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil {
		return "", 0, false
	}

	if len(fields) > 1 && strings.EqualFold(fields[1], "kB") {
		value *= 1024
	}

	return key, value, true
}

// LoadAvg parses /proc/loadavg.
func (p Proc) LoadAvg() ([3]float64, error) {
	var load [3]float64

	data, err := os.ReadFile(p.path("loadavg"))
	if err != nil {
		return load, err
	}

	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return load, fmt.Errorf("unexpected /proc/loadavg format")
	}

	for i := 0; i < 3; i++ {
		load[i], err = strconv.ParseFloat(fields[i], 64)
		if err != nil {
			return load, fmt.Errorf("parse /proc/loadavg: %w", err)
		}
	}

	return load, nil
}

// Uptime returns the system uptime in seconds.
func (p Proc) Uptime() (uint64, error) {
	data, err := os.ReadFile(p.path("uptime"))
	if err != nil {
		return 0, err
	}

	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return 0, fmt.Errorf("unexpected /proc/uptime format")
	}

	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return 0, err
	}

	return uint64(value), nil
}

// ProcessCPUTicks returns utime+stime of a process in clock ticks.
func (p Proc) ProcessCPUTicks(pid int) (uint64, error) {
	data, err := os.ReadFile(p.path(strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}

	// The command name is wrapped in parentheses and may contain spaces,
	// so parse from the last ')'.
	text := string(data)

	end := strings.LastIndexByte(text, ')')
	if end < 0 {
		return 0, fmt.Errorf("unexpected stat format for pid %d", pid)
	}

	// Fields after ')': state(3) ppid(4) ... utime(14) stime(15)
	fields := strings.Fields(text[end+1:])
	if len(fields) < 13 {
		return 0, fmt.Errorf("unexpected stat format for pid %d", pid)
	}

	utime, err := strconv.ParseUint(fields[11], 10, 64)
	if err != nil {
		return 0, err
	}

	stime, err := strconv.ParseUint(fields[12], 10, 64)
	if err != nil {
		return 0, err
	}

	return utime + stime, nil
}

// ProcessRSS returns the resident set size of a process in bytes.
func (p Proc) ProcessRSS(pid int) (uint64, error) {
	file, err := os.Open(p.path(strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		key, value, ok := parseKB(scanner.Text())
		if ok && key == "VmRSS" {
			return value, nil
		}
	}

	if err := scanner.Err(); err != nil {
		return 0, err
	}

	return 0, fmt.Errorf("VmRSS not found for pid %d", pid)
}

// ParseSize parses QEMU style sizes like "512M", "2G", "1.5T" or "4GiB".
// A plain number is interpreted with defaultUnit (QEMU uses MiB for -m).
func ParseSize(value string, defaultUnit uint64) (uint64, error) {
	number := strings.ToUpper(strings.TrimSpace(value))
	if number == "" {
		return 0, fmt.Errorf("empty size")
	}

	multiplier := defaultUnit

	explicitBytes := false
	switch {
	case strings.HasSuffix(number, "IB"):
		number = strings.TrimSuffix(number, "IB")
	case strings.HasSuffix(number, "B"):
		number = strings.TrimSuffix(number, "B")
		explicitBytes = true
	}

	units := map[byte]uint64{
		'K': 1 << 10,
		'M': 1 << 20,
		'G': 1 << 30,
		'T': 1 << 40,
	}

	if number != "" {
		if unit, ok := units[number[len(number)-1]]; ok {
			multiplier = unit
			number = number[:len(number)-1]
		} else if explicitBytes {
			multiplier = 1
		}
	}

	parsed, err := strconv.ParseFloat(strings.TrimSpace(number), 64)
	if err != nil || parsed < 0 {
		return 0, fmt.Errorf("invalid size %q", value)
	}

	return uint64(parsed * float64(multiplier)), nil
}

// DiskImage returns the virtual and allocated size of a disk image.
// For qcow2 images the virtual size is read from the image header,
// for raw images it equals the file size.
func DiskImage(path string) (Disk, error) {
	disk := Disk{Path: path}

	info, err := os.Stat(path)
	if err != nil {
		return disk, err
	}

	disk.Virtual = uint64(info.Size())
	disk.Allocated = allocatedBytes(info)

	file, err := os.Open(path)
	if err != nil {
		return disk, err
	}
	defer file.Close()

	header := make([]byte, 32)
	if _, err := io.ReadFull(file, header); err != nil {
		// Too small to be qcow2, treat as raw.
		return disk, nil
	}

	if string(header[:4]) == "QFI\xfb" {
		disk.Virtual = binary.BigEndian.Uint64(header[24:32])
	}

	return disk, nil
}
