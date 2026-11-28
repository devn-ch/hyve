package stats

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Guest queries run in the background and are cached, so an unresponsive
// guest agent never delays a snapshot. Filesystems change slowly.
const (
	guestFSRefreshInterval  = 15 * time.Second
	guestMemRefreshInterval = 2 * time.Second
)

// GuestMemory is the memory usage reported from inside a guest.
type GuestMemory struct {
	Total     uint64
	Available uint64
}

// VMSource is the information hyved knows about a VM that is needed to
// collect its usage.
type VMSource struct {
	Name   string
	State  string
	VCPUs  int
	Memory string
	// PID of the QEMU process, 0 if the VM is not running.
	PID int
	// Disks are absolute paths to the disk images.
	Disks []string
	// GuestFS queries the guest agent; nil if not available.
	GuestFS func() ([]Filesystem, error)
	// GuestMemory queries guest memory statistics; nil if not available.
	GuestMemory func() (GuestMemory, error)
}

type processSample struct {
	ticks uint64
	at    time.Time
}

// cachedQuery holds the last result of a background query.
type cachedQuery struct {
	value    any
	err      error
	at       time.Time
	inFlight bool
	used     bool
}

// Collector builds Snapshots. CPU usage is computed from the difference
// to the previous call, so a Collector should be long-lived.
type Collector struct {
	Proc     Proc
	StateDir string

	mu       sync.Mutex
	prevCPU  CPUTimes
	prevAt   time.Time
	lastHost float64
	procs    map[int]processSample
	lastVM   map[int]float64
	queries  map[string]*cachedQuery
}

// NewCollector creates a Collector for the given VM state directory.
func NewCollector(stateDir string) *Collector {
	return &Collector{
		StateDir: stateDir,
		procs:    make(map[int]processSample),
		lastVM:   make(map[int]float64),
		queries:  make(map[string]*cachedQuery),
	}
}

// Collect gathers host and VM statistics.
func (c *Collector) Collect(vms []VMSource) Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := time.Now()

	// Without a previous sample there is nothing to compare against;
	// take a short baseline so the first snapshot already shows CPU usage.
	if c.prevAt.IsZero() {
		c.sampleCPU(vms, now)
		time.Sleep(minSampleInterval)
		now = time.Now()
	}

	snapshot := Snapshot{Time: now}
	host := &snapshot.Host

	host.Hostname, _ = os.Hostname()
	host.Uptime, _ = c.Proc.Uptime()
	host.Load, _ = c.Proc.LoadAvg()

	if mem, err := c.Proc.MemInfo(); err == nil {
		host.MemTotal = mem.Total
		host.MemAvailable = mem.Available
		host.SwapTotal = mem.SwapTotal
		host.SwapFree = mem.SwapFree
	}

	if fs, err := StatFS(c.storagePath()); err == nil {
		host.Storage = fs
	} else {
		host.Storage.Path = c.StateDir
	}

	host.CPUCores, host.CPUPercent = c.hostCPU(now)

	seen := make(map[int]bool)

	for _, source := range vms {
		vm := VM{
			Name:  source.Name,
			State: source.State,
			VCPUs: source.VCPUs,
		}

		vm.MemConfigured, _ = ParseSize(source.Memory, 1<<20)

		host.DefinedVMs++

		for _, path := range source.Disks {
			disk, err := DiskImage(path)
			if err != nil {
				disk = Disk{Path: path}
			}

			vm.Disks = append(vm.Disks, disk)
			host.DiskProvisioned += disk.Virtual
		}

		if source.PID > 0 {
			seen[source.PID] = true

			host.RunningVMs++
			host.VCPUsAllocated += source.VCPUs
			host.MemAllocated += vm.MemConfigured

			vm.CPUPercent = c.processCPU(source.PID, source.VCPUs, now)
			vm.MemRSS, _ = c.Proc.ProcessRSS(source.PID)

			if source.GuestMemory != nil {
				value, _ := c.cached(source.Name+"/mem", guestMemRefreshInterval, now,
					func() (any, error) { return source.GuestMemory() })

				if mem, ok := value.(GuestMemory); ok {
					vm.GuestMemTotal = mem.Total
					vm.GuestMemAvailable = mem.Available
				}
			}

			if source.GuestFS != nil {
				value, err := c.cached(source.Name+"/fs", guestFSRefreshInterval, now,
					func() (any, error) { return source.GuestFS() })

				if fs, ok := value.([]Filesystem); ok {
					vm.GuestFS = fs
				}

				if err != nil {
					vm.GuestError = err.Error()
				}
			}
		}

		snapshot.VMs = append(snapshot.VMs, vm)
	}

	// Forget processes and guests that are gone.
	for pid := range c.procs {
		if !seen[pid] {
			delete(c.procs, pid)
			delete(c.lastVM, pid)
		}
	}

	for key, query := range c.queries {
		if !query.used && !query.inFlight {
			delete(c.queries, key)
		}

		query.used = false
	}

	return snapshot
}

