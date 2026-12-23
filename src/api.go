package main

import (
	"bytes"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
)

// request is one command from the command line to the running daemon.
type request struct {
	Cmd  string   `json:"cmd"`
	Args []string `json:"args,omitempty"`
	As   string   `json:"as,omitempty"`
}

func (b *Bus) serveAPI(w http.ResponseWriter, r *http.Request) {
	var q request
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*maxText)).Decode(&q) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	out, err := b.command(q)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	fmt.Fprintln(w, strings.TrimRight(out, "\n"))
}

func (b *Bus) command(q request) (string, error) {
	arg := func(i int) string {
		if i < len(q.Args) {
			return q.Args[i]
		}
		return ""
	}
	as := cleanName(q.As)
	if as == "" {
		as = "terminal"
	}
	var out strings.Builder
	switch q.Cmd {
	case "status":
		fmt.Fprintf(&out, "Version:          %s\nThis computer:    %s\nAgents address:   http://%s/mcp\nComputers port:   %d\n",
			appVersion, b.cfg.Name, b.httpLn.Addr(), b.peerPort())
		out.WriteString(b.computers())
	case "same-password":
		key, err := passwordKey(arg(0))
		return fmt.Sprint(hmac.Equal(key, b.key)), err
	case "stop":
		b.log.Print("stopping: asked by a command")
		b.askedOnce.Do(func() { time.AfterFunc(200*time.Millisecond, func() { close(b.asked) }) }) // after the answer
		return "stopping", nil
	case "agents":
		list, width := b.openAgents(), 0
		for _, a := range list {
			width = max(width, len([]rune(a.Name+"@"+a.Machine)))
		}
		for _, a := range list {
			out.WriteString(agentLine(a, width))
			if !a.Online && a.Client != "person" {
				out.WriteString("  (closed)")
			}
			if a.Waiting > 0 {
				fmt.Fprintf(&out, "  unread messages: %d", a.Waiting)
			}
			out.WriteString("\n")
		}
		if out.Len() == 0 {
			out.WriteString("No agents are open. To open one: agentbus <agent-name> claude\n")
		}
	case "welcome": // an agent is about to be opened: its name (may be empty), program and folder
		return b.welcomeText(arg(0), arg(1), cleanName(arg(2)))
	case "send":
		if len(q.Args) < 2 {
			return "", errors.New("usage: agentbus send <agent@computer> <text>")
		}
		// The sender exists from now on, so that others can answer.
		a, known := b.store.Agent(as)
		if !known || a.Client == "person" {
			b.store.PutAgent(Agent{Name: as, Client: "person"})
			b.broadcastAgents()
		}
		m, st, err := b.send(as, arg(0), strings.Join(q.Args[1:], " "), "")
		if err != nil {
			return "", err
		}
		return b.sendResult(m.ID, st), nil
	case "inbox":
		var in inboxAnswer
		for _, m := range b.store.Unread(as) {
			fmt.Fprintf(&out, "%s  from %s\n%s\n\n", m.Time.Local().Format("2006-01-02 15:04:05"), m.From, printable(m.Text))
			in.IDs = append(in.IDs, m.ID)
		}
		if a, _ := b.store.Agent(as); a.Client != "person" {
			in.IDs = nil // an agent's mail may be looked at, but it stays unread for the agent
		}
		if in.Text = out.String(); in.Text == "" {
			in.Text = "no new messages\n"
		}
		raw, err := json.Marshal(in)
		return string(raw), err
	case "shown": // the messages of "inbox" are on the person's screen
		b.ack(as, q.Args)
		b.broadcastAgents() // how much waits has changed
		return "", nil
	default:
		return "", fmt.Errorf("unknown command %q", q.Cmd)
	}
	return out.String(), nil
}

// inboxAnswer is what "inbox" shows, and the messages to mark as read once it is shown.
type inboxAnswer struct {
	Text string   `json:"text"`
	IDs  []string `json:"ids,omitempty"`
}

// showInbox prints the messages and only then marks them as read: a window closed too early loses none.
func showInbox(dir, as string, w io.Writer) error {
	raw, err := ask(dir, request{Cmd: "inbox", As: as})
	if err != nil {
		return err
	}
	var in inboxAnswer
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return err
	}
	if _, err := io.WriteString(w, in.Text); err != nil || len(in.IDs) == 0 {
		return err
	}
	_, err = ask(dir, request{Cmd: "shown", Args: in.IDs, As: as})
	return err
}

