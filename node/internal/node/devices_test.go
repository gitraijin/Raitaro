package node

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestDevices(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string) {
		os.MkdirAll(filepath.Dir(root+name), 0o755)
		if err := os.WriteFile(root+name, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pci := func(slot, vendor string, nodes ...string) {
		put("/sys/bus/pci/devices/"+slot+"/class", "0x030000\n")
		put("/sys/bus/pci/devices/"+slot+"/vendor", vendor+"\n")
		for _, n := range nodes {
			put("/sys/bus/pci/devices/"+slot+"/drm/"+n+"/dev", "")
			put("/dev/dri/"+n, "")
		}
	}
	paths := func(words string) []string { return passOn(root, words).Paths }
	if p := paths("any serial"); len(p) != 0 {
		t.Fatal(p)
	}
	pci("0000:00:02.0", "0x8086", "card0", "renderD128")
	pci("0000:01:00.0", "0x10de")
	pci("0000:02:00.0", "0x1234", "card3") // a virtual machine's screen
	if p := paths("nvidia"); len(p) != 0 {
		t.Error("no driver, but", p)
	}
	if p := paths("any"); !slices.Equal(p, []string{"/dev/dri/card0", "/dev/dri/renderD128"}) {
		t.Error(p)
	}
	put("/dev/nvidia0", "")
	put("/dev/nvidiactl", "")
	put(nvidiaLibs+"/libcuda.so.1", "")
	d := passOn(root, "any")
	if !slices.Equal(d.Paths, []string{"/dev/nvidia0", "/dev/nvidiactl"}) || d.Files["/usr/lib/x86_64-linux-gnu/libcuda.so.1"] != nvidiaLibs+"/libcuda.so.1" {
		t.Error(d)
	}
	pci("0000:03:00.0", "0x1002", "card1", "renderD129")
	if d := passOn(root, "amd"); d.AMD || len(d.Paths) != 2 {
		t.Error("without /dev/kfd it only decodes films:", d)
	}
	put("/dev/kfd", "")
	put("/dev/ttyACM0", "")
	if d := passOn(root, "amd serial"); !d.AMD || !slices.Equal(d.Paths, []string{"/dev/dri/card1", "/dev/dri/renderD129", "/dev/kfd", "/dev/ttyACM0"}) {
		t.Error(d)
	}
	if l := deviceList(root); len(l) != 4 {
		t.Error(l)
	}
	for text, want := range map[string]string{"serial any": "any serial", "": "", "amd": "amd"} {
		if got, err := checkDevices(text, []string{"gpu", "serial"}); err != nil || got != want {
			t.Error(text, got, err)
		}
	}
	for _, bad := range []string{"amd nvidia", "/dev/sda", "any any"} {
		if _, err := checkDevices(bad, []string{"gpu"}); err == nil {
			t.Error(bad)
		}
	}
	if _, err := checkDevices("serial", []string{"gpu"}); err == nil {
		t.Error("serial, not asked for")
	}
}
