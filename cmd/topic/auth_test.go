package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestParseAuthStatus(t *testing.T) {
	li := parseAuthStatus("Login method: Claude Ultra account\nOrganization: x\nEmail: a@b.com\n" +
		"Sign-in ends: between 2026-12-26 and 2026-12-29 (2026-12-29T07:05:27.811Z)\n")
	if !li.loggedIn || li.email != "a@b.com" || li.ends != "between 2026-12-26 and 2026-12-29 (2026-12-29T07:05:27.811Z)" {
		t.Fatalf("%+v", li)
	}
	if got := li.earliest.Format("2006-01-02"); got != "2026-12-26" {
		t.Errorf("earliest = %s, want the window's first day", got)
	}

	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.Local)
	if why := li.needsAttention(now); why != "" {
		t.Errorf("10 days out should not warn: %q", why)
	}
	if why := li.needsAttention(now.AddDate(0, 0, 6)); why == "" {
		t.Error("4 days out should warn")
	}
	if why := li.needsAttention(now.AddDate(0, 0, 11)); why == "" {
		t.Error("past the window's start should warn")
	}

	out := parseAuthStatus("Not logged in. Run claude auth login\n")
	if out.loggedIn || out.needsAttention(now) != "is signed out" {
		t.Errorf("signed out: %+v", out)
	}
	old := parseAuthStatus("Login method: Claude Ultra account\nEmail: a@b.com\n")
	if !old.loggedIn || old.needsAttention(now) != "" {
		t.Errorf("an old claude with no end date should not warn: %+v", old)
	}
}

const rule = "\x1b[38;5;244m────────────────────────────────\x1b[39m"

func TestInputBoxEmpty(t *testing.T) {
	cases := []struct {
		name, line string
		empty      bool
	}{
		{"blank", "❯ ", true},
		{"dim suggestion", "\x1b[39m❯ \x1b[2msend /exit to linuxbox ops\x1b[0m", true},
		{"a draft", "❯ merge the six PRs", false},
		{"a draft whose first line is empty", "❯\u00a0\n  second line of it", false},
	}
	for _, c := range cases {
		pane := "some conversation\n" + rule + "\n" + c.line + "\n" + rule + "\n  ⏵⏵ auto mode on\n"
		got, err := inputBoxEmpty(pane)
		if err != nil || got != c.empty {
			t.Errorf("%s: got %v, %v; want %v", c.name, got, err, c.empty)
		}
	}
	if _, err := inputBoxEmpty("no box here\n"); err == nil {
		t.Error("a pane with no input box should be an error, not empty")
	}
}

// Signed out, `claude auth status` exits 1. That must read as "signed out" (and so be
// warned about, and re-loginable), not as "could not check".
func TestSignedOutIsAnAnswerNotAnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix shell")
	}
	bin := t.TempDir()
	fake := "#!/bin/sh\necho 'Not logged in. Run claude auth login to authenticate.'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	li := authTarget{label: "x", configDir: t.TempDir()}.login()
	if li.err != nil || li.loggedIn {
		t.Fatalf("got %+v", li)
	}
	if li.needsAttention(time.Now()) != "is signed out" {
		t.Error("a signed-out login should be warned about")
	}
}

func TestFirstPositionalSkipsFlags(t *testing.T) {
	cases := []struct {
		args []string
		want int
	}{
		{[]string{"x"}, 0},
		{[]string{"--purge", "x"}, 1},
		{[]string{"--to", "work", "x"}, 2},
		{[]string{"--dry-run", "--to", "work", "x", "--copy"}, 3},
		{[]string{"--", "x"}, -1},
		{[]string{"--claim"}, -1},
	}
	for _, c := range cases {
		if got := firstPositional(c.args); got != c.want {
			t.Errorf("%v: got %d, want %d", c.args, got, c.want)
		}
	}
}
