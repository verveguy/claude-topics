package main

// topic — pick up / put down / fork / hand off long-running Claude Code "topics".
//
// The front door. Everything it needs about the environment is derived here, once, so
// the command implementations are pure functions of their arguments and can be driven
// directly in tests.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const usageText = `topic — pick up / put down / hand off long-running Claude Code "topics".

A TOPIC is a stable name ("Fantasy Economics") that outlives any single Claude
session. The session underneath gets recycled; the topic name does not. That is
what makes hand-off possible.

  topic up   "<name>" [dir]   Pick up: resume the topic's session, or start one.
                              --seed-from <file> starts a NEW topic from a brief.
                              --claim takes over an adopted session once you have
                              exited the original (see adopt).
                              -- <claude args...> records extra claude arguments
                              that every launch of this topic adds (see set-args).
  topic down "<name>"         Put down: terminate the session, stay resumable.
  topic down-all              Put every live topic in this profile down. Skips the
                              calling session unless --include-self. --dry-run.
                              --remember marks them for cycle up to restore.
  topic list [--all]          Show every topic: UP, ADOPTED (running outside
                              tmux) or down. Alias: ls.
                              --all crosses every profile on the machine.
  topic status "<name>"       Detail for one topic.
  topic ui                    Browse topics: a list grouped by working directory on
                              the left, the selected topic's tmux session on the
                              right. Enter picks up a down topic. Own tmux server,
                              prefix C-a; C-a h / C-a l switch panes, C-a d detaches.
                              Uses fzf if installed, else a numbered menu.
                              --no-attach builds the layout without attaching.
                              --add-session "<name or glob>" also lists matching
                              non-topic tmux sessions, e.g. "fabrik*".
                              --remove-session "<name or glob>" takes one back out.
                              Each launch is its own instance: --list shows them,
                              --attach [ID] reattaches, --quit [ID] closes one and
                              --quit --all closes every one. C-a q closes the one
                              you are in; topics keep running.
  topic set-args "<name>" -- <claude args...>  |  --clear
                              Replace (or clear) the extra claude arguments every
                              launch of this topic adds — up, handoff, fork, move,
                              rename. For per-process flags such as MCP channel
                              pushes (Fabrik): -- --dangerously-load-development-
                              channels server:fabrik. Applies from the next launch.
  topic forget "<name>"       Stop tracking a topic (keeps handoff docs; --purge
                              removes them). The session itself is untouched.
  topic prune                 Show topics that are truly dead — down, with no
                              transcript left to resume. --yes (-y) removes them;
                              --purge removes their handoff docs too.
  topic adopt "<name>"        Track a session topic did not launch — live (via
                              <profile>/sessions/<pid>.json) or merely resumable
                              (via its transcript title). --pid / --dir / --title
                              disambiguate; --session-id <uuid> names one directly;
                              --probe <token> [--exclude <uuid>] handles a running
                              but unnamed session. --dry-run shows what it would
                              adopt, changing nothing.

  topic handoff-path "<name>" Print where the handoff doc must be written.
  topic handoff-swap "<name>" [doc]
                              Retire the old session, start a fresh one seeded
                              with the handoff doc (default: the newest), same
                              topic name. --focus "<text>" says what to start on.

  topic fork-path "<new>"     Print where the fork brief must be written.
  topic fork "<new>" [dir]    Split a thread into its own topic, seeded with that
                              brief (or --brief <file>). --from "<parent>"
                              defaults to the calling topic; the directory
                              defaults to the parent's.
                              Inherits the parent's claude args unless
                              --no-inherit-args, or -- <claude args...> replaces them.
  topic whoami                Name the topic the caller is sitting in.

  topic profiles              Every Claude Code profile, and its topic count.
  topic move "<name>" --to <profile>
                              Move a topic — registry, docs, and transcripts — into
                              another profile. A live topic is put down and brought
                              back up on the far side (--stay-down to leave it down).
                              --copy leaves the original, --dry-run shows the plan.
                              --carry-approvals copies your trust / external-import
                              answers for its directory into the destination;
                              --force moves without them and leaves it down.
                              --keep-bridge keeps its Remote Control identity.

  topic rename "<old>" "<new>"
                              Rename a topic everywhere: registry, tmux, peer name,
                              Claude UI name, and transcript title. --dry-run.
  topic rebridge "<name>"|--all [--down-only] [--dry-run]
                              Drop a session's recorded Remote Control bridge so the
                              next launch registers a fresh one — under the current
                              profile's account, named after the topic.

  topic restore ["<name>"...] Bring back the topics a reboot or crash took down:
                              those recorded as up whose session is not running.
                              A session that exits by itself (/exit) is recorded
                              as exited, so it is not brought back. --dry-run lists
                              them, --discard marks them down instead,
                              --all-profiles covers every profile. From inside a
                              topic (the Dispatcher) it runs in the background.

  topic cycle down | up | profiles  [--dry-run]
                              Take every profile's topics and daemons down cleanly,
                              and bring them back — agents included. Two verbs,
                              because the point is what you do in between (log
                              in/out, upgrade). cycle up restores the topics cycle
                              down put down. "Every profile" is every profile with
                              an installed agent: cycle profiles lists them.
  topic ensure-dispatcher     Start the Dispatcher topic if it is not up, and restart
                              this profile's registered daemons that are down.
                              (Run by launchd at login and every 5 minutes.)
  topic ensure-daemons        Just the daemon half of ensure-dispatcher: restart any
                              of this profile's registered daemons that are down.
  topic daemons               List this profile's daemons (<config dir>/daemons.json):
                              long-running non-topic processes in their own tmux
                              sessions (Fabrik engines, Pruefer), and their state.
  topic daemon add "<name>" <dir> <command...>
                              Register a daemon: its tmux session name, directory, and
                              the command typed into its shell to start it.
  topic daemon stop|start|remove "<name>"
                              Stop on purpose (the keeper then leaves it down), start
                              again, or drop it from the registry.
  topic slack setup|link|unlink|status
                              Chat with topics from Slack, one channel per topic.
                              setup once, then: topic slack link "<name>" <channel>.
                              A message to a down topic can start it (reply up).
  topic auth-status [--test-slack-dm]
                              When each Claude login ends: every profile with an
                              agent, plus the remote hosts in each profile's
                              topics/auth-hosts.json. Sign-ins end on a fixed date;
                              the keeper warns the Dispatcher 5 days ahead,
                              and DMs the Slack owners if the bridge is set up.
                              --test-slack-dm sends them one test warning.
  topic relogin <profile|host> [--code <code> | --cancel]
                              Sign a profile or host in again. Prints the sign-in
                              URL; finish with --code and the code the page shows
                              (asked for directly when run in a terminal).
  topic memory-sync           Commit, pull and push the shared Claude memory repo
                              (~/dev/memory, or --repo / $TOPIC_MEMORY_REPO). Run by
                              a machine-wide launchd agent every 5 minutes
                              (./install.sh --memory-sync). Never forces: a conflict
                              is aborted and logged for a human. -v says more.
  topic doctor                Whether this binary can hold a macOS permission
                              decision — run it if a dialog keeps naming ` + "`topic`" + `.

