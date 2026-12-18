package main

// topic memory-sync — commit, pull and push the shared Claude memory repo.
//
// Claude Code's auto memory for every project lives in one git repo (by default
// ~/dev/memory), shared across profiles and machines. Sessions write into it and
// nothing commits, so a machine-wide launchd agent runs this every five minutes.
//
// Why this is a `topic` subcommand and not a shell script: on this machine ~/dev is an
// external volume, behind macOS's Removable Volumes gate. A launchd job that touches it
// raises a permission prompt naming whatever binary did the touching — /bin/sh, for a
// script — and the prompt comes back. `topic` is the signed binary on the internal disk
// that already holds that grant, and git, spawned by it, is covered by it.
//
// Safety rules, in order of importance:
//   - never force-push, never reset: a conflict is aborted and left for a human;
//   - never overlap: a run that finds another one holding the lock leaves at once;
//   - never fail noisily for an absent repo: an unmounted volume is normal.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const memorySyncUsage = `usage: topic memory-sync [--repo <path>] [-v]`

// memorySyncRepo is the repo to sync: --repo, else $TOPIC_MEMORY_REPO, else ~/dev/memory.
func memorySyncRepo(flag string) string {
	if flag != "" {
		return expandHome(flag)
	}
	if env := os.Getenv("TOPIC_MEMORY_REPO"); env != "" {
		return expandHome(env)
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "dev", "memory")
}

// memorySyncStateDir holds the lock and the last-logged problem. It must be on the
// internal disk, not in the repo: the repo may not be mounted.
func memorySyncStateDir() string {
	if d := os.Getenv("TOPIC_MEMORY_SYNC_STATE"); d != "" {
		return d
	}
	if d, err := os.UserCacheDir(); err == nil {
		return filepath.Join(d, "topic")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "topic")
}

func syncLog(format string, a ...any) {
	fmt.Printf("%s memory-sync: %s\n", time.Now().Format(time.RFC3339), fmt.Sprintf(format, a...))
}

// memorySyncPaths are the parts of the repo that sessions write. Anything else (the
// README, say) is a human's to commit.
var memorySyncPaths = []string{"projects", "user"}

func cmdMemorySync(args []string) error {
	repoFlag, verbose := "", false
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--repo":
			if i+1 >= len(args) {
				return fmt.Errorf("%s", memorySyncUsage)
			}
			i++
			repoFlag = args[i]
		case "-v", "--verbose":
			verbose = true
		default:
			return fmt.Errorf("%s", memorySyncUsage)
		}
	}
	repo := memorySyncRepo(repoFlag)
	state := memorySyncStateDir()
	if err := os.MkdirAll(state, 0o755); err != nil {
		return err
	}

	lock, err := os.OpenFile(filepath.Join(state, "memory-sync.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if !tryLockFile(lock) {
		if verbose {
			syncLog("another run holds the lock; leaving it to finish")
		}
		return nil
	}
	defer unlockFile(lock)

	s := &memorySync{repo: repo, notice: filepath.Join(state, "memory-sync.notice"), verbose: verbose}
	return s.run()
}

type memorySync struct {
	repo    string
	notice  string // the problem last logged, so a standing one is logged once, not every 5 min
	verbose bool
}

// problem logs a condition that stops the sync — but only when it differs from the one
// logged last time. An unmounted volume or an unresolved conflict persists across many
// runs, and the log should say so once, not 288 times a day.
func (s *memorySync) problem(loud bool, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	prev, _ := os.ReadFile(s.notice)
	if strings.TrimSpace(string(prev)) == msg && !s.verbose {
		return
	}
	_ = os.WriteFile(s.notice, []byte(msg+"\n"), 0o644)
	if loud {
		syncLog("*** %s", msg)
	} else {
		syncLog("%s", msg)
	}
}

// clear forgets the last problem, logging that it has gone.
func (s *memorySync) clear() {
	if prev, err := os.ReadFile(s.notice); err == nil {
		_ = os.Remove(s.notice)
		syncLog("resolved: %s", strings.TrimSpace(string(prev)))
	}
}

// git runs one git command in the repo. Never interactive: launchd has no terminal, and
// a prompt (a passphrase, a host key) would hang the run until the timeout.
func (s *memorySync) git(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", s.repo}, args...)...)
	env := append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if os.Getenv("GIT_SSH_COMMAND") == "" {
		// BatchMode alone does not time out a stalled connection.
		env = append(env, "GIT_SSH_COMMAND=ssh -o BatchMode=yes -o ConnectTimeout=20 -o ServerAliveInterval=15 -o ServerAliveCountMax=4")
	}
	cmd.Env = env
	// The context kills git, not the ssh it started, which holds the output pipe open:
	// without WaitDelay a hung push would keep this run, and its lock, alive forever.
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if ctx.Err() == context.DeadlineExceeded {
		return text, fmt.Errorf("git %s: timed out", strings.Join(args, " "))
	}
	if err != nil {
		return text, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, text)
	}
	return text, nil
}

