# admission-signals.sh

`scripts/e2e/admission-signals.sh` builds and runs `TestAdmissionSignalsLive` through `lib/live-daemon-proof.sh`.
It uses the caller's isolated PostgreSQL test server and starts a private NATS server.
The driver changes runtime settings through the built `legion` CLI and records evidence under `ADMISSION_SIGNALS_EVIDENCE_DIR` when set.
The shared [live-daemon proof guide](lib/live-daemon-proof.md) describes prerequisites and invocation.

This preserved driver still exercises the older P0-exempt policy and uses Dispatch stand-ins.
It is not evidence for the current ordinary-new-run policy or for real Dispatch rank and Force start authorization.
The core signal tests exercise the amended policy separately.
