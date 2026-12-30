package node

// Backups, with restic: encrypted here, before anything leaves the machine.
//
// The settings (the key and the targets) belong to the cluster; the standbys
// get them from the active machine like the sign-in. Each machine backs up what
// lives on it, the active one also the wallet's files, what follows it, and the
// shared files. One set is one app, "node" (settings and secrets), "channels"
// (channel.backup, at every change) or "files". The snapshots of one round carry
// the same tag, so what belongs together is restored together.
//
// The database of lnd is never in a backup: an old one can cost channels.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"raitaro/internal/api"
	"raitaro/internal/pack"
)

const (
	backupFile  = StateDir + "/private/backup.json"
	backupLog   = StateDir + "/backup-state.json" // of this machine
	backupDir   = "/run/raitaro-backup"
	backupCache = dataDir + "/raitaro/restic-cache"
	backupHost  = "raitaro" // the same on all machines: they share one history
	backupHour  = 3
	verifyEvery = 7 * 24 * time.Hour
	runTag      = "run-"
)

type backupConf struct {
	Key     string             `json:"key"`
	Changed int64              `json:"changed"`
	NoFiles bool               `json:"no_files,omitempty"`
	Skip    []string           `json:"skip,omitempty"` // apps
	Targets []api.BackupTarget `json:"targets"`
	SSHKey  string             `json:"ssh_key,omitempty"` // what an SFTP server lets in
	SSHPub  string             `json:"ssh_pub,omitempty"`
}

func readBackupConf() backupConf {
	c := backupConf{}
	if data, err := os.ReadFile(backupFile); err == nil {
		json.Unmarshal(data, &c)
	}
	return c
}

func (c backupConf) save() error {
	c.Changed = max(time.Now().UnixMilli(), c.Changed+1)
	data, _ := json.MarshalIndent(c, "", "  ")
	_, err := WriteFile(backupFile, data, 0o600, 0, 0)
	return err
}

func readBackupStates() map[string]api.BackupState {
	m := map[string]api.BackupState{}
	if data, err := os.ReadFile(backupLog); err == nil {
		json.Unmarshal(data, &m)
	}
	return m
}

// noteBackup changes what is known about one target.
func (n *Node) noteBackup(id string, f func(*api.BackupState)) {
	n.backupLogMu.Lock()
	defer n.backupLogMu.Unlock()
	m := readBackupStates()
	s := m[id]
	f(&s)
	m[id] = s
	data, _ := json.Marshal(m)
	if _, err := WriteFile(backupLog, data, 0o600, 0, 0); err != nil {
		log.Printf("backup: %v", err)
	}
}

// --- the targets ---------------------------------------------------------------

var (
	serverRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$`)
	userRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@-]{0,63}$`)
	pathRe   = regexp.MustCompile(`^[A-Za-z0-9._/ -]{0,200}$`)
	fsUUIDRe = regexp.MustCompile(`^[A-Za-z0-9-]{4,40}$`)
	diskRe   = regexp.MustCompile(`^[a-z0-9]{2,20}$`)
)

func cleanSecret(s string) bool { return !strings.ContainsAny(s, "\n\r\x00") && len(s) <= 200 }

func checkTarget(t *api.BackupTarget) error {
	t.Address, t.Path, t.User = strings.TrimSpace(t.Address), strings.Trim(strings.TrimSpace(t.Path), "/ "), strings.TrimSpace(t.User)
	if !pathRe.MatchString(t.Path) || slices.Contains(strings.Split(t.Path, "/"), "..") || strings.HasPrefix(t.Path, "-") {
		return errors.New("the folder has characters that do not work here")
	}
	if !cleanSecret(t.Secret) {
		return errors.New("the password has characters that do not work here")
	}
	if t.User != "" && !userRe.MatchString(t.User) {
		return errors.New("the user name has characters that do not work here")
	}
	switch t.Kind {
	case "disk":
		if !diskRe.MatchString(t.Disk) {
			return errors.New("choose a disk")
		}
	case "sftp", "smb":
		host := t.Address
		if h, port, err := net.SplitHostPort(host); err == nil {
			if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
				return errors.New("the port is not a number")
			}
			host = h
		}
		if !serverRe.MatchString(host) {
			return errors.New("the address is no name and no IP address")
		}
		if t.User == "" {
			return errors.New("a user name is needed")
		}
		if t.Kind == "smb" && t.Path == "" {
			return errors.New("the name of the share is needed")
		}
	case "s3", "rest":
		if !strings.Contains(t.Address, "://") {
			t.Address = "https://" + t.Address
		}
		u, err := url.Parse(t.Address)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || !serverRe.MatchString(u.Host) || u.User != nil || u.RawQuery != "" {
			return errors.New("the address must look like https://name")
		}
		t.Address = strings.TrimRight(t.Address, "/")
		if t.Kind == "s3" && (t.Path == "" || t.User == "" || t.Secret == "") {
			return errors.New("bucket, key id and key are needed")
		}
	default:
		return errors.New("kind must be disk, sftp, smb, s3 or rest")
	}
	return nil
}

func (t targetConf) title() string {
	switch {
	case t.Kind == "disk":
		return cmpOr(t.Name, "disk")
	case t.Kind == "s3" || t.Kind == "rest":
		u, _ := url.Parse(t.Address)
		return u.Host
	}
	return t.Address
}

type targetConf struct{ api.BackupTarget }

// repo is an opened target: what restic needs to reach it.
type repo struct {
	target targetConf
	conf   backupConf
	env    []string
	args   []string
	close  func()
}

// self is the name of this machine in the settings; "" for a single node.
func (n *Node) backupSelf() string {
	if c := n.Cluster(); c != nil {
		return c.self().node()
	}
	return ""
}

// reaches: a disk is plugged into one machine.
func (n *Node) backupReaches(t api.BackupTarget) bool {
	return t.Kind != "disk" || t.Machine == "" || t.Machine == n.backupSelf()
}