// computers lists the other computers: connected, away, or met on the network but not let in.
func (b *Bus) computers() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var lines []string
	for name := range b.peers {
		state := "connected"
		if b.links[name] == nil {
			state = "not connected"
		}
		if n, _ := b.store.Outgoing(name); n > 0 {
			state += fmt.Sprintf(", messages waiting to be sent: %d", n)
		}
		lines = append(lines, fmt.Sprintf("Other computer:   %s, %s\n", name, state))
	}
	for id, n := range b.nearby {
		d := b.dials[n.addr]
		_, met := b.peers[n.Name]
		if d != nil && d.clash && d.id == id {
			met = false // a second computer of that name: it is refused, and the person must learn why
		}
		if met {
			continue
		}
		state := "found, not connected yet"
		if d != nil && d.said != "" {
			state = "not connected: " + d.said
		}
		lines = append(lines, fmt.Sprintf("Other computer:   %s, %s\n", n.Name, state))
	}
	for _, addr := range b.cfg.Computers {
		if d := b.dials[addr]; d != nil && d.said != "" {
			lines = append(lines, fmt.Sprintf("Other computer:   %s, not connected: %s\n", addr, d.said))
		}
	}
	if len(lines) == 0 {
		return "Other computers:  none. Start agentbus there with the same password\n"
	}
	sort.Strings(lines)
	return strings.Join(lines, "")
}

// sendResult says whether a message has arrived, after giving a connected computer a moment to confirm it.
func (b *Bus) sendResult(id string, st Status) string {
	for end := time.Now().Add(2 * time.Second); st.State == StateQueued && time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		b.mu.Lock()
		connected := b.links[st.Peer] != nil
		b.mu.Unlock()
		st, _ = b.store.SentStatus(id)
		if !connected {
			break
		}
	}
	if st.State == StateQueued {
		return fmt.Sprintf("saved for %s: its computer has not confirmed it yet, and gets it as soon as it is connected\n", st.To)
	}
	for _, a := range b.allAgents() {
		if a.Name+"@"+a.Machine == st.To && !a.Online && a.Client != "person" {
			return fmt.Sprintf("delivered to %s, which is closed now: it gets the message when it is opened again\n", st.To)
		}
	}
	return fmt.Sprintf("delivered to %s\n", st.To)
}

func agentLine(a Agent, width int) string {
	where := a.Path
	if where == "" {
		where = a.Folder
	}
	if where != "" {
		where = "in " + where
	}
	return strings.TrimRight(printable(fmt.Sprintf("%-*s  %-6s  %s", width, a.Name+"@"+a.Machine, a.Client, where)), " ")
}

// printable drops control characters: text from others must not steer this terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// welcomeText tells an agent that is about to connect its address, and who is online on all computers.
func (b *Bus) welcomeText(name, client, folder string) (string, error) {
	b.mu.Lock()
	if name != "" {
		for _, s := range b.sessions {
			if s.rec.Name == name && s.stream != nil {
				b.mu.Unlock()
				return "", fmt.Errorf("%s@%s is already open in another window: choose another name", name, b.cfg.Name)
			}
		}
	} else {
		name = b.expectedName(client, folder, nil)
	}
	b.mu.Unlock()
	me := name + "@" + b.cfg.Name
	var online []Agent
	width := 0
	for _, a := range b.allAgents() {
		if a.Online && a.Name+"@"+a.Machine != me {
			online = append(online, a)
			width = max(width, len([]rune(a.Name+"@"+a.Machine)))
		}
	}
	var out strings.Builder
	fmt.Fprintf(&out, "connecting as %s\n", me)
	if len(online) == 0 {
		out.WriteString("nobody else is online now\n")
		return out.String(), nil
	}
	out.WriteString("online now:\n")
	for _, a := range online {
		fmt.Fprintf(&out, "  %s\n", agentLine(a, width))
	}
	return out.String(), nil
}

var errNotRunning = errors.New("agentbus is not running. To start it: agentbus start <password>")

// ask sends a command to the running bus. The folder says which settings hold.
func ask(dir string, q request) (string, error) {
	cfg, err := loadConfig(dir)
	if err != nil {
		return "", err
	}
	raw, _ := json.Marshal(q)
	r, _ := http.NewRequest("POST", fmt.Sprintf("http://127.0.0.1:%d/api", cfg.AgentPort), bytes.NewReader(raw))
	res, err := (&http.Client{Timeout: 40 * time.Second, Transport: &http.Transport{Proxy: nil}}).Do(r)
	if err != nil {
		if refused(err) {
			return "", errNotRunning
		}
		return "", fmt.Errorf("agentbus does not answer: %w", err)
	}
	defer res.Body.Close()
	var body bytes.Buffer
	body.ReadFrom(res.Body)
	if res.StatusCode != http.StatusOK {
		return "", errors.New(strings.TrimSpace(body.String()))
	}
	return body.String(), nil
}
