package node

// Graphics cards and USB sticks for added apps that ask for "gpu" or "serial".
// They get them only if somebody chose so. What is passed on is looked up each
// time the app is set up or started: in a cluster every machine has its own,
// and one without a card runs the app on the processor.

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

func fieldsOf(s string) []string         { return strings.Fields(s) }
func joinWords(l []string) string        { return strings.Join(l, " ") }
func devicesPath(conf, id string) string { return filepath.Join(conf, id, "devices") }

func readDevices(conf, id string) string {
	data, _ := os.ReadFile(devicesPath(conf, id))
	return joinWords(fieldsOf(string(data)))
}

func setDevices(id, words string) error {
	if readDevices(appConfigRoot, id) == words {
		return nil
	}
	if err := os.MkdirAll(filepath.Join(appConfigRoot, id), 0o700); err != nil {
		return err
	}
	_, err := WriteFile(devicesPath(appConfigRoot, id), []byte(words+"\n"), 0o600, 0, 0)
	return err
}

// The driver of NVIDIA lives outside the containers; the image keeps the parts
// a program needs under the names it looks for.
const nvidiaLibs = "/usr/lib/raitaro/nvidia"

var vendors = map[string]string{"0x10de": "nvidia", "0x1002": "amd", "0x8086": "intel"}

type card struct {
	kind  string
	paths []string // empty: there is a card, but no driver for it here
}

// findCards looks for graphics cards; root is / (the test has another).
func findCards(root string) []card {
	var cards []card
	devs, _ := filepath.Glob(root + "/sys/bus/pci/devices/*/class")
	for _, f := range devs {
		class, _ := os.ReadFile(f)
		vendor, _ := os.ReadFile(filepath.Join(filepath.Dir(f), "vendor"))
		kind := vendors[string(bytes.TrimSpace(vendor))]
		if !bytes.HasPrefix(class, []byte("0x03")) || kind == "" {
			continue
		}
		c := card{kind: kind}
		nodes, _ := filepath.Glob(filepath.Dir(f) + "/drm/*")
		for _, d := range nodes {
			if name := filepath.Base(d); strings.HasPrefix(name, "renderD") || strings.HasPrefix(name, "card") && !strings.Contains(name, "-") {
				c.paths = append(c.paths, "/dev/dri/"+name)
			}
		}
		if !slices.ContainsFunc(c.paths, func(p string) bool { return strings.Contains(p, "renderD") }) {
			c.paths = nil // only a picture on the screen
		}
		switch kind {
		case "amd":
			if len(c.paths) > 0 && exists(root+"/dev/kfd") {
				c.paths = append(c.paths, "/dev/kfd")
			}
		case "nvidia":
			c.paths = nil
			if nv, _ := filepath.Glob(root + "/dev/nvidia[0-9]*"); len(nv) > 0 && exists(root+"/dev/nvidiactl") {
				for _, p := range append(nv, root+"/dev/nvidiactl", root+"/dev/nvidia-uvm", root+"/dev/nvidia-uvm-tools", root+"/dev/nvidia-modeset") {
					if exists(p) {
						c.paths = append(c.paths, strings.TrimPrefix(p, root))
					}
				}
			}
		}
		slices.Sort(c.paths)
		cards = append(cards, c)
	}
	return cards
}

func findSerial(root string) []string {
	var out []string
	for _, pattern := range []string{"ttyUSB*", "ttyACM*"} {
		found, _ := filepath.Glob(root + "/dev/" + pattern)
		for _, f := range found {
			out = append(out, strings.TrimPrefix(f, root))
		}
	}
	return out
}

// deviceList is what this machine could pass on.
func deviceList(root string) []api.Device {
	list := []api.Device{}
	for _, c := range findCards(root) {
		list = append(list, api.Device{Kind: c.kind, Ready: len(c.paths) > 0})
	}
	if len(findSerial(root)) > 0 {
		list = append(list, api.Device{Kind: "serial", Ready: true})
	}
	return list
}

// passOn picks what the words ask for from what is there.
func passOn(root, words string) pack.Devices {
	var d pack.Devices
	want := fieldsOf(words)
	cards := findCards(root)
	for _, kind := range []string{"nvidia", "amd", "intel"} { // the strongest first
		if !slices.Contains(want, kind) && (!slices.Contains(want, "any") || len(d.Paths) > 0) {
			continue
		}
		for _, c := range cards {
			if c.kind == kind {
				d.Paths = append(d.Paths, c.paths...)
				d.AMD = d.AMD || kind == "amd" && slices.Contains(c.paths, "/dev/kfd")
			}
		}
		if kind == "nvidia" && len(d.Paths) > 0 {
			libs, _ := os.ReadDir(root + nvidiaLibs)
			d.Files = map[string]string{}
			for _, l := range libs {
				d.Files["/usr/lib/x86_64-linux-gnu/"+l.Name()] = nvidiaLibs + "/" + l.Name()
			}
		}
	}
	if slices.Contains(want, "serial") {
		d.Paths = append(d.Paths, findSerial(root)...)
	}
	slices.Sort(d.Paths)
	d.Paths = slices.Compact(d.Paths)
	for _, p := range d.Paths {
		if fi, err := os.Stat(root + p); err == nil {
			if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Gid != 0 && !slices.Contains(d.Groups, int(st.Gid)) {
				d.Groups = append(d.Groups, int(st.Gid))
			}
		}
	}
	return d
}
