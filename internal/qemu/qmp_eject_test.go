package qemu

import "testing"

func TestEject(t *testing.T) {
	socket, commands := fakeQMP(t, `{}`)

	client, err := ConnectQMP(socket)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	if err := client.Eject(CDROMDeviceID(0)); err != nil {
		t.Fatal(err)
	}

	client.Close()

	got := commands()
	if len(got) != 2 || got[1] != "eject" {
		t.Fatalf("commands = %v, want [qmp_capabilities eject]", got)
	}
}

func TestCDROMDeviceID(t *testing.T) {
	if got := CDROMDeviceID(1); got != "cdrom1" {
		t.Fatalf("CDROMDeviceID(1) = %q", got)
	}
}
