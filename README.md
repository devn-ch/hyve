# HYVE

**Lightweight virtualization. Anywhere.**

HYVE is a lightweight, API-first virtualization platform designed to run and manage virtual machines on x86_64 and ARM64 Linux hosts. It provide a standard administration workflow without exposing ssh.

Built on [QEMU](https://www.qemu.org/)/ [KVM](https://linux-kvm.org/), HYVE aims to make on-premises virtualization simple, more secure, and easy to operate — from small business servers and edge devices to developer environments and homelabs.

## Vision

HYVE focuses on reducing operational complexity through centralized management, controlled remote access, and reliable VM lifecycle automation.

Our goal is to provide a practical foundation for organizations that need flexible, locally operated infrastructure without the overhead of traditional virtualization platforms.

## Key Features

* Lightweight VM management powered by [QEMU](https://www.qemu.org/)/ [KVM](https://linux-kvm.org/)
* x86_64 and ARM64 support
* API-first architecture
* Integrated VM console
* QEMU Guest Agent integration
* Recovery and health monitoring
* Secure, centralized administration

HYVE is currently under active development.

## Architecture

<details>
 <summary><h3>HYVE daemon (hyved)</h3></summary>

```
     HYVE
      │
   ┌──┴─────┐
   │ hyved  │
   │ daemon │
   └──┬─────┘
      │
  VM lifecycle
      │
   ┌──▼────┐
   │ QEMU  │
   │ + KVM │
   └───────┘
      │
   ┌──▼────┐
   │ Guest │
   │  VM   │
   └───────┘
```

```
VM started
   ↓
Network.Create()
   ↓
TAP created
   ↓
TAP bind to br0
   ↓
QEMU started with TAP
   ↓
  DHCP
   ↓
QGA → Guest-IP
```

</details>


<details>
 <summary><h3>HYVE CLI (hyve)</h3></summary>

```
   ┌────────┐
   │ CLI    │
   └───┬────┘
       │
   ┌───▼────────┐
   │ VM Manager │
   └───┬────────┘
       │
   ┌───▼─────────┐
   │ QEMU Driver │
   └───┬─────────┘
       │
   ┌───▼────┐
   │ QEMU   │
   └────────┘
```
</details>


<details>
 <summary><h3>HYVE - VM</h3></summary>

```
         VM
         │
   ┌─────┼────┐
   │     │    │
   State QMP QGA
              │
            Guest
```
</details>


<details>
 <summary><h3>HYVE - Cloud images and cloud-init</h3></summary>

Instead of installing from an ISO, a VM can start from a cloud image that
cloud-init configures on first boot (e.g. installing `qemu-guest-agent`).

Prerequisites on the host: `qemu-img` and one of `xorriso`, `genisoimage` or
`mkisofs` for the seed ISO.
```sh
sudo dnf install xorriso      # Fedora
sudo apt install xorriso      # Debian/Ubuntu
```

Download a cloud image with cloud-init, e.g. the Alpine "cloudinit" image for
x86_64 from https://alpinelinux.org/cloud/, then:
```sh
sudo ./bin/hyve create alpine --cpus 1 --memory 512 \
  --drive disk:$(pwd)/alpine-3.24.4-x86_64-cloudinit-r0.qcow2,size=4G \
  --cloud-init examples/cloud-init/alpine-qga.yaml
sudo ./bin/hyve run alpine
```

```
hyve create --drive disk:IMAGE,size=SIZE --cloud-init user-data.yaml
       │
       ├── qemu-img convert IMAGE → disk-0.qcow2   (standalone copy)
       ├── qemu-img resize disk-0.qcow2 SIZE        (optional)
       │
       └── cloud-init/
              ├── user-data
              └── meta-data  (instance-id, hostname = VM name)
                     │
                     ▼
              seed.iso (volume "cidata", attached as CD-ROM)

hyve run
       │
       ▼
  boot from disk → cloud-init reads seed.iso → packages, users, runcmd
```

* `disk:IMAGE` copies the image, so the downloaded file stays unchanged and can
  be reused for several VMs. Without `size=` the disk keeps the image size.
* The user-data must start with `#cloud-config` (or `#!` for a script).
* `examples/cloud-init/alpine-qga.yaml` enables the community repository,
  installs and starts `qemu-guest-agent` and sets the console password of the
  user `alpine`.
* cloud-init runs on the first boot only (per instance-id); changing the
  user-data of an existing VM requires recreating it.
* `hyve eject` keeps the seed ISO; it only removes installer CD-ROMs.
</details>


<details>
 <summary><h3>HYVE - QMP and QGA</h3></summary>

```
       HYVE
         │
      ┌──┴───┐
      │      │
      QMP   QGA
      │      │
lifecycle  guest interaction
      │      │
      └──┬───┘
         │
        QEMU
         │
      ┌──┴───┐
      │      │
    disk  network
      │      │
      ▼      ▼
Guest OS    NIC
```

```
QMP socket  → HYVE ↔ QEMU
QGA socket  → HYVE ↔ Guest Agent
Console     → VNC/Serial
```

```
QEMU
 ├── QMP  → Host-/VM-control
 │
 └── QGA  → Guest-control
              ├── ping
              ├── shutdown
              └── network interfaces
```

HYVE stop with QGA and QMP v1
```
hyve stop <VM>
      │
      ▼
     QGA
      │
      ├── guest-shutdown
      │
      ▼
     wait
      │
      ├── successfully → done
      │
      └── Timeout
             │
             ▼
            QMP
       system_powerdown
             │
             ▼
          Timeout
             │
             ▼
          kill VM
```

HYVE stop with QGA and QMP v2
```
hyve stop <VM>
   │
   ▼
  QGA
   │
   └── guest-shutdown
           │
           ▼
        Guest is shutting down
        graceful shutdown
           │
           ▼
       QEMU exits
```

Activate the QEMU guest agent feature in your VM.
```sh
sudo systemctl enable --now qemu-guest-agent
```

Current implementation:
```
hyve stop <VM>
   │
   ▼
  guest agent responds?
   ├── yes → QGA guest-shutdown
   └── no  → QMP system_powerdown (ACPI)
   │
   ├── guest shuts down → done
   │
   └── HYVE_STOP_TIMEOUT (default 30s)
           │
           ▼
        QMP quit (or SIGTERM)
           │
           └── 5s → SIGKILL
```

The fastest clean shutdown is via the guest agent. Guests without guest agent
and ACPI handler (e.g. a plain Alpine) ignore the request and are terminated
after `HYVE_STOP_TIMEOUT`, e.g. `sudo HYVE_STOP_TIMEOUT=10s ./bin/hyved`.
`hyve stop --force <VM>` (or `hyve stop <VM>` again while the VM is
`stopping`) skips the clean shutdown and turns the VM off immediately.

On Alpine, install the guest agent and/or enable ACPI handling:
```sh
apk add qemu-guest-agent
rc-update add qemu-guest-agent default && rc-service qemu-guest-agent start
rc-update add acpid default && rc-service acpid start
```
</details>


<details>
 <summary><h3>HYPE Guest ping</h3></summary>

```
HYVE
 │
 │ Start()
 ▼
QEMU
 │
 │ virtio-serial
 ▼
Guest
 │
 │ qemu-ga
 ▼
QGA socket
 │
 ▼
HYVE.GuestPing()
 │
 └── {"execute":"guest-ping"}
             │
             ▼
        {"return":{}}
```
</details>


<details>
 <summary><h3>HYVE - Socket lifecycle</h3></summary>

```
hyve run test
      │
      ▼
   QEMU is started
      │
      ├── /run/hyve/qmp/test.sock
      └── /run/hyve/console/test.sock
      │
      ▼
   QEMU is running
      │
      ▼
   QEMU is stopped
      │
      ├── QMP-Socket is deleted
      └── Console-Socket is deleted
```
</details>


<details>
 <summary><h3>HYVE - Console lifecycle</h3></summary>

Prerequisites:
  - installed `virt-viewer` a Virtual Machine Viewer app

on Fedora
```sh
sudo dnf install virt-viewer
```

By default QEMU runs without a local display (`-display none`); the console is
reachable via VNC (`hyve console`). To additionally open a local VM window when
running `hyved` on a desktop client, set `HYVE_QEMU_DISPLAY`, e.g.:
```sh
sudo HYVE_QEMU_DISPLAY=spice-app ./bin/hyved
```
`spice-app` requires the QEMU GUI/SPICE packages (e.g. `qemu-system-gui` on
Debian/Ubuntu, `qemu-ui-spice-app` on Fedora).

### Console on a server or in a dev container

`hyve console` starts `remote-viewer` only when a graphical display is
available (`DISPLAY` or `WAYLAND_DISPLAY`). On a headless server or in a dev
container it serves the VNC console only, on `127.0.0.1:5900`, and you connect
a viewer from your workstation:

```sh
# on the server
sudo hyve console test
```

```sh
# on your workstation
ssh -L 5900:localhost:5900 <user>@<server>
remote-viewer vnc://localhost:5900
```

In a dev container, VS Code forwards port 5900, so `remote-viewer
vnc://localhost:5900` on the host is enough.

Under `sudo` on a desktop, `remote-viewer` is started as the invoking user so it
may use your X/Wayland session.

Options:
* `--viewer` always starts `remote-viewer`
* `--no-viewer` only serves VNC, even when a display is available
* `--listen <addr>` picks another address/port, e.g. `--listen 0.0.0.0:5900`
  when publishing the port with `docker run -p 5900:5900`

Several viewers can connect at the same time.

```
hyve console test
       │
       ├── TCP listener is started
       ├── remote-viewer is started
       ├── proxy connection is opened
       │
       └── remote-viewer is exited
                │
                ├── Listener is closed
                └── Proxy-connection is closed
                       │
                       ▼
                 hyve console is exited
```
</details>


<details>
 <summary><h3>HYVE - Frontend concept</h3></summary>

Web UI:
```
Browser
   │
   │ HTTPS
   ▼
HYVE Web UI
   │
   ├── VM management
   ├── console access
   └── API
        │
        ▼
      hyved
        │
        ▼
      QEMU
```

FE console:
```
Browser
   │
   │ HTTPS / WebSocket
   ▼
HYVE Web Frontend
   │
   │ Unix socket
   ▼
QEMU VNC
```

Authentication und Authorization
```
User
  ↓
HTTPS
  ↓
HYVE
  ├── is allowed to view VM "test"?
  ├── is allowed to open Console?
  ├── is allowed to stop VM?
  └── is allowed to destroy VM?
```
That would keep QEMU independend.
</details>

<details>
 <summary><h3>HYVE - Bridge networking</h3></summary>

```
NetworkConfig
    │
    ├── Mode: NetworkBridge
    ├── Interface: br0
    └── MAC: 52:54:00:12:34:56
             │
             ▼
        QEMU virtio-net
             │
             ▼
           br0
             │
             ▼
          DHCP
             │
             ▼
     192.168.0.42/24
```

```
hyve create
    ↓
vm.Definition
    ↓
/var/lib/hyve/vms/<VM>/vm.json
    ↓
hyve run
    ↓
hyved
    ↓
qemu.Config.Network
    ↓
QEMU Bridge br0
    ↓
MAC 52:54:00:12:34:11
```
</details>

<details>
 <summary><h3>HYVE - Dashboard (TUI)</h3></summary>

`hyve dashboard` opens a terminal UI showing the resource usage of the host
and of all VMs. Everything approaching a limit is highlighted and listed
under **ALERTS** (yellow = warning, red = critical).

```
hyve dashboard
      │
      │ {"command":"stats"}  (every --interval)
      ▼
    hyved
      ├── /proc/stat, /proc/meminfo, statfs   → host CPU, memory, swap, storage
      ├── /proc/<qemu-pid>/stat + status      → VM CPU (of its vCPUs), host RSS
      ├── qcow2 header + file blocks           → disk image virtual / allocated size
      ├── QMP virtio-balloon guest-stats       → guest memory usage
      └── QGA guest-get-fsinfo                 → guest filesystem usage
```

Shown values:

| Section | Values |
|---------|--------|
| Host | CPU, memory, swap, storage of the VM state directory, allocated vCPU / RAM / provisioned disk (overcommit) |
| VMs | CPU (relative to the vCPUs), memory (guest view via balloon, otherwise host RSS marked with `*`), fullest guest filesystem (otherwise image allocation), image sizes |
| Alerts | every value above the thresholds, memory overcommit, thin-provisioned images that could outgrow the free storage |

Options:

```sh
hyve dashboard --interval 2s --warn 75 --crit 90
hyve dashboard --once   # print one snapshot, e.g. for scripts or ssh
```

Keys: `q` quit, `r` refresh, `s` change sorting (usage, name, cpu, memory, disk), `↑`/`↓` scroll.

Guest memory requires the virtio balloon driver in the guest (included in
the Linux kernel), guest filesystems require the QEMU guest agent.
</details>

## Prerequisites to build from source

- docker
- optional w/o dependency problems or on macos: vscode with dev container

in dev container
```sh
sudo apt update
sudo apt install -y \
    iproute2 \
    isc-dhcp-client \
    iputils-ping \
    dnsmasq \
    isc-dhcp-client \
    qemu-system-x86 \
    qemu-utils
```

Check KVM is available:
```sh
ls -l /dev/kvm
```

## How to build from source

The target OS is linux with KVM acceleration support. For development you can also run on MacOS in a dev container but w/o KVM feature.

```sh
go mod tidy
make build
```

## Get Started

hyve need additional rights, so use `sudo` or the dev container (root).
Started this way, hyved and every QEMU process run as root and hyved logs a
warning. For production, run hyved as the unprivileged `hyve` user, see
[Privileges](#privileges).

1. Start the HYVE daemon (hyved)
```sh
./bin/hyved
```

2. Show HYVE CLI help about available commands

CLI help:
```sh
./bin/hyve
```

shows running VMs:
```sh
./bin/hyve list
```

download an ISO
```sh
cd tmp
wget ...
```


create a VM config
```sh
./bin/hyve create test --cpus 1 --memory 512 --drive disk:10G --drive cdrom:$(pwd)/tmp/nocloud-amd64.iso
```
start this VM
```sh
./bin/hyve run test
```

after the OS installation, remove the installer ISO, so the VM boots from its disk
```sh
./bin/hyve eject test
```
This removes the cdrom drive from the VM definition. If the VM is running, the
medium is also ejected immediately, so a reboot from inside the guest (e.g. at
the end of the installer) no longer boots the live ISO again.

create a VM config with a bridge network
```sh
./bin/hyve create test \
  --cpus 1 \
  --memory 512 \
  --drive disk:10G \
  --drive cdrom:$(pwd)/tmp/nocloud-amd64.iso \
  --network bridge \
  --interface br0
```
start this VM
```sh
./bin/hyve run test
```

## How to test a custom QEMU configuration

```sh
mkdir tmp && cd tmp
```

place a test ISO, e.g. talos linux which requires graphical output instead of serial
```sh
wget https://factory.talos.dev/?arch=amd64&platform=nocloud&schematic-id=df23a85b80a3e6e1c04b009713cea469ddf98f3046d8892e7991c33dcb519fa2&target=cloud&version=1.14.1
cd ..
```

```sh
sudo ./bin/hyve create test --cpus 2 --memory 2048 --drive disk:10G --drive cdrom:$(pwd)/tmp/nocloud-amd64.iso
```

shows the files in the directory /var/lib/hyve/vms/test an, which was created by Hyve-VM 
```sh
sudo find /var/lib/hyve/vms/test -maxdepth 2 -type f -ls
```

test your QEMU configuration
```sh
sudo qemu-system-x86_64 \
  -enable-kvm \
  -cpu host \
  -m 2048 \
  -smp 2 \
  -cdrom $(pwd)/tmp/nocloud-amd64.iso \
  -drive file=/var/lib/hyve/vms/test/disk-0.qcow2,format=qcow2,if=virtio \
  -display none \
  -vnc unix:/tmp/test-vnc.sock
```

expose the VNC socket to VNC TCP for e.g. a remote-viewer app
```sh
sudo socat TCP-LISTEN:5900,reuseaddr,fork UNIX-CONNECT:/tmp/test-vnc.sock
```


## Testing

### Run all tests

```sh
go test ./...
```

<details>
 <summary><h3>Testsuite for QEMU features</h3></summary>

Testsuite for all QEMU features
```sh
go test ./internal/qemu -v -timeout 120s
```

Check QEMU-Network arguments
```sh
go test ./internal/qemu -run TestNetworkArgs -v
```

Check QEMU-Guest DCHP bridge
```sh
go test ./internal/qemu -run TestGuestDHCP -v
```

Check QEMU-QGA Ping
```sh
go test ./internal/qemu -run TestGuestPing -v
```
</details>

<details>
 <summary><h3>Network testing in the dev container</h3></summary>

Setup network

```sh
sudo ./testdata/host/network-test.sh setup
```

test QEMU network bridge feature

```sh
sudo ./testdata/host/qemu-bridge-test.sh
```

set Test-IP for `br0`

```sh
sudo ip addr add 10.99.0.1/24 dev br0
sudo ip link set br0 up
```

Dev Container / HYVE Host
```
br0
 │
 └── hyve-tap0
       │
       ▼
     QEMU
       │
       ▼
   Debian Guest
      ens3
```

Test Layer-3 path with ping to host
```sh
ping -c 4 10.99.0.1
```

```
Debian Guest
  10.99.0.2
      │
     ens3
      │
     QEMU
      │
 hyve-tap0
      │
     br0
  10.99.0.1
      │
 Dev Container
```

Bridge: ✅

TAP: ✅

QEMU → TAP: ✅

TAP → Bridge: ✅

Guest NIC: ✅

Guest ↔ Host: ✅


DHCP test
```
    Dev Container
      │
    QEMU
      │
      ▼
    hyve-tap0
      │
      ▼
 ┌────┴────────────┐
 │   br0           │
 │192.168.100.1/24 │
 └────┬────────────┘
      │
      ▼
    dnsmasq
      │
      ▼
  Debian Guest
  ens3 DHCP → 192.168.100.157/24
      │
      ▼
    QGA guest-network-get-interfaces
```

TAP-Connection: ✅

Bridge: ✅

Guest ↔ Host: ✅

DHCP: ✅

automatic Guest-IP: ✅

Default Route: ✅

Run a VM
```
hyve run <VM>
      │
      ▼
   hyved
      │
      ├── create TAP
      ├── mount TAP to br0
      ├── start QEMU
      └── Guest get IP from DHCP
```

Runs now with br0, TAP/ QEMO, DHCP
```
hyve run test
      │
      ▼
    hyved
      │
      ├── Bridge: br0
      │
      ├── TAP / QEMU
      │
      ▼
    Guest
      │
      ├── DHCP
      ▼
192.168.100.77/24
```
</details>


<details>
 <summary><h3>Target structure</h3></summary>


```
TestGuestDHCP
    │
    ├── 1. prepare Testnetwork
    │      ├── check br0
    │      └── DHCP verfügbar
    │
    ├── 2. QEMU starten
    │      └── TAP → br0
    │
    ├── 3. Auf QGA warten
    │
    ├── 4. Guest-IP über QGA ermitteln
    │
    ├── 5. Prüfen:
    │      ├── IPv4 vorhanden
    │      ├── erwartetes Interface
    │      └── nicht 169.254.x.x
    │
    └── 6. Netzwerk testen
           └── Guest → Host / Host → Guest
```

Iterated development
```
today
  │
  ├── QEMU
  ├── KVM
  ├── QGA
  ├── br0
  └── DHCP
       │
       ▼
TestGuestDHCP
       │
       ▼
network package
       │
       ▼
hyved as clean Daemon
       │
       ▼
Debian USB Host
       │
       ▼
┌──────────────────────┐
│        HYVE          │
│                      │
│ VM lifecycle         │
│ QEMU/KVM             │
│ Networking           │
│ DHCP                 │
│ QGA                  │
└──────────────────────┘
       │
       ▼
   bootable USB-Host
```

QEMU starts network
```
QEMU
 │
 ├── QGA
 │
 └── virtio NIC
       │
       ▼
      TAP
       │
       ▼
      br0
       │
       ▼
     DHCP
       │
       ▼
 Guest eth0
```

Networkpath
```
QEMU
  │
  │ virtio
  ▼
ens3
  │
  ▼
hyve-tap0
  │
  ▼
br0
  │
  ▼
dnsmasq
  │
  ▼
192.168.100.96/24
```

Run in dev container
```sh
go test ./internal/qemu -run TestGuestDHCP -v -timeout 90s
```

```
Host
 │
 ├── br0 = 192.168.100.1/24
 │    │
 │    └── hyve-tap0
 │          │
 │          ▼
 │        QEMU
 │          │
 │        ens3
 │          │
 │          ▼
 │       DHCP
 │          │
 │          ▼
 │     192.168.100.x
 │
 └── QGA
      └── GuestNetworkInterfaces()
```


```
GuestExec(...)
    │
    ├── guest-exec
    │      └── PID
    │
    └── guest-exec-status
           ├── stdout
           ├── stderr
           └── exit code
```

</details>

<details>
 <summary><h3>Network components</h3></summary>

tap.go
```
CreateTAP("hyve-test0")
        │
        ▼
/dev/net/tun
        │
        ▼
TUNSETIFF
        │
        ▼
hyve-test0
        │
        ▼
TAP.Close()
```

bridge.go
```
CreateBridge()
     │
     ├── if exists → created=false
     │
     └── created   → created=true
                              │
                              ▼
                           Close()
                              │
                         delete Bridge
```
</details>

<details>
 <summary><h3>Connect TAP with Bridge</h3></summary>

```
CreateBridge("br0")
        │
        ▼
CreateTAP("hyve-tap0")
        │
        ▼
bridge.AddInterface(tap.name)
        │
        ▼
      br0
       │
       └── hyve-tap0
```
</details>

<details>
 <summary><h3>How to test with DHCP in dev container</h3></summary>

```sh
apt-get update
apt-get install -y dnsmasq
```

check if subnet is free
```sh
ip route | grep '192.168.50'
```

if free then create
```sh
ip addr add 192.168.50.1/24 dev br0
ip link set br0 up
```

create a config

```sh
cat > /tmp/hyve-dnsmasq.conf <<'EOF'
interface=br0
bind-interfaces
port=0
dhcp-authoritative
dhcp-range=192.168.50.100,192.168.50.200,255.255.255.0,1h
log-dhcp
EOF
```

start DHCP in foreground and keep terminal open
```sh
dnsmasq --no-daemon --conf-file=/tmp/hyve-dnsmasq.conf
```

check in another terminal the gast should have assigned an IP

```sh
python3 - <<'PY'
import socket, json, time

path = "/run/hyve/qga/nettest.sock"

for attempt in range(6):
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as s:
        s.settimeout(5)
        s.connect(path)
        s.sendall((json.dumps({
            "execute": "guest-network-get-interfaces"
        }) + "\n").encode())
        result = json.loads(s.makefile().readline())

    for interface in result.get("return", []):
        if interface.get("name") == "ens3":
            print(json.dumps(interface, indent=2))

    time.sleep(5)
PY
```

That checked this flow
```
QEMU → TAP (hv-nettest-…) → br0 → dnsmasq (DHCP) → Gast erhält IPv4
```

shows information about the VM including network
```sh
./bin/hyve info nettest
```

</details>

## Privileges

hyved does not run as root, and every VM runs as its own user. The systemd
units in `deploy/host/etc/systemd/system/` split the work like this:

| Who | Runs as | Capabilities | Why |
|---|---|---|---|
| `hyve-network.service` | root | all | sets up `br0` once at boot |
| `hyve-launcher` | root | `CAP_SETUID`, `CAP_SETGID`, `CAP_KILL` | start QEMU as a VM user, signal it |
| `hyved` | `hyve` (+ group `kvm`) | `CAP_NET_ADMIN` | create TAP interfaces and attach them to the bridge |
| QEMU | its own UID per VM (+ group `kvm`) | none | runs the guest |
| `qemu-img`, `xorriso` | `hyve` | none | create disks and cloud-init seeds |
| `hyve` CLI | root or a member of group `hyve` | none | access to `/run/hyve/hyved.sock` |

Why this matters: QEMU emulates devices for the guest and is the component a
VM escape attacks. Such an attacker gets the UID of that one VM: no
capabilities, no access to HYVE's files, the sockets or other VMs, and no
way to signal or read other QEMU processes.

How it works:

* **No file access for QEMU.** hyved opens disks, ISOs and the TAP, creates
  the QMP, QGA and serial sockets, and passes everything as file descriptors
  (`-add-fd` + `/dev/fdset/N`, `-chardev socket,fd=N`, `-netdev tap,fd=N`).
  QEMU cannot even open its own disk by path.
* **VNC without a QEMU listener.** QEMU runs with `-vnc none`; hyved accepts
  connections on `/run/hyve/console/<vm>.sock` and hands each one to QEMU
  via QMP (`getfd` + `add_client`).
* **hyve-launcher** is a small root helper with only the three capabilities
  above. It accepts connections from the user `hyve` only, starts nothing
  but `qemu-system-*`, and picks a free UID from
  `HYVE_VM_UID_BASE` (default 2000000000) to `+HYVE_VM_UID_COUNT` (default
  65536). A compromised hyved can therefore not become root. When hyved
  disconnects, the launcher stops its VMs; when the launcher dies, the VMs
  die with it.
* hyved clears its ambient capabilities at startup, so `qemu-img` and
  `xorriso` do not inherit `CAP_NET_ADMIN`. This needs a build without cgo
  (`make build` sets `CGO_ENABLED=0`); a cgo build refuses to start with
  ambient capabilities.
* QEMU runs with its seccomp sandbox (`-sandbox on,...`), which blocks
  privilege changes, process spawning and obsolete system calls. Disable it
  with `HYVE_QEMU_SANDBOX=off` for QEMU builds without seccomp support.
* `NoNewPrivileges=yes` and further hardening in the units:
  `systemd-analyze security` rates hyved 3.8 and hyve-launcher 3.9 (the
  previous root hyved: 9.4).

Install:
```sh
sudo install -m 0644 deploy/host/etc/sysusers.d/hyve.conf /etc/sysusers.d/
sudo systemd-sysusers
sudo install -m 0755 bin/hyve bin/hyved bin/hyve-launcher /usr/local/bin/
sudo install -m 0644 deploy/host/etc/systemd/system/hyve* /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now hyve-launcher.socket
sudo systemctl restart hyved
```

On the first start systemd changes the owner of an existing `/var/lib/hyve`
to `hyve`.

Modes:

* **systemd (production):** as above.
* **`sudo ./bin/hyved` (development):** hyved runs as root and gives every
  VM its own user itself; it logs a warning.
* **hyved as `hyve` without hyve-launcher:** QEMU runs as `hyve`, without a
  user per VM; hyved logs a warning.
* `HYVE_QEMU_DISPLAY` other than `none` (a local window) needs the desktop
  user's session, so VMs then run without their own user.

Things to know:

* Disk images (`--drive disk:IMAGE`), ISOs and cloud-init files outside
  `/var/lib/hyve` must be readable by the user `hyve`. Paths that `hyve`
  cannot read, such as block devices or other users' home directories, can
  no longer be attached to a VM.
* `/dev/net/tun` must be accessible (mode `0666` on common distributions);
  the kernel checks `CAP_NET_ADMIN` when hyved creates a TAP.
* `/dev/kvm` must be usable by the group `kvm` (the default with udev).
* A custom `HYVE_STATE_DIR` must be added to the hyved unit with
  `ReadWritePaths=`.
* To run hyved manually without root, e.g. for testing (QEMU then runs as
  `hyve` unless hyve-launcher runs):
  ```sh
  sudo install -d -o hyve -g hyve -m 0750 /run/hyve /var/lib/hyve
  sudo setpriv --reuid hyve --regid hyve --init-groups \
    --inh-caps -all,+net_admin --ambient-caps -all,+net_admin \
    --bounding-set -all,+net_admin --no-new-privs ./bin/hyved
  ```

### Use hyve without sudo

hyved gives the group `hyve` access to its socket (`0660`, group set via
`HYVE_SOCKET_GROUP`, default `hyve`). Add administrators to it:
```sh
sudo usermod -aG hyve $USER    # then log in again
hyve list
```

Membership in `hyve` means full control over all VMs, including attaching
any file the user `hyve` can read as a disk. Grant it like administrative
access to HYVE. `hyve console` works without access to
`/run/hyve/console`: hyved opens the VNC connection and passes it to the
CLI as a file descriptor.

Why this matters: QEMU emulates devices for the guest and is the component a
VM escape attacks. As root, such an escape owns the host; as `hyve` it only
reaches HYVE's own files. In addition:

* hyved clears its ambient capabilities at startup, so child processes do
  not inherit `CAP_NET_ADMIN`. This needs a build without cgo
  (`make build` sets `CGO_ENABLED=0`); a cgo build refuses to start with
  ambient capabilities.
* QEMU runs with its seccomp sandbox (`-sandbox on,...`), which blocks
  privilege changes, process spawning and obsolete system calls. Disable it
  with `HYVE_QEMU_SANDBOX=off` for QEMU builds without seccomp support.
* `NoNewPrivileges=yes` and the other hardening options in the unit lower
  `systemd-analyze security hyved.service` from 9.4 to 3.8.

Install:
```sh
sudo install -m 0644 deploy/host/etc/sysusers.d/hyve.conf /etc/sysusers.d/
sudo systemd-sysusers
sudo install -m 0755 bin/hyve bin/hyved /usr/local/bin/
sudo install -m 0644 deploy/host/etc/systemd/system/*.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl restart hyved
```

On the first start systemd changes the owner of an existing `/var/lib/hyve`
to `hyve`.

Things to know:

* Disk images (`--drive disk:IMAGE`), ISOs and cloud-init files outside
  `/var/lib/hyve` must be readable by the user `hyve`. Paths that `hyve`
  cannot read, such as block devices or other users' home directories, can
  no longer be attached to a VM.
* `/dev/net/tun` must be accessible (mode `0666` on common distributions);
  the kernel checks `CAP_NET_ADMIN` when hyved creates a TAP.
* A custom `HYVE_STATE_DIR` must be added to the unit with `ReadWritePaths=`.
* To run hyved manually without root, e.g. for testing:
  ```sh
  sudo install -d -o hyve -g hyve -m 0750 /run/hyve /var/lib/hyve
  sudo setpriv --reuid hyve --regid hyve --init-groups \
    --inh-caps -all,+net_admin --ambient-caps -all,+net_admin \
    --bounding-set -all,+net_admin --no-new-privs ./bin/hyved
  ```

## Releases

see [CHANGELOG](CHANGELOG.md)
