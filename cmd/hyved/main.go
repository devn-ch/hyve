package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/devn-ch/hyve/internal/launcher"
	"github.com/devn-ch/hyve/internal/network"
	"github.com/devn-ch/hyve/internal/qemu"
	"github.com/devn-ch/hyve/internal/stats"
	"github.com/devn-ch/hyve/internal/vm"
)

const (
	socketPath = "/run/hyve/hyved.sock"
	qmpDir     = "/run/hyve/qmp"
	qgaDir     = "/run/hyve/qga"
	consoleDir = "/run/hyve/console"
)

type Request struct {
	Command string      `json:"command"`
	Config  qemu.Config `json:"config"`
	Force   bool        `json:"force,omitempty"`
}

type Response struct {
	OK            bool    `json:"ok"`
	Error         string  `json:"error,omitempty"`
	ConsoleSocket string  `json:"console_socket,omitempty"`
	Info          *VMInfo `json:"info,omitempty"`
}

type VMInfo struct {
	Name       string                       `json:"name"`
	State      vm.State                     `json:"state"`
	CPUs       int                          `json:"cpus"`
	Memory     string                       `json:"memory"`
	Network    qemu.NetworkConfig           `json:"network"`
	Interfaces []qemu.GuestNetworkInterface `json:"interfaces,omitempty"`
}

type ListResponse struct {
	OK    bool     `json:"ok"`
	Error string   `json:"error,omitempty"`
	VMs   []VMInfo `json:"vms,omitempty"`
}

type StatsResponse struct {
	OK    bool            `json:"ok"`
	Error string          `json:"error,omitempty"`
	Stats *stats.Snapshot `json:"stats,omitempty"`
}

type managedVM struct {
	info          vm.VM
	qemu          *qemu.QEMU
	qmpSocket     string
	qgaSocket     string
	consoleSocket string
	network       *network.Network
	// cdroms holds the QMP device IDs of the ejectable CD-ROMs.
	cdroms []string
	// done is closed once the QEMU process has exited and its
	// resources have been released.
	done chan struct{}
}

// Stop timeouts. The guest gets stopGracePeriod to shut down after a
// guest agent or ACPI request before QEMU is terminated; each further
// escalation step (QMP quit, SIGKILL) waits stopForcePeriod.
var (
	stopGracePeriod = durationFromEnv("HYVE_STOP_TIMEOUT", 30*time.Second)
	stopForcePeriod = 5 * time.Second
)

func durationFromEnv(key string, fallback time.Duration) time.Duration {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}

	d, err := time.ParseDuration(value)
	if err != nil || d <= 0 {
		log.Printf("invalid %s=%q, using %s", key, value, fallback)
		return fallback
	}

	return d
}

type VMManager struct {
	mu         sync.Mutex
	vms        map[string]*managedVM
	store      *vm.Store
	qmpDir     string
	qgaDir     string
	consoleDir string
	collector  *stats.Collector
	// launcher starts QEMU; nil means as the hyved user.
	launcher launcher.Launcher
}

func NewVMManager(store *vm.Store) *VMManager {
	return &VMManager{
		vms:        make(map[string]*managedVM),
		store:      store,
		collector:  stats.NewCollector(store.BaseDir),
		qmpDir:     qmpDir,
		qgaDir:     qgaDir,
		consoleDir: consoleDir,
	}
}

func (m *VMManager) newQEMU() *qemu.QEMU {
	if m.launcher == nil {
		return qemu.New()
	}

	return qemu.NewWithLauncher(m.launcher)
}

func tapNameForVM(name string) string {
	sum := sha256.Sum256([]byte(name))
	suffix := hex.EncodeToString(sum[:3])

	prefix := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '_' || r == '-' {
			return r
		}

		return '-'
	}, name)

	if len(prefix) > 5 {
		prefix = prefix[:5]
	}

	return "hv-" + prefix + "-" + suffix
}

