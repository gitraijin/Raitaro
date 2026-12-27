package node

// Disks for the data. A machine begins with /data on its system disk. Here it
// moves to disks of its own, as a RAID (Linux md) or a single disk; a single
// one is a RAID 1 with one member, so a mirror can join later.
//
// The move: storage-job makes the array and copies /data while everything goes
// on, until little is left. Then the machine restarts; early on that boot, before
// anything uses /data, the rest is copied and checked, and only then the
// plan on the EFI partition says "pool". If something fails before that, the
// machine goes on with the old partition, untouched.
//
// From then on /data comes from the pool or not at all: the old partition is
// never a way back, because an old database of lnd costs channels. It is wiped
// after the first good start from the pool.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"raitaro/internal/api"
)

const (
	storageConf   = "/boot/raitaro-storage.conf" // read by systemd-raitaro-storage-generator
	storageStatus = "/run/raitaro-storage.json"  // what the job is doing
	storageError  = "/var/lib/raitaro/storage-error"
	poolKey       = "/var/lib/raitaro/pool.key" // on the encrypted /var
	poolName      = "raitaro-data"
	poolCrypt     = "raitaro-pool"
	poolStage     = "/run/raitaro-pool"
	oldData       = "/dev/disk/by-partlabel/raitaro-data"
	storageUnit   = "raitaro-storage-job"
	diskSpare     = 100 << 20 // left free on each disk: the next one may be a bit smaller
)

// The levels, how few disks they need, and what is left of n disks.
var raidLevels = []string{"single", "raid1", "raid5", "raid6", "raid10"}

func raidMin(level string) int {
	return map[string]int{"single": 1, "raid1": 2, "raid5": 3, "raid6": 4, "raid10": 4}[level]
}

func usable(level string, sizes []uint64) uint64 {
	if len(sizes) == 0 || len(sizes) < raidMin(level) {
		return 0
	}
	small, n := slices.Min(sizes), uint64(len(sizes))
	switch level {
	case "single", "raid1":
		return small
	case "raid5":
		return small * (n - 1)
	case "raid6":
		return small * (n - 2)
	case "raid10":
		return small * n / 2
	}
	return 0
}

type lsblk struct {
	Name, Path, Type, Model, Serial, Tran, FSType, Label, PartLabel, UUID string
	Size                                                                  uint64
	Rota                                                                  bool
	RM                                                                    bool
	Mountpoints                                                           []string
	Children                                                              []lsblk
}

func (d lsblk) walk(f func(lsblk)) {
	f(d)
	for _, c := range d.Children {
		c.walk(f)
	}
}

func readDisks() ([]lsblk, error) {
	out, err := exec.Command("lsblk", "--json", "--bytes", "--output",
		"NAME,PATH,TYPE,SIZE,MODEL,SERIAL,TRAN,FSTYPE,LABEL,PARTLABEL,UUID,ROTA,RM,MOUNTPOINTS").Output()
	if err != nil {
		return nil, err
	}
	return parseDisks(out)
}

func parseDisks(data []byte) ([]lsblk, error) {
	var in struct{ Blockdevices []lsblk }
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(in.Blockdevices, func(d lsblk) bool {
		return d.Type != "disk" || d.Size < 1<<30 || strings.HasPrefix(d.Name, "zram")
	}), nil
}

// diskUse: "system", "pool", "used" (mounted or part of something else), or ""
// for one that can be taken. old says what is on it all the same.
func diskUse(d lsblk) (use, old string) {
	var marks []string
	d.walk(func(p lsblk) {
		if strings.HasPrefix(p.PartLabel, "raitaro-pool") {
			use = "pool"
		}
		if use == "" && (p.PartLabel == "raitaro-var" || p.PartLabel == "raitaro-data") {
			use = "system"
		}
		if m := cmpOr(p.Label, cmpOr(p.PartLabel, p.FSType)); m != "" && !slices.Contains(marks, m) {
			marks = append(marks, m)
		}
	})
	if use == "" {
		d.walk(func(p lsblk) {
			for _, m := range p.Mountpoints {
				if m != "" {
					use = "used"
				}
			}
			if p.Type != "disk" && p.Type != "part" {
				use = "used"
			}
		})
	}
	if use == "" { // what the backups go to is not to be erased by mistake
		targets := readBackupConf().Targets
		d.walk(func(p lsblk) {
			if p.UUID != "" && slices.ContainsFunc(targets, func(t api.BackupTarget) bool { return t.Kind == "disk" && t.Address == p.UUID }) {
				use = "backup"
			}
		})
	}
	return use, strings.Join(marks[:min(len(marks), 4)], ", ")
}

