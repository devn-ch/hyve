package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/devn-ch/hyve/internal/qemu"
	"github.com/devn-ch/hyve/internal/vm"
)

const socketPath = "/run/hyve/hyved.sock"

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

func parseCreateArgs(args []string) (qemu.Config, error) {
	if len(args) < 1 {
		return qemu.Config{}, fmt.Errorf("VM name is required")
	}

	cfg := qemu.Config{
		Name:   args[0],
		CPUs:   1,
		Memory: "512M",
		Network: qemu.NetworkConfig{
			Mode: qemu.NetworkNAT,
		},
	}

	for i := 1; i < len(args); i++ {
		arg := args[i]

		switch {
		case arg == "--cpus":
			if i+1 >= len(args) {
				return qemu.Config{}, fmt.Errorf("--cpus requires a value")
			}

			cpus, err := strconv.Atoi(args[i+1])
			if err != nil || cpus < 1 {
				return qemu.Config{}, fmt.Errorf(
					"invalid CPU count %q",
					args[i+1],
				)
			}

			cfg.CPUs = cpus
			i++

		case strings.HasPrefix(arg, "--cpus="):
			value := strings.TrimPrefix(arg, "--cpus=")

			cpus, err := strconv.Atoi(value)
			if err != nil || cpus < 1 {
				return qemu.Config{}, fmt.Errorf(
					"invalid CPU count %q",
					value,
				)
			}

			cfg.CPUs = cpus

		case arg == "--memory":
			if i+1 >= len(args) {
				return qemu.Config{}, fmt.Errorf("--memory requires a value")
			}

			cfg.Memory = args[i+1]
			i++

		case strings.HasPrefix(arg, "--memory="):
			cfg.Memory = strings.TrimPrefix(arg, "--memory=")

			if cfg.Memory == "" {
				return qemu.Config{}, fmt.Errorf(
					"--memory requires a value",
				)
			}

		case arg == "--drive":
			if i+1 >= len(args) {
				return qemu.Config{}, fmt.Errorf("--drive requires a value")
			}

			drive, err := parseDrive(args[i+1])
			if err != nil {
				return qemu.Config{}, err
			}

			cfg.Drives = append(cfg.Drives, drive)
			i++

		case strings.HasPrefix(arg, "--drive="):
			value := strings.TrimPrefix(arg, "--drive=")

			drive, err := parseDrive(value)
			if err != nil {
				return qemu.Config{}, err
			}

			cfg.Drives = append(cfg.Drives, drive)

		case arg == "--network":
			if i+1 >= len(args) {
				return qemu.Config{}, fmt.Errorf("--network requires a value")
			}

			mode, err := parseNetworkMode(args[i+1])
			if err != nil {
				return qemu.Config{}, err
			}

			cfg.Network.Mode = mode
			i++

		case strings.HasPrefix(arg, "--network="):
			value := strings.TrimPrefix(arg, "--network=")

			mode, err := parseNetworkMode(value)
			if err != nil {
				return qemu.Config{}, err
			}

			cfg.Network.Mode = mode

		case arg == "--interface":
			if i+1 >= len(args) {
				return qemu.Config{}, fmt.Errorf(
					"--interface requires a value",
				)
			}

			cfg.Network.Interface = args[i+1]
			i++

		case strings.HasPrefix(arg, "--interface="):
			value := strings.TrimPrefix(arg, "--interface=")

			if value == "" {
				return qemu.Config{}, fmt.Errorf(
					"--interface requires a value",
				)
			}

			cfg.Network.Interface = value

		case arg == "--cloud-init":
			if i+1 >= len(args) {
				return qemu.Config{}, fmt.Errorf("--cloud-init requires a value")
			}

			userData, err := readUserData(args[i+1])
			if err != nil {
				return qemu.Config{}, err
			}

			cfg.UserData = userData
			i++

		case strings.HasPrefix(arg, "--cloud-init="):
			userData, err := readUserData(strings.TrimPrefix(arg, "--cloud-init="))
			if err != nil {
				return qemu.Config{}, err
			}

			cfg.UserData = userData

		case arg == "--mac":
			if i+1 >= len(args) {
				return qemu.Config{}, fmt.Errorf("--mac requires a value")
			}

			cfg.Network.MAC = args[i+1]
			i++

		case strings.HasPrefix(arg, "--mac="):
			value := strings.TrimPrefix(arg, "--mac=")

			if value == "" {
				return qemu.Config{}, fmt.Errorf(
					"--mac requires a value",
				)
			}

			cfg.Network.MAC = value

		default:
			return qemu.Config{}, fmt.Errorf(
				"unknown option %q",
				arg,
			)
		}
	}

	switch cfg.Network.Mode {
	case qemu.NetworkBridge, qemu.NetworkTAP:
		if cfg.Network.Interface == "" {
			return qemu.Config{}, fmt.Errorf(
				"--interface is required for network mode %q",
				cfg.Network.Mode,
			)
		}
	}

	return cfg, nil
}

