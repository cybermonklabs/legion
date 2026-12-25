# Rules for every worker of INFRA-9586's round-3 pass

You build one slice of task `w-reply` of Dispatch issue INFRA-9586 (repository cybermonklabs/legion, Go module `github.com/sjawhar/envoy` under `packages/envoy`).
The task text is `/legion/scratch/tmp/infra9586/plan-v34.md` lines 454-866 (the `w-reply` block and "The steps of task w-reply").
The spec is `/legion/scratch/tmp/infra9586/spec-v27.md` and its Verification document `/legion/scratch/tmp/infra9586/verif-v34.md`.
Your brief names your slice, your workspace and your writable paths. The plan's words are your requirements; where your brief and the plan differ, your brief's ownership lines win and the plan's behaviour wins.

## Read first

- `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `docs/testing.md` (and the pages under `docs/testing/` it links that apply), `CONTRIBUTING.md`, and each `AGENTS.md` of a directory you change.
- Skills: `skill://test-driven-development`, `skill://systematic-debugging`, `skill://verification-before-completion`, `skill://legion-fast-feedback`.

## Your workspace

- You work only in the jj workspace your brief names. Give every command an absolute path or run it from that workspace; the shell's directory may be someone else's.
- Write only your writable paths. If a change outside them is needed, stop and report it instead of making it.
- Commit nothing. jj records your edits in the workspace's working-copy commit by itself. Run no `jj commit`, `jj describe`, `jj new`, `jj squash`, `jj abandon`, `jj rebase`, `jj git push` or any `git` write. `jj -R <workspace> diff` and `jj -R <workspace> st` are fine.

## The pod is shared

- Several workers share this pod's memory. Run every `go build`, `go test`, `go vet` and `bazel` command under the one lock, one at a time: `flock /legion/scratch/tmp/infra9586/go.lock <command>`. Never hold the lock across an edit.
- Run tests by name (`go test -count=1 -run '^(A|B)$' ./internal/bus/`), never a whole package of `cmd/dispatch`, `internal/dispatch/*` or `cmd/listener`, never `./...`. A whole `internal/bus` run is allowed only when your brief says so.
- A Postgres-backed test runs by name with `DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"` and `-json` into a file under `$TMPDIR`, then `packages/envoy/scripts/database-skips.sh --report <that file> --package <import path> -run='^(<names>)$'` (the script refuses a single-name `^Name$`: add a second alternative such as `|^$` only if your names are one). A skip it reports is a failure to run, not a pass.
- Never give a test the DSN in `OMP_SESSION_SQL_DSN_FILE`.
- Scratch goes under `mktemp -d -p /legion/scratch/tmp`. Delete only paths you made.
- No `bazel test //...`; no whole-module build. Gazelle and the BUILD files are the integrator's.

## Code rules

- Do not add comments except documentation comments on exported names and tool directives. A comment never restates the code, narrates the change, records history or an incident, quotes a Dispatch issue or leaves a TODO. Keep each existing comment and doc line true in the same change; delete one your change makes false.
- No stubs, placeholders, no-ops standing in for behaviour, `TODO`, or "follow-up". A test-only helper the plan names is fine.
- Tests follow `docs/testing.md`: deterministic, isolated, no sleeps as synchronisation, on the package's existing helpers and fixtures. Each new test you write must fail first: run it before the code that makes it pass, and report the failure you saw. Each mutant the plan names for your slice: apply it to a scratch copy (or patch and revert it with `patch -R`), run its case, see it fail, restore the file exactly, and report the case's failure line. Leave no mutant applied.
- Assert behaviour, never a source text or a fixed prompt string.
- `gofmt -l` on every Go file you change must print nothing.
- For each package you change, vet once with no tag and once with each tag of its `# gazelle:build_tags` lines in its `BUILD.bazel` (for example `go vet -tags natslive ./internal/bus/`), one at a time under the lock.

## CI

> If your assignment needs CI status, read the assigned head's checks once.
> Report running checks as running.
> Do not wait for or poll CI.
> Never run `gh run watch` or `gh pr checks --watch`.
> Do not loop or `sleep` around a CI read.
> Return the result to your caller.
> Your caller waits for CI on Envoy events.

GitHub's App budget is shared: read code from the clone, never through `gh`.

## Your report

Return only:

- status: DONE, DONE_WITH_CONCERNS or BLOCKED;
- the files you changed (`jj -R <workspace> diff --summary`);
- each test you added or changed, with the failure you saw before the code and the pass after;
- each mutant you ran, with its case's failure line;
- each command you ran for the vets and gofmt, with its result;
- anything you could not run and why; each place where you departed from the plan's words and why; any concern.
