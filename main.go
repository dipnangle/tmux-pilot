package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

const version = "0.1.0"

const usage = `tmuxpilot - run and watch many coding agents across many repos, from one place.

Usage:
  tmuxpilot                           open the UI: agents + finished tasks + CPU/RAM on the left, live agent on the right
  tmuxpilot new  -tool claude -dir ~/repo/app [-name fix-login] [-worktree] [-group app] [-prompt "..."]
  tmuxpilot ls   [-group g]           list sessions and their status
  tmuxpilot watch [-group g]          live board of every session (Ctrl-C to quit)
  tmuxpilot attach <name>             jump into a session (detach: Ctrl-b d)
  tmuxpilot send <name> <text...>     type a message into a session
  tmuxpilot read <name> [-lines 200]  print a session's screen
  tmuxpilot wait <name> [-timeout 30m]
  tmuxpilot kill <name> [-rm-worktree]
  tmuxpilot tools                     list known agent CLIs
  tmuxpilot mcp                       run the MCP server (for Claude Code and other MCP clients)

Add to Claude Code:  claude mcp add -s user tmuxpilot -- tmuxpilot mcp
`

func die(err error) {
	fmt.Fprintln(os.Stderr, "tmuxpilot:", err)
	os.Exit(1)
}

func main() {
	if len(os.Args) < 2 {
		die2(runUI(""))
		return
	}
	cmd, rest := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	switch cmd {
	case "new":
		o := CreateOpts{}
		fs.StringVar(&o.Tool, "tool", "claude", "agent CLI")
		fs.StringVar(&o.Dir, "dir", ".", "repo or folder")
		fs.StringVar(&o.Name, "name", "", "session name")
		fs.StringVar(&o.Prompt, "prompt", "", "first prompt (the task)")
		fs.StringVar(&o.Group, "group", "", "group label")
		fs.BoolVar(&o.Worktree, "worktree", false, "own git worktree + branch tp/<name>")
		bg := fs.Bool("bg", false, "start in the background, do not open the UI")
		fs.Parse(rest)
		s, err := createSession(o)
		if err != nil {
			die(err)
		}
		fmt.Printf("started %s (%s) in %s%s\n", s.ID, s.Tool, s.Dir, branchNote(s))
		if st, _ := os.Stdin.Stat(); !*bg && st.Mode()&os.ModeCharDevice != 0 {
			die2(runUI(s.ID)) // typed in a terminal: open the UI with the new agent on the right
		}
	case "ls", "watch":
		g := fs.String("group", "", "only this group")
		fs.Parse(rest)
		if cmd == "ls" {
			die2(printBoard(*g, false))
			return
		}
		for {
			fmt.Print("\033[H\033[2J")
			fmt.Printf("tmuxpilot  %s  free RAM %d MB   (Ctrl-C quit, attach: tmuxpilot attach <name>)\n\n", time.Now().Format("15:04:05"), memAvailableMB())
			die2(printBoard(*g, true))
			time.Sleep(2 * time.Second)
		}
	case "attach":
		need(rest, 1)
		if _, err := getSession(rest[0]); err != nil {
			die(err)
		}
		bin, _ := exec.LookPath("tmux")
		os.Unsetenv("TMUX") // allow attaching from inside another tmux (different socket)
		die(syscall.Exec(bin, []string{"tmux", "-L", socket, "attach", "-t", "=" + rest[0]}, os.Environ()))
	case "send":
		need(rest, 2)
		die2(sendSession(rest[0], strings.Join(rest[1:], " ")))
	case "read":
		need(rest, 1)
		lines := fs.Int("lines", 200, "lines")
		fs.Parse(rest[1:])
		out, err := readSession(rest[0], *lines)
		die2(err)
		fmt.Println(out)
	case "wait":
		need(rest, 1)
		t := fs.Duration("timeout", 30*time.Minute, "timeout")
		fs.Parse(rest[1:])
		st, err := waitSession(rest[0], *t)
		fmt.Println(st)
		die2(err)
	case "kill":
		need(rest, 1)
		rm := fs.Bool("rm-worktree", false, "remove worktree folder (branch kept)")
		fs.Parse(rest[1:])
		die2(killSession(rest[0], *rm))
	case "tools":
		tools, err := loadTools()
		die2(err)
		names := make([]string, 0, len(tools))
		for name := range tools {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			t := tools[name]
			ok := "installed"
			if _, err := exec.LookPath(strings.Fields(t.Command)[0]); err != nil {
				ok = "not installed"
			}
			fmt.Printf("%-14s %-45s %s\n", name, t.Command, ok)
		}
	case "ui":
		die2(runUI(""))
	case "sidebar":
		die2(runSidebar())
	case "help", "-h", "--help":
		fmt.Print(usage)
	case "mcp":
		die2(serveMCP())
	case "version", "-v", "--version":
		fmt.Println(version)
	default:
		fmt.Print(usage)
		os.Exit(2)
	}
}

func die2(err error) {
	if err != nil {
		die(err)
	}
}

func need(rest []string, n int) {
	if len(rest) < n {
		fmt.Print(usage)
		os.Exit(2)
	}
}

func printBoard(group string, preview bool) error {
	l, err := listSessions(group)
	if err != nil {
		return err
	}
	if len(l) == 0 {
		fmt.Println("no sessions")
		return nil
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tTOOL\tSTATUS\tAGE\tGROUP\tWHERE")
	for _, s := range l {
		where := s.Dir
		if s.Branch != "" {
			where += " [" + s.Branch + "]"
		}
		name := s.ID
		if s.Depth > 0 {
			name = strings.Repeat("  ", s.Depth-1) + "└ " + s.ID
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", name, s.Tool, s.Status, time.Since(s.Created).Round(time.Minute), s.Group, where)
		if preview && s.Status != "exited" {
			if scr, err := capture(s.ID, 30); err == nil {
				fmt.Fprintf(w, "  └ %s\t\t\t\t\t\n", lastLine(scr))
			}
		}
	}
	return w.Flush()
}

func lastLine(screen string) string {
	ls := strings.Split(strings.TrimRight(screen, "\n "), "\n")
	for i := len(ls) - 1; i >= 0; i-- {
		t := strings.TrimSpace(ls[i])
		if t != "" && strings.Trim(t, "─-━ >│") != "" {
			if r := []rune(t); len(r) > 100 {
				t = string(r[:100]) + "..."
			}
			return t
		}
	}
	return ""
}