func (n *Node) openRepo(ctx context.Context, conf backupConf, target api.BackupTarget) (*repo, error) {
	t := targetConf{target}
	if !regexp.MustCompile(`^[a-z0-9]{4,20}$`).MatchString(t.ID) {
		return nil, errors.New("the target has no usable name")
	}
	r := &repo{target: t, conf: conf, close: func() {}}
	where := ""
	mount := filepath.Join(backupDir, t.ID)
	mountIt := func(f func() error) error {
		if err := os.MkdirAll(mount, 0o700); err != nil {
			return err
		}
		if !mounted(mount) {
			if err := f(); err != nil {
				return err
			}
		}
		r.close = func() {
			if err := run("", "umount", mount); err != nil {
				log.Printf("backup: %v", err)
			}
		}
		return nil
	}
	switch t.Kind {
	case "disk":
		dev := "/dev/disk/by-uuid/" + t.Address
		if !fsUUIDRe.MatchString(t.Address) || !exists(dev) {
			return nil, errors.New("the disk is not plugged in")
		}
		if err := mountIt(func() error { return run("", "mount", "-o", "noatime,nosuid,nodev,noexec", dev, mount) }); err != nil {
			return nil, err
		}
		where = filepath.Join(mount, "raitaro-backup")
	case "smb":
		if err := mountIt(func() error { return mountShare(ctx, t.BackupTarget, mount) }); err != nil {
			return nil, err
		}
		_, below, _ := strings.Cut(t.Path, "/")
		where = filepath.Join(mount, below, "raitaro-backup")
	case "sftp":
		if err := os.MkdirAll(backupDir, 0o700); err != nil {
			return nil, err
		}
		key, hosts := mount+".key", mount+".hosts"
		if err := errors.Join(second2(WriteFile(key, []byte(conf.SSHKey), 0o600, 0, 0)), second2(WriteFile(hosts, []byte(t.HostKey), 0o600, 0, 0))); err != nil {
			return nil, err
		}
		host, port, err := net.SplitHostPort(t.Address)
		if err != nil {
			host, port = strings.Trim(t.Address, "[]"), "22"
		}
		// The first time takes the key of the server as it is; from then on
		// it has to stay the same.
		strict := "yes"
		if t.HostKey == "" {
			strict = "accept-new"
		}
		r.args = append(r.args, "-o", fmt.Sprintf("sftp.command=ssh -p %s -i %s -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=15 -o ServerAliveInterval=20 -o UserKnownHostsFile=%s -o StrictHostKeyChecking=%s -l %s %s -s sftp",
			port, key, hosts, strict, t.User, host))
		where = "sftp:" + t.User + "@" + host + ":" + cmpOr(t.Path, "raitaro-backup")
		r.close = func() { os.Remove(key) }
	case "s3":
		r.env = append(r.env, "AWS_ACCESS_KEY_ID="+t.User, "AWS_SECRET_ACCESS_KEY="+t.Secret)
		where = "s3:" + t.Address + "/" + t.Path
	case "rest":
		r.env = append(r.env, "RESTIC_REST_USERNAME="+t.User, "RESTIC_REST_PASSWORD="+t.Secret)
		where = "rest:" + t.Address + "/" + t.Path
		if t.Path != "" {
			where += "/"
		}
	default:
		return nil, errors.New("this Raitaro does not know that kind of target")
	}
	r.env = append(r.env, "RESTIC_REPOSITORY="+where, "RESTIC_PASSWORD="+conf.Key, "RESTIC_CACHE_DIR="+backupCache, "HOME=/root",
		"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "RESTIC_PROGRESS_FPS=0.5")
	return r, nil
}

func second2(_ bool, err error) error { return err }

// mountShare: the system call takes the password, so that no command line has it.
func mountShare(ctx context.Context, t api.BackupTarget, dir string) error {
	host, port, err := net.SplitHostPort(t.Address)
	if err != nil {
		host, port = strings.Trim(t.Address, "[]"), "445"
	}
	ips, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil || len(ips) == 0 {
		return fmt.Errorf("%s is not known", host)
	}
	run("", "modprobe", "cifs")
	share, _, _ := strings.Cut(t.Path, "/")
	comma := func(s string) string { return strings.ReplaceAll(s, ",", ",,") }
	data := fmt.Sprintf("ip=%s,port=%s,username=%s,password=%s,vers=3.0,uid=0,gid=0,file_mode=0600,dir_mode=0700,iocharset=utf8", ips[0], port, comma(t.User), comma(t.Secret))
	if strings.Contains(share, " ") {
		return errors.New("the name of the share has a space in it")
	}
	err = unix.Mount("//"+host+"/"+share, dir, "cifs", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC|unix.MS_NOATIME, data)
	switch {
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EKEYREJECTED):
		return errors.New("the server refuses the user or the password")
	case errors.Is(err, unix.ENOENT), errors.Is(err, unix.ENXIO):
		return errors.New("the server has no such share")
	case err != nil:
		return fmt.Errorf("the share does not open: %w", err)
	}
	return nil
}

var (
	errNoRepo  = errors.New("there is no backup yet")
	errOldKey  = errors.New("there is a backup already, and the key does not open it")
	errPartial = errors.New("some files could not be read")
)

// restic runs one command. Progress is its --json status, 0..1.
func (r *repo) restic(ctx context.Context, progress func(float64), args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "nice", append(append([]string{"-n", "10", "restic", "--retry-lock", "15m"}, r.args...), args...)...)
	cmd.Env, cmd.Dir = r.env, "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 20 * time.Second
	var out, bad bytes.Buffer
	cmd.Stderr = &bad
	cmd.Stdout = &out
	if progress != nil {
		cmd.Stdout = &statusLines{out: &out, report: progress}
	}
	err := cmd.Run()
	var e *exec.ExitError
	if errors.As(err, &e) {
		switch e.ExitCode() {
		case 3:
			return out.Bytes(), errPartial
		case 10:
			return nil, errNoRepo
		case 12:
			return nil, errOldKey
		}
	}
	if ctx.Err() != nil {
		return nil, errors.New("it took too long or was stopped")
	}
	if err != nil {
		return nil, errors.New(resticError(bad.String(), err))
	}
	return out.Bytes(), nil
}

func resticError(text string, err error) string {
	var last string
	for _, l := range strings.Split(text, "\n") {
		var m struct {
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(l), &m) == nil {
			l = cmpOr(m.Message, m.Error.Message)
		}
		if l = strings.TrimSpace(l); l != "" {
			last = l
		}
	}
	last = cmpOr(last, err.Error())
	return strings.TrimPrefix(last[:min(len(last), 400)], "Fatal: ")
}

// statusLines keeps restic's progress out of the output.
type statusLines struct {
	out    *bytes.Buffer
	rest   []byte
	report func(float64)
}

