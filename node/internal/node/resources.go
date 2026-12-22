package node

// What the machine and each app use: processor, memory, disk, network. The
// kernel counts it per control group; every container and every service has one.

import (
	"context"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const (
	usageEvery  = 5 * time.Second
	usageKept   = 60 // samples in the history: five minutes
	cgroupSlice = "/sys/fs/cgroup/system.slice"
)

// usageServices are the parts of the node itself, by their unit.
var usageServices = map[string][]string{
	"bitcoind": {"bitcoind.service"}, "lnd": {"lnd.service"},
	"postgres": {"raitaro-postgres.service"}, "etcd": {"raitaro-etcd.service"},
	"raitarod": {"raitarod.service"},
}

type counters struct {
	at          time.Time
	busy, total uint64            // ticks of all processors
	in, out     uint64            // bytes
	groups      map[string]uint64 // cgroup -> microseconds
}

type usage struct {
	mu       sync.Mutex
	last     counters
	now      api.Machine
	projects map[string][]string // app -> its cgroups
	lookedAt time.Time
	sizes    map[string]uint64
	sizing   bool
	sizedAt  time.Time
}

func readText(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

func number(s string) uint64 {
	n, _ := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
	return n
}

// cpuTicks reads the first line of /proc/stat.
func cpuTicks(stat string) (busy, total uint64) {
	line, _, _ := strings.Cut(stat, "\n")
	for i, f := range strings.Fields(line) {
		if i == 0 || i > 8 { // guest time is in user time already
			continue
		}
		n := number(f)
		total += n
		if i != 4 && i != 5 { // idle, iowait
			busy += n
		}
	}
	return
}

// netBytes sums up the network cards; what goes through a bridge or a tunnel
// goes through one of them, too.
func netBytes(dev string, card func(name string) bool) (in, out uint64) {
	for _, line := range strings.Split(dev, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		f := strings.Fields(rest)
		if !ok || len(f) < 9 || !card(strings.TrimSpace(name)) {
			continue
		}
		in += number(f[0])
		out += number(f[8])
	}
	return
}

// keyed reads one "name value" line of a kernel file.
func keyed(text, key string) uint64 {
	for _, line := range strings.Split(text, "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == key {
			return number(f[1])
		}
	}
	return 0
}

// groupMemory is what a group really holds: files the kernel may drop from
// its cache at any time do not count.
func groupMemory(dir string) uint64 {
	all, cache := number(readText(dir+"/memory.current")), keyed(readText(dir+"/memory.stat"), "inactive_file")
	return all - min(all, cache)
}

// temperature is the hottest sensor in degrees, 0 without one (a VM).
func temperature() float64 {
	hot := 0.0
	files, _ := filepath.Glob("/sys/class/thermal/thermal_zone*/temp")
	for _, name := range []string{"coretemp", "k10temp", "cpu_thermal", "zenpower"} {
		dirs, _ := filepath.Glob("/sys/class/hwmon/hwmon*")
		for _, d := range dirs {
			if strings.TrimSpace(readText(d+"/name")) == name {
				more, _ := filepath.Glob(d + "/temp*_input")
				files = append(files, more...)
			}
		}
	}
	for _, f := range files {
		if v := float64(number(readText(f))) / 1000; v > hot && v < 150 {
			hot = v
		}
	}
	return hot
}

func (n *Node) watchUsage(ctx context.Context) {
	for {
		n.usage.sample(ctx)
		select {
		case <-ctx.Done():
			return
		case <-time.After(usageEvery):
		}
	}
}

func (u *usage) sample(ctx context.Context) {
	if time.Since(u.lookedAt) > 15*time.Second {
		u.projects, u.lookedAt = containerGroups(ctx), time.Now()
	}
	groups := map[string][]string{}
	for id, dirs := range u.projects {
		groups["app/"+id] = dirs
	}
	for id, units := range usageServices {
		groups["service/"+id] = units
	}
	c := counters{at: time.Now(), groups: map[string]uint64{}}
	c.busy, c.total = cpuTicks(readText("/proc/stat"))
	c.in, c.out = netBytes(readText("/proc/net/dev"), func(name string) bool {
		_, err := os.Stat("/sys/class/net/" + name + "/device")
		return err == nil
	})
	mem := readText("/proc/meminfo")
	m := api.Machine{Cores: strings.Count(readText("/proc/stat"), "\ncpu"), Temperature: temperature(),
		MemTotal: keyed(mem, "MemTotal:") << 10, Items: []api.Usage{}}
	m.MemUsed = m.MemTotal - min(m.MemTotal, keyed(mem, "MemAvailable:")<<10)
	m.DiskTotal, m.DiskFree = disk()

	span := c.at.Sub(u.last.at).Seconds()
	if u.last.total != 0 && c.total > u.last.total {
		m.CPU = float64(c.busy-u.last.busy) / float64(c.total-u.last.total)
		m.NetIn, m.NetOut = rate(c.in, u.last.in, span), rate(c.out, u.last.out, span)
	}
	for key, dirs := range groups {
		kind, id, _ := strings.Cut(key, "/")
		it := api.Usage{ID: id, Kind: kind}
		there := false
		for _, d := range dirs {
			stat := readText(filepath.Join(cgroupSlice, d, "cpu.stat"))
			if stat == "" {
				continue
			}
			there = true
			c.groups[d] = keyed(stat, "usage_usec")
			if before, ok := u.last.groups[d]; ok && m.Cores > 0 {
				it.CPU += rate(c.groups[d], before, span) / 1e6 / float64(m.Cores)
			}
			it.Mem += groupMemory(filepath.Join(cgroupSlice, d))
		}
		if there {
			it.CPU = min(1, it.CPU)
			m.Items = append(m.Items, it)
		}
	}
	slices.SortFunc(m.Items, func(a, b api.Usage) int { return strings.Compare(a.Kind+a.ID, b.Kind+b.ID) })

	u.mu.Lock()
	defer u.mu.Unlock()
	if u.last.total != 0 { // the first sample has nothing to compare with
		share := 0.0
		if m.MemTotal > 0 {
			share = float64(m.MemUsed) / float64(m.MemTotal)
		}
		keep := func(h []float64, v float64) []float64 {
			h = append(slices.Clone(h), math.Round(v*1000)/1000)
			return h[max(0, len(h)-usageKept):]
		}
		m.CPUHistory, m.MemHistory = keep(u.now.CPUHistory, m.CPU), keep(u.now.MemHistory, share)
	}
	u.last, u.now = c, m
}

func rate(now, before uint64, seconds float64) float64 {
	if now < before || seconds <= 0 {
		return 0
	}
	return float64(now-before) / seconds
}

// containerGroups: which control groups belong to which app.
func containerGroups(ctx context.Context) map[string][]string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "docker", "ps", "--no-trunc", "--format", `{{.ID}} {{.Label "com.docker.compose.project"}}`).Output()
	groups := map[string][]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			if id, ok := strings.CutPrefix(f[1], "raitaro-"); ok {
				groups[id] = append(groups[id], "docker-"+f[0]+".scope")
			}
		}
	}
	return groups
}

