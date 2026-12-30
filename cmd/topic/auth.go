package main

// Login expiry: report it, warn before it, and re-login from a phone.
//
// A Claude sign-in ends on a fixed date about a month after it was made; using the
// session does not extend it. Long-lived tokens (`claude setup-token`) cannot hold
// Remote Control, so every profile that runs topics needs a re-login each month, and
// a missed one leaves its sessions up but deaf ("Not logged in · Run /login").
//
//	topic auth-status              every profile with an agent, plus remote hosts
//	topic relogin <target>         start a sign-in, print its URL
//	topic relogin <target> --code  finish it with the code the sign-in page shows
//
// ensure-dispatcher runs checkLoginsDaily, which alerts the profile's Dispatcher when
// a login is within loginWarnDays of ending.
//
// Remote hosts (another machine running Claude, reached by ssh) are listed per
// profile in <profile>/topics/auth-hosts.json:
//
//	[{"name": "linuxbox", "ssh": "linuxbox", "user": "ops", "claude": "~/.local/bin/claude"}]
//
// "user" is optional (sudo -n -u <user> on the host); "claude" defaults to "claude".

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/slack-go/slack"
)

const loginWarnDays = 5

// Everything here runs through /bin/sh and a POSIX tmux, which native topic.exe on
// Windows does not have (its tmux goes through MSYS2). Not supported there yet.
func authUnsupported() error {
	if runtime.GOOS == "windows" {
		return fmt.Errorf("auth-status and relogin are not supported on Windows yet")
	}
	return nil
}

type authHost struct {
	Name   string `json:"name"`
	SSH    string `json:"ssh"`
	User   string `json:"user,omitempty"`
	Claude string `json:"claude,omitempty"`
	// Profile is the Claude config dir on the host, relative to its home
	// (".claude-personal"): CLAUDE_CONFIG_DIR there. Empty is the host's default.
	Profile string `json:"profile,omitempty"`
	// Shell is "powershell" for a Windows host, whose ssh lands in PowerShell: commands
	// go as -EncodedCommand, and a sign-in waits in a local tmux session running ssh -tt,
	// since there is no tmux there. Empty is a POSIX shell.
	Shell string `json:"shell,omitempty"`
}

func authHostsFile(configDir string) string {
	return filepath.Join(configDir, "topics", "auth-hosts.json")
}

func loadAuthHosts(configDir string) []authHost {
	b, err := os.ReadFile(authHostsFile(configDir))
	if err != nil {
		return nil
	}
	var hosts []authHost
	if err := json.Unmarshal(b, &hosts); err != nil {
		fmt.Fprintf(os.Stderr, "topic: %s: %v\n", authHostsFile(configDir), err)
		return nil
	}
	return hosts
}

// authTarget is one login: a local profile, or a remote host's.
type authTarget struct {
	label     string    // "kmba", "default", or the host's name
	configDir string    // the local profile; for a host, the profile that lists it
	host      *authHost // nil for a local profile
}

func (t authTarget) describe() string {
	if t.host == nil {
		return "profile " + t.label
	}
	d := "host " + t.label + " (ssh " + t.host.SSH
	if t.host.User != "" {
		d += ", user " + t.host.User
	}
	if t.host.Profile != "" {
		d += ", " + t.host.Profile
	}
	return d + ")"
}

func (t authTarget) ps() bool { return t.host != nil && strings.EqualFold(t.host.Shell, "powershell") }