func (m *VMManager) Start(ctx context.Context, cfg qemu.Config) error {
	// Socket-Pfade aus der Manager-Konfiguration verwenden.
	qmpSocket := filepath.Join(m.qmpDir, cfg.Name+".sock")
	qgaSocket := filepath.Join(m.qgaDir, cfg.Name+".sock")
	consoleSocket := filepath.Join(m.consoleDir, cfg.Name+".sock")

	// Socket-Verzeichnisse anlegen.
	dirs := []struct {
		name string
		path string
	}{
		{name: "QMP", path: m.qmpDir},
		{name: "QGA", path: m.qgaDir},
		{name: "console", path: m.consoleDir},
	}

	for _, dir := range dirs {
		if err := os.MkdirAll(dir.path, 0755); err != nil {
			return fmt.Errorf("create %s directory: %w", dir.name, err)
		}
	}

	// VM-Eintrag reservieren. Ein Neustart ist erst erlaubt, wenn
	// der vorherige QEMU-Prozess beendet und sein Cleanup abgeschlossen ist.
	m.mu.Lock()

	if existing, exists := m.vms[cfg.Name]; exists {
		state := existing.info.State

		switch state {
		case vm.StateStopped, vm.StateExited:
			delete(m.vms, cfg.Name)

		default:
			m.mu.Unlock()
			return fmt.Errorf("VM %q already exists (%s)", cfg.Name, state)
		}
	}

	entry := &managedVM{
		info: vm.VM{
			Name:   cfg.Name,
			State:  vm.StateStarting,
			CPUs:   cfg.CPUs,
			Memory: cfg.Memory,
		},
		qemu:          m.newQEMU(),
		cdroms:        ejectableCDROMs(cfg.Drives),
		qmpSocket:     qmpSocket,
		qgaSocket:     qgaSocket,
		consoleSocket: consoleSocket,
		done:          make(chan struct{}),
	}

	m.vms[cfg.Name] = entry
	m.mu.Unlock()

	// Reservierung nur dann entfernen, wenn sie noch zu diesem
	// Startversuch gehört. So wird kein neuerer Eintrag gelöscht.
	removeEntry := func() {
		m.mu.Lock()
		defer m.mu.Unlock()

		if m.vms[cfg.Name] == entry {
			delete(m.vms, cfg.Name)
		}
	}

	// Veraltete Socket-Dateien früherer Prozesse entfernen.
	for _, socket := range []string{
		qmpSocket,
		qgaSocket,
		consoleSocket,
	} {
		if err := os.Remove(socket); err != nil && !os.IsNotExist(err) {
			removeEntry()
			return fmt.Errorf("remove stale socket %s: %w", socket, err)
		}
	}

	cfg.QMPSocket = qmpSocket
	cfg.QGASocket = qgaSocket
	cfg.ConsoleSocket = consoleSocket

	// prepare Host-site Netzwerk.
	var networkConfig network.Config

	switch cfg.Network.Mode {
	case "", qemu.NetworkNAT:
		networkConfig.Mode = network.ModeNAT

	case qemu.NetworkNone:
		networkConfig.Mode = network.ModeNone

	case qemu.NetworkTAP:
		networkConfig = network.Config{
			Mode:      network.ModeTAP,
			Interface: cfg.Network.Interface,
		}

	case qemu.NetworkBridge:
		networkConfig = network.Config{
			Mode:    network.ModeBridge,
			Bridge:  cfg.Network.Interface,
			TAPName: tapNameForVM(cfg.Name),
		}

	default:
		removeEntry()
		return fmt.Errorf("unsupported network mode %q", cfg.Network.Mode)
	}

	hostNetwork, err := network.CreateNetwork(networkConfig)
	if err != nil {
		removeEntry()
		return fmt.Errorf("prepare network for VM %q: %w", cfg.Name, err)
	}

	entry.network = hostNetwork

	// Im Bridge-Modus verbindet sich QEMU mit dem von HYVE
	// verwalteten TAP-Interface, nicht direkt mit der Bridge.
	qemuConfig := cfg
	if cfg.Network.Mode == qemu.NetworkBridge {
		qemuConfig.Network.Mode = qemu.NetworkTAP
		qemuConfig.Network.Interface = hostNetwork.Interface()
	}

	// QEMU inherits the TAP descriptor hyved opened, so it needs no
	// network privileges itself.
	qemuConfig.Network.TAPFile = hostNetwork.TAPFile()

	if err := entry.qemu.Start(ctx, qemuConfig); err != nil {
		if closeErr := hostNetwork.Close(); closeErr != nil {
			log.Printf("cleanup network for VM %q after start failure: %v",
				cfg.Name, closeErr)
		}

		entry.network = nil
		removeEntry()

		return fmt.Errorf("start QEMU for VM %q: %w", cfg.Name, err)
	}

	// QEMU holds its own copy of the TAP descriptor now.
	if err := hostNetwork.ReleaseTAPFile(); err != nil {
		log.Printf("release TAP descriptor for VM %q: %v", cfg.Name, err)
	}

	m.mu.Lock()
	entry.info.State = vm.StateRunning
	m.mu.Unlock()

	log.Printf("VM %q is running (pid %d, uid %d)",
		cfg.Name, entry.qemu.PID(), entry.qemu.UID())

	// QEMU überwachen und Ressourcen nach Prozessende freigeben.
	go func() {
		waitErr := entry.qemu.Wait()

		if entry.network != nil {
			if closeErr := entry.network.Close(); closeErr != nil {
				log.Printf("cleanup network for VM %q: %v", cfg.Name, closeErr)
			}

			entry.network = nil
		}

		for _, socket := range []string{
			qmpSocket,
			qgaSocket,
			consoleSocket,
		} {
			if err := os.Remove(socket); err != nil && !os.IsNotExist(err) {
				log.Printf("remove socket %s for VM %q: %v",
					socket, cfg.Name, err)
			}
		}

		m.mu.Lock()
		defer m.mu.Unlock()
		defer close(entry.done)

		if waitErr != nil {
			entry.info.State = vm.StateExited
			log.Printf("VM %q exited: %v", cfg.Name, waitErr)
		} else {
			entry.info.State = vm.StateStopped
			log.Printf("VM %q stopped", cfg.Name)
		}
	}()

	return nil
}

