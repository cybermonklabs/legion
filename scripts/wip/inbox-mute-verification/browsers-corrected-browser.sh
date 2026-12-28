#!/usr/bin/env bash
set -euo pipefail

base=aa62557f101de9f42246b66d96923bda4d843016
service=57b9e59688aeda5206f123bb222e81766b4794d9
[[ $# == 0 ]] || { echo 'The acceptance run takes its mode and revisions from pinned run-plan.json.' >&2; exit 64; }
: "${RT_SECOND_ROOT:?run with the pinned service and the immutable base as --second-ref}"
: "${RT_INPUTS:?run with generation-and-SHA-pinned --input files}"
: "${LEGION_TEST_PG_DSN:?the build service must provision PostgreSQL for this job}"
[[ $RT_SECOND_ROOT == /work/second && $RT_INPUTS == /work/in ]]
[[ -z ${PLAYWRIGHT_BASE_URL:-} && -z ${PLAYWRIGHT_DATABASE_URL:-} && -z ${DISPATCH_E2E_REUSE_SERVERS:-} ]]
[[ $(git rev-parse HEAD) == "$service" ]]
[[ $(git -C "$RT_SECOND_ROOT" rev-parse HEAD) == "$base" ]]
node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); if (!["127.0.0.1", "localhost", "[::1]"].includes(u.hostname) || u.searchParams.has("host") || u.searchParams.has("hostaddr") || !["postgres:","postgresql:"].includes(u.protocol)) throw Error("Expected the runner’s loopback PostgreSQL");'

plan=$(node -e '
  const {readFileSync} = require("node:fs");
  const {mode, a, b} = JSON.parse(readFileSync(process.argv[1], "utf8"));
  const base = process.argv[2];
  const sha = value => typeof value === "string" && /^[0-9a-f]{40}$/.test(value);
  const ref = value => typeof value === "string" && /^refs\/[A-Za-z0-9._/-]+$/.test(value);
  if (!sha(a?.commit) || !ref(a.ref) || a.commit === base) throw Error("run-plan.json must pin build A by commit and bundled ref");
  if (mode === "held-legacy" && b?.commit === base && b.ref === undefined) {
    console.log(mode, a.commit, a.ref, base, "-");
  } else if (mode === "active-prepared" && sha(b?.commit) && ref(b.ref) && b.commit !== base && b.commit !== a.commit) {
    console.log(mode, a.commit, a.ref, b.commit, b.ref);
  } else {
    throw Error("run-plan.json must pin held-legacy to the actual baseline, or active-prepared to a distinct prepared build B");
  }
' "$RT_INPUTS/run-plan.json" "$base")
read -r mode candidate bundled_ref previous previous_ref <<< "$plan"
git check-ref-format "$bundled_ref"
if [[ $mode == active-prepared ]]; then
  git check-ref-format "$previous_ref"
  active=on
  prepared="$RT_INPUTS/prepared.bundle"
  [[ -r $prepared ]]
else
  active=off
  [[ ! -e $RT_INPUTS/prepared.bundle ]]
fi

trees=$(mktemp -d "${TMPDIR:?the build service must supply writable scratch space}/thread-mute-acceptance.XXXXXXXX")
artifacts=/work/thread-mute-acceptance-results
mkdir -p "$artifacts"

make_checkout() {
  local destination=$1
  git init -q "$destination" &&
    git -C "$destination" fetch -q --update-shallow --depth=1 "file://$RT_SECOND_ROOT" HEAD &&
    git -C "$destination" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD &&
    [[ $(git -C "$destination" rev-parse HEAD) == "$base" ]]
}

checkout_bundle() {
  local source=$1 dir=$2 commit=$3 ref=$4
  make_checkout "$dir" &&
    git -C "$dir" bundle verify "$source" &&
    git -C "$dir" fetch -q "$source" "$ref" &&
    git -C "$dir" -c advice.detachedHead=false checkout -q --detach FETCH_HEAD &&
    [[ $(git -C "$dir" rev-parse HEAD) == "$commit" ]] &&
    git -C "$dir" merge-base --is-ancestor "$base" "$commit"
}

make_checkout "$trees/harness"
checkout_bundle "$RT_INPUTS/candidate.bundle" "$trees/current" "$candidate" "$bundled_ref"
if [[ $mode == active-prepared ]]; then
  checkout_bundle "$prepared" "$trees/previous" "$previous" "$previous_ref"
  previous_tree="$trees/previous"
  sha256sum "$prepared"
else
  previous_tree="$trees/harness"
fi
printf 'THREAD_MUTE_SOURCE mode=%s service=%s base_harness=%s previous=%s current=%s current_mute=%s previous_mute=off\n' \
  "$mode" "$service" "$base" "$previous" "$candidate" "$active"
[[ $candidate == d7b7afed0da74a83c3773b06f20e895e04eef3cb ]]
[[ $(git -C "$trees/current" rev-parse HEAD^{tree}) == c468906df74f7da9e25a0fc7f23549177232b20a ]]
[[ $(git -C "$trees/current" rev-parse HEAD^1^2) == 7723b7bb9940fb53160baed42a8158879c122b7c ]]
printf 'QUALIFY_COMMIT %s %s\n' "$candidate" "$(git -C "$trees/current" rev-parse HEAD^{tree})"
if [[ $mode == active-prepared ]]; then
  [[ $previous == 5405ab129600a57d181b817617f355d3ae094b3e && $(git -C "$trees/current" rev-parse HEAD^1^1) == 44ea7cb001b3b049ccb75626481ae47afd528025 && $(git -C "$trees/current" rev-parse HEAD^1^1^1^1^1) == "$previous" ]]
  printf 'PREPARED_COMMIT %s %s\n' "$previous" "$(git -C "$trees/previous" rev-parse HEAD^{tree})"
  [[ $(git -C "$trees/previous" rev-parse HEAD^{tree}) == c9cb053c0a86b99b3045e52a05951cc58538c5a2 ]]
fi
sha256sum "$RT_INPUTS/run-plan.json" "$RT_INPUTS/run-thread-mute-acceptance.sh" \
  "$RT_INPUTS/thread-mute-acceptance.multiprocess.e2e.ts" "$RT_INPUTS/candidate.bundle"

install_contracts() (
  cd "$1" &&
    /work/bin/rt-npm-cache bun install --frozen-lockfile &&
    cd "$1/packages/dispatch" &&
    bun run build:contracts
)

build() (
  set -euo pipefail
  local checkout=$1 commit=$2 output=$3 enabled=$4
  mkdir -p "$output"
  install_contracts "$checkout"
  cd "$checkout/packages/dispatch"
  DISPATCH_BUILD="$commit" bun run build:web:test
  cp -R "$checkout/packages/dispatch/web/dist" "$output/web"
  cd "$checkout/packages/envoy"
  go build -tags testhooks -ldflags "-X main.buildCommit=$commit" -o "$output/dispatch-server" ./cmd/dispatch
  printf '#!/usr/bin/env bash\nexec env DISPATCH_INBOX_MUTE_ENABLED=%s "$(dirname "$0")/dispatch-server" "$@"\n' \
    "$enabled" > "$output/envoy-dispatch"
  chmod u+x "$output/envoy-dispatch"
  printf '%s\n' "$commit" > "$output/COMMIT"
  sha256sum "$output/dispatch-server" "$output/envoy-dispatch" "$output/web/index.html"
)

build "$previous_tree" "$previous" "$trees/old-build" off
build "$trees/current" "$candidate" "$trees/current-build" "$active"
if [[ $mode == active-prepared ]]; then install_contracts "$trees/harness"; fi
cd "$trees/harness/packages/dispatch"
scenario=thread-mute-acceptance.multiprocess.e2e.ts
[[ ! -e "e2e/$scenario" ]]
cp "$RT_INPUTS/$scenario" "e2e/$scenario"

fresh_database() {
  local name=$1 dsn
  psql -Xq -v ON_ERROR_STOP=1 "$LEGION_TEST_PG_DSN" -c "create database $name" >&2
  dsn=$(node -e 'const u = new URL(process.env.LEGION_TEST_PG_DSN); u.pathname = "/" + process.argv[1]; console.log(u.href)' "$name")
  psql -Xq -v ON_ERROR_STOP=1 "$dsn" -c 'create extension if not exists vector' >&2
  [[ $(psql -XqtA -v ON_ERROR_STOP=1 "$dsn" -c 'select current_database()') == "$name" ]]
  printf '%s' "$dsn"
}

run_browser() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE -u DISPATCH_E2E_SIGNIN -u DISPATCH_INBOX_MUTE_ENABLED \
    THREAD_MUTE_ACCEPTANCE_MODE="$mode" DATABASE_URL="$dsn" DISPATCH_E2E_PROCESSES=2 \
    DISPATCH_E2E_IDENTITY=cookie DISPATCH_E2E_MODELS=fake \
    DISPATCH_E2E_SERVER_BIN="$trees/current-build/${entry:-envoy-dispatch}" \
    DISPATCH_E2E_WEB_DIST="$trees/current-build/web" \
    DISPATCH_E2E_WEB_DIST_B="$trees/${oldSlot:-old-build}/web" \
    DISPATCH_E2E_BINARY_B="$trees/${oldSlot:-old-build}/envoy-dispatch" \
    bun x --no-install playwright test -c e2e/playwright.config.ts --project=chromium \
    --grep "$match" --workers=1 --retries=0 "$@" "e2e/$scenario"
}

one_case() {
  local name=$1 match=$2 selected dsn
  dsn=$(fresh_database "mute_$name")
  if ! selected=$(run_browser --list --reporter=list 2>&1); then
    printf '%s\n' "$selected"
    echo "UNKNOWN: Playwright could not enumerate $name" >&2
    exit 65
  fi
  printf '%s\n' "$selected"
  if ! grep -Eq 'Total: 1 test in 1 file$' <<< "$selected" || ! grep -Eq "$match" <<< "$selected"; then
    echo "UNKNOWN: expected exactly one Chromium case for $name" >&2
    exit 65
  fi
  run_browser --trace=on --reporter=list --output="$artifacts/$name" | tee "$artifacts/$name.log"
  grep -Eq '^  1 passed' "$artifacts/$name.log"
  if [[ $name != committed && $name != original ]]; then
    grep -Fq "THREAD_MUTE {\"event\":\"complete\",\"mode\":\"$mode\"," "$artifacts/$name.log"
  fi
}

status=0
entry=envoy-dispatch
record_case() {
  set +e
  (set -e; one_case "$@")
  local rc=$?
  set -e
  if ((rc != 0)); then status=1; fi
}
if [[ $mode == active-prepared ]]; then
  record_case retry "@mute-$mode$"
  set +e
  (
    set -e
    mode=held-pair
    status=0
    scenario=thread-mute-held.multiprocess.e2e.ts
    [[ ! -e "e2e/$scenario" ]]
    cp "$RT_INPUTS/$scenario" "e2e/$scenario"
    sed 's/DISPATCH_INBOX_MUTE_ENABLED=on /DISPATCH_INBOX_MUTE_ENABLED=off /' "$trees/current-build/envoy-dispatch" > "$trees/current-build/held-dispatch"
    chmod u+x "$trees/current-build/held-dispatch"
    grep -F 'DISPATCH_INBOX_MUTE_ENABLED=off ' "$trees/current-build/held-dispatch" "$trees/old-build/envoy-dispatch"
    cmp "$trees/current-build/held-dispatch" "$trees/old-build/envoy-dispatch"
    printf 'HELD_PAIR mode=%s current=%s previous=%s current_mute=off previous_mute=off\n' "$mode" "$candidate" "$previous"
    sha256sum "$RT_INPUTS/$scenario" "$trees/current-build/held-dispatch"
    entry=held-dispatch
    record_case held "@mute-$mode$"
    exit "$status"
  )
  held_status=$?
  set -e
  if ((held_status != 0)); then status=1; fi
  scenario=thread-mute-lifecycle.multiprocess.e2e.ts
  [[ ! -e "e2e/$scenario" ]]
  cp "$RT_INPUTS/$scenario" "e2e/$scenario"
  committed_case="a prepared earlier web client labels and restores a muted thread"
else
  committed_case="the original server refuses a valid Mute and its Inbox offers only Dismiss"
fi
record_case lifecycle "@mute-$mode$"
cd "$trees/current/packages/dispatch"
scenario=two-builds.multiprocess.e2e.ts
record_case committed "$committed_case"
if [[ $mode == active-prepared ]]; then
  single() {
  local name=$1 binary=$2 dsn=$3
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE -u DISPATCH_E2E_SIGNIN -u DISPATCH_INBOX_MUTE_ENABLED \
    DATABASE_URL="$dsn" DISPATCH_E2E_PROCESSES=1 \
    DISPATCH_E2E_IDENTITY=cookie DISPATCH_E2E_MODELS=fake \
    DISPATCH_E2E_SERVER_BIN="$binary" \
    DISPATCH_E2E_WEB_DIST="$trees/current-build/web" \
    bunx playwright test --config e2e/playwright.config.ts --project=chromium e2e/inbox-dismiss.e2e.ts -g muted ${4:-} \
    --workers=1 --retries=0 --trace=on --reporter=list --output="$artifacts/$name" | tee "$artifacts/$name.log"
  }
  red=$(fresh_database mute_negative)
  clean=$(fresh_database mute_clean)
  (
    cd "$trees/current"
    git apply --check "$RT_INPUTS/unmute.patch"
    git apply "$RT_INPUTS/unmute.patch"
    git diff -- packages/envoy/internal/dispatch/store/migrations
    go -C packages/envoy build -tags testhooks -ldflags "-X main.buildCommit=unmute-negative" -o "$trees/unmute-negative" ./cmd/dispatch
    git apply -R "$RT_INPUTS/unmute.patch"
    git diff --exit-code -- packages/envoy/internal/dispatch/store/migrations
  )
  single stock_selection "$trees/current-build/envoy-dispatch" "$clean" --list
  grep -Fxq 'Total: 1 test in 1 file' "$artifacts/stock_selection.log"
  grep -Fq '[chromium] › inbox-dismiss.e2e.ts:215:1 › a muted thread stays out of the Inbox until Move to Inbox @phone' "$artifacts/stock_selection.log"
  rc=0
  single negative "$trees/unmute-negative" "$red" || rc=$?
  if [[ $rc == 1 ]] && grep -Fq 'inbox-dismiss.e2e.ts:289:' "$artifacts/negative.log" && grep -Fq '1 failed' "$artifacts/negative.log"; then
    echo 'MUTANT CAUGHT unmute trigger missing after Move to Inbox'
  else
    echo 'UNKNOWN: missing unmute trigger did not fail at the unread assertion'
    status=1
  fi
  single unmute "$trees/current-build/envoy-dispatch" "$clean" || status=1
  grep -Fq 'a muted thread stays out of the Inbox until Move to Inbox' "$artifacts/unmute.log" || status=1
  grep -Eq '^  1 passed' "$artifacts/unmute.log" || status=1

  build "$trees/harness" "$base" "$trees/original-build" off
  oldSlot=original-build
  mode=held-legacy
  entry=held-dispatch
  cmp "$trees/current-build/held-dispatch" "$trees/original-build/envoy-dispatch"
  printf 'LEGACY_SOURCE current=%s previous=%s current_mute=off previous_mute=off\n' "$candidate" "$base"
  cd "$trees/harness/packages/dispatch"
  scenario=thread-mute-legacy.multiprocess.e2e.ts
  [[ ! -e "e2e/$scenario" ]]
  cp "$RT_INPUTS/$scenario" "e2e/$scenario"
  record_case legacy "@mute-held-legacy$"
  cd "$trees/current/packages/dispatch"
  scenario=two-builds.multiprocess.e2e.ts
  record_case original "the original server refuses a valid Mute and its Inbox offers only Dismiss"
  mode=active-prepared
  oldSlot=old-build
  entry=envoy-dispatch
  repo="$trees/current"
  work="$trees"
  out="$artifacts"
file=inbox-dismiss.e2e.ts
phone='a muted thread stays out of the Inbox until Move to Inbox @phone'
done_title='m mutes an already dismissed thread and keeps it selected in Done'
drawer='the desktop pane and the Inbox drawer offer the same Mute action'
pane='direct desktop reading pane Mute writes the selected thread'
play() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE -u DISPATCH_E2E_SIGNIN -u DISPATCH_INBOX_MUTE_ENABLED \
    DATABASE_URL="$dsn" DISPATCH_E2E_PROCESSES=1 DISPATCH_E2E_IDENTITY=cookie DISPATCH_E2E_MODELS=fake \
    DISPATCH_E2E_SERVER_BIN="$bin" DISPATCH_E2E_WEB_DIST="$repo/packages/dispatch/web/dist" \
    bun x --no-install playwright test --config e2e/playwright.config.ts --project="$profile" "e2e/$spec" \
      --workers=1 --retries=0 --reporter=list --grep " $title$" "$@"
}
select_one() {
  grep -Fxq 'Total: 1 test in 1 file' "$1" && grep -Fxq "  [$profile] › $spec:$line:1 › $title" "$1"
}
check_case() {
  local name=$1 profile=$2 spec=$3 line=$4 title=$5 bin=$6 dsn rc=0
  dsn=$(fresh_database "mute_${name}")
  printf 'PROFILE_BEGIN %s project=%s file=%s line=%s binary=%s\n' "$name" "$profile" "$spec" "$line" "${bin##*/}"
  play --list 2>&1 | tee "$out/$name.selection"
  if ! select_one "$out/$name.selection"; then echo "UNKNOWN selection: $name"; exit 65; fi
  printf 'PROFILE_SELECTED %s count=1\n' "$name"
  play --trace=on --output="$out/$name" 2>&1 | tee "$out/$name.log" || rc=$?
  printf 'PROFILE_EXIT %s code=%s\n' "$name" "$rc"
  grep -Fq "[$profile] › e2e/$spec:$line:1 › $title" "$out/$name.log"
  if [[ $name == phone_control ]]; then
    [[ $rc == 1 ]]
    grep -Eq '^  1 failed' "$out/$name.log"
    grep -Fq 'inbox-dismiss.e2e.ts:289:' "$out/$name.log"
    grep -Fq "aria-label='Unread'" "$out/$name.log"
    grep -Fq 'Expected: 1' "$out/$name.log"
    grep -Fq 'Received: 0' "$out/$name.log"
    echo 'MUTANT CAUGHT iPhone missing restore trigger at unread assertion'
  else
    [[ $rc == 0 ]]
    grep -Eq '^  1 passed' "$out/$name.log"
  fi
  printf 'PROFILE_ACCEPT %s\n' "$name"
}
# Verify that an empty or desktop listing cannot certify the selected phone case.
(
  profile=iphone; spec=$file; line=215; title=$phone
  printf 'Total: 0 tests in 0 files\n' > "$work/none"
  printf '  [chromium] › %s:215:1 › %s\nTotal: 1 test in 1 file\n' "$spec" "$phone" > "$work/desktop"
  if select_one "$work/none" || select_one "$work/desktop"; then exit 67; fi
  echo 'SELECTION_CONTROL empty and desktop rejected for iphone'
)
record() {
  set +e
  (set -e; check_case "$@")
  local result=$?
  set -e
  if ((result!=0)); then printf 'UNKNOWN OR FAILED %s status=%s\n' "$1" "$result"; status=1; fi
}
record phone_control iphone "$file" 215 "$phone" "$trees/unmute-negative"
record phone_clean iphone "$file" 215 "$phone" "$trees/current-build/envoy-dispatch"
record keyboard chromium "$file" 297 "$done_title" "$trees/current-build/envoy-dispatch"
record drawer chromium "$file" 324 "$drawer" "$trees/current-build/envoy-dispatch"
private=mute-desktop-direct.e2e.ts
[[ ! -e e2e/$private ]]
sed -n '1,129p' "e2e/$file" > "e2e/$private"
cat >> "e2e/$private" <<'TS'
test("direct desktop reading pane Mute writes the selected thread", async ({browser, isMobile}) => {
  expect(isMobile).toBe(false);
  const seeded=await seedInbox();
  const id=replyRowId(seeded.reply);
  const alice=await asUser(browser,"alice");
  try {
    const page=await inboxPage(alice);
    await selectRow(page,id);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row",id);
    const seen=await seenReplies();
    const writes=watchWrites(page,"POST",MUTE_PATH);
    const response=page.waitForResponse(r => r.request().method()==="POST" && new URL(r.url()).pathname===MUTE_PATH);
    await inboxPane(page).getByRole("button",{name:`Mute: ${REPLY_SUBJECT}`}).click();
    expect((await response).status()).toBe(200);
    await expect.poll(dismissedThreads).toBe(1);
    await expect(row(page,id)).toHaveCount(0);
    expect(writes.map(({input})=>input)).toEqual([{seen_replies:{[id]:seen[id]},threads:[id]}]);
    await page.goto("/?show=done");
    await expect(row(page,id).getByText("Muted",{exact:true})).toBeVisible();
    const {rows}=await listMyReplies({kind:["reply"],state:"dismissed"});
    expect(rows).toEqual([expect.objectContaining({thread_id:seeded.reply,muted:true,unread:false,unread_count:0})]);
  } finally {await alice.close();}
});
TS
cp "e2e/$private" "$out/$private"
record direct chromium "$private" 130 "$pane" "$trees/current-build/envoy-dispatch"
git -C "$repo" diff --exit-code
printf 'PROFILE_END head=%s status=%s\n' "$candidate" "$status"

  bun run test:web web/src/features/inbox/dismiss.test.tsx web/src/features/inbox/Inbox.done.test.tsx \
    web/src/features/writes/keyed-write.test.ts web/src/features/credentials/RevocableList.test.tsx \
    2>&1 | tee "$artifacts/web.log" || status=1
  bun x --no-install biome check web/src/features/inbox/dismiss.test.tsx web/src/features/inbox/Inbox.done.test.tsx || status=1
fi
printf 'QUALIFY_END mode=%s head=%s exit=%d\n' "$mode" "$candidate" "$status"
exit "$status"
