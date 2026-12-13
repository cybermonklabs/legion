# privacy-github

`privacy-github` is a peer of the project-privacy process harness, not a check.

## Start and configuration

Build from `packages/envoy` with `go build -tags privacyharness -o "$work/privacy-github" ./cmd/privacy-github`, and run `"$work/privacy-github" --config "$work/github.json" --ready-file "$work/github-ready.json"`.
Both JSON paths belong outside the checkout, the configuration is mode `0600`, and the ready file must not exist.
The configuration has absolute `root`, `git`, `captures` and `ref_captures` paths, explicit `apps` and explicit `repositories`.
`captures` names `packages/envoy/internal/testprivacy/testdata/captured`, and `ref_captures` names `packages/daemon/internal/githubtest/testdata/captured`, or copies staged into the Job.
Each App names `name`, positive `id`, `slug`, positive `bot_id` and an `installations` object mapping lowercased owners to positive installation ids.
Each repository names lowercased `name` (`owner/name`), positive `id`, `default_branch` and, optionally, an absolute `bare_dir` for an existing bare origin; otherwise the peer makes a seeded bare origin under its root.
Omitted listeners bind port zero; `--api-fd`, `--git-fd`, `--proxy-fd` and `--control-fd` take inherited held socket descriptors instead.
Stdout is one JSONL ready record, with addresses, `environment`, `app_keys`, `ca_key_file`, `inventory_file`, `evidence_file` and `token_commands`, never their secret contents; logs go to stderr.
Give each client the reported environment, including `HTTPS_PROXY`, empty `NO_PROXY`, `GIT_SSL_CAINFO` and `SSL_CERT_FILE`.
The disposable Job also supplies `--system-ca-file /usr/local/share/ca-certificates/privacy-run.crt`, which installs only that run's CA file and runs `update-ca-certificates`; do not run that option on a developer host.
The two HTTPS origins remain `https://api.github.com` and `https://github.com`.
An outside destination or unknown API/git call fails the fixture, with no fallback.

## Credentials, repository controls and evidence

`token_commands.<app>` is the executable private file for that App's daemon `token_command`.
It invokes the same binary's `token-command --file <inventory> --app <name>` mode, which prints the real `installations` release using the daemon's owner/read-only variables.
Keep the peer alive across client restarts.
`POST <control_url>/repositories` accepts the `repository`, `repository_id`, `full_name` and `unavailable` overrides; each update is persisted under the peer root.
`GET <control_url>/refs?repository=owner/name` reads the actual bare origin's refs after a real clone, fetch or push.
Evidence in `requests.jsonl` records commands, request paths/statuses, credential classes, ref changes and mint observations, never a raw token or authorization header.
A peer stopped by SIGTERM or SIGINT exits nonzero if an unknown call, outside destination or internal fixture failure occurred.
