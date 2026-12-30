package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWaitingOnDialog(t *testing.T) {
	const rule = "────────────────────────────────"
	box := "❯ earlier prompt\n⏺ done\n" + rule + " Name ─\n❯ \n" + rule + "\n  ⏵⏵ auto mode on (shift+tab to cycle)\n"
	cases := []struct {
		name, pane string
		want       bool
	}{
		{"idle", box, false},
		{"suggestion", strings.Replace(box, "❯ \n", "\x1b[39m❯ \x1b[2mdo it\x1b[0m\n", 1), false},
		{"multi-line draft", strings.Replace(box, "❯ \n", "❯ one\n  two\n", 1), false},
		{"draft taller than the pane", "  two\n  three\n" + rule + "\n  auto mode on\n", false},
		{"shell mode", strings.Replace(box, "❯ \n", "! ls\n", 1), false},
		{"working, no box", "⏺ reading\n✢ Cooking… (3s · esc to interrupt)\n", false},
		{"tall footer", box + strings.Repeat("  ◯ some agent\n", 20), false},
		{"dialog under talk of the transcript view", "⏺ Showing detailed transcript\n⏺ esc to interrupt\n" + rule + "\n Proceed?\n Esc to cancel\n", true},
		{"no-hint menu under talk of interrupting", "⏺ esc to interrupt\n" + rule + "\n Pick\n ❯ 1. A\n   2. B\n   3. C\n   4. D\n", true},
		{"unnumbered dialog, no hints", "❯ earlier\n⏺ done\n" + rule + "\n  Something new\n  > OK\n", true},
		{"talks about dialogs", strings.Replace(box, "⏺ done", "⏺ press esc to cancel", 1), false},
		{"transcript view", "⏺ done\n  Showing detailed transcript · ctrl+o to toggle\n", false},
		{"blank", "\n\n", false},
		{"auto mode setup", "❯ earlier\n⏺ done\n▔▔▔▔▔▔\n  Teach auto mode about your environment?\n\n  ❯ Also scan shell history     on\n\n    Continue\n\n  ↑/↓ to navigate · space to toggle · esc to cancel\n", true},
		{"permission", "⏺ Bash(ls)\n" + rule + "\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n\n Esc to cancel · Tab to amend\n", true},
		{"no hints", "❯ earlier\n⏺ done\n" + rule + "\n  Pick one\n  ❯ 1. This\n    2. That\n", true},
	}
	for _, c := range cases {
		if got := waitingOnDialog(c.pane); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestStuckDMOncePerRun(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), ".claude-work")
	if err := os.MkdirAll(filepath.Join(cfg, "topics"), 0o755); err != nil {
		t.Fatal(err)
	}
	var sent []string
	fail := false
	old := sendOwnerDM
	defer func() { sendOwnerDM = old }()
	sendOwnerDM = func(text string) (int, error) {
		if fail {
			return 0, fmt.Errorf("network down")
		}
		sent = append(sent, text)
		return 1, nil
	}
	now := time.Now()
	sweep := func(names ...string) {
		w := map[string]bool{}
		for _, n := range names {
			w[n] = true
		}
		noteStuck(cfg, w, now)
		now = now.Add(5 * time.Minute)
	}
	sweep("A")
	sweep("A")
	sweep() // answered: the count starts again
	sweep("A")
	sweep("A")
	if len(sent) != 0 {
		t.Fatalf("too early: %v", sent)
	}
	fail = true
	sweep("A")
	fail = false
	sweep("A") // the failed DM is retried
	sweep("A") // and not repeated
	if len(sent) != 1 || !strings.Contains(sent[0], "*A*") || !strings.Contains(sent[0], "work/A") {
		t.Fatalf("want one DM naming A, got %q", sent)
	}
	sweep()
	sweep("A")
	sweep("A")
	sweep("A")
	if len(sent) != 2 {
		t.Errorf("a new run should be reported again, got %d", len(sent))
	}
}

func TestStuckNeedsBothSweepsAndTime(t *testing.T) {
	for _, c := range []struct {
		name   string
		sweeps int
		gap    time.Duration
	}{
		{"three sweeps seconds apart", 3, 5 * time.Second},
		{"two sweeps hours apart", 2, 8 * time.Hour},
	} {
		cfg := filepath.Join(t.TempDir(), ".claude-work")
		if err := os.MkdirAll(filepath.Join(cfg, "topics"), 0o755); err != nil {
			t.Fatal(err)
		}
		sent := 0
		old := sendOwnerDM
		sendOwnerDM = func(string) (int, error) { sent++; return 1, nil }
		now := time.Now()
		for i := range c.sweeps {
			noteStuck(cfg, map[string]bool{"A": true}, now.Add(time.Duration(i)*c.gap))
		}
		sendOwnerDM = old
		if sent != 0 {
			t.Errorf("%s: should not DM yet", c.name)
		}
	}
}
