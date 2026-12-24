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

// fitHook fits the layout to the terminal. Under 90 columns (a phone) there is no room for
// two sides, so one is zoomed to the full screen, the list first; otherwise the sidebar is 38 wide.
const fitHook = `if -F "#{e|<:#{window_width},90}" { if -F "#{window_zoomed_flag}" "" "select-pane -t ui:0.0 ; resize-pane -Z -t ui:0.0" } { if -F "#{window_zoomed_flag}" { resize-pane -Z -t ui:0 ; resize-pane -t ui:0.0 -x 38 } { resize-pane -t ui:0.0 -x 38 } }`

// uiNarrow asks for the width, not the zoom: tmux drops the zoom whenever a pane closes.
func uiNarrow() bool {
	out, _ := uiTmux("display-message", "-p", "-t", "ui:0", "#{e|<:#{window_width},90}")
	return strings.TrimSpace(out) == "1"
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
			{"set", "-g", "status-left", "#[bg=colour25,fg=colour255,bold] tmuxpilot #[default] Ctrl+q switch side · tap here = list · Alt+←/→ · click an agent · drag the middle line · Alt+Shift+←/→ move the line"},
			{"set", "-g", "status-right", ""},
			{"set", "-g", "window-status-current-format", ""},
			{"set", "-g", "pane-border-lines", "heavy"},
			{"set", "-g", "pane-border-style", "fg=colour238"},
			{"set", "-g", "pane-active-border-style", "fg=colour39"},
			{"set", "-g", "prefix", "C-a"}, // keep Ctrl-b for the agent's own tmux
			// -Z keeps the zoom of a narrow screen (see fitHook), so the other side comes up full-screen
			{"bind", "-n", "M-Left", "select-pane", "-Z", "-t", "ui:0.0"},
			{"bind", "-n", "M-Right", "select-pane", "-Z", "-t", "ui:0.1"},
			{"bind", "-n", "C-q", "select-pane", "-Z", "-t", ":.+"}, // one key that every phone keyboard can send
			{"bind", "-n", "MouseDown1StatusLeft", "select-pane", "-Z", "-t", "ui:0.0"}, // phones: a tap is easier than Alt
			{"bind", "-n", "MouseDown1Status", "select-pane", "-Z", "-t", "ui:0.0"},
			{"bind", "-n", "M-S-Left", "if", "-F", "#{window_zoomed_flag}", "", "resize-pane -t ui:0.0 -L 4"}, // a resize would undo the zoom
			{"bind", "-n", "M-S-Right", "if", "-F", "#{window_zoomed_flag}", "", "resize-pane -t ui:0.0 -R 4"},
			{"split-window", "-hb", "-l", "38", "-t", "ui:0", self, "sidebar"},
			{"set-hook", "-g", "client-attached", fitHook},
			{"set-hook", "-g", "window-resized", fitHook},
		}
		for _, c := range cmds {
			if out, err := uiTmux(c...); err != nil {
				return fmt.Errorf("tmux %v: %s", c, out)
			}
		}
	}
	if out, _ := uiTmux("list-panes", "-t", "ui:0", "-F", "#{pane_start_command}"); !strings.Contains(out, "sidebar") {
		// the list is gone (it crashed or was closed): put it back, so the UI is never stuck on one agent
		uiTmux("split-window", "-hb", "-l", "38", "-t", "ui:0.0", self, "sidebar")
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

// showInRight shows a session on the right; it returns a note for the sidebar when it cannot.
func showInRight(id string) string {
	if !alive(id) {
		// attaching to a session that is gone would only close the right pane
		return id + " has exited, x removes it"
	}
	// the right pane is pane index 1 (sidebar was split in before it)
	tmux("set-option", "-t", "="+id, "mouse", "on") // wheel scrolls the agent, clicks reach it
	attach := []string{"env", "-u", "TMUX", "tmux", "-L", socket, "attach", "-t", "=" + id}
	if _, err := uiTmux(append([]string{"respawn-pane", "-k", "-t", "ui:0.1"}, attach...)...); err != nil {
		// the right pane closes when its attach exits (Ctrl-b d, or the agent died): make it again
		uiTmux(append([]string{"split-window", "-h", "-t", "ui:0.0"}, attach...)...)
		uiTmux("resize-pane", "-t", "ui:0.0", "-x", "38")
		if uiNarrow() { // a split is never zoomed
			uiTmux("resize-pane", "-Z", "-t", "ui:0.1")
		}
	}
	uiTmux("select-pane", "-Z", "-t", "ui:0.1")
	return ""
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
						msg = showInRight(list[sel].ID)
					}
				case "n":
					fmt.Print("\033[?25h" + mouseOff)
					wide := !uiNarrow() // on a narrow screen the list already has the full width, and a resize would undo the zoom
					if wide {
						uiTmux("resize-pane", "-t", "ui:0.0", "-x", "80") // room to type a path
					}
					msg = newAgentForm(keys)
					if wide {
						uiTmux("resize-pane", "-t", "ui:0.0", "-x", "38")
					}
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
	if w < 20 || h < 6 {
		return // hidden behind a zoomed agent on a narrow screen: the pane is 1 column wide, nothing fits
	}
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
		lead, in := "", 0 // a sub-agent hangs under the agent that started it, dot and all
		if s.Depth > 0 {
			lead, in = "\033[38;5;245m"+strings.Repeat("  ", s.Depth)+"└ ", 2*s.Depth+2
		}
		line(fmt.Sprintf("%s%s\033[38;5;%sm%s \033[1;38;5;255m%-*s\033[22;38;5;%sm %7s", pre, lead, ic[1], ic[0], w-14-in, clip(s.ID, w-14-in), ic[1], s.Status))
		line(bg + strings.Repeat(" ", 5+in) + "\033[38;5;245m" + clip(s.Tool+" · "+repo+" · "+time.Since(s.Created).Round(time.Minute).String(), w-6-in))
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

// completeDir is Tab in the form: it extends a typed path to the folders that match it.
// It returns the longer path and, when several folders still match, their names.
func completeDir(s string) (string, []string) {
	if h, _ := os.UserHomeDir(); s == "~" || strings.HasPrefix(s, "~/") {
		s = h + s[1:]
	}
	all, _ := filepath.Glob(s + "*")
	var dirs []string
	for _, m := range all {
		hidden := strings.HasPrefix(filepath.Base(m), ".") && !strings.HasPrefix(filepath.Base(s), ".")
		if st, err := os.Stat(m); err == nil && st.IsDir() && !hidden {
			dirs = append(dirs, m)
		}
	}
	if len(dirs) == 0 {
		return s, nil
	}
	if len(dirs) == 1 {
		return strings.TrimSuffix(dirs[0], "/") + "/", nil
	}
	pre := dirs[0]
	names := make([]string, len(dirs))
	for i, d := range dirs {
		for !strings.HasPrefix(d, pre) {
			pre = pre[:len(pre)-1]
		}
		names[i] = filepath.Base(d)
	}
	if len(pre) < len(s) { // "dir/" matched "dir" itself: keep what was typed
		pre = s
	}
	return pre, names
}

// delWord is Alt+Backspace / Ctrl-W: it cuts the last word, or the last part of a path.
func delWord(s string) string {
	s = strings.TrimRight(s, " /")
	return s[:strings.LastIndexAny(s, " /")+1]
}

// newAgentForm asks for the new agent in raw mode, so Tab can complete the folder.
func newAgentForm(keys <-chan string) string {
	fmt.Print("\033[2J\033[H New agent  (Enter default · Tab folder · Alt+Backspace cut word · Esc cancel)\r\n")
	cancelled := false
	ask := func(q, def string, tab bool) string {
		s, hint := "", ""
		fmt.Print("\r\n\0337") // remember where this question starts, to redraw it whole
		for !cancelled {
			fmt.Printf("\0338\033[J\033[38;5;245m%s\033[0m %s [%s]: %s", hint, q, def, s)
			chunk, ok := <-keys
			if !ok {
				cancelled = true
				break
			}
			hint = ""
			// Alt+Backspace arrives as Esc then Backspace: it must not count as Esc
			chunk = strings.NewReplacer("\033\x7f", "\x17", "\033\b", "\x17").Replace(chunk)
			for _, k := range splitKeys(chunk) {
				switch {
				case k == "\x17":
					s = delWord(s)
				case k == "\r" || k == "\n":
					if s = strings.TrimSpace(s); s == "" {
						s = def
					}
					fmt.Printf("\0338\033[J %s: %s\r\n", q, s)
					return s
				case k == "\033" || k == "\x03":
					cancelled = true
				case k == "\x7f" || k == "\b":
					if r := []rune(s); len(r) > 0 {
						s = string(r[:len(r)-1])
					}
				case k == "\t" && tab:
					if s == "" {
						s = def
					}
					var names []string
					if s, names = completeDir(s); names != nil {
						hint = " " + strings.Join(names, "  ") + "\r\n"
					}
				case k >= " " && !strings.HasPrefix(k, "\033"):
					s += k
				}
			}
		}
		return ""
	}
	wd, _ := os.Getwd()
	o := CreateOpts{}
	o.Tool = ask("tool", "claude", false)
	o.Dir = ask("repo dir", wd, true)
	o.Name = ask("name", "", false)
	o.Worktree = strings.HasPrefix(strings.ToLower(ask("own branch? y/n", "n", false)), "y")
	o.Prompt = ask("task", "", false)
	fmt.Print("\033[2J")
	if cancelled {
		return "cancelled"
	}
	s, err := createSession(o)
	if err != nil {
		// the one-line note under the list is too short for this: say it in full and wait
		fmt.Printf("\033[H\r\n \033[1;38;5;196mNot started\033[0m\r\n\r\n %s\r\n\r\n \033[38;5;245mPress any key\033[0m ", strings.ReplaceAll(err.Error(), "\n", "\r\n "))
		<-keys
		return "not started: " + err.Error()
	}
	if note := showInRight(s.ID); note != "" {
		return note
	}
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
