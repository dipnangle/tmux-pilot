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

var uiSocket = "tmuxpilot-ui"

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
			{"set", "-g", "status-style", "bg=colour235,fg=colour245"},
			{"set", "-g", "status-left-length", "200"},
			{"set", "-g", "status-left", "#[bg=colour25,fg=colour255,bold] tmuxpilot #[default]  click an agent · drag the middle line · Alt+←/→ switch side · Alt+Shift+←/→ move the line"},
			{"set", "-g", "status-right", ""},
			{"set", "-g", "window-status-current-format", ""},
			{"set", "-g", "pane-border-lines", "heavy"},
			{"set", "-g", "pane-border-style", "fg=colour238"},
			{"set", "-g", "pane-active-border-style", "fg=colour39"},
			{"set", "-g", "prefix", "C-a"}, // keep Ctrl-b for the agent's own tmux
			{"bind", "-n", "M-Left", "select-pane", "-L"},
			{"bind", "-n", "M-Right", "select-pane", "-R"},
			{"bind", "-n", "M-S-Left", "resize-pane", "-t", "ui:0.0", "-L", "4"},
			{"bind", "-n", "M-S-Right", "resize-pane", "-t", "ui:0.0", "-R", "4"},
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

// status -> glyph and 256-colour code
var icons = map[string][2]string{"working": {"●", "214"}, "waiting": {"!", "196"}, "idle": {"○", "42"}, "exited": {"✓", "245"}}

const mouseOn, mouseOff = "\033[?1000h\033[?1006h", "\033[?1006l\033[?1000l"

// splitKeys cuts one read into keys: several can arrive together (held arrow, mouse).
func splitKeys(s string) []string {
	var out []string
	r := []rune(s)
	for i := 0; i < len(r); {
		j := i + 1
		if r[i] == '\033' && j < len(r) && (r[j] == '[' || r[j] == 'O') {
			for j++; j < len(r) && (r[j] < '@' || r[j] > '~'); j++ {
			}
			if j < len(r) {
				j++
			}
		}
		out = append(out, string(r[i:j]))
		i = j
	}
	return out
}

// clickKey turns a mouse event into the key that does the same thing ("" = ignore).
// Rows match drawSidebar: agents start on row 4, two rows each; buttons on row h-1.
func clickKey(k string, n, h int, sel *int) string {
	var b, x, y int
	var c rune
	if _, err := fmt.Sscanf(k, "\033[<%d;%d;%d%c", &b, &x, &y, &c); err != nil || c != 'M' {
		return ""
	}
	switch {
	case b == 64:
		return "k"
	case b == 65:
		return "j"
	case b != 0:
	case y >= 4 && (y-4)/2 < n:
		*sel = (y - 4) / 2
		return "\r"
	case y == h-1 && x >= 2 && x <= 8:
		return "n"
	case y == h-1 && x >= 10 && x <= 17:
		return "x"
	case y == h-1 && x >= 19 && x <= 26:
		return "q"
	}
	return ""
}

func heat(pct int) string {
	switch {
	case pct >= 85:
		return "\033[38;5;196m"
	case pct >= 60:
		return "\033[38;5;214m"
	}
	return "\033[38;5;42m"
}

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
	tmux("set-option", "-t", "="+id, "mouse", "on") // wheel scrolls the agent, clicks reach it
	uiTmux("respawn-pane", "-k", "-t", "ui:0.1", "env", "-u", "TMUX", "tmux", "-L", socket, "attach", "-t", "="+id)
	uiTmux("select-pane", "-t", "ui:0.1")
}

func runSidebar() error {
	stty("raw", "-echo")
	defer stty("sane")
	fmt.Print("\033[?25l" + mouseOn) // hide cursor
	defer fmt.Print("\033[?25h" + mouseOff)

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
		case chunk, ok := <-keys:
			if !ok {
				return nil
			}
			msg = ""
			for _, k := range splitKeys(chunk) {
				if strings.HasPrefix(k, "\033[<") {
					_, h := termSize()
					k = clickKey(k, len(list), h, &sel)
				}
				switch k {
				case "\033[A", "k":
					if sel > 0 {
						sel--
					}
				case "\033[B", "j":
					if sel < len(list)-1 {
						sel++
					}
				case "\r", "\n":
					if sel < len(list) {
						showInRight(list[sel].ID)
					}
				case "n":
					stty("sane")
					fmt.Print("\033[?25h" + mouseOff)
					msg = newAgentForm(keys)
					stty("raw", "-echo")
					fmt.Print("\033[?25l" + mouseOn)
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
	// erase to end of line before the reset, so a row's background fills the full width
	line := func(s string) { b.WriteString(clipANSI(s, w-1) + "\033[K\033[0m\r\n") }
	b.WriteString("\033[H")
	line("\033[1;48;5;25;38;5;255m tmuxpilot")
	line(" \033[38;5;238m" + strings.Repeat("─", w-2))
	line(fmt.Sprintf(" \033[1;38;5;39mAGENTS\033[0m \033[38;5;245m(%d)", len(list)))
	rows := 3
	for i, s := range list {
		repo := filepath.Base(s.Dir)
		if s.RepoDir != "" {
			repo = filepath.Base(s.RepoDir)
		}
		pre, bg := "  ", ""
		if i == sel {
			pre, bg = "\033[48;5;237;38;5;39m▌ ", "\033[48;5;237m"
		}
		ic := icons[s.Status]
		line(fmt.Sprintf("%s\033[38;5;%sm%s \033[1;38;5;255m%-*s\033[22;38;5;%sm %7s", pre, ic[1], ic[0], w-14, clip(s.ID, w-14), ic[1], s.Status))
		line(bg + "     \033[38;5;245m" + clip(s.Tool+" · "+repo+" · "+time.Since(s.Created).Round(time.Minute).String(), w-6))
		rows += 2
	}
	if len(list) == 0 {
		line("  \033[38;5;245mnone yet. press n or click new")
		rows++
	}
	line("")
	line(" \033[1;38;5;39mDONE")
	rows += 2
	stats := 8
	for _, d := range readHistory(20) {
		if rows >= h-stats-1 {
			break
		}
		line("  \033[38;5;42m✓ \033[38;5;245m" + clip(d.ID+" · "+d.Tool+" · "+d.Ended.Format("Jan 2 15:04"), w-5))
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
	line(" \033[38;5;238m" + strings.Repeat("─", w-2))
	line(fmt.Sprintf(" \033[1mCPU\033[0m %3d%% %s%s", cpu, heat(cpu), bar(cpu, bw)))
	line(fmt.Sprintf(" \033[1mMEM\033[0m %3d%% %s%s", mp, heat(mp), bar(mp, bw)))
	line(fmt.Sprintf(" \033[38;5;245mRAM %d/%d MB · load %s", used, total, loadAvg()))
	line(" \033[38;5;245m↑↓ or wheel · Enter or click")
	// button columns must match clickKey
	line(" \033[48;5;25;38;5;255m n new \033[0m \033[48;5;88;38;5;255m x stop \033[0m \033[48;5;238;38;5;255m q quit ")
	b.WriteString(" \033[38;5;214m" + clip(msg, w-2) + "\033[0m\033[K\033[J")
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
