package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	passwordEnv = "AGENTBUS_PASSWORD" // how start hands the password on: other programs can read a command line
	minPassword = 8
)

func checkPassword(password string) error {
	if strings.TrimSpace(password) == "" {
		return errors.New("a password is needed: agentbus start <password>\nComputers started with the same password connect to each other.")
	}
	if len([]rune(password)) < minPassword {
		return fmt.Errorf("the password is too short: use at least %d characters, better a few words", minPassword)
	}
	return nil
}

// serve runs the bus in this process until it is told to stop.
func serve(dir, password string) error {
	if err := checkPassword(password); err != nil {
		return err
	}
	file, err := openLog(filepath.Join(dir, "agentbus.log"), 5<<20, 3)
	if err != nil {
		return err
	}
	defer file.Close()
	lg := log.New(io.MultiWriter(file, os.Stderr), "", log.Ldate|log.Ltime|log.Lmicroseconds)
	cfg, err := loadConfig(dir)
	if err != nil {
		lg.Printf("can't start: %v", err)
		return err
	}
	b, err := newBus(cfg, password, lg)
	if err != nil {
		lg.Printf("can't start: %v", err)
		return err
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	select {
	case <-signals:
	case <-b.asked:
	}
	b.Close()
	return nil
}

// start runs the bus in the background, until stop or a restart of the computer.
func start(dir, password string) error {
	if err := checkPassword(password); err != nil {
		return err
	}
	first := "agentbus is already running."
	if _, err := ask(dir, request{Cmd: "status"}); errors.Is(err, errNotRunning) {
		first = "agentbus is running."
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		c := exec.Command(exe, "--dir", dir, "serve")
		c.Dir, c.SysProcAttr, c.Env = dir, detached(), append(os.Environ(), passwordEnv+"="+password)
		if err := c.Start(); err != nil {
			return err
		}
		c.Process.Release()
		if err := answers(dir, true); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	same, err := ask(dir, request{Cmd: "same-password", Args: []string{password}})
	if err != nil {
		return err
	}
	if strings.TrimSpace(same) != "true" {
		return errors.New("agentbus is already running, with another password. To change it: agentbus stop, then start it again.")
	}
	fmt.Print(paint("{n}"+first+"{/}"+nextSteps, colorful()))
	return nil
}

const nextSteps = `

  {c}agentbus {/}{v}<agent-name>{/}{c} claude{/}   Open Claude Code as an agent
  {c}agentbus agents{/}                List the open agents on all computers
  {c}agentbus help{/}                  Show all commands

To connect another computer, start agentbus there with the same password.
`

func stop(dir string) error {
	_, err := ask(dir, request{Cmd: "stop"})
	if errors.Is(err, errNotRunning) {
		fmt.Println("agentbus is not running.")
		return nil
	}
	if err == nil {
		err = answers(dir, false)
	}
	if err == nil {
		fmt.Println("agentbus is stopped.")
	}
	return err
}

// answers waits until the bus answers, or no longer does.
func answers(dir string, want bool) error {
	for range 100 {
		time.Sleep(100 * time.Millisecond)
		_, err := ask(dir, request{Cmd: "status"})
		if want && err == nil || !want && errors.Is(err, errNotRunning) {
			return nil
		}
	}
	if want {
		return fmt.Errorf("agentbus was started but does not answer. The reason should be in %s", filepath.Join(dir, "agentbus.log"))
	}
	return errors.New("agentbus was told to stop but still answers")
}
