# shellcheck shell=bash

# Each live-rig invocation owns an EXIT verdict, so row parts run in separate subshells.
daemon_wait_live() (
  local checkout=$1 directory=$2 selector=$3 mode=$4 control=${5:-}
  # live-rig.sh reads its own libraries through root as it is sourced: the head's, whatever
  # checkout the row proves. root names that checkout once they are read.
  # shellcheck disable=SC2030
  local root=$daemon_wait_source
  export LEGION_E2E_REPO_ROOT="$checkout" LEGION_E2E_CHECKOUT_ROOT="$checkout"
  unset GOWORK
  export LIVE_RIG_TEST_TIMEOUT="${LIVE_RIG_TEST_TIMEOUT:-$daemon_wait_guard}"
  if [ "$daemon_wait_family" = core ]; then
    export LEGION_E2E_W1_ROW="$daemon_wait_slug" LEGION_E2E_W1_MODE="$mode" LEGION_E2E_W1_CONTROL="$control"
    unset LEGION_E2E_R1_LEASE_TEST LEGION_E2E_R1_LEASE_MODE
  else
    export LEGION_E2E_R1_LEASE_TEST="$selector"
    # shellcheck disable=SC2030
    export LEGION_E2E_R1_LEASE_MODE="$mode"
    unset LEGION_E2E_W1_ROW LEGION_E2E_W1_MODE LEGION_E2E_W1_CONTROL
  fi
  if [ -n "$control" ]; then
    unset LIVE_RIG_PREBUILT LEGION_E2E_LEGION_BINARY
    if [ -n "${DAEMON_WAIT_CONTROL_PREBUILT:-}" ]; then
      export LIVE_RIG_PREBUILT="$DAEMON_WAIT_CONTROL_PREBUILT"
      export LEGION_E2E_LEGION_BINARY="${DAEMON_WAIT_CONTROL_LEGION_BINARY:?Set DAEMON_WAIT_CONTROL_LEGION_BINARY with DAEMON_WAIT_CONTROL_PREBUILT}"
    fi
  fi
  cd "$checkout" || exit 1
  # shellcheck source=scripts/e2e/lib/live-rig.sh
  . "$daemon_wait_source/scripts/e2e/lib/live-rig.sh"
  root=$checkout
  live_rig_proof "$daemon_wait_slug $mode${control:+ $control}" "$daemon_wait_slug" "^${selector}\$" "$directory" pass standin
)

daemon_wait_mutant() {
  local directory=$1 mode=$2 selector=$3
  local staged="$daemon_wait_work/mutant"
  local -a mutation_arguments=()
  mkdir -p "$directory"
  python3 "$daemon_wait_mutator" stage "$daemon_wait_source" "$staged" --exclude "$daemon_wait_evidence"
  if [ "$daemon_wait_mutation" = turn-end-only ]; then
    export LEGION_E2E_R1_WITNESS_ROOT="$daemon_wait_work/witness"
    python3 "$daemon_wait_mutator" stage "$daemon_wait_source" "$LEGION_E2E_R1_WITNESS_ROOT" --exclude "$daemon_wait_evidence"
    cmp "$daemon_wait_work/mutant-source.json" "$daemon_wait_work/witness-source.json"
    cp "$daemon_wait_work/witness-source.json" "$directory/witness-source.json"
    mutation_arguments=(--witness-root "$LEGION_E2E_R1_WITNESS_ROOT")
  fi
  python3 "$daemon_wait_mutator" mutate "$staged" "$daemon_wait_mutation" "$directory/mutation-manifest.json" "${mutation_arguments[@]}"
  daemon_wait_live "$staged" "$directory" "$selector" "$mode" "$daemon_wait_mutation"
}

