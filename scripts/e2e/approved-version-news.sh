#!/usr/bin/env bash
# See docs/approved-version-news.md for the proof and control commands.

set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
control_patch=scripts/e2e/controls/approved-version-news/no-changed-sections.patch
news_change=b537812fb53d1e42b5cfe629404aeeb38a708218
prompts_dir=packages/daemon/internal/prompts
driver_test=TestAnApprovedVersionReachesItsHolderLive
sessions_test=TestRealSessionsTellAndAnswerANewVersionLive

part_one_checks=(
  a2-the-reviewer-is-told-the-changed-sections:11
  a1-one-request-opens-both-rows:5
  a3-a-checks-change-reaches-accepting-and-implementing:7
  a5-the-tester-passes-and-the-reviewer-is-told:9
  a6-a-merged-root-is-told-nothing:5
  a7-the-merger-waits-then-reads-the-opening:7
  r6-only-the-root-is-told-of-its-checks:4
  off-the-daemon-sends-nothing:5
)
control_step=a2-the-reviewer-is-told-the-changed-sections
control_setup_checks=6
# The words that check fails with under the planted fault, as an extended regular expression: the
# news the reviewer was handed names no changed section. The control bites on these words alone. A
# failure at that check in other words is something else stopping the run, such as the driver's
# harness when the daemon dies, and says nothing about the fault.
control_failure='the reviewer of [^ ]+'\''s task names .*, want the changed section "Design", not the unchanged "Summary", and versions 2 and 1: '

part_two_minutes=9
part_two_setup_minutes=20
head_only=(
  "a4:the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203"
  "answers:the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms"
)

gateway_keep_seconds=2400
gateway_retry_seconds=30
gateway_mint_seconds=30

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
# shellcheck source-path=SCRIPTDIR source=lib/copy-checkout.sh
. "$root/scripts/e2e/lib/copy-checkout.sh"

version_news_evidence=${APPROVED_VERSION_NEWS_EVIDENCE_DIR:-${TEST_UNDECLARED_OUTPUTS_DIR:-}}
if [ -z "$version_news_evidence" ]; then
  version_news_evidence=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-evidence.XXXXXXXX")
fi
control_tree=''
prompts_tree=''
plan_tree=''
full_plan=''
part_two_plan=''
counted=0
expected=0
verdict=''
part_two_said=''
gateway_audience=''
gateway_tree=''
gateway_refresher=''
gateway_exp=0
gateway_said=''
version_news_started=$SECONDS

finish() {
  local status=$? said passed
  if [ -n "$gateway_refresher" ]; then
    kill "$gateway_refresher" 2>/dev/null || :
    wait "$gateway_refresher" 2>/dev/null || :
  fi
  for tree in "$control_tree" "$prompts_tree" "$plan_tree" "$gateway_tree"; do
    [ -z "$tree" ] || rm -rf "$tree"
  done
  said="assertions: $counted/$expected"
  if [ "$parts" = one ]; then
    said="$said; part one alone, part two did not run"
  elif [ -n "$part_two_said" ]; then
    said="$said; part two: $part_two_said"
  fi
  passed="approved version news e2e: PASS in $((SECONDS - version_news_started))s ($said)"
  [ -z "$verdict" ] ||
    passed="approved version news e2e: $verdict in $((SECONDS - version_news_started))s ($said, evidence: $version_news_evidence)"
  run_verdict "$status" "$passed" \
    "approved version news e2e: FAIL at $check after $((SECONDS - version_news_started))s ($said, evidence: $version_news_evidence)"
}

