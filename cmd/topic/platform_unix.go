//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Platform seams. Everything that differs between macOS/Linux and Windows lives behind
// these few functions, so the orchestration above them reads the same on both.

const exeSuffix = ""

// alive reports whether a process exists. Signal 0 checks without delivering anything.
func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// startDetached starts cmd in its own session, so killing the caller's tmux pane cannot
// take it down too.
func startDetached(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}

// lockFile takes an exclusive advisory lock on f, blocking until it is free.
func lockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX) }

func unlockFile(f *os.File) { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// tryLockFile takes an exclusive advisory lock on f without waiting: false if another
// process holds it.
func tryLockFile(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

// childPids lists pid's direct children. A pane's shell starts its program directly,
// so one level is enough here.
func childPids(pid int) []int {
	out, _ := exec.Command("pgrep", "-P", strconv.Itoa(pid)).Output()
	var kids []int
	for _, f := range strings.Fields(string(out)) {
		if k := atoi(f); k > 0 {
			kids = append(kids, k)
		}
	}
	return kids
}

// userShell is the shell daemons run under: the user's own, so PATH and rc files match
// what an interactive start would have had.
func userShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	return "/bin/zsh"
}

func tmuxCmd(args ...string) *exec.Cmd { return exec.Command("tmux", args...) }

// shellPath is p as the pane's shell names it.
func shellPath(p string) string { return p }

// attachCommand is the command a user types to watch or answer a topic's session.
func attachCommand(tn string) string { return fmt.Sprintf("tmux attach -t %q", tn) }

// tmuxStartSession runs a new-session. tmux daemonises its own server here, so nothing
// more is needed; Windows has to detach it by hand.
func tmuxStartSession(args ...string) error { return tmuxCmd(args...).Run() }

// tmuxShell is the command a new tmux session runs; nil means tmux's default shell.
func tmuxShell() []string { return nil }

// tmuxDir renders a working directory the way tmux expects it.
func tmuxDir(dir string) string { return dir }

// Dispatcher agents are launchd plists.
const agentKind = "launchd agents"

// agentFiles lists installed agents. Both labels: io.github.* is current, com.verveguy.*
// is what installs made before the namespace was anchored to a domain that exists.
// Missing an agent here would mean `cycle down` leaves it supervising, which is the
// exact failure that command exists to prevent.
func agentFiles(home string) []string {
	var paths []string
	for _, pat := range []string{"io.github.verveguy.claude-dispatcher*.plist", "com.verveguy.claude-dispatcher*.plist"} {
		found, _ := filepath.Glob(filepath.Join(home, "Library", "LaunchAgents", pat))
		paths = append(paths, found...)
	}
	return paths
}

func agentConfigDir(path string) string { return plistConfigDir(path) }

func agentDisableCmd(path string) []string { return []string{"launchctl", "unload", path} }

func agentEnableCmd(path string) []string { return []string{"launchctl", "load", "-w", path} }

// replaceProcess swaps this process for path with args (args[0] is the program name). It
// returns only if the exec failed, so the caller can carry on as it was.
func replaceProcess(path string, args []string) error {
	return syscall.Exec(path, args, os.Environ())
}

// procLookup reports a process's command name and start time, or ok=false if it is
// gone.
func procLookup(pid int) (name, start string, ok bool) {
	out, err := exec.Command("ps", "-o", "lstart=,comm=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", "", false
	}
	line := strings.TrimSpace(string(out))
	// lstart is five fields: "Sun Nov 22 15:14:56 2026".
	f := strings.Fields(line)
	if len(f) < 6 {
		return "", "", false
	}
	return strings.Join(f[5:], " "), strings.Join(f[:5], " "), true
}

// procTerminate asks a process to shut down cleanly.
func procTerminate(pid int) error { return syscall.Kill(pid, syscall.SIGTERM) }