func (s *statusLines) Write(p []byte) (int, error) {
	s.rest = append(s.rest, p...)
	for {
		i := bytes.IndexByte(s.rest, '\n')
		if i < 0 {
			return len(p), nil
		}
		line := s.rest[:i+1]
		var m struct {
			Type string  `json:"message_type"`
			Done float64 `json:"percent_done"`
		}
		if json.Unmarshal(line, &m) == nil && m.Type == "status" {
			s.report(m.Done)
		} else {
			s.out.Write(line)
		}
		s.rest = slices.Clone(s.rest[i+1:])
	}
}

// --- what belongs into a backup ------------------------------------------------

// backupLives: is the app backed up by this machine?
func (n *Node) backupLives(id string) bool {
	c := n.Cluster()
	if c == nil {
		return true
	}
	s, ok := readSeen()[id]
	if !ok {
		return n.leads()
	}
	here, _ := s.Placement.here(*c.self(), true)
	return here && s.Placement.From == 0 && (s.Placement.Mode == modeOn || n.leads())
}

// backupSets are the sets of this machine. "node" is first.
func (n *Node) backupSets(conf backupConf) []string {
	var out []string
	if n.leads() {
		out = append(out, "node")
	}
	apps := allInstalled()
	slices.Sort(apps)
	files := false
	for _, id := range apps {
		if !n.backupLives(id) {
			continue
		}
		files = files || usesFiles(id)
		if !slices.Contains(conf.Skip, id) {
			out = append(out, id)
		}
	}
	if (files || n.Cluster() == nil) && !conf.NoFiles && exists(filepath.Join(dataDir, filesTop)) {
		out = append(out, filesSet)
	}
	return out
}

// servesTarget: an app of this machine that takes the backup in cannot be paused
// for it, and would hold its own backup. The same goes for the shared files.
func servesTarget(set string, t api.BackupTarget, own []string) bool {
	host, port := t.Address, ""
	if u, err := url.Parse(t.Address); err == nil && u.Host != "" {
		host = u.Host
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port = h, p
	}
	if port == "" && t.Kind == "smb" {
		port = "445"
	}
	host = strings.Trim(host, "[]")
	if port == "" || t.Kind == "sftp" || t.Kind == "disk" || !slices.Contains(own, host) && host != "localhost" && !strings.HasPrefix(host, "127.") {
		return false
	}
	if set == filesSet {
		return t.Kind == "smb"
	}
	if !isPackage(set) {
		return false
	}
	p, err := loadPackage(set)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(p.Manifest.Ports, func(q pack.Port) bool {
		return strconv.Itoa(q.Port) == port || q.SMB && port == "445"
	})
}

// longestPause: a target that hangs must not hold an app still.
const longestPause = 30 * time.Minute

// within gives up on f after a while, even when it hangs in the kernel.
func within(ctx context.Context, limit time.Duration, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- f(ctx) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	select { // time to end in order
	case err := <-done:
		return cmpErr(err, errTooLong)
	case <-time.After(min(limit, 30*time.Second)):
		return errTooLong
	}
}

var errTooLong = errors.New("the target took too long")

func cmpErr(err, instead error) error {
	if err != nil {
		return instead
	}
	return nil
}

func channelFile() string {
	names, _ := filepath.Glob(lndDir + "/data/chain/bitcoin/*/channel.backup")
	if len(names) == 0 { // with Core Lightning; encrypted with the key of the wallet
		names, _ = filepath.Glob(clnDir + "/*/emergency.recover")
	}
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// setPaths are the folders of a set and what is left out of them.
func setPaths(id string) (paths, without []string) {
	switch id {
	case "node":
		paths = []string{StateDir, filepath.Join(dataDir, "raitaro"), filepath.Join(lndDir, "tls.cert"), filepath.Join(lndDir, "tls.key"),
			filepath.Join(lndDir, "v3_onion_private_key")}
		// Never the wallet itself, whatever it is kept in.
		without = []string{"*.db", "*.sqlite*", backupCache, dataDir + "/raitaro/copy-*", dataDir + "/raitaro/.*", StateDir + "/pool.key"}
		if f := channelFile(); f != "" {
			paths = append(paths, f)
		}
	case "channels":
		paths = []string{channelFile()}
	case filesSet:
		paths = []string{filepath.Join(dataDir, filesTop)}
	default:
		folders, shares := syncPaths(id)
		skip := []string{}
		if isPackage(id) {
			if p, err := loadPackage(id); err == nil {
				skip = p.Manifest.Skip
			}
		}
		for _, f := range folders {
			if !slices.Contains(skip, f) {
				paths = append(paths, filepath.Join(appData(id), f))
			}
		}
		paths = append(paths, filepath.Join(appConfigRoot, id), filepath.Join(packagesDir, id))
		for _, s := range shares {
			paths = append(paths, filepath.Join(secretsDir, s))
		}
	}
	return slices.DeleteFunc(paths, func(p string) bool { return p == "" || !exists(p) }), without
}

func (r *repo) save(ctx context.Context, set, tag string, progress func(float64)) error {
	paths, without := setPaths(set)
	if len(paths) == 0 {
		return nil
	}
	args := []string{"backup", "--json", "--host", backupHost, "--tag", set, "--tag", tag, "--exclude-caches"}
	for _, w := range without {
		args = append(args, "--exclude", w)
	}
	_, err := r.restic(ctx, progress, append(append(args, "--"), paths...)...)
	return err
}

// saveSet: an app is read twice. The first round takes most of it while the app
// goes on; for the second it is paused, and only what changed is read again.
func (n *Node) saveSet(ctx context.Context, r *repo, set, tag string, progress func(float64)) error {
	if set == "node" || set == "channels" || set == filesSet {
		err := r.save(ctx, set, tag, progress)
		if errors.Is(err, errPartial) && set != "channels" {
			return nil // a file went away while it was read
		}
		return err
	}
	if _, running := runningProjects(ctx)["raitaro-"+set]; running {
		if err := r.save(ctx, set, "first", progress); err != nil && !errors.Is(err, errPartial) {
			return err
		}
	}
	if err := n.quiet(ctx, set, func() error {
		return within(ctx, longestPause, func(ctx context.Context) error { return r.save(ctx, set, tag, progress) })
	}); err != nil {
		return err
	}
	if hasDatabase(set) && !ownDatabase(set) {
		d, err := readAppDB(set)
		if err != nil {
			return err
		}
		for _, name := range d.names {
			_, err := r.restic(ctx, progress, "backup", "--json", "--host", backupHost, "--tag", set, "--tag", tag, "--stdin-filename", "/"+name+".dump",
				"--stdin-from-command", "--", "runuser", "-u", "postgres", "--", "pg_dump", "-h", "/run/raitaro-pg", "-Fc", "-Z0", "--no-owner", "--no-acl", name)
			if err != nil {
				return fmt.Errorf("database %s: %w", name, err)
			}
		}
	}
	return nil
}

// --- running -------------------------------------------------------------------

func (n *Node) backupPhase(j *api.BackupJob) {
	n.backupJobMu.Lock()
	n.backupJob = j
	n.backupJobMu.Unlock()
}

// backupTry begins a job, one at a time.
func (n *Node) backupTry(phase string, f func(ctx context.Context) error) error {
	n.backupJobMu.Lock()
	defer n.backupJobMu.Unlock()
	if n.backupJob != nil && n.backupJob.Error == "" {
		return errors.New("a backup is running, wait until it is done")
	}
	n.backupJob = &api.BackupJob{Phase: phase, Progress: -1}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 47*time.Hour)
		defer cancel()
		err := f(ctx)
		if err != nil {
			log.Printf("backup: %s: %v", phase, err)
			n.backupPhase(&api.BackupJob{Phase: phase, Progress: -1, Error: err.Error()})
			return
		}
		n.backupPhase(nil)
	}()
	return nil
}

