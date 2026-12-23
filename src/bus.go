package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const maxText = 256 << 10

// Agent is what others may know about an agent.
type Agent struct {
	Name    string    `json:"name"`
	Machine string    `json:"machine"`
	Client  string    `json:"client,omitempty"`
	Folder  string    `json:"folder,omitempty"`
	Path    string    `json:"path,omitempty"`
	Online  bool      `json:"online"`
	Waiting int       `json:"waiting,omitempty"` // unread messages
	Seen    time.Time `json:"seen"`
}

// Bus is the whole daemon.
type Bus struct {
	cfg   Config
	store *Store
	key   []byte // made from the password
	id    string // new at every start
	cert  tls.Certificate
	log   *log.Logger

	agentsMu sync.Mutex // held while this computer's list of agents is made and sent, before mu
	mu       sync.Mutex
	links    map[string]*link    // by computer name, like the next two
	peers    map[string]string   // address of every computer connected since the start
	remote   map[string][]Agent  // the last list each computer sent
	sessions map[string]*session // by session id
	nearby   map[string]beacon   // by computer id
	dials    map[string]*dialState

	httpLn, peerLn net.Listener
	http           *http.Server
	strangers      chan struct{}
	wakeDial       chan struct{}
	asked          chan struct{} // closed by the command "stop"
	askedOnce      sync.Once
	done           chan struct{}
	closing        sync.Once
	wg             sync.WaitGroup
}

func newBus(cfg Config, password string, lg *log.Logger) (*Bus, error) {
	// The port comes first: it is what lets only one agentbus run on a computer.
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", cfg.AgentPort))
	if err != nil {
		return nil, fmt.Errorf("the port for agents: %w (to change it: agent_port in agentbus.json)", err)
	}
	b := &Bus{
		cfg: cfg, store: newStore(), log: lg, httpLn: ln, links: map[string]*link{}, peers: map[string]string{},
		remote: map[string][]Agent{}, sessions: map[string]*session{}, nearby: map[string]beacon{}, dials: map[string]*dialState{},
		strangers: make(chan struct{}, maxStrangers), wakeDial: make(chan struct{}, 1), asked: make(chan struct{}), done: make(chan struct{}),
	}
	if err := b.start(password); err != nil {
		b.Close()
		return nil, err
	}
	return b, nil
}

func (b *Bus) start(password string) (err error) {
	if b.key, err = passwordKey(password); err != nil {
		return err
	}
	if b.cert, b.id, err = certificate(); err != nil {
		return err
	}
	host := ""
	if b.cfg.loopback {
		host = "127.0.0.1" // so that Windows does not ask about its firewall for every test run
	}
	if b.peerLn, err = net.Listen("tcp", fmt.Sprintf("%s:%d", host, b.cfg.PeerPort)); err != nil {
		return fmt.Errorf("the port for other computers: %w (to change it: peer_port in agentbus.json)", err)
	}
	b.http = &http.Server{Handler: b.routes(), ReadHeaderTimeout: 10 * time.Second, ErrorLog: b.log}
	b.goDo(func() { b.http.Serve(b.httpLn) })
	b.goDo(b.acceptPeers)
	b.goDo(b.dialLoop)
	b.goDo(b.upkeep)
	if b.cfg.Discovery {
		b.goDo(b.discover)
	}
	b.log.Printf("started: %s, agents on %s, computers on %s", b.cfg.Name, b.httpLn.Addr(), b.peerLn.Addr())
	return nil
}

func (b *Bus) goDo(fn func()) {
	b.wg.Add(1)
	go func() { defer b.wg.Done(); fn() }()
}

// Close stops everything.
func (b *Bus) Close() {
	b.closing.Do(func() {
		close(b.done)
		if b.http != nil {
			b.http.Close()
		}
		if b.httpLn != nil {
			b.httpLn.Close()
		}
		if b.peerLn != nil {
			b.peerLn.Close()
		}
		b.mu.Lock()
		for _, l := range b.links {
			l.close()
		}
		b.mu.Unlock()
		b.wg.Wait()
		b.log.Print("stopped")
	})
}

func (b *Bus) upkeep() {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-b.done:
			return
		case <-tick.C:
			b.pushAll()
			b.forgetSessions()
			if b.store.Expire(keepMail) {
				b.broadcastAgents() // how much waits has changed
			}
		}
	}
}

// broadcastAgents sends this computer's list of agents to all others, at every change. Each computer answers for its own
// agents only, and every computer has the lists of all.
func (b *Bus) broadcastAgents() {
	b.agentsMu.Lock()
	defer b.agentsMu.Unlock()
	list := b.localAgents()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, l := range b.links {
		l.control(frame{T: "agents", Agents: list})
	}
}

