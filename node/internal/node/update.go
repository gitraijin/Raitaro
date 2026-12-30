package node

// Updates write the inactive system slot and let the machine reboot into it.
// The state of an update lives in StateDir/update.json: /var belongs to no
// slot, so the machine that comes up after the reboot still knows about the
// update and can fall back to the old one when it is not healthy.
//
// The order of the steps matters. A power loss at any point leaves a machine
// that still boots the old system: the boot selection changes last, and an
// update that never got its reboot in is marked aborted.

import (
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	updateFile   = StateDir + "/update.json"
	espDir       = "/boot"
	efiLinuxDir  = espDir + "/EFI/Linux"
	efiKeepDir   = espDir + "/EFI/Raitaro"
	updateGrace  = 2 * time.Minute // the new system may take this long to prove healthy
	updateMaxTry = 5               // after this many unhealthy boots: give up and keep the old system
)

type updateState struct {
	State       string    `json:"state"` // trying, done, aborted, rolled-back
	Step        string    `json:"step,omitempty"`
	FromVersion string    `json:"from_version,omitempty"`
	ToVersion   string    `json:"to_version,omitempty"`
	FromHash    string    `json:"from_roothash,omitempty"`
	ToHash      string    `json:"to_roothash,omitempty"`
	OldUKI      string    `json:"old_uki,omitempty"`
	NewUKI      string    `json:"new_uki,omitempty"`
	Attempts    int       `json:"attempts,omitempty"`
	StartedAt   time.Time `json:"started_at,omitempty"`
	UpdatedAt   time.Time `json:"updated_at,omitempty"`
}

func loadUpdate() (*updateState, error) {
	data, err := os.ReadFile(updateFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	st := &updateState{}
	if err := json.Unmarshal(data, st); err != nil {
		return nil, fmt.Errorf("update.json: %w", err)
	}
	return st, nil
}

func saveUpdate(st *updateState) error {
	st.UpdatedAt = time.Now()
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	_, err = WriteFile(updateFile, append(data, '\n'), 0o600, 0, 0)
	return err
}

// runningRootHash is the roothash= of the system that is up now.
func runningRootHash() (string, error) {
	data, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return "", err
	}
	for _, tok := range strings.Fields(string(data)) {
		if strings.HasPrefix(tok, "roothash=") {
			return tok[len("roothash="):], nil
		}
	}
	return "", errors.New("this system does not boot by roothash")
}

// updateArtifacts are the files of one release, as image/build.sh leaves them.
type updateArtifacts struct {
	dir      string
	root     string // the erofs image of the system
	verity   string // its hash image
	uki      string // the unified kernel image
	version  string
	kernel   string
	rootHash string

	// Of a signed release (release.go): the images are packed, these are the unpacked ones.
	rootSize, veritySize int64
	rootSum, veritySum   string
}

func findArtifacts(dir string) (*updateArtifacts, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	art := &updateArtifacts{dir: dir}
	var ukis []string
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		switch {
		case strings.HasSuffix(name, ".root-x86-64-verity.raw"):
			art.verity = filepath.Join(dir, name)
		case strings.HasSuffix(name, ".root-x86-64.raw"):
			art.root = filepath.Join(dir, name)
		case strings.HasSuffix(name, ".efi"):
			ukis = append(ukis, filepath.Join(dir, name))
		}
	}
	if art.root == "" || art.verity == "" {
		return nil, errors.New("the directory needs one root and one root-verity image (.root-x86-64.raw)")
	}
	var found []string
	var infos []*ukiInfo
	for _, u := range ukis {
		info, err := parseUKI(u)
		if err == nil {
			found = append(found, u)
			infos = append(infos, info)
		}
	}
	if len(found) == 0 {
		return nil, errors.New("the directory holds no unified kernel image with a roothash")
	}
	if len(found) > 1 {
		return nil, errors.New("the directory holds more than one unified kernel image")
	}
	art.uki, art.kernel, art.rootHash = found[0], infos[0].kernel, infos[0].rootHash
	if infos[0].version != "" {
		art.version = infos[0].version
	}
	if art.version == "" {
		// fall back to the name build.sh gives the artifacts
		base := filepath.Base(art.root)
		if i := strings.Index(base, "raitaro_"); i == 0 {
			art.version = strings.TrimSuffix(base[len("raitaro_"):], ".root-x86-64.raw")
		}
	}
	return art, nil
}

