#!/usr/bin/env bash
# The reviewed builds-linux Job launcher of the identifier refusals' exact-image recovery exercise; its guide is
# scripts/e2e/docs/dispatch-identifier-refusals.md.

usage() {
  cat <<'USAGE'
usage: scripts/e2e/dispatch-identifier-refusals-recovery.sh
  --recovery-image <repository>@sha256:<platform manifest digest>
  --recovery-commit <40-hex>
  --image-evidence <the image's record, JSON: with a signed image's signature and provenance>
  --selection-record <the record that selected the image, JSON: its selected.kind is signed,
   the default, or unsigned-candidate>
  [--recovery-index-digest sha256:<64 hex> --index-manifest <index bytes>]   (required with
   an unsigned candidate)
  --head-commit <40-hex> [--role recovery|rehearsal] [--fill-pass natural|forced|forced-retention|negative-control]
  [--base-commit <40-hex> --enforcement-commit <40-hex> --target-commit <40-hex> --p-commit <40-hex>
   [--rehearsal-parts all|inventory]]   (with --role rehearsal, and only with it;
   --base-commit also, and only, with --fill-pass forced-retention)
  --namespace <namespace> --node-selector <key=value>[,<key=value>...]
  [--label <key=value>]... [--annotation <key=value>]...
  --out gs://<bucket>/<prefix>
  [--kubeconfig <manager kubeconfig>] [--worker-kubeconfig <worker kubeconfig>]
  [--harness-image <ref>@sha256:<64 hex>] [--go-image <ref>@sha256:<64 hex>]
  [--postgres-image <ref>@sha256:<64 hex>]
  [--deadline <seconds, default 7200, or 28800 with --role rehearsal and every part>]
  [--dry-run]

Runs TestIdentifierRefusalsRecoveryLive from the head checkout against the unmodified
image's /usr/local/bin/envoy-dispatch, and fails unless every assertion, the running
image binding and both evidence uploads pass. With --role rehearsal it also runs
TestIdentifierRefusalsRehearsalLive inside a container of the image itself and, with every
part, the pinned owner tree tests on the image's source tree and on B's, judged against B's.
--fill-pass forced makes the image's first pass of the display tree fill run in any hour;
--fill-pass forced-retention does so once the legacy window has aged, and holds what the
image's retention deletes to what B (--base-commit) deletes on a copy of the same database;
--fill-pass negative-control leaves that fill owed by H, and always fails.
USAGE
}

refuse() {
  printf 'dispatch-identifier-refusals-recovery: %s%s\n' "${notice:+$notice: }" "$*" >&2
  exit 2
}
say() { printf '%s%s\n' "${notice:+$notice: }" "$*"; }

