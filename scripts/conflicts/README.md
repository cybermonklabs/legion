# Conflict scripts

`measure.ts` counts the merge conflicts Legion's pull request branches hit when they merge main, over a window of time, so a change meant to remove them can be measured before and after.
It is the Bun port of the Python script that took the before measurement, `conflict-baseline.py`, kept on this pull request's issue in Dispatch.

It needs git 2.38 or later (`git merge-tree --write-tree`) and a `gh` CLI signed in to GitHub with read access to the repository.

## Flags

- `--since <bound>`

  The window's start, required for a live run: `YYYY-MM-DD` (from `00:00:00Z`) or an RFC 3339 instant taken exactly.

- `--until <bound>`

  The window's end, inclusive: `YYYY-MM-DD` (through `23:59:59Z`) or an RFC 3339 instant.
  Default: now.

- `--repo <owner/name>`

  The repository measured.
  Default `cybermonklabs/legion`.

- `--workdir <dir>`

  Where the bare clone (`legion.git`) and the raw records go.
  Default `$TMPDIR/conflicts`, else `./conflicts`.

- `--no-fetch`

  Use the bare clone as it is; it is still cloned when missing.

- `--from-json <file>`

  Summarise an earlier run's raw records instead of reading GitHub.
  `--since` and `--until` do not apply: the file carries its window.

- `--jobs <n>`

  Pull requests fetched and analysed at once.
  Default 8.

- `--branch-prefix <prefix>`

  Count only pull requests whose head branch starts with it (`legion/` for Legion's).
  Default: every pull request.

- `--fixed '<glob>=<commit>'`

  Repeatable.
  The commit on main that fixed the files the glob (`Bun.Glob` syntax) matches; see fix states below.
  The text after the last `=` is the commit.

- `--compare-with <file>`

  An earlier run's raw records (the Python run's included); prints before → after after the report, with the same `--branch-prefix`.

The report is markdown on stdout.
A live run writes its raw records to `<workdir>/conflicts-<since>_<until>.json` and names the file on stderr.
The exit code is 0 for a report, 2 for a usage error (a bad flag or window, `--since` missing from a live run, an unreadable or invalid raw-records file, a `--fixed` commit git cannot resolve or that is not on main) and 1 for a failed run (git, `gh`, a list's cap).
A bad flag, or a live run's bad window, is refused before any git or `gh` call.

## Fix states

With `--fixed`, each conflicted file a glob matches, in each conflicting merge of the first section, gets a state by ancestry (committer dates are not used, since jj rewrites them):

- `before`: the fix is not in the merge's upstream parent: the conflict predates the fix.

- `transition`: the fix is in the upstream parent but not in the branch parent: the branch still held edits made before the fix.

- `after`: the fix is in both parents: the fix did not prevent this conflict.

The by-file table gains `before`, `transition` and `after` columns for the matched files, and the comparison shows the after run's states.
The first matching glob wins.
A glob also totals zero when an earlier `--fixed` glob takes every path it matches:
with `packages/*/CHANGELOG.md` given before `packages/envoy/CHANGELOG.md`, the second totals 0, so give narrower globs first.
Fix states need git, so `--fixed` with `--from-json` uses the bare clone in `--workdir`, fetched unless `--no-fetch`.

## Examples

Reproduce the before measurement from the Python run's raw records (no network but Dispatch's):

```bash
dispatch doc-read --issue <KEY> --artifact conflict-baseline-2026-10-20-to-27-json \
  | tail -n +3 > "$TMPDIR/before.json"
bun scripts/conflicts/measure.ts --from-json "$TMPDIR/before.json" --branch-prefix legion/
```

Measure a window live from GitHub:

```bash
bun scripts/conflicts/measure.ts --since 2026-10-20 --until 2026-10-27T11:21:00Z \
  --branch-prefix legion/
```

Measure the 7 days after a fix and compare them with the before run, with each fix's merge commit:

```bash
bun scripts/conflicts/measure.ts --since <merge time> --until <merge time + 7 days> \
  --branch-prefix legion/ --compare-with "$TMPDIR/before.json" \
  --fixed 'packages/*/CHANGELOG.md=<changelog fix commit>' \
  --fixed 'packages/claude-envoy/{dist,legion}/**=<generated files fix commit>'
```

## Overlap map

`overlap-map.ts` adds two things to the output of the merge window's conflict worker: the agent session that owns each open pull request, and one message for each new overlap between the pull requests of two sessions.
The conflicts and their order come from the worker, not from this script.
A pull request belongs to the session whose `Omp-Session:` trailer its newest commits carry, when that session is in `--sessions` and runs on `--machine`.

### GitHub reads

It reads the open pull requests of each repository in the window from GitHub's GraphQL API, 50 to a page.
Each owner gets one App installation token (`ghs_`) from `gh-app-token agent --owner <owner>`.
When `gh-app-token` is not on `PATH`, fails, or gives another kind of token, that owner is read through `gh api --include graphql`, and stderr says so.
The owners are read at once, and each owner's repositories one page at a time: an owner's App installation is shared with every session's `gh`, and GitHub's secondary rate limits allow it 60 seconds of GraphQL time per minute.
After each page the map pauses as long as GitHub took for it, and at least one second: one page of cybermonklabs/legion took 5.4 seconds on 2027-01-02, and the 13:15Z round that day stopped on a secondary rate limit after about 3 minutes of pages read back to back.
An answer that is a rate limit (HTTP 403 or 429 that says so, carries `Retry-After` or has no points left, or a GraphQL rate-limit error) is sent again after the wait GitHub asks for: `Retry-After`, else until `x-ratelimit-reset`, else 60 seconds, doubled on each repeat; stderr names each wait.
No wait may end later than 900 seconds after the map started, so that the map ends within the 1800 seconds the hourly round gives it; a rate limit that asks for longer stops the run with exit code 1 and an error that names the seconds waited and the wait GitHub asked for.
A page that fails with a 5xx answer, a network error or no answer in 120 seconds is tried twice more, 15 seconds apart.
Any other failure, another 4xx answer or a GraphQL error included, stops the run with exit code 1.

### Flags

- `--window <file>`

  Required.
  The JSON that a local run of the conflict worker writes.

- `--sessions <file>`

  Required.
  The JSON rows that Envoy's session list prints.

- `--machine <host>`

  Required.
  The host whose sessions count.

- `--sent <file>`

  The JSONL pairs already told to their sessions.
  With it, the record holds one message per session for its new pairs; the caller sends them and appends each pair it sent.

- `--map-ref <ref>`

  Where the whole map is kept, named in each message.

- `--out-md <file>`

  The Markdown map.
  Default: stdout.

- `--out-json <file>`

  The JSON record.

When the window is more than 90 minutes old, the map is stale: the map says so, and the record holds no message.
The exit code is 0 for a map, 1 for a failed run and 2 for a missing required flag.

### The record

- `owners`

  The session of each owned pull request, keyed `<owner>/<name>#<number>`, in the window's repository order.

- `unowned`

  Per repository, the number of open pull requests of no session on the machine.

- `pairs` and `outside`

  The conflicts between two of the sessions' pull requests, and those with a pull request of no session on the machine.
  In each, `first` is the pull request ranked higher and `held` the one ranked lower.
  Each side's `state` comes from GitHub alone: `ready` is approved with a merge state of `CLEAN`, `HAS_HOOKS` or `UNSTABLE`, not the merge window's own readiness.
  The first holds the other only while it is `ready` or `queued`; otherwise the pair is a notice, and whichever merges second merges main.

- `unknown`

  The sessions' pull requests the worker did not judge, and why.

- `messages`

  One per session, each item a new pair.
  The caller joins `message_header`, the items with `now` true, the others, and `message_footer`.

The Markdown map lists the holds with other sessions' pull requests one by one, and counts the notices per session, since one Dispatch document cannot hold them all.
