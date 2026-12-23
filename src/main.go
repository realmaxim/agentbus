// agentbus is a postman for AI coding agents: one executable per computer.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var appVersion = "0.1.0"

const usage = `agentbus: your Claude Code and Codex sessions can message each other,
on one computer or across the local network.

{h}Usage:{/}
  {c}agentbus start {/}{v}<password>{/}
      Starts the bus in the background. Computers on the local network that were
      started with the same password connect to each other by themselves.
  {c}agentbus {/}{v}<agent-name>{/}{c} claude {/}{v}[claude-params]{/}
      Opens Claude Code and registers it on the bus as {v}<agent-name>{/}.
  {c}agentbus {/}{v}<agent-name>{/}{c} codex {/}{v}[codex-params]{/}
      The same for Codex.

{h}Example:{/}
  {c}agentbus start "blue horse 42"{/}  once on each computer, until it restarts
  {c}agentbus lead claude{/}            in one window
  {c}agentbus worker claude -r{/}       in another window
  Then tell lead: "ask worker through agentbus to run the tests"

{h}Commands:{/}
  {c}agents{/}                List the open agents on all computers
  {c}status{/}                Show whether the bus is running and which computers are connected
  {c}stop{/}                  Stop the bus; unread messages are lost

{h}Optional, for humans{/} (you can also just type in the agent's window){h}:{/}
  {c}send{/} {v}<agent>{/} {v}<text>{/}   Send a message to an agent
  {c}inbox{/}                 Show new messages sent to you

{d}Details: README.md{/}
`

func help() string { return paint(usage, colorful()) }

func main() {
	err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	if len(os.Args) == 1 && ownWindow() {
		fmt.Print("\nPress Enter to close this window.")
		fmt.Scanln()
	}
	if err != nil {
		os.Exit(1)
	}
}

// overview is what the program says when it is started without a command.
func overview(dir string) error {
	_, err := ask(dir, request{Cmd: "status"})
	if err == nil {
		fmt.Print(help() + "\nRunning now. Who is online: agentbus agents\n")
		return nil
	}
	if !errors.Is(err, errNotRunning) {
		return err
	}
	if !ownWindow() {
		fmt.Printf("%s\n%v\n", help(), err)
		return nil
	}
	fmt.Print("agentbus carries messages between AI agents. It is not running.\n" +
		"To start it, type a password, the same on all your computers: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return start(dir, strings.TrimSpace(line))
}

func run(args []string) error {
	top := flag.NewFlagSet("agentbus", flag.ContinueOnError)
	top.Usage = func() {}
	dir := top.String("dir", "", "")
	if err := top.Parse(args); err != nil {
		if err == flag.ErrHelp {
			fmt.Print(help())
			return nil
		}
		return err
	}
	if *dir == "" {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		*dir = filepath.Dir(exe)
	}
	abs, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	cmd, rest := top.Arg(0), []string{}
	if top.NArg() > 1 {
		rest = top.Args()[1:]
	}
	switch cmd {
	case "":
		return overview(abs)
	case "help":
		fmt.Print(help())
		return nil
	case "version":
		fmt.Println(appVersion)
		return nil
	case "start":
		return start(abs, strings.Join(rest, " "))
	case "serve":
		if password := strings.Join(rest, " "); password != "" {
			return serve(abs, password)
		}
		return serve(abs, os.Getenv(passwordEnv))
	case "stop":
		return stop(abs)
	case "status", "agents", "send", "inbox":
	default:
		name, program, args, ok, err := parseLaunch(top.Args())
		if err != nil {
			return err
		}
		if ok {
			return launch(abs, name, program, args)
		}
		return fmt.Errorf("unknown command %q. All commands: agentbus help", cmd)
	}
	sub := flag.NewFlagSet(cmd, flag.ContinueOnError)
	as := sub.String("as", "", "the name to act as")
	if err := sub.Parse(rest); err != nil {
		return err
	}
	if cmd == "inbox" {
		return showInbox(abs, *as, os.Stdout)
	}
	out, err := ask(abs, request{Cmd: cmd, Args: sub.Args(), As: *as})
	if err != nil {
		return err
	}
	if cmd == "status" {
		fmt.Print("agentbus is running.\n\n")
	}
	fmt.Print(out)
	return nil
}