daemon_wait_base_matrix() (
  cd "$1" || exit 1
  export DAEMON_WAIT_MATRIX_OUTPUT="$2/base-error-matrix-control.json"
  bun --eval '
    import { createHash } from "node:crypto";
    import { readFileSync, writeFileSync } from "node:fs";
    import { resolve } from "node:path";
    import { pathToFileURL } from "node:url";
    const file = resolve("packages/pi-shared/src/daemon-client.ts");
    const { retryWhileDaemonRestarts } = await import(pathToFileURL(file).href);
    const peer = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => new Promise(() => {}) });
    const rows = [];
    try {
      for (const name of ["attempt-with-no-answer", "ENOTFOUND", "EAI_AGAIN", "EHOSTUNREACH", "ENETUNREACH"]) {
        let attempts = 0, retries = 0, expected, caught;
        try {
          await retryWhileDaemonRestarts(name, async () => {
            attempts++;
            if (attempts !== 1) throw new Error("Unexpected repeated attempt");
            if (name === "attempt-with-no-answer") {
              try { await fetch(peer.url, { signal: AbortSignal.timeout(50) }); }
              catch (error) { expected = error; throw error; }
              throw new Error("The held peer answered");
            }
            expected = Object.assign(new Error(name), { code: name });
            throw expected;
          }, { sleep: async () => { retries++; throw new Error("Unexpected retry"); } });
        } catch (error) { caught = error; }
        rows.push({ input: name, attempts, retries, rejectedOriginal: expected !== undefined && caught === expected,
          errorName: expected?.name, errorCode: expected?.code });
      }
    } finally { peer.stop(true); }
    const pass = rows.every(row => row.attempts === 1 && row.retries === 0 && row.rejectedOriginal);
    writeFileSync(process.env.DAEMON_WAIT_MATRIX_OUTPUT, JSON.stringify({
      baseHead: "49c6a355c8d3758573cd917e23fd7599fdb0198b", source: "packages/pi-shared/src/daemon-client.ts",
      sourceSha256: createHash("sha256").update(readFileSync(file)).digest("hex"), rows, pass,
    }, null, 2) + "\n", { flag: "wx" });
    if (!pass) throw new Error("The frozen base retried a required terminal input");
  '
)

daemon_wait_base() {
  local repository="$daemon_wait_work/base.git" staged="$daemon_wait_work/base" from
  local base=49c6a355c8d3758573cd917e23fd7599fdb0198b
  git init --bare --quiet "$repository"
  if git -C "$daemon_wait_source" cat-file -e "$base^{commit}" 2>/dev/null; then
    from=$daemon_wait_source
  else
    from=https://github.com/cybermonklabs/legion.git
  fi
  GIT_TERMINAL_PROMPT=0 git -c credential.helper= -c protocol.version=2 -c gc.auto=0 \
    -C "$repository" fetch --no-tags --depth=1 "$from" "$base"
  git --git-dir="$repository" worktree add --no-checkout --detach "$staged" "$base"
  git --git-dir="$repository" archive --format=tar "$base" | tar -xf - -C "$staged"
  git -C "$staged" read-tree "$base"
  (cd "$staged" && bun install --frozen-lockfile --ignore-scripts)
  python3 "$daemon_wait_mutator" overlay "$daemon_wait_source" "$staged" "$daemon_wait_evidence/overlay-manifest.json"
  daemon_wait_base_matrix "$staged" "$daemon_wait_evidence"
  daemon_wait_live "$staged" "$daemon_wait_evidence" TestR1DaemonWaitBaseControlLive "$daemon_wait_mode" base
}

daemon_wait_reader_smoke() (
  cd "$daemon_wait_source" || exit 1
  export DAEMON_WAIT_READER_EVIDENCE="$daemon_wait_evidence/reader-cli"
  # shellcheck disable=SC2016
  bun --eval '
    import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
    import { join, resolve } from "node:path";
    import { pathToFileURL } from "node:url";
    const { loggingRequest } = await import(pathToFileURL(resolve("scripts/e2e/lib/daemon-wait-reading.ts")).href);
    const evidence = process.env.DAEMON_WAIT_READER_EVIDENCE;
    mkdirSync(evidence, { recursive: true });
    const options = { logProject: "example-project", namespace: "example", deployment: "legion-acme-daemon",
      from: "2026-01-08T00:00:00Z", to: "2026-01-15T00:00:00Z", evidence: join(evidence, "reading") };
    const pages = JSON.parse(readFileSync("scripts/e2e/lib/testdata/daemon-wait-reading/logging-pages.json", "utf8"));
    const files = pages.map((page, index) => {
      const file = `page-${index}.json`;
      writeFileSync(join(evidence, file), JSON.stringify(page), { flag: "wx" });
      return { file };
    });
    const manifest = join(evidence, "pages.json");
    writeFileSync(manifest, JSON.stringify({ queries: [{ request: loggingRequest(options), pages: files }] }), { flag: "wx" });
    const run = Bun.spawn([process.execPath, "scripts/e2e/lib/daemon-wait-reading.ts",
      "--log-project", options.logProject, "--namespace", options.namespace, "--deployment", options.deployment,
      "--from", options.from, "--to", options.to, "--evidence", options.evidence, "--logging-pages", manifest],
      { stdout: "pipe", stderr: "pipe" });
    const [status, stdout, stderr] = await Promise.all([run.exited, new Response(run.stdout).text(), new Response(run.stderr).text()]);
    writeFileSync(join(evidence, "stdout.json"), stdout);
    writeFileSync(join(evidence, "stderr.log"), stderr);
    writeFileSync(join(evidence, "exit-status.txt"), `${status}\n`);
    const reading = JSON.parse(stdout);
    if (status !== 2 || reading.productionWeek !== "UNKNOWN" || reading.source.kind !== "logging-pages")
      throw new Error("The captured-source CLI smoke did not report the expected incomplete reading");
    console.log("reader CLI smoke: incomplete captured pages report UNKNOWN (exit 2), not production success");
  '
)