func (m *VMManager) List() ([]VMInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	definitions, err := m.store.List()
	if err != nil {
		return nil, err
	}

	result := make([]VMInfo, 0, len(definitions))

	for _, def := range definitions {
		state := vm.StateStopped

		if entry, exists := m.vms[def.Name]; exists {
			state = entry.info.State
		}

		result = append(result, VMInfo{
			Name:   def.Name,
			State:  state,
			CPUs:   def.CPUs,
			Memory: def.Memory,
		})
	}

	return result, nil
}

// Stats returns resource usage of the host and all defined VMs.
func (m *VMManager) Stats() (stats.Snapshot, error) {
	definitions, err := m.store.List()
	if err != nil {
		return stats.Snapshot{}, err
	}

	sources := make([]stats.VMSource, 0, len(definitions))

	m.mu.Lock()

	for _, def := range definitions {
		source := stats.VMSource{
			Name:   def.Name,
			State:  string(vm.StateStopped),
			VCPUs:  def.CPUs,
			Memory: def.Memory,
		}

		vmDir := filepath.Join(m.store.BaseDir, def.Name)

		for _, drive := range def.Drives {
			if drive.Type != vm.DriveTypeDisk {
				continue
			}

			path := drive.Path
			if !filepath.IsAbs(path) {
				path = filepath.Join(vmDir, path)
			}

			source.Disks = append(source.Disks, path)
		}

		if entry, exists := m.vms[def.Name]; exists {
			source.State = string(entry.info.State)

			switch entry.info.State {
			case vm.StateRunning, vm.StateStopping:
				source.PID = entry.qemu.PID()
			}

			if entry.info.State == vm.StateRunning {
				source.GuestFS = guestFSQuery(entry.qemu)
				source.GuestMemory = guestMemoryQuery(entry.qmpSocket)
			}
		}

		sources = append(sources, source)
	}

	m.mu.Unlock()

	return m.collector.Collect(sources), nil
}

