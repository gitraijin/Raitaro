package node

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"strings"
)

// The virtual IP: one address on the LAN that follows the active machine, so
// wallets and peers can use an address that is stable across a failover.

const vipKey = "/raitaro/vip"

// clusterVip reads the virtual IP the LAN should use, "" if none is set.
func clusterVip(ctx context.Context, c *Cluster) (string, error) {
	kvs, err := etcdGet(ctx, c, vipKey, false)
	if err != nil || len(kvs) == 0 {
		return "", err
	}
	var s string
	if err := json.Unmarshal(kvs[0].Value, &s); err != nil {
		return "", err
	}
	return s, nil
}

// SetClusterVip stores the virtual IP the LAN should use; "none" clears it.
// raitarod puts it on the active machine and takes it away from the others.
func (n *Node) SetClusterVip(ctx context.Context, addr string) error {
	c := n.Cluster()
	if c == nil {
		return errors.New("this machine is not in a cluster")
	}
	if addr == "none" {
		addr = ""
	}
	if addr != "" {
		if ip := net.ParseIP(addr); ip == nil || ip.To4() == nil {
			return errors.New("the virtual IP should be an IPv4 address of this network")
		}
	}
	if err := etcdPut(ctx, c, vipKey, addr); err != nil {
		return err
	}
	n.wake()
	return nil
}

// ensureVIP puts the virtual IP on this machine or takes it away. The active
// machine owns it, so a wallet that uses the address always reaches the node
// that runs lnd. Adding it is announced to the LAN (gratuitous ARP), so the
// switch and the clients learn about the new owner right away.
func ensureVIP(vip string, active bool) error {
	iface := defaultIface()
	if iface == "" {
		return nil // no route out of this machine; there is no LAN to answer on
	}
	out, _ := exec.Command("ip", "-4", "addr", "show", "dev", iface).Output()
	has := vip != "" && strings.Contains(string(out), "inet "+vip+"/32")
	switch {
	case active && vip != "" && !has:
		if err := run("", "ip", "addr", "add", vip+"/32", "dev", iface); err != nil {
			return err
		}
		run("", "arping", "-U", "-c", "2", "-I", iface, vip) // its failure is not fatal
	case (!active || vip == "") && has:
		return run("", "ip", "addr", "del", vip+"/32", "dev", iface)
	}
	return nil
}

// defaultIface: the interface that carries the LAN, the one with the default
// route. A LAN that hands out no router leaves none -- then the private IPv4
// address outside the WireGuard interface says where the LAN is. "" when
// there is none at all.
func defaultIface() string {
	if out, err := exec.Command("ip", "-4", "route", "show", "default").Output(); err == nil {
		if iface := defaultIfaceFrom(string(out)); iface != "" {
			return iface
		}
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, i := range ifaces {
		if i.Name == "lo" || i.Name == wgIface {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.To4() != nil && ipn.IP.IsPrivate() {
				return i.Name
			}
		}
	}
	return ""
}

func defaultIfaceFrom(out string) string {
	f := strings.Fields(out)
	for i, w := range f {
		if w == "dev" && i+1 < len(f) {
			return f[i+1]
		}
	}
	return ""
}
