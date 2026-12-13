# daemon-wait-fast.sh

This ordinary hosted row runs the response matrix, retry/contact/boot tests, contract fixtures and focused Go health, bridge, supervision, API and advertised-probe tests.
It then runs `TestClaudeDaemonWaitSurvivesMCPIdleBound`, the log reader tests and captured-source CLI smoke, and `^TestR1RigDaemonAPIProxySmokeLive$`.
The real rig exercises the proxy and late boot with head plugins and pinned Oh My Pi on a scripted model.
Each Oh My Pi and Claude adapter test file runs in its own Bun process so module mocks cannot affect another file.
The per-process timeouts and row-deadline preload remain enabled.
Reader tests and the captured-source CLI smoke are mandatory.
A missing reader file fails the row instead of skipping that coverage.

```sh
DAEMON_WAIT_FAST_EVIDENCE_DIR="$EVIDENCE_DIR" bash scripts/e2e/daemon-wait-fast.sh
```

Use the [shared prerequisites and listener inputs](lib/daemon-wait-row.md).
When `LEGION_TEST_CLAUDE` is absent, the entry installs `.claude-code-pin` with `bun add --exact --no-save` beneath its private scratch directory.
It never installs Claude into home or a shared system directory.
Each held MCP call stays silent for 35 seconds so the pinned CLI's 30-second idle scan can act.
The short idle and explicit overall controls must cut that call; the generated idle bound must let it finish.
The captured-source CLI smoke expects `UNKNOWN` and exit 2 for incomplete pages, not a production-week pass.

The rig driver guard is 45m and the hosted job guard is 90m.
`--smoke` is accepted, but the focused tests and existing short rig still run.
Unknown arguments exit 2.
Evidence includes separate TypeScript, Go, Claude and reader logs, with rig evidence in `rig/` and CLI evidence in `reader-cli/`.