// guestFSQuery returns a function reading the guest filesystems via QGA.
// Bind mounts and subvolumes of the same device are reported only once.
func guestFSQuery(q *qemu.QEMU) func() ([]stats.Filesystem, error) {
	return func() ([]stats.Filesystem, error) {
		filesystems, err := q.GuestFilesystems()
		if err != nil {
			return nil, err
		}

		seen := make(map[string]int)
		result := make([]stats.Filesystem, 0, len(filesystems))

		for _, fs := range filesystems {
			if fs.TotalBytes == 0 {
				continue
			}

			free := uint64(0)
			if fs.TotalBytes > fs.UsedBytes {
				free = fs.TotalBytes - fs.UsedBytes
			}

			entry := stats.Filesystem{
				Path:  fs.Mountpoint,
				Total: fs.TotalBytes,
				Used:  fs.UsedBytes,
				Free:  free,
			}

			key := fs.Name
			if key == "" {
				key = fs.Mountpoint
			}

			if i, dup := seen[key]; dup {
				// Keep the shortest mountpoint, e.g. "/" over "/home".
				if len(entry.Path) < len(result[i].Path) {
					result[i] = entry
				}

				continue
			}

			seen[key] = len(result)
			result = append(result, entry)
		}

		return result, nil
	}
}

// guestMemoryQuery returns a function reading the guest memory statistics
// of the balloon device via QMP.
func guestMemoryQuery(qmpSocket string) func() (stats.GuestMemory, error) {
	return func() (stats.GuestMemory, error) {
		client, err := qemu.ConnectQMP(qmpSocket)
		if err != nil {
			return stats.GuestMemory{}, err
		}

		defer client.Close()

		_ = client.SetDeadline(time.Now().Add(2 * time.Second))

		mem, err := client.GuestMemoryStats()
		if err != nil {
			return stats.GuestMemory{}, err
		}

		return stats.GuestMemory{
			Total:     mem.Total,
			Available: mem.Available,
		}, nil
	}
}

func (m *VMManager) StopAll() {
	m.mu.Lock()

	vms := make([]*managedVM, 0, len(m.vms))

	for _, entry := range m.vms {
		if entry.info.State == vm.StateRunning {
			entry.info.State = vm.StateStopping
			vms = append(vms, entry)
		}
	}

	m.mu.Unlock()

	for _, entry := range vms {
		log.Printf("stopping VM %q", entry.info.Name)

		if err := entry.qemu.Stop(); err != nil {
			log.Printf("stop VM %q: %v", entry.info.Name, err)
		}
	}
}

// Stop shuts a VM down and waits until the QEMU process has exited.
//
// A responding guest agent is asked to power off (fast and reliable);
// otherwise an ACPI power button event is sent. If the guest does not shut
// down within stopGracePeriod (e.g. Alpine without acpid or guest agent),
// QEMU is told to quit via QMP and finally killed. With force, or when the
// VM is already stopping, the graceful step is skipped.
func (m *VMManager) Stop(name string, force bool) error {
	m.mu.Lock()

	entry, exists := m.vms[name]
	if !exists {
		m.mu.Unlock()
		return fmt.Errorf("VM %q is not running", name)
	}

	switch entry.info.State {
	case vm.StateRunning:
		entry.info.State = vm.StateStopping
	case vm.StateStopping:
		force = true
	default:
		state := entry.info.State
		m.mu.Unlock()

		return fmt.Errorf(
			"VM %q is not running (%s)",
			name,
			state,
		)
	}

	m.mu.Unlock()

	waitExit := func(timeout time.Duration) bool {
		select {
		case <-entry.done:
			return true
		case <-time.After(timeout):
			return false
		}
	}

	if !force && m.requestGuestShutdown(name, entry) {
		if waitExit(stopGracePeriod) {
			return nil
		}

		log.Printf("VM %q did not shut down within %s (install qemu-guest-agent or acpid in the guest)",
			name, stopGracePeriod)
	} else if force {
		log.Printf("force stopping VM %q", name)
	}

	log.Printf("terminating QEMU of VM %q via QMP quit", name)

	if err := qmpCommand(entry.qmpSocket, (*qemu.QMPClient).Quit); err != nil {
		log.Printf("QMP quit for VM %q: %v", name, err)

		if err := entry.qemu.Stop(); err != nil {
			log.Printf("SIGTERM for VM %q: %v", name, err)
		}
	}

	if waitExit(stopForcePeriod) {
		return nil
	}

	log.Printf("killing QEMU of VM %q", name)

	if err := entry.qemu.Kill(); err != nil {
		return fmt.Errorf("kill VM %q: %w", name, err)
	}

	if !waitExit(stopForcePeriod) {
		return fmt.Errorf("VM %q did not exit after SIGKILL", name)
	}

	return nil
}

