package node

// An added app with "network" reaches the devices of the home network, but its
// own network hears none of their announcements: multicast stops at the bridge.
// raitarod carries mDNS across, the app's questions out and the answers of the
// devices in, so Home Assistant finds what is there. What the app says about
// itself stays inside; nobody could reach it at that address.

import (
	"context"
	"net"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/ipv4"

	"raitaro/internal/pack"
)

var mdnsGroup = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// homeInterfaces are those that lead into the home network.
func homeInterfaces() []net.Interface {
	list, _ := net.Interfaces()
	return slices.DeleteFunc(list, func(i net.Interface) bool {
		return i.Flags&net.FlagUp == 0 || i.Flags&net.FlagMulticast == 0 || i.Flags&net.FlagLoopback != 0 || i.Name == wgIface ||
			slices.Contains(tailnetIfaces, i.Name) || strings.HasPrefix(i.Name, "rta-") || strings.HasPrefix(i.Name, "veth") || strings.HasPrefix(i.Name, "docker")
	})
}

func carryMDNS(ctx context.Context, number int) {
	for ctx.Err() == nil { // interfaces come and go, the bridge comes with the app
		round, cancel := context.WithTimeout(ctx, 10*time.Minute)
		mdnsRound(round, pack.Bridge(number))
		cancel()
		select {
		case <-ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func mdnsRound(ctx context.Context, bridge string) {
	inside, err := net.InterfaceByName(bridge)
	if err != nil {
		return
	}
	conn, err := net.ListenMulticastUDP("udp4", inside, mdnsGroup)
	if err != nil {
		return
	}
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	defer conn.Close()
	p := ipv4.NewPacketConn(conn)
	home := homeInterfaces()
	for i := range home {
		p.JoinGroup(&home[i], mdnsGroup)
	}
	if p.SetControlMessage(ipv4.FlagInterface, true) != nil {
		return
	}
	p.SetMulticastLoopback(false)
	p.SetMulticastTTL(255)
	buf := make([]byte, 9000)
	for {
		n, cm, _, err := p.ReadFrom(buf)
		if err != nil {
			return
		}
		if n < 12 || cm == nil {
			continue
		}
		answer := buf[2]&0x80 != 0
		switch {
		case cm.IfIndex == inside.Index && !answer:
			for i := range home {
				p.WriteTo(buf[:n], &ipv4.ControlMessage{IfIndex: home[i].Index}, mdnsGroup)
			}
		case cm.IfIndex != inside.Index && answer:
			p.WriteTo(buf[:n], &ipv4.ControlMessage{IfIndex: inside.Index}, mdnsGroup)
		}
	}
}
