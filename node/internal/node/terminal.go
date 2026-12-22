package node

// A shell on this machine or, over WireGuard, on another one of the cluster,
// and ssh from here to any other: what the terminal in the browser shows. Who
// may open one decides the server (server/terminal.go).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/sys/unix"

	"raitaro/internal/api"
)

const (
	adminUser = "raitaro"
	adminHome = StateDir + "/admin"
	adminKey  = adminHome + "/.ssh/id_ed25519"
)

var hostRe = regexp.MustCompile(`^([a-z_][a-z0-9_.-]{0,31})@([A-Za-z0-9][A-Za-z0-9.:-]{0,252})$`)

// CheckHost: login@host, or login@host:port. With a gate the host is a name the
// gate knows.
func CheckHost(target string) error {
	if !hostRe.MatchString(target) {
		return errors.New("a machine looks like user@192.168.1.20 or user@server.example.com:2222")
	}
	return nil
}

// Shell is what runs in a terminal.
type Shell struct {
	Host api.TerminalHost // where ssh goes; empty for a shell here
	Gate api.GateClient   // for a host behind a Kinko Gate
	Cols uint16
	Rows uint16
}

func sshCommand(s Shell) ([]string, error) {
	m := hostRe.FindStringSubmatch(s.Host.Target)
	if m == nil {
		return nil, CheckHost(s.Host.Target)
	}
	if s.Host.Gate {
		return []string{"/usr/bin/kinko-gate", "ssh", "-l", m[1], m[2]}, nil
	}
	host, port := m[2], "22"
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port = h, p
	}
	return []string{"/usr/bin/ssh", "-o", "ServerAliveInterval=20", "-p", port, "-l", m[1], "--", host}, nil
}

// start runs the shell on a new pseudo terminal. It is a unit of its own, outside
// the sandbox of raitarod, and the same as a login over ssh.
func (s Shell) start(ctx context.Context) (*os.File, *exec.Cmd, error) {
	command := []string{"/bin/bash", "-l"}
	if s.Host.Target != "" {
		var err error
		if command, err = sshCommand(s); err != nil {
			return nil, nil, err
		}
		if s.Host.Gate {
			if err := writeGateClient(s.Gate); err != nil {
				return nil, nil, err
			}
		}
	}
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, err
	}
	fail := func(err error) (*os.File, *exec.Cmd, error) { master.Close(); return nil, nil, err }
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		return fail(err)
	}
	number, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		return fail(err)
	}
	slave, err := os.OpenFile("/dev/pts/"+strconv.Itoa(number), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return fail(err)
	}
	defer slave.Close()
	resize(master, s.Cols, s.Rows)
	args := []string{"--quiet", "--collect", "--pty", "--service-type=exec", "--uid=" + adminUser, "--property=PAMName=login",
		"--working-directory=" + adminHome, "--setenv=TERM=xterm-256color", "--setenv=HOME=" + adminHome, "--setenv=LANG=C.UTF-8", "--"}
	cmd := exec.CommandContext(ctx, "systemd-run", append(args, command...)...)
	cmd.Env = append(os.Environ(), "TERM=xterm-256color")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &unix.SysProcAttr{Setsid: true, Setctty: true}
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	return master, cmd, nil
}

func resize(f *os.File, cols, rows uint16) {
	if cols > 0 && rows > 0 && cols <= 1000 && rows <= 1000 {
		unix.IoctlSetWinsize(int(f.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Col: cols, Row: rows})
	}
}