// requestGuestShutdown asks the guest to power off, preferring the guest
// agent over ACPI. It reports whether a request was delivered.
func (m *VMManager) requestGuestShutdown(name string, entry *managedVM) bool {
	if err := entry.qemu.GuestPing(); err == nil {
		log.Printf("stopping VM %q via guest agent", name)

		if err := entry.qemu.GuestShutdown(); err == nil {
			return true
		} else {
			log.Printf("QGA guest-shutdown for VM %q: %v", name, err)
		}
	}

	log.Printf("stopping VM %q via QMP (ACPI)", name)

	if err := qmpCommand(entry.qmpSocket, (*qemu.QMPClient).SystemPowerdown); err != nil {
		log.Printf("QMP system_powerdown for VM %q: %v", name, err)
		return false
	}

	return true
}

// qmpCommand connects to a QMP socket and runs a single command.
func qmpCommand(socket string, command func(*qemu.QMPClient) error) error {
	client, err := qemu.ConnectQMP(socket)
	if err != nil {
		return err
	}

	defer client.Close()

	return command(client)
}

func (m *VMManager) Destroy(name string) error {
	m.mu.Lock()

	if entry, exists := m.vms[name]; exists {
		switch entry.info.State {
		case vm.StateRunning, vm.StateStarting, vm.StateStopping:
			m.mu.Unlock()
			return fmt.Errorf(
				"VM %q is still running (%s)",
				name,
				entry.info.State,
			)
		}

		delete(m.vms, name)
	}

	m.mu.Unlock()

	if err := m.store.Delete(name); err != nil {
		return err
	}

	log.Printf("destroyed VM %q", name)

	return nil
}

// ejectableCDROMs returns the QMP device IDs of the CD-ROM drives that
// hyve eject removes. The cloud-init seed ISO is kept.
func ejectableCDROMs(drives []qemu.Drive) []string {
	var ids []string

	index := 0

	for _, drive := range drives {
		if drive.Type != qemu.DriveTypeCDROM {
			continue
		}

		if !drive.Seed {
			ids = append(ids, qemu.CDROMDeviceID(index))
		}

		index++
	}

	return ids
}

// Eject removes the CD-ROM drives from the VM definition, so the VM boots
// from its disk on the next start. If the VM is running, the media are
// also ejected immediately, so a reboot from inside the guest (e.g. at the
// end of an OS installation) no longer boots the installer again.
func (m *VMManager) Eject(name string) error {
	if _, err := m.store.RemoveCDROMs(name); err != nil {
		return err
	}

	log.Printf("removed cdrom drives from VM %q", name)

	m.mu.Lock()

	entry, exists := m.vms[name]
	if !exists || entry.info.State != vm.StateRunning || len(entry.cdroms) == 0 {
		m.mu.Unlock()
		return nil
	}

	qmpSocket := entry.qmpSocket
	cdroms := entry.cdroms

	m.mu.Unlock()

	client, err := qemu.ConnectQMP(qmpSocket)
	if err != nil {
		return fmt.Errorf(
			"cdrom removed from VM %q definition, but live eject failed "+
				"(takes effect on next start): %w",
			name,
			err,
		)
	}

	defer client.Close()

	_ = client.SetDeadline(time.Now().Add(5 * time.Second))

	for _, device := range cdroms {
		if err := client.Eject(device); err != nil {
			return fmt.Errorf(
				"cdrom removed from VM %q definition, but live eject failed "+
					"(takes effect on next start): %w",
				name,
				err,
			)
		}
	}

	m.mu.Lock()
	entry.cdroms = nil
	m.mu.Unlock()

	log.Printf("ejected cdrom media of running VM %q", name)

	return nil
}

