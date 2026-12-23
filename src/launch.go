package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// programs are the agents that can be opened through agentbus, and what each needs on its command line to be on the bus.
var programs = map[string]func(address string, args []string) []string{
	"claude": func(address string, args []string) []string {
		config, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"agentbus": map[string]any{"type": "http", "url": address}}})
		// Ours go last: these options take every word that follows them, a prompt included.
		return beforeDashes(args, "--mcp-config", string(config), "--dangerously-load-development-channels", "server:agentbus")
	},
	"codex": func(address string, args []string) []string {
		return append([]string{"-c", fmt.Sprintf("mcp_servers.agentbus.url=%q", address)}, args...)
	},
}

// beforeDashes adds options at the end, but before a "--", after which nothing is an option.
func beforeDashes(args []string, more ...string) []string {
	i := slices.Index(args, "--")
	if i < 0 {
		i = len(args)
	}
	return slices.Concat(args[:i], more, args[i:])
}

// parseLaunch reads "[name] program [arguments for the program]".
func parseLaunch(words []string) (name, program string, args []string, ok bool, err error) {
	for i := range min(2, len(words)) {
		if programs[words[i]] == nil {
			continue
		}
		if i == 1 {
			if name = cleanName(words[0]); name == "" || name != words[0] {
				return "", "", nil, true, fmt.Errorf("%q can't be a name: use small letters, digits, '-', '_' and '.'", words[0])
			}
		}
		return name, words[i], words[i+1:], true, nil
	}
	return "", "", nil, false, nil
}

// addToClaude puts agentbus into the person's Claude Code settings, so that every Claude is on the bus however it is
// opened.
func addToClaude(exe, address string) error {
	has, err := claudeKnows()
	if err != nil {
		return err
	}
	if !has {
		out, err := exec.Command(exe, "mcp", "add", "--scope", "user", "--transport", "http", "agentbus", address).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		}
		fmt.Println("added agentbus to the settings of Claude Code (to undo: claude mcp remove --scope user agentbus)")
	}
	return nil
}

// claudeKnows looks into Claude Code's settings, and only looks: Claude Code itself changes them.
func claudeKnows() (bool, error) {
	home := os.Getenv("CLAUDE_CONFIG_DIR")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return false, err
		}
	}
	raw, err := os.ReadFile(filepath.Join(home, ".claude.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var c struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return false, err
	}
	return c.Servers["agentbus"] != nil, nil
}

// launch opens an agent in this window and folder, connected to the bus.
func launch(dir, name, program string, args []string) error {
	exe, err := exec.LookPath(program)
	if err != nil {
		return fmt.Errorf("%s is not installed on this computer, or not in the PATH", program)
	}
	cfg, err := loadConfig(dir)
	if err != nil {
		return err
	}
	folder, _ := os.Getwd()
	out, err := ask(dir, request{Cmd: "welcome", Args: []string{name, program, filepath.Base(folder)}})
	if err != nil {
		return err
	}
	fmt.Print(out)
	address := fmt.Sprintf("http://127.0.0.1:%d/mcp", cfg.AgentPort)
	if program == "claude" {
		if err := addToClaude(exe, address); err != nil {
			fmt.Println("agentbus could not be added to the settings of Claude Code, but this window will be connected:", err)
		}
	}
	if name != "" {
		address += "?name=" + url.QueryEscape(name)
	}
	return become(exe, programs[program](address, args))
}
