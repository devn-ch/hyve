package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
)

const defaultHeadlessListen = "127.0.0.1:5900"

type viewerMode int

const (
	// viewerAuto starts remote-viewer only when a graphical display is
	// available, so on a headless server the console is served only.
	viewerAuto viewerMode = iota
	viewerOn
	viewerOff
)

type consoleOptions struct {
	name   string
	listen string
	viewer viewerMode
}

// useViewer decides whether remote-viewer is started.
func (o consoleOptions) useViewer(hasDisplay bool) bool {
	switch o.viewer {
	case viewerOn:
		return true
	case viewerOff:
		return false
	default:
		return hasDisplay
	}
}

// listenAddr returns the VNC proxy address: the --listen value, else a
// random local port for an own viewer or a fixed, well-known port to
// connect to when serving only.
func (o consoleOptions) listenAddr(withViewer bool) string {
	switch {
	case o.listen != "":
		return o.listen
	case withViewer:
		return "127.0.0.1:0"
	default:
		return defaultHeadlessListen
	}
}

func parseConsoleArgs(args []string) (consoleOptions, error) {
	var opts consoleOptions

	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, value, hasValue := strings.Cut(arg, "=")

		switch name {
		case "--listen":
			if !hasValue {
				if i+1 >= len(args) {
					return opts, fmt.Errorf("--listen requires a value")
				}

				i++
				value = args[i]
			}

			if _, _, err := net.SplitHostPort(value); err != nil {
				return opts, fmt.Errorf("invalid listen address %q: %v", value, err)
			}

			opts.listen = value

		case "--viewer":
			opts.viewer = viewerOn

		case "--no-viewer":
			opts.viewer = viewerOff

		default:
			if strings.HasPrefix(arg, "-") {
				return opts, fmt.Errorf("unknown option %q", arg)
			}

			if opts.name != "" {
				return opts, fmt.Errorf("unexpected argument %q", arg)
			}

			opts.name = arg
		}
	}

	if opts.name == "" {
		return opts, fmt.Errorf("missing VM name")
	}

	return opts, nil
}

// hasGraphicalDisplay reports whether a GUI program like remote-viewer can
// open a window. Inside containers and under plain sudo, DISPLAY and
// WAYLAND_DISPLAY are usually missing.
func hasGraphicalDisplay() bool {
	return os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func proxyVNC(tcpConn net.Conn, consoleSocket string) {
	defer tcpConn.Close()

	unixConn, err := net.Dial("unix", consoleSocket)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hyve: connect to console socket: %v\n", err)
		return
	}
	defer unixConn.Close()

	done := make(chan struct{}, 2)

	go func() {
		_, _ = io.Copy(unixConn, tcpConn)
		done <- struct{}{}
	}()

	go func() {
		_, _ = io.Copy(tcpConn, unixConn)
		done <- struct{}{}
	}()

	<-done

	_ = tcpConn.Close()
	_ = unixConn.Close()

	<-done
}

func requestConsoleSocket(name string) string {
	conn := connect()
	defer conn.Close()

	request := Request{Command: "console"}
	request.Config.Name = name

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

	if response.ConsoleSocket == "" {
		fmt.Fprintln(os.Stderr, "hyve: daemon returned no console socket")
		os.Exit(1)
	}

	if _, err := os.Stat(response.ConsoleSocket); err != nil {
		fmt.Fprintf(
			os.Stderr,
			"hyve: console socket %q is not available: %v\n",
			response.ConsoleSocket,
			err,
		)
		os.Exit(1)
	}

	return response.ConsoleSocket
}

func console() {
	opts, err := parseConsoleArgs(os.Args[2:])
	if err != nil {
		fmt.Fprintf(os.Stderr, "hyve: %v\n", err)
		fmt.Fprintln(os.Stderr, "usage: hyve console <name> [--listen <addr>] [--viewer|--no-viewer]")
		os.Exit(1)
	}

	withViewer := opts.useViewer(hasGraphicalDisplay())
	listen := opts.listenAddr(withViewer)

	consoleSocket := requestConsoleSocket(opts.name)

	listener, err := net.Listen("tcp", listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hyve: create VNC listener on %s: %v\n", listen, err)
		os.Exit(1)
	}
	defer listener.Close()

	var wg sync.WaitGroup

	wg.Add(1)

	go func() {
		defer wg.Done()

		for {
			tcpConn, err := listener.Accept()
			if err != nil {
				return
			}

			wg.Add(1)

			go func() {
				defer wg.Done()
				proxyVNC(tcpConn, consoleSocket)
			}()
		}
	}()

	addr := listener.Addr().(*net.TCPAddr)

	if !withViewer {
		if opts.viewer == viewerAuto {
			fmt.Println("No graphical display found, serving the console only (use --viewer to force remote-viewer).")
		}

		fmt.Printf("Console for VM %q served on vnc://%s\n", opts.name, addr)
		fmt.Println("Connect a viewer from your workstation:")
		fmt.Printf("  ssh -L %d:localhost:%d <user>@<server>   (when hyve runs on a remote server)\n", addr.Port, addr.Port)
		fmt.Printf("  remote-viewer vnc://localhost:%d\n", addr.Port)
		fmt.Println("Press Ctrl+C to stop.")

		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		fmt.Println()
	} else {
		fmt.Printf(
			"Connecting to VM %q on local VNC port %d...\n",
			opts.name,
			addr.Port,
		)

		viewer := exec.Command(
			"remote-viewer",
			fmt.Sprintf("vnc://127.0.0.1:%d", addr.Port),
		)
		viewer.Stdout = os.Stdout
		viewer.Stderr = os.Stderr
		runAsInvokingUser(viewer)

		if err := viewer.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "hyve: start remote-viewer: %v\n", err)
			os.Exit(1)
		}

		// Wait until VNC viewer exits.
		if err := viewer.Wait(); err != nil {
			var exitErr *exec.ExitError
			if errors.As(err, &exitErr) {
				fmt.Fprintf(os.Stderr, "hyve: remote-viewer exited with status %d\n", exitErr.ExitCode())
			} else {
				fmt.Fprintf(os.Stderr, "hyve: remote-viewer: %v\n", err)
			}
		}
	}

	// Stop accepting new VNC connections and wait for active proxies.
	_ = listener.Close()
	wg.Wait()

	fmt.Printf("Console for VM %q closed\n", opts.name)
}
