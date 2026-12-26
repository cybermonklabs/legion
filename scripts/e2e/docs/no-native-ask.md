# Native ask

`bash scripts/e2e/no-native-ask.sh` starts the local Dispatch stack and runs the pinned Oh My Pi, Claude Code and Codex runtimes against loopback model fixtures.
The model issues a native question, receives its result, runs `dispatch ask` from the runtime's shell tool, and finishes the turn.
The driver reads the local Inbox for the question issued by that shell command.
An optional argument of `pi`, `claude` or `codex` runs one runtime.

Use a build job at the commit under test, run `bun install --frozen-lockfile`, and point `LEGION_TEST_PG_DSN` at the job's private PostgreSQL server with `vector` and preloaded `pg_textsearch`.
Supply the pinned Oh My Pi executable as `LEGION_TEST_OMP`.
The script installs Claude Code and Codex at the repository's pins and uses the job's `tmux` for the interactive cases.
`LEGION_TEST_CLAUDE` can supply an installed executable of the pinned version.
The driver writes its evidence beneath `NO_NATIVE_ASK_OUT` when set, or beneath `TMPDIR`.

- Oh My Pi reads the model request and the native question result, and records the question through the runtime's remote procedure call interface.
  The offer control removes the tool filter from the packed extension while retaining the call guard.
  The call guard cases restore `ask` to the active list in both runs, and the control removes only the call guard.

- Managed Claude Code runs the launcher's argument vector both with a bridge subprocess and in a tmux pane.
  A tap reads Claude Code's init event and tool control requests before the bridge handles them, and the model fixture records the offered tools and the ask call's result.
  In the `-p` stream mode the bridge runs, Claude Code 2.1.311 refuses `AskUserQuestion` for the whole session by itself, so these cases require that refusal and have no launcher-flag control.
  A separate interactive Claude Code pane exercises the plugin's hook and native dialog, with only its `PreToolUse` entry removed in the control, and shows the dialog with Dispatch disabled.

- Codex starts with `dispatch codex` in a tmux pane and records the terminal-to-host and host-to-app-server traffic on Unix sockets.
  The driver reads tool declarations and call results in ordinary Responses requests and in Responses Lite `additional_tools` items.
  Every served turn must make a model request with an ordinary tool and keep all three native question and message tools out of its inventory.
  The driver reads the terminal, the Dispatch live-view stream, the Inbox and the recorded take for sent messages.
  It compares the launcher's catalog with `codex debug models` and the full model picker, including hidden models, with plain Codex.

- Each managed configuration case runs in its own Linux mount namespace with its fixture directory bound to `/etc/codex`.
  The Codex build job needs unprivileged user and mount namespaces and OverlayFS support.
  On the ordinary build service, run the 22 managed cases in separate pods with a writable `emptyDir` mounted at `/etc/codex`. Run the other 54 in a pod without that mount.
  `bun scripts/e2e/lib/no-native-ask-codex-shards.ts list` prints the shard names and their assigned cases. Set `NO_NATIVE_ASK_CODEX_SHARD` to the shard name inside the build command and run `bash scripts/e2e/no-native-ask.sh codex`.
  Save each build service pod log as `<shard>.pod.log`. Run `bun scripts/e2e/lib/no-native-ask-codex-shards.ts aggregate <commit> <pod-log-directory>` on all 23 logs.
  The aggregate requires a report from each pod, one result per case, and matching inspection counts from the live and archived hook checks. Either hook check fails the proof if it finds an abort.
  Hosted panes use the backend wire for hook inspection, untapped panes use their complete terminal transcripts, and Codex exec uses its combined output log.
  The cloud policy cases use a loopback HTTPS configuration server and run alongside the other cases while the pinned Codex app server waits for its background refresh.
  Queue checks read the native `queue_1.sqlite` while the session is running and compare the queue rows with the marked inputs and delivery records.
  Negative controls change the targeted input at the recorded protocol boundary or build a private copy of the targeted launcher or plugin bundle.
  The managed side-question case changes the policy after the host's preflight at the side executable's entry and requires a failed Dispatch delivery with the refusal line and zero model requests.
  A control removes only the side app server's post-fork check and reads the restored native tools in that fork's own model requests.
  The cold-resume admission case changes managed policy while the mark reads `checking` and verifies that Dispatch stays refused before the load, after the change, and after the native thread resumes.
  The managed restart case stops the original app server with a real Send waiting for its native queue write. It resumes the same thread through `dispatch codex resume` and checks the native take, Send card and person's Inbox. Its control removes the restarted host's native queue handover.

Oh My Pi and interactive Claude Code also run with Dispatch disabled and must show the question at their native boundary.
Plain Codex runs in Plan mode and must show the native question while refusing Dispatch calls.
A negative control passes the driver only when the missing guard has the expected observable effect.
A startup error, missing tool result or unexpected runtime failure fails the proof.

The Codex summary counts the two protected resume cases as separate native and Dispatch disposition results. The `-native` cases still run the terminal, queue and take checks. The original names report the blocked Dispatch disposition assertions with the issue link.
The requirements catalog case runs on every attempt. It remains open on success or on the observed zero-duration shell crash after both Dispatch tool refusals. Other outcomes fail the case.