# Runs in the harness container; the launcher passes it as text (declare -f), so it reads nothing
# of the launcher's but its environment.
harness_main() {
  set -euo pipefail
  exercise_passed=''
  say() { printf '%s%s\n' "${NOTICE:+$NOTICE: }" "$*"; }
  upload() {
    UPLOAD_SOURCE=$1 UPLOAD_NAME=$2 bun -e '
      const host = process.env.GCE_METADATA_HOST || "metadata.google.internal";
      const auth = await fetch(`http://${host}/computeMetadata/v1/instance/service-accounts/default/token`, {headers: {"Metadata-Flavor": "Google"}});
      if (!auth.ok) throw new Error(`metadata token status ${auth.status}`);
      const {access_token} = await auth.json();
      if (!access_token) throw new Error("the metadata server gave no token");
      const out = new URL(process.env.OUT_URI);
      const name = `${out.pathname.slice(1)}/${process.env.UPLOAD_NAME}`;
      const put = await fetch(`https://storage.googleapis.com/upload/storage/v1/b/${out.hostname}/o?uploadType=media&ifGenerationMatch=0&name=${encodeURIComponent(name)}`, {
        method: "POST",
        headers: {Authorization: `Bearer ${access_token}`, "Content-Type": "application/gzip"},
        body: Bun.file(process.env.UPLOAD_SOURCE),
      });
      if (!put.ok) throw new Error(`evidence upload status ${put.status}: ${await put.text()}`);
    '
  }
  finish() {
    local rc=$? waited
    trap - EXIT
    set +e
    # Bash can enter an EXIT trap with status 0 when a signal interrupts a command.
    # Only reaching the final assertion makes that status evidence of a completed exercise.
    if [ "$rc" -eq 0 ] && [ "$exercise_passed" != 1 ]; then
      say "the harness stopped before its final assertion"
      rc=1
    fi
    # The recovery test's cleanup already wrote /coord/done to stop the recovery sidecar, before
    # rehearse() starts, so the rehearsal container stops on harness-done alone.
    touch /coord/done /coord/harness-done
    if [ -f /coord/start-recovery ]; then
      for waited in {1..60}; do
        [ -f /coord/recovery-stopped ] && break
        sleep 1
      done
      [ -f /coord/recovery-stopped ] || { say "the recovery container did not stop after ${waited}s"; rc=1; }
    fi
    [ ! -f /coord/recovery-unexpected-exit.rc ] || { say "the recovery server exited before the exercise ended"; rc=1; }
    for f in /coord/recovery-*; do
      [ ! -f "$f" ] || cp "$f" /work/out/ || rc=1
    done
    [ ! -f /coord/rehearsal-start ] || drive_evidence /coord /work/rehearsal /work/out/rehearsal || rc=1
    printf '%s\n' "$rc" > /work/out/harness.rc
    printf '%s\n' "${NOTICE:-exact-image recovery exercise}" > /work/out/ROLE.txt
    if ! tar -C /work/out -czf /work/evidence.tar.gz .; then
      rc=1
    elif ! upload /work/evidence.tar.gz evidence.tar.gz; then
      rc=1
    fi
    say "harness exit=$rc evidence=$OUT_URI/evidence.tar.gz"
    exit "$rc"
  }
  mkdir -p "$HOME" "$TMPDIR" "$GOCACHE" "$GOMODCACHE" /work/out/go
  trap finish EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
  printf '%s\n' "$INPUT_MANIFEST" > /work/out/inputs.json
  printf '%s\n' "$IMAGE_EVIDENCE" > /work/out/image-evidence.json
  printf '%s\n' "$MEMBERSHIP_EVIDENCE" > /work/out/index-membership.json
  printf '%s' "$SELECTION_RECORD" > /work/out/selection-record.json
  fetch_source() {
    local commit=$1 dest=$2
    mkdir -p "$dest"
    SOURCE_COMMIT=$commit SOURCE_ARCHIVE="$dest.tar.gz" bun -e '
      const response = await fetch(`https://codeload.github.com/cybermonklabs/legion/tar.gz/${process.env.SOURCE_COMMIT}`);
      if (!response.ok) throw new Error(`source download status ${response.status}`);
      await Bun.write(process.env.SOURCE_ARCHIVE, response);
    '
    sha256sum "$dest.tar.gz" >> /work/out/source-archives.sha256
    tar -xzf "$dest.tar.gz" --strip-components=1 -C "$dest"
  }
  say "fetching head $HEAD_COMMIT and warning release $WARNING_COMMIT"
  fetch_source "$HEAD_COMMIT" /work/head
  fetch_source "$WARNING_COMMIT" /work/warning
  source /work/head/scripts/e2e/lib/go-tests-passed.sh
  say "building the warning release W and the head H"
  go -C /work/warning/packages/envoy build -tags testhooks \
    -ldflags "-X main.buildCommit=$WARNING_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$WARNING_COMMIT" \
    -o /work/bin-w ./cmd/dispatch > /work/out/w-build.log 2>&1
  go -C /work/head/packages/envoy build -tags testhooks \
    -ldflags "-X main.buildCommit=$HEAD_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$HEAD_COMMIT" \
    -o /work/bin-h ./cmd/dispatch > /work/out/h-build.log 2>&1
  go version -m /work/bin-w > /work/out/w-go-version-m.txt
  go version -m /work/bin-h > /work/out/h-go-version-m.txt
  sha256sum /work/bin-w /work/bin-h > /work/out/binaries.sha256
  if [ "$FILL_PASS" = forced-retention ]; then
    say "fetching and building B $BASE_COMMIT, whose display tree retention the image's is held to"
    fetch_source "$BASE_COMMIT" /work/base
    go -C /work/base/packages/envoy build -tags testhooks \
      -ldflags "-X main.buildCommit=$BASE_COMMIT -X github.com/sjawhar/envoy/internal/buildversion.commit=$BASE_COMMIT" \
      -o /work/bin-b ./cmd/dispatch > /work/out/b-build.log 2>&1
    go version -m /work/bin-b > /work/out/b-go-version-m.txt
    sha256sum /work/bin-b >> /work/out/binaries.sha256
    export IDENTIFIER_REFUSALS_E2E_BASE_BIN=/work/bin-b IDENTIFIER_REFUSALS_E2E_BASE_COMMIT=$BASE_COMMIT
  fi
  local ready=0 test_rc=0 missing
  for _ in {1..120}; do
    if (echo > /dev/tcp/127.0.0.1/5432) 2>/dev/null; then ready=1; break; fi
    sleep 1
  done
  [ "$ready" -eq 1 ] || { say "the isolated Postgres never took a connection"; exit 1; }
  export DISPATCH_TEST_DATABASE_URL='postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable'
  export IDENTIFIER_REFUSALS_E2E_WARNING_BIN=/work/bin-w IDENTIFIER_REFUSALS_E2E_WARNING_COMMIT=$WARNING_COMMIT
  export IDENTIFIER_REFUSALS_E2E_DISPATCH_BIN=/work/bin-h IDENTIFIER_REFUSALS_E2E_DISPATCH_COMMIT=$HEAD_COMMIT
  export IDENTIFIER_REFUSALS_RECOVERY_URL=http://127.0.0.1:8790 IDENTIFIER_REFUSALS_RECOVERY_COORD_DIR=/coord
  export IDENTIFIER_REFUSALS_RECOVERY_COMMIT=$RECOVERY_COMMIT IDENTIFIER_REFUSALS_RECOVERY_ROLE=$RECOVERY_ROLE
  export IDENTIFIER_REFUSALS_RECOVERY_IMAGE=$RECOVERY_IMAGE IDENTIFIER_REFUSALS_RECOVERY_INDEX_DIGEST=$RECOVERY_INDEX_DIGEST
  export IDENTIFIER_REFUSALS_RECOVERY_EVIDENCE_DIR=/work/out/go IDENTIFIER_REFUSALS_RECOVERY_SELECTION_RECORD=/work/out/selection-record.json
  export IDENTIFIER_REFUSALS_RECOVERY_FILL_PASS=$FILL_PASS
  say "running recovery exercise and oracle controls"
  go -C /work/head/packages/envoy test -tags e2e ./cmd/dispatch/ \
    -run '^(TestIdentifierRefusalsRecoveryLive|TestIdentifierRecoveryOraclesRejectCorruption)$' -count=1 -v -timeout=60m 2>&1 |
    tee /work/out/go-test.log | while IFS= read -r line; do say "$line"; done || test_rc=$?
  [ "$test_rc" -eq 0 ] || { say "go test exited $test_rc"; exit "$test_rc"; }
  # The negative control's test fails on the display trees the image adds, so a pass of it shows
  # that the control did not hold; either way the run is no proof.
  [ "$FILL_PASS" != negative-control ] || { say "the negative control's test passed, so it did not fail on the trees the image added"; exit 1; }
  missing=$(go_tests_passed /work/out/go-test.log TestIdentifierRefusalsRecoveryLive TestIdentifierRecoveryOraclesRejectCorruption) ||
    { say "no --- PASS line for $missing"; exit 1; }
  if grep -Eq -- '^[[:space:]]*--- (FAIL|SKIP):|^FAIL([[:space:]]|$)' /work/out/go-test.log; then
    say "the recovery exercise printed a FAIL or SKIP line"
    exit 1
  fi
  bun -e '
    const {createHash} = await import("node:crypto");
    const root = "/work/out/go";
    const digest = value => createHash("sha256").update(value).digest("hex");
    const report = await Bun.file("/work/out/go/recovery-exercise-report.json").json();
    const ok = report.versions_exit_code === 0 && report.historical_identity_exact === true &&
      report.negative_controls_passed === true && report.sidecar_starts === 1 &&
      report.healthz_commit === process.env.RECOVERY_COMMIT && report.role === process.env.RECOVERY_ROLE &&
      (report.rehearsal_notice ?? "") === process.env.BANNER && report.records?.length === 79 &&
      report.raw_bindings_complete === true && report.selection_record_sha256 === process.env.SELECTION_RECORD_SHA256;
    if (!ok) throw new Error("the recovery report does not hold every passed assertion");
    const raw = await Bun.file(`${root}/recovery-raw-exchanges.json`).json();
    const keys = await Bun.file(`${root}/recovery-request-keys.json`).json();
    for (const role of ["W", "H", report.target_label]) {
      if (!raw.some(exchange => exchange.target_role === role)) throw new Error("an input role has no retained exchanges");
    }
    for (const exchange of raw) {
      if (!Object.hasOwn(exchange, "transfer_encoding")) throw new Error("raw exchange omits transfer encoding");
      const body = Buffer.from(exchange.response_body_b64 ?? "", "base64");
      if (digest(body) !== exchange.response_body_sha256 || body.length !== exchange.response_body_len ||
          (body.at(-1) === 10) !== exchange.response_trailing_lf) throw new Error("raw response bytes do not bind");
    }
    for (const key of keys.request_keys) {
      if (!/^[0-9a-f]{64}$/.test(key.request_digest) || !Object.hasOwn(key, "leased_at") ||
          key.full_row?.request_digest !== key.request_digest || !Object.hasOwn(key.full_row, "leased_at")) {
        throw new Error("request key evidence omits digest, lease or full row");
      }
    }
    if (!Array.isArray(keys.request_key_steps) || keys.request_key_steps.length !== 6) {
      throw new Error("request key evidence omits the six completed step rows");
    }
    const index = (await Bun.file(`${root}/recovery-state-index.jsonl`).text()).trim().split("\n").map(line => JSON.parse(line));
    if (!index.length) throw new Error("before and after state evidence is empty");
    for (const entry of index) {
      if (!/^state-[0-9a-f]{64}\.json$/.test(entry.file)) throw new Error("state index has an invalid file");
      const bytes = await Bun.file(`${root}/${entry.file}`).arrayBuffer();
      if (digest(Buffer.from(bytes)) !== entry.sha256) throw new Error("state snapshot bytes do not bind");
      const state = JSON.parse(Buffer.from(bytes).toString("utf8"));
      for (const table of ["issues", "comments", "events", "request_keys", "request_key_steps"]) {
        if (!state.rows?.[table]?.Rows) throw new Error("full assertion state is missing");
      }
    }
    const startupBytes = Buffer.from(await Bun.file(`${root}/recovery-startup-state.json`).arrayBuffer());
    const startup = JSON.parse(startupBytes.toString("utf8"));
    if (digest(startupBytes) !== report.startup_state_sha256 || report.startup_unchanged !== true ||
        !Array.isArray(startup.changes) || startup.changes.length !== 0 || startup.problems?.length !== 0 ||
        startup.recovery_commit !== process.env.RECOVERY_COMMIT || !Array.isArray(report.recovery_only_tables) ||
        startup.selection_record_sha256 !== process.env.SELECTION_RECORD_SHA256) {
      throw new Error("the startup state does not bind, or names a change");
    }
    for (const table of startup.compared_tables ?? []) {
      if (!startup.before?.tables?.[table] || !startup.after?.tables?.[table]) throw new Error("the startup state omits a compared table");
    }
    const applied = startup.added_migrations, expected = startup.expectation?.migrations;
    if (!Array.isArray(applied) || !Array.isArray(expected) || !Array.isArray(report.startup_migrations) ||
        JSON.stringify(applied.map(migration => migration.name)) !== JSON.stringify(report.startup_migrations) ||
        JSON.stringify(applied.map(migration => migration.name).sort()) !== JSON.stringify([...expected].sort())) {
      throw new Error("the startup applied other migrations than its expectation names");
    }
    const fillBytes = Buffer.from(await Bun.file(`${root}/recovery-fill-pass.json`).arrayBuffer());
    const fill = JSON.parse(fillBytes.toString("utf8"));
    const removed = ["removed", "after W stops, before H starts"], removedBeforeR = ["removed", `after H stops, before ${report.target_label} starts`];
    const plan = {natural: [removed], forced: [removed, removedBeforeR],
      "forced-retention": [removed, ["aged", "after H stops, the legacy window aged"], removedBeforeR]}[process.env.FILL_PASS];
    if (digest(fillBytes) !== report.fill_pass_sha256 || report.fill_pass !== process.env.FILL_PASS || fill.fill_pass !== process.env.FILL_PASS ||
        fill.head_commit !== process.env.HEAD_COMMIT || fill.warning_commit !== process.env.WARNING_COMMIT ||
        fill.recovery_commit !== process.env.RECOVERY_COMMIT || fill.selection_record_sha256 !== process.env.SELECTION_RECORD_SHA256 ||
        !plan || JSON.stringify((fill.steps ?? []).map(step => [step.action, step.label])) !== JSON.stringify(plan) ||
        !fill.steps.every(step => step.action !== "removed" || step.rows?.length === 2 && step.pass_lines?.length > 0 &&
          step.rows.every(row => Date.parse(row.boundary) === Date.parse(step.boundary)))) {
      throw new Error("the display tree fill record does not bind, or does not hold the steps its fill pass takes");
    }
    if (process.env.FILL_PASS === "forced-retention") {
      const retentionBytes = Buffer.from(await Bun.file(`${root}/recovery-retention.json`).arrayBuffer());
      const retention = JSON.parse(retentionBytes.toString("utf8"));
      if (digest(retentionBytes) !== report.retention_sha256 || retention.base_commit !== process.env.BASE_COMMIT ||
          !Array.isArray(retention.problems) || retention.problems.length !== 0 || !Array.isArray(retention.unheld_trees) ||
          !retention.r_dropped?.length || !retention.r_deleted?.text_trees?.length ||
          JSON.stringify(retention.r_dropped) !== JSON.stringify(retention.b_dropped) ||
          JSON.stringify(retention.r_dropped) !== JSON.stringify(retention.selected_partitions) ||
          JSON.stringify(retention.r_deleted) !== JSON.stringify(retention.b_deleted) ||
          JSON.stringify(retention.r_deleted) !== JSON.stringify(retention.selected) || !retention.reads?.length) {
        throw new Error("the retention record does not bind B, or names a problem, or R and B did not drop exactly the partitions of text_trees at or below the bound and delete exactly their rows and the cursors below it");
      }
    }
  '
  say "every recovery assertion passed"
  if [ "$RECOVERY_ROLE" = rehearsal ]; then
    rehearse
  fi
  exercise_passed=1
}

