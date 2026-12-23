package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxFrame     = 2 << 20
	maxStranger  = 8 << 10 // the frames of a computer that has not shown the password yet
	maxStrangers = 16      // at once
	pingEvery    = 10 * time.Second
	silenceLimit = 35 * time.Second
	window       = 16 // items sent and not yet confirmed
)

// frame is everything two computers say to each other: a length, then this as JSON.
type frame struct {
	T      string  `json:"t"` // proof, hello, agents, item, ok, ping, bye
	Proof  []byte  `json:"proof,omitempty"`
	Name   string  `json:"name,omitempty"`
	Port   int     `json:"port,omitempty"`
	Agents []Agent `json:"agents,omitempty"`
	Key    uint64  `json:"key,omitempty"`
	Item   *Item   `json:"item,omitempty"`
	Error  string  `json:"error,omitempty"`
}

func unmarshal(raw []byte, v any) bool { return json.Unmarshal(raw, v) == nil }

func writeFrame(w io.Writer, f frame) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if len(raw) > maxFrame {
		return errors.New("frame too large")
	}
	_, err = w.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(raw))), raw...))
	return err
}

func readFrame(r io.Reader, max uint32) (f frame, err error) {
	var head [4]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return
	}
	n := binary.BigEndian.Uint32(head[:])
	if n > max {
		return f, errors.New("frame too large")
	}
	raw := make([]byte, n)
	if _, err = io.ReadFull(r, raw); err != nil {
		return
	}
	return f, json.Unmarshal(raw, &f)
}

// certificate makes a new key and a certificate that carries it. Its hash is the computer's id until agentbus stops.
func certificate() (tls.Certificate, string, error) {
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	t := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Unix(0, 0), NotAfter: time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, key.Public(), key)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return tls.Certificate{}, "", err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, certID(cert), nil
}

func certID(c *x509.Certificate) string {
	sum := sha256.Sum256(c.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// tlsConfig encrypts and proves nothing more: who the other side is, the password decides.
func (b *Bus) tlsConfig() *tls.Config {
	return &tls.Config{
		Certificates: []tls.Certificate{b.cert}, MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAnyClientCert, InsecureSkipVerify: true, SessionTicketsDisabled: true,
	}
}

// keyRounds makes guessing slow for whoever overhears a proof by posing as a computer of the bus.
var keyRounds = 600_000

func passwordKey(password string) ([]byte, error) {
	return pbkdf2.Key(sha256.New, password, []byte("agentbus password"), keyRounds, 32)
}

var (
	errPassword = errors.New("it has another password")
	errSelf     = errors.New("this is the same computer")
)

// greet shows the password to the other side, checks theirs, and learns the computer's name. The proof is bound to this
// very TLS connection, so it can't be passed on. The one who calls shows it first.
func (b *Bus) greet(t *tls.Conn, calling bool) (id string, hello frame, err error) {
	t.SetDeadline(time.Now().Add(10 * time.Second))
	if err = t.Handshake(); err != nil {
		return
	}
	state := t.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return "", hello, errors.New("no certificate")
	}
	if id = certID(state.PeerCertificates[0]); id == b.id {
		return id, hello, errSelf
	}
	secret, err := state.ExportKeyingMaterial("agentbus password", nil, 32)
	if err != nil {
		return
	}
	proof := func(caller bool) []byte {
		m := hmac.New(sha256.New, b.key)
		fmt.Fprintf(m, "caller=%v ", caller)
		m.Write(secret)
		return m.Sum(nil)
	}
	if calling {
		if err = writeFrame(t, frame{T: "proof", Proof: proof(true)}); err != nil {
			return
		}
	}
	f, err := readFrame(t, maxStranger)
	if err != nil {
		return
	}
	if f.T != "proof" || !hmac.Equal(f.Proof, proof(!calling)) {
		if !calling {
			time.Sleep(time.Second) // guessing over the network is slow too
			writeFrame(t, frame{T: "bye"})
		}
		return id, hello, errPassword
	}
	if !calling {
		if err = writeFrame(t, frame{T: "proof", Proof: proof(false)}); err != nil {
			return
		}
	}
	if err = writeFrame(t, frame{T: "hello", Name: b.cfg.Name, Port: b.peerPort()}); err != nil {
		return
	}
	if hello, err = readFrame(t, maxStranger); err != nil {
		return
	}
	if hello.T != "hello" || hello.Name == "" || cleanName(hello.Name) != hello.Name {
		return id, hello, errors.New("it sent a broken greeting")
	}
	if hello.Name == b.cfg.Name {
		return id, hello, fmt.Errorf("it is also called %q: give one of them another \"name\" in agentbus.json", hello.Name)
	}
	return id, hello, nil
}

func (b *Bus) peerPort() int { return b.peerLn.Addr().(*net.TCPAddr).Port }

// onLocalNetwork says whether an address belongs to a private network: nothing else is let in or dialed.
func onLocalNetwork(ip net.IP) bool {
	return ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast()
}

func (b *Bus) acceptPeers() {
	for {
		c, err := b.peerLn.Accept()
		if err != nil {
			select {
			case <-b.done:
				return
			case <-time.After(200 * time.Millisecond):
				continue
			}
		}
		if a, ok := c.RemoteAddr().(*net.TCPAddr); !ok || !onLocalNetwork(a.IP) {
			c.Close()
			continue
		}
		b.goDo(func() { b.welcome(c) })
	}
}

func (b *Bus) welcome(c net.Conn) {
	defer c.Close()
	select {
	case b.strangers <- struct{}{}:
	default:
		return // enough unknown callers for now; a computer of the bus calls again
	}
	t := tls.Server(c, b.tlsConfig())
	id, hello, err := b.greet(t, false)
	<-b.strangers
	host, _, _ := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		if errors.Is(err, errPassword) {
			b.log.Printf("refused a computer at %s: %v", host, err)
		}
		return
	}
	b.runLink(id, hello.Name, id, net.JoinHostPort(host, fmt.Sprint(hello.Port)), t)
}

