package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// NestMind support is automatic and optional: it only acts when the repo has a
// nestmind.md at its root and a memory/<project>/ folder. Nothing to configure.

func nestmindProject(dir string) (root, project string) {
	root = mainRepoRoot(dir)
	if _, err := os.Stat(filepath.Join(root, "nestmind.md")); err != nil {
		return "", ""
	}
	logs, _ := filepath.Glob(filepath.Join(root, "memory", "*", "sync", "events.log"))
	if len(logs) != 1 { // none, or ambiguous: stay out of it
		return "", ""
	}
	return root, filepath.Base(filepath.Dir(filepath.Dir(logs[0])))
}

// nestmindPreamble tells the agent to load only the 2 start files, which keeps its context small.
func nestmindPreamble(dir, agent string) string {
	root, p := nestmindProject(dir)
	if p == "" {
		return ""
	}
	digest := filepath.Join(root, "memory", p, "shared", "index", "digest.md")
	if _, err := os.Stat(digest); err != nil {
		return ""
	}
	pre := "Memory (NestMind): before you start, read only " + digest
	if _, err := os.Stat(filepath.Join(root, "memory", p, "agents", agent, "sessions", "handoff.md")); err == nil {
		pre += " and " + filepath.Join(root, "memory", p, "agents", agent, "sessions", "handoff.md")
	}
	return pre + ". Do not load other memory files unless the task needs them.\n\n"
}

func nestmindEvent(dir, agent, kind, text string) {
	root, p := nestmindProject(dir)
	if p == "" {
		return
	}
	f, err := os.OpenFile(filepath.Join(root, "memory", p, "sync", "events.log"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer f.Close()
	f.WriteString(time.Now().Format("2006-01-02T15:04-07:00") + " " + agent + " " + kind + " " + text + "\n")
}

// mainRepoRoot is the main checkout even when dir is a linked worktree, so all
// sessions share one memory folder instead of each worktree's stale copy.
func mainRepoRoot(dir string) string {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output()
	if err != nil {
		return dir
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}