control_verdict() {
  local proof=$1 status=$2 failure own="^FAIL $control_step: $control_failure"
  counted=$(grep -c "^   assert $control_step: " "$proof" 2>/dev/null || true)
  counted=${counted:-0}
  failure=$(grep -m1 '^FAIL ' "$proof" 2>/dev/null || true)
  if [ "$status" -eq 0 ]; then
    control_said="no control: part one passed with the planted fault"
  elif [ ! -s "$proof" ]; then
    control_said="no control: the run with the planted fault failed (status $status) before its driver ran"
  elif [ -z "$failure" ]; then
    control_said="no control: the driver of the run with the planted fault ended (status $status) with no FAIL line naming a step, a killed or timed-out run"
  elif [[ "$failure" != "FAIL $control_step: "* ]]; then
    control_said="no control: the run with the planted fault failed somewhere other than $control_step: $failure"
  elif [ "$counted" -ne "$control_setup_checks" ]; then
    control_said="no control: the run with the planted fault failed at $control_step after $counted of its checks, not at the check the fault breaks after the $control_setup_checks checks it leaves standing: $failure"
  elif ! [[ "$failure" =~ $own ]]; then
    control_said="no control: the run with the planted fault stopped at $control_step's check that the news names the changed section, but not on that check's own failure, so its harness or another fault stopped it: $failure"
  else
    control_said=$failure
    return 0
  fi
  return 1
}

news_base() {
  local remedy status=0
  remedy="a shallow clone lacks that history: fetch it (git fetch --unshallow), or run part one alone (--part one)"
  git -C "$root" cat-file -e "$news_change^{commit}" 2>/dev/null ||
    refuse "this clone holds no commit $news_change, the change this proof measures, so this run finds no base for part two's base arm: $remedy"
  git -C "$root" merge-base --is-ancestor "$news_change" HEAD || status=$?
  case $status in
    0) ;;
    1) refuse "HEAD's history does not hold $news_change, the change this proof measures, so its parent is no base of this checkout: run from a checkout whose HEAD descends from it, or run part one alone (--part one)" ;;
    *) fail "git merge-base could not read whether HEAD's history holds $news_change (status $status)" ;;
  esac
  base_sha=$(git -C "$root" rev-parse --verify --quiet "$news_change^1^{commit}") ||
    refuse "$news_change, the change this proof measures, has no parent in this clone, so this run finds no base for part two's base arm: $remedy"
  note "the base: $base_sha, the parent of $news_change, the change this proof measures"
}