// link is one live connection to another computer of the bus. Only its pump writes, only its reader reads, so neither can block
// the other.
type link struct {
	peer, id, dialer string // the computer's name, its id, the id of the one who called
	conn             *tls.Conn
	ctl              chan frame
	wakeup           chan struct{}
	done             chan struct{}
	once             sync.Once
	inflight         atomic.Int32
}

func (l *link) close() {
	l.once.Do(func() { close(l.done); l.conn.NetConn().Close() })
}

func (l *link) poke() {
	select {
	case l.wakeup <- struct{}{}:
	default:
	}
}

func (l *link) control(f frame) {
	select {
	case l.ctl <- f:
	case <-l.done:
	default:
		l.close() // far behind: start again with a fresh connection
	}
}

// runLink serves a connection until it breaks. When both computers called at once, both keep the connection made by the
// one with the lower id.
func (b *Bus) runLink(id, name, dialer, addr string, c *tls.Conn) error {
	l := &link{peer: name, id: id, dialer: dialer, conn: c, ctl: make(chan frame, 1024), wakeup: make(chan struct{}, 1), done: make(chan struct{})}
	defer l.close()
	b.agentsMu.Lock() // the first list and the later changes go out in the order they happen
	agents := b.localAgents()
	b.mu.Lock()
	refuse := func(err error) error {
		b.mu.Unlock()
		b.agentsMu.Unlock()
		return err
	}
	select {
	case <-b.done:
		return refuse(net.ErrClosed)
	default:
	}
	if old := b.links[name]; old != nil {
		if old.id != id {
			return refuse(sameName(name))
		}
		if old.dialer != dialer && dialer != min(id, b.id) {
			return refuse(errSecondLink)
		}
		old.close()
	}
	b.links[name] = l
	b.peers[name] = addr
	l.control(frame{T: "agents", Agents: agents})
	b.mu.Unlock()
	b.agentsMu.Unlock()
	b.log.Printf("connected to %s at %s", name, c.RemoteAddr())

	c.SetDeadline(time.Time{})
	pumped := make(chan struct{})
	go func() { defer close(pumped); defer l.close(); b.pump(l) }()
	err := b.readLink(l)
	l.close()
	<-pumped
	b.mu.Lock()
	if b.links[name] == l {
		delete(b.links, name)
		b.log.Printf("connection to %s ended: %v", name, err)
	}
	b.mu.Unlock()
	b.pokeDial()
	return nil
}

var errSecondLink = errors.New("already connected")

// sameName is why a second computer with the name of a connected one is refused.
type sameName string

func (n sameName) Error() string {
	return fmt.Sprintf("another computer called %q is connected: give one of them another \"name\" in agentbus.json", string(n))
}

func (b *Bus) pump(l *link) {
	tick := time.NewTicker(pingEvery)
	defer tick.Stop()
	write := func(f frame) bool {
		l.conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
		return writeFrame(l.conn, f) == nil
	}
	var after, oldest uint64
	var oldestSince time.Time
	for {
		// Answers first, so the other side's window keeps moving.
		for {
			select {
			case f := <-l.ctl:
				if !write(f) {
					return
				}
				continue
			default:
			}
			break
		}
		if room := window - int(l.inflight.Load()); room > 0 {
			if q, ok := b.store.Next(l.peer, after); ok {
				l.inflight.Add(1)
				if !write(frame{T: "item", Key: q.Key, Item: &q.Item}) {
					return
				}
				after = q.Key
				continue
			}
		}
		select {
		case <-l.done:
			return
		case f := <-l.ctl:
			if !write(f) {
				return
			}
		case <-l.wakeup:
		case <-tick.C:
			if !write(frame{T: "ping"}) {
				return
			}
			// Sent but unconfirmed for too long: a new connection sends it again.
			if first, ok := b.store.Next(l.peer, 0); ok && first.Key <= after {
				if first.Key != oldest {
					oldest, oldestSince = first.Key, time.Now()
				} else if time.Since(oldestSince) > silenceLimit {
					b.log.Printf("no confirmation from %s, reconnecting", l.peer)
					return
				}
			} else {
				oldest = 0
			}
		}
	}
}

