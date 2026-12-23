package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Tool describes how to start one agent CLI and how to read its screen.
type Tool struct {
	Command    string `json:"command"`
	PromptFlag string `json:"prompt_flag,omitempty"` // empty = prompt is a positional argument
	Working    string `json:"working,omitempty"`     // regex: screen shows the agent is busy
	Waiting    string `json:"waiting,omitempty"`     // regex: screen shows a dialog that needs a human
}

var defaultTools = map[string]Tool{
	// claude drops "esc to interrupt" while you type in its box, so the spinner line ("✢ Pondering… (13s") counts too
	"claude": {Command: "claude", Working: `(?i)esc to interrupt|(?m)^\S \S.{0,60}… \(\d+[ms]`, Waiting: `Do you want to|❯ 1\. Yes|Enter to confirm|trust this folder`},
	"codex":  {Command: "codex", Working: `(?i)esc to interrupt`, Waiting: `(?i)allow command\?|approve`},
	"gemini": {Command: "gemini", PromptFlag: "--prompt-interactive", Working: `(?i)esc to cancel`, Waiting: `(?i)allow execution|Waiting for user confirmation`},
	"agy": {Command: "agy --dangerously-skip-permissions", PromptFlag: "--prompt-interactive",
		Working: `(?m)^\s*esc to cancel\b|(?m)^[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷] {2}\S.*\.\.\.$`, Waiting: `↑/↓ Navigate · enter Confirm`},
	"grok":         {Command: "grok", Working: `(?i)esc to (cancel|interrupt)`},
	"cursor-agent": {Command: "cursor-agent --force", Working: `ctrl\+c to stop`, Waiting: `Do you trust the contents|Run this command\?`},
	"opencode":     {Command: "opencode", PromptFlag: "--prompt", Working: `(?i)esc (to )?interrupt`},
	"shell":        {Command: "bash"},
}

func homeDir() string {
	if d := os.Getenv("TMUXPILOT_HOME"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".tmuxpilot")
}

// loadTools returns the built-in tools, overridden or extended by ~/.tmuxpilot/tools.json.
func loadTools() (map[string]Tool, error) {
	tools := map[string]Tool{}
	for k, v := range defaultTools {
		tools[k] = v
	}
	b, err := os.ReadFile(filepath.Join(homeDir(), "tools.json"))
	if os.IsNotExist(err) {
		return tools, nil
	} else if err != nil {
		return nil, err
	}
	var user map[string]Tool
	if err := json.Unmarshal(b, &user); err != nil {
		return nil, err
	}
	for k, v := range user {
		if strings.TrimSpace(v.Command) == "" {
			return nil, fmt.Errorf("tools.json: %q has no command", k)
		}
		tools[k] = v
	}
	return tools, nil
}

func match(pattern, screen string) bool {
	if pattern == "" {
		return false
	}
	re, err := regexp.Compile(pattern)
	return err == nil && re.MatchString(screen)
}
