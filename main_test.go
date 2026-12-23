package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLastLineSkipsChrome(t *testing.T) {
	if got := lastLine("● working on it\n────────\n> \n\n"); got != "● working on it" {
		t.Fatalf("got %q", got)
	}
}

func TestNestmindOnlyWhenRepoUsesIt(t *testing.T) {
	d := t.TempDir()
	if pre := nestmindPreamble(d, "claude"); pre != "" {
		t.Fatalf("no nestmind.md, want empty, got %q", pre)
	}
	os.WriteFile(filepath.Join(d, "nestmind.md"), nil, 0o644)
	os.MkdirAll(filepath.Join(d, "memory", "p", "sync"), 0o755)
	os.MkdirAll(filepath.Join(d, "memory", "p", "shared", "index"), 0o755)
	os.WriteFile(filepath.Join(d, "memory", "p", "sync", "events.log"), nil, 0o644)
	os.WriteFile(filepath.Join(d, "memory", "p", "shared", "index", "digest.md"), nil, 0o644)
	if pre := nestmindPreamble(d, "claude"); !strings.Contains(pre, "digest.md") {
		t.Fatalf("want digest in preamble, got %q", pre)
	}
	nestmindEvent(d, "claude", "CLAIM", "x")
	b, _ := os.ReadFile(filepath.Join(d, "memory", "p", "sync", "events.log"))
	if !strings.Contains(string(b), "claude CLAIM x") {
		t.Fatalf("event not written: %q", b)
	}
}

func TestDefaultRegexesCompile(t *testing.T) {
	for name, tl := range defaultTools {
		for _, p := range []string{tl.Working, tl.Waiting} {
			if p != "" && !match(p+"|^$", "") {
				t.Errorf("%s: bad regex %q", name, p)
			}
		}
	}
}

func TestClipANSI(t *testing.T) {
	if got := clipANSI("\033[1mabcdef\033[0m", 3); got != "\033[1mabc\033[0m" {
		t.Fatalf("got %q", got)
	}
}

func TestShellSessionEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	socket = "tmuxpilot-test" // never the user's live server
	t.Setenv("TMUXPILOT_HOME", t.TempDir())
	t.Setenv("TMUXPILOT_MIN_FREE_MB", "0")
	defer tmux("kill-server")
	if _, err := createSession(CreateOpts{Name: "e2e", Terminal: true, Dir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	if _, err := createSession(CreateOpts{Name: "e2e", Terminal: true, Dir: t.TempDir()}); err == nil {
		t.Fatal("duplicate name must be refused")
	}
	if err := sendSession("e2e", "echo hi-$((40+2))"); err != nil {
		t.Fatal(err)
	}
	out := ""
	for i := 0; i < 50 && !strings.Contains(out, "hi-42"); i++ {
		time.Sleep(100 * time.Millisecond)
		out, _ = readSession("e2e", 50)
	}
	if !strings.Contains(out, "hi-42") {
		t.Fatalf("command output not on screen: %q", out)
	}
	if l, _ := listSessions(""); len(l) != 1 || l[0].Status != "idle" {
		t.Fatalf("list: %+v", l)
	}
	if err := killSession("e2e", false); err != nil {
		t.Fatal(err)
	}
	if l, _ := listSessions(""); len(l) != 0 || len(readHistory(5)) != 1 {
		t.Fatalf("after kill: %d sessions, %d history", len(l), len(readHistory(5)))
	}
}

func TestSplitKeysAndClicks(t *testing.T) {
	got := splitKeys("\033[A\033[Bj\033[<0;5;6M")
	if strings.Join(got, "|") != "\033[A|\033[B|j|\033[<0;5;6M" {
		t.Fatalf("got %q", got)
	}
	sel := 0
	// 3 agents, 40 rows: row 6 is the 2nd agent; row 39 holds the buttons
	for click, want := range map[string]string{"\033[<0;5;6M": "\r", "\033[<0;5;6m": "", "\033[<0;5;10M": "",
		"\033[<0;3;39M": "n", "\033[<0;12;39M": "x", "\033[<0;20;39M": "q", "\033[<64;1;1M": "k", "\033[<65;1;1M": "j"} {
		if got := clickKey(click, 3, 40, &sel); got != want {
			t.Errorf("%q: got %q want %q", click, got, want)
		}
	}
	if sel != 1 {
		t.Fatalf("sel = %d", sel)
	}
}