func (b *Bus) readLink(l *link) error {
	r := bufio.NewReader(l.conn)
	for {
		l.conn.SetReadDeadline(time.Now().Add(silenceLimit))
		f, err := readFrame(r, maxFrame)
		if err != nil {
			return err
		}
		switch f.T {
		case "agents":
			b.mu.Lock()
			b.remote[l.peer] = f.Agents
			b.mu.Unlock()
		case "item":
			if f.Item == nil {
				return errors.New("empty item")
			}
			b.takeItem(l.peer, *f.Item)
			l.control(frame{T: "ok", Key: f.Key})
		case "ok":
			b.store.Sent(l.peer, f.Key)
			l.inflight.Add(-1)
			l.poke()
		}
	}
}

// takeItem takes in what another computer sent. Only after it returns is the item confirmed.
func (b *Bus) takeItem(peer string, it Item) {
	if it.Msg == nil {
		b.store.MarkRead(it.Receipt, peer)
		return
	}
	m := *it.Msg
	m.To = cleanName(m.To)
	// A computer speaks only for its own agents.
	from, _, _ := strings.Cut(m.From, "@")
	m.From = cleanName(from) + "@" + peer
	if b.store.Receive(m, peer) {
		b.log.Printf("message %s: %s -> %s, %d bytes", m.ID, m.From, m.To, len(m.Text))
		b.push(m.To)
	}
}

// dialState is what is known about an address where a computer of the bus may be.
type dialState struct {
	next  time.Time
	delay time.Duration
	busy  bool
	id    string // who answered there, or announced itself from there
	said  string // why the last try failed, once per reason in the log
	clash bool   // the last try met a second computer with the name of a connected one
}

func (b *Bus) pokeDial() {
	select {
	case b.wakeDial <- struct{}{}:
	default:
	}
}

// dialLoop calls every address it knows of until a computer is connected: announced on the network, written in the
// settings, or connected before.
func (b *Bus) dialLoop() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-tick.C:
		case <-b.wakeDial:
		}
		b.mu.Lock()
		linked := map[string]bool{b.id: true}
		for _, l := range b.links {
			linked[l.id] = true
		}
		addrs := map[string]bool{}
		for id, n := range b.nearby {
			if d := b.dialState(n.addr); d.id != id && !d.busy { // someone new there, or the same one started again
				d.id, d.next, d.delay = id, time.Time{}, time.Second
			}
			addrs[n.addr] = true
		}
		for _, a := range b.cfg.Computers {
			addrs[a] = true
		}
		for name, a := range b.peers {
			if b.links[name] == nil {
				addrs[a] = true
			}
		}
		for addr := range addrs {
			d := b.dialState(addr)
			if d.busy || linked[d.id] || time.Now().Before(d.next) {
				continue
			}
			d.busy = true
			b.goDo(func() { b.dial(addr, d) })
		}
		b.mu.Unlock()
	}
}

// dialState finds or makes the state of an address. b.mu is held.
func (b *Bus) dialState(addr string) *dialState {
	d := b.dials[addr]
	if d == nil {
		d = &dialState{delay: time.Second}
		b.dials[addr] = d
	}
	return d
}

func (b *Bus) dial(addr string, d *dialState) {
	id := ""
	c, err := (&net.Dialer{Timeout: 4 * time.Second}).Dial("tcp", addr)
	if err == nil {
		if a, ok := c.RemoteAddr().(*net.TCPAddr); !ok || !onLocalNetwork(a.IP) {
			err = errors.New("this address is not on a private network")
		} else {
			t := tls.Client(c, b.tlsConfig())
			var hello frame
			if id, hello, err = b.greet(t, true); err == nil {
				b.mu.Lock()
				d.id, d.said = id, ""
				b.mu.Unlock()
				err = b.runLink(id, hello.Name, b.id, addr, t)
			}
		}
		c.Close()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if id != "" {
		d.id = id
	}
	d.clash = errors.As(err, new(sameName))
	longest := 15 * time.Second
	switch {
	case err == nil: // it was connected: try again soon
		d.delay = 500 * time.Millisecond
	case errors.Is(err, errPassword), errors.Is(err, errSelf):
		longest = time.Minute
	}
	if err != nil && !errors.Is(err, errSecondLink) && !errors.Is(err, errSelf) && err.Error() != d.said {
		d.said = err.Error()
		b.log.Printf("no connection to %s: %v", addr, err)
	}
	d.busy, d.next = false, time.Now().Add(d.delay)
	d.delay = min(d.delay*2, longest)
}
