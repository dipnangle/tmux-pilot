package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// The UI is a tmux layout on its own server: a sidebar pane (this program) on the
// left and the selected agent's live session on the right. tmux does all the
// terminal work, so there is no TUI library to ship.

const uiSocket = "tmuxpilot-ui"

func uiTmux(args ...string) (string, error) {
	out, err := exec.Command("tmux", append([]string{"-L", uiSocket}, args...)...).CombinedOutput()
	return string(out), err
}

func runUI(focus string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err := uiTmux("has-session", "-t", "=ui"); err != nil {
		welcome := `printf '\n  tmuxpilot\n\n  Pick an agent on the left (arrows + Enter) or press n for a new one.\n  Alt+Left / Alt+Right or the mouse moves between panes.\n'; exec cat >/dev/null`
		cmds := [][]string{
			{"new-session", "-d", "-s", "ui", "-x", "220", "-y", "50", "sh", "-c", welcome},
			{"set", "-g", "mouse", "on"},
			{"set", "-g", "status", "off"},
			{"set", "-g", "prefix", "C-a"}, // keep Ctrl-b for the agent's own tmux
			{"bind", "-n", "M-Left", "select-pane", "-L"},
			{"bind", "-n", "M-Right", "select-pane", "-R"},
			{"split-window", "-hb", "-l", "38", "-t", "ui:0", self, "sidebar"},
			// keep the sidebar 38 columns wide whatever the terminal size
			{"set-hook", "-g", "client-attached", "resize-pane -t ui:0.0 -x 38"},
			{"set-hook", "-g", "client-resized", "resize-pane -t ui:0.0 -x 38"},
		}
		for _, c := range cmds {
			if out, err := uiTmux(c...); err != nil {
				return fmt.Errorf("tmux %v: %s", c, out)
			}
		}
	}
	if focus != "" {
		showInRight(focus)
	}
	bin, _ := exec.LookPath("tmux")
	os.Unsetenv("TMUX")
	return syscall.Exec(bin, []string{"tmux", "-L", uiSocket, "attach", "-t", "=ui"}, os.Environ())
}

// ---- history of finished sessions ----

type Done struct {
	ID, Tool, Dir, Branch, Last string
	Started, Ended              time.Time
}

func historyPath() string { return filepath.Join(homeDir(), "history.jsonl") }

func appendHistory(s *Session, last string) {
	f, err := os.OpenFile(historyPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	b, _ := json.Marshal(Done{s.ID, s.Tool, s.Dir, s.Branch, last, s.Created, time.Now()})
	f.Write(append(b, '\n'))
}

func readHistory(n int) []Done {
	b, _ := os.ReadFile(historyPath())
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var out []Done
	for i := len(lines) - 1; i >= 0 && len(out) < n; i-- {
		var d Done
		if json.Unmarshal([]byte(lines[i]), &d) == nil {
			out = append(out, d)
		}
	}
	return out
}

// ---- system stats ----

func cpuTimes() (idle, total uint64) {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0, 0
	}
	fs := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
	for i, f := range fs[1:] {
		v, _ := strconv.ParseUint(f, 10, 64)
		total += v
		if i == 3 || i == 4 { // idle, iowait
			idle += v
		}
	}
	return
}

func memTotalMB() int {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		if fs := strings.Fields(l); len(fs) >= 2 && fs[0] == "MemTotal:" {
			kb, _ := strconv.Atoi(fs[1])
			return kb / 1024
		}
	}
	return 0
}

func loadAvg() string {
	b, _ := os.ReadFile("/proc/loadavg")
	fs := strings.Fields(string(b))
	if len(fs) < 3 {
		return "?"
	}
	return strings.Join(fs[:3], " ")
}

func bar(pct, width int) string {
	n := pct * width / 100
	if n > width {
		n = width
	}
	if n < 0 {
		n = 0
	}
	return strings.Repeat("█", n) + strings.Repeat("░", width-n)
}

// ---- sidebar ----

func termSize() (w, h int) {
	var ws struct{ Row, Col, X, Y uint16 }
	syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&ws)))
	if ws.Col == 0 {
		return 38, 40
	}
	return int(ws.Col), int(ws.Row)
}

func stty(args ...string) {
	c := exec.Command("stty", args...)
	c.Stdin = os.Stdin
	c.Run()
}

var icons = map[string]string{"working": "\033[33m●\033[0m", "waiting": "\033[31m!\033[0m", "idle": "\033[32m○\033[0m", "exited": "\033[90m✓\033[0m"}

