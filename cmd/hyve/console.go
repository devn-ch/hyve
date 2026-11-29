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

type consoleOptions struct {
	name     string
	listen   string
	noViewer bool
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

		case "--no-viewer":
			opts.noViewer = true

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

	if opts.listen == "" {
		if opts.noViewer {
			opts.listen = defaultHeadlessListen
		} else {
			opts.listen = "127.0.0.1:0"
		}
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
		fmt.Fprintln(os.Stderr, "usage: hyve console <name> [--listen <addr>] [--no-viewer]")
		os.Exit(1)
	}

	if !opts.noViewer && !hasGraphicalDisplay() {
		fmt.Fprintln(os.Stderr, "hyve: no graphical display (DISPLAY/WAYLAND_DISPLAY not set), cannot start remote-viewer")
		fmt.Fprintln(os.Stderr, "      in a container or over SSH, serve VNC only and connect from the host:")
		fmt.Fprintf(os.Stderr, "        sudo ./bin/hyve console %s --no-viewer\n", opts.name)
		fmt.Fprintf(os.Stderr, "        remote-viewer vnc://localhost:5900   (on the host)\n")
		fmt.Fprintln(os.Stderr, "      with sudo on a desktop, keep the display: sudo -E ./bin/hyve console ...")
		os.Exit(1)
	}

	consoleSocket := requestConsoleSocket(opts.name)

	listener, err := net.Listen("tcp", opts.listen)
	if err != nil {
		fmt.Fprintf(os.Stderr, "hyve: create VNC listener on %s: %v\n", opts.listen, err)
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

	if opts.noViewer {
		fmt.Printf("Console for VM %q served on vnc://%s\n", opts.name, addr)
		fmt.Printf("Connect a viewer, e.g.: remote-viewer vnc://localhost:%d\n", addr.Port)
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