type smart struct {
	Status struct{ Passed *bool } `json:"smart_status"`
	Temp   struct{ Current int }  `json:"temperature"`
	On     struct{ Hours int }    `json:"power_on_time"`
	Wear   struct {
		Used int `json:"percentage_used"`
	} `json:"nvme_smart_health_information_log"`
	Table struct {
		Table []struct {
			ID  int
			Raw struct{ Value int64 }
		}
	} `json:"ata_smart_attributes"`
}

// readSmart asks the disk how it is. "" for one that does not say.
func readSmart(path string, d *api.Disk) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "smartctl", "--json", "-H", "-A", "-n", "standby,0", path).Output()
	judge(out, d)
}

func judge(out []byte, d *api.Disk) {
	var s smart
	if json.Unmarshal(out, &s) != nil || s.Status.Passed == nil {
		return
	}
	d.Temperature, d.Hours, d.Worn, d.Health = s.Temp.Current, s.On.Hours, s.Wear.Used, "ok"
	for _, a := range s.Table.Table {
		// Sectors that were replaced, wait for it, or could not be read.
		if (a.ID == 5 || a.ID == 197 || a.ID == 198) && a.Raw.Value > 0 {
			d.Bad += a.Raw.Value
		}
	}
	if d.Bad > 0 || d.Worn >= 90 {
		d.Health = "worn"
	}
	if !*s.Status.Passed {
		d.Health = "failing"
	}
}

func storagePlan() map[string]string {
	m := map[string]string{}
	data, _ := os.ReadFile(storageConf)
	for _, l := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(l, "="); ok && !strings.HasPrefix(l, "#") {
			m[k] = v
		}
	}
	return m
}

func writePlan(m map[string]string) error {
	text := "# Where /data is -- written by raitarod, read by\n# systemd-raitaro-storage-generator on every boot.\n"
	for _, k := range sortedKeys(m) {
		text += k + "=" + m[k] + "\n"
	}
	// The EFI partition is FAT: a new file next to it, then the name.
	if err := os.WriteFile(storageConf+".new", []byte(text), 0o644); err != nil {
		return err
	}
	syscall.Sync()
	if err := os.Rename(storageConf+".new", storageConf); err != nil {
		return err
	}
	syscall.Sync()
	return nil
}

func poolDevice() string {
	if d, err := filepath.EvalSymlinks("/dev/md/" + poolName); err == nil {
		return d
	}
	// After a boot it may have another name; its own knows it.
	found, _ := filepath.Glob("/sys/block/md*/md/array_state")
	for _, f := range found {
		dev := "/dev/" + strings.Split(f, "/")[3]
		out, _ := exec.Command("mdadm", "--detail", "--export", dev).Output()
		if regexp.MustCompile(`(?m)^MD_NAME=(.*:)?` + poolName + `$`).Match(out) {
			return dev
		}
	}
	return ""
}

var recoveryRe = regexp.MustCompile(`(recovery|resync|reshape|check)\s*=\s*([\d.]+)%`)