Each topic is backed by a stable session UUID, so ` + "`" + `up` + "`" + ` is a lossless --resume.
Every session is started with BOTH --remote-control "<name>" and --name "<name>".
Both are required and they do different jobs:
  --remote-control  makes the session reachable from claude.ai / your phone
  --name            sets the display name other Claude sessions see in
                    ListAgents (without it a local session advertises itself
                    as an auto-derived "<dir>-<hash>" and is unaddressable
                    by topic name — verified 2026-08-08)

Every session also gets CLAUDE_TOPIC=<name> in its environment, so the MCP servers
it starts can tell which topic they serve (e.g. a stable channel subscriber name).

Singleton: at most one live session per topic, enforced by an exact-match tmux
check plus an atomic lock. Starting a topic that is already up is a no-op.

PROFILES: honours CLAUDE_CONFIG_DIR, exactly as ` + "`" + `claude` + "`" + ` does. Every path — the
topic registry, session records, transcripts — comes from it, sessions are launched
with it, and non-default profiles get their tmux sessions namespaced so two
profiles cannot fight over one topic name. Set it per shell to manage a profile:
  CLAUDE_CONFIG_DIR=~/.claude-work topic list
`

// profile derives everything that depends on WHICH Claude Code profile is active.
type profile struct {
	configDir  string // CLAUDE_CONFIG_DIR, or ~/.claude
	topicsRoot string // CLAUDE_TOPICS_ROOT, or <configDir>/topics
	dispatcher string // this profile's Dispatcher topic name
}

func activeProfile() profile {
	home, _ := os.UserHomeDir()
	// Honour exactly the variable `claude` reads: topic must look at the same
	// sessions, transcripts and registry as the claude it is driving.
	configDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if configDir == "" {
		configDir = filepath.Join(home, ".claude")
	}
	topicsRoot := os.Getenv("CLAUDE_TOPICS_ROOT")
	if topicsRoot == "" {
		topicsRoot = filepath.Join(configDir, "topics")
	}
	// Each profile runs its own Dispatcher, so their names must differ — otherwise
	// they collide as topic names, as Remote Control names, and in the tmux list.
	dispatcher := os.Getenv("CLAUDE_DISPATCHER_NAME")
	if dispatcher == "" {
		dispatcher = "Dispatcher"
		if tag := profileTag(configDir); tag != "" {
			dispatcher = fmt.Sprintf("Dispatcher (%s)", tag)
		}
	}
	return profile{configDir, topicsRoot, dispatcher}
}

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usageText)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	p := activeProfile()

	// withProfile appends the profile the command should act on. Commands take it as
	// arguments rather than reading the environment, so tests can drive them directly.
	withProfile := func(a []string) []string { return append(a, p.configDir, p.topicsRoot) }

	// `topic up --help` must explain `up`, not start a topic called "--help". Checked
	// before dispatch so no command ever sees the flag as a name.
	if wantsHelp(cmd, args) {
		fmt.Print(commandHelp(cmd))
		return
	}

	// The registry is keyed by slug, so "org-rationalization" or "org rationalization"
	// find the record for "Org Rationalization" — but tmux sessions, peer names and the
	// Remote Control name all use the display name. A command that carried the typed
	// spelling on found no tmux session and called a live topic down. So once the record
	// is found, these commands work with the name it stores. (restore matches by slug,
	// and slack link/unlink canonicalise inside linkTopic and slackUnlinkTopic.)
	switch cmd {
	case "up", "down", "set-args", "status", "forget", "adopt", "move", "rename", "rebridge", "handoff-swap":
		// The name is the first positional, which flags may precede (`forget --purge x`,
		// `move --to work x`): skip them, and the values of those that take one.
		if i := firstPositional(args); i >= 0 {
			args = append(append([]string{}, args[:i]...), append([]string{canonicalName(p.topicsRoot, args[i])}, args[i+1:]...)...)
		}
	}
	if cmd == "fork" {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--" {
				break
			}
			if args[i] == "--from" {
				args[i+1] = canonicalName(p.topicsRoot, args[i+1])
			}
		}
	}

	var err error
	switch cmd {
	case "", "-h", "--help", "help":
		if len(args) > 0 {
			fmt.Print(commandHelp(args[0])) // `topic help up`
			return
		}
		fmt.Print(usageText)
		return

	// ---- topics ----------------------------------------------------------------
	case "up":
		warnIfUnsigned()
		err = cmdUp(withProfile(args))
	case "down":
		err = cmdDown(withProfile(requireName(args, `topic down "<name>"`)))
	case "down-all":
		err = cmdDownAll(withProfile(args))
	case "list", "ls":
		err = cmdList(withProfile(args))
	case "set-args":
		err = cmdSetArgs(withProfile(requireName(args, `topic set-args "<name>" -- <claude args...> | --clear`)))
	case "status":
		err = cmdStatusCmd(withProfile(requireName(args, `topic status "<name>"`)))
	case "forget":
		err = cmdForget(withProfile(args))
	case "prune":
		err = cmdPrune(withProfile(args))
	case "adopt":
		err = cmdAdopt(withProfile(args))
	case "move":
		err = cmdMove(withProfile(args))
	case "rename":
		err = cmdRename(withProfile(args))
	case "rebridge":
		err = cmdRebridge(withProfile(args))
	case "whoami":
		err = cmdWhoami([]string{p.configDir, p.topicsRoot})
	case "profiles":
		err = cmdProfiles([]string{p.configDir})
	case "ui":
		err = cmdUI(args, p)

	// ---- documents and the sessions they seed -----------------------------------
	case "handoff-path":
		err = cmdPath(append([]string{"handoffs"}, append(requireName(args, `topic handoff-path "<name>"`), p.topicsRoot)...))
	case "fork-path":
		err = cmdPath(append([]string{"briefs"}, append(requireName(args, `topic fork-path "<new topic>"`), p.topicsRoot)...))
	case "handoff-swap":
		err = cmdHandoffSwap(withProfile(args))
	case "fork":
		err = cmdFork(withProfile(args))

	case "cycle":
		warnIfUnsigned()
		err = cmdCycle(args)
	case "restore":
		warnIfUnsigned()
		err = cmdRestore(withProfile(args))
	case "session-ended":
		err = cmdSessionEnded(args)
	case "slack":
		err = cmdSlack(withProfile(args))
	case "ensure-dispatcher":
		// The launchd path, and the one that creates the tmux server after a reboot —
		// so this is where an unsigned binary does its damage. The warning lands in
		// ~/Library/Logs/claude-dispatcher*.log, which is where you would look.
		warnIfUnsigned()
		err = cmdEnsureDispatcher([]string{p.dispatcher, p.configDir, p.topicsRoot})
	case "daemons":
		err = cmdDaemons([]string{p.configDir})
	case "ensure-daemons":
		ensureDaemons(p.configDir)
	case "daemon":
		err = cmdDaemon(append(args, p.configDir))
	case "doctor":
		err = cmdDoctor(args)
	case "auth-status":
		err = cmdAuthStatus(args)
	case "relogin":
		err = cmdRelogin(args)
	case "memory-sync":
		err = cmdMemorySync(args)

	// ---- low-level helpers, kept for debugging -----------------------------------
	case "get":
		err = cmdGet(args)
	case "set":
		err = cmdSet(args)
	case "sessions":
		err = cmdSessions(args)
	case "find-titled":
		err = cmdFindTitled(args)
	case "transcript-title":
		err = cmdTranscriptTitle(args)
	case "transcript-cwd":
		err = cmdTranscriptCwd(args)

	default:
		fail("unknown command: %s (try: topic --help)", cmd)
	}
	if err != nil {
		fail("%v", err)
	}
}

// flagsWithValue are the options, across the name-taking commands, whose next argument
// is their value rather than a positional.
var flagsWithValue = map[string]bool{
	"--to": true, "--seed-from": true, "--pid": true, "--dir": true, "--title": true,
	"--session-id": true, "--probe": true, "--exclude": true, "--focus": true,
	"--brief": true, "--from": true,
}

// firstPositional is the index of the first argument that is not a flag or a flag's
// value, or -1. Everything after `--` is claude's, never a name.
func firstPositional(args []string) int {
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--":
			return -1
		case flagsWithValue[a]:
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return i
		}
	}
	return -1
}

// canonicalName is the display name stored in the record a name resolves to, or the
// name as given when there is no such record (a topic about to be created).
func canonicalName(topicsRoot, name string) string {
	if stored := regGet(topicsRoot, name, "name"); stored != "" {
		return stored
	}
	return name
}

func isHelpFlag(a string) bool { return a == "-h" || a == "--help" }

// wantsHelp reports whether a subcommand was asked for help rather than run. A help
// flag anywhere among the arguments counts — `topic up "X" --help` too — except where
// arguments are free text: a daemon's command line (`daemon add <name> <dir> mytool
// --help`) and the low-level helpers, which take arbitrary values.
func wantsHelp(cmd string, args []string) bool {
	switch cmd {
	case "get", "set", "session-ended", "sessions", "find-titled", "transcript-title", "transcript-cwd":
		return len(args) > 0 && isHelpFlag(args[0])
	case "daemon":
		if len(args) > 3 {
			args = args[:3] // verb, name, dir; the rest is the daemon's own command
		}
	}
	for _, a := range args {
		if a == "--" {
			return false
		}
		if isHelpFlag(a) {
			return true
		}
	}
	return false
}

