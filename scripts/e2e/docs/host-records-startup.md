# host-records-startup

`host-records-startup.sh` selects one host's local start schedule in the [relay driver](host-records-relay.md#local-keeper-startup-check).
Run it in an issue pod before a scratch push and on the scratch runner before the image build.
It needs no Docker, kind, Kubernetes or model credential.

```sh
bash scripts/e2e/host-records-startup.sh --evidence-dir /work/out/host-records-startup
```

Set `LEGION_TEST_PG_DSN` to an isolated loopback PostgreSQL server with pgvector.
The checked-out frozen Bun workspace and the [relay driver's prerequisites](host-records-relay.md#run-one-schedule) must be present.
The evidence directory must be new or empty and outside the checkout.
`HOST_RECORDS_PREBUILT_DIR` can provide source-matched service executables through the existing stack helper.
Harness installation and production plugin packing still use the driver's own paths.

`--host` names the host whose start the wrapper checks, `claude` where it is left out.
Codex has no start schedule, so the wrapper refuses it.
The wrapper fixes placement to `local` and case to `startup`, and does not define another proof implementation.
`HOST_RECORDS_VALIDATE_ONLY=1` checks the selector without starting services.
Only the model provider is scripted.

- **Claude Code, `keeper-message`:** the production launcher and keeper are real.
  The schedule checks a rejected keeper request, exactly one eligible SQL transcript row, exactly one SQL completion and `done` after both saves.

- **Oh My Pi, `waiting-mail`:** a stopped session comes back to mail that waited for it.
  The [schedule](lib/host-records-pi-startup.md) checks that this start takes at most 10 seconds longer than one with no mail, and that each message shows once.

The [scenario helper](lib/host-records-scenarios.md) describes the held production boundaries.
Evidence includes source identity, install and packaging logs, process output, launcher frames and local and SQL captures.
The stack deletes only its own databases and processes.
Exit 0 means the selected proof passed, exit 1 means failure, and exit 2 means a refused prerequisite or invalid arguments.
