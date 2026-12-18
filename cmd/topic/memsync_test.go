package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// memoryFixture builds a bare "GitHub" remote and two clones of it, as two machines.
func memoryFixture(t *testing.T) (remote, a, b string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	gcfg := filepath.Join(root, "gitconfig")
	os.WriteFile(gcfg, []byte("[user]\n\tname = Test\n\temail = test@example.com\n[init]\n\tdefaultBranch = main\n"), 0o644)
	t.Setenv("GIT_CONFIG_GLOBAL", gcfg)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("TOPIC_MEMORY_SYNC_STATE", filepath.Join(root, "state"))
	t.Setenv("TOPIC_MEMORY_REPO", "")

	remote = filepath.Join(root, "remote.git")
	run(t, root, "git", "init", "-q", "--bare", remote)
	seed := filepath.Join(root, "seed")
	run(t, root, "git", "clone", "-q", remote, seed)
	write(t, filepath.Join(seed, "projects", "p", "MEMORY.md"), "- one\n")
	write(t, filepath.Join(seed, "README.md"), "readme\n")
	run(t, seed, "git", "add", "-A")
	run(t, seed, "git", "commit", "-q", "-m", "seed")
	run(t, seed, "git", "push", "-q", "origin", "HEAD:main")

	a, b = filepath.Join(root, "a"), filepath.Join(root, "b")
	run(t, root, "git", "clone", "-q", remote, a)
	run(t, root, "git", "clone", "-q", remote, b)
	return remote, a, b
}

func run(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMemorySyncCommitsPullsAndPushes(t *testing.T) {
	remote, a, b := memoryFixture(t)

	write(t, filepath.Join(a, "projects", "p", "new.md"), "from a\n")
	write(t, filepath.Join(a, "README.md"), "a human's edit\n") // not ours to commit
	if err := cmdMemorySync([]string{"--repo", a}); err != nil {
		t.Fatal(err)
	}
	if got := run(t, a, "git", "status", "--porcelain"); got != "M README.md" {
		t.Errorf("only README should be left dirty, got %q", got)
	}
	if msg := run(t, remote, "git", "log", "-1", "--format=%s"); !strings.HasPrefix(msg, "sync: ") {
		t.Errorf("remote head = %q, want a sync commit", msg)
	}

	// Machine b has its own change; syncing it rebases onto a's and pushes.
	write(t, filepath.Join(b, "user", "CLAUDE.md"), "from b\n")
	if err := cmdMemorySync([]string{"--repo", b}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b, "projects", "p", "new.md")); err != nil {
		t.Error("b did not pull a's commit")
	}
	if n := run(t, remote, "git", "rev-list", "--count", "HEAD"); n != "3" {
		t.Errorf("remote has %s commits, want 3 (seed, a, b)", n)
	}

	// Nothing changed: a no-op, no empty commit.
	before := run(t, b, "git", "rev-parse", "HEAD")
	if err := cmdMemorySync([]string{"--repo", b}); err != nil {
		t.Fatal(err)
	}
	if after := run(t, b, "git", "rev-parse", "HEAD"); after != before {
		t.Error("a no-op sync made a commit")
	}
}

func TestMemorySyncConflictAbortsAndNeverForces(t *testing.T) {
	remote, a, b := memoryFixture(t)
	memFile := filepath.Join("projects", "p", "MEMORY.md")

	write(t, filepath.Join(a, memFile), "- from a\n")
	if err := cmdMemorySync([]string{"--repo", a}); err != nil {
		t.Fatal(err)
	}
	remoteHead := run(t, remote, "git", "rev-parse", "HEAD")

	write(t, filepath.Join(b, memFile), "- from b\n")
	if err := cmdMemorySync([]string{"--repo", b}); err == nil {
		t.Fatal("a conflicting sync should report an error")
	}
	if got := run(t, remote, "git", "rev-parse", "HEAD"); got != remoteHead {
		t.Error("the remote moved: a conflicting sync pushed")
	}
	if _, err := os.Stat(filepath.Join(b, ".git", "rebase-merge")); err == nil {
		t.Error("rebase left in progress; it should have been aborted")
	}
	if got, _ := os.ReadFile(filepath.Join(b, memFile)); string(got) != "- from b\n" {
		t.Errorf("b's local change was lost: %q", got)
	}
	if msg := run(t, b, "git", "log", "-1", "--format=%s"); !strings.HasPrefix(msg, "sync: ") {
		t.Errorf("b's local commit is gone: head is %q", msg)
	}
}

func TestMemorySyncMissingRepoIsQuiet(t *testing.T) {
	memoryFixture(t)
	if err := cmdMemorySync([]string{"--repo", filepath.Join(t.TempDir(), "not-mounted")}); err != nil {
		t.Fatalf("a missing repo should exit cleanly, got %v", err)
	}
}

func TestProjectFolderOf(t *testing.T) {
	if got := projectFolderOf("/Users/x/dev/.scratch/claude-topics"); got != "-Users-x-dev--scratch-claude-topics" {
		t.Errorf("got %q", got)
	}
}

func TestHasAutoMemoryDir(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "repo", "sub")
	os.MkdirAll(sub, 0o755)
	if hasAutoMemoryDir(sub) {
		t.Fatal("nothing configured yet")
	}
	write(t, filepath.Join(root, "repo", ".claude", "settings.local.json"), `{"autoMemoryDirectory": "~/dev/memory/projects/repo"}`)
	if !hasAutoMemoryDir(sub) {
		t.Error("a setting in an ancestor's .claude should count")
	}
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, _ := os.Pipe()
	old := os.Stderr
	os.Stderr = w
	fn()
	w.Close()
	os.Stderr = old
	b, _ := io.ReadAll(r)
	return string(b)
}

func TestMoveWarnsAboutUnmigratedMemory(t *testing.T) {
	cfg, work := t.TempDir(), t.TempDir()
	mem := filepath.Join(cfg, "projects", projectFolderOf(work), "memory")

	os.MkdirAll(mem, 0o755)
	if out := captureStderr(t, func() { warnUnmigratedMemory(cfg, work, nil) }); out != "" {
		t.Errorf("an empty memory dir needs no warning, got %q", out)
	}
	write(t, filepath.Join(mem, "MEMORY.md"), "- x\n")
	if out := captureStderr(t, func() { warnUnmigratedMemory(cfg, work, nil) }); !strings.Contains(out, "will NOT move") {
		t.Errorf("want a warning, got %q", out)
	}
	write(t, filepath.Join(work, ".claude", "settings.local.json"), `{"autoMemoryDirectory": "~/dev/memory/projects/w"}`)
	if out := captureStderr(t, func() { warnUnmigratedMemory(cfg, work, nil) }); out != "" {
		t.Errorf("a configured project needs no warning, got %q", out)
	}
}