// gitPathExists is gitDir for a file, such as MERGE_HEAD. Resolved through git, as .git
// is a file, not a directory, in a linked worktree.
func (s *memorySync) gitPathExists(name string) bool {
	p, err := s.git("rev-parse", "--git-path", name)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.repo, p)
	}
	return fileExists(p)
}

func (s *memorySync) gitDir(name string) bool {
	p, err := s.git("rev-parse", "--git-path", name)
	if err != nil {
		return false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.repo, p)
	}
	return dirExists(p)
}

func (s *memorySync) run() error {
	// Missing repo: most often the external volume is not mounted. Normal, so quiet.
	if !dirExists(s.repo) {
		s.problem(false, "skipped: %s is not there (volume not mounted?)", s.repo)
		return nil
	}
	if _, err := os.Stat(filepath.Join(s.repo, ".git")); err != nil {
		s.problem(false, "skipped: %s is not a git repo", s.repo)
		return nil
	}

	// Unresolved conflict markers, e.g. from an autostash that did not re-apply cleanly.
	// `git add -A` would mark them resolved and the next commit would push the markers
	// to every machine.
	if u, _ := s.git("diff", "--name-only", "--diff-filter=U"); u != "" {
		s.problem(true, "unresolved conflicts in %s (%s); not syncing until they are fixed by hand", s.repo, strings.ReplaceAll(u, "\n", ", "))
		return nil
	}

	// A human is in the middle of something. Stay out of their way.
	if s.gitDir("rebase-merge") || s.gitDir("rebase-apply") || s.gitPathExists("MERGE_HEAD") {
		s.problem(true, "a rebase or merge is in progress in %s; not syncing until it is finished", s.repo)
		return nil
	}
	branch, err := s.git("symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || branch == "" {
		s.problem(true, "%s is not on a branch (detached HEAD); not syncing", s.repo)
		return nil
	}
	if _, err := s.git("rev-parse", "--abbrev-ref", "--symbolic-full-name", "@{u}"); err != nil {
		s.problem(true, "branch %s in %s has no upstream; not syncing", branch, s.repo)
		return nil
	}

	// 1. Commit what sessions wrote. A root is included if it is on disk or tracked in
	// HEAD: a root deleted outright still has deletions to commit.
	var paths []string
	for _, p := range memorySyncPaths {
		_, statErr := os.Stat(filepath.Join(s.repo, p))
		tracked, _ := s.git("ls-tree", "--name-only", "HEAD", "--", p)
		if statErr == nil || tracked != "" {
			paths = append(paths, p)
		}
	}
	if len(paths) > 0 {
		if _, err := s.git(append([]string{"add", "-A", "--"}, paths...)...); err != nil {
			s.problem(true, "%v", err)
			return err
		}
		// Commit only the roots with staged changes: `git commit -- <root>` fails when
		// git knows no file under it (an empty user/), and a root whose files were all
		// deleted still matches, through HEAD.
		staged, _ := s.git(append([]string{"diff", "--cached", "--name-only", "--"}, paths...)...)
		var roots []string
		for _, p := range paths {
			for _, f := range strings.Split(staged, "\n") {
				if strings.HasPrefix(f, p+"/") {
					roots = append(roots, p)
					break
				}
			}
		}
		paths = roots
	}
	if len(paths) > 0 {
		// Only these paths: anything else a human has staged stays theirs to commit.
		{
			host, _ := os.Hostname()
			host = strings.TrimSuffix(host, ".local")
			msg := fmt.Sprintf("sync: %s %s", host, time.Now().Format(time.RFC3339))
			if _, err := s.git(append([]string{"commit", "-q", "--no-verify", "-m", msg, "--"}, paths...)...); err != nil {
				s.problem(true, "%v", err)
				return err
			}
			stat, _ := s.git("show", "--stat", "--format=", "HEAD")
			syncLog("committed %q\n%s", msg, stat)
		}
	}

	// 2. Bring in the other machines' commits. On a conflict, abort and leave it for a
	// human: the local commit stays, nothing is lost, and nothing is forced.
	before, _ := s.git("rev-parse", "HEAD")
	if out, err := s.git("pull", "--rebase", "--autostash", "-q"); err != nil {
		if s.gitDir("rebase-merge") || s.gitDir("rebase-apply") {
			_, abortErr := s.git("rebase", "--abort")
			s.problem(true, "CONFLICT pulling into %s; rebase aborted, local commits kept, nothing pushed. Resolve by hand: git -C %s pull --rebase%s\n%s",
				s.repo, s.repo, abortNote(abortErr), out)
			// Logged once by problem(); returning an error too would print a line to the
			// same log on every run until a human resolves it.
			return nil
		}
		s.problem(true, "pull failed (offline?): %v", err)
		return nil
	}
	// The rebase can succeed and the autostash then fail to re-apply: git exits 0 and
	// leaves conflict markers in the working tree. Stop before pushing; the check at the
	// top keeps later runs from committing the markers.
	if u, _ := s.git("diff", "--name-only", "--diff-filter=U"); u != "" {
		s.problem(true, "local edits conflicted with the pull in %s (%s); the stash is kept (git stash list). Resolve by hand", s.repo, strings.ReplaceAll(u, "\n", ", "))
		return nil
	}
	if after, _ := s.git("rev-parse", "HEAD"); after != before {
		if n, _ := s.git("rev-list", "--count", before+".."+after); n != "" && n != "0" {
			syncLog("pulled: now at %s", truncate(after, 8))
		}
	}

	// 3. Publish ours.
	ahead, _ := s.git("rev-list", "--count", "@{u}..HEAD")
	if ahead != "" && ahead != "0" {
		if _, err := s.git("push", "-q"); err != nil {
			s.problem(true, "push failed: %v", err)
			return nil
		}
		syncLog("pushed %s commit(s)", ahead)
	} else if s.verbose {
		syncLog("up to date")
	}
	s.clear()
	return nil
}

