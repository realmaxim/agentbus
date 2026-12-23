package main

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// Message states, as the sender sees them.
const (
	StateQueued    = "queued"    // here, not yet on the other computer
	StateDelivered = "delivered" // on the receiver's computer
	StateExpired   = "expired"   // nobody acknowledged it in time; the agent may still have seen it
	StateRead      = "read"      // the receiving agent acknowledged it
)

// rank orders the states: a message only moves forward.
var rank = map[string]int{StateQueued: 0, StateDelivered: 1, StateExpired: 2, StateRead: 3}

// keepMail is how long a message waits on each computer it passes, for the other computer or for its agent. Then it is
// dropped and its sender sees "expired": agentbus is for talk in real time, and old mail is worse than none.
const keepMail = 24 * time.Hour

// wallNow is the time by the clock on the wall. The other clock may stand still while a computer sleeps, and a day must
// end there too.
func wallNow() time.Time { return time.Now().Round(0) }

// maxWaiting is how many messages may wait for one agent here, or for one computer: memory is not endless.
const maxWaiting = 10000

// Message is one letter between two agents.
type Message struct {
	ID      string    `json:"id"`
	From    string    `json:"from"` // agent@computer
	To      string    `json:"to"`   // agent name on the receiving computer
	Text    string    `json:"text"`
	ReplyTo string    `json:"reply_to,omitempty"`
	Time    time.Time `json:"time"`
}

// Status is what is known about a message id, sent or received.
type Status struct {
	State string
	To    string
	Peer  string // the other computer, empty for a local message
	Time  time.Time
}

// Item is what waits for another computer: a message, or the receipt for one.
type Item struct {
	Msg     *Message `json:"msg,omitempty"`
	Receipt string   `json:"receipt,omitempty"` // id of a message that was read
}

type queued struct {
	Key  uint64
	Item Item
	At   time.Time
}

// old says whether an entry has waited too long to be sent. A receipt waits twice as long as a message: its sender
// knows the message that long, and "read" is worth more to it than "expired".
func (q queued) old(keep time.Duration) bool {
	if q.Item.Msg == nil {
		keep *= 2
	}
	return time.Since(q.At) > keep
}

// Store holds the mail and the agents of this computer, in memory only.
type Store struct {
	mu      sync.Mutex
	last    uint64               // key of the newest outbox entry
	inbox   map[string][]Message // unread, by agent
	outbox  map[string][]queued  // by computer
	in, out map[string]Status    // by message id; a message within this computer is in both
	agents  map[string]Agent
	names   map[string]string // the name an agent chose in a folder
}

func newStore() *Store {
	return &Store{inbox: map[string][]Message{}, outbox: map[string][]queued{}, in: map[string]Status{}, out: map[string]Status{},
		agents: map[string]Agent{}, names: map[string]string{}}
}

func (s *Store) Agent(name string) (Agent, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.agents[name]
	return a, ok
}

func (s *Store) PutAgent(a Agent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a.Seen = time.Now()
	s.agents[a.Name] = a
}

// Touch notes that an agent was here just now.
func (s *Store) Touch(name string) {
	if a, ok := s.Agent(name); ok {
		s.PutAgent(a)
	}
}

func (s *Store) Agents() []Agent {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Agent
	for _, a := range s.agents {
		a.Waiting = len(s.inbox[a.Name])
		out = append(out, a)
	}
	return out
}

func (s *Store) ChosenName(place string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.names[place]
}

func (s *Store) ChooseName(place, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.names[place] = name
}

// Receive takes in a message from another computer. A repeat of one already here changes nothing and returns false.
func (s *Store) Receive(m Message, peer string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, known := s.in[m.ID]; known {
		return false
	}
	s.take(m, peer)
	return true
}

func (s *Store) take(m Message, peer string) {
	s.inbox[m.To] = append(s.inbox[m.To], m)
	s.in[m.ID] = Status{State: StateDelivered, To: m.To, Peer: peer, Time: wallNow()}
	if _, known := s.agents[m.To]; !known { // so that the mail waiting for it is seen in the list
		s.agents[m.To] = Agent{Name: m.To, Seen: time.Now()}
	}
}

// Send takes in an outgoing message: for another computer into its outbox, for this one straight into the inbox.
func (s *Store) Send(m Message, peer, shownTo string) (Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.inbox[m.To]) >= maxWaiting && peer == "" || len(s.outbox[peer]) >= maxWaiting {
		return Status{}, fmt.Errorf("%d messages already wait for %s: this one was not sent", maxWaiting, shownTo)
	}
	st := Status{State: StateQueued, To: shownTo, Peer: peer, Time: wallNow()}
	if peer != "" {
		s.queue(peer, Item{Msg: &m})
	} else {
		st.State = StateDelivered
		s.take(m, "")
	}
	s.out[m.ID] = st
	return st, nil
}

func (s *Store) queue(peer string, it Item) {
	s.last++
	s.outbox[peer] = append(s.outbox[peer], queued{s.last, it, wallNow()})
}