daemon_wait_fast() {
  local package pin file
  (
    cd "$daemon_wait_source" || exit 1
    bun test --timeout 20000 --preload @legion/test-fixtures/row-deadline \
      packages/pi-shared/src/daemon-client.test.ts \
      packages/pi-shared/src/daemon-wait.test.ts \
      packages/pi-shared/src/claim-contact.test.ts \
      packages/pi-shared/src/legion-claim-core.test.ts \
      packages/pi-shared/src/legion-phase-ops.test.ts \
      packages/pi-shared/src/handoff-record.test.ts \
      packages/pi-shared/src/stall-watchdog.test.ts \
      -t 'R1'
    for file in \
      packages/pi-legion/src/claim-session.test.ts \
      packages/pi-legion/src/controller-session.test.ts \
      packages/pi-legion/src/tools-daemon-restart.test.ts \
      packages/pi-legion/src/turn-outcome.test.ts \
      packages/pi-legion/src/stall-evidence.test.ts \
      packages/pi-legion/src/host-stop.test.ts \
      packages/pi-legion/extensions/legion.test.ts; do
      bun test --timeout 300000 --preload @legion/test-fixtures/row-deadline "$file" -t 'R1|P2'
    done
    for file in \
      packages/claude-envoy/tests/legion-claim.test.ts \
      packages/claude-envoy/tests/legion-tool.test.ts \
      packages/claude-envoy/tests/legion-phase-hook.test.ts \
      packages/claude-envoy/tests/legion-pane-mcp.test.ts; do
      bun test --timeout 150000 --preload @legion/test-fixtures/row-deadline "$file" -t 'R1|P2'
    done
    bun test --timeout 20000 --preload @legion/test-fixtures/row-deadline \
      packages/contracts/src/legion-api.test.ts \
      packages/contracts/src/daemon-contract.test.ts \
      packages/pi-shared/src/stall-limits.test.ts
  ) 2>&1 | tee "$daemon_wait_evidence/typescript.log"
  for package in apihealth claudebridge supervise api; do
    go -C "$daemon_wait_source/packages/daemon" test "./internal/$package" -run '^TestR1' -count=1 -timeout=15m -v \
      2>&1 | tee "$daemon_wait_evidence/go-$package.log"
  done
  go -C "$daemon_wait_source/packages/daemon" test -tags=e2e ./internal/daemon \
    -run '^(TestR1AdvertisedHealthProbe|TestR1ContactProxyCloseCancelsOwnedRequests)$' -count=1 -timeout=10m -v \
    2>&1 | tee "$daemon_wait_evidence/go-probe.log"
  if [ -z "${LEGION_TEST_CLAUDE:-}" ]; then
    pin=$(<"$daemon_wait_source/.claude-code-pin")
    [ -n "$pin" ] || { printf 'The Claude Code pin is empty\n' >&2; return 2; }
    mkdir -p "$daemon_wait_work/claude-code"
    bun add --cwd "$daemon_wait_work/claude-code" --exact --no-save "@anthropic-ai/claude-code@$pin" \
      2>&1 | tee "$daemon_wait_evidence/claude-install.log"
    export LEGION_TEST_CLAUDE="$daemon_wait_work/claude-code/node_modules/.bin/claude"
  fi
  "$LEGION_TEST_CLAUDE" --version | tee "$daemon_wait_evidence/claude-version.txt"
  go -C "$daemon_wait_source/packages/daemon" test -tags=e2e ./internal/claudelaunch \
    -run '^TestClaudeDaemonWaitSurvivesMCPIdleBound$' -count=1 -timeout=10m -v \
    2>&1 | tee "$daemon_wait_evidence/claude-idle.log"
  (cd "$daemon_wait_source" && bun test --timeout 20000 --preload @legion/test-fixtures/row-deadline scripts/e2e/lib/daemon-wait-reading.test.ts) \
    2>&1 | tee "$daemon_wait_evidence/reader-tests.log"
  daemon_wait_reader_smoke
  daemon_wait_live "$daemon_wait_source" "$daemon_wait_evidence/rig" TestR1RigDaemonAPIProxySmokeLive smoke
}

