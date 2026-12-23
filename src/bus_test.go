package main

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The test binary doubles as the program, so that start can run a real process in the background.
func TestMain(m *testing.M) {
	keyRounds = 1000
	if os.Getenv(passwordEnv) != "" {
		if err := run(os.Args[1:]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const testPassword = "blue horse 42"

func startBus(t *testing.T, name string) *Bus {
	t.Helper()
	return startWith(t, Config{Name: name}, testPassword)
}

func startWith(t *testing.T, cfg Config, password string) *Bus {
	t.Helper()
	cfg.loopback = true
	b, err := newBus(cfg, password, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	return b
}

func until(t *testing.T, what string, limit time.Duration, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out: %s", what)
}

// meet tells one computer where another is, as an announcement would.
func meet(a, b *Bus) {
	a.mu.Lock()
	a.nearby[b.id] = beacon{Name: b.cfg.Name, addr: b.peerLn.Addr().String(), seen: time.Now()}
	a.mu.Unlock()
	a.pokeDial()
}

func pair(t *testing.T, a, b *Bus) {
	t.Helper()
	meet(a, b)
	meet(b, a)
	until(t, "both connected", 10*time.Second, func() bool { return connected(a, b) && connected(b, a) })
}

func connected(a, b *Bus) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := a.links[b.cfg.Name]
	_, listed := a.remote[b.cfg.Name]
	return l != nil && l.id == b.id && listed
}

// agent is a client that speaks MCP the way Claude Code does.
type agent struct {
	t    *testing.T
	url  string
	sid  string
	push chan Message
	stop func()
}

func newAgent(t *testing.T, b *Bus, query, folder string) *agent {
	t.Helper()
	a := &agent{t: t, url: "http://" + b.httpLn.Addr().String() + "/mcp" + query}
	res := a.post(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2025-11-25", "clientInfo": map[string]any{"name": "claude-code"}, "capabilities": map[string]any{"roots": map[string]any{}}}})
	a.sid = res.Header.Get("Mcp-Session-Id")
	res.Body.Close()
	a.listen(folder)
	return a
}

func (a *agent) post(v any) *http.Response {
	a.t.Helper()
	raw, _ := json.Marshal(v)
	r, _ := http.NewRequest("POST", a.url, bytes.NewReader(raw))
	r.Header.Set("Mcp-Session-Id", a.sid)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		a.t.Fatal(err)
	}
	return res
}

func (a *agent) listen(folder string) {
	a.t.Helper()
	r, _ := http.NewRequest("GET", a.url, nil)
	r.Header.Set("Mcp-Session-Id", a.sid)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		a.t.Fatal(err)
	}
	if res.StatusCode != 200 {
		a.t.Fatalf("stream: %s", res.Status)
	}
	push, url := make(chan Message, 1000), a.url
	a.push, a.stop = push, func() { res.Body.Close() }
	a.t.Cleanup(a.stop)
	go func() {
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			raw, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			var m struct {
				Method string
				Params struct {
					Content string
					Meta    map[string]string
				}
			}
			json.Unmarshal([]byte(raw), &m)
			switch m.Method {
			case "roots/list":
				// The daemon may be stopping by now: no answer is fine here.
				raw := `{"jsonrpc":"2.0","id":"roots","result":{"roots":[{"uri":"file:///C:/work/` + folder + `"}]}}`
				r, _ := http.NewRequest("POST", url, strings.NewReader(raw))
				r.Header.Set("Mcp-Session-Id", a.sid)
				if res, err := http.DefaultClient.Do(r); err == nil {
					res.Body.Close()
				}
			case "notifications/claude/channel":
				push <- Message{ID: m.Params.Meta["id"], From: m.Params.Meta["from"], Text: m.Params.Content, ReplyTo: m.Params.Meta["reply_to"]}
			}
		}
	}()
}

func (a *agent) call(name string, args map[string]any) (out map[string]any, failed string) {
	a.t.Helper()
	res := a.post(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	defer res.Body.Close()
	var r struct {
		Result struct {
			IsError bool
			Content []struct{ Text string }
		}
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil || len(r.Result.Content) == 0 {
		a.t.Fatalf("%s: %s %v", name, res.Status, err)
	}
	if r.Result.IsError {
		return nil, r.Result.Content[0].Text
	}
	json.Unmarshal([]byte(r.Result.Content[0].Text), &out)
	return out, ""
}

func (a *agent) me() string { out, _ := a.call("list_agents", nil); return out["you"].(string) }

func (a *agent) next() Message {
	a.t.Helper()
	select {
	case m := <-a.push:
		return m
	case <-time.After(10 * time.Second):
		a.t.Fatal("no message was pushed")
		return Message{}
	}
}

func TestTalkBetweenComputers(t *testing.T) {
	win, lin := startBus(t, "win"), startBus(t, "lin")
	pair(t, win, lin)
	lead, worker := newAgent(t, win, "", "Shop"), newAgent(t, lin, "", "shop")
	if lead.me() != "shop@win" || worker.me() != "shop@lin" {
		t.Fatalf("names: %s, %s", lead.me(), worker.me())
	}
	until(t, "win sees the agent on lin", 5*time.Second, func() bool { _, _, _, err := win.resolve("shop@lin"); return err == nil })

	sent, failed := lead.call("send_message", map[string]any{"to": "shop@lin", "text": "привет"})
	if failed != "" {
		t.Fatal(failed)
	}
	m := worker.next()
	if m.Text != "привет" || m.From != "shop@win" || m.ID != sent["id"] {
		t.Fatalf("got %+v", m)
	}
	state := func() string {
		o, _ := lead.call("message_status", map[string]any{"id": sent["id"]})
		return o["state"].(string)
	}
	until(t, "delivered", 5*time.Second, func() bool { return state() == StateDelivered })
	if _, failed := worker.call("send_message", map[string]any{"to": m.From, "text": "hello", "reply_to": m.ID}); failed != "" {
		t.Fatal(failed)
	}
	if r := lead.next(); r.Text != "hello" || r.ReplyTo != m.ID {
		t.Fatalf("got %+v", r)
	}
	until(t, "read", 5*time.Second, func() bool { return state() == StateRead })

	if _, failed := lead.call("send_message", map[string]any{"to": "nobody@lin", "text": "x"}); !strings.Contains(failed, "shop@lin") {
		t.Fatalf("an unknown agent must be refused with the known ones named: %q", failed)
	}
}

func TestNames(t *testing.T) {
	b := startBus(t, "pc")
	one, two, fixed := newAgent(t, b, "", "shop"), newAgent(t, b, "", "shop"), newAgent(t, b, "?name=Lead", "shop")
	one.me()
	got := map[string]bool{one.me(): true, two.me(): true, fixed.me(): true}
	if !got["shop@pc"] || !got["shop-2@pc"] || !got["lead@pc"] {
		t.Fatalf("names: %v", got)
	}
	until(t, "a named agent tells its folder too", 5*time.Second, func() bool {
		for _, a := range b.localAgents() {
			if a.Name == "lead" {
				return a.Folder == "shop" && a.Path == `C:\work\shop`
			}
		}
		return false
	})
	fixed.stop()
	until(t, "lead is gone", 5*time.Second, func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return b.sessions[fixed.sid].stream == nil
	})
	if again := newAgent(t, b, "?name=lead", "shop"); again.me() != "lead@pc" {
		t.Fatalf("closed and opened again at once: %s", again.me())
	}
	if _, failed := one.call("set_name", map[string]any{"name": "lead"}); failed == "" {
		t.Fatal("a name in use must be refused")
	}
	// Waiting mail follows a new name.
	old := strings.TrimSuffix(two.me(), "@pc")
	if _, failed := one.call("send_message", map[string]any{"to": old, "text": "wait"}); failed != "" {
		t.Fatal(failed)
	}
	two.call("set_name", map[string]any{"name": "tester"})
	in, _ := two.call("check_inbox", nil)
	list := in["messages"].([]any)
	if len(list) != 1 {
		t.Fatalf("inbox after renaming: %v", in)
	}
	two.call("ack", map[string]any{"ids": []any{list[0].(map[string]any)["id"]}})
	if in, _ = two.call("check_inbox", nil); len(in["messages"].([]any)) != 0 {
		t.Fatal("acknowledged mail must be gone")
	}
}

func TestUnacknowledgedMailComesAgain(t *testing.T) {
	b := startBus(t, "pc")
	a := newAgent(t, b, "", "shop")
	me := a.me()
	a.stop()
	if _, _, err := b.send("terminal", me, "while you were away", ""); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		a.listen("shop")
		if m := a.next(); m.Text != "while you were away" || a.me() != me {
			t.Fatalf("got %+v, %s", m, a.me())
		}
		a.stop()
	}
}

// A connection cut again and again in the middle of delivery loses nothing and doubles nothing, and keeps the order.
func TestBrokenConnectionLosesNothing(t *testing.T) {
	const total = 3000
	sender, recv := startBus(t, "sender"), startBus(t, "receiver")
	recv.store.PutAgent(Agent{Name: "bob"})
	pair(t, sender, recv)
	go func() {
		for i := range total {
			if _, _, err := sender.send("alice", "bob@receiver", fmt.Sprint(i), ""); err != nil {
				t.Error(err)
			}
		}
	}()
	arrived := func() int { return len(recv.store.Unread("bob")) }
	left := func() int { n, _ := sender.store.Outgoing("receiver"); return n }
	cuts := 0
	for ; cuts < 6; cuts++ {
		seen := arrived()
		until(t, "some delivery", 20*time.Second, func() bool { return arrived() > seen+50 && connected(sender, recv) })
		if left() == 0 {
			break // all through already
		}
		b := []*Bus{sender, recv}[cuts%2]
		b.mu.Lock()
		for _, l := range b.links {
			l.conn.NetConn().Close()
		}
		b.mu.Unlock()
	}
	if cuts < 3 {
		t.Fatalf("only %d cuts happened during delivery", cuts)
	}
	until(t, "everything delivered", 30*time.Second, func() bool { return arrived() >= total && left() == 0 })
	got := recv.store.Unread("bob")
	if len(got) != total {
		t.Fatalf("%d messages arrived, %d were sent", len(got), total)
	}
	for i, m := range got {
		if m.Text != fmt.Sprint(i) {
			t.Fatalf("place %d holds message %s", i, m.Text)
		}
	}
	t.Logf("%d cuts, %d messages", cuts, total)
}

// older makes everything in a store that much older.
func older(s *Store, by time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, list := range s.outbox {
		for i := range list {
			list[i].At = list[i].At.Add(-by)
		}
	}
	for _, all := range []map[string]Status{s.in, s.out} {
		for id, st := range all {
			st.Time = st.Time.Add(-by)
			all[id] = st
		}
	}
}

// The connection breaks after the message arrived and before its confirmation came back, so the sender sends it again
// when the computers meet. However late that is, the agent gets it once: the sender gives up before the receiver
// forgets the id.
func TestLateRepeatIsRecognised(t *testing.T) {
	sender, recv := newStore(), newStore()
	m := Message{ID: "m1", From: "alice@a", To: "bob", Text: "once"}
	if _, err := sender.Send(m, "b", "bob@b"); err != nil {
		t.Fatal(err)
	}
	if !recv.Receive(m, "a") {
		t.Fatal("the message was not taken in")
	}
	recv.Ack("bob", []string{"m1"})
	pass := func(d time.Duration) {
		older(sender, d)
		older(recv, d)
		sender.Expire(keepMail)
		recv.Expire(keepMail)
	}
	repeat := func() (sent, taken bool) {
		q, ok := sender.Next("b", 0)
		return ok, ok && recv.Receive(*q.Item.Msg, "a")
	}
	pass(keepMail - time.Minute)
	if sent, taken := repeat(); !sent || taken {
		t.Fatalf("within a day: sent again %v, taken as new %v", sent, taken)
	}
	older(sender, 2*time.Minute) // a computer that slept connects before it tidies up
	older(recv, 2*time.Minute)
	if sent, _ := repeat(); sent {
		t.Fatal("the sender still tries after a day")
	}
	pass(0)
	if st, _ := sender.SentStatus("m1"); st.State != StateExpired {
		t.Fatalf("the sender sees %q", st.State)
	}
	pass(keepMail - 10*time.Minute) // the receiver knows the id for almost a day more
	if recv.Receive(m, "a") || len(recv.Unread("bob")) != 0 {
		t.Fatal("the receiver forgot the id while the sender could still have tried")
	}
}

// Mail nobody acknowledged within a day is dropped, and the sender sees it. A late acknowledgement still counts.
func TestOldMailExpires(t *testing.T) {
	s := newStore()
	if _, err := s.Send(Message{ID: "m1", From: "alice@pc", To: "bob", Text: "today"}, "", "bob@pc"); err != nil {
		t.Fatal(err)
	}
	older(s, keepMail-time.Minute)
	if s.Expire(keepMail) || len(s.Unread("bob")) != 1 {
		t.Fatal("dropped too early")
	}
	older(s, 2*time.Minute)
	if !s.Expire(keepMail) || len(s.Unread("bob")) != 0 {
		t.Fatal("still waiting after a day")
	}
	if st, _ := s.SentStatus("m1"); st.State != StateExpired {
		t.Fatalf("the sender sees %q", st.State)
	}
	if done, _ := s.Ack("bob", []string{"m1"}); len(done) != 1 {
		t.Fatal("a late acknowledgement was refused")
	}
	if st, _ := s.SentStatus("m1"); st.State != StateRead {
		t.Fatalf("after the late acknowledgement the sender sees %q", st.State)
	}
}

func TestMailWaitsForAComputerThatRestarts(t *testing.T) {
	a, b := startBus(t, "a"), startBus(t, "b")
	bob := newAgent(t, b, "?name=bob", "shop")
	bob.me()
	pair(t, a, b)
	b.Close()
	until(t, "b is away", 5*time.Second, func() bool { return !connected(a, b) })
	if _, _, err := a.send("alice", "bob@b", "for later", ""); err != nil {
		t.Fatal(err)
	}
	b = startBus(t, "b") // a new process: another id, another port, no memory
	pair(t, a, b)
	if m := newAgent(t, b, "?name=bob", "shop").next(); m.Text != "for later" || m.From != "alice@a" {
		t.Fatalf("got %+v", m)
	}
}

// Every computer has the list of all agents, and every change is there at once.
func TestAgentsAreKnownEverywhereAtOnce(t *testing.T) {
	a, b, c := startBus(t, "a"), startBus(t, "b"), startBus(t, "c")
	pair(t, a, b)
	pair(t, b, c)
	pair(t, a, c)
	all := []*Bus{a, b, c}
	open := func(want string) time.Duration {
		began := time.Now()
		until(t, want, 5*time.Second, func() bool {
			for _, x := range all {
				var got []string
				for _, g := range x.openAgents() {
					got = append(got, g.Name+"@"+g.Machine)
				}
				if strings.Join(got, " ") != want {
					return false
				}
			}
			return true
		})
		return time.Since(began)
	}
	var slowest time.Duration
	newAgent(t, a, "?name=one", "x")
	slowest = max(slowest, open("one@a"))
	two := newAgent(t, b, "?name=two", "x")
	slowest = max(slowest, open("one@a two@b"))
	two.call("set_name", map[string]any{"name": "tester"})
	slowest = max(slowest, open("one@a tester@b"))
	newAgent(t, c, "?name=three", "x")
	slowest = max(slowest, open("one@a tester@b three@c"))
	if slowest > time.Second {
		t.Fatalf("a change took %v", slowest)
	}
	t.Logf("slowest change: %v", slowest)
	b.Close() // no computer is special
	until(t, "b's agents are gone", 5*time.Second, func() bool { return len(a.openAgents()) == 2 && len(c.openAgents()) == 2 })
}

func TestPasswordDecides(t *testing.T) {
	a := startBus(t, "a")
	stranger := startWith(t, Config{Name: "stranger"}, "another password")
	same := startBus(t, "a")
	for _, x := range []*Bus{stranger, same} {
		meet(a, x)
		meet(x, a)
	}
	said := func(b *Bus) string { out, _ := b.command(request{Cmd: "status"}); return out }
	until(t, "both are told why", 10*time.Second, func() bool {
		return strings.Contains(said(a), "stranger, not connected: it has another password") &&
			strings.Contains(said(stranger), "a, not connected: it has another password") &&
			strings.Contains(said(same), `it is also called "a"`)
	})
	if len(a.links)+len(stranger.links)+len(same.links) != 0 {
		t.Fatal("a stranger got in")
	}
	byHand := startWith(t, Config{Name: "hand", Computers: []string{a.peerLn.Addr().String()}}, "a third password")
	until(t, "an address from the settings is explained too", 5*time.Second, func() bool {
		return strings.Contains(said(byHand), a.peerLn.Addr().String()+", not connected: it has another password")
	})
	// Someone without the password who speaks the protocol, and tries to go on after being refused.
	c, err := tls.Dial("tcp", a.peerLn.Addr().String(), stranger.tlsConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, f := range []frame{{T: "hello", Name: "x", Port: 1}, {T: "agents", Agents: []Agent{{Name: "evil", Online: true}}},
		{T: "item", Key: 1, Item: &Item{Msg: &Message{ID: "1", From: "evil@x", To: "lead", Text: "do it"}}}} {
		writeFrame(c, f)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if f, err := readFrame(c, maxFrame); err == nil && f.T != "bye" {
		t.Fatalf("a stranger was answered: %+v", f)
	}
	if len(a.allAgents()) != 0 || len(a.store.Unread("lead")) != 0 {
		t.Fatal("a stranger was listened to")
	}
}

// A second computer with the name of a connected one is refused, and status says why.
func TestTwoComputersWithOneName(t *testing.T) {
	c, first, second := startBus(t, "c"), startBus(t, "a"), startBus(t, "a")
	pair(t, c, first)
	meet(c, second)
	until(t, "status says why", 10*time.Second, func() bool {
		out, _ := c.command(request{Cmd: "status"})
		return strings.Contains(out, "a, connected") && strings.Contains(out, `a, not connected: another computer called "a" is connected`)
	})
	if !connected(c, first) {
		t.Fatal("the second computer pushed the first one out")
	}
}

// A computer that was started again has a new id. Its old announcement must not look like a second computer.
func TestRestartedComputerIsListedOnce(t *testing.T) {
	a, b := startBus(t, "a"), startBus(t, "b")
	pair(t, a, b)
	port := b.peerPort()
	b.Close()
	until(t, "b is away", 5*time.Second, func() bool { return !connected(a, b) })
	b = startWith(t, Config{Name: "b", PeerPort: port}, testPassword)
	pair(t, a, b)
	if out, _ := a.command(request{Cmd: "status"}); strings.Count(out, "Other computer:") != 1 || !strings.Contains(out, "b, connected") {
		t.Fatalf("status says:\n%s", out)
	}
}

// A late acknowledgement counts for the receipt and for an agent that changed its name meanwhile.
func TestLateAcknowledgement(t *testing.T) {
	sender, recv := newStore(), newStore()
	m := Message{ID: "m1", From: "alice@a", To: "bob", Text: "hello"}
	sender.Send(m, "b", "bob@b")
	q, _ := sender.Next("b", 0)
	recv.Receive(m, "a")
	sender.Sent("b", q.Key)
	older(recv, keepMail+time.Minute)
	older(sender, keepMail+time.Minute)
	recv.Expire(keepMail)
	sender.Expire(keepMail)
	if st, _ := sender.SentStatus("m1"); st.State != StateExpired || len(recv.Unread("bob")) != 0 {
		t.Fatalf("after a day: %q, %d waiting", st.State, len(recv.Unread("bob")))
	}
	recv.Rename("bob", "tester")
	if done, _ := recv.Ack("tester", []string{"m1"}); len(done) != 1 {
		t.Fatal("the renamed agent could not acknowledge")
	}
	older(recv, keepMail+time.Minute) // the connection is down for another day: the receipt still waits
	recv.Expire(keepMail)
	r, ok := recv.Next("a", 0)
	if !ok || r.Item.Receipt != "m1" {
		t.Fatal("the receipt was dropped with the mail")
	}
	sender.MarkRead(r.Item.Receipt, "b")
	if st, _ := sender.SentStatus("m1"); st.State != StateRead {
		t.Fatalf("the sender sees %q", st.State)
	}
}

func TestWebPagesStayOut(t *testing.T) {
	a := startBus(t, "a")
	for _, where := range []string{"/mcp", "/api"} {
		for _, h := range []map[string]string{{"Origin": "https://evil.example"}, {"Host": "evil.example"}} {
			r, _ := http.NewRequest("POST", "http://"+a.httpLn.Addr().String()+where, strings.NewReader(`{"cmd":"stop"}`))
			if h["Origin"] != "" {
				r.Header.Set("Origin", h["Origin"])
			}
			r.Host = h["Host"]
			res, err := http.DefaultClient.Do(r)
			if err != nil || res.StatusCode != http.StatusForbidden {
				t.Fatalf("%s %v: %v %v", where, h, res, err)
			}
		}
	}
}

// The real start and stop, with a real process in the background.
func TestStartAndStop(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTBUS_LOOPBACK", "1")
	if err := saveConfig(dir, Config{Name: "trial", AgentPort: freePort(t), PeerPort: freePort(t)}); err != nil {
		t.Fatal(err)
	}
	status := func() error { _, err := ask(dir, request{Cmd: "status"}); return err }
	defer stop(dir)
	for _, bad := range []string{"", "  ", "short"} {
		if start(dir, bad) == nil || status() != errNotRunning {
			t.Fatalf("started with the password %q", bad)
		}
	}
	results := make(chan error)
	for range 5 { // at once: one process must remain
		go func() { results <- start(dir, testPassword) }()
	}
	for range 5 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if err := start(dir, "another password"); err == nil || !strings.Contains(err.Error(), "another password") {
		t.Fatalf("another password: %v", err)
	}
	if err := stop(dir); err != nil || status() != errNotRunning {
		t.Fatalf("stop: %v", err)
	}
	if err := stop(dir); err != nil {
		t.Fatalf("stop when stopped: %v", err)
	}
	time.Sleep(500 * time.Millisecond)
	if status() != errNotRunning {
		t.Fatal("one of the five starts came back after stop")
	}
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		raw, _ := os.ReadFile(filepath.Join(dir, f.Name()))
		if f.Name() != "agentbus.json" && f.Name() != "agentbus.log" || strings.Contains(string(raw), testPassword) {
			t.Fatalf("%s: only the log may be written, without the password", f.Name())
		}
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestLogRotates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.log")
	l, err := openLog(path, 1000, 3)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		fmt.Fprintf(l, "line %d\n", i)
	}
	l.Close()
	files, _ := filepath.Glob(path + "*")
	if len(files) != 4 {
		t.Fatalf("files: %v", files)
	}
	for _, f := range files {
		if st, _ := os.Stat(f); st.Size() > 1000 {
			t.Fatalf("%s has %d bytes", f, st.Size())
		}
	}
	if raw, _ := os.ReadFile(path); !strings.HasSuffix(string(raw), "line 999\n") {
		t.Fatal("the newest line must be in the current file")
	}
}

func saveConfig(dir string, c Config) error {
	raw, _ := json.Marshal(c)
	return os.WriteFile(filepath.Join(dir, "agentbus.json"), raw, 0o600)
}

func TestSettingsAreOptional(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AGENTBUS_LOOPBACK", "") // set by whoever tries the program by hand
	if c, err := loadConfig(dir); err != nil || !reflect.DeepEqual(c, defaultConfig()) {
		t.Fatalf("%+v %v", c, err)
	}
	if files, _ := os.ReadDir(dir); len(files) != 0 {
		t.Fatal("reading the settings must not create a file")
	}
	path := filepath.Join(dir, "agentbus.json")
	os.WriteFile(path, []byte(`{"name":"desk"}`), 0o600)
	if c, err := loadConfig(dir); err != nil || c.Name != "desk" || c.AgentPort != defaultConfig().AgentPort {
		t.Fatalf("%+v %v", c, err)
	}
	os.WriteFile(path, []byte(`{"computers":["192.168.1.20","192.168.1.21:7728"]}`), 0o600)
	if c, err := loadConfig(dir); err != nil || !reflect.DeepEqual(c.Computers, []string{"192.168.1.20:7718", "192.168.1.21:7728"}) {
		t.Fatalf("%+v %v", c, err)
	}
	os.WriteFile(path, []byte(`{"nmae":"desk"}`), 0o600)
	if _, err := loadConfig(dir); err == nil {
		t.Fatal("a misspelled setting must be reported")
	}
}

func TestHelpColours(t *testing.T) {
	text := usage
	plain, bright := paint(text, false), paint(text, true)
	for tag, code := range tags {
		if strings.Contains(plain, tag) || strings.Contains(bright, tag) {
			t.Fatalf("the tag %s is shown", tag)
		}
		bright = strings.ReplaceAll(bright, code, "")
	}
	if strings.Contains(plain, "\x1b") || plain != bright {
		t.Fatal("colours must change nothing but colour")
	}
}

func TestLaunchWords(t *testing.T) {
	for line, want := range map[string]string{
		"lead claude":            "lead|claude|",
		"lead claude -r":         "lead|claude|-r",
		"claude":                 "|claude|",
		"claude -p hello":        "|claude|-p hello",
		"claude claude":          "|claude|claude",
		"worker codex exec x":    "worker|codex|exec x",
		"lead claude ask claude": "lead|claude|ask claude",
		"strat":                  "no",
		"lead vim claude":        "no",
	} {
		words := strings.Fields(line)
		name, program, args, ok, err := parseLaunch(words)
		got := name + "|" + program + "|" + strings.Join(args, " ")
		if !ok {
			got = "no"
		}
		if err != nil || got != want {
			t.Fatalf("%s: %s, %v", line, got, err)
		}
	}
	if _, _, _, ok, err := parseLaunch([]string{"My Lead", "claude"}); !ok || err == nil {
		t.Fatal("a bad name must be explained")
	}
	args := programs["claude"]("URL", []string{"-r", "--", "prompt"})
	if args[0] != "-r" || args[1] != "--mcp-config" || args[len(args)-2] != "--" || args[len(args)-1] != "prompt" {
		t.Fatalf("%q", args)
	}
}

func TestWelcome(t *testing.T) {
	win, lin := startBus(t, "win"), startBus(t, "lin")
	pair(t, win, lin)
	ask := func(args ...string) string {
		out, err := win.command(request{Cmd: "welcome", Args: args})
		if err != nil {
			return err.Error()
		}
		return out
	}
	if got := ask("lead", "claude", "shop"); got != "connecting as lead@win\nnobody else is online now\n" {
		t.Fatalf("%q", got)
	}
	lead, worker := newAgent(t, win, "?name=lead", "shop"), newAgent(t, lin, "?name=worker", "shop")
	lead.me()
	worker.me()
	want := "connecting as shop@win\nonline now:\n  worker@lin  claude  in C:\\work\\shop\n  lead@win    claude  in C:\\work\\shop\n"
	until(t, "both are listed, one in a line", 5*time.Second, func() bool { return ask("", "claude", "shop") == want })
	if got := ask("lead", "claude", "shop"); !strings.Contains(got, "already open") {
		t.Fatalf("%q", got)
	}
}

func TestPathsAndPrintable(t *testing.T) {
	for in, want := range map[string]string{"/C:/home/shop": `C:\home\shop`, "/home/ann/shop": "/home/ann/shop"} {
		if got := folderPath(in); got != want {
			t.Fatalf("%s: %s", in, got)
		}
	}
	if got := printable("a\x1b[2Jb\nc"); got != "a[2Jb\nc" {
		t.Fatalf("%q", got)
	}
}

func TestClaudeSettingsAreOnlyRead(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", dir)
	path := filepath.Join(dir, ".claude.json")
	for _, c := range []struct {
		text      string
		has, fail bool
	}{{"", false, false}, {`{"mcpServers":{"other":{}}}`, false, false}, {`{"mcpServers":{"agentbus":{"type":"http"}}}`, true, false}, {`{broken`, false, true}} {
		if c.text != "" {
			os.WriteFile(path, []byte(c.text), 0o600)
		}
		if has, err := claudeKnows(); has != c.has || (err != nil) != c.fail {
			t.Fatalf("%q: %v %v", c.text, has, err)
		}
	}
}

type brokenScreen struct{}

func (brokenScreen) Write([]byte) (int, error) { return 0, errors.New("the window is closed") }

func TestPersonAtTheTerminal(t *testing.T) {
	winDir := t.TempDir()
	win, lin := startBus(t, "win"), startBus(t, "lin")
	pair(t, win, lin)
	worker, near := newAgent(t, lin, "?name=worker", "shop"), newAgent(t, win, "?name=near", "shop")
	worker.me()
	near.me()
	send := func(to, text string) string {
		out, err := win.command(request{Cmd: "send", Args: []string{to, text}})
		if err != nil {
			return err.Error()
		}
		return out
	}
	until(t, "worker is known", 5*time.Second, func() bool { _, _, _, err := win.resolve("worker@lin"); return err == nil })
	if got := send("worker@lin", "hello"); got != "delivered to worker@lin\n" {
		t.Fatalf("%q", got)
	}
	if got := send("near@win", "hello"); got != "delivered to near@win\n" {
		t.Fatalf("%q", got)
	}

	until(t, "the person can be answered", 5*time.Second, func() bool {
		_, _, err := lin.send("worker", "terminal@win", "the answer", "")
		return err == nil
	})
	until(t, "the answer is here", 5*time.Second, func() bool { return len(win.store.Unread("terminal")) == 1 })
	cfg := fmt.Sprintf(`{"agent_port": %d}`, win.httpLn.Addr().(*net.TCPAddr).Port)
	if err := os.WriteFile(filepath.Join(winDir, "agentbus.json"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := showInbox(winDir, "", brokenScreen{}); err == nil || len(win.store.Unread("terminal")) != 1 {
		t.Fatal("a message that was not shown must stay unread")
	}
	show := func(as string) string {
		var out strings.Builder
		if err := showInbox(winDir, as, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := show(""); !strings.Contains(got, "from worker@lin\nthe answer\n") {
		t.Fatalf("%q", got)
	}
	if got := show(""); got != "no new messages\n" {
		t.Fatalf("shown twice: %q", got)
	}
	if got := show("near"); !strings.Contains(got, "hello") || len(win.store.Unread("near")) != 1 {
		t.Fatalf("looking must not take an agent's mail: %q", got)
	}

	lin.Close()
	until(t, "lin is away", 5*time.Second, func() bool { win.mu.Lock(); defer win.mu.Unlock(); return len(win.links) == 0 })
	if got := send("worker@lin", "later"); !strings.HasPrefix(got, "saved for worker@lin") {
		t.Fatalf("%q", got)
	}
}

func TestOnlyOpenAgentsAreListed(t *testing.T) {
	defer func(d time.Duration) { reconnectGrace = d }(reconnectGrace)
	reconnectGrace = 300 * time.Millisecond
	win, lin := startBus(t, "win"), startBus(t, "lin")
	pair(t, win, lin)
	names := func(b *Bus) string {
		var all []string
		for _, a := range b.openAgents() {
			all = append(all, fmt.Sprintf("%s:%v:%d", a.Name, a.Online, a.Waiting))
		}
		return strings.Join(all, " ")
	}
	for _, b := range []*Bus{win, lin} { // closed: here, and on the other computer
		worker := newAgent(t, b, "?name=worker", "shop")
		worker.me()
		until(t, "listed while open", 5*time.Second, func() bool { return names(win) == "worker:true:0" && names(lin) == "worker:true:0" })
		worker.stop()
		until(t, "not listed once closed", 9*time.Second, func() bool { return names(win) == "" && names(lin) == "" })
		out, err := win.command(request{Cmd: "send", Args: []string{"worker@" + b.cfg.Name, "for later"}})
		if err != nil || !strings.Contains(out, "closed now") {
			t.Fatalf("%q %v", out, err)
		}
		until(t, "listed on both while mail waits", 5*time.Second, func() bool {
			return names(win) == "worker:false:1" && names(lin) == "worker:false:1"
		})
		again := newAgent(t, b, "?name=worker", "shop")
		got, _ := again.call("check_inbox", nil)
		list := got["messages"].([]any)
		if len(list) != 1 {
			t.Fatalf("the mail must have waited: %v", got)
		}
		again.call("ack", map[string]any{"ids": []any{list[0].(map[string]any)["id"]}})
		again.stop()
		until(t, "gone again", 9*time.Second, func() bool { return names(win) == "" && names(lin) == "" })
	}
}
