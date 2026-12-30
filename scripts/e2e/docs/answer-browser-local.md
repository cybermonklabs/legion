# Stopped-answer browser fixture

Tools: `bash`, `bun`, `curl`, `ip`, `jq`, `python3`, `sha256sum`, `tar`.
Cases: `mention-positive`, `collaborator-positive`, `mention-wrong-destination`, `collaborator-wrong-destination`, `mention-wrong-conversation`, `collaborator-wrong-conversation`.

The fixture runs the Dispatch web app in Chromium against real Dispatch, the Envoy listener, Cipher, the Legion daemon, PostgreSQL, NATS JetStream, and the checkout's pinned Oh My Pi.
A local test token issuer supplies fixture identities to Cipher, one loopback HTTP stand-in answers Anthropic requests from the assistant message in the saved session, and another serves the example repository's GitHub metadata.
The test opens no connection to a deployed service and takes no App key or model credential.
The browser signs in as a fixture person through the local Dispatch server's trusted identity header.

The person selects the stopped tester in the closed issue's mention picker and submits a comment.
The driver reads the delivery to the tester's session, checks who wrote the marked reply, and expands that comment's thread to read the stored reply by its ID.
The second journey clicks the issue's Collaborators tab, follows the stopped tester's own row, and clicks Send on the resulting conversation page.
The driver matches a newly rendered reply to the marked answer saved with that message on the tester's conversation.
The exact expected saved marker is `A3-VIOLET-FINCH-17`.

Each journey also runs against the stopped reviewer, whose expected saved marker is `A3-AMBER-KITE-42`.
Those two runs must complete and fail the tester's destination, author and fact checks.
For the two source controls, the driver substitutes the reviewer's saved assistant message inside the tester's local session file, preserving the tester's session ID, role, file name and reply destination.
Each must complete with only the tester's fact check failing.
The driver restores the original fixture file and checks that answering leaves both saved transcripts unchanged.

Each case has 240 seconds from the browser's Send action to observing the matching stored and rendered reply, measured with the browser driver's monotonic clock.
The daemon must record four completed tester answer subprocesses and two completed reviewer answer subprocesses with six distinct questions.
A test-only hook reports and refuses any worker launch attempt.
The driver requires the daemon log to have no attempted or actual worker launch and rejects a planted launch line in that same log.

## Prepare the inputs

Build the binaries and dashboard with [answer-browser-build.sh](answer-browser-build.md).
Run the fixture from the extracted bundle's `fixture/` directory.
It holds the launcher and browser dependencies from the same checkout.
When running from the checkout without the prepared bundle, install its Bun and workspace dependencies with `bun install --frozen-lockfile` before entering the private network namespace.
Supply the Oh My Pi build named in `.omp-pin`, and PostgreSQL with both `vector` and `pg_textsearch` installed as in the daemon Go Job image.
The runner records the Oh My Pi version and binary digest.
Link the native executor's `gh`, `tmux`, and `jj` into the prepared `bin` directory without replacing any supplied binary.
The fixture installs the bundle's release packs for `pi-envoy` and `pi-legion`.

## Run on a native executor

The executor must permit the launcher to create a Linux network namespace and bring up its loopback interface.
Run the actual fixture under a non-root account inside it.
The standard `daemon-go-job.sh` container uses gVisor as a non-root user and provides the input build; use a native executor that can establish the namespace for the browser run.
The fixture exits before starting any service if an interface other than `lo` is up or if it sees a route to a non-loopback address.

Set `tree` to the absolute path to the prepared checkout, `bundle` to the extracted input directory, `pg_bin` to the PostgreSQL bin directory, `omp` to the pinned Oh My Pi binary, and `evidence` to a new writable path.
Set `scratch` to private scratch owned by the non-root run account and use a `PATH` with the checkout's pinned Bun first.
On a native Linux executor where the caller can create the fresh namespace, use the following command with that account's numeric UID and GID.

```sh
sudo unshare --net -- bash -c '
  ip link set dev lo up &&
  exec setpriv --reuid "$1" --regid "$2" --clear-groups --no-new-privs --bounding-set=-all \
    env -i "PATH=$3" "TMPDIR=$4" "PLAYWRIGHT_BROWSERS_PATH=$5/browsers" \
    bash "$6/scripts/e2e/answer-browser-local.sh" "$5/bin" "$7" "$8" "$5/web" "$9"
' bash "$(id -u)" "$(id -g)" "$PATH" "$scratch" "$bundle" "$tree" "$pg_bin" "$omp" "$evidence"
```

The evidence directory contains network and runtime identities, broker registrations, stopped session readbacks, daemon and service logs, and the six browser receipts and screenshots.
`browser/verdicts.json` records the elapsed time and the assertions rejected for each case.
The launcher stops the processes it started and prints the evidence directory and private scratch path.

## Run the parked-architect cases

Use the same disposable service inputs and fresh namespace.
Set `ANSWER_ARCHITECT_STORE` to `files` or `postgres` to select the saved conversation store.
In each namespace, run the launcher under the Linux child-process observer from the same checkout.

```sh
ANSWER_ARCHITECT_STORE="$store" python3 \
  "$tree/packages/daemon/internal/daemon/testdata/observe_answer_process.py" --served \
  /bin/bash "$tree/scripts/e2e/answer-browser-local.sh" \
  "$bundle/bin" "$pg_bin" "$omp" "$bundle/web" "$evidence"
```

Dispatch opens the original ask with the parked architect's broker credential.
The person replies to the ask after the daemon advertises the saved session as stopped.
The reader checks the daemon's retained Envoy hand-off and both stored Dispatch comments, using their server timestamps.
It checks the wrong-conversation case before the intended one and uses the same timestamp reader on an answer exactly 241 seconds after submission.
The process observer checks the answer subprocesses and rejects a separately started short-lived worker control.