func clip(s string, n int) string {
	r := []rune(s)
	if n < 1 {
		return ""
	}
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func showInRight(id string) {
	// the right pane is pane index 1 (sidebar was split in before it)
	uiTmux("respawn-pane", "-k", "-t", "ui:0.1", "env", "-u", "TMUX", "tmux", "-L", socket, "attach", "-t", "="+id)
	uiTmux("select-pane", "-t", "ui:0.1")
}

func runSidebar() error {
	stty("raw", "-echo")
	defer stty("sane")
	fmt.Print("\033[?25l") // hide cursor
	defer fmt.Print("\033[?25h")

	keys := make(chan string)
	go func() {
		buf := make([]byte, 16)
		for {
			n, err := os.Stdin.Read(buf)
			if err != nil {
				close(keys)
				return
			}
			keys <- string(buf[:n])
		}
	}()

	sel, msg := 0, ""
	pi, pt := cpuTimes()
	cpu := 0
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	var list []Listed
	for {
		list, _ = listSessions("")
		if sel >= len(list) {
			sel = len(list) - 1
		}
		if sel < 0 {
			sel = 0
		}
		drawSidebar(list, sel, cpu, msg)

		select {
		case k, ok := <-keys:
			if !ok {
				return nil
			}
			msg = ""
			switch k {
			case "\033[A", "k":
				sel--
			case "\033[B", "j":
				sel++
			case "\r", "\n":
				if sel < len(list) {
					showInRight(list[sel].ID)
				}
			case "n":
				stty("sane")
				fmt.Print("\033[?25h")
				msg = newAgentForm(keys)
				stty("raw", "-echo")
				fmt.Print("\033[?25l")
			case "x":
				if sel < len(list) {
					id := list[sel].ID
					fmt.Printf("\r\n Stop %s? y/N ", id)
					if a := <-keys; a == "y" || a == "Y" {
						if err := killSession(id, false); err != nil {
							msg = err.Error()
						} else {
							msg = "stopped " + id
						}
					}
				}
			case "q", "\x03":
				uiTmux("detach-client")
			}
		case <-tick.C:
			i, t := cpuTimes()
			if t > pt {
				cpu = int(100 - 100*(i-pi)/(t-pt))
			}
			pi, pt = i, t
		}
	}
}

func drawSidebar(list []Listed, sel, cpu int, msg string) {
	w, h := termSize()
	var b strings.Builder
	line := func(s string) { b.WriteString(clipANSI(s, w-1) + "\033[0m\033[K\r\n") }
	b.WriteString("\033[H")
	line("\033[1m tmuxpilot\033[0m")
	line(" \033[90m" + strings.Repeat("─", w-2) + "\033[0m")
	line(fmt.Sprintf(" \033[1mAGENTS\033[0m (%d)", len(list)))
	rows := 3
	for i, s := range list {
		repo := filepath.Base(s.Dir)
		if s.RepoDir != "" {
			repo = filepath.Base(s.RepoDir)
		}
		pre := "  "
		if i == sel {
			pre = "\033[7m>"
		}
		line(pre + icons[s.Status] + " " + clip(s.ID, w-14) + "\033[0m")
		line("     \033[90m" + clip(s.Tool+" · "+repo+" · "+time.Since(s.Created).Round(time.Minute).String(), w-6) + "\033[0m")
		rows += 2
	}
	if len(list) == 0 {
		line("  \033[90mnone. press n\033[0m")
		rows++
	}
	line("")
	line(" \033[1mDONE\033[0m")
	rows += 2
	stats := 8
	for _, d := range readHistory(20) {
		if rows >= h-stats-1 {
			break
		}
		line("  \033[90m✓ " + clip(d.ID+" · "+d.Tool+" · "+d.Ended.Format("Jan 2 15:04"), w-5) + "\033[0m")
		rows++
	}
	for ; rows < h-stats; rows++ {
		line("")
	}
	total := memTotalMB()
	used := total - memAvailableMB()
	mp := 0
	if total > 0 {
		mp = used * 100 / total
	}
	bw := w - 14
	if bw < 5 {
		bw = 5
	}
	line(" \033[90m" + strings.Repeat("─", w-2) + "\033[0m")
	line(fmt.Sprintf(" CPU %3d%% %s", cpu, bar(cpu, bw)))
	line(fmt.Sprintf(" MEM %3d%% %s", mp, bar(mp, bw)))
	line(fmt.Sprintf(" RAM %d/%d MB", used, total))
	line(" load " + loadAvg())
	line(" \033[90m↑↓ Enter · n new · x stop\033[0m")
	b.WriteString(" \033[33m" + clip(msg, w-2) + "\033[0m\033[K\033[J")
	os.Stdout.WriteString(b.String())
}

func newAgentForm(keys <-chan string) string {
	fmt.Print("\033[2J\033[H New agent (Enter = default)\r\n\r\n")
	ask := func(q, def string) string {
		fmt.Printf(" %s [%s]: ", q, def)
		s := ""
		for !strings.HasSuffix(s, "\n") { // a long line arrives in several reads
			k, ok := <-keys
			if !ok {
				break
			}
			s += k
		}
		if s = strings.TrimSpace(s); s == "" {
			return def
		}
		return s
	}
	wd, _ := os.Getwd()
	o := CreateOpts{}
	o.Tool = ask("tool", "claude")
	o.Dir = ask("repo dir", wd)
	o.Name = ask("name", "")
	o.Worktree = strings.HasPrefix(strings.ToLower(ask("own branch? y/n", "n")), "y")
	o.Prompt = ask("task", "")
	fmt.Print("\033[2J")
	s, err := createSession(o)
	if err != nil {
		return err.Error()
	}
	showInRight(s.ID)
	return "started " + s.ID
}

// clipANSI cuts s to n visible characters, not counting escape sequences.
func clipANSI(s string, n int) string {
	var b strings.Builder
	vis, esc := 0, false
	for _, r := range s {
		switch {
		case esc:
			b.WriteRune(r)
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				esc = false
			}
		case r == '\033':
			esc = true
			b.WriteRune(r)
		case vis < n:
			b.WriteRune(r)
			vis++
		}
	}
	return b.String()
}