// storagePath returns the state directory, or its closest existing parent.
func (c *Collector) storagePath() string {
	path := filepath.Clean(c.StateDir)

	for {
		if _, err := os.Stat(path); err == nil {
			return path
		}

		parent := filepath.Dir(path)
		if parent == path {
			return path
		}

		path = parent
	}
}

func (c *Collector) sampleCPU(vms []VMSource, now time.Time) {
	if times, _, err := c.Proc.CPU(); err == nil {
		c.prevCPU = times
		c.prevAt = now
	}

	for _, source := range vms {
		if source.PID <= 0 {
			continue
		}

		if ticks, err := c.Proc.ProcessCPUTicks(source.PID); err == nil {
			c.procs[source.PID] = processSample{ticks: ticks, at: now}
		}
	}
}

// minSampleInterval avoids noisy values when several clients poll at once.
const minSampleInterval = 500 * time.Millisecond

func (c *Collector) hostCPU(now time.Time) (int, float64) {
	times, cores, err := c.Proc.CPU()
	if err != nil {
		return 0, 0
	}

	if !c.prevAt.IsZero() && now.Sub(c.prevAt) < minSampleInterval {
		return cores, c.lastHost
	}

	if !c.prevAt.IsZero() {
		c.lastHost = CPUPercent(c.prevCPU, times)
	}

	c.prevCPU = times
	c.prevAt = now

	return cores, c.lastHost
}

func (c *Collector) processCPU(pid, vcpus int, now time.Time) float64 {
	ticks, err := c.Proc.ProcessCPUTicks(pid)
	if err != nil {
		return 0
	}

	prev, ok := c.procs[pid]
	if ok && now.Sub(prev.at) < minSampleInterval {
		return c.lastVM[pid]
	}

	c.procs[pid] = processSample{ticks: ticks, at: now}

	if !ok || ticks < prev.ticks {
		return 0
	}

	elapsed := now.Sub(prev.at).Seconds()
	if elapsed <= 0 {
		return c.lastVM[pid]
	}

	if vcpus < 1 {
		vcpus = 1
	}

	cpuSeconds := float64(ticks-prev.ticks) / clockTicks
	percent := cpuSeconds / elapsed / float64(vcpus) * 100

	c.lastVM[pid] = percent

	return percent
}

// cached returns the last result of query stored under key and starts a
// background refresh when it is older than interval. Must be called with
// c.mu held.
func (c *Collector) cached(
	key string,
	interval time.Duration,
	now time.Time,
	query func() (any, error),
) (any, error) {
	entry, ok := c.queries[key]
	if !ok {
		entry = &cachedQuery{}
		c.queries[key] = entry
	}

	entry.used = true

	if !entry.inFlight && now.Sub(entry.at) >= interval {
		entry.inFlight = true

		go func() {
			value, err := query()

			c.mu.Lock()
			defer c.mu.Unlock()

			entry.value = value
			entry.err = err
			entry.at = time.Now()
			entry.inFlight = false
		}()
	}

	return entry.value, entry.err
}