func parseNetworkMode(value string) (qemu.NetworkMode, error) {
	switch value {
	case "nat":
		return qemu.NetworkNAT, nil

	case "bridge":
		return qemu.NetworkBridge, nil

	case "tap":
		return qemu.NetworkTAP, nil

	case "none":
		return qemu.NetworkNone, nil

	default:
		return "", fmt.Errorf(
			"unsupported network mode %q (expected nat, bridge, tap, or none)",
			value,
		)
	}
}

// sizePattern matches disk sizes as accepted by qemu-img, e.g. 10G, 512M.
var sizePattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?[KMGTPE]?$`)

// parseDrive parses a --drive value:
//
//	disk:SIZE                 empty disk, e.g. disk:10G
//	disk:IMAGE[,size=SIZE]    disk copied from an image, e.g. a cloud image
//	cdrom:PATH                ISO image
func parseDrive(value string) (qemu.Drive, error) {
	parts := strings.SplitN(value, ":", 2)

	if len(parts) != 2 || parts[1] == "" {
		return qemu.Drive{}, fmt.Errorf(
			"invalid --drive %q, expected disk:SIZE, disk:IMAGE[,size=SIZE] or cdrom:PATH",
			value,
		)
	}

	switch parts[0] {
	case "disk":
		return parseDisk(parts[1])

	case "cdrom":
		path, err := filepath.Abs(parts[1])
		if err != nil {
			return qemu.Drive{}, err
		}

		return qemu.Drive{
			Type:     qemu.DriveTypeCDROM,
			Path:     path,
			ReadOnly: true,
		}, nil

	default:
		return qemu.Drive{}, fmt.Errorf(
			"unsupported drive type %q",
			parts[0],
		)
	}
}

func parseDisk(value string) (qemu.Drive, error) {
	drive := qemu.Drive{Type: qemu.DriveTypeDisk}

	if sizePattern.MatchString(strings.ToUpper(value)) {
		drive.Size = value
		return drive, nil
	}

	image, options, _ := strings.Cut(value, ",")

	if options != "" {
		for _, option := range strings.Split(options, ",") {
			key, val, _ := strings.Cut(option, "=")

			switch {
			case key == "size" && sizePattern.MatchString(strings.ToUpper(val)):
				drive.Size = val
			default:
				return qemu.Drive{}, fmt.Errorf(
					"invalid disk option %q, expected size=SIZE",
					option,
				)
			}
		}
	}

	// hyved resolves paths relative to its own working directory.
	path, err := filepath.Abs(image)
	if err != nil {
		return qemu.Drive{}, err
	}

	if _, err := os.Stat(path); err != nil {
		return qemu.Drive{}, fmt.Errorf("disk image: %w", err)
	}

	drive.Image = path

	return drive, nil
}

// readUserData reads a cloud-init user-data file.
func readUserData(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read cloud-init user-data: %w", err)
	}

	return string(data), nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "create":
		if len(os.Args) < 3 {
			usage()
			os.Exit(1)
		}

		cfg, err := parseCreateArgs(os.Args[2:])
		if err != nil {
			fmt.Fprintf(os.Stderr, "hyve: %v\n", err)
			os.Exit(1)
		}

		create(cfg)

	case "run":
		run()

	case "info":
		info()

	case "list":
		list()

	case "stop":
		stop()

	case "eject":
		eject()

	case "destroy":
		destroy()

	case "console":
		console()

	case "dashboard":
		dashboard()

	default:
		usage()
		os.Exit(1)
	}
}

func connect() net.Conn {
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hyve: connect to hyved: %v\n", err)
		os.Exit(1)
	}

	return conn
}

func run() {
	name := "test"

	if len(os.Args) >= 3 {
		name = os.Args[2]
	}

	conn := connect()
	defer conn.Close()

	request := Request{
		Command: "run",
		Config: qemu.Config{
			Name:   name,
			CPUs:   2,
			Memory: "512M",
		},
	}

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: send request: %v\n", err)
		os.Exit(1)
	}

	var response Response

	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: read response: %v\n", err)
		os.Exit(1)
	}

	if !response.OK {
		fmt.Fprintf(os.Stderr, "hyve: %s\n", response.Error)
		os.Exit(1)
	}

	fmt.Printf("VM %q started\n", name)
}

func list() {
	conn := connect()
	defer conn.Close()

	request := Request{
		Command: "list",
	}

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: send request: %v\n", err)
		os.Exit(1)
	}

	var response ListResponse

	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: read response: %v\n", err)
		os.Exit(1)
	}

	if !response.OK {
		fmt.Fprintln(os.Stderr, "hyve: list failed")
		os.Exit(1)
	}

	if len(response.VMs) == 0 {
		fmt.Println("No VMs.")
		return
	}

	writer := tabwriter.NewWriter(
		os.Stdout,
		0,
		4,
		2,
		' ',
		0,
	)

	fmt.Fprintln(writer, "NAME\tSTATE\tCPU\tMEMORY")

	for _, v := range response.VMs {
		fmt.Fprintf(
			writer,
			"%s\t%s\t%d\t%s\n",
			v.Name,
			v.State,
			v.CPUs,
			v.Memory,
		)
	}

	writer.Flush()
}

func create(cfg qemu.Config) {
	conn, err := net.Dial("unix", socketPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hyve: connect: %v\n", err)
		os.Exit(1)
	}
	defer conn.Close()

	request := Request{
		Command: "create",
		Config:  cfg,
	}

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: send request: %v\n", err)
		os.Exit(1)
	}

	var response Response

	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: read response: %v\n", err)
		os.Exit(1)
	}

	if !response.OK {
		fmt.Fprintf(os.Stderr, "hyve: %s\n", response.Error)
		os.Exit(1)
	}

	fmt.Printf("VM %q created\n", cfg.Name)
}

func stop() {
	var (
		name  string
		force bool
	)

	for _, arg := range os.Args[2:] {
		switch arg {
		case "-f", "--force":
			force = true
		default:
			if name != "" || strings.HasPrefix(arg, "-") {
				fmt.Fprintf(os.Stderr, "hyve: unexpected argument %q\n", arg)
				os.Exit(1)
			}

			name = arg
		}
	}

	if name == "" {
		fmt.Fprintln(os.Stderr, "hyve: VM name is required")
		os.Exit(1)
	}

	conn := connect()
	defer conn.Close()

	fmt.Printf("stopping VM %q ...\n", name)

	request := Request{
		Command: "stop",
		Config: qemu.Config{
			Name: name,
		},
		Force: force,
	}

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: send request: %v\n", err)
		os.Exit(1)
	}

	var response Response

	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: read response: %v\n", err)
		os.Exit(1)
	}

	if !response.OK {
		fmt.Fprintf(os.Stderr, "hyve: %s\n", response.Error)
		os.Exit(1)
	}

	fmt.Printf("VM %q stopped\n", name)
}

func eject() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "hyve: VM name is required")
		os.Exit(1)
	}

	name := os.Args[2]

	conn := connect()
	defer conn.Close()

	request := Request{
		Command: "eject",
		Config: qemu.Config{
			Name: name,
		},
	}

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: send request: %v\n", err)
		os.Exit(1)
	}

	var response Response

	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: read response: %v\n", err)
		os.Exit(1)
	}

	if !response.OK {
		fmt.Fprintf(os.Stderr, "hyve: %s\n", response.Error)
		os.Exit(1)
	}

	fmt.Printf("cdrom removed from VM %q, it now boots from disk\n", name)
}

func destroy() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "hyve: VM name is required")
		os.Exit(1)
	}

	name := os.Args[2]

	conn := connect()
	defer conn.Close()

	request := Request{
		Command: "destroy",
		Config: qemu.Config{
			Name: name,
		},
	}

	if err := json.NewEncoder(conn).Encode(request); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: send request: %v\n", err)
		os.Exit(1)
	}

	var response Response

	if err := json.NewDecoder(conn).Decode(&response); err != nil {
		fmt.Fprintf(os.Stderr, "hyve: read response: %v\n", err)
		os.Exit(1)
	}

	if !response.OK {
		fmt.Fprintf(os.Stderr, "hyve: %s\n", response.Error)
		os.Exit(1)
	}

	fmt.Printf("VM %q destroyed\n", name)
}

func printVMInfo(info *VMInfo) {
	fmt.Printf("VM:       %s\n", info.Name)
	fmt.Printf("State:    %s\n", info.State)
	fmt.Printf("CPU:      %d\n", info.CPUs)
	fmt.Printf("Memory:   %s\n", info.Memory)

	if info.Network.Mode != "" {
		fmt.Printf("Network:  %s", info.Network.Mode)

		if info.Network.Interface != "" {
			fmt.Printf(" / %s", info.Network.Interface)
		}

		fmt.Println()

		if info.Network.MAC != "" {
			fmt.Printf("MAC:      %s\n", info.Network.MAC)
		}
	}

	for _, iface := range info.Interfaces {
		for _, ip := range iface.IPAddresses {
			if ip.Type != "ipv4" || ip.Address == "127.0.0.1" {
				continue
			}

			fmt.Printf(
				"IPv4:     %s/%d (%s)\n",
				ip.Address,
				ip.Prefix,
				iface.Name,
			)
		}
	}
}

func hasGuestIPv4(info *VMInfo) bool {
	for _, iface := range info.Interfaces {
		for _, ip := range iface.IPAddresses {
			if ip.Type != "ipv4" {
				continue
			}

			if ip.Address == "127.0.0.1" {
				continue
			}

			return true
		}
	}

	return false
}

func info() {
	name := "test"

	if len(os.Args) >= 3 {
		name = os.Args[2]
	}

	const (
		maxAttempts = 30
		retryDelay  = time.Second
	)

	spinner := []string{"|", "/", "-", "\\"}

	for attempt := 0; attempt < maxAttempts; attempt++ {
		conn := connect()

		request := Request{
			Command: "info",
			Config: qemu.Config{
				Name: name,
			},
		}

		if err := json.NewEncoder(conn).Encode(request); err != nil {
			conn.Close()
			fmt.Fprintf(os.Stderr, "hyve: send request: %v\n", err)
			os.Exit(1)
		}

		var response Response

		if err := json.NewDecoder(conn).Decode(&response); err != nil {
			conn.Close()
			fmt.Fprintf(os.Stderr, "hyve: read response: %v\n", err)
			os.Exit(1)
		}

		conn.Close()

		if !response.OK {
			if attempt < maxAttempts-1 {
				fmt.Printf(
					"\rWaiting for guest agent... %s (%d/%d)",
					spinner[attempt%len(spinner)],
					attempt+1,
					maxAttempts,
				)

				time.Sleep(retryDelay)
				continue
			}

			fmt.Printf("\r\033[K")
			fmt.Fprintf(os.Stderr, "hyve: %s\n", response.Error)
			os.Exit(1)
		}

		if response.Info == nil {
			fmt.Fprintln(os.Stderr, "hyve: daemon returned no VM info")
			os.Exit(1)
		}

		info := response.Info

		// Für gestoppte VMs müssen wir nicht auf eine Guest-IP warten.
		if info.State == vm.StateStopped {
			printVMInfo(info)
			return
		}

		// Bei laufenden VMs warten wir auf eine echte IPv4-Adresse.
		if hasGuestIPv4(info) {
			fmt.Printf("\r\033[K")
			printVMInfo(info)
			return
		}

		fmt.Printf(
			"\rWaiting for guest network... %s (%d/%d)",
			spinner[attempt%len(spinner)],
			attempt+1,
			maxAttempts,
		)

		time.Sleep(retryDelay)
	}

	fmt.Printf("\r\033[K")
	fmt.Fprintln(os.Stderr, "hyve: timeout waiting for guest network")
	os.Exit(1)
}

func usage() {
	fmt.Println("usage:")
	fmt.Println("  hyve create <name> [options]")
	fmt.Println("  hyve run [name]")
	fmt.Println("  hyve info [name]")
	fmt.Println("  hyve list")
	fmt.Println("  hyve stop [--force] <name>")
	fmt.Println("  hyve eject <name>     Remove the cdrom (e.g. after OS install)")
	fmt.Println("  hyve destroy <name>")
	fmt.Println("  hyve console <name> [options]")
	fmt.Println("  hyve dashboard [options]")
	fmt.Println()
	fmt.Println("create options:")
	fmt.Println("  --cpus <n>            Number of CPUs")
	fmt.Println("  --memory <size>       Memory size, e.g. 512M")
	fmt.Println("  --drive <type:value>  disk:SIZE, disk:IMAGE[,size=SIZE] or cdrom:PATH")
	fmt.Println("                        (disk:IMAGE copies e.g. a cloud image)")
	fmt.Println("  --cloud-init <file>   cloud-init user-data (creates a NoCloud seed ISO)")
	fmt.Println("  --network <mode>      nat, bridge, tap, or none")
	fmt.Println("  --interface <name>    Bridge or TAP interface")
	fmt.Println("  --mac <address>       MAC address")
	fmt.Println()
	fmt.Println("console options:")
	fmt.Println("  --viewer              Always start remote-viewer")
	fmt.Println("  --no-viewer           Only serve VNC and connect a viewer yourself")
	fmt.Println("                        (default when no graphical display is found,")
	fmt.Println("                        e.g. on a server or in a container)")
	fmt.Println("  --listen <addr>       VNC proxy address (default 127.0.0.1:5900 when")
	fmt.Println("                        serving only, else a random local port)")
	fmt.Println()
	fmt.Println("dashboard options:")
	fmt.Println("  --interval <dur>      Refresh interval, e.g. 2s (default 2s)")
	fmt.Println("  --warn <percent>      Warning threshold (default 75)")
	fmt.Println("  --crit <percent>      Critical threshold (default 90)")
	fmt.Println("  --once                Print a single snapshot and exit")
}
