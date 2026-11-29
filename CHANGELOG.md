# Changelog

Description see [README](README.md)


## Unreleased

✅ hyved runs as the unprivileged user `hyve` with only `CAP_NET_ADMIN` (systemd unit, `/etc/sysusers.d/hyve.conf`)

✅ QEMU, qemu-img and xorriso start without capabilities: hyved clears its ambient capabilities at startup

✅ QEMU receives the TAP as an open descriptor (`-netdev tap,fd=3`) instead of opening it by name

✅ QEMU seccomp sandbox enabled (`HYVE_QEMU_SANDBOX=off` to disable)

✅ Members of the group `hyve` can use the hyve CLI without sudo (`HYVE_SOCKET_GROUP`)

✅ hyve console receives the VNC connection from hyved as a file descriptor; the CLI needs no access to `/run/hyve/console`

✅ Every VM runs as its own user: hyve-launcher (root with only CAP_SETUID, CAP_SETGID, CAP_KILL) starts QEMU with a free UID from `HYVE_VM_UID_BASE`

✅ QEMU needs no file access: disks, ISOs, QMP/QGA/serial sockets and the TAP are passed as file descriptors, VNC clients via QMP `add_client`

✅ systemd hardening (`systemd-analyze security`: hyved 9.4 → 3.8, hyve-launcher 3.9)


## Release v0.1

✅ TestNetworkArgs

✅ TestGuestDHCP

✅ TestGuestPing

✅ QGA with VirtIO-Serial

✅ DHCP with TAP → br0

✅ Guest get an IPv4: 192.168.100.157/24

✅ QGA has connectivity to read the Guest-Netzwerkinterfaces

✅ common QEMU-Test-Startup

✅ KVM-acceleration support in the tests

HYVE scope

```
HYVE x86_64
├── Linux Host
├── QEMU/KVM
├── hyved
├── hyve CLI
├── Bridge Networking
├── DHCP Guest-IP
├── QGA
├── hyve info
├── Port Exposure
└── Boot from USB-Stick
```

HYVE Live-System

```
USB
 │
 ▼
Debian minimal
 │
 ├── hyved.service
 │
 ├── br0
 │
 ├── QEMU/KVM
 │
 └── /var/lib/hyve
       │
       └── VMs
```

Host bootstrap system

```
/etc/hyve/
    hyve.conf

/etc/systemd/system/
    hyved.service

/usr/local/bin/
    hyve
    hyved

/var/lib/hyve/
    vms/

/run/hyve/
    qmp/
    qga/
    console/
```