// readPool describes the array: how many disks it has and should have, and
// what it is doing.
func readPool() *api.Pool {
	dev := poolDevice()
	plan := storagePlan()
	if dev == "" {
		if plan["state"] == "pool" {
			return &api.Pool{State: "failed", Level: plan["level"]}
		}
		return nil
	}
	sys := "/sys/block/" + filepath.Base(dev) + "/md/"
	read := func(name string) string { return strings.TrimSpace(readText(sys + name)) }
	n, _ := strconv.Atoi(strings.Fields(read("raid_disks") + " 0")[0])
	missing, _ := strconv.Atoi(read("degraded"))
	p := &api.Pool{Level: strings.TrimSpace(read("level")), Disks: n, Missing: missing, State: "ok", Progress: -1, Encrypted: plan["luks"] != ""}
	if p.Level == "raid1" && n == 1 {
		p.Level = "single"
	}
	if size, err := strconv.ParseUint(strings.TrimSpace(readText("/sys/block/"+filepath.Base(dev)+"/size")), 10, 64); err == nil {
		p.Size = size * 512
	}
	doing := read("sync_action")
	if missing > 0 {
		p.State = "degraded"
	}
	if doing != "idle" && doing != "" && doing != "frozen" {
		if m := recoveryRe.FindStringSubmatch(mdstatOf(readText("/proc/mdstat"), filepath.Base(dev))); m != nil {
			f, _ := strconv.ParseFloat(m[2], 64)
			p.Progress, p.Doing = f/100, doing
		}
	}
	if s := read("array_state"); s == "inactive" || s == "clear" {
		p.State = "failed"
	}
	return p
}

func mdstatOf(text, dev string) string {
	_, rest, ok := strings.Cut(text, dev+" :")
	if !ok {
		return ""
	}
	part, _, _ := strings.Cut(rest, "\n\n")
	return part
}

// Storage is what the machine has of disks, and what is going on with them.
func (n *Node) localStorage() api.Storage {
	out := api.Storage{Disks: []api.Disk{}, Plan: storagePlan()["state"], Offers: []api.RaidOffer{}}
	list, err := readDisks()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	free := []uint64{}
	for _, d := range list {
		use, old := diskUse(d)
		x := api.Disk{Name: d.Name, Model: strings.TrimSpace(d.Model), Serial: d.Serial, Size: d.Size, Spinning: d.Rota, Bus: d.Tran, Use: use, Old: old, Removable: d.RM}
		readSmart(d.Path, &x)
		if use == "" {
			free = append(free, d.Size)
		}
		out.Disks = append(out.Disks, x)
	}
	out.Pool = readPool()
	if out.Pool == nil {
		for _, l := range raidLevels {
			if len(free) >= raidMin(l) {
				out.Offers = append(out.Offers, api.RaidOffer{Level: l, Min: raidMin(l)})
			}
		}
	}
	out.Job = readStorageJob()
	if out.Job == nil {
		if text, err := os.ReadFile(storageError); err == nil {
			out.Job = &api.StorageJob{Phase: "failed", Progress: -1, Error: strings.TrimSpace(string(text))}
		}
	}
	out.Total, out.Free = disk()
	return out
}

func readStorageJob() *api.StorageJob {
	return jobIn(storageStatus, func() bool { return exec.Command("systemctl", "is-active", "--quiet", storageUnit).Run() == nil })
}

func jobIn(path string, running func() bool) *api.StorageJob {
	read := func() *api.StorageJob {
		data, err := os.ReadFile(path)
		var j api.StorageJob
		if err != nil || json.Unmarshal(data, &j) != nil {
			return nil
		}
		return &j
	}
	open := func(j *api.StorageJob) bool { return j != nil && j.Error == "" && j.Phase != "ready" }
	j := read()
	if open(j) && !running() {
		// It may have come to its end since the file was read.
		if j = read(); open(j) {
			j.Error = "it was interrupted"
		}
	}
	return j
}

