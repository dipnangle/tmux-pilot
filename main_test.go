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
	// an agent that exited by itself (Ctrl-C) must not block a new one with the same name
	createSession(CreateOpts{Name: "again", Terminal: true, Dir: t.TempDir()})
	tmux("kill-session", "-t", "=again")
	if _, err := createSession(CreateOpts{Name: "again", Terminal: true, Dir: t.TempDir()}); err != nil {
		t.Fatalf("name of an exited session must be free: %v", err)
	}
	if l, _ := listSessions(""); len(l) != 1 || len(readHistory(5)) != 2 {
		t.Fatalf("after reuse: %d sessions, %d history", len(l), len(readHistory(5)))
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

func TestShowInRightRemakesClosedPane(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	socket, uiSocket = "tmuxpilot-test2", "tmuxpilot-ui-test"
	t.Cleanup(func() { tmux("kill-server"); uiTmux("kill-server") })
	if _, err := tmux("new-session", "-d", "-s", "a", "cat"); err != nil {
		t.Fatal(err)
	}
	uiTmux("new-session", "-d", "-s", "ui", "-x", "120", "-y", "30", "cat") // only the sidebar is left
	showInRight("a")
	if out, _ := uiTmux("list-panes", "-t", "ui:0"); strings.Count(out, "\n") != 2 {
		t.Fatalf("right pane not remade:\n%s", out)
	}

	// on a phone the remade pane must come up full-screen, not as half of a split
	uiTmux("kill-pane", "-t", "ui:0.1")
	uiTmux("resize-window", "-t", "ui:0", "-x", "54", "-y", "25")
	showInRight("a")
	if out, _ := uiTmux("display-message", "-p", "-t", "ui:0", "#{window_zoomed_flag} #{pane_index}"); out != "1 1\n" {
		t.Fatalf("narrow screen: zoom and pane = %q, want \"1 1\"", out)
	}
}

func TestCompleteDir(t *testing.T) {
	d := t.TempDir()
	for _, n := range []string{"shop", "shop-api", "docs", ".git"} {
		os.Mkdir(filepath.Join(d, n), 0o755)
	}
	os.WriteFile(filepath.Join(d, "dofile"), nil, 0o644)
	if got, names := completeDir(d + "/d"); got != d+"/docs/" || names != nil {
		t.Fatalf("one match: %q %v", got, names)
	}
	if got, names := completeDir(d + "/s"); got != d+"/shop" || len(names) != 2 {
		t.Fatalf("two matches: %q %v", got, names)
	}
	if _, names := completeDir(d + "/"); len(names) != 3 {
		t.Fatalf("hidden folders should be left out: %v", names)
	}
	if got, _ := completeDir(d + "/zzz"); got != d+"/zzz" {
		t.Fatalf("no match must keep the text: %q", got)
	}
}

func TestShowInRightLeavesPaneForExitedSession(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux")
	}
	socket = "tmuxpilot-test3"
	if note := showInRight("gone"); !strings.Contains(note, "exited") {
		t.Fatalf("note = %q", note)
	}
}

func TestDelWord(t *testing.T) {
	for in, want := range map[string]string{"fix the cart": "fix the ", "fix the ": "fix ", "/home/me/repo/": "/home/me/", "one": "", "": ""} {
		if got := delWord(in); got != want {
			t.Fatalf("delWord(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClaudeWorkingWhileTyping(t *testing.T) {
	re := defaultTools["claude"].Working
	typing := "  ⎿  Running… (13s)\n✢ Pontificating… (14s · ↓ 51 tokens)\n────\n❯ hello there\n────\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	done := "● Yes, both modes are covered.\n✻ Cooked for 3m 42s · done 7:46 PM · 1 shell still running\n────\n❯ put it on\n────\n  ⏵⏵ auto mode on · 1 shell · ↓ to manage\n"
	if !match(re, typing) {
		t.Fatal("typing while it works must still be working")
	}
	if match(re, done) {
		t.Fatal("a finished turn must not be working")
	}
}

func TestTreePutsSubAgentsUnderParent(t *testing.T) {
	all := []*Session{{ID: "a"}, {ID: "b"}, {ID: "a-kid", Parent: "a"}, {ID: "orphan", Parent: "gone"}, {ID: "x", Parent: "y"}, {ID: "y", Parent: "x"}}
	got := ""
	for _, l := range tree(all) {
		got += l.ID + ":" + string(rune('0'+l.Depth)) + " "
	}
	if got != "a:0 a-kid:1 b:0 orphan:0 x:0 y:0 " {
		t.Fatalf("got %q", got)
	}
}