func abortNote(err error) string {
	if err != nil {
		return fmt.Sprintf(" (the abort itself failed: %v — check git status)", err)
	}
	return ""
}

// ---- topic move: project memory left behind ------------------------------------------

var nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// projectFolderOf is the name Claude Code gives a working directory under
// <profile>/projects/: every character that is not a letter or digit becomes "-".
func projectFolderOf(dir string) string { return nonAlnum.ReplaceAllString(dir, "-") }

// hasAutoMemoryDir reports whether dir, or a directory above it, sets
// autoMemoryDirectory in its project settings, local or committed. The user-scope
// catch-all does not count: it is not this project's memory.
func hasAutoMemoryDir(dir string) bool {
	// Stop below $HOME: $HOME/.claude is the default profile's user-scope settings,
	// where a catch-all autoMemoryDirectory would otherwise count for every project.
	home, _ := os.UserHomeDir()
	for d := filepath.Clean(dir); d != home; d = filepath.Dir(d) {
		for _, f := range []string{"settings.local.json", "settings.json"} {
			if v, ok := load(filepath.Join(d, ".claude", f))["autoMemoryDirectory"]; ok && scalar(v) != "" {
				return true
			}
		}
		if parent := filepath.Dir(d); parent == d {
			return false
		}
	}
	return false
}

// warnUnmigratedMemory warns when moving a topic would leave its project's auto memory
// behind. Memory no longer travels with a topic: it belongs in the shared memory repo,
// which every profile reads through autoMemoryDirectory. A project that is not yet
// configured still reads <profile>/projects/<folder>/memory, which the destination
// profile cannot see. extra are further project folders (where its transcripts live).
func warnUnmigratedMemory(configDir, workDir string, extra []string) {
	if workDir == "" || hasAutoMemoryDir(workDir) {
		return
	}
	seen := map[string]bool{}
	folders := append([]string{projectFolderOf(workDir)}, extra...)
	// Claude Code keys memory by the repository, not the directory a session started
	// in: a topic in a subdirectory or a worktree has its memory under the repo root's
	// folder. Check the top level and the main checkout (for a worktree) too.
	if top, err := exec.Command("git", "-C", workDir, "rev-parse", "--show-toplevel").Output(); err == nil {
		folders = append(folders, projectFolderOf(strings.TrimSpace(string(top))))
	}
	if common, err := exec.Command("git", "-C", workDir, "rev-parse", "--path-format=absolute", "--git-common-dir").Output(); err == nil {
		folders = append(folders, projectFolderOf(filepath.Dir(strings.TrimSpace(string(common)))))
	}
	for _, f := range folders {
		if seen[f] {
			continue
		}
		seen[f] = true
		mem := filepath.Join(configDir, "projects", f, "memory")
		if entries, err := os.ReadDir(mem); err == nil && len(entries) > 0 {
			fmt.Fprintf(os.Stderr, "  WARNING: memory: %s holds project memory that will NOT move.\n", mem)
			fmt.Fprintf(os.Stderr, "           %s has no autoMemoryDirectory yet. Merge that memory into\n", workDir)
			fmt.Fprintf(os.Stderr, "           %s/projects/<project>/ and point the project at it.\n", memorySyncRepo(""))
		}
	}
}