// runBackup backs this machine up to one target.
func (n *Node) runBackup(ctx context.Context, conf backupConf, t api.BackupTarget) error {
	name, begun := targetConf{t}.title(), time.Now()
	n.noteBackup(t.ID, func(s *api.BackupState) { s.Tried = begun.Unix() })
	err := func() error {
		r, err := n.openRepo(ctx, conf, t)
		if err != nil {
			return err
		}
		defer r.close()
		if _, err := r.restic(ctx, nil, "cat", "config"); err != nil {
			return err // never make a new one here: that would hide a lost one
		}
		tag := runTag + strconv.FormatInt(begun.Unix(), 10)
		sets := slices.DeleteFunc(n.backupSets(conf), func(set string) bool { return servesTarget(set, t, Addresses()) })
		var failed []string
		for i, set := range sets {
			progress := func(p float64) {
				n.backupPhase(&api.BackupJob{Phase: "backup", Target: name, Set: set, Progress: (float64(i) + p) / float64(len(sets))})
			}
			progress(0)
			if err := n.saveSet(ctx, r, set, tag, progress); err != nil {
				failed = append(failed, fmt.Sprintf("%s: %v", set, err))
			}
			if ctx.Err() != nil {
				return errors.New("it took too long or was stopped")
			}
		}
		if len(failed) > 0 {
			return errors.New(strings.Join(failed, "; "))
		}
		n.backupPhase(&api.BackupJob{Phase: "tidy", Target: name, Progress: -1})
		// The first rounds of the apps have done their work. A server that only
		// lets things be added refuses this; then its owner tidies up.
		if n.leads() {
			_, err = r.restic(ctx, nil, "forget", "--host", backupHost, "--tag", "first", "--keep-last", "1", "--group-by", "paths")
			if err == nil {
				_, err = r.restic(ctx, nil, "forget", "--host", backupHost, "--group-by", "paths", "--keep-last", "3", "--keep-daily", "7", "--keep-weekly", "4", "--keep-monthly", "6")
			}
			if err != nil {
				log.Printf("backup: %s: tidying up: %v", name, err)
			}
		}
		n.noteBackup(t.ID, func(s *api.BackupState) { s.At, s.Sets = begun.Unix(), sets })
		if n.leads() && time.Since(time.Unix(readBackupStates()[t.ID].Verified, 0)) > verifyEvery {
			return n.verifyBackup(ctx, r)
		}
		return nil
	}()
	n.noteBackup(t.ID, func(s *api.BackupState) {
		s.Error = ""
		if err != nil {
			s.Error = err.Error()
		}
	})
	return err
}

// verifyBackup reads a part of the backup back and restores the settings into
// a folder that goes away again.
func (n *Node) verifyBackup(ctx context.Context, r *repo) error {
	n.backupPhase(&api.BackupJob{Phase: "verify", Target: r.target.title(), Progress: -1})
	r.restic(ctx, nil, "prune", "--max-unused", "10%")
	err := func() error {
		if _, err := r.restic(ctx, nil, "check", "--read-data-subset", "3%"); err != nil {
			return err
		}
		dir, err := os.MkdirTemp(filepath.Join(dataDir, "raitaro"), ".verify-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		if _, err := r.restic(ctx, nil, "restore", "latest", "--host", backupHost, "--tag", "node", "--target", dir, "--verify"); err != nil {
			return err
		}
		if !exists(filepath.Join(dir, StateDir, "node.json")) {
			return errors.New("the settings of the node are missing in it")
		}
		return nil
	}()
	if err != nil {
		return fmt.Errorf("checking the backup: %w", err)
	}
	n.noteBackup(r.target.ID, func(s *api.BackupState) { s.Verified = time.Now().Unix() })
	return nil
}

func (n *Node) runAllBackups(ctx context.Context, only string) error {
	conf := readBackupConf()
	var errs []error
	for _, t := range conf.Targets {
		if (only == "" || t.ID == only) && n.backupReaches(t) {
			if err := n.runBackup(ctx, conf, t); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", targetConf{t}.title(), err))
			}
		}
	}
	return errors.Join(errs...)
}

// saveChannels sends channel.backup out as soon as it changes.
func (n *Node) saveChannels(ctx context.Context) {
	f := channelFile()
	if f == "" || !n.leads() {
		return
	}
	data, err := os.ReadFile(f)
	if err != nil {
		return
	}
	sum := sha256.Sum256(data)
	digest := hex.EncodeToString(sum[:8])
	conf := readBackupConf()
	for _, t := range conf.Targets {
		if !n.backupReaches(t) {
			continue
		}
		s := readBackupStates()[t.ID]
		if s.Channels == digest || time.Since(time.Unix(s.ChannelsTried, 0)) < 5*time.Minute {
			continue
		}
		err := func() error {
			ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			defer cancel()
			r, err := n.openRepo(ctx, conf, t)
			if err != nil {
				return err
			}
			defer r.close()
			return r.save(ctx, "channels", runTag+strconv.FormatInt(time.Now().Unix(), 10), nil)
		}()
		n.noteBackup(t.ID, func(s *api.BackupState) {
			s.ChannelsTried = time.Now().Unix()
			if err == nil {
				s.Channels, s.ChannelsAt = digest, s.ChannelsTried
			}
		})
		if err != nil {
			log.Printf("backup: channel.backup to %s: %v", targetConf{t}.title(), err)
		}
	}
}