// checkStorage looks at what somebody asked for before anything is touched.
func checkStorage(list []lsblk, pool *api.Pool, action string, r api.StorageRequest, used uint64) error {
	sizes := []uint64{}
	for i, name := range r.Disks {
		j := slices.IndexFunc(list, func(d lsblk) bool { return d.Name == name })
		if j < 0 || slices.Contains(r.Disks[:i], name) {
			return fmt.Errorf("there is no disk %q", name)
		}
		if use, _ := diskUse(list[j]); use != "" {
			return fmt.Errorf("%s is in use", name)
		}
		sizes = append(sizes, list[j].Size)
	}
	switch action {
	case "create":
		if pool != nil {
			return errors.New("there is a pool already")
		}
		if !slices.Contains(raidLevels, r.Level) {
			return fmt.Errorf("level must be one of %s", strings.Join(raidLevels, ", "))
		}
		if len(sizes) < raidMin(r.Level) || r.Level == "single" && len(sizes) != 1 {
			return fmt.Errorf("%s needs %d disks", r.Level, raidMin(r.Level))
		}
		if r.Level == "raid10" && len(sizes)%2 != 0 {
			return errors.New("raid10 needs an even number of disks")
		}
		if room := usable(r.Level, sizes); room/100*93 < used+used/20 {
			return errors.New("the data does not fit on these disks")
		}
	case "add":
		if pool == nil || pool.State == "failed" {
			return errors.New("there is no pool to add to")
		}
		if len(r.Disks) != 1 {
			return errors.New("one disk at a time")
		}
		if pool.Missing == 0 && pool.Level == "raid10" {
			return errors.New("a raid10 cannot grow by one disk")
		}
		if pool.Doing != "" {
			return errors.New("the pool is busy, wait until that is done")
		}
	case "replace":
		j := slices.IndexFunc(list, func(d lsblk) bool { return d.Name == r.Old })
		if pool == nil || j < 0 {
			return errors.New("choose a disk of the pool")
		}
		if use, _ := diskUse(list[j]); use != "pool" || len(r.Disks) != 1 {
			return errors.New("choose a disk of the pool and one that is free")
		}
		if pool.Doing != "" || pool.Missing > 0 {
			return errors.New("the pool is busy or misses a disk; add the new one instead")
		}
	default:
		return errors.New("action must be create, finish, cancel, add or replace")
	}
	return nil
}

// StorageAction starts one step on this machine or another of the cluster.
func (n *Node) StorageAction(ctx context.Context, machine, action string, r api.StorageRequest) (*api.StorageStarted, error) {
	if c := n.Cluster(); c != nil && machine != "" {
		i := slices.IndexFunc(c.Members, func(m Member) bool { return m.node() == machine })
		if i < 0 || !c.Members[i].data() {
			return nil, errors.New("no such machine")
		}
		if m := c.Members[i]; m.ID != c.Self {
			var out api.StorageStarted
			err := callPeer(ctx, c, m, "POST", "/storage/"+action, r, &out)
			return &out, err
		}
	}
	return n.localStorageAction(ctx, action, r)
}

func (n *Node) localStorageAction(ctx context.Context, action string, r api.StorageRequest) (*api.StorageStarted, error) {
	if !dataReady() {
		return nil, errors.New("the data disk is not mounted")
	}
	r.Recovery = ""
	n.storageMu.Lock()
	defer n.storageMu.Unlock()
	job := readStorageJob()
	started := &api.StorageStarted{}
	switch action {
	case "cancel":
		if storagePlan()["state"] == "pool" {
			return nil, errors.New("the data has moved already")
		}
		os.Remove(storageError)
		return started, startStorageJob("cancel", api.StorageRequest{})
	case "finish":
		if job == nil || job.Phase != "ready" {
			return nil, errors.New("the copy is not ready yet")
		}
		if c := n.Cluster(); c != nil && n.leads() && len(c.Members) > 1 {
			return nil, errors.New("Lightning runs on this machine; switch it to another one first")
		}
		plan := storagePlan()
		plan["state"] = "move"
		if err := writePlan(plan); err != nil {
			return nil, err
		}
		go func() {
			time.Sleep(2 * time.Second)
			run("", "systemctl", "reboot")
		}()
		return started, nil
	}
	if job != nil && job.Error == "" && !(job.Phase == "ready" && action == "copy") {
		return nil, errors.New("the disks are busy, wait until that is done")
	}
	if action == "copy" { // again, after a restart in between or a failure
		if storagePlan()["state"] != "copy" {
			return nil, errors.New("there is no copy to go on with")
		}
		os.Remove(storageError)
		return started, startStorageJob("copy", api.StorageRequest{})
	}
	list, err := readDisks()
	if err != nil {
		return nil, err
	}
	total, free := disk()
	if err := checkStorage(list, readPool(), action, r, total-free); err != nil {
		return nil, err
	}
	if action == "create" {
		if locked, err := isLUKS(oldData); err != nil {
			return nil, err
		} else if locked {
			if started.Recovery, err = recoveryKey(); err != nil {
				return nil, err
			}
			r.Recovery = started.Recovery
		}
	}
	os.Remove(storageError)
	return started, startStorageJob(action, r)
}

