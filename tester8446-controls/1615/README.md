# Found row 1615: R1's forced control, form 2 (#9987)

Row: `//packages/pi-envoy:smoke_role_takeover`, R8 row 1's Oh My Pi case, "an Oh My Pi plugin
reload claims under the id that holds the role" (`found-rows-md` line 1615; spec v22 line 129).

Fix: cybermonklabs/legion#9987, squashed on `main` as `300d9b4d938b679a04362960975f608244c947eb`.
Its change: the claim route and the registration route stamp a role claim and its renewal with the
registration time that their request's registration write stamped.

| Side | Commit | What it is |
| --- | --- | --- |
| BASE | `c878e737ac1f80bb5c4f3925fbe7d6ba3fe4af62` | the merge base of #9987's final head with `main` |
| HEAD | `da881074c4a50f57b38f8c43e7dd97d07bf4d6c8` | #9987's exact final head |

Read from the pod on 2026-12-22 (these are the form-2 proof items; the tester records them again
with the result):

- `gh pr view 9987 --repo cybermonklabs/legion --json state,headRefOid,mergeCommit,mergedAt,baseRefName` printed
  `{"baseRefName":"main","headRefOid":"da881074c4a50f57b38f8c43e7dd97d07bf4d6c8","mergeCommit":{"oid":"300d9b4d938b679a04362960975f608244c947eb"},"mergedAt":"2026-12-17T08:24:49Z","state":"MERGED"}`.
- `git merge-base da881074c4a50f57b38f8c43e7dd97d07bf4d6c8 300d9b4d938b679a04362960975f608244c947eb^`
  printed `c878e737ac1f80bb5c4f3925fbe7d6ba3fe4af62`.
- `git merge-base --is-ancestor 300d9b4d938b… origin/main` exited 0 against the pod's copy of `origin/main`.

Between BASE and HEAD, `git diff --stat` touches only `packages/envoy/` (41 files). The smoke script,
`local-stack.sh`, `listener-api.sh`, `role-takeover/*`, `packages/pi-envoy`, `packages/claude-envoy`,
`packages/envoy-client`, `bun.lock`, `package.json`, `.bun-version` and `.github` are the same at both
sides.

## 1. The row's recorded assertion

