package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

// Config is agentbus.json, next to the executable. The file is optional: a person writes it to change a default.
type Config struct {
	Name      string `json:"name"`       // this machine's name on the bus
	AgentPort int    `json:"agent_port"` // agents and the command line, loopback only
	PeerPort  int    `json:"peer_port"`  // other machines
	Discovery bool   `json:"discovery"`  // announce this machine on the local network

	Computers []string `json:"computers,omitempty"` // addresses to try where announcements do not get through

	loopback bool // tests: stay on 127.0.0.1
}

func isWSL() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	v, _ := os.ReadFile("/proc/version")
	return strings.Contains(strings.ToLower(string(v)), "microsoft")
}

func defaultConfig() Config {
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(host, ".")
	name := cleanName(host)
	if name == "" {
		name = "computer"
	}
	c := Config{Name: name, AgentPort: 7717, PeerPort: 7718, Discovery: true}
	if isWSL() {
		// WSL shares the host name with Windows, and forwards its listening ports to Windows' own loopback,
		// so the same name or ports would collide with an agentbus on Windows.
		c.Name, c.AgentPort, c.PeerPort = name+"-wsl", 7727, 7728
	}
	return c
}

// loadConfig reads the settings. Without the file, or for what it leaves out, the defaults hold.
func loadConfig(dir string) (Config, error) {
	path := filepath.Join(dir, "agentbus.json")
	c := defaultConfig()
	c.loopback = os.Getenv("AGENTBUS_LOOPBACK") != ""
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields() // a misspelled setting must not pass unnoticed
	if err := dec.Decode(&c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.Name != cleanName(c.Name) || c.Name == "" {
		return c, fmt.Errorf("%s: name %q: use letters, digits, '-', '_' and '.'", path, c.Name)
	}
	for i, a := range c.Computers {
		if _, _, err := net.SplitHostPort(a); err != nil {
			c.Computers[i] = net.JoinHostPort(a, "7718")
		}
	}
	return c, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// cleanName turns any text into a name usable in an address: lower case letters, digits, '-', '_', '.'.
func cleanName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case unicode.IsLetter(r), unicode.IsDigit(r), r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	out := []rune(strings.Trim(b.String(), "-."))
	if len(out) > 48 {
		out = out[:48]
	}
	return string(out)
}
