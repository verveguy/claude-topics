---
title: Logins and re-login
description: See when each Claude login ends, get warned before it does, and sign in again from a phone.
---

A Claude sign-in ends on a fixed date, about a month after it was made, and using the
session does not extend it. A long-lived token (`claude setup-token`) cannot hold Remote
Control, so every profile that runs topics needs signing in again each month. Miss one and
its sessions stay up but stop answering: the status bar says *Not logged in · Run /login*,
and Remote Control is off.

Not supported on Windows yet: these commands rely on a POSIX shell and tmux.

## When each one ends

```bash
topic auth-status
```

```
  work       you@work.com   ends between 2026-12-26 and 2026-12-29 (…)  (9 days)
  personal   you@home.com   ends between 2026-12-27 and 2026-12-30 (…)  (10 days)
  homebox    you@work.com   ends between 2027-01-11 and 2027-01-14 (…)  (25 days)
```

It covers every profile with an installed agent, plus any **remote hosts**. Claude Code gives
the end as a window, and `topic` counts from its first day. The date needs Claude Code
2.1.318 or later. An older one shows *end date unknown*, and is warned about only once it
reports the login as expired or signed out.

### Remote hosts

A machine that runs Claude on its own, such as a headless box with a control-plane session,
has a login too. List it in a profile's `topics/auth-hosts.json`:

```json
[
  {"name": "homebox", "ssh": "homebox", "user": "ops", "claude": "~/.local/bin/claude"},
  {"name": "winbox", "ssh": "winbox", "profile": ".claude-work", "shell": "powershell"}
]
```

`topic` reaches it with `ssh <ssh>` (in batch mode, so a key must work without a prompt).
With `user` set, it runs `sudo -n -u <user>` there, which needs passwordless sudo.
`claude` is the path on the host, and `~` means that user's home. `profile` is the Claude
config directory on the host, relative to its home (its `CLAUDE_CONFIG_DIR`). Leave it out for
the host's default. The host is checked along with the profile whose file lists it.

For a **Windows host**, whose ssh lands in PowerShell, set `"shell": "powershell"`. Commands
go as `powershell -EncodedCommand`, so nothing needs quoting. Windows has no tmux, so the
sign-in from `topic relogin winbox` waits in a local tmux session that runs `ssh -tt` to the
host. `user` (sudo) does not apply there.

## The warning

Once a day, the [keeper](/claude-topics/running/dispatcher) (`ensure-dispatcher`) reads its
profile's login and its hosts' logins. If one is within **5 days** of its window, or already
signed out, it types an alert into the profile's Dispatcher. The alert names the login and
the command that fixes it, and asks the Dispatcher to send you a push notification. It is
typed only when the Dispatcher is idle and its input box is empty: never into a running
turn, never over a draft. Otherwise it waits for a later sweep. The check logs one line per
login to the Dispatcher's log.

If the [Slack bridge](/claude-topics/slack/setup) is set up on the machine, the same check also
sends its allowed users a **Slack DM** directly, with the app's bot token. It goes once a day
while the warning lasts, and doesn't wait for the Dispatcher or the Slack hub. A Dispatcher's
own push notifications don't reach the phone while its terminal is active, so the DM is the
reliable channel. The DM names the login, when it ends, and what to tell the Dispatcher
(`relogin work`). It never carries a sign-in link or code. Replies in that DM don't reach the
Dispatcher, so send the request to the Dispatcher itself. It needs only the `im:write` scope
the bridge already has.

`topic auth-status --test-slack-dm` sends one DM, labelled as a test, showing what a warning
looks like.

## Signing in again

```bash
topic relogin work          # a profile, by tag
topic relogin homebox       # or a host
```

This runs `claude auth login` in a tmux session of its own (`topic-relogin-<name>`,
on the host for a host), prefilled with the account the target is signed in as now. It
prints the sign-in URL. Open it, sign in, and copy the code the page shows. In a terminal,
`relogin` asks for the code directly. Otherwise it waits for the code:

```bash
topic relogin work --code 'abc…#…xyz'    # the whole code, # included
topic relogin work --cancel
```

The code is pasted in through a tmux buffer, so its `#` reaches Claude intact. `relogin`
then checks that `claude auth login` succeeded and that `auth status` shows the target
signed in. A
rejected code is reported with what Claude said. After a profile signs in again, it names
any of its topics whose panes still say signed out.

The two halves are separate commands so that a Dispatcher can run the whole thing for you
from your phone: it sends you the URL, you sign in and send back the code, and it finishes.
You still do the signing in. The Dispatcher only relays the link and the code.

**Why not type `/login` into a session?** A profile's login is shared by all of its
sessions, so one sign-in covers them all. And typing into a live session risks landing in
the middle of a turn, or on top of something you were writing.
