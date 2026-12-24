# tmuxpilot

**Run, watch and command many AI coding agents (Claude Code, Codex, Gemini CLI, Antigravity, Grok, Cursor Agent, OpenCode) across many repos, from one place, using tmux.**

A lightweight multi-agent manager: one ~3 MB Go binary, no dependencies besides `tmux` and `git`.
It includes an **MCP server**, so Claude Code (or any MCP client) can start other agents, give them
tasks, wait for them and read their output, all by itself. You watch everything live and step in at any time.

![The tmuxpilot UI: agents and their status on the left, the selected agent live on the right](docs/screenshot.png)

*Every agent on the left, sub-agents under the one that started them; the selected agent live on the right. (Demo repos and sample agent output.)*

- One tmux session per agent, on a private tmux server (`tmux -L tmuxpilot`)
- Live board of every agent and its status: `working`, `waiting` (needs a human), `idle`, `exited`
- Optional **git worktree + branch per task** (`tp/<name>`). Nothing is ever merged for you: you review
- **RAM guard**: refuses to start an agent when free memory is low
- **NestMind memory** built in (automatic, only for repos that use it)
- Tool names match agent-manager's MCP tools, so skills written for it work as they are

## Install

```sh
git clone https://github.com/dipnangle/tmux-pilot.git && cd tmux-pilot && go build -o tmuxpilot . && sudo mv tmuxpilot /usr/local/bin/
# or: go install github.com/dipnangle/tmux-pilot@latest   (this names the binary tmux-pilot: rename it to tmuxpilot)
```

Needs Linux or macOS, `tmux` and `git`.

## Use it from the terminal

```sh
tmuxpilot new -tool claude -dir ~/repo/shop -name fix-cart -worktree -prompt "Fix the cart total rounding bug"   # opens the UI on it (-bg to skip)
tmuxpilot new -tool codex  -dir ~/repo/api  -name add-tests -bg -prompt "Add tests for the orders endpoint"
tmuxpilot                       # the UI: agents, finished tasks, CPU/RAM left; live agent right
tmuxpilot watch                 # plain live board of all agents in all repos
tmuxpilot attach fix-cart       # jump in and talk to it yourself (leave with Ctrl-b d)
tmuxpilot send add-tests "Also cover the empty-cart case"
tmuxpilot wait fix-cart && tmuxpilot read fix-cart
tmuxpilot kill fix-cart -rm-worktree   # branch tp/fix-cart stays for your review
tmuxpilot tools                 # which agent CLIs are installed
```

## Let Claude command the other agents (MCP)

```sh
claude mcp add -s user tmuxpilot -- tmuxpilot mcp
```

Then just ask Claude, for example: *"Use agy to implement the plan in dev/todo/login.md in ~/repo/shop on a worktree,
then have codex test it, and loop until it passes."* Claude gets these tools:

| Tool | What it does |
|---|---|
| `create_session` | start an agent in a repo with a first prompt (`tool`, `directory`, `prompt`, `name`, `worktree`, `group`) |
| `send_session` | type a message into an agent and press Enter |
| `wait_for_session` | wait until the agent is idle, waiting for a human, or exited |
| `read_session` | read the agent's screen |
| `list_sessions` | every session with its status |
| `kill_session` / `archive_session` | stop a session (worktree branch kept) |
| `create_terminal` / `send_terminal` / `read_terminal` | plain shell, e.g. for running tests |

`waiting` means the agent shows a dialog only a human should answer (for example a folder trust or
permission prompt). Run `tmuxpilot attach <name>` and answer it.

## Agent CLIs

Built in: `claude`, `codex`, `gemini`, `agy`, `grok`, `cursor-agent`, `opencode`, `shell`.
Add or override any in `~/.tmuxpilot/tools.json`:

```json
{
  "aider": { "command": "aider", "prompt_flag": "--message", "working": "Thinking", "waiting": "\\(Y\\)es/\\(N\\)o" }
}
```

`working` and `waiting` are regexes matched against the visible screen. Anything else counts as `idle`.

## Settings

| Env var | Default | |
|---|---|---|
| `TMUXPILOT_MIN_FREE_MB` | `2048` | RAM guard: minimum free memory to start a session |
| `TMUXPILOT_HOME` | `~/.tmuxpilot` | state (`sessions.json`), prompts, `tools.json` |

## NestMind memory

If the repo has `nestmind.md` at its root and one `memory/<project>/` folder, tmuxpilot will:

- tell each new agent to read only `digest.md` and its own `handoff.md` (small context, less RAM and tokens)
- append `CLAIM` and `RELEASE` lines to `memory/<project>/sync/events.log` when sessions start and stop

Repos without NestMind are left untouched.

## License

MIT