// backupDue: the last nightly time has passed without a backup.
func backupDue(now time.Time, s api.BackupState, minute int) bool {
	slot := time.Date(now.Year(), now.Month(), now.Day(), backupHour, minute, 0, 0, now.Location())
	if slot.After(now) {
		slot = slot.AddDate(0, 0, -1)
	}
	return time.Unix(s.At, 0).Before(slot) && now.Sub(time.Unix(s.Tried, 0)) > time.Hour
}

// wakePaused: raitarod ended while an app was paused for a copy.
func wakePaused(ctx context.Context) {
	out, _ := exec.CommandContext(ctx, "docker", "ps", "--filter", "status=paused", "--filter", "label=com.docker.compose.project", "--format", "{{.Names}}").Output()
	for _, name := range strings.Fields(string(out)) {
		if strings.HasPrefix(name, "raitaro-") {
			run("", "docker", "unpause", name)
		}
	}
}

func (n *Node) watchBackups(ctx context.Context) {
	wakePaused(ctx)
	host, _ := os.Hostname()
	sum := sha256.Sum256([]byte(host))
	minute := int(sum[0]) % 50
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}
		conf := readBackupConf()
		n.warnBackups(conf)
		if len(conf.Targets) == 0 || !dataReady() || n.Setup() == nil || n.Setup().Chain == "witness" || sysinfo().Uptime < 300 {
			continue
		}
		n.backupJobMu.Lock()
		busy := n.backupJob != nil && n.backupJob.Error == ""
		n.backupJobMu.Unlock()
		if busy {
			continue
		}
		n.saveChannels(ctx)
		for _, t := range conf.Targets {
			if n.backupReaches(t) && backupDue(time.Now(), readBackupStates()[t.ID], minute) {
				n.backupTry("backup", func(ctx context.Context) error { return n.runAllBackups(ctx, t.ID) })
				break
			}
		}
	}
}

// warnBackups writes down what the status page says about it.
func (n *Node) warnBackups(conf backupConf) {
	var out []string
	states := readBackupStates()
	for _, t := range conf.Targets {
		if !n.backupReaches(t) || time.Since(time.UnixMilli(conf.Changed)) < 26*time.Hour && states[t.ID].Tried == 0 {
			continue
		}
		name, s := targetConf{t}.title(), states[t.ID]
		if leads := n.leads(); leads != (s.Leads > 0) {
			s.Leads = 0
			if leads {
				s.Leads = time.Now().Unix()
			}
			n.noteBackup(t.ID, func(o *api.BackupState) { o.Leads = s.Leads })
		}
		switch {
		case time.Since(time.Unix(s.At, 0)) > 50*time.Hour:
			out = append(out, fmt.Sprintf("no backup to %s for two days: %s", name, cmpOr(s.Error, "it never ran")))
		case s.Leads > 0 && time.Since(time.Unix(max(s.Verified, s.Leads), 0)) > 2*verifyEvery:
			out = append(out, fmt.Sprintf("the backup on %s has not been checked for two weeks: %s", name, cmpOr(s.Error, "it never ran")))
		}
	}
	n.mu.Lock()
	n.backupProblems = out
	n.mu.Unlock()
}

// --- the settings --------------------------------------------------------------

var backupKeyRe = regexp.MustCompile(`^[0-9a-f]{4}(-[0-9a-f]{4}){7}$`)

// BackupAction changes the settings (on the active machine), runs, checks and
// restores.
func (n *Node) BackupAction(ctx context.Context, action string, r api.BackupRequest) (*api.BackupReply, error) {
	if n.Setup() == nil {
		return nil, errors.New("this node is not set up yet")
	}
	c := n.Cluster()
	if c == nil || c.Secrets == nil {
		return n.localBackup(ctx, action, r)
	}
	forward := func(m Member) (*api.BackupReply, error) {
		if m.ID == c.Self {
			return n.localBackup(ctx, action, r)
		}
		out := &api.BackupReply{}
		return out, callPeer(ctx, c, m, "POST", "/backup/"+action, r, out)
	}
	if action == "run" { // every machine has something of its own
		var errs []error
		for _, m := range c.Members {
			if m.data() {
				if _, err := forward(m); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", m.Name, err))
				}
			}
		}
		return &api.BackupReply{}, errors.Join(errs...)
	}
	if i := slices.IndexFunc(c.Members, func(m Member) bool { return m.node() == r.Target.Machine && m.data() }); i >= 0 && action == "format" {
		return forward(c.Members[i])
	}
	if action == "add" && r.Target.Kind == "disk" {
		// The disk is made ready where it is; the settings are the leader's.
		r.Target.Machine = cmpOr(r.Target.Machine, c.self().node())
		reply, err := n.BackupAction(ctx, "format", r)
		if err != nil {
			return nil, err
		}
		r.Target = *reply.Target
	}
	if s, ok := readSeen()[r.Set]; ok && action == "restore" && s.Placement.Mode == modeOn {
		if i := slices.IndexFunc(c.Members, func(m Member) bool { return slices.Contains(s.Placement.On, m.ID) }); i >= 0 {
			return forward(c.Members[i])
		}
	}
	leader, err := leaderName(ctx, c)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(c.Members, func(m Member) bool { return m.node() == leader })
	if i < 0 {
		return nil, errors.New("no machine is active right now")
	}
	return forward(c.Members[i])
}

