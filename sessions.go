package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var socket = "tmuxpilot" // (var so tests can use their own) private tmux server: `tmux -L tmuxpilot attach -t <name>`

type Session struct {
	ID       string    `json:"id"` // also the tmux session name
	Tool     string    `json:"tool"`
	Dir      string    `json:"directory"`
	RepoDir  string    `json:"repo_dir,omitempty"`
	Branch   string    `json:"branch,omitempty"`
	Group    string    `json:"group,omitempty"`
	Parent   string    `json:"parent,omitempty"` // the agent that started this one (a sub-agent)
	Terminal bool      `json:"terminal,omitempty"`
	Created  time.Time `json:"created"`
}

var stateMu sync.Mutex

func statePath() string { return filepath.Join(homeDir(), "sessions.json") }

// withState loads the state file under an exclusive file lock, runs fn and saves the result.
// The flock keeps several MCP servers (one per Claude window) from clobbering each other.
func withState(fn func(m map[string]*Session) error) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if err := os.MkdirAll(homeDir(), 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(statePath()+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	m := map[string]*Session{}
	if b, err := os.ReadFile(statePath()); err == nil {
		if err := json.Unmarshal(b, &m); err != nil {
			return fmt.Errorf("corrupt %s: %w", statePath(), err)
		}
	}
	if err := fn(m); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	tmp := statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, statePath())
}

func getSession(id string) (*Session, error) {
	var s *Session
	err := withState(func(m map[string]*Session) error {
		s = m[id]
		if s == nil {
			return fmt.Errorf("no session %q (see list_sessions)", id)
		}
		return nil
	})
	return s, err
}