type ukiInfo struct {
	kernel, rootHash, version string
}

// parseUKI reads the .cmdline, .uname and .osrel sections of a unified kernel
// image. It is a plain PE parse: the sections hold what mkosi puts there.
func parseUKI(path string) (*ukiInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	head := make([]byte, 64)
	if _, err := f.ReadAt(head, 0); err != nil {
		return nil, err
	}
	if string(head[0:2]) != "MZ" {
		return nil, errors.New(path + " is not a PE file")
	}
	peOff := int(binary.LittleEndian.Uint32(head[0x3c:0x40]))
	pe := make([]byte, 6)
	if _, err := f.ReadAt(pe, int64(peOff)); err != nil {
		return nil, err
	}
	if string(pe[0:4]) != "PE\x00\x00" {
		return nil, errors.New(path + " has no PE header")
	}
	// pe+4: machine(2), sections(2), sizeOfOptionalHeader(2), ...
	opt := make([]byte, 2)
	f.ReadAt(opt, int64(peOff+20))
	sizeOpt := int(opt[0]) | int(opt[1])<<8
	secOff := peOff + 24 + sizeOpt
	sections := make([]byte, 2)
	f.ReadAt(sections, int64(peOff+6))
	nsec := int(sections[0]) | int(sections[1])<<8

	info := &ukiInfo{}
	sec := make([]byte, 40)
	for i := 0; i < nsec; i++ {
		f.ReadAt(sec, int64(secOff+i*40))
		name := strings.TrimRight(string(sec[0:8]), "\x00")
		vsize := int(sec[8]) | int(sec[9])<<8 | int(sec[10])<<16 | int(sec[11])<<24
		rawSize := int(sec[16]) | int(sec[17])<<8 | int(sec[18])<<16 | int(sec[19])<<24
		rawOff := int(sec[20]) | int(sec[21])<<8 | int(sec[22])<<16 | int(sec[23])<<24
		if vsize == 0 {
			vsize = rawSize
		}
		if vsize > rawSize {
			vsize = rawSize
		}
		buf := make([]byte, vsize)
		if _, err := f.ReadAt(buf, int64(rawOff)); err != nil {
			continue
		}
		text := strings.TrimRight(string(buf), "\x00 ")
		switch name {
		case ".cmdline":
			for _, tok := range strings.Fields(text) {
				if strings.HasPrefix(tok, "roothash=") {
					info.rootHash = tok[len("roothash="):]
				}
			}
		case ".uname":
			info.kernel = strings.Fields(text)[0]
		case ".osrel":
			for _, line := range strings.Split(text, "\n") {
				if strings.HasPrefix(line, "IMAGE_VERSION=") {
					info.version = strings.Trim(strings.TrimPrefix(line, "IMAGE_VERSION="), "\"")
				}
			}
		}
	}
	if info.rootHash == "" || len(info.rootHash) != 64 {
		return nil, errors.New(path + " has no roothash")
	}
	return info, nil
}

// Update starts an update from the artifacts in dir. The work runs in the
// background; the machine reboots into the new system when it is done.
func (n *Node) Update(dir string) error {
	art, err := findArtifacts(dir)
	if err != nil {
		return err
	}
	return n.install(art)
}

func (n *Node) install(art *updateArtifacts) error {
	n.updateMu.Lock()
	defer n.updateMu.Unlock()
	if n.updating.Load() {
		return errors.New("an update is still trying")
	}
	st, err := loadUpdate()
	if err != nil {
		return err
	}
	if st != nil && st.State == "trying" {
		return errors.New("an update is still trying")
	}
	runHash, err := runningRootHash()
	if err != nil {
		return err
	}
	if runHash == art.rootHash {
		return errors.New("this machine already runs that system")
	}
	slots, err := updateSlots(runHash)
	if err != nil {
		return err
	}
	// the images must fit the slot they go to
	for _, c := range []struct {
		file        string
		size        int64
		first, last uint64
	}{
		{art.root, art.rootSize, slots.targetFirst, slots.targetLast},
		{art.verity, art.veritySize, slots.verityFirst, slots.verityLast},
	} {
		fi, err := os.Stat(c.file)
		if err != nil {
			return err
		}
		if max(fi.Size(), c.size) > int64((c.last-c.first+1)*512) {
			return fmt.Errorf("%s does not fit the slot", filepath.Base(c.file))
		}
	}
	st = &updateState{
		State: "trying", Step: "preparing",
		FromVersion: n.Version, ToVersion: art.version,
		FromHash: runHash, ToHash: art.rootHash,
		StartedAt: time.Now(),
	}
	if err := saveUpdate(st); err != nil {
		return err
	}
	n.updating.Store(true)
	go n.runUpdate(st, art, slots)
	return nil
}