// psq quotes a PowerShell string literal.
func psq(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// psSSH is the ssh command line that runs a PowerShell script on a Windows host.
// -EncodedCommand (base64 of UTF-16LE) gets it there with no quoting at all.
func (t authTarget) psSSH(tty bool, script string) []string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	remote := "powershell -NoProfile "
	if !tty {
		remote += "-NonInteractive "
	}
	remote += "-EncodedCommand " + base64.StdEncoding.EncodeToString(b)
	args := []string{"ssh"}
	if tty {
		args = append(args, "-tt")
	}
	return append(args, "-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=2", t.host.SSH, remote)
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// claudeLine is the shell text that runs claude for this target. Not quoted as a
// whole: a host's path may start with ~, which must expand on the host, as its user.
func (t authTarget) claudeLine(args ...string) string {
	bin := "claude"
	if t.host != nil && t.host.Claude != "" {
		bin = t.host.Claude
	}
	if t.ps() {
		// Stop: a claude that cannot be found must fail the script. By default PowerShell
		// carries on to `exit $LASTEXITCODE`, which is then null and exits 0.
		script := "$ErrorActionPreference='Stop'; $ProgressPreference='SilentlyContinue'; "
		if t.host.Profile != "" {
			script += "$env:CLAUDE_CONFIG_DIR = Join-Path $env:USERPROFILE " + psq(t.host.Profile) + "; "
		} else {
			script += "Remove-Item Env:CLAUDE_CONFIG_DIR -ErrorAction SilentlyContinue; "
		}
		script += "& " + psq(bin)
		for _, a := range args {
			script += " " + psq(a)
		}
		return script + "; exit $LASTEXITCODE"
	}
	var q []string
	for _, a := range args {
		q = append(q, shq(a))
	}
	line := bin + " " + strings.Join(q, " ")
	if t.host == nil {
		// The default profile is CLAUDE_CONFIG_DIR *unset*, never set to ~/.claude.
		home, _ := os.UserHomeDir()
		if t.configDir == filepath.Join(home, ".claude") {
			return "env -u CLAUDE_CONFIG_DIR " + line
		}
		return "env CLAUDE_CONFIG_DIR=" + shq(t.configDir) + " " + line
	}
	if t.host.Profile != "" {
		return `env CLAUDE_CONFIG_DIR="$HOME"/` + shq(t.host.Profile) + " " + line
	}
	return line
}

// loginLine is what the relogin tmux session runs: claude auth login, then the exit
// marker and a sleep that keep the pane readable once it has exited. For a Windows host
// the session is local and runs ssh -tt; elsewhere it is on the target itself.
func (t authTarget) loginLine(args ...string) string {
	tail := `; echo "` + loginExitMarker + `$?]"; sleep 900`
	if t.ps() {
		var q []string
		for _, a := range t.psSSH(true, t.claudeLine(args...)) {
			q = append(q, shq(a))
		}
		return strings.Join(q, " ") + tail
	}
	// BROWSER=true: a browser on this machine is no use to someone on a phone, and on a
	// headless host there is none.
	return "BROWSER=true " + t.claudeLine(args...) + tail
}

// command runs a shell line in the target's context: here, or on the host over ssh
// (as its user, with that user's HOME, so ~ means theirs). Never interactive.
func (t authTarget) command(ctx context.Context, line string) *exec.Cmd {
	if t.host == nil {
		return exec.CommandContext(ctx, "/bin/sh", "-c", line)
	}
	if t.ps() {
		a := t.psSSH(false, line)
		return exec.CommandContext(ctx, a[0], a[1:]...)
	}
	remote := "sh -c " + shq(line)
	if t.host.User != "" {
		remote = "sudo -n -u " + shq(t.host.User) + " -H " + remote
	}
	return exec.CommandContext(ctx, "ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=2", t.host.SSH, remote)
}

func (t authTarget) run(timeout time.Duration, line, stdin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := t.command(ctx, line)
	// The context kills the direct child only; a grandchild holding the output pipe
	// would otherwise keep CombinedOutput waiting past the timeout.
	cmd.WaitDelay = 5 * time.Second
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return string(out), fmt.Errorf("timed out")
	}
	if err != nil {
		return string(out), fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// tmux runs tmux on the target: the local server, or the host user's. A Windows host
// has none: its sign-in session is local.
func (t authTarget) tmux(stdin string, args ...string) (string, error) {
	if t.ps() {
		t = authTarget{label: t.label, configDir: t.configDir}
	}
	var q []string
	for _, a := range args {
		q = append(q, shq(a))
	}
	return t.run(20*time.Second, "tmux "+strings.Join(q, " "), stdin)
}

// ---- auth status ----------------------------------------------------------------------

type loginInfo struct {
	email    string
	ends     string    // as Claude Code says it: "between 2026-12-26 and 2026-12-29"
	earliest time.Time // the soonest it may end; zero if unknown
	loggedIn bool
	expired  bool  // "Login: Expired": signed in once, but that sign-in has ended
	err      error // could not ask at all (ssh down, claude missing)
}

var (
	signInEndsRe = regexp.MustCompile(`(?m)^Sign-in ends:\s*(.+)$`)
	isoDateRe    = regexp.MustCompile(`\d{4}-\d{2}-\d{2}(T[0-9:.]+Z)?`)
	emailRe      = regexp.MustCompile(`(?m)^Email:\s*(\S+)`)
	expiredRe    = regexp.MustCompile(`(?mi)^\s*Login:.*\bexpired\b`)
)

// parseAuthStatus reads `claude auth status --text`. The "Sign-in ends:" line needs
// Claude Code 2.1.318 or later; its first date is the earliest the login may end.
func parseAuthStatus(out string) loginInfo {
	var li loginInfo
	out = strings.ReplaceAll(out, "\r", "") // a Windows host's CRLF
	li.expired = expiredRe.MatchString(out)
	if m := emailRe.FindStringSubmatch(out); m != nil {
		li.email = m[1]
	}
	li.loggedIn = strings.Contains(out, "Login method:") && !strings.Contains(out, "Not logged in")
	if m := signInEndsRe.FindStringSubmatch(out); m != nil {
		li.ends = strings.TrimSpace(m[1])
		if d := isoDateRe.FindString(li.ends); d != "" {
			if ts, err := time.Parse(time.RFC3339, d); err == nil {
				li.earliest = ts
			} else if ts, err := time.ParseInLocation("2006-01-02", d[:10], time.Local); err == nil {
				li.earliest = ts
			}
		}
	}
	return li
}

func (t authTarget) login() loginInfo {
	out, err := t.run(45*time.Second, t.claudeLine("auth", "status", "--text"), "")
	li := parseAuthStatus(out)
	// Signed out, `claude auth status` says so and exits 1. That is an answer, not a
	// failure to ask: it is the state the warning and relogin exist for.
	if err != nil && !li.loggedIn && !strings.Contains(out, "Not logged in") {
		li.err = err
	}
	return li
}

// needsAttention is why a login wants a re-login now, or "".
func (li loginInfo) needsAttention(now time.Time) string {
	switch {
	case li.err != nil:
		return ""
	case li.expired:
		return "has expired"
	case !li.loggedIn:
		return "is signed out"
	case li.earliest.IsZero():
		return ""
	case !li.earliest.After(now):
		return "may already have ended (" + li.ends + ")"
	case li.earliest.Sub(now) < loginWarnDays*24*time.Hour:
		return "ends " + li.ends
	}
	return ""
}

func (li loginInfo) summary(now time.Time) string {
	switch {
	case li.err != nil:
		return "could not check: " + li.err.Error()
	case !li.loggedIn:
		return "SIGNED OUT"
	case li.expired:
		return li.email + "  EXPIRED"
	case li.ends == "":
		return li.email + "  end date unknown (its Claude Code reports none: older than 2.1.318?)"
	}
	days := int(li.earliest.Sub(now).Hours() / 24)
	return fmt.Sprintf("%s  ends %s  (%d days)", li.email, li.ends, days)
}

// authTargets is every login topic looks after: each profile with an installed agent,
// and each host those profiles list.
func authTargets() []authTarget {
	var out []authTarget
	for _, a := range launchAgents() {
		label := profileTag(a.configDir)
		if label == "" {
			label = "default"
		}
		out = append(out, authTarget{label: label, configDir: a.configDir})
	}
	for _, a := range launchAgents() {
		for _, h := range loadAuthHosts(a.configDir) {
			h := h
			out = append(out, authTarget{label: h.Name, configDir: a.configDir, host: &h})
		}
	}
	return out
}

func findAuthTarget(name string) (authTarget, error) {
	var labels []string
	for _, t := range authTargets() {
		if t.label == name {
			return t, nil
		}
		labels = append(labels, t.label)
	}
	return authTarget{}, fmt.Errorf("no profile or host called %q (have: %s)", name, strings.Join(labels, ", "))
}

func cmdAuthStatus(args []string) error {
	if err := authUnsupported(); err != nil {
		return err
	}
	testDM := len(args) == 1 && args[0] == "--test-slack-dm"
	if len(args) > 0 && !testDM {
		return fmt.Errorf("usage: topic auth-status [--test-slack-dm]")
	}
	now := time.Now()
	type res struct {
		t  authTarget
		li loginInfo
	}
	targets := authTargets()
	results := make([]res, len(targets))
	done := make(chan int)
	for i, t := range targets {
		go func() { results[i] = res{t, t.login()}; done <- i }()
	}
	for range targets {
		<-done
	}
	if testDM {
		// The daily check's DM, as it would read for the first login, labelled a test.
		r := results[0]
		why := r.li.needsAttention(now)
		switch {
		case why != "":
		case r.li.err != nil:
			why = "could not be checked"
		case r.li.ends == "":
			why = "end date unknown"
		default:
			why = "ends " + r.li.ends
		}
		text := "*TEST, please ignore: nothing needs doing.* This is what a login warning looks like.\n" +
			loginDMText(dispatcherNameFor(r.t.configDir), []string{loginDMLine(r.t, r.li, why)}, []string{r.t.label})
		n, err := sendOwnerDM(text)
		if err != nil {
			return err
		}
		if n == 0 {
			return fmt.Errorf("no test DM sent: no Slack bridge is set up on this machine (topic slack setup)")
		}
		fmt.Printf("test DM sent to %d owner(s)\n", n)
		return nil
	}
	for _, r := range results {
		fmt.Printf("  %-10s %s\n", r.t.label, r.li.summary(now))
		if why := r.li.needsAttention(now); why != "" {
			fmt.Printf("  %-10s ** re-login soon (%s): topic relogin %s\n", "", why, r.t.label)
		}
	}
	return nil
}

// ---- relogin --------------------------------------------------------------------------

// The sign-in runs `claude auth login` in a tmux session of its own, never inside a
// topic: a topic may be mid-turn, or have a draft in its input box, and a profile's
// login is shared by all its sessions anyway. The session waits at "Paste code here",
// so the URL and the code can be handled by two separate commands — which is what lets
// a Dispatcher relay them from a phone.
func reloginSession(t authTarget) string { return "topic-relogin-" + slugify(t.label) }

var (
	authURLRe    = regexp.MustCompile(`https://\S+/oauth/authorize\S*`)
	pastePromptR = regexp.MustCompile(`(?i)paste code`)
)

func cmdRelogin(args []string) error {
	if err := authUnsupported(); err != nil {
		return err
	}
	var name, code string
	haveCode, cancel := false, false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--code":
			haveCode = true
			if i+1 < len(args) {
				i++
				code = args[i]
			}
		case "--cancel":
			cancel = true
		default:
			if name != "" || strings.HasPrefix(args[i], "-") {
				return fmt.Errorf("usage: topic relogin <profile|host> [--code <code> | --cancel]")
			}
			name = args[i]
		}
	}
	if name == "" {
		return fmt.Errorf("usage: topic relogin <profile|host> [--code <code> | --cancel]")
	}
	t, err := findAuthTarget(name)
	if err != nil {
		return err
	}
	sess := reloginSession(t)
	if cancel {
		_, _ = t.tmux("", "kill-session", "-t", "="+sess)
		fmt.Printf("Cancelled the sign-in for %s.\n", t.describe())
		return nil
	}
	if haveCode {
		if code == "" || code == "-" {
			code = readCode()
		}
		return finishRelogin(t, sess, code)
	}

	// Start (or restart) the sign-in. Prefill the account it is signed in as now, so
	// the page cannot quietly sign the profile into a different one.
	cur := t.login()
	if cur.err != nil {
		return fmt.Errorf("%s: %v", t.describe(), cur.err)
	}
	_, _ = t.tmux("", "kill-session", "-t", "="+sess)
	loginArgs := []string{"auth", "login", "--claudeai"}
	if cur.email != "" {
		loginArgs = append(loginArgs, "--email", cur.email)
	}
	// finishRelogin reads what claude said from the pane, then kills the session itself.
	line := t.loginLine(loginArgs...)
	if _, err := t.tmux("", "new-session", "-d", "-s", sess, "-x", "500", "-y", "40", line); err != nil {
		return fmt.Errorf("starting the sign-in on %s: %v", t.describe(), err)
	}

	var url string
	for range 60 {
		time.Sleep(500 * time.Millisecond)
		pane, _ := t.tmux("", "capture-pane", "-p", "-J", "-t", "="+sess+":")
		if u := authURLRe.FindString(pane); u != "" && pastePromptR.MatchString(pane) {
			url = u
			break
		}
	}
	if url == "" {
		pane, _ := t.tmux("", "capture-pane", "-p", "-J", "-t", "="+sess+":")
		_, _ = t.tmux("", "kill-session", "-t", "="+sess)
		return fmt.Errorf("no sign-in URL appeared on %s. It printed:\n%s", t.describe(), strings.TrimSpace(pane))
	}

	fmt.Printf("Sign-in for %s", t.describe())
	if cur.email != "" {
		fmt.Printf(" as %s", cur.email)
	}
	fmt.Printf(":\n\n%s\n\n", url)
	fmt.Println("Open it, sign in, and copy the code the page shows (all of it, # included).")
	if isTerminal(os.Stdin) {
		return finishRelogin(t, sess, readCode())
	}
	fmt.Printf("Then: topic relogin %s --code '<code>'\n", t.label)
	fmt.Printf("(It waits in tmux session %q; --cancel abandons it.)\n", sess)
	return nil
}

