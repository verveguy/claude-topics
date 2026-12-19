---
title: Memory sync
description: Keep a shared Claude memory repo committed and in step across machines.
---

Claude Code's auto memory can live in one git repo shared by every profile and machine,
with each project pointing at its folder through `autoMemoryDirectory`. Sessions write
memory files into that repo, but nothing commits them. `topic memory-sync` does:

```bash
topic memory-sync            # ~/dev/memory, or $TOPIC_MEMORY_REPO
topic memory-sync --repo ~/dev/memory -v
```

Each run:

1. stages and commits whatever changed under `projects/` and `user/` (only there: anything
   else in the repo is a human's to commit), as `sync: <host> <time>`;
2. pulls with `git pull --rebase --autostash`;
3. pushes, if there is anything to push.

## The agent

It runs from one launchd agent **per machine**, not per profile: memory belongs to you,
and every profile reads the same repo.

```bash
./install.sh --memory-sync               # install, or refresh after a rebuild
./install.sh --memory-sync --uninstall
TOPIC_MEMORY_REPO=~/elsewhere ./install.sh --memory-sync
```

The agent is `io.github.verveguy.claude-memory-sync`. It runs at login and every five
minutes, and logs to `~/Library/Logs/claude-memory-sync.log`. A run that changes nothing
logs nothing.

## Why it is a `topic` command

A repo on an external volume sits behind macOS's Removable Volumes gate, and a launchd job
that touches it raises a permission prompt naming whatever binary did the touching. A shell
script would make that `sh`, and the prompt would keep coming back. `topic` is the
[signed binary on the internal disk](/claude-topics/running/signing) that already holds the
grant, and the git it starts is covered by it. Git authenticates over SSH in batch mode, so
it must manage without an interactive agent: a key that needs a passphrase makes the push
fail, and the failure is logged.

## When it stops

It never force-pushes and never resets.

- **A conflict.** If the rebase conflicts, it is aborted and the local commits are kept.
  Nothing is pushed, and the log says so with `***`. Resolve it by hand with
  `git -C ~/dev/memory pull --rebase`. Until then each run tries again and stops again.
- **Local edits that clash with the pull.** Uncommitted changes outside `projects/` and
  `user/` are set aside for the pull and put back after it. If putting them back conflicts,
  git leaves conflict markers and keeps the changes in `git stash list`. The sync stops
  without pushing, and refuses to run while any file is still conflicted, so the markers
  are never committed.
- **Standing problems** are logged once, not every five minutes, and a line saying they are
  `resolved` follows when they clear. These are an unmounted volume or a missing repo
  (normal, quiet), a rebase or merge a human has in progress, a detached HEAD, a branch with
  no upstream, and being offline.
- **Overlap.** Runs take a lock, so a slow run is never joined by a second one.

## Moving topics

[`topic move`](/claude-topics/topics/profiles) does not carry project memory. Memory in the
shared repo needs no carrying, because every profile already reads it. If the source profile
still holds a non-empty `<profile>/projects/<folder>/memory` for the topic's directory, and that
directory sets no `autoMemoryDirectory`, `move` warns that the memory will be left behind and
should be merged into the shared repo.