func (n *Node) localBackup(ctx context.Context, action string, r api.BackupRequest) (*api.BackupReply, error) {
	if slices.Contains([]string{"ssh", "add", "remove", "settings"}, action) {
		defer n.SpreadFiles(ctx)
	}
	if !dataReady() {
		return nil, errors.New("the data disk is not mounted")
	}
	n.backupMu.Lock()
	defer n.backupMu.Unlock()
	conf, reply := readBackupConf(), &api.BackupReply{}
	target := func() (api.BackupTarget, error) {
		i := slices.IndexFunc(conf.Targets, func(t api.BackupTarget) bool { return t.ID == r.Target.ID })
		if i < 0 {
			return api.BackupTarget{}, errors.New("there is no such target")
		}
		return conf.Targets[i], nil
	}
	switch action {
	case "ssh": // the key an SFTP server has to let in
		if conf.SSHPub == "" {
			if err := conf.makeSSHKey(); err != nil {
				return nil, err
			}
			if err := conf.save(); err != nil {
				return nil, err
			}
		}
		reply.PublicKey = conf.SSHPub
		return reply, nil
	case "format":
		t, err := prepareDisk(r.Target)
		reply.Target = &t
		return reply, err
	case "add":
		return n.addTarget(ctx, conf, r)
	case "remove":
		if _, err := target(); err != nil {
			return nil, err
		}
		conf.Targets = slices.DeleteFunc(conf.Targets, func(t api.BackupTarget) bool { return t.ID == r.Target.ID })
		return reply, conf.save()
	case "settings":
		for _, id := range r.Skip {
			if !appIDRe.MatchString(id) {
				return nil, errors.New("no such app")
			}
		}
		conf.NoFiles, conf.Skip = r.NoFiles, r.Skip
		return reply, conf.save()
	case "key":
		if conf.Key == "" {
			return nil, errors.New("there is no backup yet")
		}
		reply.Key = conf.Key
		return reply, nil
	case "run":
		if len(conf.Targets) == 0 {
			return nil, errors.New("there is no target yet")
		}
		return reply, n.backupTry("backup", func(ctx context.Context) error { return n.runAllBackups(ctx, "") })
	case "verify":
		t, err := target()
		if err != nil {
			return nil, err
		}
		return reply, n.backupTry("verify", func(ctx context.Context) error {
			r, err := n.openRepo(ctx, conf, t)
			if err != nil {
				return err
			}
			defer r.close()
			return n.verifyBackup(ctx, r)
		})
	case "list":
		t, err := target()
		if err != nil {
			return nil, err
		}
		ctx, cancel := context.WithTimeout(ctx, 80*time.Second)
		defer cancel()
		reply.Rounds, err = n.listBackups(ctx, conf, t)
		return reply, err
	case "restore":
		t, err := target()
		if err != nil {
			return nil, err
		}
		if err := n.checkRestore(r); err != nil {
			return nil, err
		}
		return reply, n.backupTry("restore", func(ctx context.Context) error { return n.restoreSet(ctx, conf, t, r.Set, r.Round) })
	}
	return nil, errors.New("no such action")
}

func (c *backupConf) makeSSHKey() error {
	dir, err := os.MkdirTemp("", "raitaro-key-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := run("", "ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "raitaro-backup", "-f", dir+"/key"); err != nil {
		return err
	}
	private, err := os.ReadFile(dir + "/key")
	if err != nil {
		return err
	}
	public, err := os.ReadFile(dir + "/key.pub")
	c.SSHKey, c.SSHPub = string(private), strings.TrimSpace(string(public))
	return err
}

// prepareDisk finds the file system of a disk, or makes one.
func prepareDisk(t api.BackupTarget) (api.BackupTarget, error) {
	list, err := readDisks()
	if err != nil {
		return t, err
	}
	i := slices.IndexFunc(list, func(d lsblk) bool { return d.Name == t.Disk })
	if i < 0 {
		return t, fmt.Errorf("there is no disk %q", t.Disk)
	}
	if use, _ := diskUse(list[i]); use != "" {
		return t, fmt.Errorf("%s is in use", t.Disk)
	}
	t.Name = strings.TrimSpace(cmpOr(strings.TrimSpace(list[i].Model), t.Disk))
	if t.Erase {
		dev := list[i].Path
		if err := run("", "wipefs", "--all", "--quiet", dev); err != nil {
			return t, err
		}
		if err := run("label: gpt\ntype=0FC63DAF-8483-4772-8E79-3D69D8477DE4, name=\"raitaro-backup\"\n", "sfdisk", "--quiet", "--wipe=always", "--wipe-partitions=always", dev); err != nil {
			return t, err
		}
		run("", "udevadm", "settle", "--timeout=20")
		part := ""
		for _, p := range []string{dev + "1", dev + "p1"} {
			if exists(p) {
				part = p
			}
		}
		if part == "" {
			return t, errors.New("the disk did not take a partition")
		}
		if err := run("", "mkfs.ext4", "-q", "-m", "0", "-L", "raitaro-backup", part); err != nil {
			return t, err
		}
		run("", "udevadm", "settle", "--timeout=20")
		if list, err = readDisks(); err != nil {
			return t, err
		}
		if i = slices.IndexFunc(list, func(d lsblk) bool { return d.Name == t.Disk }); i < 0 {
			return t, errors.New("the disk went away")
		}
	}
	size := uint64(0)
	list[i].walk(func(p lsblk) {
		if slices.Contains([]string{"ext4", "xfs", "btrfs", "exfat", "vfat", "ntfs"}, p.FSType) && fsUUIDRe.MatchString(p.UUID) && p.Size > size {
			t.Address, size = p.UUID, p.Size
		}
	})
	if size == 0 {
		return t, errors.New("the disk has no file system Raitaro can write to; let it be erased")
	}
	t.Erase = false
	return t, nil
}

