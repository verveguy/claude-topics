package main

// Sessions waiting on a dialog.
//
// Claude Code sometimes opens a dialog of its own in the terminal ("Teach auto mode
// about your environment?"). Until someone answers it there, nothing sent from the phone
// gets in, and the session just looks hung. It is up, so nothing else here notices: a
// v3rv Dispatcher sat like that for days in December 2026.
//
// ensure-dispatcher looks at every live topic on each sweep, and DMs the Slack owners
// about one that has stayed like that. It only ever looks. A dialog may be a real
// permission question, so no key is pressed on the user's behalf.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Someone at the keyboard may have a dialog open for a minute or two. Both must be met:
// the time alone would count a night the machine spent asleep as one long wait.
const (
	stuckSweeps = 3
	stuckAfter  = 9 * time.Minute
)

var (
	ruleRe   = regexp.MustCompile(`^─{4,}`)
	promptRe = regexp.MustCompile(`^[❯!]`) // at the left edge; a menu's ❯ is indented
	menuRe   = regexp.MustCompile(`^\s+❯ \d+\.`)
	// The key hints on a dialog's last line.
	dialogHintRe = regexp.MustCompile(`(?i)(\besc to (cancel|exit|close|go back)|↑/↓ to (navigate|select)|\benter to (confirm|select|continue))`)
)

// waitingOnDialog reports whether a Claude pane shows something other than its normal
// input box: a dialog's key hints at the bottom, or no input box at all.
func waitingOnDialog(pane string) bool {
	var lines []string
	for _, l := range strings.Split(ansiRe.ReplaceAllString(pane, ""), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, strings.TrimRight(l, " \r"))
		}
	}
	if len(lines) == 0 {
		return false // nothing drawn, or the capture failed: not evidence of a dialog
	}
	text := strings.Join(lines, "\n")
	if strings.Contains(text, "esc to interrupt") && !dialogHintRe.MatchString(lines[len(lines)-1]) {
		return false // working
	}
	if strings.Contains(text, "detailed transcript") {
		return false // the ctrl+o view, opened by someone at the keyboard
	}
	for _, l := range lines[max(0, len(lines)-2):] {
		if dialogHintRe.MatchString(l) {
			return true
		}
	}
	// The input box: a prompt line above the last rule, which has only a footer below it.
	bottom := -1
	for i := len(lines) - 1; i >= max(0, len(lines)-13); i-- {
		if ruleRe.MatchString(lines[i]) {
			bottom = i
			break
		}
		if menuRe.MatchString(lines[i]) {
			return true // a menu without key hints
		}
	}
	for i := bottom - 1; i >= 0; i-- {
		if promptRe.MatchString(lines[i]) {
			return false
		}
		if ruleRe.MatchString(lines[i]) {
			break
		}
		if i == 0 {
			return false // a draft taller than the pane: its first line has scrolled off
		}
	}
	return true
}

// stuckTopic is one topic's run of consecutive sweeps spent waiting on a dialog.
type stuckTopic struct {
	Since  time.Time `json:"since"`
	Sweeps int       `json:"sweeps"`
	Told   bool      `json:"told,omitempty"` // the DM went out: one per run
}

func stuckStateFile(configDir string) string {
	return filepath.Join(configDir, "topics", ".stuck-check.json")
}

func checkStuckSessions(configDir, topicsRoot string) {
	tag := profileTag(configDir)
	waiting := map[string]bool{}
	for _, name := range topicNames(topicsRoot) {
		if isUp(tag, name) && waitingOnDialog(capturePane(tmuxName(tag, name))) {
			waiting[name] = true
		}
	}
	noteStuck(configDir, waiting, time.Now())
}

// noteStuck brings the record up to date with this sweep's waiting topics, and sends one
// DM covering those that have now waited long enough.
func noteStuck(configDir string, waiting map[string]bool, now time.Time) {
	old := map[string]stuckTopic{}
	if b, err := os.ReadFile(stuckStateFile(configDir)); err == nil {
		_ = json.Unmarshal(b, &old)
	}
	if len(waiting) == 0 && len(old) == 0 {
		return
	}
	tag := profileTag(configDir)
	state := map[string]stuckTopic{} // a topic no longer waiting is simply not carried over
	var due, lines []string
	for name := range waiting {
		s, ok := old[name]
		if !ok {
			s.Since = now
		}
		s.Sweeps++
		state[name] = s
		if s.Sweeps < stuckSweeps || now.Sub(s.Since) < stuckAfter {
			continue
		}
		fmt.Printf("%q has been waiting on a dialog since %s: %s\n", name, s.Since.Format("Jan 2 15:04"), attachCommand(tmuxName(tag, name)))
		if !s.Told {
			due = append(due, name)
			lines = append(lines, fmt.Sprintf("• *%s*, since %s: `%s`", name, s.Since.Format("Jan 2 15:04"), attachCommand(tmuxName(tag, name))))
		}
	}
	if len(due) > 0 {
		label := tag
		if label == "" {
			label = "default"
		}
		n, err := sendOwnerDM("*[topic]* Waiting on a dialog in the terminal (profile " + label + "):\n" + strings.Join(lines, "\n") +
			"\nMessages you send may hang until it is answered. Attach to see it. Nothing has been pressed for you.")
		if err != nil {
			fmt.Printf("stuck check: Slack DM not sent yet (%v); will retry\n", err)
		} else {
			if n > 0 {
				fmt.Printf("stuck check: Slack DM sent to %d owner(s)\n", n)
			}
			for _, name := range due {
				s := state[name]
				s.Told = true
				state[name] = s
			}
		}
	}
	b, _ := json.MarshalIndent(state, "", "  ")
	_ = os.WriteFile(stuckStateFile(configDir), b, 0o644)
}