func readCode() string {
	fmt.Print("Code: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	return strings.TrimSpace(line)
}

// isTerminal: a character device that is not the null device, which is one too
// (`topic relogin x </dev/null` must not sit waiting for a code).
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, null) {
		return false
	}
	return true
}

const loginExitMarker = "[topic: claude auth login exited "

var loginFailRe = regexp.MustCompile(`(?i)(couldn't log in|not accepted|error|failed|invalid)`)

func finishRelogin(t authTarget, sess, code string) error {
	code = strings.TrimSpace(code)
	if code == "" {
		return fmt.Errorf("no code given")
	}
	if _, err := t.tmux("", "has-session", "-t", "="+sess); err != nil {
		return fmt.Errorf("no sign-in is waiting for %s: start one with `topic relogin %s`", t.describe(), t.label)
	}
	before := t.login()

	// Through a paste buffer, from stdin: the code has a # in the middle, and going via
	// stdin keeps it clear of every shell and of tmux's key-name parsing.
	if _, err := t.tmux(code, "load-buffer", "-b", sess, "-"); err != nil {
		return fmt.Errorf("handing over the code: %v", err)
	}
	if _, err := t.tmux("", "paste-buffer", "-d", "-b", sess, "-t", "="+sess+":"); err != nil {
		return fmt.Errorf("pasting the code: %v", err)
	}
	time.Sleep(300 * time.Millisecond)
	_, _ = t.tmux("", "send-keys", "-t", "="+sess+":", "Enter")

	var pane string
	for range 60 {
		time.Sleep(500 * time.Millisecond)
		pane, _ = t.tmux("", "capture-pane", "-p", "-J", "-t", "="+sess+":")
		// Wait for the exit marker, not the success text: "Login successful" is printed
		// while claude is still on its way out, before its exit status is known.
		if strings.Contains(pane, loginExitMarker) {
			break
		}
	}
	after := t.login()
	now := time.Now()
	// Success is claude auth login exiting 0 with the target now signed in. A later end
	// date confirms it, but cannot be required: an old Claude Code reports none, and a
	// second sign-in on the same day leaves the window's first day where it was.
	exitedOK := strings.Contains(pane, loginExitMarker+"0]")
	renewed := after.loggedIn && !after.expired && (exitedOK || (!after.earliest.IsZero() && after.earliest.After(before.earliest)))
	if !renewed {
		// Leave the session for a second try only while it is still asking.
		if strings.Contains(pane, loginExitMarker) {
			_, _ = t.tmux("", "kill-session", "-t", "="+sess)
		}
		// What it said after the code went in; the URL above it is no use any more.
		tail := pane
		if i := strings.LastIndex(tail, "Paste code"); i >= 0 {
			tail = tail[i:]
		}
		tail = lastLines(nonBlank(tail), 6)
		if loginFailRe.MatchString(tail) {
			return fmt.Errorf("sign-in for %s did not take. It said:\n%s", t.describe(), tail)
		}
		return fmt.Errorf("sign-in for %s not confirmed: auth status still says %s\n%s", t.describe(), after.summary(now), tail)
	}
	_, _ = t.tmux("", "kill-session", "-t", "="+sess)
	fmt.Printf("Signed in: %s  %s\n", t.label, after.summary(now))
	if t.host == nil {
		if n := signedOutTopics(t.configDir); len(n) > 0 {
			fmt.Printf("Still showing signed out (put them down and up again): %s\n", strings.Join(n, ", "))
		}
	}
	// The daily check should not keep nagging about a login that is now fine.
	clearLoginAlert(t.configDir)
	return nil
}