# The rehearsal half of harness_main, also passed as text: it builds what the drive runs beside
# the image, hands the image's container the start, judges the drive's record, and with every part
# runs the owner tree step (lib/owner-tree-tests.ts).
rehearse() {
  local rc log=/work/rehearsal/go-test.log missing build budget waited=0
  mkdir -p /work/rehearsal/out /work/rehearsal/home /work/rehearsal/tmp /work/tools
  say "rehearsal: fetching B $BASE_COMMIT, the image's source $RECOVERY_COMMIT, the enforcement commit $ENFORCEMENT_COMMIT and the pre-first-stage seed $PRESTAGE_COMMIT"
  fetch_source "$BASE_COMMIT" /work/base
  fetch_source "$RECOVERY_COMMIT" /work/image-src
  fetch_source "$ENFORCEMENT_COMMIT" /work/enforcement
  fetch_source "$PRESTAGE_COMMIT" /work/prestage
  fetch_source "$P_COMMIT" /work/p
  say "rehearsal: building B, the listeners of B and W, the pre-first-stage seed, the issuer and the test binary"
  build() {
    local tree=$1 commit=$2 out=$3 pkg=$4
    shift 4
    go -C "$tree/packages/envoy" build "$@" \
      -ldflags "-X main.buildCommit=$commit -X github.com/sjawhar/envoy/internal/buildversion.commit=$commit" \
      -o "$out" "$pkg" > "/work/out/build-${out##*/}.log" 2>&1
  }
  build /work/base "$BASE_COMMIT" /work/bin-b ./cmd/dispatch -tags testhooks
  build /work/base "$BASE_COMMIT" /work/bin-b-listener ./cmd/listener
  build /work/warning "$WARNING_COMMIT" /work/bin-w-listener ./cmd/listener
  build /work/prestage "$PRESTAGE_COMMIT" /work/bin-prestage ./cmd/dispatch -tags testhooks
  go -C /work/head/packages/envoy build -o /work/bin-issuer ./cmd/dev-oidc-issuer > /work/out/build-issuer.log 2>&1
  # The nil-Envoy claim cases' API-host harness, built unchanged from each role's own tree as the
  # main harness's prepare_apihost builds it, then removed from the tree.
  build_apihost() {
    local tree=$1 commit=$2 out=$3 src=/work/head/packages/envoy/cmd/dispatch/testdata/identifier-refusals/apihost/main.go.txt pkg
    if [ -d "$tree/packages/envoy/internal/dispatch/store/peoplestore" ] && [ -d "$tree/packages/envoy/poolguard" ]; then
      src=${src%main.go.txt}main_peoplestore.go.txt
    fi
    pkg=$(mktemp -d "$tree/packages/envoy/cmd/apihost-harness-XXXXXXXX")
    cp "$src" "$pkg/main.go"
    build "$tree" "$commit" "$out" "./cmd/${pkg##*/}"
    rm -rf "$pkg"
    sha256sum "$src" > "$out.harness-source.sha256"
  }
  build_apihost /work/base "$BASE_COMMIT" /work/bin-b-apihost
  build_apihost /work/image-src "$RECOVERY_COMMIT" /work/bin-image-apihost
  build_apihost /work/p "$P_COMMIT" /work/bin-p-apihost
  go -C /work/head/packages/envoy test -c -tags e2e -o /work/rehearsal/dispatch.test ./cmd/dispatch > /work/out/build-rehearsal-test.log 2>&1
  # Each tree's dispatch CLI needs no install script; better-sqlite3's would build a native addon
  # with a toolchain the harness image lacks.
  for tree in /work/base /work/image-src /work/warning; do
    (cd "$tree" && bun install --frozen-lockfile --ignore-scripts) > "/work/out/bun-install-${tree##*/}.log" 2>&1
  done
  cp "$(command -v bun)" /work/tools/bun
  sha256sum /work/bin-b /work/bin-b-listener /work/bin-w-listener /work/bin-prestage /work/bin-issuer /work/rehearsal/dispatch.test \
    > /work/out/rehearsal-binaries.sha256
  printf '%s' "$REHEARSAL_HISTORY" > /work/rehearsal/history.json
  # The drive's test binary times out, writing where each test stands, before the Job's deadline
  # stops the pod: that deadline counts from before the harness starts (by 40 to 55 s on
  # builds-linux), and the 300 s left over hold the harness's reading of the drive and the upload.
  budget=$((DEADLINE - SECONDS - 300))
  [ "$budget" -gt 0 ] || { say "rehearsal: the Job's deadline of ${DEADLINE}s leaves the drive no time after the harness's ${SECONDS}s"; exit 1; }
  printf '%s\n' "$budget" > /coord/rehearsal-start.tmp
  mv /coord/rehearsal-start.tmp /coord/rehearsal-start
  say "rehearsal: the image's own container runs the drive for at most ${budget}s (provisional until the launcher reads its imageID)"
  # The wrapper starts the test within its 2 s poll of the start record and writes the rc as the
  # test binary ends, so 60 s past the budget the drive has ended or cannot be read.
  drive_wait /coord "$((budget + 60))" || waited=$?
  [ ! -f "$log" ] || while IFS= read -r line; do say "rehearsal: $line"; done < "$log"
  [ "$waited" -eq 0 ] || exit 1
  rc=$(cat /coord/rehearsal.rc)
  if [ "$rc" != 0 ]; then
    if grep -q '^panic: test timed out after ' "$log"; then
      say "rehearsal: the drive's test ran out its budget of ${budget}s and exited $rc"
    else
      say "rehearsal: the drive exited $rc"
    fi
    exit 1
  fi
  missing=$(go_tests_passed "$log" TestIdentifierRefusalsRehearsalLive $REHEARSAL_CONTROLS) ||
    { say "rehearsal: no --- PASS line for $missing"; exit 1; }
  if grep -Eq -- '^[[:space:]]*--- (FAIL|SKIP):|^FAIL([[:space:]]|$)' "$log"; then
    say "rehearsal: the drive printed a FAIL or SKIP line"
    exit 1
  fi
  bun /work/head/scripts/e2e/lib/rehearsal-judge.ts /work/rehearsal/out \
    /work/head/packages/envoy/internal/dispatch/api/testdata/identifier-inventory.json
  say "rehearsal: every drive assertion passed in the image's container; the launcher binds its imageID"
  [ "$REHEARSAL_PARTS" = all ] || return 0
  # The owner tree tests whose lone-CR cases no request of the drive reaches run on the tree the
  # image is built from and on B's, and are judged by the rehearsal's rule: a tree result, bound to
  # that tree's commit, never one of the image's executables.
  say "rehearsal: the pinned owner tree tests on the image's source tree $RECOVERY_COMMIT and on B $BASE_COMMIT"
  rc=0
  LEGION_TEST_PG_DSN=$DISPATCH_TEST_DATABASE_URL bun /work/head/scripts/e2e/lib/owner-tree-tests.ts \
    --head /work/head --head-commit "$HEAD_COMMIT" --b /work/base --b-commit "$BASE_COMMIT" \
    --tree /work/image-src --tree-commit "$RECOVERY_COMMIT" --side rehearsal --history /work/rehearsal/history.json \
    --label "tree tests on the image's source tree $RECOVERY_COMMIT, not image execution" --out /work/out/owner-tree \
    > /work/out/owner-tree.log 2>&1 || rc=$?
  while IFS= read -r line; do say "rehearsal: $line"; done < /work/out/owner-tree.log
  [ "$rc" = 0 ] || { say "rehearsal: the owner tree step exited $rc"; exit 1; }
}

# drive_wait COORD BOUND returns once the drive's wrapper has written its test's status to
# COORD/rehearsal.rc. Neither container can read the other's state but through such records, so
# it fails by name when the wrapper's exit record, COORD/rehearsal.exit, which the wrapper writes
# after any rc, comes with none, and when BOUND seconds pass with neither.
drive_wait() {
  local coord=$1 bound=$2 end=$((SECONDS + $2))
  until [ -f "$coord/rehearsal.rc" ]; do
    if [ -f "$coord/rehearsal.exit" ] && [ ! -f "$coord/rehearsal.rc" ]; then
      say "rehearsal: the drive's container ended with status $(cat "$coord/rehearsal.exit") and wrote no rc"
      return 1
    fi
    if [ "$SECONDS" -ge "$end" ]; then
      say "rehearsal: the drive wrote neither its rc nor its exit record in ${bound}s"
      return 1
    fi
    sleep 5
  done
}

# drive_evidence COORD FROM TO puts the drive's output in the evidence directory TO however the
# harness ended: FROM's out directory, go-test.log and image-binding.json, and COORD's start, rc
# and exit records. The harness's end (harness-done, or the pod's TERM) makes the wrapper stop its
# test and write its exit record, so it first waits up to 60 s for that record, as finish waits
# for the recovery container's stop.
drive_evidence() {
  local coord=$1 from=$2 to=$3 waited f status=0
  for waited in {1..60}; do
    [ -f "$coord/rehearsal.exit" ] && break
    sleep 1
  done
  [ -f "$coord/rehearsal.exit" ] || { say "rehearsal: the drive's container wrote no exit record in ${waited}s after the harness ended"; status=1; }
  mkdir -p "$to" && cp -R "$from/out/." "$to/" || status=1
  for f in "$from/go-test.log" "$from/image-binding.json" "$coord/rehearsal-start" "$coord/rehearsal.rc" "$coord/rehearsal.exit"; do
    [ ! -f "$f" ] || cp "$f" "$to/" || status=1
  done
  return "$status"
}

