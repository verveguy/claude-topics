package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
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

func TestDailyCheckSendsOneSlackDM(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix shell")
	}
	// An empty tmux server: the alert must not reach a real Dispatcher (work).
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	bin := t.TempDir()
	fake := "#!/bin/sh\necho 'Not logged in. Run claude auth login to authenticate.'\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := filepath.Join(t.TempDir(), ".claude-work")
	if err := os.MkdirAll(filepath.Join(cfg, "topics"), 0o755); err != nil {
		t.Fatal(err)
	}
	var sent []string
	fail := true
	old := sendOwnerDM
	defer func() { sendOwnerDM = old }()
	sendOwnerDM = func(text string) (int, error) {
		if fail {
			return 0, fmt.Errorf("network down")
		}
		sent = append(sent, text)
		return 1, nil
	}
	checkLoginsDaily("Dispatcher (work)", cfg) // DM fails: kept for the next sweep
	if s := readLoginState(cfg); s.DM == "" {
		t.Fatal("an undelivered DM should be kept")
	}
	fail = false
	checkLoginsDaily("Dispatcher (work)", cfg) // same day: sends the kept DM, no re-read
	checkLoginsDaily("Dispatcher (work)", cfg) // and not again
	if len(sent) != 1 {
		t.Fatalf("want exactly one DM, got %d", len(sent))
	}
	for _, want := range []string{"*work* (profile)", "is signed out", "Dispatcher (work)", "`relogin work`"} {
		if !strings.Contains(sent[0], want) {
			t.Errorf("DM lacks %q:\n%s", want, sent[0])
		}
	}
	if strings.Contains(sent[0], "http") {
		t.Errorf("DM must not carry a link:\n%s", sent[0])
	}
	if readLoginState(cfg).Pending == "" {
		t.Error("the Dispatcher alert should still be kept for its session")
	}
}

func TestWindowsHostStatus(t *testing.T) {
	li := parseAuthStatus("Login method: Claude Max account\r\nEmail: you@home.com\r\n")
	if !li.loggedIn || li.email != "you@home.com" || li.ends != "" {
		t.Fatalf("got %+v", li)
	}
	if s := li.summary(time.Now()); !strings.Contains(s, "end date unknown") {
		t.Errorf("no end date should say so, got %q", s)
	}
	li = parseAuthStatus("Login method: Claude Max account\r\nLogin: Expired\r\nEmail: you@home.com\r\n")
	if !li.expired || li.needsAttention(time.Now()) != "has expired" {
		t.Errorf("an expired login should be warned about: %+v", li)
	}
}

func TestPowerShellHostCommands(t *testing.T) {
	h := &authHost{Name: "winbox", SSH: "winbox", Profile: ".claude-work", Shell: "powershell"}
	tg := authTarget{label: "winbox", host: h}
	script := tg.claudeLine("auth", "login", "--email", "o'brien@x.com")
	for _, want := range []string{`Join-Path $env:USERPROFILE '.claude-work'`, `& 'claude' 'auth' 'login' '--email' 'o''brien@x.com'`, "exit $LASTEXITCODE"} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	a := tg.psSSH(false, "Write-Output 'hé'")
	enc := a[len(a)-1][strings.LastIndex(a[len(a)-1], " ")+1:]
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil || len(raw)%2 != 0 {
		t.Fatalf("bad encoding %q: %v", enc, err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(u)); got != "Write-Output 'hé'" {
		t.Errorf("round trip gave %q", got)
	}
	if l := tg.loginLine("auth", "login"); !strings.HasPrefix(l, "'ssh' '-tt'") || strings.Contains(l, "BROWSER") {
		t.Errorf("a Windows sign-in should run ssh -tt in a local session: %s", l)
	}
	posix := authTarget{label: "box", host: &authHost{Name: "box", SSH: "box", Profile: ".claude-work"}}
	if l := posix.claudeLine("auth", "status"); !strings.HasPrefix(l, `env CLAUDE_CONFIG_DIR="$HOME"/'.claude-work' `) {
		t.Errorf("posix host profile: %s", l)
	}
}

func TestDMEachTriesEveryOwner(t *testing.T) {
	users := map[string]bool{"good": true, "bad": true, "good2": true}
	n, err := dmEach(users, func(u string) error {
		if u == "bad" {
			return fmt.Errorf("user_not_found")
		}
		return nil
	})
	if n != 2 || err != nil {
		t.Errorf("one bad user should not fail the rest: %d, %v", n, err)
	}
	if n, err := dmEach(map[string]bool{"bad": true}, func(string) error { return fmt.Errorf("down") }); n != 0 || err == nil {
		t.Errorf("reaching nobody should be an error: %d, %v", n, err)
	}
}

func TestLoginDMNamesEachLoginWithoutSlackMarkup(t *testing.T) {
	msg := loginDMText("Dispatcher (work)", []string{"a", "b"}, []string{"work", "homebox"})
	if !strings.Contains(msg, "`relogin work`, `relogin homebox`") || strings.ContainsAny(msg, "<>") {
		t.Errorf("got %s", msg)
	}
}