func nonBlank(s string) string {
	var keep []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}

// signedOutTopics names the profile's live topics whose panes still say signed out.
func signedOutTopics(configDir string) []string {
	tag := profileTag(configDir)
	var out []string
	for _, name := range topicNames(filepath.Join(configDir, "topics")) {
		tn := tmuxName(tag, name)
		if sessionExists(tn) && signedOut(capturePane(tn)) {
			out = append(out, name)
		}
	}
	return out
}

// ---- the daily check ------------------------------------------------------------------

// loginCheckState is kept per profile, beside its registry.
type loginCheckState struct {
	Checked string `json:"checked"`           // the day the logins were last read
	Pending string `json:"pending,omitempty"` // an alert not yet delivered
	DM      string `json:"dm,omitempty"`      // the Slack DM for it, not yet sent
}

func loginStateFile(configDir string) string {
	return filepath.Join(configDir, "topics", ".login-check.json")
}

func readLoginState(configDir string) loginCheckState {
	var s loginCheckState
	if b, err := os.ReadFile(loginStateFile(configDir)); err == nil {
		_ = json.Unmarshal(b, &s)
	}
	return s
}

func writeLoginState(configDir string, s loginCheckState) {
	b, _ := json.MarshalIndent(s, "", "  ")
	_ = os.WriteFile(loginStateFile(configDir), b, 0o644)
}

