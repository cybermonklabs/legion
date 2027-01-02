# multi-repo-acceptance.sh

The observer for the multi-repository live acceptance:
a read-only CLI the operator runs by hand, one observation at a time, as a tree advances on the deployment's own repositories.
It never starts a daemon, Dispatch, or any agent of its own, and it writes nothing remote:
every admission, push, pull request and Dispatch write the acceptance checklist names is the operator's and the agents' own.

**Every judgment reads a structured source**:
the daemon's state JSON (`GET /legion/v1/state`), Dispatch's own JSON API (`GET /api/v1/issues/<key>` and `/events` — the same routes the dashboard reads, never `dispatch read`'s human prose, which truncates and has no stable grammar to parse), and GitHub's API (`gh api … --jq`).
The one exception is a daemon note, a comment (or a message from a daemon before comments), whose exact format the daemon itself produces:
those are matched as the complete literal sentence, with the run's own repository names substituted in, from a session actor named `legion-daemon:<PROJECT>` and carrying the daemon's outbox marker, never a loose substring over any author's posts.
Dispatch takes a bearer session's actor id from the request body, so that id is the post's claimed author:
whoever holds the project's Dispatch bearer can post the same text.
Such a note shows what Dispatch holds, never who posted it.
Two such sentences are quoted below, each with the symbols of the source that writes it.

```sh
export LEGION_E2E_REPO_T=<owner>/<toolchain repo> LEGION_E2E_REPO_C=<owner>/<consumer repo>
export LEGION_E2E_PIN_FILE=<path inside C that pins T's commit>
export LEGION_E2E_REPO_X=<owner>/<negative control repo>
export LEGION_E2E_DAEMON_URL=http://127.0.0.1:<port> LEGION_E2E_DAEMON_TOKEN_FILE=<file holding the daemon's operator_token_file or state_token_file bearer> DISPATCH_URL=<dispatch API root> DISPATCH_TOKEN_FILE=<0600 file>
export MULTIREPO_EVIDENCE_DIR=<dir kept for the PR body>
bash scripts/e2e/multi-repo-acceptance.sh record-head "$LEGION_E2E_REPO_T"
bash scripts/e2e/multi-repo-acceptance.sh children <parent KEY>
bash scripts/e2e/multi-repo-acceptance.sh branch-base <T child KEY>
bash scripts/e2e/multi-repo-acceptance.sh pin "$LEGION_E2E_REPO_C" <T merge sha>
bash scripts/e2e/multi-repo-acceptance.sh done <KEY>...
bash scripts/e2e/multi-repo-acceptance.sh negative pr-in-x before <T child KEY>        # before the operator opens the pull request in X
bash scripts/e2e/multi-repo-acceptance.sh negative pr-in-x after <run id> <T child KEY>   # after it closes
bash scripts/e2e/multi-repo-acceptance.sh negative no-repo <KEY>
bash scripts/e2e/multi-repo-acceptance.sh negative repo-edit before <child KEY>        # before the operator's edit
bash scripts/e2e/multi-repo-acceptance.sh negative repo-edit after <run id> <child KEY>   # after it
```

Every input above is required and is an operator value, never a literal in the script:
an absent or malformed observation name or argument count is refused with `usage:` and exit 2 before any environment variable, tool, or network read, and so is an issue key that is not shaped `PROJECT-123` (each goes into an evidence file name and an API path);
then it refuses naming the first required variable that is unset, refuses a value that is not an `owner/name` repository shape, refuses two of `LEGION_E2E_REPO_{T,C,X}` naming the same repository (case-insensitively), and refuses a `LEGION_E2E_DAEMON_URL` whose `GET /healthz` does not answer 200 with a JSON body whose `.status` is `ok` (the body is typed, and the check reads that one field, so a daemon that adds a key to it still passes).
`gh`, `jq` and `curl` must be on `PATH`.
There is no `dispatch` CLI dependency at all: Dispatch reads go straight to its own JSON API with the bearer `DISPATCH_TOKEN_FILE` holds.
That bearer, and the daemon's bearer `LEGION_E2E_DAEMON_TOKEN_FILE` holds, never appear in any process's argv (`/proc/<pid>/cmdline` is world-readable):
each reaches `curl` through a `-K` config file of its own (mode 0600, one `header = "Authorization: Bearer <token>"` line) in a private directory the script makes in `/dev/shm`; it stops where it cannot make one there.
An `INT` or `TERM` on the whole process group (a terminal's Ctrl-C) or on the script's own pid alone removes that directory and a raw-fetch temp file mid-write and stops the script with the shell's conventional 130/143:
`raw_fetch` arms its own local traps around each fetch, since most calls run inside a `$(…)` subshell, where a variable a signal handler reads in the parent is never set, and restores the script's standing handlers before returning.
The script never touches a shared session-state root.

State and Dispatch reads go through `state_raw`/`dispatch_issue_raw`/`dispatch_events_raw`, each taking the calling observation's own name:
every evidence file is `<observation>-state.raw`, `<observation>-dispatch-issue-<key>.raw` or `<observation>-dispatch-events-<key>.raw`, never a source-only name two observations in one run could share and overwrite.
`before` and `after` are themselves two different observation names (`negative-pr-in-x-before`/`-after`, `negative-repo-edit-before`/`-after`), so they never share raw evidence either, and `children` reads state exactly once, before any child's judgment, reusing that one read (and its one raw file) for every child, so the evidence is the state every child was judged against.
Each read writes the external response straight to its own file (never through `$(…)`, which strips trailing bytes;
the temp-file-then-`mv` write is itself checked for a failed rename), and every jq path below reads that file directly, so the evidence a PR body quotes is exactly the bytes the observation judged.

Each observation prints `CHECK <name>: PASS` or `CHECK <name>: FAIL` (a FAIL exits non-zero) and writes its own summary file (`<name>.txt`) beside the raw reads it judged
— keep `MULTIREPO_EVIDENCE_DIR` and quote both in the PR body:

Each item below names an observation, then what it judges; an item that names no observation continues the one above it.

- `record-head <T>`

  T's default-branch head now (both nonempty, the head a full commit id), for `branch-base` to compare the first child commit's parent against;
  refuses a repository argument that is not T

- `children <parent>`

  Dispatch's own `GET /api/v1/issues/<parent>` for `.children[].key`, then each child's `.resolved_repo` against one `state_raw` read (made once, before any child's judgment, and reused for every child) against `.issues[<key>].repo`:
  one child resolves to T and one to C, in both, case-insensitively; a non-2xx Dispatch answer for any child fails the whole observation

- `branch-base <T child>`

  `legion/<child>`'s first commit's first parent on GitHub equals the stored `record-head`, both required to be full commit ids

- `pin <C> <T merge sha>`

  `LEGION_E2E_PIN_FILE` on C's default branch pins the sha:
  the one run of 40 or more hex digits the file holds, compared whole and case-insensitively, is the sha, so the sha in a comment beside a pin that names another commit, or inside a longer hex string, fails;
  refuses an empty or non-full-length sha argument and a repository argument that is not C;
  the file's own base64-decoded bytes go straight to `evidence/pin.txt` by redirection

- `done <KEY>...`

  Dispatch's own `.status` field for every named issue reads `done`; a non-2xx Dispatch answer fails the observation

- `negative pr-in-x before|after <run id>? <T child>`

  a two-call baseline protocol (the paragraph after this list).
  `before` requires the child already recorded on T or C, and captures GitHub's own highest pull-request number in X at that moment
  — the cursor `after` compares against, never a wall-clock timestamp, which skew between the operator and GitHub could fool.
  `after` PASSes only when GitHub shows a closed pull request on `legion/<child>` in X numbered above that cursor, **and** the daemon's own side is unaffected:
  the child is still recorded on the baseline's repository, and its pull request never names X

- `negative no-repo <KEY>`

  `.issues | has(<KEY>)` is `false` (refusing outright, never vacuously passing, when `.issues` is not even an object), Dispatch's own `.resolved_repo` is still `null`, and the **latest** repository note among the comments, and the messages of a daemon before comments, claiming the daemon's actor (`{kind:"session", id:"legion-daemon:<PROJECT>"}`) is the exact no-repository admission refusal, word for word, with the daemon's outbox marker
  — `"Legion did not admit this issue: its repository resolves to none. Set its repository (the issue header's Repository picker, or dispatch issue-update --repo owner/name), or the default repository of project <PROJECT>, in Dispatch, and move it to todo again.\n\n<!-- legion-outbox:<id> -->"` (`RefuseRecording` in `packages/daemon/internal/workflow/repository.go`, and `messageSeparator`, `messageMarkerOpen` and `messageMarkerClose` in `packages/daemon/internal/record/outbox_messages.go`).
  Dispatch takes a bearer session's actor id from the request body (`packages/envoy/internal/dispatch/api/core/server.go`, `BearerSessionActor`), so the note shows what Dispatch holds, never who posted it;
  what shows the daemon declined the issue is its own state read.
  A post its author deleted reads with `deleted_at` set and no body (dispatch://INFRA-1523), and is no note ([`lib/multi-repo-none-note.jq`](../lib/multi-repo-none-note.jq)).

- `negative repo-edit before|after <run id>? <child>`

  a two-call baseline protocol (the paragraph after this list).
  Its precondition: `LEGION_E2E_REPO_X` is a repository Legion does not serve for the project, because a GitHub App is not installed on it.
  When both Apps are installed on X, the daemon moves the record onto X, and the control fails.
  `before` captures the daemon's recorded repository and refuses outright if Dispatch already resolves the issue to X.
  `after` requires: the daemon's record unchanged;
  Dispatch's own `.repo` for the issue now reading X;
  an `issue.updated` event whose `.seq` is above the baseline's own last-seen `.seq` with `.payload.repo` equal to X (Dispatch's own sequence cursor, never a wall-clock comparison, and never merely "any `issue.updated`", which the daemon's own routine status writes also emit);
  and the daemon's kept-repository comment, with its claimed actor id and outbox marker (as for `negative no-repo`) (`noteRepositoryChangeWaits` in `packages/daemon/internal/workflow/repository.go`).
  The comment names why X is not served and what a person can do, and ends with when Legion moves the issue itself, so the check matches word for word the opening every variant shares, `"Legion did not move this issue off <repo>: "`, with the baseline's own spelling of the kept repository, and the closing sentence just before the outbox marker.
  The closing is `"Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on <X>."`, whose `<X>` is Dispatch's spelling and is compared with `LEGION_E2E_REPO_X` case-insensitively.
  Since dispatch://INFRA-4401 (#4493) the daemon reads no repository mapping, so a mapped X is told that closing too, and a comment with another closing, the one a mapped X was told before (`"Legion moves the issue itself once it serves the repository that Dispatch resolves the issue to."`) among them, fails the check.
  The check accepts each refusal the daemon writes between them: `the <role> App is not installed on <X>.` or `the implement and review Apps are not installed on <X>.`, then `Install it on <X>, or set another repository (…).`.
  A post its author deleted is no note ([`lib/multi-repo-kept-note.jq`](../lib/multi-repo-kept-note.jq)).

**The two-call baseline protocol** (`negative pr-in-x`, `negative repo-edit`):
`before` mints a fresh run id, captures the baseline under `$MULTIREPO_EVIDENCE_DIR/runs/<run id>/baseline.json` (the directory made with a plain `mkdir`, the file written with `set -o noclobber` — both fail loudly rather than overwrite, so two overlapping `before` calls for the same issue can never collide), binds it to the project, the daemon URL and the issue's own generation, and prints `BASELINE <name>: captured` — never `PASS`, since capturing a baseline is not an acceptance judgment.
`after` takes that exact run id back (rejecting one that is not a bare id
— no `/`, no `..`) and refuses a missing, foreign (another issue, operation, project or daemon URL than the baseline's, or a generation that moved since
— a hand-over or re-admission mid-control), or stale (more than 24 hours old) baseline before judging anything.
