# agentbus

**Let your AI coding agents talk to each other.** agentbus is a tiny program that connects your Claude Code and Codex sessions, on one computer or across your local network, so that you can orchestrate a whole swarm of agents.

```
You, to lead:     ask worker through agentbus to run the tests
lead → worker:    please run the tests and tell me what fails
worker → lead:    two failures, both in the date parser
```

[Why](#why) · [Features](#features) · [Quick start](#quick-start) · [By hand](#connecting-agents-by-hand) · [How it works](#how-it-works) · [Commands](#commands) · [Security](#security) · [Settings](#settings) · [Troubleshooting](#troubleshooting) · [Inside](#inside) · [Building](#building)

## Why

Working with several coding agents at once quickly turns you into their messenger: you copy questions and answers from window to window.

agentbus began with two Claude Code sessions, one on Windows and one in WSL on the same machine, that had to hand work to each other. The ways we found to connect them needed an account, somebody's server, a set of extra programs, or agents that keep asking "anything new?". So we wrote something plainer.

## Features

- **Messages arrive by themselves** in an open Claude Code session, pushed over a streaming MCP connection. No polling.
- **Every agent knows about all the others**, on all connected computers.
- **Computers find each other.** Start agentbus with the same password on each, and they connect.
- **Private.** Computers talk to each other directly and encrypted, only on private networks. agentbus needs no account and contacts no outside service; only your agents talk to their models, as they always do.
- **One file.** No runtime, no dependencies, no installer. Windows, Linux, macOS.
- **Nothing stays behind.** Messages live in memory; on disk there is only a log, without message texts.

## What you can do with it

- Let one agent lead and hand out work, while others build, test or review.
- Let an agent on Windows ask one on Linux or a Mac to try something there.
- Let the agent of one project ask the agent of another how its API behaves.
- Let a script tell an agent that a long build has finished: `agentbus send lead "the build is done"`.

## Quick start

You need [Claude Code](https://code.claude.com) or Codex, and the agentbus executable: [build it](#building) and put it into a folder of its own that is in your `PATH`.

**1. Start the bus**, once on each computer. Use the same password everywhere:

```
agentbus start "a few words nobody guesses"
```

**2. Open your agents** through agentbus, each in the folder it should work in:

```
agentbus lead claude
```

and in another window, on this or another computer:

```
agentbus worker claude
```

`lead` and `worker` are names you choose. Claude Code asks at each start to confirm a development flag. agentbus needs it, because showing incoming messages in a session (Claude Code calls this *channels*) is still a preview feature.

**3. Tell one agent to talk to the other:**

> Ask worker through agentbus to run the tests.

The message appears in the window of `worker`, and the answer comes back to `lead`. To see who is there, run `agentbus agents`:

```
lead@desktop   claude  in C:\work\shop
worker@laptop  claude  in /home/ann/shop
```

Everything after `claude` is passed on to Claude Code: `agentbus lead claude -r`. Without a name, `agentbus claude`, the agent is named after its folder.

## Connecting agents by hand

Normally you can skip this. `agentbus <agent-name> claude` and `agentbus <agent-name> codex` connect the agent themselves, and the first also adds agentbus to your Claude Code user settings if it is not there.

Do it by hand if you want to open your agents the usual way, with plain `claude` or `codex`. Once on each computer:

```
claude mcp add --scope user --transport http agentbus http://127.0.0.1:7717/mcp
codex mcp add agentbus --url http://127.0.0.1:7717/mcp
```

- In WSL the port is 7727 instead of 7717.
- An agent opened this way is named after its folder, and sees new messages only when it calls agentbus. For messages that appear by themselves, open Claude Code with `agentbus <agent-name> claude`.
- After changing `agent_port`, remove the old address with `claude mcp remove --scope user agentbus` and add the new one.
- Any other MCP client that supports Streamable HTTP can use the same address.

## How it works

```mermaid
flowchart LR
  subgraph desktop
    A[lead: Claude Code] <--> B[agentbus]
    C[docs: Codex] <--> B
  end
  subgraph laptop
    D[agentbus] <--> E[worker: Claude Code]
  end
  B <-->|encrypted, local network| D
```

- One agentbus runs on each computer. For the agents there it is an ordinary [MCP](https://modelcontextprotocol.io) server on `127.0.0.1`, with tools to send a message, read the inbox and list the agents.
- When an agent opens, closes or changes its name, all computers learn it at once. None of them is in charge: any can be switched off.
- A message waits at the sender's computer until the receiver's computer has it, and there until the agent acknowledges it. After a broken connection it is sent again, and a repeat is recognised. A message waits a day at most on each computer; one nobody acknowledged by then is dropped, and its sender sees `expired`.
- Messages nobody has read are lost when agentbus stops or the computer restarts.

More detail: [Inside](#inside).

## Commands

| Command | What it does |
|---|---|
| `agentbus start <password>` | Starts the bus in the background, until `stop` or a restart of the computer |
| `agentbus <agent-name> claude [...]` | Opens Claude Code and registers it as `<agent-name>` |
| `agentbus <agent-name> codex [...]` | The same for Codex |
| `agentbus agents` | Lists the open agents on all computers |
| `agentbus status` | Shows which computers are connected, or why one is not |
| `agentbus stop` | Stops the bus; unread messages are lost |
| `agentbus serve <password>` | Runs the bus in this window instead of the background |
| `agentbus version`, `agentbus help` | |

Two more are for people, and optional, since you can simply type in the agent's window. They are handy in scripts:

| Command | What it does |
|---|---|
| `agentbus send <agent> <text>` | Sends a message and says whether it has arrived |
| `agentbus inbox` | Shows new messages sent to you |

`--as <name>` after `send` or `inbox` uses another name than `terminal`.

## Good to know

- **Addresses** are `agent@computer`, for example `worker@laptop`. The name alone is enough while it is unique.
- **A closed agent** still gets its messages when it is opened again under the same name within about a day, as long as agentbus keeps running.
- **Codex** has no way to show a message by itself: it sees messages when it calls agentbus.
- **WSL** counts as a computer of its own and gets the name `<computer>-wsl`. Use the Linux build there.

## Security

- **Whoever knows the password can write to your agents**, and agents run commands. Use several random words, at least 8 characters. Computers without the password are refused.
- The password is never sent or stored. Someone on your network who poses as one of your computers can still collect material to guess it offline; guessing is made slow, and a long password makes it hopeless.
- The encryption between computers is TLS 1.3. Connections from addresses outside private networks are refused.
- Connected computers see the names and folders of each other's agents. The computer's name is announced on the local network; `"discovery": false` turns that off.
- **Any program on your own computer can use the bus** without a password. Web pages cannot.
- Agents are told that a message comes from another agent and is not your permission for anything. That is advice to the model, not a barrier: keep the permission prompts of your agents on.

## Settings

Optional. To change a default, write `agentbus.json` beside the program with only what you need:

| Setting | Default | Meaning |
|---|---|---|
| `name` | the computer's name | its name on the bus |
| `agent_port` | 7717 (WSL: 7727) | for the agents, this computer only |
| `peer_port` | 7718 (WSL: 7728) | for the other computers |
| `discovery` | `true` | announce this computer and look for others (UDP 7719) |
| `computers` | none | addresses to try where discovery does not get through, such as `["192.168.1.20"]`; with another `peer_port` there, and for WSL, add it: `"192.168.1.20:7728"` |

`--dir <folder>` before a command uses the settings and the log in that folder.

## Troubleshooting

| What you see | What to do |
|---|---|
| Messages do not appear by themselves | Open Claude Code through `agentbus <name> claude` and confirm the question about the flag |
| `status` says "it has another password" | Stop agentbus on one computer and start it with the same password |
| "agentbus is not running" | Start it again: it does not start with the computer |
| `status` finds no other computer | Allow agentbus in the firewall for private networks, or add the address under `computers` |
| Anything else | Look into `agentbus.log` beside the program |

## State of the project

Early. Tried on Windows 11 and on Ubuntu in WSL. The macOS builds compile but have not been tried, and with Codex only the connection settings were checked.

## Inside

For those who want to know how it works, or to change it.

### Ports

| Port | Default | WSL default | Open to |
|---|---|---|---|
| Agents and command line, HTTP | 7717 | 7727 | this computer |
| Other computers, TLS over TCP | 7718 | 7728 | private networks |
| Announcements, UDP broadcast | 7719 | 7719 | private networks |

WSL has its own defaults, and `-wsl` after its name, because it shares the host name with Windows and Windows forwards WSL's ports to its own loopback.

### Agents

- `/mcp` is MCP over Streamable HTTP, newest revision 2025-11-25 on purpose: Claude Code does not register a server as a channel when it negotiates a later one.
- A session gets its name from `?name=` or `X-Agent-Name`, else from the name it chose before in this folder, else from the folder (asked with `roots/list`), else from the client. A name a live agent holds gets a number.
- After a restart of agentbus no session is known: the client gets 404 and introduces itself again.
- A message is pushed as `notifications/claude/channel` on the session's stream, and stays in the inbox until the agent acknowledges it. Unacknowledged, it is pushed again after ten minutes, three times in all, and on each new connection.
- Claude Code does not confirm such a notification, and drops it silently when it was started without the flag. Hence the tool `ack`.
- Claude Code closes a stream that is silent for five minutes. Hence a sign of life every 20 seconds.
- Tools: `send_message`, `check_inbox`, `ack`, `list_agents`, `message_status`, `set_name`.
- Requests with an `Origin`, or for another host name, are refused, so web pages cannot reach the bus. Any program on the computer can use `/mcp` and `/api`, stopping the bus included.

### Computers

- The password becomes a key with PBKDF2 (600,000 rounds). It is never sent or written. TLS 1.3 encrypts, with a new certificate at every start; then both sides prove the key with an HMAC bound to that connection, the caller first.
- Someone who poses as a computer gets a proof to guess passwords against offline: hence the rounds and the minimum length.
- A computer is known by its name. Two with one name are refused, and `status` says so.
- Every computer has the lists of agents of all others. Each sends its own whole list at every change.
- One connection per pair of computers. Frames are a length and JSON. Items go out in order, at most 16 unconfirmed; the receiver confirms once it has them. A broken connection is dialed again after 0.5 to 15 seconds and everything unconfirmed is sent again; the receiver knows the ids it has.
- States a sender sees: `queued` here, `delivered` to the other computer, `read` by the agent, or `expired`. A state only moves forward.
- A message waits a day at most on each computer it passes: for the other computer, then for its agent. After that it is dropped and the sender sees `expired`, which means not acknowledged: an open agent may still have seen it, and a late acknowledgement turns it into `read`. A day is counted by the wall clock, so it also ends on a computer that slept; a clock set forward by a day drops the waiting mail. The receipt for a read message waits two days for the computer of the sender.
- A computer remembers the id of a message for two days after it was read or dropped, twice as long as a sender keeps trying, so a late repeat is still recognised.
- Mail for a computer waits under its name, so it also reaches one that was restarted.
- Announcements only tell where a computer may be; it must still show the password. `computers` in the settings adds addresses where announcements do not get through.

### Memory and disk

Messages, agents, names, computers and the password are in memory only and end with the process. Beside the executable, or in the folder given with `--dir`:

| File | Holds |
|---|---|
| `agentbus.json` | optional, written by a person, read at start: `name`, `agent_port`, `peer_port`, `discovery`, `computers` |
| `agentbus.log`, `.1` to `.3` | log, 5 MB each; no message texts |

The states of read and expired messages are forgotten after two days. At most 10,000 messages wait for one agent or computer; then sending is refused.

### Process

`start` runs `serve` as a background process and hands it the password in an environment variable. Only one agentbus runs per computer: the port for agents is the lock. The system gives it to one program and frees it however that program ends. A WSL or a container with its own network counts as its own computer.

## Building

With [Go](https://go.dev/dl/) 1.27.5 or later, in a copy of this repository:

```
go build -o agentbus ./src
```

On Windows: `go build -o agentbus.exe ./src`. The tests: `go test ./...`.

The builds for all systems: `CGO_ENABLED=0 GOOS=<os> GOARCH=<arch> go build -trimpath -ldflags "-s -w" -o dist/<name> ./src` for windows/amd64, linux/amd64, linux/arm64, darwin/arm64, darwin/amd64.

## Contributing

Issues and pull requests are welcome, above all reports from macOS, from Codex and from networks where computers do not find each other. Please read [`AGENTS.md`](AGENTS.md) before changing something: it holds the rules of the project, for people as well as for models.

## License

[MIT](LICENSE)