recovery_image='' recovery_commit='' recovery_index_digest='' image_evidence='' index_manifest=''
selection_record='' selection_record_sha256='' recovery_kind=''
head_commit='' role=recovery fill_pass=natural namespace='' kubeconfig='' worker_kubeconfig='' node_selector='' out=''
base_commit='' enforcement_commit='' target_commit='' p_commit='' rehearsal_parts=''
prestage_commit=02efb736c39624d5fc8333c724dfe20a36082655
harness_image='ghcr.io/cybermonklabs/legion/ci@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d'
go_image='ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb'
postgres_image='ghcr.io/cybermonklabs/legion/ci@sha256:769c2693efe456e6c27ad4f1a587a09b0bb921263051fbab0bfacced217425e7'
warning_commit=6cece6d2631cdcae657df24b08c873a9acc6e08d
deadline='' dry_run=0 notice='' banner=''
labels=() annotations=()
while [ "$#" -gt 0 ]; do
  case "$1" in
    --dry-run) dry_run=1; shift; continue ;;
    -h | --help) usage; exit 0 ;;
    --*=*) opt=${1%%=*}; val=${1#*=}; shift ;;
    --*) [ "$#" -ge 2 ] || refuse "$1 requires a value"; opt=$1; val=$2; shift 2 ;;
    *) refuse "unknown argument $1" ;;
  esac
  case "$opt" in
    --recovery-image) recovery_image=$val ;;
    --recovery-commit) recovery_commit=$val ;;
    --recovery-index-digest) recovery_index_digest=$val ;;
    --image-evidence) image_evidence=$val ;;
    --selection-record) selection_record=$val ;;
    --index-manifest) index_manifest=$val ;;
    --head-commit) head_commit=$val ;;
    --base-commit) base_commit=$val ;;
    --enforcement-commit) enforcement_commit=$val ;;
    --target-commit) target_commit=$val ;;
    --rehearsal-parts) rehearsal_parts=$val ;;
    --p-commit) p_commit=$val ;;
    --role) role=$val ;;
    --fill-pass) fill_pass=$val ;;
    --namespace) namespace=$val ;;
    --kubeconfig) kubeconfig=$val ;;
    --worker-kubeconfig) worker_kubeconfig=$val ;;
    --node-selector) node_selector=$val ;;
    --label) labels+=("$val") ;;
    --annotation) annotations+=("$val") ;;
    --out) out=$val ;;
    --deadline) deadline=$val ;;
    --harness-image) harness_image=$val ;;
    --go-image) go_image=$val ;;
    --postgres-image) postgres_image=$val ;;
    *) refuse "unknown option $opt" ;;
  esac
done
case "$role" in
  recovery)
    [ -z "$enforcement_commit$target_commit$p_commit$rehearsal_parts" ] ||
      refuse "--enforcement-commit, --target-commit, --p-commit and --rehearsal-parts go with --role rehearsal alone"
    [ -z "$base_commit" ] || [ "$fill_pass" = forced-retention ] ||
      refuse "--base-commit goes with --role rehearsal or --fill-pass forced-retention alone"
    ;;
  rehearsal)
    banner='recovery route rehearsed, not actual future image proved'
    notice=$banner
    rehearsal_parts=${rehearsal_parts:-all}
    case "$rehearsal_parts" in
      # The drive runs every R4 case in one test binary, one case at a time: in the census at
      # 3d119549 they ran 5843 s and 7869 s of test time in its two R4 shards.
      all) deadline=${deadline:-28800} ;;
      inventory) notice="$notice; NON-PROOF: --rehearsal-parts inventory runs no R4 case" ;;
      *) refuse "--rehearsal-parts must be all or inventory" ;;
    esac
    ;;
  *) refuse "--role must be recovery or rehearsal" ;;
esac
case "$fill_pass" in
  natural | forced) ;;
  forced-retention) [ "$role" = recovery ] || refuse "--fill-pass forced-retention goes with --role recovery alone" ;;
  negative-control) notice="${notice:+$notice; }NEGATIVE CONTROL, NEVER A PROOF: H leaves the display tree fill owed and the image's pass of it is forced" ;;
  *) refuse "--fill-pass must be natural, forced, forced-retention or negative-control" ;;
esac
deadline=${deadline:-7200}
set -e
set -o pipefail
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
[ -n "${TMPDIR:-}" ] && [ -d "$TMPDIR" ] || refuse "TMPDIR must name a scratch directory"
for tool in kubectl jq python3 gcloud git; do
  command -v "$tool" >/dev/null || refuse "$tool is required on PATH"
done
digest_re='^[A-Za-z0-9][A-Za-z0-9._:/-]*@sha256:[0-9a-f]{64}$'
commit_re='^[0-9a-f]{40}$'
for image in "$recovery_image" "$harness_image" "$go_image" "$postgres_image"; do
  [[ $image =~ $digest_re ]] || refuse "every image must be pinned by digest: $image"