// addTarget connects a target. A new one gets an empty backup; one with a
// backup in it needs its key.
func (n *Node) addTarget(ctx context.Context, conf backupConf, r api.BackupRequest) (*api.BackupReply, error) {
	t, reply := r.Target, &api.BackupReply{}
	if err := checkTarget(&t); err != nil {
		return nil, err
	}
	if t.Kind == "disk" && t.Address == "" {
		var err error
		if t, err = prepareDisk(t); err != nil {
			return nil, err
		}
	}
	if slices.ContainsFunc(conf.Targets, func(o api.BackupTarget) bool { return o.Kind == t.Kind && o.Address == t.Address && o.Path == t.Path }) {
		return nil, errors.New("this target is there already")
	}
	if key := strings.ToLower(strings.TrimSpace(r.Key)); key != "" && key != conf.Key {
		if conf.Key != "" && len(conf.Targets) > 0 {
			return nil, errors.New("all targets share one key, and there is one already")
		}
		if !backupKeyRe.MatchString(key) {
			return nil, errors.New("this is no key of a Raitaro backup")
		}
		conf.Key = key
	}
	if conf.Key == "" {
		key, err := recoveryKey()
		if err != nil {
			return nil, err
		}
		conf.Key, reply.Key = key, key
	}
	if t.Kind == "sftp" && conf.SSHKey == "" {
		return nil, errors.New("the server has to know the key of this node first")
	}
	id := make([]byte, 5)
	if err := randomBytes(id); err != nil {
		return nil, err
	}
	t.ID, t.HostKey = hex.EncodeToString(id), ""
	ctx, cancel := context.WithTimeout(ctx, 80*time.Second)
	defer cancel()
	repo, err := n.openRepo(ctx, conf, t)
	if err != nil {
		return nil, err
	}
	defer repo.close()
	_, err = repo.restic(ctx, nil, "cat", "config")
	switch {
	case err == nil:
		reply.Found = true
	case errors.Is(err, errNoRepo):
		if _, err := repo.restic(ctx, nil, "init"); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	if t.Kind == "sftp" {
		hosts, _ := os.ReadFile(filepath.Join(backupDir, t.ID+".hosts"))
		if t.HostKey = string(hosts); t.HostKey == "" {
			return nil, errors.New("the server did not show a key")
		}
	}
	conf.Targets = append(conf.Targets, t)
	return reply, conf.save()
}

func randomBytes(b []byte) error {
	f, err := os.Open("/dev/urandom")
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Read(b)
	return err
}

// --- restoring -----------------------------------------------------------------

type snapshot struct {
	ID      string    `json:"id"`
	Time    time.Time `json:"time"`
	Tags    []string  `json:"tags"`
	Paths   []string  `json:"paths"`
	Summary struct {
		Size uint64 `json:"total_bytes_processed"`
	} `json:"summary"`
}

func (s snapshot) round() string {
	for _, t := range s.Tags {
		if strings.HasPrefix(t, runTag) {
			return t
		}
	}
	return ""
}

func (r *repo) snapshots(ctx context.Context, set string) ([]snapshot, error) {
	args := []string{"snapshots", "--json", "--host", backupHost}
	if set != "" {
		args = append(args, "--tag", set)
	}
	out, err := r.restic(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var list []snapshot
	err = json.Unmarshal(out, &list)
	return slices.DeleteFunc(list, func(s snapshot) bool { return s.round() == "" }), err
}

// rounds groups the snapshots, the newest round first.
func rounds(list []snapshot) []api.BackupRound {
	out := []api.BackupRound{}
	for _, s := range list {
		i := slices.IndexFunc(out, func(r api.BackupRound) bool { return r.ID == s.round() })
		if i < 0 {
			i = len(out)
			at, _ := strconv.ParseInt(strings.TrimPrefix(s.round(), runTag), 10, 64)
			out = append(out, api.BackupRound{ID: s.round(), At: at, Sets: map[string]uint64{}})
		}
		for _, t := range s.Tags {
			if t != s.round() {
				out[i].Sets[t] += s.Summary.Size
			}
		}
	}
	slices.SortFunc(out, func(a, b api.BackupRound) int { return int(b.At - a.At) })
	return out
}

func (n *Node) listBackups(ctx context.Context, conf backupConf, t api.BackupTarget) ([]api.BackupRound, error) {
	r, err := n.openRepo(ctx, conf, t)
	if err != nil {
		return nil, err
	}
	defer r.close()
	list, err := r.snapshots(ctx, "")
	return rounds(list), err
}

func (n *Node) checkRestore(r api.BackupRequest) error {
	if !strings.HasPrefix(r.Round, runTag) || strings.ContainsAny(r.Round, ", ") {
		return errors.New("choose a backup")
	}
	if r.Set == "node" || r.Set == "channels" || r.Set == filesSet {
		return nil
	}
	if !appIDRe.MatchString(r.Set) || !slices.Contains(allInstalled(), r.Set) {
		return errors.New("install the app first, then its data can come back")
	}
	if !n.backupLives(r.Set) {
		return errors.New("the app does not live on this machine")
	}
	return nil
}

// restoreSet brings one set back. Nothing is overwritten: what was there is put
// aside, and the node's own files and the shared ones come into a new folder.
func (n *Node) restoreSet(ctx context.Context, conf backupConf, t api.BackupTarget, set, round string) error {
	r, err := n.openRepo(ctx, conf, t)
	if err != nil {
		return err
	}
	defer r.close()
	all, err := r.snapshots(ctx, set)
	if err != nil {
		return err
	}
	list := slices.DeleteFunc(all, func(s snapshot) bool { return s.round() != round })
	if len(list) == 0 {
		return errors.New("this backup has nothing of it")
	}
	size := uint64(0)
	for _, s := range list {
		size += s.Summary.Size
	}
	if free := freeSpace(); int64(size)+pullRoom/5 > free {
		return errors.New("there is not enough room on the disk")
	}
	stage := filepath.Join(dataDir, "raitaro", ".restore")
	if err := errors.Join(os.RemoveAll(stage), os.MkdirAll(stage, 0o700)); err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	report := func(p float64) {
		n.backupPhase(&api.BackupJob{Phase: "restore", Target: r.target.title(), Set: set, Progress: p})
	}
	dumps := map[string]string{}
	for _, s := range list {
		if len(s.Paths) == 1 && strings.HasSuffix(s.Paths[0], ".dump") {
			dumps[strings.TrimSuffix(filepath.Base(s.Paths[0]), ".dump")] = filepath.Join(stage, s.Paths[0])
		}
		if _, err := r.restic(ctx, report, "restore", s.ID, "--json", "--target", stage, "--verify"); err != nil {
			return err
		}
	}
	date := time.Now().Format("2006-01-02-150405")
	switch set {
	case "node", "channels":
		to := filepath.Join(dataDir, "restored", date)
		return errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), os.Rename(stage, to))
	case filesSet:
		if err := os.MkdirAll(pack.FilesDir, 0o755); err != nil {
			return err
		}
		to := filepath.Join(pack.FilesDir, "restored-"+date)
		return os.Rename(filepath.Join(stage, dataDir, filesTop), to)
	}
	return n.restoreApp(ctx, set, stage, date, dumps)
}

