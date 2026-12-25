# daemon-inputs.ts

This counter counts, in the egress recorder's record of one single-node acceptance run, the daemon's Dispatch document reads and its engine GitHub reads.
[`single-node-acceptance.sh --scenario daemon-inputs`](single-node-acceptance.md) runs it with the recorder and the controls below; an operator can run it over any record the recorder wrote.

```sh
bun scripts/e2e/daemon-inputs.ts count --record FILE --out DIR [--control-document PATH --control-github PATH]
```

## The recorder

The recorder is `tools/egress-recorder`, one Go program on one loopback port, built from this checkout.
It is in the `tools` module because the build Job resolves a Go test's module through `go.work`.
It writes one JSON line per request to `--record`: `at`, `side` (`dispatch`, `github` or `other`), `client` (`daemon`, `other` or `unknown`), `method`, `host`, `path`, `status`, and `omit_diffs` on a request that asked `omit_diffs=true`.
It records no header, no body and no token, and of the query string it keeps only that one word: an event feed read without it carries the markdown of each document a version event names, so the counter reads it as a document read, while the rest of a query can hold an agent's own search words.

The daemon reaches it in two ways, because Go's `http.ProxyFromEnvironment` never proxies a loopback host and the rig's Dispatch is on loopback:

- Dispatch: the daemon's `dispatch_url` is the recorder, which passes each request in origin form to the rig's Dispatch.

- GitHub: the daemon's `HTTPS_PROXY` and `HTTP_PROXY` name the recorder, and its `SSL_CERT_FILE` is `trust.pem`, which holds the system roots and the certificate the recorder makes at its start; both files are in `--ca-dir`.
  The recorder opens a `CONNECT` to `github.com` or a host under it only for the daemon's own process: it answers with a certificate of its own for that host, reads each request inside, and passes it to GitHub.
  It passes every other `CONNECT` through unread and records it as one `CONNECT` line with no path.
  So a child the daemon runs, such as `git`, keeps its own TLS to GitHub, and its requests show as `CONNECT` lines of another process.

Each pane gets the daemon's Dispatch URL, so the recorder sees the agents' Dispatch requests too.
Each pane gets empty `HTTPS_PROXY` and `HTTP_PROXY` through `runtime.tmux.pane_env`, so its GitHub and model traffic does not pass the recorder.

The recorder names the process of each connection from `/proc`.
It finds the client's socket in `/proc/net/tcp` and `/proc/net/tcp6`, and the line's `client` is `daemon` when that socket is among the descriptors of the process `--client-pid-file` names, and `other` when it is not.
It waits up to 10 seconds for that file, and writes `unknown` when no file names a process or the descriptors cannot be read.
A record line it cannot write stops the recorder, so the daemon's requests fail rather than go unrecorded.

## The counts

- Dispatch document reads: the daemon's `GET` requests whose path matches a route of `documentReadRoutes`.
  Those are each `GET` route of `packages/envoy/internal/dispatch/api/route_*.go` with an `artifacts` segment (under `/api/v1/artifacts/` and `/api/v2/artifacts/`, and an issue's, a project's and a session's documents), and `/api/v1/me/reviews`.
  `notDocumentReadRoutes` lists, each with its reason, the other `GET` routes whose path names a document's parts (a version, blocks, reviews, text, a plan, a spec, checks, results, decisions or a gate) but answers no document version, such as the issue's checks and results, its decisions, and a comment's blocks, and each other route the daemon reads, such as the issue, its task workflow and `whoami`.
  The issue's events and the event log are among them, though an `artifact.version` or `artifact.human_edited` event carries a diff of a document's markdown.
  A daemon `GET` on a route in neither list makes the document count `UNKNOWN`, since the counter cannot say whether it read a document.
  `daemon-inputs.test.ts` fails when a `GET` route with an `artifacts` segment is not a document read, when a route that names such a part is in neither list, or when a listed route is no longer declared.

- Engine GitHub reads: each request the recorder read inside the daemon's GitHub connections, except the runtime's: `GET /repos/{owner}/{repo}`, installation token creation (`POST /app/installations/{id}/access_tokens`), and Git smart-HTTP `info/refs` and `git-upload-pack`.
  A write counts here too.

A request of another process counts in neither.

## The verdict

The first line is `daemon inputs: COUNTED` or `daemon inputs: UNKNOWN`, then each reason (`why:`), each count, and each counted request.
`verdict.json` in `--out` keeps what it decided.
The command exits 0 for `COUNTED`, 1 for `UNKNOWN`, and 2 when it cannot run.

A count reads `UNKNOWN`, never 0, when the instrument could not see:

- the record holds no request, or no record file is there;

- a line is no request record;

- the record holds no Dispatch request of the daemon's process, for the document reads, or no request read inside the daemon's GitHub connections, for the engine GitHub reads;

- the recorder could not name the process of a Dispatch or a GitHub request;

- the daemon's process made a Dispatch `GET` on a route in neither list, for the document reads;

- the daemon's process refused the recorder's certificate on a GitHub connection, which shows as a `CONNECT` line of the daemon's own with status 0.

With `--control-document PATH` and `--control-github PATH`, the verdict is also `UNKNOWN` unless exactly one counted document read has the first path and exactly one counted engine GitHub read has the second.

## Controls

`single-node-acceptance.sh --scenario daemon-inputs --expect two-merges --source <checkout>` runs the controls first, on the rig of the run:

1. It builds a control daemon from `--source` with `go build -overlay`: the overlay adds `daemon_inputs_control.go` to `packages/daemon/internal/daemon`, and a copy of its `daemon.go` whose `run` calls it first.
   That call makes, once, `GET <dispatch_url>/api/v1/artifacts/daemon-inputs-control-<word>/versions/1` with Go's default client, and `GET https://api.github.com/repos/<repository>/pulls/1` with the daemon's GitHub client once the daemon has installed that client's transport.
   A `--source` whose `daemon.go` holds no `func run(ctx context.Context, cfg config.Config, …)` is refused.

2. It starts a recorder and the control daemon through it, and waits up to 300 seconds for both planted paths in the record.
   The control daemon has a state directory and a database of its own, `daemon-inputs-control/state` in the work directory and `legion_control` beside the run's `legion`, so nothing it stores is the run's.
   It then stops the control daemon, its tmux server and the recorder, and counts `daemon-inputs/control.jsonl` with the two control flags.
   Any verdict but `COUNTED` fails the run: a run's zero stands only when the same rig counted each planted read as 1.

3. It starts a second recorder and the daemon of the run through it, runs `two-merges`, and counts `daemon-inputs/run.jsonl`.
   The daemon that `two-merges` restarts between its merges goes through the same recorder, which takes the new process as the daemon's.
   The scenario passes when `two-merges` passes, the count is `COUNTED`, and the daemon's Dispatch document reads are 0.
   The run's engine GitHub reads are printed and not judged.

## Evidence

`daemon-inputs/` in the evidence directory holds each record (`control.jsonl`, `run.jsonl`), each count (`control.txt`, `run.txt`) and each verdict (`control/verdict.json`, `run/verdict.json`).
`build-info.txt` names the control's binaries, and `logs/` holds the recorder's log (`egress_recorder.log`) and the control daemon's (`control_daemon.log`).