func tmux(args ...string) (string, error) {
	out, err := exec.Command("tmux", append([]string{"-L", socket}, args...)...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("tmux %s: %v: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func alive(id string) bool {
	_, err := tmux("has-session", "-t", "="+id)
	return err == nil
}

var nameRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

func gitRoot(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// memAvailableMB reads MemAvailable from /proc/meminfo; -1 if unknown (non-Linux).
func memAvailableMB() int {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return -1
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fs := strings.Fields(sc.Text()); len(fs) >= 2 && fs[0] == "MemAvailable:" {
			kb, _ := strconv.Atoi(fs[1])
			return kb / 1024
		}
	}
	return -1
}

func minFreeMB() int {
	if v, err := strconv.Atoi(os.Getenv("TMUXPILOT_MIN_FREE_MB")); err == nil {
		return v
	}
	return 2048
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

type CreateOpts struct {
	Name, Tool, Dir, Prompt, Group string
	Worktree, Terminal             bool
}

func createSession(o CreateOpts) (*Session, error) {
	tools, err := loadTools()
	if err != nil {
		return nil, err
	}
	if o.Terminal || o.Tool == "shell" {
		o.Tool, o.Terminal = "shell", true
	}
	tool, ok := tools[o.Tool]
	if !ok {
		names := make([]string, 0, len(tools))
		for k := range tools {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("tool %q is not known; known: %s (add more in %s)", o.Tool, strings.Join(names, ", "), filepath.Join(homeDir(), "tools.json"))
	}
	bin := strings.Fields(tool.Command)[0]
	if _, err := exec.LookPath(bin); err != nil {
		return nil, fmt.Errorf("tool %q: %q is not installed or not on PATH", o.Tool, bin)
	}
	if o.Dir == "" {
		return nil, errors.New("directory is required")
	}
	if h, _ := os.UserHomeDir(); o.Dir == "~" || strings.HasPrefix(o.Dir, "~/") {
		o.Dir = h + o.Dir[1:] // typed in the UI form or sent over MCP: no shell expands it
	}
	dir, err := filepath.Abs(o.Dir)
	if err != nil {
		return nil, err
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("directory %q does not exist", dir)
	}
	if free, min := memAvailableMB(), minFreeMB(); free >= 0 && free < min {
		return nil, fmt.Errorf("RAM guard: only %d MB free, need %d MB (TMUXPILOT_MIN_FREE_MB). Stop a session first", free, min)
	}
	name := strings.Trim(nameRe.ReplaceAllString(o.Name, "-"), "-")
	if name == "" {
		name = fmt.Sprintf("%s-%d", o.Tool, time.Now().Unix()%100000)
	}
	if !alive(name) {
		// an agent that exited by itself (Ctrl-C, /exit) still holds its name: file it under DONE
		if old, _ := getSession(name); old != nil && old.ID == name {
			killSession(name, false)
		}
	}
	s := &Session{ID: name, Tool: o.Tool, Dir: dir, Group: o.Group, Parent: callerSession(), Terminal: o.Terminal, Created: time.Now()}

	err = withState(func(m map[string]*Session) error {
		if m[name] != nil || alive(name) {
			return fmt.Errorf("session %q already exists", name)
		}
		m[name] = s // reserve the name before the slow part
		return nil
	})
	if err != nil {
		return nil, err
	}
	fail := func(e error) (*Session, error) {
		withState(func(m map[string]*Session) error { delete(m, name); return nil })
		return nil, e
	}

	if o.Worktree {
		root := gitRoot(dir)
		if root == "" {
			return fail(fmt.Errorf("worktree: %q is not inside a git repo", dir))
		}
		s.RepoDir = root
		s.Branch = "tp/" + name
		s.Dir = filepath.Join(root+"-worktrees", name)
		if out, err := exec.Command("git", "-C", root, "worktree", "add", "-b", s.Branch, s.Dir).CombinedOutput(); err != nil {
			return fail(fmt.Errorf("git worktree add: %v: %s", err, strings.TrimSpace(string(out))))
		}
	}

	cmd := tool.Command
	if o.Prompt != "" && !o.Terminal {
		prompt := nestmindPreamble(s.Dir, o.Tool) + o.Prompt
		pf := filepath.Join(homeDir(), "prompts", name+".txt")
		os.MkdirAll(filepath.Dir(pf), 0o700)
		if err := os.WriteFile(pf, []byte(prompt), 0o600); err != nil {
			return fail(err)
		}
		arg := `"$(cat ` + shellQuote(pf) + `)"`
		if tool.PromptFlag != "" {
			arg = tool.PromptFlag + " " + arg
		}
		cmd += " " + arg
	}
	// remain-on-exit keeps the last screen readable after the agent quits
	if _, err := tmux("new-session", "-d", "-s", name, "-x", "220", "-y", "50", "-c", s.Dir, cmd); err != nil {
		return fail(err)
	}
	tmux("set-option", "-t", "="+name, "remain-on-exit", "on")
	tmux("set-option", "-t", "="+name, "status", "off") // the agent gets the full height

	withState(func(m map[string]*Session) error { m[name] = s; return nil })
	if !s.Terminal {
		nestmindEvent(s.Dir, o.Tool, "CLAIM", fmt.Sprintf("tmuxpilot session %s started%s: %s", name, branchNote(s), firstLine(o.Prompt)))
	}
	return s, nil
}

func branchNote(s *Session) string {
	if s.Branch == "" {
		return ""
	}
	return " on branch " + s.Branch
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 120 {
		s = s[:120] + "..."
	}
	return s
}

func capture(id string, lines int) (string, error) {
	return tmux("capture-pane", "-p", "-J", "-t", "="+id+":", "-S", strconv.Itoa(-lines))
}

func paneDead(id string) bool {
	out, err := tmux("display-message", "-p", "-t", "="+id+":", "#{pane_dead}")
	return err == nil && strings.TrimSpace(out) == "1"
}

// status: exited | waiting | working | idle
func status(s *Session) string {
	if !alive(s.ID) || paneDead(s.ID) {
		return "exited"
	}
	if s.Terminal {
		return "idle"
	}
	tools, _ := loadTools()
	t := tools[s.Tool]
	screen, err := capture(s.ID, 0) // visible screen only: old dialogs in scrollback must not count
	if err != nil {
		return "exited"
	}
	switch {
	case match(t.Waiting, screen):
		return "waiting"
	case match(t.Working, screen):
		return "working"
	}
	return "idle"
}

func sendSession(id, text string) error {
	s, err := getSession(id)
	if err != nil {
		return err
	}
	if !alive(s.ID) || paneDead(s.ID) {
		return fmt.Errorf("session %q has exited", id)
	}
	// paste as one block so multi-line text is not submitted line by line
	if _, err := tmux("set-buffer", "-b", "tp-"+id, "--", text); err != nil {
		return err
	}
	if _, err := tmux("paste-buffer", "-d", "-p", "-b", "tp-"+id, "-t", "="+id+":"); err != nil {
		return err
	}
	time.Sleep(300 * time.Millisecond) // let the TUI take the paste before Enter
	_, err = tmux("send-keys", "-t", "="+id+":", "Enter")
	return err
}

func readSession(id string, lines int) (string, error) {
	s, err := getSession(id)
	if err != nil {
		return "", err
	}
	if !alive(s.ID) {
		return "", fmt.Errorf("session %q is gone", id)
	}
	if lines <= 0 {
		lines = 200
	}
	out, err := capture(s.ID, lines)
	return strings.TrimRight(out, "\n"), err
}

// waitSession returns when the agent is idle/waiting/exited and the screen has stopped
// changing for 3 polls, or when the timeout runs out.
func waitSession(id string, timeout time.Duration) (string, error) {
	s, err := getSession(id)
	if err != nil {
		return "", err
	}
	deadline := time.Now().Add(timeout)
	var last string
	stable := 0
	time.Sleep(2 * time.Second) // give a just-sent prompt time to start
	for time.Now().Before(deadline) {
		st := status(s)
		if st == "exited" || st == "waiting" {
			return st, nil
		}
		screen, _ := capture(s.ID, 60)
		if st == "idle" && screen == last {
			stable++
			if stable >= 3 {
				return "idle", nil
			}
		} else {
			stable = 0
		}
		last = screen
		time.Sleep(2 * time.Second)
	}
	return status(s), errors.New("timeout: agent still busy; read_session to see what it is doing")
}

func killSession(id string, removeWorktree bool) error {
	s, err := getSession(id)
	if err != nil {
		return err
	}
	last := ""
	if scr, err := capture(s.ID, 60); err == nil {
		last = lastLine(scr)
	}
	if alive(s.ID) {
		if _, err := tmux("kill-session", "-t", "="+s.ID); err != nil {
			return err
		}
	}
	msg := ""
	if removeWorktree && s.RepoDir != "" {
		// keep the branch: the human reviews and merges it, never this tool
		if out, err := exec.Command("git", "-C", s.RepoDir, "worktree", "remove", s.Dir).CombinedOutput(); err != nil {
			return fmt.Errorf("session stopped, but worktree kept: %s", strings.TrimSpace(string(out)))
		}
		msg = ", worktree removed, branch " + s.Branch + " kept"
	}
	if !s.Terminal {
		evDir := s.Dir
		if s.RepoDir != "" { // the worktree folder may be gone by now
			evDir = s.RepoDir
		}
		nestmindEvent(evDir, s.Tool, "RELEASE", "tmuxpilot session "+s.ID+" stopped"+msg)
	}
	appendHistory(s, last)
	os.Remove(filepath.Join(homeDir(), "prompts", s.ID+".txt"))
	return withState(func(m map[string]*Session) error { delete(m, id); return nil })
}

// callerSession names the tmuxpilot session this process runs inside, "" if none.
// An agent that starts another agent (through MCP or the CLI) becomes its parent.
func callerSession() string {
	pane := os.Getenv("TMUX_PANE")
	if pane == "" || !strings.Contains(os.Getenv("TMUX"), "/"+socket+",") {
		return ""
	}
	out, _ := tmux("display-message", "-p", "-t", pane, "#{session_name}")
	return strings.TrimSpace(out)
}

type Listed struct {
	*Session
	Status string `json:"status"`
	Depth  int    `json:"-"` // 0 = started by a human, 1 = sub-agent of the row above it, ...
}

// tree puts each sub-agent right after its parent. all must be sorted already.
func tree(all []*Session) []Listed {
	here := map[string]bool{}
	for _, s := range all {
		here[s.ID] = true
	}
	var out []Listed
	seen := map[string]bool{}
	var add func(parent string, depth int)
	add = func(parent string, depth int) {
		for _, s := range all {
			p := s.Parent
			if !here[p] || p == s.ID {
				p = "" // parent is gone: show it at the top level
			}
			if p == parent && !seen[s.ID] {
				seen[s.ID] = true
				out = append(out, Listed{Session: s, Depth: depth})
				add(s.ID, depth+1)
			}
		}
	}
	add("", 0)
	for _, s := range all { // two sessions naming each other as parent: never hide them
		if !seen[s.ID] {
			out = append(out, Listed{Session: s})
		}
	}
	return out
}

func listSessions(group string) ([]Listed, error) {
	var all []*Session
	err := withState(func(m map[string]*Session) error {
		for _, s := range m {
			if group == "" || s.Group == group || strings.HasPrefix(s.Group, group+"/") {
				all = append(all, s)
			}
		}
		return nil
	})
	sort.Slice(all, func(i, j int) bool { return all[i].Created.Before(all[j].Created) })
	out := tree(all)
	for i := range out {
		out[i].Status = status(out[i].Session)
	}
	return out, err
}