// updateSlots finds the disk, the slot that runs now and the slot to write.
type slots struct {
	disk        string
	targetIdx   int
	verityIdx   int
	targetFirst uint64
	targetLast  uint64
	verityFirst uint64
	verityLast  uint64
}

func updateSlots(runHash string) (*slots, error) {
	// the running root device, from the verity table of /
	out, err := exec.Command("dmsetup", "table", "root").Output()
	if err != nil {
		return nil, fmt.Errorf("the running system is not a verity root: %w", err)
	}
	var part string
	fields := strings.Fields(string(out))
	for i, f := range fields {
		if f == "verity" && i+2 < len(fields) && strings.Contains(fields[i+2], ":") {
			if link, err := os.Readlink("/sys/dev/block/" + fields[i+2]); err == nil {
				part = filepath.Base(link) // vda2, nvme0n1p2, ...
			}
		}
	}
	if part == "" {
		return nil, errors.New("cannot tell which partition the system runs from")
	}
	disk := diskOfPartition(part)
	gt, err := readGPT("/dev/" + disk)
	if err != nil {
		return nil, err
	}
	rootType, _ := ParseGUID(partTypeRoot)
	verType, _ := ParseGUID(partTypeVerity)
	// the entry of the running partition: entries sit in partition order, so
	// the partition number is the entry number plus one
	i := len(part)
	for i > 0 && part[i-1] >= '0' && part[i-1] <= '9' {
		i--
	}
	pn, perr := strconv.Atoi(part[i:])
	runIdx := -1
	if perr == nil && pn-1 >= 0 && pn-1 < len(gt.entries) && gt.entries[pn-1].Type == rootType {
		runIdx = pn - 1
	}
	// when the order assumption fails, match by the hash that is up
	runUUID, err := ParseGUID(runHash[:32])
	if err != nil {
		return nil, err
	}
	if runIdx < 0 {
		for k, e := range gt.entries {
			if e.Type == rootType && e.Unique == runUUID {
				runIdx = k
				break
			}
		}
	}
	if runIdx < 0 {
		return nil, errors.New("cannot find the running system slot")
	}
	targetIdx := -1
	for k, e := range gt.entries {
		if e.Type == rootType && k != runIdx {
			targetIdx = k
			break
		}
	}
	if targetIdx < 0 {
		return nil, errors.New("the disk holds no second system slot")
	}
	verityIdx := -1
	for k := targetIdx + 1; k < len(gt.entries); k++ {
		if gt.entries[k].Type == verType {
			verityIdx = k
			break
		}
	}
	if verityIdx < 0 {
		return nil, errors.New("the second slot holds no hash partition")
	}
	return &slots{
		disk: disk, targetIdx: targetIdx, verityIdx: verityIdx,
		targetFirst: gt.entries[targetIdx].First, targetLast: gt.entries[targetIdx].Last,
		verityFirst: gt.entries[verityIdx].First, verityLast: gt.entries[verityIdx].Last,
	}, nil
}

func diskOfPartition(part string) string {
	i := len(part)
	for i > 0 && part[i-1] >= '0' && part[i-1] <= '9' {
		i--
	}
	if i > 0 && part[i-1] == 'p' {
		i-- // nvme0n1p2, mmcblk0p1
	}
	return part[:i]
}