// startStorageJob runs outside raitarod: its mounts have to be seen by the
// rest of the system, and a restart of raitarod must not break it off.
func startStorageJob(action string, r api.StorageRequest) error {
	in, _ := json.Marshal(r)
	if err := os.WriteFile(storageStatus+".in", in, 0o600); err != nil {
		return err
	}
	setStorageJob(api.StorageJob{Phase: action, Progress: -1})
	run("", "systemctl", "stop", storageUnit)
	run("", "systemctl", "reset-failed", storageUnit)
	return run("", "systemd-run", "--quiet", "--collect", "--unit="+storageUnit, "--property=IOSchedulingClass=idle", "--property=Nice=10",
		"/usr/bin/raitarod", "--storage-job", action)
}

func setStorageJob(j api.StorageJob) {
	data, _ := json.Marshal(j)
	WriteFile(storageStatus, data, 0o600, 0, 0)
}

// StorageJob is raitarod --storage-job ACTION.
func StorageJob(action string) error {
	var r api.StorageRequest
	data, err := os.ReadFile(storageStatus + ".in")
	os.Remove(storageStatus + ".in") // the recovery key may be in it
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err == nil {
		err = storageJob(action, r)
	}
	if err != nil {
		setStorageJob(api.StorageJob{Phase: action, Progress: -1, Error: err.Error()})
	}
	return err
}

func storageJob(action string, r api.StorageRequest) error {
	switch action {
	case "create":
		return createPool(r)
	case "copy":
		if err := mountStage(storagePlan()); err != nil {
			return err
		}
		return copyLive()
	case "cancel":
		if err := dropPool(); err != nil {
			return err
		}
		return os.Remove(storageStatus)
	case "add", "replace":
		part, err := poolPartition(r.Disks[0])
		if err != nil {
			return err
		}
		if action == "add" {
			err = addDisk(part)
		} else {
			err = replaceDisk(r.Old, part)
		}
		if err != nil {
			return err
		}
		return os.Remove(storageStatus)
	}
	return errors.New("unknown job")
}

// poolPartition gives a disk one partition for the pool and returns it.
func poolPartition(name string) (string, error) {
	dev := "/dev/" + name
	if err := run("", "wipefs", "--all", "--quiet", dev); err != nil {
		return "", err
	}
	size, err := strconv.ParseUint(strings.TrimSpace(readText("/sys/block/"+name+"/size")), 10, 64)
	if err != nil {
		return "", err
	}
	sectors := (size*512-diskSpare)/512/2048*2048 - 2048
	err = run(fmt.Sprintf("label: gpt\nstart=2048, size=%d, type=A19D880F-05FC-4D3B-A006-743F0F84911E, name=\"raitaro-pool\"\n", sectors), "sfdisk", "--quiet", "--wipe=always", "--wipe-partitions=always", dev)
	if err != nil {
		return "", err
	}
	run("", "udevadm", "settle", "--timeout=20")
	for _, p := range []string{dev + "1", dev + "p1"} {
		if exists(p) {
			run("", "wipefs", "--all", "--quiet", p)
			return p, nil
		}
	}
	return "", fmt.Errorf("%s did not take a partition", name)
}