// commandHelp is the part of usageText describing one command: every entry that
// starts "  topic <cmd>", with its continuation lines. One source of truth, so the
// per-command help cannot drift from the overview. Commands the overview does not
// list (the low-level helpers) get the whole thing.
func commandHelp(cmd string) string {
	if cmd == "ls" {
		cmd = "list"
	}
	var b strings.Builder
	in := false
	for _, line := range strings.Split(usageText, "\n") {
		if strings.HasPrefix(line, "  topic ") {
			rest := strings.TrimPrefix(line, "  topic ")
			in = rest == cmd || strings.HasPrefix(rest, cmd+" ")
		} else if !strings.HasPrefix(line, "   ") {
			in = false // a blank line or prose ends the entry
		}
		if in {
			b.WriteString(line + "\n")
		}
	}
	if b.Len() == 0 {
		return usageText
	}
	return "usage:\n" + b.String() + "\nRun `topic --help` for the full overview.\n"
}

func requireName(args []string, usage string) []string {
	if len(args) == 0 || strings.HasPrefix(args[0], "--") {
		fail("usage: %s", usage)
	}
	return args
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "topic: "+format+"\n", a...)
	os.Exit(1)
}

func need(args []string, n int, usage string) {
	if len(args) < n {
		fail("usage: topic %s", usage)
	}
}