// clearLoginAlert drops an undelivered alert once a re-login has fixed things, and has
// the next sweep read the logins again.
func clearLoginAlert(configDir string) {
	writeLoginState(configDir, loginCheckState{})
}

// checkLoginsDaily is ensure-dispatcher's once-a-day look at this profile's login and
// its hosts'. A login within loginWarnDays of ending is reported to the profile's
// Dispatcher, which can tell the user on their phone. If the Dispatcher is busy, or
// has a draft in its input box, the alert waits for a later sweep.
func checkLoginsDaily(dispatcher, configDir string) {
	if authUnsupported() != nil {
		return
	}
	now := time.Now()
	today := now.Format("2006-01-02")
	s := readLoginState(configDir)
	if s.Checked != today {
		s.Checked = today
		s.Pending = "" // a fresh reading replaces yesterday's undelivered alert
		s.DM = ""
		label := profileTag(configDir)
		if label == "" {
			label = "default"
		}
		targets := []authTarget{{label: label, configDir: configDir}}
		for _, h := range loadAuthHosts(configDir) {
			h := h
			targets = append(targets, authTarget{label: h.Name, configDir: configDir, host: &h})
		}
		var alerts, dmLines, labels []string
		for _, t := range targets {
			li := t.login()
			fmt.Printf("login check: %s: %s\n", t.label, li.summary(now))
			if why := li.needsAttention(now); why != "" {
				alerts = append(alerts, fmt.Sprintf("%s %s (re-login: topic relogin %s)", t.describe(), why, t.label))
				dmLines = append(dmLines, loginDMLine(t, li, why))
				labels = append(labels, t.label)
			}
		}
		if len(dmLines) > 0 {
			s.DM = loginDMText(dispatcher, dmLines, labels)
		}
		if len(alerts) > 0 {
			s.Pending = "[topic login check] " + strings.Join(alerts, "; ") +
				". Claude sign-ins end on a fixed date and Remote Control stops with them." +
				" Please tell the user with a push notification. To re-login from their phone: run" +
				" `topic relogin <target>`, send them the URL, then run `topic relogin <target> --code '<code>'`" +
				" with the code they send back."
		}
	}
	if s.DM != "" {
		// The Dispatcher may be busy for hours, and its push notifications do not reach
		// the phone while its terminal is in use: the DM goes straight to the owners.
		if n, err := sendOwnerDM(s.DM); err != nil {
			fmt.Printf("login check: Slack DM not sent yet (%v); will retry\n", err)
		} else {
			if n > 0 {
				fmt.Printf("login check: Slack DM sent to %d owner(s)\n", n)
			}
			s.DM = ""
		}
	}
	if s.Pending != "" {
		tn := tmuxName(profileTag(configDir), dispatcher)
		if err := typeIntoIdleSession(tn, s.Pending); err != nil {
			fmt.Printf("login check: alert not delivered yet (%v); will retry\n", err)
		} else {
			fmt.Println("login check: alert sent to " + dispatcher)
			s.Pending = ""
		}
	}
	writeLoginState(configDir, s)
}