func createPool(r api.StorageRequest) error {
	setStorageJob(api.StorageJob{Phase: "prepare", Progress: -1})
	var parts []string
	for _, d := range r.Disks {
		p, err := poolPartition(d)
		if err != nil {
			return err
		}
		parts = append(parts, p)
	}
	level := r.Level
	args := []string{"--create", "/dev/md/" + poolName, "--run", "--metadata=1.2", "--homehost=any", "--name=" + poolName}
	switch level {
	case "single":
		args = append(args, "--level=1", "--force", "--bitmap=internal")
	case "raid5":
		args = append(args, "--level=5", "--consistency-policy=ppl") // a power cut cannot mix old and new
	default:
		args = append(args, "--level="+strings.TrimPrefix(level, "raid"), "--bitmap=internal")
	}
	args = append(append(args, "--raid-devices="+strconv.Itoa(len(parts))), parts...)
	if err := run("", "mdadm", args...); err != nil {
		return err
	}
	run("", "udevadm", "settle", "--timeout=20")
	dev, plan := poolDevice(), map[string]string{"state": "copy", "level": level}
	if dev == "" {
		return errors.New("the new array did not come up")
	}
	if r.Recovery != "" {
		key := make([]byte, 64)
		f, err := os.Open("/dev/urandom")
		if err != nil {
			return err
		}
		_, err = f.Read(key)
		f.Close()
		if err != nil {
			return err
		}
		if _, err := WriteFile(poolKey, key, 0o600, 0, 0); err != nil {
			return err
		}
		if err := luksFormat(dev, r.Recovery); err != nil {
			return err
		}
		if err := run(lines(r.Recovery), "cryptsetup", "luksAddKey", "--batch-mode", dev, poolKey); err != nil {
			return err
		}
		if err := run("", "cryptsetup", "open", "--key-file", poolKey, dev, poolCrypt); err != nil {
			return err
		}
		out, err := exec.Command("cryptsetup", "luksUUID", dev).Output()
		if err != nil {
			return err
		}
		plan["luks"] = strings.TrimSpace(string(out))
		dev = "/dev/mapper/" + poolCrypt
	}
	if err := run("", "mkfs.ext4", "-q", "-L", "raitaro-pool", dev); err != nil {
		return err
	}
	out, err := exec.Command("blkid", "-c", "/dev/null", "-s", "UUID", "-o", "value", dev).Output()
	if err != nil {
		return err
	}
	plan["uuid"] = strings.TrimSpace(string(out))
	if err := writePlan(plan); err != nil {
		return err
	}
	if err := os.MkdirAll(poolStage, 0o700); err != nil {
		return err
	}
	if err := run("", "mount", "-o", "noatime,nosuid,nodev", dev, poolStage); err != nil {
		return err
	}
	return copyLive()
}

// copyLive copies while the node works; each round has less to do. What was
// written meanwhile is caught up with on the next start.
func copyLive() error {
	last := time.Duration(0)
	for round := 1; ; round++ {
		begun, stop := time.Now(), make(chan struct{})
		go func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(3 * time.Second):
				}
				p := -1.0
				if round == 1 {
					from, to := usedOf(dataDir), usedOf(poolStage)
					p = min(.99, float64(to)/float64(max(from, 1)))
				}
				setStorageJob(api.StorageJob{Phase: "copy", Progress: p})
			}
		}()
		err := rsyncData()
		close(stop)
		if err != nil {
			return err
		}
		took := time.Since(begun)
		if took < 2*time.Minute || round >= 5 || round > 1 && took > last*3/4 {
			break
		}
		last = took
	}
	setStorageJob(api.StorageJob{Phase: "ready", Progress: 1})
	return nil
}

func usedOf(dir string) uint64 {
	var s syscall.Statfs_t
	if syscall.Statfs(dir, &s) != nil {
		return 0
	}
	return (s.Blocks - s.Bfree) * uint64(s.Bsize)
}

func rsyncData(more ...string) error {
	args := append([]string{"-aHAXS", "--numeric-ids", "--delete", "--one-file-system", "--modify-window=-1", "--exclude=/lost+found"}, more...)
	out, err := exec.Command("rsync", append(args, dataDir+"/", poolStage+"/")...).CombinedOutput()
	var e *exec.ExitError
	if errors.As(err, &e) && (e.ExitCode() == 24 || e.ExitCode() == 23 && len(more) == 0) {
		return nil // files that went away while we read: the next round knows
	}
	if err != nil {
		return errors.New(cmpOr(lastLines(string(out), 3), err.Error()))
	}
	if slices.Contains(more, "--dry-run") && strings.TrimSpace(string(out)) != "" {
		return fmt.Errorf("the copy differs: %s", lastLines(string(out), 3))
	}
	return nil
}