The row was recorded at `smoke-role-takeover.sh:526` (main `8118c138`, the tree of the recorded CI
run on #7972 at `f95042f57beb`). The same assertion is at line 554 at BASE and HEAD. The lines
between the two places were added above it, and the assertion's text is unchanged.
`packages/pi-envoy/scripts/smoke-role-takeover.sh` at `c878e737`, lines 550-556:

```bash
  send omp-reload-2 "$(jq -nc --arg s "$session" --arg r "$role" '{op:"start",session:$s,roles:[$r]}')"
  second="$(instance_id omp-reload-2 "$session")"
  expect "the reloaded instance is another client instance" \
    "$([[ -n "$second" && "$second" != "$first" ]] && echo different || echo same)" "different"
  expect "its claim under the holder's own id is granted" "$(claim_status omp-reload-2 "$session" "")" "200"
  expect "the session keeps the role" "$(role_holder "$role")" "$session"
  expect "the claim names the reloaded instance now" "$(role_instance "$role")" "$second"
```

`expect` (`:375-382`) keeps the row's first failure as `"$1 — got ${2:-<empty>}, want ${3}"`.
`end_row` (`:402-412`) prints `FAIL: <row> — <first failure>`. The recorded failure, from job
149185758001 of run 48553021168, log lines 1510 and 1513 (dispatch://INFRA-8446/artifact/role-takeover-1615-cause-md):

```
[13:42:11Z]    FAILED: its claim under the holder's own id is granted — got 409, want 200
FAIL: R8 row 1 — an Oh My Pi plugin reload claims under the id that holds the role — its claim under the holder's own id is granted — got 409, want 200
```

The runner exits 1 only on that verdict line, byte for byte:
`FAIL: R8 row 1 — an Oh My Pi plugin reload claims under the id that holds the role — its claim under the holder's own id is granted — got 409, want 200`.
manifest.tsv's `text` column holds the part after the row name:
`its claim under the holder's own id is granted — got 409, want 200`.

## 2. The forcing

This is the forcing of the earlier controls, reused. Those controls are #9987's own control at
`c878e737`/`d198e6e6`/`dc17063f` (dispatch://INFRA-8446/comment/c9de05ef-b5b4-476b-a933-b88d7eec7386)
and result 2aa479c3 at #8669's head `a7c0255b`, whose `control-1615.patch` is in
dispatch://INFRA-8446/artifact/role-takeover-a7c0255b-evidence-4a973e3676a3-tar-gz@v1. It is a
1500 ms sleep in the listener's claim write `SetRoleWithPrevious`
(`packages/envoy/internal/store/role_claim.go`). The sleep sits in the try loop, after the
`BeforeTry` block and directly before the claim's stamp. It applies only to roles that start with
`smoke-takeover-r1omp-`, which is R8 row 1's Oh My Pi role (`role_for r1omp`, `:516-518`, `:532`).
The first time the sleep runs in a process, the listener prints `FORCED 1615` to its stderr.

```go
		// TEST-ONLY forcing 1615 (never commit): hold back the stamp of R8 row 1's Oh My Pi role
		// (smoke-role-takeover.sh, role smoke-takeover-r1omp-<run id>) 1.5 s from the registration
		// refresh the claim route already stamped (session.SessionRegistry.PutClearingGap), so the
		// gap between the two stamps outlasts the smoke's claim after the lookup's 404.
		if strings.HasPrefix(req.Role, "smoke-takeover-r1omp-") {
			forced1615Once.Do(func() { fmt.Fprintln(os.Stderr, "FORCED 1615") })
			time.Sleep(1500 * time.Millisecond)
		}
```

The overlay also adds `"os"`, `"strings"` and `"sync"` to the imports, and
`var forced1615Once sync.Once` after the import block.

**One change from the earlier patch.** The earlier patch read the delay and the role prefix from
`ENVOY_TEST_CLAIM_STAMP_DELAY` and `ENVOY_TEST_CLAIM_STAMP_DELAY_ROLE_PREFIX`, and a second hunk
added both variables to the smoke's `listener_env`. This overlay writes the same two values as
constants, so the forcing reads no environment variable and the smoke's `listener_env` stays as
the tree has it. The earlier patch put the block between the stamp's comment and `now :=`. This
one puts it just above that comment, and no statement sits between the two places. The point in
the code, the role gate, the 1.5 s, the guard line and its once-per-process print are the same.

### Why BASE fails at exactly :554

At BASE (`c878e737`), in one claim request, `roleSetHandler` first refreshes the claimant's
registration (`cmd/listener/api.go:2982`, `PutClearingGap`). That refresh stamps the session's
`UpdatedAt = U` (`internal/session/registry.go:1392`). The route then calls
`SetRoleWithPrevious` (`api.go:3200`), which stamps the claim `ClaimedAt = RenewedAt = C` at
`role_claim.go:224` (`now := r.now().UnixMilli()`). The forcing runs just before that statement
(above its comment), so for the first instance's `envoy_role_set` claim (`:537`), `C ≥ U + 1.5 s`.

1. The first instance is killed (`:541`). Nothing renews its claim, because its heartbeat is never
   ticked and the smoke gives it no role topics.
2. The smoke polls `GET /v1/roles/<role>` every 0.2 s until it answers 404 (`role_unrenewed`,
   `:548-549`). The lookup judges the holder by `UpdatedAt` alone (`internal/session/state.go:74-84`),
   so the 404 comes at `U + 10 s` (`session_live_window=10s`, `:147`).
3. The smoke then sends `start` at once to the reloaded instance, which is already running
   (`:547`, `:550`). The reloaded instance registers and makes a soft claim under the same session
   id. The claim's verdict comes from `roleOwnSessionVerdict` (`cmd/listener/role_holder.go:401-406`).
   Its process differs from the claim's process, so the verdict asks
   `ClaimRenewedWithin(claim, 10 s)` (`internal/store/role_renewal.go:438-440`: `now − C < 10 s`).
   That holds until `C + 10 s ≥ U + 11.5 s`.
4. The verdict lands at about `U + 10 s` plus one poll (0.2 s at most) plus the reloaded instance's
   registration and claim. The earlier controls and the cause document measured that last part at
   0.1-0.5 s. The verdict is therefore `roleHeldByAnotherProcess`. The soft write returns `ErrRoleHeld`
   before the forcing point (`role_claim.go:200-202`), so the reloaded claim is not delayed, and the
   route answers 409.
5. `claim_status omp-reload-2 … ""` reads 409 from the proxy log, and `expect` at `:554` records
   `its claim under the holder's own id is granted — got 409, want 200`. The assertions before it,
   at `:538`, `:543`, `:548` and `:552`, hold under the forcing: the claim is granted, only 1.5 s
   later. So `:554` is the row's first failure, and the verdict line is the recorded one.

### Why HEAD passes

At HEAD (`da881074`), `PutClearingGap` returns the `UpdatedAt` it wrote (`api.go:2985`). The route
passes that time as `RoleClaimRequest.RegisteredAt` (`api.go:3207`), and `SetRoleWithPrevious`
stamps the claim with it (`role_claim.go:242-245`, `now := req.RegisteredAt`). The 1.5 s sleep still
runs between the registration write and the claim write, but the claim now carries `C = U`. When
the lookup answers 404 (`age(U) > 10 s`), `ClaimRenewedWithin` is false (`age(C) = age(U) > 10 s`).
The verdict is then `roleTakenFromHolder`, the soft claim is written with the session as its
supersedable holder, and the route answers 200. The reloaded instance's claim now reaches the
forcing point too and sleeps 1.5 s. That is inside its 30 s pass deadline. The sync.Once has
already printed the guard line, so the guard stays at one line. `:555` and `:556` then hold, and the
row prints its PASS line.

## 3. The smoke cut to the row alone

The named row is run alone, as v24's FORCED_CMD for a smoke row reads it. The overlay replaces the
twelve row calls of the script's "the run" section (`:1163-1175`) with `row1_omp` alone, and changes
that section's closing note to say so:

```bash
# TEST-ONLY forcing 1615 (never commit): R8 row 1's Oh My Pi case alone. It is the first row of
# the full run, so everything before its verdict runs as in the full run; the other eleven row
# functions are not called.
row1_omp
note "forcing 1615: only R8 row 1's Oh My Pi case is driven; it took $((SECONDS - started_at))s"
```

`row1_omp` is the first row of the full run, so the services, the listener's start and the row
itself run as in the full run up to the row's verdict. The cut only drops the eleven row functions
that come after it. The smoke's own `PASS`/`FAIL` totals then count one row, and the runner reads
only the row's verdict line in any case.

## 4. What differs between the two overlays

| File | BASE copy vs BASE tree | HEAD copy vs HEAD tree |
| --- | --- | --- |
| `packages/envoy/internal/store/role_claim.go` | +3 imports, +3 lines (the `sync.Once` var), +8 lines (the forcing) after line 221 | the same 14 lines, the forcing after line 238 |
| `packages/pi-envoy/scripts/smoke-role-takeover.sh` | the run section cut to `row1_omp` | the same; the tree file and the copy are byte-identical at both sides |

The two `role_claim.go` diffs are the same lines. Only the line where the forcing goes differs
(`diff <(diff base-tree base-copy) <(diff head-tree head-copy)` shows only the hunk header
`221a228,235` against `238a245,252`), because #9987 added 17 lines above that point. At both
sides the forcing sits between the closing `}` of the `BeforeTry` block and the comment over the
claim's stamp (`now := r.now().UnixMilli()` at BASE, `now := req.RegisteredAt` at HEAD). The
overlay does not touch any line that #9987 changed.

inputs.tsv holds each file's sha256 at its commit and each copy's sha256. The runner checks both
before it puts a copy in place, and exits 2 on a mismatch.

## 5. The guard

The forced listener prints `FORCED 1615` to its stderr, which the smoke writes to
`logs/listener.log`, once per process, the first time the delay fires. The smoke starts one
listener, so a run where the forcing engaged has the line exactly once. The runner hard-links the
smoke's scratch files as they appear (the smoke deletes its scratch when every row held), counts
the line in `listener.log`, and prints each such line as `forced-1615: listener.log: FORCED 1615`.
Any count other than 1 exits 2. The runner also checks that the built listener binary holds the
text `FORCED 1615` before it runs the smoke, so a build without the overlay exits 2 at that point.

## 6. The runner and the command

`forced-1615.sh <arm> <tree> <keep dir>` makes one run. It reads its arm's commit, row name,
recorded text and cap from manifest.tsv, and its overlay from inputs.tsv. Both files sit beside it.
Its header says each step and each exit. In short: exit 0 is the row's PASS line with the guard
once; exit 1 is the recorded FAIL line with the guard once; exit 2 is everything else. Exit 2 covers
a smoke that refused (its exit 2) or timed out, no verdict line or two, a FAIL with another first
failure, or a guard count other than 1. The last line is `forced-1615: exit <n>: <reason>`.
`FORCED_1615_READ=<keep dir> forced-1615.sh <arm>` judges a kept run again without running it.

The command for one run, 3 times per side, each with a new empty keep dir:

```bash
# base, n = 1, 2, 3: want exit 1
bash <row dir>/forced-1615.sh base <worktree of c878e737ac1f80bb5c4f3925fbe7d6ba3fe4af62> <out>/1615.base.<n>
# head, n = 1, 2, 3: want exit 0
bash <row dir>/forced-1615.sh head <worktree of da881074c4a50f57b38f8c43e7dd97d07bf4d6c8> <out>/1615.head.<n>
```

Optional environment: `FORCED_1615_SCRATCH` is the scratch root, default `${TMPDIR:-/tmp}/forced-1615`.
It is reused and cleared by each run, so runs must not overlap. `FORCED_1615_TOOLS` is where a
fetched Bun goes. `FORCED_1615_GO_LOCK` names a file for `flock` around the Go build; the pod's dev
runs used it.

Keep the row dir whole: `forced-1615.sh`, `manifest.tsv`, `inputs.tsv` and `files/` sit together,
because the runner reads them from its own directory. Do not merge this manifest line into the
shared manifest.tsv that job.sh reads: job.sh would hand it to the Go forced-run.sh. job.sh's
`fetch_tree <commit> <ref>` makes the worktrees this runner takes, and the refs in manifest.tsv
are the commits. Where a fetch by commit is refused, `refs/pull/9987/head` resolves to
`da881074` (the `headRefOid` read above), and `c878e737` is on `main`. A Job loop that matches
job.sh is:

```bash
for arm in base head; do
  tree=$(tree_dir "$(awk -F'\t' -v a="$arm" '$1 == 1615 && $2 == a {print $3}' "$row/manifest.tsv")")
  for n in 1 2 3; do
    bash "$row/forced-1615.sh" "$arm" "$tree" "$art/logs/controls/1615.$arm.$n" \
      >"$art/logs/controls/1615.$arm.$n.log" 2>&1
    echo "control 1615 $arm run $n exit=$? want=$([ "$arm" = base ] && echo 1 || echo 0)"
  done
done
```

### What the builds Job needs

- `git` and a worktree of each commit. The runner extracts the commit with `git archive` from
  that worktree, and checks `rev-parse HEAD`.
- Go `go1.27.3` (`packages/envoy/go.mod`). The runner builds natsd, fixturebuckets and the
  listener with `CGO_ENABLED=0 go build`, race off. That matches how Bazel builds
  `//packages/envoy:envoy_stack_binaries` for this target: `bazel/go/static_binaries.bzl` sets
  `@rules_go//go/config:pure` on plain `go_binary` rules (natsd and fixturebuckets set
  `race = "off"`). So no C toolchain is needed, and no `-race` build is made. Leave `GOFLAGS`
  unset or `-p=1`.
- Bun 1.4.4 (`.bun-version`). Bun on PATH at that revision is used. Otherwise the runner fetches
  it through the tree's `.github/scripts/ci-tools.sh` (`ci_tools_fetch`, the row `setup-bun` picks),
  which needs network to the release, npm or ghcr sources. `bun install --frozen-lockfile` needs
  the npm registry, or a warm Bun cache.
- `jq`, `curl`, `bash` 5 or later, GNU `timeout`, `tar`, `sha256sum`, `flock` (only with
  `FORCED_1615_GO_LOCK`), and loopback networking.
- No `omp` binary. The smoke drives each Oh My Pi instance as a Bun process
  (`scripts/role-takeover/omp-client.ts`) that loads `extensions/envoy.ts` against the stand-in host.
  No model provider and no credential are used. The row alone starts no Claude Code channel server.
- Time: each run extracts the tree, installs about 1000 packages (warm cache after the first run)
  and builds three Go programs (warm build cache after the first run of a side, since the scratch
  path stays the same). Section 7 gives the pod's times. The smoke itself takes under a minute.
  The cap is 900 s, the Bazel target's `deadline`.
- Disk: the extracted tree and its `node_modules` under `FORCED_1615_SCRATCH`, cleared at each
  run's end; the Go and Bun caches stay.

## 7. Development runs (pod, no race; dev/)

Each run went through `dev/dev-run.sh <arm> <worktree> <n>`. That script logs one run as job.sh
logs one: a header, the exact `FORCED_CMD`, the runner's whole output and an end line. The pod's env
was `GOMAXPROCS=2 GOGC=20 GOFLAGS=-p=1 FORCED_1615_GO_LOCK=/legion/scratch/tmp/i8446/compile.lock`,
with `FORCED_1615_SCRATCH=/legion/scratch/tmp/f1615/scratch`. The worktrees were made by
`git worktree add --detach` under a `mktemp -d` and removed afterwards.

The final files: `forced-1615.sh` sha256 `c3ec504d1ca5ffab0c9eefa78c92f3490d080682176a5601c743456c19ac8e0f`,
`manifest.tsv` `18e934efe971e26722c9425d8ddd05c6adb8aef92cc39dd43ce81062fed183dc`, `inputs.tsv`
`6a64ed3afc09e0afbd615d060b0b2703fb3f39ad8e2c2cf2802d03e8ad1b65e4`.

| Log | Runner | Exit | Row verdict | Guard | Claim 1 (`omp-reload-1`) | Claim 2 (`omp-reload-2`) |
| --- | --- | --- | --- | --- | --- | --- |
| `dev/base-1.log` | final `c3ec504d` | 1 | `FAIL: … — its claim under the holder's own id is granted — got 409, want 200` | `FORCED 1615` once | 200 in 1507 ms | 409 in 2 ms, 10266 ms after claim 1 began; body `role smoke-takeover-r1omp-66835058 is held by ses_smoke_r1omp_66835058` |
| `dev/head-1.log` | final `c3ec504d` | 0 | `PASS: … — ses_smoke_r1omp_111268983 kept smoke-takeover-r1omp-111268983 across a reload …` | `FORCED 1615` once | 200 in 1505 ms | 200 in 1504 ms, 10290 ms after claim 1 began |
| `dev/pilot-base-1.log` | pilot `196fae36` | 1 | the same FAIL line as base-1 | `FORCED 1615` once | 200 in 1507 ms | 409 in 2 ms, 10197 ms after claim 1 began |
| `dev/aborted-head-1.log` | `98735f0e` | 2 | none: I stopped its waiting `flock` when the tester asked, so `go build` exited 143 | none | — | — |

The lines that stand for a Go row's `go test` line, from base-1 (head-1 is the same, with `head`
and its worktree):

```
FORCED_CMD, from /legion/scratch/tmp/step7/1615: bash /legion/scratch/tmp/step7/1615/forced-1615.sh base /legion/scratch/tmp/f1615-wt.MfzFFa/base /legion/scratch/tmp/step7/1615/dev/base-1
forced-1615: go version go1.27.3 linux/amd64; GOFLAGS=-p=1; build: flock /legion/scratch/tmp/i8446/compile.lock timeout --foreground 1800s env CGO_ENABLED=0 go build -buildvcs=false -o /legion/scratch/tmp/f1615/scratch/bin/ ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets ./cmd/listener
forced-1615: running the smoke with --listener-bin /legion/scratch/tmp/f1615/scratch/bin/listener (cap 900s)
```

The smoke's own command is in the runner: `env TMPDIR=<scratch>/t LEGION_ENVOY_STACK_BIN=<scratch>/bin timeout --foreground --kill-after=60s 900s bash packages/pi-envoy/scripts/smoke-role-takeover.sh --listener-bin <scratch>/bin/listener`,
run from the extracted tree's root.

Times: base-1 took 343 s and head-1 463 s, of which the build step (the lock's wait included) was
294 s and 365 s. The smoke ran 13 s and 15 s of rows, and bun install took 16-34 s.

**The pilot** ran an earlier runner whose build line had no `CGO_ENABLED=0` and whose 1800 s cap
also covered the lock's wait. Its keep dir was `dev/base-1` and is now `dev/pilot-base-1`, so its
log names the old path. `FORCED_1615_READ=dev/pilot-base-1 bash forced-1615.sh base` judges it
again with the final runner: exit 1, the same line.

**The margin.** A BASE run fails when the reloaded claim's verdict lands before `C + 10 s`, where
`C ≥ U + 1.5 s`. In the three runs that reached the smoke, claim 2 reached the listener 10.20 s,
10.27 s and 10.29 s after claim 1 began (`U` is a few ms after claim 1 began), and claim 1 took
1.505-1.507 s. So claim 2 came 1.21-1.31 s before `C + 10 s` in every run, HEAD's included. HEAD's
claim 2 landed in the same window where BASE refuses, and HEAD granted it. HEAD therefore passes
because of the fix, not because its claim came late.

The listener log of each BASE run holds the refusal that the cause document's reading A predicts:
`"msg":"listener role claim refused: the role is held under this session id by another process"`.
The 409 body names the claim route's `role … is held by ses_smoke_r1omp_…`.

The runner's exit-2 branches were checked with `FORCED_1615_READ` on edited copies of the pilot's
files: no guard line, two guard lines, another first failure, no verdict line, and a smoke exit 2
each gave exit 2, and a PASS line gave exit 0. Those copies were scratch and are not kept.

## 8. What is not deterministic

The forcing is a fixed 1.5 s delay, not a held event. A BASE failure therefore needs the reloaded
claim's verdict to land within 1.5 s of `U + 10 s`. The route budget caps the delay. That budget is
`sendRequestBudget`, 3.5 s (`cmd/listener/api.go:848-857` at BASE). The claim's tries end
`claimCleanupWindow` = 1 s before it (`internal/store/role_claim.go:403`, `:418-426`), so a much
longer sleep would make instance 1's own claim fail. The pod measured 1.21-1.31 s of slack while
other agents' Go tests ran beside it.

Two ways a BASE run could still go wrong:

- The reloaded instance could take about 1.3 s longer than in these runs to register and claim
  after the lookup's 404. Claim 2 would then arrive after `C + 10 s` and be granted, so that BASE
  run would print the PASS line and read exit 0, a base that did not fail. The 3-of-3 rule would
  show it. No run here came close. The cause document's CI measure is 0.217 s for a restarted
  process's registration, granted claim and next lookup together.
- Instance 1's claim could run past its tries' end under heavy load. The row would then fail first
  at `:538`, and the run would read exit 2.

At HEAD the delay produces no failure. HEAD stamps the claim with `U`, whatever the gap between
the two writes.