// RunShell connects a shell with a browser: what is typed and shown goes as
// binary messages, a new size as text.
func RunShell(ctx context.Context, c *websocket.Conn, s Shell) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tty, cmd, err := s.start(ctx)
	if err != nil {
		return err
	}
	var once sync.Once
	end := func() { once.Do(func() { cancel(); tty.Close() }) }
	defer func() { end(); cmd.Wait() }()
	go func() {
		defer end()
		for {
			kind, data, err := c.Read(ctx)
			if err != nil {
				return
			}
			if kind == websocket.MessageText {
				var size struct{ Cols, Rows uint16 }
				if json.Unmarshal(data, &size) == nil {
					resize(tty, size.Cols, size.Rows)
				}
				continue
			}
			if _, err := tty.Write(data); err != nil {
				return
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		k, err := tty.Read(buf)
		if k > 0 {
			if err := c.Write(ctx, websocket.MessageBinary, buf[:k]); err != nil {
				return nil
			}
		}
		if err != nil {
			return nil // the shell has ended
		}
	}
}

// RemoteShell is RunShell on another member, whose messages are passed on.
func (n *Node) RemoteShell(ctx context.Context, c *websocket.Conn, member string, cols, rows uint16) error {
	cl := n.Cluster()
	if cl == nil || cl.Secrets == nil {
		return errors.New("this machine cannot open one on another machine")
	}
	i := slices.IndexFunc(cl.Members, func(m Member) bool { return m.node() == member })
	if i < 0 || !cl.Members[i].data() {
		return errors.New("a witness has no terminal; use ssh")
	}
	req := http.Request{Header: http.Header{}}
	req.SetBasicAuth("raitaro", cl.Secrets.Peer)
	dial, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	far, res, err := websocket.Dial(dial, "ws://"+net.JoinHostPort(cl.Members[i].Addr, peerPort)+"/terminal?"+url.Values{"cols": {fmt.Sprint(cols)}, "rows": {fmt.Sprint(rows)}}.Encode(),
		&websocket.DialOptions{HTTPHeader: req.Header})
	if err != nil {
		if res != nil && res.StatusCode == http.StatusNotFound {
			return errOldPeer
		}
		return fmt.Errorf("%s is not answering", cl.Members[i].Name)
	}
	defer far.CloseNow()
	far.SetReadLimit(1 << 20)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	pass := func(from, to *websocket.Conn) {
		defer stop()
		for {
			kind, data, err := from.Read(ctx)
			if err != nil || to.Write(ctx, kind, data) != nil {
				return
			}
		}
	}
	go pass(c, far)
	pass(far, c)
	return nil
}

func (n *Node) peerTerminal(w http.ResponseWriter, r *http.Request) {
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	cols, _ := strconv.ParseUint(r.URL.Query().Get("cols"), 10, 16)
	rows, _ := strconv.ParseUint(r.URL.Query().Get("rows"), 10, 16)
	if err := RunShell(context.WithoutCancel(r.Context()), c, Shell{Cols: uint16(cols), Rows: uint16(rows)}); err != nil {
		c.Close(websocket.StatusInternalError, cut(err.Error()))
		return
	}
	c.Close(websocket.StatusNormalClosure, "")
}

// cut keeps a reason short enough for a WebSocket.
func cut(s string) string { return s[:min(len(s), 120)] }

func writeGateClient(g api.GateClient) error {
	if g.URL == "" || g.Npub == "" {
		return errors.New("enter the address of your Kinko Gate and your npub first")
	}
	uid, gid, err := ids(adminUser)
	if err != nil {
		return err
	}
	dir := adminHome
	for _, name := range []string{".config", "kinko-gate"} {
		dir = filepath.Join(dir, name)
		if err := os.Mkdir(dir, 0o700); err == nil {
			os.Chown(dir, uid, gid)
		}
	}
	data, _ := json.Marshal(g)
	_, err = WriteFile(filepath.Join(dir, "client.json"), append(data, '\n'), 0o600, uid, gid)
	return err
}

// TerminalKey is the public key the machine shows when it goes to others.
func TerminalKey(ctx context.Context) (string, error) {
	if data, err := os.ReadFile(adminKey + ".pub"); err == nil {
		return strings.TrimSpace(string(data)), nil
	}
	host, _ := os.Hostname()
	out, err := exec.CommandContext(ctx, "systemd-run", "--quiet", "--wait", "--collect", "--pipe", "--uid="+adminUser,
		"/bin/sh", "-c", `umask 077; mkdir -p "$1" && ssh-keygen -q -t ed25519 -N "" -C "$2" -f "$1/id_ed25519"`, "key", filepath.Dir(adminKey), "raitaro@"+host).CombinedOutput()
	if err != nil {
		return "", errors.New(cmpOr(lastLines(string(out), 2), "the key could not be made"))
	}
	data, err := os.ReadFile(adminKey + ".pub")
	return strings.TrimSpace(string(data)), err
}