func dropPool() error {
	run("", "umount", poolStage)
	run("", "cryptsetup", "close", poolCrypt)
	if dev := poolDevice(); dev != "" {
		if err := run("", "mdadm", "--stop", dev); err != nil {
			return err
		}
	}
	list, err := readDisks()
	if err != nil {
		return err
	}
	for _, d := range list {
		if use, _ := diskUse(d); use == "pool" {
			for _, p := range d.Children {
				run("", "mdadm", "--zero-superblock", p.Path)
			}
			if err := run("", "wipefs", "--all", "--quiet", d.Path); err != nil {
				return err
			}
		}
	}
	os.Remove(poolKey)
	if err := os.Remove(storageConf); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// mountStage brings the new disks up where they are filled.
func mountStage(plan map[string]string) error {
	if mounted(poolStage) {
		return nil
	}
	// The array may take half a minute to come up without one of its disks.
	for i := 0; poolDevice() == "" && i < 90; i++ {
		time.Sleep(time.Second)
	}
	dev := poolDevice()
	if dev == "" {
		return errors.New("the new disks are not there")
	}
	run("", "mdadm", "--readwrite", dev)
	if plan["luks"] != "" && !exists("/dev/mapper/"+poolCrypt) {
		if err := run("", "cryptsetup", "open", "--key-file", poolKey, dev, poolCrypt); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(poolStage, 0o700); err != nil {
		return err
	}
	if err := run("", "mount", "-o", "noatime,nosuid,nodev", "UUID="+plan["uuid"], poolStage); err != nil {
		return err
	}
	return nil
}

// StorageMove is raitarod --storage-move, before anything uses /data: the last
// round of the copy. Whatever goes wrong, the old partition stays in charge.
func StorageMove() error {
	plan := storagePlan()
	if plan["state"] != "move" {
		return nil
	}
	err := storageMove(plan)
	if err == nil {
		log.Print("the data is on the new disks, restarting with them")
		return run("", "systemctl", "--no-block", "reboot")
	}
	log.Printf("the data stays where it was: %v", err)
	plan["state"] = "copy"
	return errors.Join(writePlan(plan), os.WriteFile(storageError, []byte(err.Error()+"\n"), 0o600))
}

func storageMove(plan map[string]string) error {
	if !dataReady() {
		return errors.New("the old data disk is not mounted")
	}
	if err := mountStage(plan); err != nil {
		return err
	}
	if err := run("", "mount", "-o", "remount,ro", dataDir); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			run("", "umount", poolStage)
			run("", "mount", "-o", "remount,rw", dataDir)
		}
	}()
	if err := rsyncData("--partial"); err != nil {
		return err
	}
	syscall.Sync()
	// What must not be wrong is read again, byte by byte; the rest by name,
	// size and time.
	if err := rsyncData("--dry-run", "--itemize-changes"); err != nil {
		return err
	}
	for _, d := range []string{"lnd", "postgres", "raitaro", "etcd"} {
		if !exists(filepath.Join(dataDir, d)) {
			continue
		}
		out, err := exec.Command("rsync", "-aHAXc", "--numeric-ids", "--delete", "--dry-run", "--itemize-changes",
			filepath.Join(dataDir, d)+"/", filepath.Join(poolStage, d)+"/").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "" {
			return fmt.Errorf("the copy of %s differs: %s", d, lastLines(string(out), 3))
		}
	}
	if err := run("", "umount", poolStage); err != nil {
		return err
	}
	plan["state"], plan["old"] = "pool", "keep"
	if err := writePlan(plan); err != nil {
		return err
	}
	done = true
	return nil
}

// forgetOldData wipes the partition the data came from, once the machine has
// been running from the pool for a while.
func (n *Node) forgetOldData() {
	plan := storagePlan()
	if plan["state"] != "pool" || plan["old"] != "keep" || !dataReady() || sysinfo().Uptime < 600 {
		return
	}
	var data syscall.Stat_t
	pool := cmpOr(map[bool]string{true: "/dev/mapper/" + poolCrypt}[plan["luks"] != ""], poolDevice())
	real, err := filepath.EvalSymlinks(pool)
	var st syscall.Stat_t
	if err != nil || syscall.Stat(dataDir, &data) != nil || syscall.Stat(real, &st) != nil || data.Dev != st.Rdev {
		return // /data is not what the plan says: touch nothing
	}
	if locked, _ := isLUKS(oldData); locked {
		run("", "cryptsetup", "close", poolName)
		run("", "cryptsetup", "erase", "--batch-mode", oldData)
	}
	if err := run("", "wipefs", "--all", "--quiet", oldData); err != nil {
		log.Printf("the old data partition: %v", err)
		return
	}
	plan["old"] = "wiped"
	if err := writePlan(plan); err == nil {
		log.Print("the old data partition is wiped, /data lives on the pool")
	}
}