func (n *Node) restoreApp(ctx context.Context, id, stage, date string, dumps map[string]string) error {
	free, err := n.claimApp(id, "restore")
	if err != nil {
		return err
	}
	defer free()
	release := n.holdData(id)
	held := true
	defer func() {
		if held {
			release()
		}
	}()
	_, running := runningProjects(ctx)["raitaro-"+id]
	if _, err := appCompose(ctx, id, "stop"); err != nil {
		return err
	}
	aside := filepath.Join(dataDir, "restored", "before-"+date, id)
	if err := os.MkdirAll(aside, 0o700); err != nil {
		return err
	}
	folders, shares := movePaths(id)
	var moved []string
	back := func() {
		for _, f := range moved {
			os.RemoveAll(filepath.Join(appData(id), f))
			os.Rename(filepath.Join(aside, f), filepath.Join(appData(id), f))
		}
		if running {
			appCompose(context.WithoutCancel(ctx), id, "up", "-d")
		}
	}
	for _, f := range folders {
		from := filepath.Join(stage, appData(id), f)
		if !exists(from) {
			continue
		}
		if err := os.Rename(filepath.Join(appData(id), f), filepath.Join(aside, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			back()
			return err
		}
		moved = append(moved, f)
		if err := os.Rename(from, filepath.Join(appData(id), f)); err != nil {
			back()
			return err
		}
	}
	if id == "nwc" {
		if err := pauseLinks(filepath.Join(appData(id), "state")); err != nil {
			back()
			return err
		}
	}
	for name, dump := range dumps {
		if err := restoreDatabase(ctx, id, name, dump); err != nil {
			back()
			return err
		}
	}
	// The data only opens with the passwords from back then.
	for _, name := range shares {
		if data, err := os.ReadFile(filepath.Join(stage, secretsDir, name)); err == nil {
			if old, err := os.ReadFile(filepath.Join(secretsDir, name)); err == nil {
				os.WriteFile(filepath.Join(aside, "secret-"+name), old, 0o600)
			}
			if err := writeSecret(name, strings.TrimSpace(string(data))); err != nil {
				return err
			}
		}
	}
	if isPackage(id) {
		err = n.setupPackage(id)
	} else {
		err = setupApp(ctx, id, false)
	}
	if err != nil {
		return err
	}
	release()
	held = false
	if !running {
		return nil
	}
	if err := readyAppDB(ctx, id); err != nil {
		return err
	}
	return second(appCompose(ctx, id, "up", "-d", "--force-recreate"))
}

// restoreDatabase fills a new database and swaps the names; the one that was
// there stays as <name>before until the next time.
func restoreDatabase(ctx context.Context, id, name, dump string) error {
	d, err := readAppDB(id)
	if err != nil {
		return err
	}
	if !slices.Contains(d.names, name) {
		return fmt.Errorf("%q is no database of %s", name, id)
	}
	if err := errors.Join(waitWritable(ctx), d.ensureRole(ctx)); err != nil {
		return err
	}
	fresh, before := name+"new", name+"before"
	if _, err := psql(ctx, "DROP DATABASE IF EXISTS "+fresh+" WITH (FORCE)"); err != nil {
		return err
	}
	if err := d.create(ctx, fresh); err != nil {
		return err
	}
	in, err := os.Open(dump)
	if err != nil {
		return err
	}
	defer in.Close()
	cmd := exec.CommandContext(ctx, "runuser", "-u", "postgres", "--", "pg_restore", "-h", "/run/raitaro-pg", "-d", fresh, "--no-owner", "--no-acl",
		"--role", d.role, "--single-transaction", "--exit-on-error")
	cmd.Dir, cmd.Stdin = "/", in
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("database %s: %s", name, lastLines(string(out), 2))
	}
	there, _, err := dbComment(ctx, name)
	if err != nil {
		return err
	}
	if there {
		if _, err := psql(ctx, "DROP DATABASE IF EXISTS "+before+" WITH (FORCE)"); err != nil {
			return err
		}
		if _, err := psql(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname='"+name+"'"); err != nil {
			return err
		}
		if _, err := psql(ctx, "ALTER DATABASE "+name+" RENAME TO "+before); err != nil {
			return err
		}
	}
	_, err = psql(ctx, "ALTER DATABASE "+fresh+" RENAME TO "+name)
	return err
}

// pauseLinks: an old copy does not know what a link has spent since. They stand
// still until somebody says "raitaro nwc resume".
func pauseLinks(dir string) error {
	names, _ := filepath.Glob(dir + "/state.json")
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		var state map[string]any
		d := json.NewDecoder(bytes.NewReader(data))
		d.UseNumber()
		if err := d.Decode(&state); err != nil {
			return err
		}
		links, _ := state["connections"].([]any)
		for _, l := range links {
			if l, ok := l.(map[string]any); ok {
				l["paused"] = true
			}
		}
		st, err := os.Stat(name)
		if err != nil {
			return err
		}
		if data, err = json.MarshalIndent(state, "", "  "); err != nil {
			return err
		}
		sys := st.Sys().(*syscall.Stat_t)
		if _, err := WriteFile(name, data, st.Mode().Perm(), int(sys.Uid), int(sys.Gid)); err != nil {
			return err
		}
	}
	return nil
}

// --- what the clients see ------------------------------------------------------

func (n *Node) localBackupState() api.BackupMachine {
	conf := readBackupConf()
	m := api.BackupMachine{States: readBackupStates(), Sets: n.backupSets(backupConf{})}
	n.backupJobMu.Lock()
	if n.backupJob != nil {
		j := *n.backupJob
		m.Job = &j
	}
	n.backupJobMu.Unlock()
	for id := range m.States {
		if !slices.ContainsFunc(conf.Targets, func(t api.BackupTarget) bool { return t.ID == id }) {
			delete(m.States, id)
		}
	}
	return m
}

// Backup is the settings, without a secret in them, and how it went.
func (n *Node) Backup(ctx context.Context) api.Backup {
	conf := readBackupConf()
	out := api.Backup{Ready: conf.Key != "", NoFiles: conf.NoFiles, Skip: conf.Skip, Targets: []api.BackupTarget{}, Machines: []api.BackupMachine{}}
	for _, t := range conf.Targets {
		t.Secret, t.HostKey, t.Title = "", "", targetConf{t}.title()
		out.Targets = append(out.Targets, t)
	}
	own := n.localBackupState()
	own.Self = true
	c := n.Cluster()
	if c == nil || c.Secrets == nil {
		if s := n.Setup(); s != nil {
			own.Name = s.Name
		}
		out.Machines = append(out.Machines, own)
		return out
	}
	for _, m := range c.Members {
		if !m.data() {
			continue
		}
		s := own
		if m.ID != c.Self {
			s = api.BackupMachine{}
			ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if callPeer(ctx, c, m, "GET", "/backup", nil, &s) != nil {
				s = api.BackupMachine{Offline: true}
			}
			cancel()
		}
		s.ID, s.Name, s.Self = m.node(), m.Name, m.ID == c.Self
		out.Machines = append(out.Machines, s)
	}
	return out
}