# jwt_exp TOKEN prints the exp claim of the JWT TOKEN, the second it ends at, read from its payload
# with no check of its signature, which is the gateway's to check. It prints nothing and fails
# where the payload holds no exp claim. Like every reader of a secret here, it turns the shell's
# xtrace off for itself (`local -`) before it expands TOKEN, so a run under `bash -x` writes no
# part of the token into its transcript.
jwt_exp() {
  local -
  set +x
  local payload=${1#*.} claims
  payload=${payload%%.*}
  case $((${#payload} % 4)) in
    2) payload+='==' ;;
    3) payload+='=' ;;
  esac
  claims=$(tr '_-' '/+' <<<"$payload" | base64 -d 2>/dev/null) || return 1
  [[ "$claims" =~ \"exp\":[[:space:]]*([0-9]+) ]] || return 1
  echo "${BASH_REMATCH[1]}"
}

mint_gateway_token() {
  local -
  set +x
  local token exp now header
  if ! token=$(timeout "$gateway_mint_seconds" curl -sSf --retry 3 -H 'Metadata-Flavor: Google' \
    "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity?audience=$gateway_audience&format=full"); then
    gateway_said="the metadata server minted no identity token for the audience $gateway_audience; curl's error, when it printed one, is above"
    return 1
  fi
  if ! [[ "$token" =~ ^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$ ]]; then
    gateway_said="the metadata server answered the audience $gateway_audience with something other than a JWT"
    return 1
  fi
  if ! exp=$(jwt_exp "$token"); then
    gateway_said="the identity token the metadata server minted for the audience $gateway_audience holds no exp claim"
    return 1
  fi
  printf -v now '%(%s)T' -1
  if [ $((exp - now)) -le "$gateway_keep_seconds" ]; then
    gateway_said="the identity token the metadata server minted for the audience $gateway_audience has $((exp - now)) seconds left, $gateway_keep_seconds or less"
    return 1
  fi
  if ! (umask 077 && printf '%s' "$token" >"$key_file.new") || ! mv -f "$key_file.new" "$key_file"; then
    gateway_said="the identity token could not be written to $key_file"
    return 1
  fi
  header=${token%%.*}
  grep -qxF -e "$header" "$gateway_tree/headers" 2>/dev/null || printf '%s\n' "$header" >>"$gateway_tree/headers"
  gateway_exp=$exp
}

refresh_gateway_token() {
  local pause now sleeper=''
  trap 'kill "$sleeper" 2>/dev/null; exit 0' TERM
  while :; do
    printf -v now '%(%s)T' -1
    if [ -n "$gateway_said" ]; then
      pause=$gateway_retry_seconds
    else
      pause=$((gateway_exp - now - gateway_keep_seconds))
    fi
    [ "$pause" -gt 0 ] || pause=1
    sleep "$pause" >/dev/null 2>&1 &
    sleeper=$!
    wait "$sleeper" || :
    kill -0 "$$" 2>/dev/null || exit 0
    gateway_said=''
    if mint_gateway_token; then
      printf -v now '%(%s)T' -1
      note "the identity token for the audience $gateway_audience was minted again at $(date -u +%Y-%m-%dT%H:%M:%SZ) into $key_file (not printed), with $((gateway_exp - now)) seconds left"
    else
      printf -v now '%(%s)T' -1
      note "the identity token for the audience $gateway_audience was not minted again at $(date -u +%Y-%m-%dT%H:%M:%SZ): $gateway_said; the token in $key_file has $((gateway_exp - now)) seconds left, and the next try is in $gateway_retry_seconds s" >&2
    fi
  done
}

head_only_why() {
  local entry
  for entry in "${head_only[@]}"; do
    if [ "${entry%%:*}" = "$1" ]; then
      echo "${entry#*:}"
      return 0
    fi
  done
  return 1
}

plan_words() {
  local tag kind word rest
  while read -r tag kind word rest; do
    [ "$tag $kind" != "plan step" ] || echo "$word"
  done <<<"$1"
}
plan_step() {
  local tag kind word rest
  while read -r tag kind word rest; do
    [ "$tag $kind $word" != "plan step $2" ] || echo "$rest"
  done <<<"$1"
}
plan_runs() {
  local tag kind runs rest
  while read -r tag kind runs rest; do
    [ "$tag $kind" != "plan runs" ] || echo "$runs"
  done <<<"$1"
}

driver_plan() {
  local out status=0 refused plan tag kind word name arms arm steps=0 runs=''
  out=$(env -u LEGION_TEST_PG_DSN APPROVED_VERSION_NEWS_STEP="$2" APPROVED_VERSION_NEWS_ARM="$3" \
    APPROVED_VERSION_NEWS_RUNS="$4" "$1" -test.count=1 -test.run "^$sessions_test\$" -part-two-plan 2>&1) ||
    status=$?
  refused=$(grep -m1 '^plan refused: ' <<<"$out" || true)
  [ -z "$refused" ] || refuse "part two's driver refuses the pick: ${refused#plan refused: }"
  [ "$status" -eq 0 ] ||
    fail "part two's driver ended with status $status and printed no plan: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  plan=$(grep '^plan ' <<<"$out" || true)
  while read -r tag kind word name arms; do
    [ -n "$tag" ] || continue
    case "$tag $kind" in
      'plan step')
        steps=$((steps + 1))
        [ -n "$arms" ] || fail "part two's driver planned $word in no arm: $tag $kind $word $name"
        for arm in $arms; do
          [ "$arm" = head ] || [ "$arm" = base ] ||
            fail "part two's driver planned $word in the arm '$arm', which is neither head nor base"
        done
        ;;
      'plan runs')
        [[ "$word" =~ ^[1-9][0-9]*$ ]] && [ -z "$name$arms" ] ||
          fail "part two's driver planned '$word $name $arms' runs, which is no count of runs"
        runs=$word
        ;;
      *) fail "part two's driver printed a plan line this script does not read: $tag $kind $word $name $arms" ;;
    esac
  done <<<"$plan"
  [ "$steps" -gt 0 ] && [ -n "$runs" ] ||
    fail "part two's driver printed no plan of steps and runs: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  echo "$plan"
}

check_plan() {
  local word name arms entry
  for word in $(plan_words "$full_plan"); do
    read -r name arms <<<"$(plan_step "$full_plan" "$word")"
    if [[ " $arms " == *" base "* ]]; then
      ! head_only_why "$word" >/dev/null ||
        fail "the driver's plan of a full run makes $word in both arms ($arms), and head_only holds a measurement that retired its base arm"
    else
      head_only_why "$word" >/dev/null ||
        fail "the driver's plan of a full run makes $word in the head arm alone ($arms), and head_only holds no measurement that retired its base arm"
    fi
  done
  for entry in "${head_only[@]}"; do
    [ -n "$(plan_step "$full_plan" "${entry%%:*}")" ] ||
      fail "head_only holds a measurement that retired the base arm of ${entry%%:*}, which the driver's plan of a full run does not make"
  done
}

part_two_deadline() {
  local word name arms list armed=0
  for word in $(plan_words "$part_two_plan"); do
    read -r name arms <<<"$(plan_step "$part_two_plan" "$word")"
    read -ra list <<<"$arms"
    armed=$((armed + ${#list[@]}))
  done
  echo "$((armed * $(plan_runs "$part_two_plan") * part_two_minutes + part_two_setup_minutes))m"
}

pick_said() {
  local said="a partial run picked by" word name arms arm made left='' runs full
  [ -z "$pick_step" ] || said="$said APPROVED_VERSION_NEWS_STEP=$pick_step"
  [ -z "$pick_arm" ] || said="$said APPROVED_VERSION_NEWS_ARM=$pick_arm"
  [ -z "$pick_runs" ] || said="$said APPROVED_VERSION_NEWS_RUNS=$pick_runs"
  for word in $(plan_words "$full_plan"); do
    read -r name arms <<<"$(plan_step "$full_plan" "$word")"
    read -r name made <<<"$(plan_step "$part_two_plan" "$word")"
    for arm in $arms; do
      [[ " $made " == *" $arm "* ]] || left="${left:+$left, }$word $arm"
    done
  done
  [ -z "$left" ] || said="$said, leaving out $left"
  runs=$(plan_runs "$part_two_plan") full=$(plan_runs "$full_plan")
  [ "$runs" = "$full" ] || said="$said, with $runs run$([ "$runs" -eq 1 ] || echo s) of each arm in place of $full"
  echo "$said"
}

part_two_step() {
  local proof=$1 word=$2 step arms runs arm lines ran passed failed line count counts='' base_ran=0 base_passed=0 base_failed=0 why
  head_missed=''
  read -r step arms <<<"$(plan_step "$part_two_plan" "$word")"
  runs=$(plan_runs "$part_two_plan")
  for arm in $arms; do
    lines=$(grep -E "^run $step $arm [0-9]+: " "$proof" 2>/dev/null || true)
    ran=$(grep -c . <<<"$lines" || true)
    passed=$(grep -cE "^run $step $arm [0-9]+: PASS " <<<"$lines" || true)
    failed=$(grep -cE "^run $step $arm [0-9]+: FAIL: " <<<"$lines" || true)
    line="$step $arm: $passed of $((passed + failed)) runs that reached the assertion passed"
    count="$arm $passed/$((passed + failed))"
    if [ "$ran" -ne $((passed + failed)) ]; then
      line="$line; $((ran - passed - failed)) not counted (SETUP or HARNESS)"
      count="$count with $((ran - passed - failed)) not counted"
    fi
    [ "$ran" -eq "$runs" ] || line="$line ($ran of $runs ran)"
    note "$line"
    counts="${counts:+$counts, }$count"
    while IFS= read -r line; do
      [ -z "$line" ] || note "not counted: $line"
    done < <(grep -vE "^run $step $arm [0-9]+: (PASS |FAIL: )" <<<"$lines" || true)
    if [ "$arm" = head ]; then
      [ "$ran" -eq "$runs" ] || head_missed="$head_missed; $word: $ran of $runs head runs ran"
      while IFS= read -r line; do
        [ -z "$line" ] || head_missed="$head_missed; $line"
      done < <(grep -vE "^run $step head [0-9]+: PASS " <<<"$lines" || true)
    else
      base_ran=$ran base_passed=$passed base_failed=$failed
    fi
  done
  step_said="$word $counts"
  if [[ " $arms " != *" base "* ]]; then
    if [ -z "$pick_arm" ] && why=$(head_only_why "$word"); then
      step_said="$step_said (head only: $why)"
    else
      step_said="$step_said (no control: the pick leaves the base arm out)"
    fi
  elif [ "$base_ran" -eq 0 ]; then
    step_said="$step_said (base did not run)"
  elif [ "$base_failed" -gt 0 ]; then
    step_said="$step_said (control bites)"
  elif [ "$base_passed" -eq 0 ]; then
    step_said="$step_said (no control: no base run reached its assertion)"
  else
    step_said="$step_said (no control: the base arm passed every run that reached its assertion)"
  fi
}

parts=both
part_given=''
control=''
mkdir -p "$version_news_evidence"
transcript_to "$version_news_evidence/transcript.log"
trap finish EXIT

begin arguments
while [ $# -gt 0 ]; do
  case "$1" in
    --part)
      [ $# -ge 2 ] || refuse "--part takes one or both"
      parts=$2 part_given=1
      shift 2
      ;;
    --part=*)
      parts=${1#--part=} part_given=1
      shift
      ;;
    --control)
      control=1
      shift
      ;;
    *) refuse "unknown argument '$1': this script takes --part <one|both> and --control" ;;
  esac
done
case "$parts" in
  one | both) ;;
  *) refuse "--part is one or both, not '$parts'" ;;
esac
if [ -n "$control" ]; then
  [ "$parts" = one ] || [ -z "$part_given" ] ||
    refuse "the negative control is part one's and runs part one alone: --part both does not go with --control"
  parts=one
fi
pick_step=${APPROVED_VERSION_NEWS_STEP:-} pick_arm=${APPROVED_VERSION_NEWS_ARM:-} pick_runs=${APPROVED_VERSION_NEWS_RUNS:-}
pick=$pick_step$pick_arm$pick_runs
[ -z "$pick" ] || [ "$parts" = both ] ||
  refuse "APPROVED_VERSION_NEWS_STEP, APPROVED_VERSION_NEWS_ARM and APPROVED_VERSION_NEWS_RUNS pick part two's runs, and --part one and --control run part one alone"
tools=(git awk python3)
if [ -n "${LEGION_E2E_DRIVER:-}" ] || [ -n "${LEGION_TEST_BUILD_BAZEL:-}" ]; then
  [ "$parts" = one ] && [ -z "$control" ] ||
    refuse "the sealed Bazel driver runs unmodified part one only; run both parts or --control from a checkout without the Bazel driver"
else
  tools+=(go tar)
fi
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
check_jj
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
unset ANTHROPIC_API_KEY
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
note "store LEGION_TEST_PG_DSN on $db_host (not printed)"
base_sha=''
[ "$parts" != both ] || news_base
for entry in "${part_one_checks[@]}"; do
  expected=$((expected + ${entry##*:}))
done
build_tree=$root
if [ -n "$control" ]; then
  [ -f "$root/$control_patch" ] || fail "this checkout holds no $control_patch, the fault part one's negative control plants"
  git -C "$root" apply --check "$root/$control_patch" ||
    fail "$control_patch does not apply to this checkout, so the control would plant no fault: make it take the changed sections out of the news again"
  note "part one's negative control: this checkout with the fault $control_patch planted"
  expected=$control_setup_checks
else
  note "part one against this checkout, $root"
fi
if [ "$parts" = both ]; then
  [ -n "${LEGION_OMP_PATH:-}" ] ||
    refuse "LEGION_OMP_PATH is required: it names the Oh My Pi every pane of part two runs (an absolute executable path). Part two launches real agents and guesses no build"
  [ -x "$LEGION_OMP_PATH" ] || refuse "LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file"
  [ -n "${ANTHROPIC_BASE_URL:-}" ] || refuse "ANTHROPIC_BASE_URL is required: it names the model gateway part two's sessions reach"
  key_file=${APPROVED_VERSION_NEWS_MODEL_KEY_FILE:-/var/run/model-gateway-key/key}
  if [ -r "$key_file" ] && [ -s "$key_file" ]; then
    key_said="model key file $key_file (read by the driver, never printed)"
  else
    gateway_audience=${APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE:-}
    [ -n "$gateway_audience" ] ||
      refuse "the model key file $key_file is not a readable file with a key in it, and APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names no audience of the pod's identity token to run on in its place: part two's sessions run their turns on one of the two (APPROVED_VERSION_NEWS_MODEL_KEY_FILE names another key file; APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names the audience the cluster model gateway takes, and mints the token in a pod the gateway lets in so)"
    case "$gateway_audience" in
      *[!A-Za-z0-9._~:/-]*)
        refuse "APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE holds a character other than letters, digits and ._~:/-, which the metadata server's URL would need escaped"
        ;;
    esac
    command -v curl >/dev/null || fail "curl is not on PATH: it mints the pod's identity token from the metadata server"
    key_said="the pod's identity token for the audience $gateway_audience in place of a key, since the model key file $key_file holds none (minted below, read by the driver, never printed)"
  fi
  command -v bun >/dev/null || fail "bun is not on PATH: part two packs the two plugins with it"
  [ -n "$(git -C "$root" ls-tree --name-only "$base_sha" "$prompts_dir/roles")" ] ||
    refuse "the base $base_sha holds no $prompts_dir/roles, so part two has no base prompts"
  note "part two against the base $base_sha's prompts, Oh My Pi $LEGION_OMP_PATH, $key_said"
fi
note "parts: $parts; evidence: $version_news_evidence"
pass

if [ -n "$gateway_audience" ]; then
  begin gateway-token
  gateway_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-gateway.XXXXXXXX")
  key_file=$gateway_tree/key
  mint_gateway_token || fail "$gateway_said"
  refresh_gateway_token &
  gateway_refresher=$!
  printf -v now '%(%s)T' -1
  note "the pod's identity token for the audience $gateway_audience, minted into $key_file (not printed), has $((gateway_exp - now)) seconds left; the refresher (pid $gateway_refresher) mints the next once it has $gateway_keep_seconds left"
  pass
fi

plan_driver=''
picked=''
if [ "$parts" = both ]; then
  begin plan
  plan_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-plan.XXXXXXXX")
  plan_driver=$plan_tree/approved-version-news.test
  build_daemon_driver "$plan_driver" ||
    fail "the driver did not build, so this run reads no plan of part two and runs neither part"
  note "built $(basename "$plan_driver") from $root/packages/daemon with -tags e2e; both parts run it"
  full_plan=$(driver_plan "$plan_driver" '' '' '')
  part_two_plan=$full_plan
  [ -z "$pick" ] || part_two_plan=$(driver_plan "$plan_driver" "$pick_step" "$pick_arm" "$pick_runs")
  note "the driver's plan of a full run:"
  while IFS= read -r line; do note "  $line"; done <<<"$full_plan"
  if [ -n "$pick" ]; then
    picked=$(pick_said)
    note "the driver's plan of this run, $picked:"
    while IFS= read -r line; do note "  $line"; done <<<"$part_two_plan"
  fi
  check_plan
  part_two_timeout=$(part_two_deadline)
  note "part two runs under a deadline of $part_two_timeout"
  pass
fi

if [ -n "$control" ]; then
  begin control-tree
  control_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-control.XXXXXXXX")
  copy_checkout "$root" "$control_tree" || fail "could not copy this checkout into $control_tree"
  # The ceiling keeps git from taking a repository above the scratch tree for the tree's own.
  (cd "$control_tree" && GIT_CEILING_DIRECTORIES=$(dirname "$control_tree") git apply --verbose "$root/$control_patch") ||
    fail "$control_patch does not apply to the copy of this checkout in $control_tree"
  build_tree=$control_tree
  note "this checkout copied into $control_tree, with the fault $control_patch planted there (sha256 $(sha256sum "$root/$control_patch" | awk '{print $1}'))"
  pass
fi

part_one=$(mktemp -d "$version_news_evidence/part-one.XXXXXX")
check=part-one
set +e
(
  set -e
  root=$build_tree
  export LEGION_E2E_REPO_ROOT=$build_tree
  live_daemon_proof 'approved version news part one' approved-version-news "$driver_test" "$part_one" '' "$plan_driver"
)
part_one_status=$?
set -e
proof=$part_one/proof.log
[ "$part_one_status" -ne 2 ] || exit 2

if [ -z "$control" ]; then
  begin assertions
  short=''
  for entry in "${part_one_checks[@]}"; do
    step=${entry%%:*}
    want=${entry##*:}
    got=$(grep -c "^   assert $step: " "$proof" 2>/dev/null || true)
    got=${got:-0}
    counted=$((counted + got))
    grep -q "^ok $step (" "$proof" 2>/dev/null || short="$short $step (no ok line)"
    [ "$got" -eq "$want" ] || short="$short $step ($got of $want)"
    note "$step: $got of $want checks"
  done
  [ "$part_one_status" -eq 0 ] || fail "part one failed (status $part_one_status); its FAIL line is above, and $proof keeps the driver's output"
  [ -z "$short" ] || fail "part one's checks are not the ones it expects:$short"
  pass
else
  begin control
  if ! control_verdict "$proof" "$part_one_status"; then
    fail "$control_said (the fault $control_patch; $part_one keeps the run's transcript and the driver's output)"
  fi
  note "the run with the planted fault failed at $control_step after the $counted checks the fault leaves standing held, on the check it breaks:"
  note "$control_said"
  verdict="control bites at $control_step with the fault $control_patch"
  pass
fi

if [ "$parts" = one ]; then
  begin part-two
  note "part two did not run: --part one and --control run part one alone"
  pass
  run_end
  exit 0
fi

prompts_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-approved-version-news-prompts.XXXXXXXX")
git -C "$root" archive "$base_sha" "$prompts_dir" |
  tar -x -C "$prompts_tree" || fail "git archive of $base_sha's prompts into $prompts_tree failed"
part_two=$(mktemp -d "$version_news_evidence/part-two.XXXXXX")
check=part-two
set +e
(
  set -e
  export LEGION_E2E_REPO_ROOT=$root APPROVED_VERSION_NEWS_MODEL_KEY_FILE=$key_file \
    APPROVED_VERSION_NEWS_BASE_PROMPTS=$prompts_tree APPROVED_VERSION_NEWS_BASE_COMMIT=$base_sha
  live_daemon_proof 'approved version news part two' approved-version-news-sessions "$sessions_test" "$part_two" "$part_two_timeout" "$plan_driver"
)
part_two_status=$?
set -e
proof=$part_two/proof.log
[ "$part_two_status" -ne 2 ] || exit 2

begin key-leak
if [ -n "$gateway_audience" ]; then
  leaks=$({ grep -rFoa -f "$gateway_tree/headers" "$version_news_evidence" || true; } | wc -l)
  note "the headers of the identity tokens the run minted occur $leaks times in $version_news_evidence"
  [ "$leaks" -eq 0 ] || fail "the header of an identity token the run minted is in the evidence directory $leaks times"
else
  leaks=$(key_leaks "$key_file" "$version_news_evidence") ||
    fail "the key-leak check could not read the model key file $key_file"
  note "the model key's first 8 characters, or its header where it is a JWT, occur $leaks times in $version_news_evidence"
  [ "$leaks" -eq 0 ] || fail "the model key is in the evidence directory $leaks times"
fi
pass

begin part-two
head_short=''
for word in $(plan_words "$part_two_plan"); do
  part_two_step "$proof" "$word"
  part_two_said="${part_two_said:+$part_two_said; }$step_said"
  head_short="$head_short$head_missed"
done
[ -z "$pick" ] || part_two_said="$picked: $part_two_said"
calls=$(grep -m1 -E '^model calls: ' "$proof" 2>/dev/null || true)
[ -z "$calls" ] || part_two_said="$part_two_said; ${calls%% in all*}"
[ -z "$head_short" ] || fail "the head arm did not reach its assertion and pass in every run: ${head_short#; }"
[ "$part_two_status" -eq 0 ] || fail "part two failed (status $part_two_status); $proof keeps each run's evidence"
[ -z "$pick" ] || verdict=MEASURED
pass
run_end
