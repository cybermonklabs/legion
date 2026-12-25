# Native ask

`bash scripts/e2e/no-native-ask.sh` starts the local Dispatch stack and runs the pinned Oh My Pi, Claude Code and Codex runtimes against loopback model fixtures.
The model issues a native question, receives its result, runs `dispatch ask` from the runtime's shell tool, and finishes the turn.
The driver reads the local Inbox for the question issued by that shell command.
An optional argument of `pi`, `claude` or `codex` runs one runtime.

Use a build job at the commit under test, run `bun install --frozen-lockfile`, and point `LEGION_TEST_PG_DSN` at the job's private PostgreSQL server with `vector` and preloaded `pg_textsearch`.
Supply the pinned Oh My Pi executable as `LEGION_TEST_OMP`.
The script installs Claude Code and Codex at the repository's pins and uses the job's `tmux` for Claude Code.
`LEGION_TEST_CLAUDE` can supply an installed executable of the pinned version.
The driver writes its evidence beneath `NO_NATIVE_ASK_OUT` when set, or beneath `TMPDIR`.

- Oh My Pi reads the model request and the native question result, and records the question through the runtime's remote procedure call interface.
  The offer control removes the tool filter from the packed extension while retaining the call guard.
  The call guard cases restore `ask` to the active list in both runs, and the control removes only the call guard.

- Managed Claude Code runs the launcher's argument vector both with a bridge subprocess and in a tmux pane.
  A tap reads Claude Code's init event and tool control requests before the bridge handles them, and the model fixture records the offered tools and the ask call's result.
  In the `-p` stream mode the bridge runs, Claude Code 2.1.311 refuses `AskUserQuestion` for the whole session by itself, so these cases require that refusal and have no launcher-flag control.
  A separate interactive Claude Code pane exercises the plugin's hook and native dialog, with only its `PreToolUse` entry removed in the control, and shows the dialog with Dispatch disabled.

- Codex uses the shared app-server daemon for a thread start and resume, also starts one standalone stdio server, and runs both Plan and async question tools.
  The driver reads native `item/tool/requestUserInput` requests and async agent messages, and reads the hook's denial from the next model request.
  The controls remove the matching hook entry from a copy of the installed plugin.
  The trust case starts with an untrusted plugin, then trusts its hooks before the next turn on the same server and thread.

Each runtime also starts with Dispatch disabled and must surface its question at the same native boundary.
A negative control passes the driver only when the missing guard has the expected observable effect.
A startup error, missing tool result or unexpected runtime failure fails the proof.