done
[[ $recovery_commit =~ $commit_re ]] || refuse "--recovery-commit must be a 40-char lowercase hex SHA"
[[ $head_commit =~ $commit_re ]] || refuse "--head-commit must be a 40-char lowercase hex SHA"
if [ "$role" = rehearsal ]; then
  for pair in "--base-commit:$base_commit" "--enforcement-commit:$enforcement_commit" "--target-commit:$target_commit" "--p-commit:$p_commit"; do
    [[ ${pair#*:} =~ $commit_re ]] || refuse "${pair%%:*} must be a 40-char lowercase hex SHA with --role rehearsal"
  done
fi
if [ "$fill_pass" = forced-retention ]; then
  [[ $base_commit =~ $commit_re ]] || refuse "--fill-pass forced-retention needs --base-commit, B's 40-char lowercase hex SHA, whose retention the image's is held to"
fi
if [ -n "$recovery_index_digest" ]; then
  [[ $recovery_index_digest =~ ^sha256:[0-9a-f]{64}$ ]] || refuse "--recovery-index-digest must be sha256:<64 hex>"
  [ -r "$index_manifest" ] || refuse "--recovery-index-digest needs --index-manifest naming the index bytes"
elif [ -n "$index_manifest" ]; then
  refuse "--index-manifest needs --recovery-index-digest"
fi
[ -r "$image_evidence" ] || refuse "--image-evidence must name a readable record"
[ -r "$selection_record" ] || refuse "--selection-record must name a readable record"
[[ $namespace =~ ^[a-z0-9]([-a-z0-9]*[a-z0-9])?$ ]] || refuse "--namespace must be a Kubernetes name"
[ -n "$node_selector" ] || refuse "--node-selector is required"
[[ $deadline =~ ^[1-9][0-9]*$ ]] && [ "$deadline" -le 43200 ] || refuse "--deadline must be 1..43200 seconds"
[[ $out =~ ^gs://[a-z0-9][-a-z0-9_.]*[a-z0-9]/[A-Za-z0-9._/-]+$ ]] || refuse "--out must be gs://<bucket>/<prefix>"
case "/${out#gs://}/" in
  *//* | */../* | */./*) refuse "--out holds an empty, . or .. path segment" ;;
esac
if [ -n "$kubeconfig" ]; then
  [ -r "$kubeconfig" ] || refuse "--kubeconfig $kubeconfig is not readable"
  export KUBECONFIG=$kubeconfig
fi
manager=(kubectl -n "$namespace")
worker=(kubectl -n "$namespace")
if [ -n "$worker_kubeconfig" ]; then
  [ -r "$worker_kubeconfig" ] || refuse "--worker-kubeconfig $worker_kubeconfig is not readable"
  worker=(env "KUBECONFIG=$worker_kubeconfig" KUBECTL_ROUTE=off kubectl -n "$namespace")
fi
postgres_command=$(bash "$repo_root/.github/scripts/postgres-service-settings.sh" --command)
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$repo_root/scripts/e2e/lib/run-verdict.sh"

run_id="idref-${role}-$(date -u +%Y%m%dT%H%M%SZ)-${head_commit:0:10}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
out_uri="${out%/}/$run_id"
work=$(mktemp -d "$TMPDIR/idref-recovery.XXXXXXXX")
job_name=''
cleanup() {
  local rc=$?
  trap - EXIT INT TERM
  set +e
  if [ "$dry_run" -eq 1 ]; then
    rm -rf "$work"
    exit "$rc"
  fi
  local kept=''
  if [ -n "$job_name" ]; then
    "${manager[@]}" get "job/$job_name" -o json > "$work/manager-job-final.json"
    run_status "$rc" > "$work/launcher.rc"
    printf '%s\n' "${notice:-exact-image recovery exercise}" > "$work/ROLE.txt"
    if ! tar -C "$work" -czf "$work.tar.gz" . ||
      ! gcloud storage cp --if-generation-match=0 "$work.tar.gz" "$out_uri/submitter.tar.gz"; then
      rc=1
      kept=1
    fi
    "${manager[@]}" delete "job/$job_name" --ignore-not-found --wait=false >&2 || rc=1
  fi
  if [ -n "$kept" ]; then
    say "the submitter evidence was not uploaded; it stays in $work" >&2
  else
    rm -rf "$work" "$work.tar.gz"
  fi
  run_verdict "$rc" \
    "${notice:+$notice: }dispatch-identifier-refusals-recovery: PASS: every recovery assertion, the running image binding and both evidence uploads; fill_pass=$fill_pass; recovery_kind=$recovery_kind; selection_record_sha256=$selection_record_sha256; evidence=$out_uri" \
    "${notice:+$notice: }dispatch-identifier-refusals-recovery: FAIL: the recovery exercise, its image binding or its evidence did not pass; fill_pass=$fill_pass${recovery_kind:+; recovery_kind=$recovery_kind}${selection_record_sha256:+; selection_record_sha256=$selection_record_sha256}; evidence=$out_uri"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# A --depth fetch into a complete clone would make it shallow, so only a shallow clone fetches with one.
have_commit() {
  local flag=$1 commit=$2 depth=()
  git -C "$repo_root" cat-file -e "$commit^{commit}" 2>/dev/null && return
  [ "$(git -C "$repo_root" rev-parse --is-shallow-repository)" = true ] && depth=(--depth 1)
  git -C "$repo_root" fetch --quiet --no-tags "${depth[@]}" origin "$commit" >&2 &&
    git -C "$repo_root" cat-file -e "$commit^{commit}" 2>/dev/null ||
    refuse "$flag $commit is not in the checkout and git fetch origin $commit did not bring it"
}
have_commit --recovery-commit "$recovery_commit"
have_commit --head-commit "$head_commit"
if [ "$fill_pass" = forced-retention ]; then
  have_commit --base-commit "$base_commit"
  git -C "$repo_root" merge-base --is-ancestor "$base_commit" "$head_commit" ||
    refuse "--base-commit $base_commit is not an ancestor of --head-commit $head_commit"
fi
cp "$selection_record" "$work/selection-record.json"
selection=$(python3 - "$work" "$recovery_image" "$recovery_commit" "$recovery_index_digest" "$repo_root" "$head_commit" <<'PY'
import hashlib, json, pathlib, re, subprocess, sys

work, image, commit, index_digest, repo, head = sys.argv[1:]
raw = (pathlib.Path(work) / 'selection-record.json').read_bytes()
def need(ok, why):
    if not ok:
        sys.exit(f'dispatch-identifier-refusals-recovery: --selection-record {why}')
try:
    record = json.loads(raw.decode('utf-8'))
except ValueError as err:
    need(False, f'is not UTF-8 JSON: {err}')
need(isinstance(record, dict), 'is not a JSON object')
selected = record.get('selected')
need(isinstance(selected, dict), 'holds no selected object')
kind = selected.get('kind', 'signed')
need(kind in ('signed', 'unsigned-candidate'), f'names selected.kind={kind!r}, neither signed nor unsigned-candidate')
need(isinstance(selected.get('tag'), str) and selected['tag'] != '', 'names no selected.tag')
for key, want in (('tag_commit', commit), ('amd64_platform_digest', image.rsplit('@', 1)[1]), ('index_digest', index_digest)):
    need(selected.get(key) == want, f'names selected.{key}={selected.get(key)!r}, the run names {want!r}')
# No signature ties an unsigned candidate to its source, so its record names the build that made it:
# the release workflow's run of the source commit, building the unmodified release Dockerfile with
# its one build argument, and the image-candidate run that pushed the index.
if kind == 'unsigned-candidate':
    dockerfile, workflow = 'packages/envoy/docker/Dockerfile', '.github/workflows/release-envoy-listener.yaml'
    source = selected.get('source_commit')
    need(index_digest, 'is of kind unsigned-candidate, whose image is an index (image-candidate.yaml pushes one): the run needs --recovery-index-digest and --index-manifest')
    need(source == commit, f'names selected.source_commit={source!r}, the run names {commit!r}')
    need(selected.get('dockerfile') == dockerfile, f"names selected.dockerfile={selected.get('dockerfile')!r}, not {dockerfile!r}")
    blob = subprocess.run(['git', '-C', repo, 'rev-parse', '--verify', '--quiet', f'{commit}:{dockerfile}'], capture_output=True, text=True).stdout.strip()
    need(blob and selected.get('dockerfile_blob') == blob, f"names selected.dockerfile_blob={selected.get('dockerfile_blob')!r}, but the blob of {dockerfile} at the source commit {commit} is {blob or 'none'}")
    need(selected.get('build_args') == [f'LEGION_COMMIT={source}'], f"names selected.build_args={selected.get('build_args')!r}, not exactly ['LEGION_COMMIT={source}']")
    need(selected.get('release_run_head_sha') == source, f"names selected.release_run_head_sha={selected.get('release_run_head_sha')!r}, not the source commit {source!r}")
    need(selected.get('release_run_workflow_path') == workflow, f"names selected.release_run_workflow_path={selected.get('release_run_workflow_path')!r}, not {workflow!r}")
    for key in ('release_run_id', 'candidate_run_id'):
        need(type(selected.get(key)) is int and selected[key] > 0, f'names selected.{key}={selected.get(key)!r}, which is not a GitHub Actions run id')
expectation = record.get('startup_expectation')
need(isinstance(expectation, dict), 'holds no startup_expectation object')
for key, form in (('migrations', r'[0-9]+_[a-z0-9_]+\.up\.sql'), ('recovery_only', r'[a-z_][a-z0-9_]*')):
    names = expectation.get(key)
    need(isinstance(names, list) and all(isinstance(name, str) and re.fullmatch(form, name) for name in names),
         f'startup_expectation.{key} is not a list of names of the form {form}')
    need(len(set(names)) == len(names), f'startup_expectation.{key} names an entry twice')
migrations_dir = 'packages/envoy/internal/dispatch/store/migrations/'
def git(*args):
    return subprocess.run(['git', '-C', repo, *args], check=True, capture_output=True, text=True).stdout
def up_files(rev):
    return {path.rsplit('/', 1)[1] for path in git('ls-tree', '--name-only', rev, migrations_dir).splitlines() if path.endswith('.up.sql')}
derived = sorted(up_files(commit) - up_files(head))
need(sorted(expectation['migrations']) == derived,
     f'startup_expectation.migrations is {sorted(expectation["migrations"])}, but the migrations of {commit} that {head} lacks are {derived}')
need(derived or not expectation['recovery_only'],
     f'startup_expectation.recovery_only is {expectation["recovery_only"]}, but {commit} has no migration that {head} lacks')
sources = [git('show', f'{commit}:{migrations_dir}{name}') for name in derived]
for table in expectation['recovery_only']:
    creates = re.compile(rf'\bcreate\s+table\s+(?:if\s+not\s+exists\s+)?(?:public\.)?{re.escape(table)}(?![a-z0-9_])', re.I)
    need(any(creates.search(source) for source in sources),
         f'startup_expectation.recovery_only names {table}, which no migration of {derived} creates')
(pathlib.Path(work) / 'derived-migrations.json').write_text(json.dumps(derived) + '\n')
print(kind, hashlib.sha256(raw).hexdigest())
PY
)
recovery_kind=${selection% *} selection_record_sha256=${selection#* }
# A rehearsal image is built from T's main with the enforcement merge reverted, never from B, so
# only a recovery run holds its unsigned candidate to B's exact commit.
if [ "$role" = recovery ] && [ "$recovery_kind" = unsigned-candidate ]; then
  git -C "$repo_root" fetch --quiet --no-tags origin +refs/heads/main:refs/remotes/origin/main >&2 ||
    refuse "git fetch origin main failed, so the main that --head-commit $head_commit incorporates is unknown"
  incorporated=$(git -C "$repo_root" merge-base "$head_commit" refs/remotes/origin/main) ||
    refuse "git merge-base $head_commit origin/main finds no commit, so the main that --head-commit $head_commit incorporates is unknown"
  [ "$recovery_commit" = "$incorporated" ] || refuse "--recovery-commit $recovery_commit is not B, the main that --head-commit $head_commit incorporates: git merge-base $head_commit origin/main is $incorporated, and an unsigned candidate R is built from B's exact commit"
fi
cp "$image_evidence" "$work/image-evidence.json"
[ -z "$index_manifest" ] || cp "$index_manifest" "$work/$recovery_kind-index.json"
python3 - "$work" "$recovery_image" "$recovery_commit" "$recovery_index_digest" "$role" "$recovery_kind" <<'PY'
import hashlib, json, pathlib, sys

work, image, commit, index_digest, role, kind = sys.argv[1:]
p = pathlib.Path(work)
raw_evidence = (p / 'image-evidence.json').read_bytes()
evidence = json.loads(raw_evidence)
platform = image.rsplit('@', 1)[1]
def need(ok, why):
    if not ok:
        sys.exit(f'dispatch-identifier-refusals-recovery: {why}')
for key, want in (('image', image), ('platform_digest', platform), ('index_digest', index_digest),
                  ('source_commit', commit), ('role', role)):
    need(evidence.get(key) == want, f'--image-evidence names {key}={evidence.get(key)!r}, the run names {want!r}')
for key in {'recovery': ('signature', 'provenance') if kind == 'signed' else (), 'rehearsal': ('rehearsal_source',)}[role]:
    need(bool(evidence.get(key)), f'--image-evidence holds no {key} record')
result = {'image': image, 'platform_digest': platform, 'index_digest': index_digest, 'source_commit': commit, 'role': role,
          'kind': kind, 'image_evidence_sha256': hashlib.sha256(raw_evidence).hexdigest(), 'member_of_index': False}
if index_digest:
    raw = (p / f'{kind}-index.json').read_bytes()
    actual = 'sha256:' + hashlib.sha256(raw).hexdigest()
    need(actual == index_digest, f'--index-manifest bytes are {actual}, not {index_digest}')
    amd64 = [m for m in json.loads(raw).get('manifests', []) if m.get('platform', {}).get('os') == 'linux' and m.get('platform', {}).get('architecture') == 'amd64']
    need([m.get('digest') for m in amd64] == [platform], f'{platform} is not the one linux/amd64 member of index {index_digest}, whose linux/amd64 members are {[m.get("digest") for m in amd64]}')
    result.update(member_of_index=True, member=amd64[0])
(p / 'index-membership.json').write_text(json.dumps(result, indent=2) + '\n')
PY

# The history the rehearsal judges each row and later write by: every first-parent commit after B
# up to the target main T but the enforcement commit, and the commits from T to the image's source
# that revert it, each with the files it changed.
rehearsal_history='' rehearsal_history_sha256=''
if [ "$role" = rehearsal ]; then
  for pair in "--base-commit:$base_commit" "--enforcement-commit:$enforcement_commit" "--target-commit:$target_commit" "--p-commit:$p_commit" "pre-first-stage seed:$prestage_commit" "warning release:$warning_commit"; do
    have_commit "${pair%%:*}" "${pair#*:}"
  done
  rehearsal_history=$(python3 - "$repo_root" "$base_commit" "$enforcement_commit" "$target_commit" "$recovery_commit" "$prestage_commit" "$warning_commit" <<'PY'
import json, subprocess, sys

repo, base, enforcement, target, image, prestage, warning = sys.argv[1:]
def git(*args, check=True):
    return subprocess.run(['git', '-C', repo, *args], check=check, capture_output=True, text=True)
def need(ok, why):
    if not ok:
        sys.exit(f'dispatch-identifier-refusals-recovery: {why}')
def ancestor(older, newer):
    return git('merge-base', '--is-ancestor', older, newer, check=False).returncode == 0
need(ancestor(base, target), f'--base-commit {base} is not an ancestor of --target-commit {target}')
need(ancestor(target, image), f'--target-commit {target} is not an ancestor of the image source --recovery-commit {image}')
def commits(older, newer, skip=()):
    out = []
    for commit in git('rev-list', '--first-parent', f'{older}..{newer}').stdout.split():
        if commit in skip:
            continue
        files = git('diff-tree', '--no-commit-id', '--name-only', '-r', '-m', '--first-parent', commit).stdout.split('\n')
        out.append({'commit': commit, 'subject': git('log', '-1', '--format=%s', commit).stdout.strip(),
                    'files': sorted({path for path in files if path})})
    return out
tree = lambda commit: git('rev-parse', f'{commit}^{{tree}}').stdout.strip()
print(json.dumps({'b_commit': base, 'enforcement_commit': enforcement, 't_commit': target, 'image_commit': image,
                  'changes': commits(base, target, skip={enforcement}), 'resolution': commits(target, image),
                  'trees': {'b': tree(base), 'enforcement': tree(enforcement), 'image': tree(image),
                            'prestage': tree(prestage), 'warning': tree(warning)}}))
PY
)
  printf '%s\n' "$rehearsal_history" > "$work/rehearsal-history.json"
  rehearsal_history_sha256=$(sha256sum "$work/rehearsal-history.json" | cut -d ' ' -f 1)
fi

export RECOVERY_IMAGE=$recovery_image RECOVERY_COMMIT=$recovery_commit RECOVERY_INDEX_DIGEST=$recovery_index_digest RECOVERY_KIND=$recovery_kind
export RECOVERY_ROLE=$role FILL_PASS=$fill_pass HEAD_COMMIT=$head_commit WARNING_COMMIT=$warning_commit NOTICE=$notice BANNER=$banner SELECTION_RECORD_SHA256=$selection_record_sha256
export RUN_ID=$run_id OUT_URI=$out_uri JOB_NAMESPACE=$namespace NODE_SELECTOR=$node_selector DEADLINE=$deadline
export HARNESS_IMAGE=$harness_image GO_IMAGE=$go_image POSTGRES_IMAGE=$postgres_image POSTGRES_COMMAND=$postgres_command
export BASE_COMMIT=$base_commit ENFORCEMENT_COMMIT=$enforcement_commit TARGET_COMMIT=$target_commit PRESTAGE_COMMIT=$prestage_commit P_COMMIT=$p_commit
export REHEARSAL_PARTS=$rehearsal_parts REHEARSAL_HISTORY=$rehearsal_history REHEARSAL_HISTORY_SHA256=$rehearsal_history_sha256
IMAGE_EVIDENCE=$(cat "$work/image-evidence.json")
MEMBERSHIP_EVIDENCE=$(cat "$work/index-membership.json")
HARNESS_COMMAND="$(declare -f harness_main rehearse drive_wait drive_evidence)"$'\nharness_main\n'
LABELS_JSON=$(jq -cn '$ARGS.positional' --args ${labels[@]+"${labels[@]}"})
ANNOTATIONS_JSON=$(jq -cn '$ARGS.positional' --args ${annotations[@]+"${annotations[@]}"})
export IMAGE_EVIDENCE MEMBERSHIP_EVIDENCE HARNESS_COMMAND LABELS_JSON ANNOTATIONS_JSON
python3 - "$work" <<'PY'
import json, os, pathlib, re, sys

e = os.environ
p = pathlib.Path(sys.argv[1])
def pairs(items, what):
    result = {}
    for item in items:
        key, sep, value = item.partition('=')
        if not sep or not re.fullmatch(r'([a-z0-9]([-a-z0-9.]*[a-z0-9])?/)?[A-Za-z0-9]([-A-Za-z0-9_.]*[A-Za-z0-9])?', key) or key in result:
            sys.exit(f'dispatch-identifier-refusals-recovery: invalid or repeated {what} {item!r}')
        result[key] = value
    return result
postgres = e['POSTGRES_COMMAND'].split()
if len(postgres) < 3 or postgres[0] != 'postgres' or postgres[1::2] != ['-c'] * (len(postgres) // 2):
    sys.exit('dispatch-identifier-refusals-recovery: postgres-service-settings.sh --command printed an unexpected line')
labels = pairs(json.loads(e['LABELS_JSON']), '--label')
annotations = pairs(json.loads(e['ANNOTATIONS_JSON']), '--annotation')
labels.update({'idref.recovery/role': e['RECOVERY_ROLE'], 'idref.recovery/run': e['RUN_ID']})
labels.setdefault('theorem.dev/kind', 'dispatch-identifier-recovery')
session = e.get('OMP_SESSION_ID') or e.get('DISPATCH_SESSION_ID')
if session:
    labels.setdefault('theorem.dev/omp-session', session)
annotations.update({'idref.recovery/recovery-commit': e['RECOVERY_COMMIT'], 'idref.recovery/head-commit': e['HEAD_COMMIT']})
annotations.setdefault('size.theorem.dev/source', 'measured')
annotations.setdefault('size.theorem.dev/held', 'memory: pod 8Gi against 3.26 GiB measured; under gVisor memory goes below the last limit (13Gi) only after a whole run at the lower limit with no OOM kill, and the harness compiles the e2e test binary from an empty Go cache (5.72 GiB peak in the same compile)')
annotations.setdefault('size.theorem.dev/harness', '{"runs":4,"window":"2026-12-15","cpu_mean_max":3.77,"cpu_peak_max":7.42,"mem_peak_max_gib":2.52,"tool":"Cloud Monitoring per container"}')
annotations.setdefault('size.theorem.dev/postgres', '{"runs":4,"window":"2026-12-15","cpu_mean_max":0.12,"cpu_peak_max":0.35,"mem_peak_max_gib":0.64,"tool":"Cloud Monitoring per container"}')
annotations.setdefault('size.theorem.dev/recovery-dispatch', '{"runs":4,"window":"2026-12-15","cpu_mean_max":0.02,"cpu_peak_max":0.13,"mem_peak_max_gib":0.25,"tool":"Cloud Monitoring per container"}')
security = {'allowPrivilegeEscalation': False, 'capabilities': {'drop': ['ALL']}, 'seccompProfile': {'type': 'RuntimeDefault'}}
def resources(cpu, cpu_limit, memory, disk):
    return {'requests': {'cpu': cpu, 'memory': memory, 'ephemeral-storage': disk},
            'limits': {'cpu': cpu_limit, 'memory': memory, 'ephemeral-storage': disk}}
def mount(name, path):
    return {'name': name, 'mountPath': path}
# The image's own user, environment and binary run; only the command around envoy-dispatch is
# this script's, because the image's entrypoint is envoy-listener.
recovery_script = r'''set -eu
srv=''
stop_server() {
  if [ -n "$srv" ]; then kill -TERM "$srv" 2>/dev/null || true; wait "$srv" || true; srv=''; fi
  touch /coord/recovery-stopped
}
trap 'stop_server; exit 0' TERM INT
idle() {
  while :; do sleep 3600 & wait $! || true; done
}
while [ ! -f /coord/start-recovery ]; do
  if [ -f /coord/done ]; then stop_server; idle; fi
  sleep 1
done
printf 'start\n' >> /coord/recovery-starts
if [ -f /coord/recovery-versions.rc ]; then
  printf 'restarted\n' > /coord/recovery-unexpected-exit.rc
  stop_server
  idle
fi
while IFS= read -r row; do
  case "$row" in
    DATABASE_URL=* | DISPATCH_SIGNING_KEY=* | DISPATCH_AGENT_TOKEN=*) export "$row" ;;
    *) printf 'unexpected db.env row\n' > /coord/recovery-unexpected-exit.rc; stop_server; idle ;;
  esac
done < /coord/db.env
export DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1
export DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=8790 DISPATCH_NATS_DISABLED=1
rc=0
/usr/local/bin/envoy-dispatch versions > /coord/recovery-versions.out 2>&1 || rc=$?
printf '%s\n' "$rc" > /coord/recovery-versions.rc.tmp
mv /coord/recovery-versions.rc.tmp /coord/recovery-versions.rc
if [ "$rc" -eq 0 ]; then
  /usr/local/bin/envoy-dispatch > /coord/recovery-dispatch.log 2>&1 &
  srv=$!
  while [ ! -f /coord/done ]; do
    if ! kill -0 "$srv" 2>/dev/null; then
      rc=0
      wait "$srv" || rc=$?
      srv=''
      printf '%s\n' "$rc" > /coord/recovery-unexpected-exit.rc
      break
    fi
    sleep 1
  done
fi
while [ ! -f /coord/done ]; do sleep 1; done
stop_server
idle
'''
inputs = {k.lower(): e[k] for k in ('RECOVERY_ROLE', 'FILL_PASS', 'RECOVERY_KIND', 'RECOVERY_IMAGE', 'RECOVERY_COMMIT', 'RECOVERY_INDEX_DIGEST',
                                    'SELECTION_RECORD_SHA256', 'HEAD_COMMIT', 'WARNING_COMMIT', 'RUN_ID', 'OUT_URI', 'NOTICE',
                                    'HARNESS_IMAGE', 'GO_IMAGE', 'POSTGRES_IMAGE', 'POSTGRES_COMMAND')}
inputs['derived_migrations'] = json.loads((p / 'derived-migrations.json').read_text())
rehearsal = e['RECOVERY_ROLE'] == 'rehearsal'
if rehearsal:
    inputs.update({k.lower(): e[k] for k in ('BASE_COMMIT', 'ENFORCEMENT_COMMIT', 'TARGET_COMMIT', 'PRESTAGE_COMMIT',
                                             'P_COMMIT', 'REHEARSAL_PARTS', 'REHEARSAL_HISTORY_SHA256')})
retention = e['FILL_PASS'] == 'forced-retention'
if retention:
    inputs['base_commit'] = e['BASE_COMMIT']
(p / 'inputs.json').write_text(json.dumps(inputs, indent=2) + '\n')
env = {k: e[k] for k in ('RECOVERY_ROLE', 'FILL_PASS', 'RECOVERY_IMAGE', 'RECOVERY_COMMIT', 'RECOVERY_INDEX_DIGEST', 'HEAD_COMMIT',
                         'WARNING_COMMIT', 'OUT_URI', 'NOTICE', 'BANNER', 'IMAGE_EVIDENCE', 'MEMBERSHIP_EVIDENCE', 'SELECTION_RECORD_SHA256',
                         'DEADLINE')}
if retention:
    env['BASE_COMMIT'] = e['BASE_COMMIT']
# The record's exact bytes, so that the test's digest of the file it reads is the one recorded here.
env.update({'SELECTION_RECORD': (p / 'selection-record.json').read_bytes().decode('utf-8'),
            'INPUT_MANIFEST': json.dumps(inputs), 'PATH': '/toolchain/go/bin:/usr/local/bin:/usr/bin:/bin',
            'HOME': '/work/home', 'TMPDIR': '/work/tmp', 'GOCACHE': '/work/gocache', 'GOMODCACHE': '/work/gomod',
            'CGO_ENABLED': '0'})
pod_uid = {'name': 'POD_UID', 'valueFrom': {'fieldRef': {'apiVersion': 'v1', 'fieldPath': 'metadata.uid'}}}
rehearsal_controls = ['TestIdentifierRehearsalRequestVariantsKeepCRLF', 'TestIdentifierRehearsalAnswersKeepBsOwnRefusals',
                      'TestIdentifierRehearsalCodeCensusNamesEachKeptCall', 'TestIdentifierRehearsalImageBindingRefusesSourceFallback',
                      'TestIdentifierRehearsalLaterWritesAreFunctionsNeitherTreeHolds', 'TestIdentifierRehearsalDefaultEnvoyIsReadFromTheTree']
containers = []
if rehearsal:
    env.update({k: e[k] for k in ('BASE_COMMIT', 'ENFORCEMENT_COMMIT', 'PRESTAGE_COMMIT', 'P_COMMIT', 'REHEARSAL_HISTORY', 'REHEARSAL_PARTS')})
    env['REHEARSAL_CONTROLS'] = ' '.join(rehearsal_controls)
    trees = json.loads(e['REHEARSAL_HISTORY'])['trees']
    cli = '/packages/envoy-client/bin/dispatch.ts'
    prefix = 'IDENTIFIER_REFUSALS_E2E_'
    drive = {
        'DISPATCH_TEST_DATABASE_URL': 'postgres://postgres:ci@127.0.0.1:5432/postgres?sslmode=disable',
        prefix + 'MODE': 'rehearsal', prefix + 'EVIDENCE_DIR': '/work/rehearsal/out/harness', prefix + 'ISSUER_BIN': '/work/bin-issuer',
        prefix + 'BASE_BIN': '/work/bin-b', prefix + 'BASE_COMMIT': e['BASE_COMMIT'], prefix + 'BASE_CLI': '/work/base' + cli,
        prefix + 'BASE_LISTENER_BIN': '/work/bin-b-listener', prefix + 'B_APIHOST_BIN': '/work/bin-b-apihost',
        prefix + 'BASE_TREE': '/work/base', prefix + 'BASE_TREE_ID': trees['b'],
        # The image's own executables, which the test starts as its children inside this container.
        prefix + 'DISPATCH_BIN': '/usr/local/bin/envoy-dispatch', prefix + 'DISPATCH_COMMIT': e['RECOVERY_COMMIT'],
        prefix + 'DISPATCH_CLI': '/work/image-src' + cli, prefix + 'LISTENER_BIN': '/usr/local/bin/envoy-listener',
        prefix + 'H_APIHOST_BIN': '/work/bin-image-apihost', prefix + 'HEAD_TREE': '/work/image-src', prefix + 'HEAD_TREE_ID': trees['image'],
        prefix + 'WARNING_BIN': '/work/bin-w', prefix + 'WARNING_COMMIT': e['WARNING_COMMIT'], prefix + 'WARNING_CLI': '/work/warning' + cli,
        prefix + 'WARNING_LISTENER_BIN': '/work/bin-w-listener', prefix + 'WARNING_TREE': '/work/warning', prefix + 'WARNING_TREE_ID': trees['warning'],
        prefix + 'PRESTAGE_SEED_BIN': '/work/bin-prestage', prefix + 'PRESTAGE_SEED_COMMIT': e['PRESTAGE_COMMIT'],
        prefix + 'PRESTAGE_SEED_TREE': '/work/prestage', prefix + 'PRESTAGE_SEED_TREE_ID': trees['prestage'],
        'IDENTIFIER_REFUSALS_RECOVERY_IMAGE': e['RECOVERY_IMAGE'], 'IDENTIFIER_REFUSALS_RECOVERY_INDEX_DIGEST': e['RECOVERY_INDEX_DIGEST'],
        'IDENTIFIER_REFUSALS_REHEARSAL_IMAGE_BINDING': '/work/rehearsal/image-binding.json',
        'IDENTIFIER_REFUSALS_REHEARSAL_EVIDENCE_DIR': '/work/rehearsal/out', 'IDENTIFIER_REFUSALS_REHEARSAL_HISTORY': '/work/rehearsal/history.json',
        'IDENTIFIER_REFUSALS_REHEARSAL_H_TREE': '/work/enforcement', 'IDENTIFIER_REFUSALS_REHEARSAL_PARTS': e['REHEARSAL_PARTS'],
        # The enforcing P's API-host harness, whose lone-CR claim answers the rehearsal's must differ from.
        'IDENTIFIER_REFUSALS_REHEARSAL_P_APIHOST_BIN': '/work/bin-p-apihost', 'IDENTIFIER_REFUSALS_REHEARSAL_P_COMMIT': e['P_COMMIT'],
        'REHEARSAL_RUN': '^(TestIdentifierRefusalsRehearsalLive|' + '|'.join(rehearsal_controls) + ')$',
        'HOME': '/work/rehearsal/home', 'TMPDIR': '/work/rehearsal/tmp', 'GOCACHE': '/work/gocache', 'GOMODCACHE': '/work/gomod',
        'PATH': '/work/tools:/toolchain/go/bin:/usr/local/bin:/usr/bin:/bin', 'CGO_ENABLED': '0',
    }
    # The image's container runs the test binary the harness compiled, so each Dispatch process of
    # the rehearsal role is the image's own executable, a child the test reads through /proc. Its
    # binding names the image, its digests, its source, this container and the pod.
    # The wrapper writes the test's status to rehearsal.rc as the test binary ends and, however it
    # ends itself, its own status to rehearsal.exit, the record the harness's wait ends on when no
    # rc comes. On the pod's TERM, and once the harness is done, it sends the running test SIGQUIT
    # once, on which the Go runtime writes every goroutine's stack to the log and exits 2.
    drive_script = r'''set -eu
test_pid='' stopping='' quit_sent=''
trap 'printf "%s\n" "$?" > /coord/rehearsal.exit.tmp; mv /coord/rehearsal.exit.tmp /coord/rehearsal.exit' EXIT
stop() {
  stopping=1
  if [ -n "$test_pid" ] && [ -z "$quit_sent" ]; then
    quit_sent=1
    kill -QUIT "$test_pid" 2>/dev/null || true
  fi
}
trap stop TERM INT HUP
until [ -f /coord/rehearsal-start ]; do
  if [ -f /coord/harness-done ] || [ -n "$stopping" ]; then exit 0; fi
  sleep 2
done
budget=$(cat /coord/rehearsal-start)
case "$budget" in
  '' | *[!0-9]* | 0*) echo "rehearsal-start holds no whole number of seconds above 0: $budget" >&2; exit 1 ;;
esac
printf '{"image":"%s","platform_digest":"%s","index_digest":"%s","source_commit":"%s","container":"rehearsal","pod_uid":"%s"}\n' \
  "$IDENTIFIER_REFUSALS_RECOVERY_IMAGE" "${IDENTIFIER_REFUSALS_RECOVERY_IMAGE##*@}" "$IDENTIFIER_REFUSALS_RECOVERY_INDEX_DIGEST" \
  "$IDENTIFIER_REFUSALS_E2E_DISPATCH_COMMIT" "$POD_UID" > /work/rehearsal/image-binding.json
cd /work/head/packages/envoy/cmd/dispatch
/work/rehearsal/dispatch.test -test.run "$REHEARSAL_RUN" -test.count=1 -test.v -test.timeout="${budget}s" > /work/rehearsal/go-test.log 2>&1 &
test_pid=$!
[ -z "$stopping" ] || stop
(
  trap - EXIT TERM INT HUP
  until [ -f /coord/harness-done ]; do sleep 2; done
  kill -TERM $$
) &
watcher=$!
rc=''
until [ -n "$rc" ]; do
  if wait "$test_pid"; then rc=0; else rc=$?; fi
  # A trapped signal ends the wait with a status over 128 while the test runs on.
  if kill -0 "$test_pid" 2>/dev/null; then rc=''; fi
done
kill "$watcher" 2>/dev/null || true
printf '%s\n' "$rc" > /coord/rehearsal.rc.tmp
mv /coord/rehearsal.rc.tmp /coord/rehearsal.rc
'''
    # With every part the drive runs the R4 cases, whose test process alone held 16.25 GiB in
    # r4/refusal/id-ambiguous-deleted-by in the census at 3d119549 (its mem: lines); the inventory
    # rows and the first R4 cases held the drive's container under 1.6 GiB.
    drive_memory = '8Gi' if e['REHEARSAL_PARTS'] == 'inventory' else '24Gi'
    containers.append({'name': 'rehearsal', 'image': e['RECOVERY_IMAGE'],
                       'securityContext': dict(security, runAsNonRoot=True, runAsUser=1000, runAsGroup=1000),
                       'env': [{'name': k, 'value': v} for k, v in drive.items()] + [pod_uid],
                       'volumeMounts': [mount('work', '/work'), mount('toolchain', '/toolchain'), mount('coord', '/coord')],
                       'command': ['/bin/sh', '-c', drive_script], 'resources': resources('3', '6', drive_memory, '4Gi')})
pod = {
    'restartPolicy': 'Never', 'automountServiceAccountToken': False, 'enableServiceLinks': False,
    'runtimeClassName': 'gvisor', 'activeDeadlineSeconds': int(e['DEADLINE']),
    # At the Job's deadline the pod's TERM leaves the harness this long for finish: its waits for
    # the recovery and drive containers to stop, each at most 60 s, and the evidence upload.
    'terminationGracePeriodSeconds': 150,
    'nodeSelector': pairs(e['NODE_SELECTOR'].split(','), '--node-selector pair'),
    'volumes': [
        {'name': 'work', 'emptyDir': {'sizeLimit': '28Gi' if rehearsal else '8Gi'}},
        {'name': 'toolchain', 'emptyDir': {'sizeLimit': '2Gi'}},
        {'name': 'pgdata', 'emptyDir': {'medium': 'Memory', 'sizeLimit': '2Gi'}},
        {'name': 'pgshm', 'emptyDir': {'medium': 'Memory', 'sizeLimit': '1Gi'}},
        {'name': 'coord', 'emptyDir': {'sizeLimit': '256Mi'}},
    ],
    'initContainers': [
        {'name': 'go-toolchain', 'image': e['GO_IMAGE'],
         'command': ['/bin/sh', '-c', 'cp -a /usr/local/go /toolchain/go'],
         'volumeMounts': [mount('toolchain', '/toolchain')], 'resources': resources('1', '2', '1Gi', '1Gi')},
        {'name': 'postgres', 'image': e['POSTGRES_IMAGE'], 'restartPolicy': 'Always',
         'args': postgres,
         'env': [{'name': 'POSTGRES_PASSWORD', 'value': 'ci'}, {'name': 'POSTGRES_INITDB_ARGS', 'value': '--auth-host=scram-sha-256'}],
         'volumeMounts': [mount('pgdata', '/var/lib/postgresql'), mount('pgshm', '/dev/shm')],
         'resources': resources('500m', '2', '1536Mi', '1Gi')},
        {'name': 'recovery-dispatch', 'image': e['RECOVERY_IMAGE'], 'restartPolicy': 'Always', 'securityContext': security,
         'command': ['/bin/sh', '-c', recovery_script], 'volumeMounts': [mount('coord', '/coord')],
         'resources': resources('250m', '2', '512Mi', '1Gi')},
    ],
    'containers': [
        {'name': 'harness', 'image': e['HARNESS_IMAGE'],
         'securityContext': dict(security, runAsNonRoot=True, runAsUser=1000, runAsGroup=1000),
         'env': [{'name': k, 'value': v} for k, v in env.items()] + [pod_uid],
         'volumeMounts': [mount('work', '/work'), mount('toolchain', '/toolchain'), mount('coord', '/coord')],
         'command': ['/bin/bash', '-c', e['HARNESS_COMMAND']], 'resources': resources('4', '6', '6Gi', '28Gi' if rehearsal else '8Gi')},
    ] + containers,
}
job = {
    'apiVersion': 'batch/v1', 'kind': 'Job',
    'metadata': {'generateName': f"idref-{e['RECOVERY_ROLE']}-", 'namespace': e['JOB_NAMESPACE'],
                 'labels': labels, 'annotations': annotations},
    'spec': {'backoffLimit': 0, 'podReplacementPolicy': 'Failed', 'ttlSecondsAfterFinished': 86400,
             'activeDeadlineSeconds': int(e['DEADLINE']),
             'template': {'metadata': {'labels': labels, 'annotations': annotations}, 'spec': pod}},
}
(p / 'job.json').write_text(json.dumps(job, indent=2) + '\n')
PY

managed_by=$("${manager[@]}" create --dry-run=server -f "$work/job.json" -o jsonpath='{.spec.managedBy}')
[ "$managed_by" = kueue.x-k8s.io/multikueue ] ||
  refuse "server dry-run spec.managedBy=$managed_by, want kueue.x-k8s.io/multikueue"
if [ "$dry_run" -eq 1 ]; then
  say "server dry-run managedBy=$managed_by"
  while IFS= read -r line; do say "$line"; done < "$work/job.json"
  exit 0
fi

job_name=$("${manager[@]}" create -f "$work/job.json" -o jsonpath='{.metadata.name}')
say "created Job $namespace/$job_name role=$role evidence=$out_uri"
end=$((SECONDS + deadline + 1800))
pod_name='' image_id='' harness_started='' rehearsal_image_id='' condition=''
while [ "$SECONDS" -lt "$end" ]; do
  if "${worker[@]}" get pods -l "batch.kubernetes.io/job-name=$job_name" -o json > "$work/pods.json" 2>> "$work/pods-read.stderr"; then
    pod_name=$(jq -r '.items[0].metadata.name // empty' "$work/pods.json")
    image_id=$(jq -r '.items[0].status.initContainerStatuses[]? | select(.name == "recovery-dispatch") | .imageID // empty' "$work/pods.json")
    harness_started=$(jq -r '.items[0].status.containerStatuses[]? | select(.name == "harness") | (.state.running.startedAt // .state.terminated.startedAt // empty)' "$work/pods.json")
    rehearsal_image_id=$(jq -r '.items[0].status.containerStatuses[]? | select(.name == "rehearsal") | .imageID // empty' "$work/pods.json")
    [ -z "$image_id" ] || [ -z "$harness_started" ] || { [ "$role" = rehearsal ] && [ -z "$rehearsal_image_id" ]; } || break
  fi
  condition=$("${manager[@]}" get "job/$job_name" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' || true)
  case " $condition " in *" Failed "* | *" Complete "*) break ;; esac
  sleep 3
done
[ -n "$pod_name" ] && [ -n "$image_id" ] || refuse "no running recovery-dispatch imageID was read (Job condition: ${condition:-none})"
cp "$work/pods.json" "$work/running-pod.json"
running_digest=${image_id##*@}
if [ "$running_digest" = "${recovery_image##*@}" ]; then
  say "verified running imageID=$image_id is the pinned platform image"
elif [ -n "$recovery_index_digest" ] && [ "$running_digest" = "$recovery_index_digest" ]; then
  say "verified running imageID=$image_id is the $recovery_kind index whose linux/amd64 member is the pinned platform image"
else
  refuse "running imageID $image_id is neither $recovery_image nor its verified $recovery_kind index"
fi
printf '%s\n' "$image_id" > "$work/running-image-id.txt"
follow_since=''
while :; do
  "${worker[@]}" logs -f "pod/$pod_name" -c harness --timestamps ${follow_since:+"--since-time=$follow_since"} \
    2>> "$work/harness-follow.stderr" | while IFS= read -r line; do
    printf '%s\n' "$line" >> "$work/harness-follow.log"
    printf '%s\n' "${line#* }"
  done || true
  [ ! -s "$work/harness-follow.log" ] || follow_since=$(tail -n 1 "$work/harness-follow.log" | cut -d ' ' -f 1)
  harness_running=$("${worker[@]}" get pods -l "batch.kubernetes.io/job-name=$job_name" \
    -o jsonpath='{.items[0].status.containerStatuses[?(@.name=="harness")].state.running.startedAt}' 2>> "$work/pods-read.stderr" || true)
  [ -n "$harness_running" ] || break
  say "the harness log stream ended while the harness runs; following it again from ${follow_since:-its start}"
done
condition=''
while [ "$SECONDS" -lt "$end" ]; do
  condition=$("${manager[@]}" get "job/$job_name" -o jsonpath='{.status.conditions[?(@.status=="True")].type}' || true)
  case " $condition " in *" Failed "* | *" Complete "*) break ;; esac
  sleep 3
done
case " $condition " in
  *" Failed "*) refuse "Job conditions: $condition" ;;
  *" Complete "*) ;;
  *) refuse "Job conditions: ${condition:-none} at the launcher's deadline" ;;
esac
# The drive's results are provisional until the image its container ran is read here: no process
# in the pod can read the pod's status. The read is the running pod's, since MultiKueue removes the
# worker's copy of the Job, and its pod, once the Job completes.
if [ "$role" = rehearsal ]; then
  rehearsal_pod_uid=$(jq -r '.items[0].metadata.uid // empty' "$work/running-pod.json")
  rehearsal_digest=${rehearsal_image_id##*@}
  if [ -z "$rehearsal_image_id" ]; then
    refuse "the rehearsal container reports no imageID, so its drive stays unbound to the image"
  elif [ "$rehearsal_digest" != "${recovery_image##*@}" ] && { [ -z "$recovery_index_digest" ] || [ "$rehearsal_digest" != "$recovery_index_digest" ]; }; then
    refuse "the rehearsal container ran imageID $rehearsal_image_id, neither $recovery_image nor its verified $recovery_kind index"
  fi
  printf 'container=rehearsal pod_uid=%s image_id=%s\n' "$rehearsal_pod_uid" "$rehearsal_image_id" > "$work/rehearsal-image-id.txt"
  say "verified the rehearsal drive ran in imageID=$rehearsal_image_id (pod $rehearsal_pod_uid)"
fi
run_end
