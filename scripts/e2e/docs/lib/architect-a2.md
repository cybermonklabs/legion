# Architect A2 fixture and judge

Run `bash scripts/e2e/engine-cases.sh architect-a2 --source CHECKOUT` with the credentials the [single-node rig](../single-node-acceptance.md) takes.
Use a short private `TMPDIR`: the daemon binds `state/worker-stream.sock` inside a run directory below it, and the full Unix socket path must fit in 107 bytes on Linux.
Use `SINGLE_NODE_EVIDENCE_DIR` for a longer evidence path.
The case changes only a scratch Dispatch project and a runner-owned branch of the test repository, aside from the fixture's real merge into the test repository's `main`.
The driver writes a fresh marker to the implementer role file on the overlay branch.
It checks that the marker is absent from `main` before it creates that branch and at the tested merge commit.
It resolves a handle that names the overlay branch as its checkout base and requires the genuine brief, but neither the resolved prompt nor the implementer's report may contain the marker.

Dispatch uses a throwaway App and a loopback GitHub stand-in that reads only the smoke repository.
The implementer and merger use their own GitHub credentials for real writes, and the existing relay delivers the signed pull request events to the listener.

The driver holds the implementer's report until it has checked the resolved handle, observed the architect's wait, and matched two successful Dispatch decision requests to the only committed decision in the held work record.
It then holds the after-merge result until Dispatch has finalized the protected merge and refused a second verified close for the pending check.
The driver also waits for the merger to declare a short check deadline before it releases the file.
The judge matches that wait to a wake at or after its deadline and to the reporting merger attempt.
A failed wait names the attempt if the daemon recorded a running-receipt failure and PostgreSQL still has no receipt for that attempt or a replacement.

The judge joins requests, daemon state attempts, session facts, reports, obligations and decisions by their recorded identifiers, and checks that the bound pull request finalized after the merger request.
It requires the last close basis for the run to hold before `done` and runs against a copy with the required task terminal event removed first.
The scratch PostgreSQL audit retains committed legacy effects even if the daemon consumes their rows before close.
The judge requires the four A2 session intents and an actual A2 architect start.
It rejects legacy starts or tasks, idle releases, default steps, close work, design gates, armed phase reminders, and legacy notices other than the architect's first successful startup catch-up.
The driver separately reads the merged pull request, its `gate` check, the recorded after-merge result and the fixture file at the result's tested commit.
Read the output and scratch evidence before treating a failure as an agent failure: a source without the engine fact surface cannot prove these rows.