var (
	ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	dimRe  = regexp.MustCompile(`\x1b\[2m.*?(\x1b\[0m|\x1b\[22m|$)`)
)

// inputBoxEmpty finds Claude Code's input line (the ❯ between the last two rules) in
// a pane captured WITH escapes, and reports whether it holds nothing typed. A dim
// suggestion ("send /exit to …") is not typing: it is drawn faint, and goes when a key
// is pressed.
func inputBoxEmpty(paneEsc string) (bool, error) {
	lines := strings.Split(strings.TrimRight(paneEsc, "\n "), "\n")
	rules := 0
	below := false // text on a line under the ❯ line: a multi-line draft
	for i := len(lines) - 1; i >= 0; i-- {
		plain := strings.TrimSpace(ansiRe.ReplaceAllString(lines[i], ""))
		if strings.HasPrefix(plain, "────") {
			rules++
			if rules == 2 {
				return false, fmt.Errorf("no input line found")
			}
			continue
		}
		if rules == 1 && !strings.Contains(plain, "❯") {
			if strings.TrimSpace(strings.ReplaceAll(plain, "\u00a0", " ")) != "" {
				below = true
			}
			continue
		}
		if rules == 1 && strings.Contains(plain, "❯") {
			if below {
				return false, nil
			}
			after := lines[i][strings.Index(lines[i], "❯")+len("❯"):]
			after = ansiRe.ReplaceAllString(dimRe.ReplaceAllString(after, ""), "")
			after = strings.TrimSpace(strings.ReplaceAll(after, " ", " "))
			return after == "", nil
		}
	}
	return false, fmt.Errorf("no input box found")
}

