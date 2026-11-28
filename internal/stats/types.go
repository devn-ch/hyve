// Package stats contains the resource usage snapshot that hyved reports
// to clients (e.g. "hyve dashboard") and the helpers used to collect it.
package stats

import "time"

// Snapshot is the payload of the "stats" command.
type Snapshot struct {
	Time time.Time `json:"time"`
	Host Host      `json:"host"`
	VMs  []VM      `json:"vms"`
}

// Host describes the resource usage of the machine running hyved.
type Host struct {
	Hostname string `json:"hostname"`
	Uptime   uint64 `json:"uptime_seconds"`

	CPUCores   int        `json:"cpu_cores"`
	CPUPercent float64    `json:"cpu_percent"`
	Load       [3]float64 `json:"load"`

	MemTotal     uint64 `json:"mem_total"`
	MemAvailable uint64 `json:"mem_available"`
	SwapTotal    uint64 `json:"swap_total"`
	SwapFree     uint64 `json:"swap_free"`

	// Storage is the filesystem holding the VM state directory.
	Storage Filesystem `json:"storage"`

	// Sum of resources allocated to VMs, used to show overcommitment.
	VCPUsAllocated  int    `json:"vcpus_allocated"`
	MemAllocated    uint64 `json:"mem_allocated"`
	DiskProvisioned uint64 `json:"disk_provisioned"`
	RunningVMs      int    `json:"running_vms"`
	DefinedVMs      int    `json:"defined_vms"`
}

// MemUsed returns the used memory (total minus available).
func (h Host) MemUsed() uint64 {
	if h.MemAvailable > h.MemTotal {
		return 0
	}

	return h.MemTotal - h.MemAvailable
}

// SwapUsed returns the used swap space.
func (h Host) SwapUsed() uint64 {
	if h.SwapFree > h.SwapTotal {
		return 0
	}

	return h.SwapTotal - h.SwapFree
}

// Filesystem describes the usage of a mounted filesystem.
type Filesystem struct {
	Path  string `json:"path"`
	Total uint64 `json:"total"`
	Used  uint64 `json:"used"`
	Free  uint64 `json:"free"`
}

// UsedPercent returns the usage like df does: used / (used + available).
func (f Filesystem) UsedPercent() float64 {
	return Percent(f.Used, f.Used+f.Free)
}

// VM describes the resource usage of a single virtual machine.
type VM struct {
	Name  string `json:"name"`
	State string `json:"state"`

	VCPUs int `json:"vcpus"`
	// CPUPercent is relative to the allocated vCPUs (100 = all vCPUs busy).
	CPUPercent float64 `json:"cpu_percent"`

	// MemConfigured is the guest RAM size, MemRSS the host memory
	// currently used by the QEMU process.
	MemConfigured uint64 `json:"mem_configured"`
	MemRSS        uint64 `json:"mem_rss"`

	// Guest memory as reported by the balloon driver (0 if unknown).
	GuestMemTotal     uint64 `json:"guest_mem_total,omitempty"`
	GuestMemAvailable uint64 `json:"guest_mem_available,omitempty"`

	Disks []Disk `json:"disks,omitempty"`

	// GuestFS is reported by the QEMU guest agent, if available.
	GuestFS    []Filesystem `json:"guest_fs,omitempty"`
	GuestError string       `json:"guest_error,omitempty"`
}

// GuestMemUsed returns the memory used inside the guest.
func (v VM) GuestMemUsed() uint64 {
	if v.GuestMemAvailable > v.GuestMemTotal {
		return 0
	}

	return v.GuestMemTotal - v.GuestMemAvailable
}

// Disk describes a VM disk image on the host.
type Disk struct {
	Path string `json:"path"`
	// Virtual is the size the guest sees, Allocated the space the image
	// currently occupies on the host filesystem.
	Virtual   uint64 `json:"virtual"`
	Allocated uint64 `json:"allocated"`
}

// Percent returns used/total in percent, or 0 if total is 0.
func Percent(used, total uint64) float64 {
	if total == 0 {
		return 0
	}

	return float64(used) / float64(total) * 100
}
