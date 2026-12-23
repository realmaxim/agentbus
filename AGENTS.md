# AGENTS.md

For anyone, model or person, who changes this repository. What the program does, how to use it and how it works inside: [`README.md`](README.md); its section "Inside" is worth reading before the first change.

agentbus is one executable per computer. It is an MCP server for the agents on that computer, and it connects to the same program on other computers of the local network.

## Rules that hold

- **Never lose or double a message while agentbus runs.** It stays in memory until the agent acknowledges it, for a day at most on each computer it passes, and a repeat is recognised by its id. A change here needs a test that breaks the connection in the middle.
- **Nothing leaves the private network**: no outside server, no account, no telemetry, no update check.
- **One executable**: no cgo, no runtime, no helper process. A new Go module needs a very good reason.
- **On disk only the log**, never a message text and never the password.
- **Simple to use.** Few commands, short help, and errors that say what to do next.

## Code

- Go, all in `src/`, one package, formatted by `gofmt`. Standard library first.
- Comments say why, not what.
- `Bus.mu` guards the shared state. Never write to the network while holding it: hand the frame to the link's queue.
- In a link only the pump writes and only the reader reads, so two computers cannot block each other.
- What differs between systems goes into `system_windows.go` and `system_other.go`.

## Tests

- `go vet ./... && go test ./...` must pass, and it must build for Windows, Linux and macOS.
- Tests run real buses in one process and listen on 127.0.0.1 only; otherwise Windows asks about its firewall at every run. Set `AGENTBUS_LOOPBACK=1` when trying the program itself for the same reason.
- `start` and `stop` are tested with a real background process: the test binary doubles as the program.
- The whole suite stays under a minute.

## Documents

- Code, help and documents are in plain English.
- In documents a paragraph or list item is one line, without line breaks inside: editors wrap it.
- A change of behaviour updates `README.md`, its section "Inside" included, and the help text in `src/main.go` together.
- Never commit builds, settings or logs, nor personal names, computer names, addresses or paths.