// typeIntoIdleSession sends one line into a Claude session, but only when it is idle
// and its input box is empty: never into a running turn, and never over a draft.
func typeIntoIdleSession(tn, text string) error {
	if !sessionExists(tn) || !paneRunningClaude(tn) {
		return fmt.Errorf("%s is not running", tn)
	}
	out, err := tmuxCmd("capture-pane", "-e", "-p", "-t", exactTarget(tn)).Output()
	if err != nil {
		return err
	}
	pane := string(out)
	// A signed-out session sits idle with an empty box, but cannot act on anything:
	// typing the alert there would lose it.
	if signedOut(ansiRe.ReplaceAllString(pane, "")) {
		return fmt.Errorf("it is signed out")
	}
	if strings.Contains(ansiRe.ReplaceAllString(pane, ""), "esc to interrupt") {
		return fmt.Errorf("it is busy")
	}
	empty, err := inputBoxEmpty(pane)
	if err != nil {
		return err
	}
	if !empty {
		return fmt.Errorf("its input box has a draft")
	}
	text = strings.ReplaceAll(text, "\n", " ")
	if err := tmuxRun("send-keys", "-t", exactTarget(tn), "-l", text); err != nil {
		return err
	}
	time.Sleep(400 * time.Millisecond)
	return tmuxRun("send-keys", "-t", exactTarget(tn), "Enter")
}

