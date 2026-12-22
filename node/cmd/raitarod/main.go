// raitarod is the node service: the only program that changes the node.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"

	"raitaro/internal/node"
	"raitaro/internal/server"
)

var version = "dev"

func main() {
	log.SetFlags(0) // the journal adds the time
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) == 2 && os.Args[1] == "--encrypt-early" {
		// raitaro-encrypt.service: encrypt the volumes the setup prepared,
		// before the holders of /var are up; the boot then continues on
		// the encrypted devices.
		return node.EncryptEarly()
	}
	if len(os.Args) == 3 && os.Args[1] == "--storage-job" {
		return node.StorageJob(os.Args[2])
	}
	if len(os.Args) == 2 && os.Args[1] == "--storage-move" {
		return node.StorageMove() // early on the boot after the copy
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := os.MkdirAll(node.StateDir+"/private", 0o700); err != nil {
		return err
	}
	n, err := node.New(version)
	if err != nil {
		return err
	}
	if err := importKey(n); err != nil {
		log.Printf("ssh key from the VM host: %v", err)
	}
	s, err := server.New(n)
	if err != nil {
		return err
	}
	g, err := user.LookupGroup("raitaro")
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		return err
	}
	go n.Run(ctx)
	return s.Run(ctx, gid, func() {
		log.Printf("raitarod %s ready", version)
		notify("READY=1")
	})
}

// importKey takes an ssh key the VM host passed as a systemd credential, and the
// address it is reached by, if that is not its own.
func importKey(n *node.Node) error {
	dir := os.Getenv("CREDENTIALS_DIRECTORY")
	if dir == "" {
		return nil
	}
	if a, err := os.ReadFile(filepath.Join(dir, "raitaro.address")); err == nil {
		if err := n.OutsideAddress(string(a)); err != nil {
			log.Print(err) // it is only shown to people
		}
	}
	key, err := os.ReadFile(filepath.Join(dir, "raitaro.ssh_key"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return n.AddSSHKey(string(key))
}

func notify(state string) {
	path := os.Getenv("NOTIFY_SOCKET")
	if path == "" {
		return
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: path, Net: "unixgram"})
	if err != nil {
		return
	}
	defer c.Close()
	c.Write([]byte(state))
}
