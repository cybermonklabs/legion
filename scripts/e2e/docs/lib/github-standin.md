# lib/github-standin.ts

Stands for GitHub, for one repository, so that a whole deployment runs on one machine without GitHub.
The daemon, `git`, `gh`, `legion gh` and Dispatch reach it at GitHub's own names, and [`staging-run.ts`](../../staging-run.ts) reaches it on plain http.
Branches, commits, diffs, comparisons and merges come from a real bare repository.
Pull requests, reviews, comments, labels and checks live in the program's memory and are gone when it ends.

```sh
bun scripts/e2e/lib/github-standin.ts certificate --ca-cert FILE --ca-key FILE --out-cert FILE --out-key FILE
bun scripts/e2e/lib/github-standin.ts serve --repository OWNER/NAME --dir DIR \
  --tls-port PORT --tls-cert FILE --tls-key FILE --http-port PORT --log FILE [--listen ADDRESS] \
  [--webhook URL --webhook-secret-file FILE] [--hold-merge] [--require-login] \
  [--visibility public|private|internal] [--person LOGIN] [--check-seconds N] \
  [--implement-app ID:SLUG] [--review-app ID:SLUG]
```

`certificate` signs a certificate for `github.com`, `api.github.com`, `uploads.github.com`, `codeload.github.com`, `localhost` and `127.0.0.1`.
It makes the certificate authority too when one of its two files does not exist.
It needs `openssl`.

`serve` prints one JSON line with its two ports, the path of the bare repository and the leak check's setting once it listens, and ends on `SIGTERM`.
Port `0` takes a free port.
It needs `git` 2.40 or later, with `git http-backend`.

## Ports

- The TLS port answers by the `Host` header: the API for `api.github.com` and `uploads.github.com`, and git's smart HTTP protocol for `github.com`.

- The http port answers both, and the control routes.
  A request without a login there acts as the person.
  Set `STAGING_RUN_TARGET=scratch` and `STAGING_RUN_GITHUB_URL=http://127.0.0.1:PORT` for `staging-run.ts`.

`--listen` is the address of both ports, `127.0.0.1` by default.

## The repository

`DIR/repository.git` is a bare repository.
`serve` makes it, with a first commit on `main`, when it does not exist.
Push to the http port to give `main` other content.

On the TLS port a clone and a fetch need no login, and a push needs one.
With `--require-login` everything about the repository needs one, as for a private repository.
A missing login gets `401` with `WWW-Authenticate` from git's routes, so that `git` asks its credential helper.

## Logins

|Login|Acts as|
|---|---|
|A token that `POST /app/installations/ID/access_tokens` gave|The App's bot, with the permissions the token asked for, for one hour|
|A JSON web token whose `iss` is an App's ID|The App itself, for the routes that need one|
|Any other token that begins with `ghs_`|Nobody: the answer is 401, also for a token that was given back|
|Any other token|The person, `operator` by default (`--person`)|

The two Apps are `legion-implement` (ID 1001) and `legion-review` (ID 1002) by default, so their logins are `legion-implement[bot]` and `legion-review[bot]`.
An App's installation ID is its ID with a `1` after it, for example 10011.
The program does not check the signature of a JSON web token, so each App can have any RSA key.
An App cannot approve its own pull request, as on GitHub.

## Checks

Each pushed commit gets one workflow run of `ci`, with one check run `ci`.
It succeeds at once, or after `--check-seconds` seconds.
Its log is one line with the result.
A control route gives another result.

## Merges

`gh pr merge`, and the REST and GraphQL merges, make a merge commit, a squash commit or rebased commits on the base branch.
With `--hold-merge`, `main` has a ruleset: an App can neither push to it nor merge into it, the merge state is `BLOCKED`, and a merge through the API gets `405`.
The control route then merges as the person.

## The leak check

The daemon reads the shared leak check as a tarball of the repository that `leak_check` in `legion.yaml` names.
The program serves one at each tag of `OWNER/leak-check`, where `OWNER` is the owner in `--repository`.
It is a check that passes everything, so it shows that the install works, not that a leak is refused.
Copy `leakCheck` from the line that `serve` prints:

```yaml
leak_check:
  repository: OWNER/leak-check
  manifest_sha256: DIGEST
```

The digest is for a worker image whose tag is `leak-check-v69` or later.

## Control routes

They exist on the http port only.

|Route|Body|Effect|
|---|---|---|
|`POST /__standin/checks`|`{"sha":SHA}`, `{"branch":NAME}` or `{"all":true}`, with `"conclusion"` and optionally `"name"`|Sets the result of a check for a commit, for each later push to a branch, or for each later push. For a commit or a branch that has a run, it starts a new attempt with that result. `"conclusion":"pending"` leaves the run open|
|`POST /__standin/merge`|`{"number":N,"method":"merge"}`|Merges a pull request as the person|
|`POST /__standin/review`|`{"number":N,"event":"APPROVE","body":TEXT}`|Reviews a pull request as the person|
|`GET /__standin/requests`||The requests so far, as in the log|
|`GET /__standin/state`||The pull requests, check runs and pushes|

## The log

`--log` gets one JSON line for each request: `at`, `host`, `method`, `path`, `as` (the login's name, never a token), `status`, and `operation` for a GraphQL request.
Each delivery to the webhook is a line with `webhook`, `action` and the listener's status.

A route or a GraphQL field that the program does not have gets `501`, and its line has `missing`.
So this names what a run still needs:

```sh
jq -c 'select(.missing)' LOG
```

## Events

With `--webhook`, the program posts what GitHub's App posts to Envoy's listener (`/webhook/github`), signed with the secret: `push`, `pull_request`, `pull_request_review`, `pull_request_review_comment`, `issue_comment`, `check_run`, `check_suite`, `workflow_run`, `workflow_job` and `status`.
It sends them one at a time, in order, and tries an event again when the listener does not answer `2xx`, five times at most.

## Test

```sh
bun test scripts/e2e/lib/github-standin.test.ts
```

It runs the real `git` and the real `gh` against the program, and takes an issue's branch from the first push to the merge.