// runUpdate does the work: copy both images, point the slot at the new hash,
// change the boot selection last, then reboot.
func (n *Node) runUpdate(st *updateState, art *updateArtifacts, sl *slots) {
	fail := func(what string, err error) {
		st.State, st.Step = "aborted", what+": "+err.Error()
		_ = saveUpdate(st)
		n.updating.Store(false)
		log.Printf("update: %s", st.Step)
	}
	step := func(s string) {
		st.Step = s
		_ = saveUpdate(st)
	}

	step("copying the system image")
	if err := copyImage(art.root, "/dev/"+sl.disk+partNum(sl.targetIdx), art.rootSum); err != nil {
		fail("copying the system image", err)
		return
	}
	step("copying the hash image")
	if err := copyImage(art.verity, "/dev/"+sl.disk+partNum(sl.verityIdx), art.veritySum); err != nil {
		fail("copying the hash image", err)
		return
	}

	step("pointing the slot at the new system")
	gt, err := readGPT("/dev/" + sl.disk)
	if err != nil {
		fail("pointing the slot", err)
		return
	}
	dataUUID, err := ParseGUID(art.rootHash[:32])
	if err != nil {
		fail("pointing the slot", err)
		return
	}
	hashUUID, err := ParseGUID(art.rootHash[32:])
	if err != nil {
		fail("pointing the slot", err)
		return
	}
	if err := gt.SetUUID(sl.targetIdx, dataUUID); err != nil {
		fail("pointing the slot", err)
		return
	}
	if err := gt.SetUUID(sl.verityIdx, hashUUID); err != nil {
		fail("pointing the slot", err)
		return
	}
	if err := gt.write(); err != nil {
		fail("pointing the slot", err)
		return
	}
	if out, err := exec.Command("partx", "-u", "/dev/"+sl.disk).CombinedOutput(); err != nil {
		fail("telling the kernel about the slot", fmt.Errorf("%w: %s", err, out))
		return
	}

	step("preparing the boot")
	if err := os.MkdirAll(efiKeepDir, 0o700); err != nil {
		fail("preparing the boot", err)
		return
	}
	// The ESP holds the running system's boot image, the new one and the one
	// kept for a fallback -- no more. Kept images of earlier updates go
	// first: each is ~170 MB, and on 2026-12-21 they filled the 1 GB ESP.
	if err := clearDir(efiKeepDir); err != nil {
		fail("preparing the boot", err)
		return
	}
	// A failure from here on puts the running system's boot image back, so
	// the machine still boots what it runs now.
	var moved []string
	bootFail := func(err error) {
		if st.NewUKI != "" {
			os.Remove(efiLinuxDir + "/" + st.NewUKI)
		}
		for _, name := range moved {
			os.Rename(efiKeepDir+"/"+name, efiLinuxDir+"/"+name)
		}
		_ = exec.Command("sync").Run()
		fail("preparing the boot", err)
	}
	keep, err := os.ReadDir(efiLinuxDir)
	if err != nil {
		fail("preparing the boot", err)
		return
	}
	for _, e := range keep {
		if strings.HasSuffix(e.Name(), ".efi") {
			if err := os.Rename(efiLinuxDir+"/"+e.Name(), efiKeepDir+"/"+e.Name()); err != nil {
				bootFail(err)
				return
			}
			moved = append(moved, e.Name())
			if st.OldUKI == "" {
				st.OldUKI = e.Name()
			}
		}
	}
	st.NewUKI = fmt.Sprintf("raitaro-%s-%s.efi", art.kernel, art.rootHash)
	src, err := os.Open(art.uki)
	if err != nil {
		bootFail(err)
		return
	}
	defer src.Close()
	dst, err := os.Create(efiLinuxDir + "/" + st.NewUKI)
	if err != nil {
		bootFail(err)
		return
	}
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(dst, h), src); err != nil {
		dst.Close()
		bootFail(err)
		return
	}
	dst.Close()
	// the copy must be the artifact, byte for byte
	check, err := os.Open(efiLinuxDir + "/" + st.NewUKI)
	if err != nil {
		bootFail(err)
		return
	}
	defer check.Close()
	h2 := sha256.New()
	if _, err := io.Copy(h2, check); err != nil {
		bootFail(err)
		return
	}
	if hex.EncodeToString(h.Sum(nil)) != hex.EncodeToString(h2.Sum(nil)) {
		bootFail(errors.New("the boot image does not match the artifact"))
		return
	}
	if err := exec.Command("sync").Run(); err != nil {
		bootFail(err)
		return
	}

	st.Step = "rebooting"
	_ = saveUpdate(st)
	log.Printf("update: %s is ready, rebooting into %s", st.FromVersion, st.ToVersion)
	if err := systemctl(context.Background(), "reboot"); err != nil {
		log.Printf("update: reboot: %v", err)
	}
	// the updating flag stays up: this machine is on its way into the new
	// system and watchUpdate must not call the update aborted meanwhile
}