func (m *VMManager) LoadDefinition(name string) (vm.Definition, error) {
	return m.store.Load(name)
}

// ConsoleSocket returns the console socket of a running VM.
func (m *VMManager) ConsoleSocket(name string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, ok := m.vms[name]
	if !ok {
		return "", fmt.Errorf("VM %q is not running", name)
	}

	if entry.info.State != vm.StateRunning {
		return "", fmt.Errorf("VM %q is not running (%s)", name, entry.info.State)
	}

	if entry.consoleSocket == "" {
		return "", fmt.Errorf("VM %q has no console socket", name)
	}

	return entry.consoleSocket, nil
}

func (m *VMManager) Create(def vm.Definition) error {
	return m.store.Create(def)
}

func stateDirFromEnv() string {
	if dir := strings.TrimSpace(os.Getenv("HYVE_STATE_DIR")); dir != "" {
		return dir
	}

	return vm.DefaultStateDir
}

func main() {
	// Before any child process is started: QEMU, qemu-img and the ISO
	// tools must not inherit hyved's CAP_NET_ADMIN.
	if err := dropAmbientCapabilities(); err != nil {
		log.Fatal(err)
	}

	restrictUmask()

	if os.Geteuid() == 0 {
		log.Printf("warning: hyved runs as root; run it as the hyve user " +
			"with hyve-launcher instead " +
			"(see deploy/host/etc/systemd/system/hyved.service)")
	}

	if err := os.MkdirAll(filepath.Dir(socketPath), 0755); err != nil {
		log.Fatal(err)
	}

	_ = os.Remove(socketPath)

	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		log.Fatal(err)
	}

	defer func() {
		listener.Close()
		os.Remove(socketPath)
	}()

	if err := shareSocketWithGroup(socketPath); err != nil {
		log.Fatal(err)
	}

	log.Printf("hyved listening on %s", socketPath)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stateDir := stateDirFromEnv()
	log.Printf("VM state directory: %s", stateDir)

	store := vm.NewStore(stateDir)
	manager := NewVMManager(store)

	qemuLauncher, err := selectLauncher()
	if err != nil {
		log.Fatal(err)
	}

	manager.launcher = qemuLauncher
	log.Printf("QEMU launcher: %s", qemuLauncher.Describe())

	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(signalChan)

	go func() {
		<-signalChan

		log.Println("hyved shutting down")

		// Signal the accept loop first so it exits cleanly.
		cancel()

		// Close the socket so no new connections are accepted.
		listener.Close()

		// Stop all VMs owned by hyved.
		manager.StopAll()
	}()

	for {
		conn, err := listener.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return
			default:
				log.Printf("accept: %v", err)
				continue
			}
		}

		go handleConnection(ctx, manager, conn)
	}
}