// remembered is how long a closed agent can still be written to: long enough for an answer to one that is being reopened.
const remembered = 24 * time.Hour

// openAgents is the list people and agents see: who is open now, and closed ones only while mail waits for them.
func (b *Bus) openAgents() []Agent {
	return slices.DeleteFunc(b.allAgents(), func(a Agent) bool { return !a.Online && a.Waiting == 0 })
}

// localAgents lists this computer's agents: online, closed less than a day ago, or with mail waiting.
func (b *Bus) localAgents() []Agent {
	all := b.store.Agents()
	b.mu.Lock()
	online := map[string]bool{}
	for _, s := range b.sessions {
		if s.rec.Name != "" && s.live() {
			online[s.rec.Name] = true
		}
	}
	b.mu.Unlock()
	out := []Agent{}
	for _, a := range all {
		a.Machine, a.Online = b.cfg.Name, online[a.Name]
		if a.Online || time.Since(a.Seen) < remembered || a.Waiting > 0 {
			out = append(out, a)
		}
	}
	return out
}

func (b *Bus) allAgents() []Agent {
	out := b.localAgents()
	b.mu.Lock()
	for name, list := range b.remote {
		_, unsent := b.store.Outgoing(name)
		for _, a := range list {
			a.Waiting += unsent[a.Name]
			a.Machine = name
			a.Online = a.Online && b.links[name] != nil
			out = append(out, a)
		}
	}
	b.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return out[i].Machine+"\x00"+out[i].Name < out[j].Machine+"\x00"+out[j].Name
	})
	return out
}

// resolve finds who an address means: an agent name and the computer it is on ("" for this one).
func (b *Bus) resolve(to string) (agent, peer, shown string, err error) {
	name, machine, hasMachine := strings.Cut(strings.TrimSpace(to), "@")
	name = cleanName(name)
	if name == "" {
		return "", "", "", errors.New("say who the message is for: agent@computer")
	}
	agents := b.allAgents()
	var known []string
	for _, a := range b.openAgents() {
		known = append(known, a.Name+"@"+a.Machine)
	}
	if len(known) == 0 {
		known = []string{"none"}
	}
	unknown := fmt.Errorf("no agent %q. Open agents: %s", to, strings.Join(known, ", "))
	if !hasMachine {
		var hits []Agent
		for _, a := range agents {
			if a.Name == name {
				hits = append(hits, a)
			}
		}
		if len(hits) == 0 {
			return "", "", "", unknown
		}
		if len(hits) > 1 {
			return "", "", "", fmt.Errorf("several agents are called %q; add the computer. Open agents: %s", name, strings.Join(known, ", "))
		}
		machine = hits[0].Machine
	}
	isKnown := func() bool {
		for _, a := range agents {
			if a.Name == name && a.Machine == machine {
				return true
			}
		}
		return false
	}
	machine = strings.ToLower(machine)
	if machine == b.cfg.Name {
		if !isKnown() {
			return "", "", "", unknown
		}
		return name, "", name + "@" + machine, nil
	}
	b.mu.Lock()
	_, met := b.peers[machine]
	b.mu.Unlock()
	if !met {
		return "", "", "", fmt.Errorf("no computer %q has been connected since agentbus started here", machine)
	}
	if !isKnown() {
		return "", "", "", unknown
	}
	return name, machine, name + "@" + machine, nil
}

// send takes a message in and sees to its delivery.
func (b *Bus) send(from, to, text, replyTo string) (Message, Status, error) {
	if strings.TrimSpace(text) == "" {
		return Message{}, Status{}, errors.New("the message is empty")
	}
	if len(text) > maxText {
		return Message{}, Status{}, fmt.Errorf("the message has %d bytes; the most is %d", len(text), maxText)
	}
	agent, peer, shown, err := b.resolve(to)
	if err != nil {
		return Message{}, Status{}, err
	}
	m := Message{ID: randomHex(8), From: from + "@" + b.cfg.Name, To: agent, Text: text, ReplyTo: replyTo, Time: time.Now().UTC()}
	st, err := b.store.Send(m, peer, shown)
	if err != nil {
		return Message{}, Status{}, err
	}
	b.log.Printf("message %s: %s -> %s, %d bytes", m.ID, m.From, shown, len(text))
	if peer == "" {
		b.push(agent)
	} else {
		b.wake(peer)
	}
	return m, st, nil
}

func (b *Bus) ack(agent string, ids []string) []string {
	done, peers := b.store.Ack(agent, ids)
	for p := range peers {
		b.wake(p)
	}
	return done
}

func (b *Bus) wake(peer string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if l := b.links[peer]; l != nil {
		l.poke()
	}
}