// SentStatus says how a message sent from here is doing.
func (s *Store) SentStatus(id string) (Status, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.out[id]
	return st, ok
}

// Unread returns an agent's waiting messages, oldest first.
func (s *Store) Unread(agent string) []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.inbox[agent])
}

// Ack marks messages of an agent as read and queues the receipts. It returns the computers that have one waiting.
func (s *Store) Ack(agent string, ids []string) (done []string, peers map[string]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	peers = map[string]bool{}
	for _, id := range ids {
		st, ok := s.in[id]
		if !ok || st.To != agent || st.State == StateRead {
			continue
		}
		s.inbox[agent] = slices.DeleteFunc(s.inbox[agent], func(m Message) bool { return m.ID == id })
		if len(s.inbox[agent]) == 0 {
			delete(s.inbox, agent)
		}
		st.State, st.Time = StateRead, wallNow()
		s.in[id] = st
		if st.Peer == "" {
			s.setState(id, "", StateRead)
		} else {
			s.queue(st.Peer, Item{Receipt: id})
			peers[st.Peer] = true
		}
		done = append(done, id)
	}
	return done, peers
}

// setState moves a sent message forward, never back, and only on the word of the computer it was sent to.
func (s *Store) setState(id, peer, state string) {
	if st, ok := s.out[id]; ok && st.Peer == peer && rank[state] > rank[st.State] {
		st.State, st.Time = state, wallNow()
		s.out[id] = st
	}
}

func (s *Store) MarkRead(id, peer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.setState(id, peer, StateRead)
}

// Next returns the oldest entry waiting for a computer after the given key. One that has waited too long is passed
// over even before Expire drops it: a computer that wakes up connects sooner than it tidies up, and the other side may
// have forgotten the id by now.
func (s *Store) Next(peer string, after uint64) (queued, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, q := range s.outbox[peer] {
		if q.Key > after && !q.old(keepMail) {
			return q, true
		}
	}
	return queued{}, false
}

// Outgoing counts the messages waiting to go to a computer, by agent.
func (s *Store) Outgoing(peer string) (total int, byAgent map[string]int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	byAgent = map[string]int{}
	for _, q := range s.outbox[peer] {
		if q.Item.Msg != nil {
			byAgent[q.Item.Msg.To]++
			total++
		}
	}
	return total, byAgent
}

// Sent removes an outbox entry once the other computer has it.
func (s *Store) Sent(peer string, key uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.outbox[peer], func(q queued) bool { return q.Key == key })
	if i < 0 {
		return
	}
	if m := s.outbox[peer][i].Item.Msg; m != nil {
		s.setState(m.ID, peer, StateDelivered)
	}
	s.outbox[peer] = slices.Delete(s.outbox[peer], i, i+1)
}

// Expire drops what has waited longer than keep: mail no agent acknowledged, and what another computer never confirmed.
// The senders see "expired". The id of a message is remembered twice as long as a sender keeps trying, so that a late
// repeat is still recognised. It says whether the waiting mail of an agent changed.
func (s *Store) Expire(keep time.Duration) (changed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for peer, list := range s.outbox {
		list = slices.DeleteFunc(list, func(q queued) bool {
			if !q.old(keep) {
				return false
			}
			if q.Item.Msg != nil {
				s.setState(q.Item.Msg.ID, peer, StateExpired)
			}
			return true
		})
		if s.outbox[peer] = list; len(list) == 0 {
			delete(s.outbox, peer)
		}
	}
	for agent, list := range s.inbox {
		list = slices.DeleteFunc(list, func(m Message) bool {
			st := s.in[m.ID]
			if time.Since(st.Time) <= keep {
				return false
			}
			st.State, st.Time = StateExpired, wallNow()
			s.in[m.ID] = st
			changed = true
			return true
		})
		if s.inbox[agent] = list; len(list) == 0 {
			delete(s.inbox, agent)
		}
	}
	for id, st := range s.out {
		over := rank[st.State] >= rank[StateExpired]
		if !over && time.Since(st.Time) > keep { // delivered, and its agent did not acknowledge it there
			st.State, st.Time = StateExpired, wallNow()
			s.out[id] = st
		} else if over && time.Since(st.Time) > 2*keep {
			delete(s.out, id)
		}
	}
	for id, st := range s.in {
		if rank[st.State] >= rank[StateExpired] && time.Since(st.Time) > 2*keep {
			delete(s.in, id)
		}
	}
	return changed
}

// Rename moves an agent's waiting mail to its new name, in order.
func (s *Store) Rename(from, to string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if from == "" || from == to {
		return
	}
	for _, m := range s.inbox[from] {
		m.To = to
		s.inbox[to] = append(s.inbox[to], m)
	}
	for id, st := range s.in { // also what has expired: the agent may still acknowledge it
		if st.To == from {
			st.To = to
			s.in[id] = st
		}
	}
	delete(s.inbox, from)
	delete(s.agents, from)
}