func handleConnection(
	ctx context.Context,
	manager *VMManager,
	conn net.Conn,
) {
	defer conn.Close()

	var request Request

	if err := json.NewDecoder(conn).Decode(&request); err != nil {
		_ = json.NewEncoder(conn).Encode(Response{
			OK:    false,
			Error: err.Error(),
		})
		return
	}

	switch request.Command {
	case "create":
		drives := make([]vm.Drive, 0, len(request.Config.Drives))

		for _, drive := range request.Config.Drives {
			drives = append(drives, vm.Drive{
				Type:     vm.DriveType(drive.Type),
				Path:     drive.Path,
				Size:     drive.Size,
				ReadOnly: drive.ReadOnly,
				Image:    drive.Image,
			})
		}

		err := manager.Create(vm.Definition{
			Name:     request.Config.Name,
			CPUs:     request.Config.CPUs,
			Memory:   request.Config.Memory,
			Drives:   drives,
			UserData: request.Config.UserData,
			Network: vm.NetworkConfig{
				Mode:      vm.NetworkMode(request.Config.Network.Mode),
				Interface: request.Config.Network.Interface,
				MAC:       request.Config.Network.MAC,
			},
		})

		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(Response{
			OK: true,
		})

	case "run":
		def, err := manager.LoadDefinition(request.Config.Name)

		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		drives := make([]qemu.Drive, 0, len(def.Drives))

		vmDir := filepath.Join(manager.store.BaseDir, def.Name)

		for _, drive := range def.Drives {
			path := drive.Path

			// internal VM-files are relative to the VM directory.
			if !filepath.IsAbs(path) {
				path = filepath.Join(vmDir, path)
			}

			drives = append(drives, qemu.Drive{
				Type:     qemu.DriveType(drive.Type),
				Path:     path,
				Size:     drive.Size,
				ReadOnly: drive.ReadOnly,
				Seed:     drive.Seed,
			})
		}

		err = manager.Start(ctx, qemu.Config{
			Name:   def.Name,
			CPUs:   def.CPUs,
			Memory: def.Memory,
			Drives: drives,
			Network: qemu.NetworkConfig{
				Mode:      qemu.NetworkMode(def.Network.Mode),
				Interface: def.Network.Interface,
				MAC:       def.Network.MAC,
			},
			BootFromCDROM: def.HasCDROM(),
			ConsoleType:   qemu.ConsoleVNC,
		})

		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(Response{
			OK: true,
		})

	case "stop":
		err := manager.Stop(request.Config.Name, request.Force)

		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(Response{
			OK: true,
		})

	case "eject":
		err := manager.Eject(request.Config.Name)

		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(Response{
			OK: true,
		})

	case "destroy":
		err := manager.Destroy(request.Config.Name)

		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(Response{
			OK: true,
		})

	case "list":
		vms, err := manager.List()
		if err != nil {
			_ = json.NewEncoder(conn).Encode(ListResponse{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(ListResponse{
			OK:  true,
			VMs: vms,
		})

	case "stats":
		snapshot, err := manager.Stats()
		if err != nil {
			_ = json.NewEncoder(conn).Encode(StatsResponse{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(StatsResponse{
			OK:    true,
			Stats: &snapshot,
		})

	case "console":
		consoleSocket, err := manager.ConsoleSocket(request.Config.Name)
		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		_ = json.NewEncoder(conn).Encode(Response{
			OK:            true,
			ConsoleSocket: consoleSocket,
		})

	case "console-connect":
		consoleSocket, err := manager.ConsoleSocket(request.Config.Name)
		if err == nil {
			err = sendConsoleConnection(conn, consoleSocket)
		}

		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
		}

	case "info":
		def, err := manager.LoadDefinition(request.Config.Name)
		if err != nil {
			_ = json.NewEncoder(conn).Encode(Response{
				OK:    false,
				Error: err.Error(),
			})
			return
		}

		manager.mu.Lock()

		entry, running := manager.vms[request.Config.Name]

		var state vm.State
		var qemuVM *qemu.QEMU

		if running {
			state = entry.info.State
			qemuVM = entry.qemu
		} else {
			state = vm.StateStopped
		}

		manager.mu.Unlock()

		info := VMInfo{
			Name:   def.Name,
			State:  state,
			CPUs:   def.CPUs,
			Memory: def.Memory,
			Network: qemu.NetworkConfig{
				Mode:      qemu.NetworkMode(def.Network.Mode),
				Interface: def.Network.Interface,
				MAC:       def.Network.MAC,
			},
		}

		if running && state == vm.StateRunning {
			interfaces, err := qemuVM.GuestNetworkInterfaces()
			if err != nil {
				_ = json.NewEncoder(conn).Encode(Response{
					OK:    false,
					Error: fmt.Sprintf("guest network info: %v", err),
				})
				return
			}

			info.Interfaces = interfaces
		}

		_ = json.NewEncoder(conn).Encode(Response{
			OK:   true,
			Info: &info,
		})

	default:
		_ = json.NewEncoder(conn).Encode(Response{
			OK:    false,
			Error: "unknown command",
		})
	}
}