// loginDMLine names one login that wants attention, for the owners' Slack DM. Never a
// sign-in URL or code: those stay between the Dispatcher and the user.
func loginDMLine(t authTarget, li loginInfo, why string) string {
	line := "• *" + t.label + "*"
	if t.host != nil {
		line += " (host " + t.host.SSH
		if t.host.User != "" {
			line += ", user " + t.host.User
		}
		line += ")"
	} else {
		line += " (profile)"
	}
	if li.email != "" {
		line += ", " + li.email
	}
	return line + ": " + why
}

func loginDMText(dispatcher string, lines, labels []string) string {
	ask := "`relogin " + labels[0] + "`"
	if len(labels) > 1 {
		ask = "`relogin <target>` (" + strings.Join(labels, ", ") + ")"
	}
	return "*[topic login check]* A Claude login needs renewing. Remote Control does not work once a sign-in has ended.\n" +
		strings.Join(lines, "\n") + "\n" +
		"To re-login from your phone, tell *" + dispatcher + "*: " + ask +
		". It will send you the sign-in link. Replies in this DM do not reach the Dispatcher."
}

// sendOwnerDM DMs the Slack bridge's allowed users (the owners) with the app's bot
// token, without going through the hub: it works whether or not the hub is running.
// No Slack set up on this machine sends nothing and is not an error. A var, for tests.
var sendOwnerDM = func(text string) (int, error) {
	home, err := findSlackHome()
	if err != nil {
		if strings.Contains(err.Error(), "no Slack bridge") {
			return 0, nil
		}
		return 0, err
	}
	cfg, err := loadSlackConfig(home)
	if err != nil {
		return 0, err
	}
	api := newRealSlack(cfg.botToken, slack.OptionHTTPClient(&http.Client{Timeout: 30 * time.Second}))
	return dmEach(cfg.allowed, func(u string) error { _, _, err := api.dm(u, text); return err })
}

// dmEach tries every owner. It fails, to be retried, only if nobody was reached: one bad
// user ID must not have the others sent the same DM again on every sweep.
func dmEach(users map[string]bool, send func(string) error) (int, error) {
	n := 0
	var last error
	for u := range users {
		if err := send(u); err != nil {
			fmt.Printf("Slack DM to %s failed: %v\n", u, err)
			last = err
			continue
		}
		n++
	}
	if n > 0 {
		return n, nil
	}
	return 0, last
}

// dispatcherNameFor is the Dispatcher a profile runs, as ensure-dispatcher names it.
func dispatcherNameFor(configDir string) string {
	if tag := profileTag(configDir); tag != "" {
		return fmt.Sprintf("Dispatcher (%s)", tag)
	}
	return "Dispatcher"
}