func waitForPool(dev string) {
	for {
		time.Sleep(3 * time.Second)
		p := readPool()
		if p == nil || p.Doing == "" {
			return
		}
		setStorageJob(api.StorageJob{Phase: "sync", Progress: p.Progress})
	}
}

func addDisk(part string) error {
	dev, p := poolDevice(), readPool()
	if dev == "" || p == nil {
		return errors.New("the pool is not there")
	}
	if err := run("", "mdadm", "--manage", dev, "--add", part); err != nil {
		return err
	}
	if p.Missing > 0 {
		waitForPool(dev) // it takes the place of the missing one
		return nil
	}
	if p.Level == "raid5" { // the log against mixed stripes cannot grow along
		if err := run("", "mdadm", "--grow", dev, "--consistency-policy=resync"); err != nil {
			return err
		}
	}
	args := []string{"--grow", dev, "--raid-devices=" + strconv.Itoa(p.Disks+1)}
	if p.Disks == 1 {
		args = append(args, "--force")
	}
	if err := run("", "mdadm", args...); err != nil {
		return err
	}
	waitForPool(dev)
	if p.Level == "raid5" {
		if err := run("", "mdadm", "--grow", dev, "--consistency-policy=ppl"); err != nil {
			return err
		}
	}
	if p.Level == "raid5" || p.Level == "raid6" {
		return growPool(dev)
	}
	return nil
}

func growPool(dev string) error {
	fs := dev
	if storagePlan()["luks"] != "" {
		if err := run("", "cryptsetup", "resize", "--key-file", poolKey, poolCrypt); err != nil {
			return err
		}
		fs = "/dev/mapper/" + poolCrypt
	}
	return run("", "resize2fs", fs)
}

func replaceDisk(old, part string) error {
	dev := poolDevice()
	if dev == "" {
		return errors.New("the pool is not there")
	}
	was := ""
	for _, p := range []string{"/dev/" + old + "1", "/dev/" + old + "p1"} {
		if exists(p) {
			was = p
		}
	}
	if was == "" {
		return errors.New("the old disk has no part in the pool")
	}
	if err := run("", "mdadm", "--manage", dev, "--add", part); err != nil {
		return err
	}
	// Copied from the old one while that still reads, so the pool is whole all
	// the time.
	if err := run("", "mdadm", "--manage", dev, "--replace", was, "--with", part); err != nil {
		return err
	}
	waitForPool(dev)
	if err := run("", "mdadm", "--manage", dev, "--remove", was); err != nil {
		return err
	}
	run("", "mdadm", "--zero-superblock", was)
	return run("", "wipefs", "--all", "--quiet", "/dev/"+old)
}

// storageWarnings are for the status page.
func storageWarnings() []string {
	var out []string
	switch p := readPool(); {
	case p == nil:
	case p.State == "failed":
		out = append(out, "the data disks did not come up; nothing starts without them")
	case p.State == "degraded" && p.Doing == "":
		out = append(out, "a disk of the data pool is missing or has failed")
	}
	return out
}

// Storage lists the disks of every machine.
func (n *Node) Storage(ctx context.Context) []api.Storage {
	own := n.localStorage()
	own.Self = true
	c := n.Cluster()
	if c == nil || c.Secrets == nil {
		if s := n.Setup(); s != nil {
			own.Name = s.Name
		}
		return []api.Storage{own}
	}
	list := []api.Storage{}
	for _, m := range c.Members {
		if !m.data() {
			continue
		}
		s := own
		if m.ID != c.Self {
			s = api.Storage{}
			ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
			if callPeer(ctx, c, m, "GET", "/storage", nil, &s) != nil {
				s = api.Storage{Offline: true}
			}
			cancel()
		}
		s.ID, s.Name = m.node(), m.Name
		list = append(list, s)
	}
	return list
}

// watchStorage looks after the disks now and then.
func (n *Node) watchStorage(ctx context.Context) {
	for {
		w := storageWarnings()
		n.mu.Lock()
		n.diskProblems = w
		n.mu.Unlock()
		n.forgetOldData()
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}