// machine is the newest sample. Somebody is looking, so the sizes of the data
// folders are measured again when they are old; that takes a while on a big
// disk and happens on the side.
func (u *usage) machine() api.Machine {
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.sizing && dataReady() && time.Since(u.sizedAt) > 15*time.Minute {
		u.sizing = true
		go func() {
			sizes := map[string]uint64{"service/bitcoind": folderSize(dataDir + "/bitcoin"), "service/lnd": folderSize(lndDir), "service/files": folderSize(pack.FilesDir)}
			for _, id := range allInstalled() {
				sizes["app/"+id] = folderSize(appData(id))
			}
			u.mu.Lock()
			defer u.mu.Unlock()
			u.sizes, u.sizing, u.sizedAt = sizes, false, time.Now()
		}()
	}
	m := u.now
	m.Items = slices.Clone(m.Items)
	for key, size := range u.sizes {
		kind, id, _ := strings.Cut(key, "/")
		i := slices.IndexFunc(m.Items, func(x api.Usage) bool { return x.Kind == kind && x.ID == id })
		if i < 0 && size > 0 {
			m.Items = append(m.Items, api.Usage{ID: id, Kind: kind, Disk: size})
		} else if i >= 0 {
			m.Items[i].Disk = size
		}
	}
	return m
}

func blocksOf(fi fs.FileInfo) uint64 {
	if s, ok := fi.Sys().(*syscall.Stat_t); ok {
		return uint64(s.Blocks) * 512
	}
	return 0
}

// folderSize counts the blocks on the disk; Bitcoin's and database files can
// have holes.
func folderSize(dir string) uint64 {
	var sum uint64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if fi, err := d.Info(); err == nil {
			sum += blocksOf(fi)
		}
		return nil
	})
	return sum
}

// Resources are the machine's, in a cluster those of every machine that answers.
func (n *Node) Resources(ctx context.Context) ([]api.Machine, error) {
	own := n.localResources()
	c := n.Cluster()
	if c == nil || c.Secrets == nil {
		return []api.Machine{own}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	list := make([]api.Machine, len(c.Members))
	var wg sync.WaitGroup
	for i, m := range c.Members {
		if m.ID == c.Self {
			own.Name, own.Self = m.Name, true
			list[i] = own
			continue
		}
		list[i] = api.Machine{Name: m.Name, Items: []api.Usage{}}
		if !m.data() {
			continue
		}
		wg.Go(func() {
			var x api.Machine
			if callPeer(ctx, c, m, "GET", "/resources", nil, &x) == nil {
				x.Name, x.Self = m.Name, false
				list[i] = x
			}
		})
	}
	wg.Wait()
	return slices.DeleteFunc(list, func(m api.Machine) bool { return m.MemTotal == 0 }), nil
}

func (n *Node) localResources() api.Machine {
	m := n.usage.machine()
	m.Self = true
	if s := n.Setup(); s != nil {
		m.Name = s.Name
	}
	return m
}
