# Changelog

Description see [README](README.md)


## Unreleased

✅ hyved runs as the unprivileged user `hyve` with only `CAP_NET_ADMIN` (systemd unit, `/etc/sysusers.d/hyve.conf`)

✅ QEMU, qemu-img and xorriso start without capabilities: hyved clears its ambient capabilities at startup

✅ QEMU receives the TAP as an open descriptor (`-netdev tap,fd=3`) instead of opening it by name

✅ QEMU seccomp sandbox enabled (`HYVE_QEMU_SANDBOX=off` to disable)

✅ Members of the group `hyve` can use the hyve CLI without sudo (`HYVE_SOCKET_GROUP`)

✅ hyve console receives the VNC connection from hyved as a file descriptor; the CLI needs no access to `/run/hyve/console`

✅ systemd hardening for hyved.service (`systemd-analyze security`: 9.4 → 3.8)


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