// clearDir removes the files in dir (not dir itself).
func clearDir(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// partNum is the partition number of an entry index (entries are in order).
func partNum(idx int) string {
	return fmt.Sprintf("%d", idx+1)
}

// copyImage writes an image, unpacking it if it is packed. want is the sum it must have.
func copyImage(src, dst, want string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	in := io.Reader(f)
	if strings.HasSuffix(src, ".gz") {
		if in, err = gzip.NewReader(f); err != nil {
			return err
		}
	}
	out, err := os.OpenFile(dst, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer out.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(out, h), in); err != nil {
		return err
	}
	if want != "" && hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("the image is not the one of the release")
	}
	return out.Sync()
}

// UpdateStatus is what a client sees of the update.
func (n *Node) UpdateStatus() map[string]any {
	out := map[string]any{"running": n.Version}
	st, err := loadUpdate()
	if err != nil {
		out["state"] = "unknown"
		return out
	}
	if st == nil {
		out["state"] = "none"
		return out
	}
	out["state"] = st.State
	if st.Step != "" {
		out["step"] = st.Step
	}
	out["from"] = st.FromVersion
	out["to"] = st.ToVersion
	out["attempts"] = st.Attempts
	return out
}

// watchUpdate reacts to an update that is still trying when the machine comes
// up: the new system proves itself, or the machine falls back to the old one.
func (n *Node) watchUpdate(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
		if n.updating.Load() {
			continue // this machine is the one doing the update
		}
		st, err := loadUpdate()
		if err != nil || st == nil || st.State != "trying" {
			continue
		}
		runHash, err := runningRootHash()
		if err != nil {
			continue
		}
		switch {
		case runHash == st.FromHash:
			st.State, st.Step = "aborted", "the update did not finish"
			_ = saveUpdate(st)
			log.Printf("update: %s was interrupted; the slot is ready, run the update again", st.ToVersion)
		case runHash == st.ToHash:
			// once per boot: count the try and give the new system its
			// grace period; a crash loop piles up the attempts instead
			if !n.healthPending.CompareAndSwap(false, true) {
				continue
			}
			st.Attempts++
			_ = saveUpdate(st)
			if st.Attempts >= updateMaxTry {
				n.fallBack(st)
				continue
			}
			go n.healthAfterBoot(ctx, st)
		}
	}
}

func (n *Node) healthAfterBoot(ctx context.Context, st *updateState) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(updateGrace):
	}
	if n.updateHealthy() {
		st.State, st.Step = "done", ""
		_ = saveUpdate(st)
		log.Printf("update: %s is healthy", st.ToVersion)
		return
	}
	n.fallBack(st)
}

// updateHealthy: the machine came up, its data disk is there and no service
// failed. A machine that is not set up yet is fine: the update did not break
// it, the user has only not chosen its settings yet.
func (n *Node) updateHealthy() bool {
	if !dataReady() {
		return false
	}
	for _, u := range []string{unitBitcoin, unitPostgres, unitLnd, unitCln, unitEtcd, "tor@default.service"} {
		if unitState(u) == "failed" {
			return false
		}
	}
	return true
}

// fallBack puts the old system back in the boot selection and reboots.
func (n *Node) fallBack(st *updateState) {
	log.Printf("update: %s is not healthy, falling back to %s", st.ToVersion, st.FromVersion)
	if st.NewUKI != "" {
		os.Rename(efiLinuxDir+"/"+st.NewUKI, efiKeepDir+"/"+st.NewUKI)
	}
	if st.OldUKI != "" {
		os.Rename(efiKeepDir+"/"+st.OldUKI, efiLinuxDir+"/"+st.OldUKI)
	}
	_ = exec.Command("sync").Run()
	st.State, st.Step = "rolled-back", ""
	_ = saveUpdate(st)
	if err := systemctl(context.Background(), "reboot"); err != nil {
		log.Printf("update: fallback reboot: %v", err)
	}
}