daemon_wait_cleanup() {
  local status=$?
  if ! find -P "$daemon_wait_cleanup_directory" -type d -exec chmod u+w -- {} + ||
    ! rm -rf -- "$daemon_wait_cleanup_directory"; then
    [ "$status" -ne 0 ] || status=1
  fi
  exit "$status"
}

daemon_wait_row() {
  local daemon_wait_slug=$1
  shift
  # shellcheck disable=SC2031
  local daemon_wait_source=$root daemon_wait_family=lease daemon_wait_selector daemon_wait_control_selector
  local daemon_wait_mutation='' daemon_wait_guard daemon_wait_smoke_guard=30m daemon_wait_pair=no daemon_wait_dedicated=no
  local daemon_wait_mode=full daemon_wait_smoke=no daemon_wait_part=both daemon_wait_choose_control=no
  local daemon_wait_evidence daemon_wait_work daemon_wait_mutator temporary
  case "$daemon_wait_slug" in
    daemon-wait-fast) daemon_wait_evidence=${DAEMON_WAIT_FAST_EVIDENCE_DIR:-}; daemon_wait_family=fast; daemon_wait_selector=TestR1RigDaemonAPIProxySmokeLive; daemon_wait_guard=45m ;;
    daemon-wait-closed) daemon_wait_evidence=${DAEMON_WAIT_CLOSED_EVIDENCE_DIR:-}; daemon_wait_family=core; daemon_wait_selector=TestR1DaemonWaitClosedLive; daemon_wait_guard=300m ;;
    daemon-wait-held) daemon_wait_evidence=${DAEMON_WAIT_HELD_EVIDENCE_DIR:-}; daemon_wait_family=core; daemon_wait_selector=TestR1DaemonWaitHeldLive; daemon_wait_guard=300m ;;
    daemon-wait-http) daemon_wait_evidence=${DAEMON_WAIT_HTTP_EVIDENCE_DIR:-}; daemon_wait_family=core; daemon_wait_selector=TestR1DaemonWaitHTTPLive; daemon_wait_guard=240m; daemon_wait_smoke_guard=45m ;;
    daemon-wait-health-quiet) daemon_wait_evidence=${DAEMON_WAIT_HEALTH_QUIET_EVIDENCE_DIR:-}; daemon_wait_family=core; daemon_wait_selector=TestR1DaemonWaitHealthQuietLive; daemon_wait_guard=240m; daemon_wait_smoke_guard=45m ;;
    daemon-wait-health-witness) daemon_wait_evidence=${DAEMON_WAIT_HEALTH_WITNESS_EVIDENCE_DIR:-}; daemon_wait_family=core; daemon_wait_selector=TestR1DaemonWaitHealthWitnessLive; daemon_wait_guard=240m; daemon_wait_smoke_guard=45m ;;
    daemon-wait-span) daemon_wait_evidence=${DAEMON_WAIT_SPAN_EVIDENCE_DIR:-}; daemon_wait_family=core; daemon_wait_selector=TestR1DaemonWaitSpanLive; daemon_wait_control_selector=TestR1DaemonWaitSpanClientHourControlLive; daemon_wait_guard=300m; daemon_wait_smoke_guard=45m; daemon_wait_pair=yes; daemon_wait_mutation=client-one-hour ;;
    daemon-wait-lost-ready-1) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_1_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyFirstAnswerLive; daemon_wait_guard=180m; daemon_wait_pair=yes; daemon_wait_mutation=no-lease ;;
    daemon-wait-lost-ready-2) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_2_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyEveryAnswerLive; daemon_wait_guard=180m; daemon_wait_pair=yes; daemon_wait_mutation=reready-resets-lease ;;
    daemon-wait-lost-ready-3) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_3_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyEpisodesLive; daemon_wait_guard=9h; daemon_wait_mutation=count-inside-episodes ;;
    daemon-wait-lost-ready-4) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_4_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyRestartLive; daemon_wait_guard=180m; daemon_wait_pair=yes; daemon_wait_mutation=no-boot-lease ;;
    daemon-wait-lost-ready-5) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_5_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyBeforeReadyThreeHoursLive; daemon_wait_guard=240m ;;
    daemon-wait-lost-ready-5-control) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_5_CONTROL_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyBeforeReadyThreeHoursControlLive; daemon_wait_guard=240m; daemon_wait_dedicated=yes; daemon_wait_mutation=capped-credit ;;
    daemon-wait-lost-ready-6) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_6_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyAfterReadyThreeHoursLive; daemon_wait_guard=240m ;;
    daemon-wait-lost-ready-6-control) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_6_CONTROL_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyAfterReadyThreeHoursControlLive; daemon_wait_guard=240m; daemon_wait_dedicated=yes; daemon_wait_mutation=capped-credit ;;
    daemon-wait-lost-ready-7) daemon_wait_evidence=${DAEMON_WAIT_LOST_READY_7_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LostReadyHealthyIdleLive; daemon_wait_guard=240m; daemon_wait_pair=yes; daemon_wait_mutation=nonrenewing-read ;;
    daemon-wait-lease-plugin-1) daemon_wait_evidence=${DAEMON_WAIT_LEASE_PLUGIN_1_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LeasePluginRemindersLive; daemon_wait_guard=180m; daemon_wait_pair=yes; daemon_wait_mutation=every-owed-renews ;;
    daemon-wait-lease-plugin-2) daemon_wait_evidence=${DAEMON_WAIT_LEASE_PLUGIN_2_EVIDENCE_DIR:-}; daemon_wait_selector=TestR1LeasePluginToolCompactionLive; daemon_wait_guard=240m; daemon_wait_pair=yes; daemon_wait_mutation=turn-end-only ;;
    daemon-wait-control) daemon_wait_evidence=${DAEMON_WAIT_CONTROL_EVIDENCE_DIR:-}; daemon_wait_family=core; daemon_wait_selector=TestR1DaemonWaitBaseControlLive; daemon_wait_guard=180m ;;
    *) printf 'Unknown daemon wait row: %s\n' "$daemon_wait_slug" >&2; return 2 ;;
  esac
  daemon_wait_control_selector=${daemon_wait_control_selector:-$daemon_wait_selector}
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --smoke) daemon_wait_smoke=yes ;;
      --positive-only | --control-only)
        [ "$daemon_wait_pair" = yes ] && [ "$daemon_wait_part" = both ] || { printf 'This row does not accept %s here\n' "$1" >&2; return 2; }
        daemon_wait_part=${1#--}; daemon_wait_part=${daemon_wait_part%-only} ;;
      --control | --control-smoke)
        [ "$daemon_wait_slug" = daemon-wait-lost-ready-3 ] || [ "$daemon_wait_dedicated" = yes ] || { printf 'This row does not accept %s\n' "$1" >&2; return 2; }
        daemon_wait_choose_control=yes
        if [ "$1" = --control-smoke ]; then daemon_wait_smoke=yes; fi ;;
      *) printf 'Unknown argument: %s\n' "$1" >&2; return 2 ;;
    esac
    shift
  done
  if [ "$daemon_wait_part" != both ] && [ "$daemon_wait_smoke" != yes ]; then
    printf '%s requires --smoke\n' "--$daemon_wait_part-only" >&2
    return 2
  fi
  if [ "$daemon_wait_dedicated" = yes ]; then daemon_wait_choose_control=yes; fi
  if [ "$daemon_wait_slug" = daemon-wait-lost-ready-3 ]; then
    export LEGION_E2E_R1_EPISODES_ISSUE_POD=1
    # shellcheck disable=SC2031
    case "${LEGION_E2E_R1_LEASE_MODE:-full}" in
      full) ;;
      smoke) daemon_wait_smoke=yes ;;
      control) daemon_wait_choose_control=yes ;;
      control-smoke) daemon_wait_choose_control=yes; daemon_wait_smoke=yes ;;
      *) printf 'LEGION_E2E_R1_LEASE_MODE must be full, control, smoke or control-smoke\n' >&2; return 2 ;;
    esac
    if [ "$daemon_wait_choose_control" = yes ]; then daemon_wait_guard=2h; fi
  fi
  if [ "$daemon_wait_smoke" = yes ]; then
    daemon_wait_mode=smoke
    if [ "$daemon_wait_family" != fast ]; then daemon_wait_guard=$daemon_wait_smoke_guard; fi
  fi
  temporary=${TMPDIR:-${RUNNER_TEMP:-}}
  [ -n "$temporary" ] && [ -d "$temporary" ] || { printf 'Set TMPDIR or RUNNER_TEMP to an existing scratch directory\n' >&2; return 2; }
  temporary=$(cd "$temporary" && pwd -P)
  case "$temporary/" in
    "$daemon_wait_source/"*)
      printf 'Scratch must be outside the checkout\n' >&2; return 2 ;;
  esac
  if [ "${GITHUB_ACTIONS:-}" != true ]; then
    case "$temporary/" in
      /tmp/* | "${HOME:-/nonexistent}/"*)
        printf 'Scratch must be outside /tmp and HOME\n' >&2; return 2 ;;
    esac
  fi
  export TMPDIR="$temporary"
  # shellcheck source=scripts/e2e/lib/live-rig.sh
  . "$daemon_wait_source/scripts/e2e/lib/live-rig.sh"
  LEGION_E2E_R1_LISTENER_SESSION_AGE="${LEGION_E2E_R1_LISTENER_SESSION_AGE:-$(live_rig_pin PinnedSessionAge)}"
  LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE="${LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE:-$(live_rig_pin PinnedSessionAgeSource)}"
  export LEGION_E2E_R1_LISTENER_SESSION_AGE LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE
  [ -n "$LEGION_E2E_R1_LISTENER_SESSION_AGE" ] && [ -n "$LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE" ] || {
    printf 'Set both listener age inputs or commit PinnedSessionAge and PinnedSessionAgeSource in testenvoy/pinned.go\n' >&2
    return 2
  }
  daemon_wait_evidence=${daemon_wait_evidence:-${DAEMON_WAIT_EVIDENCE_DIR:-}}
  if [ -z "$daemon_wait_evidence" ]; then daemon_wait_evidence=$(mktemp -d "$TMPDIR/$daemon_wait_slug-evidence.XXXXXXXX"); fi
  mkdir -p "$daemon_wait_evidence"
  daemon_wait_evidence=$(cd "$daemon_wait_evidence" && pwd -P)
  daemon_wait_work=$(mktemp -d "$TMPDIR/$daemon_wait_slug.XXXXXXXX")
  daemon_wait_cleanup_directory=$daemon_wait_work
  trap daemon_wait_cleanup EXIT
  export GOCACHE="${GOCACHE:-$daemon_wait_work/cache/go-build}"
  export GOMODCACHE="${GOMODCACHE:-$daemon_wait_work/cache/go-mod}"
  export XDG_CACHE_HOME="${XDG_CACHE_HOME:-$daemon_wait_work/cache}"
  export BUN_INSTALL_CACHE_DIR="${BUN_INSTALL_CACHE_DIR:-$daemon_wait_work/cache/bun}"
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  daemon_wait_mutator="$daemon_wait_source/scripts/e2e/lib/daemon-wait-mutate.py"
  if [ "$daemon_wait_family" = fast ]; then
    daemon_wait_fast
  elif [ "$daemon_wait_slug" = daemon-wait-control ]; then
    daemon_wait_base
  elif [ "$daemon_wait_pair" = yes ]; then
    if [ "$daemon_wait_part" != control ]; then
      daemon_wait_live "$daemon_wait_source" "$daemon_wait_evidence/positive" "$daemon_wait_selector" "$daemon_wait_mode"
    fi
    if [ "$daemon_wait_part" != positive ]; then
      local control_mode=$daemon_wait_mode
      if [ "$daemon_wait_family" = lease ]; then
        control_mode=control
        if [ "$daemon_wait_smoke" = yes ]; then control_mode="control-smoke"; fi
      fi
      daemon_wait_mutant "$daemon_wait_evidence/control" "$control_mode" "$daemon_wait_control_selector"
    fi
  elif [ "$daemon_wait_choose_control" = yes ]; then
    daemon_wait_mode=control
    if [ "$daemon_wait_smoke" = yes ]; then daemon_wait_mode="control-smoke"; fi
    daemon_wait_mutant "$daemon_wait_evidence" "$daemon_wait_mode" "$daemon_wait_selector"
  else
    daemon_wait_live "$daemon_wait_source" "$daemon_wait_evidence" "$daemon_wait_selector" "$daemon_wait_mode"
  fi
}
