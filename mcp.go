package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// Minimal MCP server over stdio (newline-delimited JSON-RPC 2.0). Tool names match
// agent-manager's so existing skills (feature-pipeline) work unchanged.

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type args map[string]any

func (a args) str(k string) string   { s, _ := a[k].(string); return s }
func (a args) boolean(k string) bool { b, _ := a[k].(bool); return b }
func (a args) num(k string) int      { f, _ := a[k].(float64); return int(f) }

// sid accepts session_id, id or name, since callers use all three.
func (a args) sid() string {
	for _, k := range []string{"session_id", "id", "name"} {
		if v := a.str(k); v != "" {
			return v
		}
	}
	return ""
}

func (a args) text() string {
	for _, k := range []string{"text", "message", "prompt", "command"} {
		if v := a.str(k); v != "" {
			return v
		}
	}
	return ""
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

func schema(required []string, props map[string]string) map[string]any {
	p := map[string]any{}
	for k, t := range props {
		typ, desc := "string", t
		if len(t) > 2 && t[1] == ':' {
			switch t[0] {
			case 'b':
				typ = "boolean"
			case 'n':
				typ = "number"
			}
			desc = t[2:]
		}
		p[k] = map[string]any{"type": typ, "description": desc}
	}
	return map[string]any{"type": "object", "properties": p, "required": required}
}

var mcpTools = []toolDef{
	{"create_session", "Start an agent CLI (claude, codex, gemini, agy, grok, cursor-agent, opencode or one from tools.json) in its own tmux session, with an optional first prompt. worktree=true puts it on its own git branch tp/<name> in <repo>-worktrees/<name>; nothing is ever merged automatically. Refused when RAM is low.",
		schema([]string{"tool", "directory"}, map[string]string{"name": "session name (letters, digits, - _)", "tool": "agent CLI to run", "directory": "absolute path of the repo or folder", "prompt": "the task: first prompt for the agent", "worktree": "b:own git worktree and branch", "group": "label to group sessions, e.g. pipeline/repo-feature"})},
	{"send_session", "Type a message into an agent session and press Enter.", schema([]string{"session_id", "text"}, map[string]string{"session_id": "session name", "text": "message to send"})},
	{"read_session", "Read the last lines of an agent's screen.", schema([]string{"session_id"}, map[string]string{"session_id": "session name", "lines": "n:lines of scrollback, default 200"})},
	{"wait_for_session", "Block until the agent is idle, waiting for a human, or exited, or until the timeout. Returns the status. A timeout does not mean it is stuck: read_session to check.", schema([]string{"session_id"}, map[string]string{"session_id": "session name", "timeout_seconds": "n:default 1800"})},
	{"list_sessions", "List sessions with tool, directory, branch, group and status (working, idle, waiting, exited).", schema([]string{}, map[string]string{"group": "only this group and its subgroups"})},
	{"kill_session", "Stop a session. The worktree branch is always kept for human review.", schema([]string{"session_id"}, map[string]string{"session_id": "session name", "remove_worktree": "b:also remove the worktree folder (branch stays)"})},
	{"archive_session", "Same as kill_session (kept for skills written for agent-manager).", schema([]string{"session_id"}, map[string]string{"session_id": "session name"})},
	{"create_terminal", "Open a plain shell session in a directory, e.g. to run tests.", schema([]string{"directory"}, map[string]string{"name": "session name", "directory": "absolute path", "group": "group label"})},
	{"send_terminal", "Run a command line in a terminal session.", schema([]string{"session_id", "command"}, map[string]string{"session_id": "terminal name", "command": "command line"})},
	{"read_terminal", "Read a terminal session's screen.", schema([]string{"session_id"}, map[string]string{"session_id": "terminal name", "lines": "n:lines, default 200"})},
}

func callTool(name string, a args) (string, error) {
	j := func(v any) (string, error) { b, _ := json.MarshalIndent(v, "", "  "); return string(b), nil }
	switch name {
	case "create_session", "create_terminal":
		s, err := createSession(CreateOpts{Name: a.str("name"), Tool: a.str("tool"), Dir: a.str("directory"),
			Prompt: a.str("prompt"), Group: a.str("group"), Worktree: a.boolean("worktree"), Terminal: name == "create_terminal"})
		if err != nil {
			return "", err
		}
		return j(map[string]any{"session_id": s.ID, "directory": s.Dir, "branch": s.Branch,
			"watch": "tmux -L " + socket + " attach -t " + s.ID})
	case "send_session", "send_terminal":
		if err := sendSession(a.sid(), a.text()); err != nil {
			return "", err
		}
		return "sent", nil
	case "read_session", "read_terminal":
		return readSession(a.sid(), a.num("lines"))
	case "wait_for_session":
		t := a.num("timeout_seconds")
		if t <= 0 {
			t = 1800
		}
		st, err := waitSession(a.sid(), time.Duration(t)*time.Second)
		if err != nil {
			return "status: " + st + "\n" + err.Error(), nil
		}
		return "status: " + st, nil
	case "list_sessions":
		l, err := listSessions(a.str("group"))
		if err != nil {
			return "", err
		}
		return j(l)
	case "kill_session", "archive_session":
		if err := killSession(a.sid(), a.boolean("remove_worktree")); err != nil {
			return "", err
		}
		return "stopped", nil
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

func serveMCP() error {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 1<<20), 16<<20)
	out := json.NewEncoder(os.Stdout)
	var outMu sync.Mutex
	send := func(v any) { outMu.Lock(); out.Encode(v); outMu.Unlock() }
	reply := func(id json.RawMessage, result any) {
		send(map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
	}
	for in.Scan() {
		var r rpcReq
		if err := json.Unmarshal(in.Bytes(), &r); err != nil {
			send(map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error"}})
			continue
		}
		if r.ID == nil { // notification
			continue
		}
		switch r.Method {
		case "initialize":
			var p struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			json.Unmarshal(r.Params, &p)
			if p.ProtocolVersion == "" {
				p.ProtocolVersion = "2025-06-18"
			}
			reply(r.ID, map[string]any{"protocolVersion": p.ProtocolVersion,
				"capabilities": map[string]any{"tools": map[string]any{}},
				"serverInfo":   map[string]any{"name": "tmuxpilot", "version": version}})
		case "ping":
			reply(r.ID, map[string]any{})
		case "tools/list":
			reply(r.ID, map[string]any{"tools": mcpTools})
		case "tools/call":
			var p struct {
				Name      string `json:"name"`
				Arguments args   `json:"arguments"`
			}
			json.Unmarshal(r.Params, &p)
			// run each call on its own goroutine so a long wait_for_session does not block others
			go func(id json.RawMessage) {
				text, err := callTool(p.Name, p.Arguments)
				res := map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
				if err != nil {
					res = map[string]any{"isError": true, "content": []map[string]any{{"type": "text", "text": err.Error()}}}
				}
				reply(id, res)
			}(r.ID)
		default:
			send(map[string]any{"jsonrpc": "2.0", "id": r.ID, "error": map[string]any{"code": -32601, "message": "method not found: " + r.Method}})
		}
	}
	return in.Err()
}
