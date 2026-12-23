package main

import (
	"encoding/json"
	"fmt"
	"net"
	"time"
)

const beaconPort = 7719

// beacon is the announcement a computer makes on the local network. It is a hint, never proof: whoever answers at the
// address must still show the password.
type beacon struct {
	App  string `json:"app"`
	ID   string `json:"id"`
	Name string `json:"name"`
	Port int    `json:"port"`

	addr string
	seen time.Time
}

// localNets lists this computer's IPv4 networks.
func localNets() []*net.IPNet {
	var out []*net.IPNet
	ifs, _ := net.Interfaces()
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := i.Addrs()
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
				out = append(out, &net.IPNet{IP: n.IP.To4(), Mask: n.Mask})
			}
		}
	}
	return out
}

// discover announces this computer by broadcast on every local network and remembers who else does.
func (b *Bus) discover() {
	var c *net.UDPConn
	for c == nil {
		var err error
		if c, err = net.ListenUDP("udp4", &net.UDPAddr{Port: beaconPort}); err != nil {
			b.log.Printf("discovery is off for now: %v", err)
			select {
			case <-b.done:
				return
			case <-time.After(time.Minute):
			}
		}
	}
	b.goDo(func() { <-b.done; c.Close() })
	b.goDo(func() { b.announce(c) })
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-b.done:
				return
			case <-time.After(100 * time.Millisecond): // Windows reports refused datagrams here
				continue
			}
		}
		var m beacon
		if !unmarshal(buf[:n], &m) || m.App != "agentbus" || m.ID == b.id || len(m.ID) != 64 || cleanName(m.Name) != m.Name || !onLocalNetwork(from.IP) {
			continue
		}
		m.addr, m.seen = fmt.Sprintf("%s:%d", from.IP, m.Port), time.Now()
		b.mu.Lock()
		_, known := b.nearby[m.ID]
		if known || len(b.nearby) < 256 {
			b.nearby[m.ID] = m
		}
		for id, o := range b.nearby {
			// Another id at the same address is the same computer before it was started again.
			if time.Since(o.seen) > 5*time.Minute || o.addr == m.addr && id != m.ID {
				delete(b.nearby, id)
			}
		}
		b.mu.Unlock()
		if !known {
			b.pokeDial()
		}
	}
}

func (b *Bus) announce(c *net.UDPConn) {
	raw, _ := json.Marshal(beacon{App: "agentbus", ID: b.id, Name: b.cfg.Name, Port: b.peerPort()})
	for {
		for _, n := range localNets() {
			to := make(net.IP, 4)
			for i := range to {
				to[i] = n.IP[i] | ^n.Mask[i]
			}
			c.WriteToUDP(raw, &net.UDPAddr{IP: to, Port: beaconPort})
		}
		select {
		case <-b.done:
			return
		case <-time.After(15 * time.Second):
		}
	}
}
