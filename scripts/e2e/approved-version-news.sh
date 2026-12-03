#!/usr/bin/env bash
# legion: tool - real Oh My Pi sessions on a real model, on this checkout's role prompts and the base's, answer an approved new version of a design; a person runs it for a decision on the prompts, and no job runs it.
#
# Part two of the approved version's news: BenchmarkRealSessionsTellAndAnswerANewVersion
# (packages/daemon/internal/daemon/approved_version_news_sessions_live_test.go), run once as
#   go test -run '^$' -bench '^BenchmarkRealSessionsTellAndAnswerANewVersion$' -benchtime 1x
# Part one, a driver with no agent that proved what the daemon sends, is gone: each seam it
# crossed has a faster test in CI. This script runs no part one and no control of it.
#
# Part two is real `omp --mode rpc` panes under the real `legion worker-shim`, this checkout's two
# plugins in a profile of the run's own, a real Envoy listener on natsd, both built from the
# checkout, the real Dispatch, and the real model behind the gateway ANTHROPIC_BASE_URL names. It
# runs the steps of the driver's step table, each as many times as the table says in each arm the
# table runs it in, the head's prompts and the base's (the base below): today
# a4-the-architect-tells-the-child-reviewer and
# answers-a-stale-reviewer-moves-back-a-current-one-comments three times in the head arm alone, and
# off-the-architect-tells-the-holders three times in each, which the driver's file describes. The
# plan check runs the benchmark first with -part-two-plan, which prints that plan (each step, its
# arms and the count of runs) and makes no run, and this script counts each step's arms and the
# run's deadline from it, keeping no copy of the steps, their arms or the count. The run prints
# each run's evidence and `run <step> <arm> <n>: <outcome> …`. PASS and FAIL are runs that reached
# the step's assertion. SETUP is a run that stopped before it, such as a holder that did not end
# its start turn in the run's bound, or an architect that did not write the version its task asks
# for. The a4 and off steps assert the telling of that version. HARNESS is a run the harness
# failed, before or after the step's own outcome, or one in which a session's `legion` tool could
# not read the daemon: the plugin refused the daemon's answer as a body the daemon API contract
# does not describe. The driver prints a run's line after it stops the run's daemon, so a fault in
# that stop makes the run HARNESS too. The driver ends the run at a HARNESS run in either arm.
# This script counts PASS and FAIL alone for an arm, prints `<step> <arm>: <p> of <n> runs that
# reached the assertion passed` for each step and arm it runs, and names each run it did not
# count. The run passes when every head run reached its assertion and passed: a head run that
# stopped before its assertion fails the run, and its FAIL line names it. The base arm is the
# control of each step it runs: it bites when a base run failed at its assertion. A base arm that
# passed every run that reached its assertion is printed as no control for that step, which fails
# nothing, and a setup failure is never counted as the control biting. The base arms of a4 and
# answers are retired, each by the measurement its entry of head_only below holds: each passed
# every one of its ten runs at the base, so the arms cannot be separated there, for a reason of
# its own. a4 runs through the child's own architect, which main's #4203 gives every started
# child, and main's own text meets R4 since #4203 (a child's own architect tells its workers of a
# version once its parent approves it). The rule answers tests is written in the daemon's own news
# task (holderRule), which both arms run, since the daemon is the head's in both. The last line
# says so in each one's place: `a4 head 3/3 (head only: <why>)`, and answers' the same. Those
# measurements are the one fact of part two's steps the driver does not know, and the plan check
# fails the run, naming the step, where the driver's plan makes a step in the head arm alone that
# head_only holds no measurement for, or makes a step head_only holds one for in both arms or not
# at all. off is the one step whose control can bite at its base. The driver stops at the first
# head run that does not pass, since the run then fails whatever the rest show.
#
# The model key is a file: APPROVED_VERSION_NEWS_MODEL_KEY_FILE, by default
# /var/run/model-gateway-key/key, where a role pod mounts the gateway's key. Where that file holds
# no key, APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names the audience the cluster model gateway
# takes a pod's identity token for, and the run uses the pod's own Google identity token for that
# audience in its place: the GKE metadata server mints it, it lasts an hour, and the gateway
# takes it from a pod it lets in so, such as a Job of the builds namespace that carries the
# deployment's gateway label (<deployment domain>/model-gateway: "true"), which holds no key. The
# gateway-token check mints it into a key file of the run's own scratch, mode 600, before anything
# is built, and a refresher in the background mints it again whenever the token in that file has
# gateway_keep_seconds left, until the script ends (mint_gateway_token, refresh_gateway_token). A
# run with no key in the file and no audience is refused with exit 2. The benchmark reads the key
# file in its counting proxy at each model request and adds the key to the request it forwards, so
# a request made late carries the token minted last; each pane holds only a placeholder, so a
# session that prints its environment shows no key. This script exports no key and prints no
# token, and it unsets the caller's ANTHROPIC_API_KEY before the run, so no build or service it
# starts holds one. Each of its functions that holds the key or the token turns the shell's xtrace
# off for itself (jwt_exp, mint_gateway_token, key_leaks), and the loopback guard reads
# LEGION_TEST_PG_DSN by its name (require_loopback_env), so a run under `bash -x` traces no part
# of the key, the token or the DSN. Once the run ended, the key-leak check counts in the evidence
# directory, without printing them, the first 8 characters of the key file's key, or its header
# where that key is a JWT, or, for a minted token, the header of each token the run minted, and
# fails the run on any.
#
# Three variables narrow the run to the runs one measurement needs, and the script passes them to
# the benchmark unchanged: APPROVED_VERSION_NEWS_STEP names one step by the word the last line
# names it by (a4, off or answers), APPROVED_VERSION_NEWS_ARM one arm (head or base), and
# APPROVED_VERSION_NEWS_RUNS how many runs each arm makes of each step, a whole number of 1 or more.
# Each left unset keeps every step, each step's own arms (the head arm alone for a4 and answers,
# both for off), or three runs; an arm the pick names is the one arm of every step it keeps, a
# retired base arm among them. The driver's plan says which runs a pick makes: the plan check
# refuses with exit 2, in the driver's own words, a value the driver refuses because it names none
# of these. The script then counts each arm against the pick's count of runs, prints no line for a
# step the pick leaves out, and prints a step whose base arm the pick leaves out as no control. A
# run with any of the three set is a measurement, a partial run: its last line reads MEASURED in
# place of PASS, and names the pick, each step and arm of a full run's plan that the pick leaves
# out, and the count of runs of each arm where it is not a full run's. A head run that the pick
# makes and that does not reach its assertion and pass still makes the last line FAIL. A
# measurement that reaches its end exits 0: what it is run for is the counts its last line prints,
# a base arm that failed at its assertion among them, which no exit status says. So the
# measurement that retired a base arm is repeated by one command, a4's here and answers' with
# APPROVED_VERSION_NEWS_STEP=answers:
#   APPROVED_VERSION_NEWS_STEP=a4 APPROVED_VERSION_NEWS_ARM=base APPROVED_VERSION_NEWS_RUNS=10 \
#     bash scripts/e2e/approved-version-news.sh
# with the variables of the usage below beside them.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), tar, bun and python3, as
#   LEGION_TEST_OMP=/opt/omp/bin/omp ANTHROPIC_BASE_URL=<model gateway> \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [APPROVED_VERSION_NEWS_MODEL_KEY_FILE=<file>] \
#     [APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE=<gateway audience>] \
#     [APPROVED_VERSION_NEWS_STEP=a4|off|answers] [APPROVED_VERSION_NEWS_ARM=head|base] \
#     [APPROVED_VERSION_NEWS_RUNS=<n>] \
#     bash scripts/e2e/approved-version-news.sh
# It takes no argument. LEGION_TEST_PG_DSN is required and names a loopback PostgreSQL with the
# pgvector extension: the benchmark creates its daemon runs' databases and Dispatch's on it and
# drops them on exit, and the arguments check refuses a DSN that is unset or whose host is not
# loopback with exit 2, before anything is built or extracted. LEGION_TEST_OMP (an executable, the
# Oh My Pi every pane runs), ANTHROPIC_BASE_URL and the model key, a key file that holds one or the
# audience of the pod's identity token, are refused with exit 2 when unset or unreadable, and a
# minted token needs curl. APPROVED_VERSION_NEWS_MODEL names the model (default claude-opus-5-5, at
# the xhigh thinking level, the fleet's own: a cheaper model measures itself rather than the
# prompts). APPROVED_VERSION_NEWS_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when
# it is unset, kept and printed) keeps this script's transcript and, in a fresh part-two.*
# directory of its own, the benchmark's output (proof.log) and, under the body's name
# (RealSessionsTellAndAnswerANewVersion, the directory LEGION_TEST_DAEMON_LOG_DIR gives it), the
# logs of natsd, the listener and Dispatch, each pane's own output (panes/) and each run's session
# transcripts (transcripts/). Nothing reaches github.com or a deployed Dispatch.
#
# The base is the newest commit that carries none of the head's news marks: the first parent of
# the first commit, in HEAD's history, that adds a news mark to packages/daemon/internal/prompts
# (news_base). The news marks are the sentences the benchmark reads a pane's prompt for to tell
# the arms apart, every sessions…Mark constant of its file, and this script reads them from there
# and keeps no copy of them. The base was `git merge-base HEAD origin/main` until #3995 merged:
# that change brought the news marks to main, so the merge base of a branch merged forward past it
# carries #3995's own sentences, and the benchmark refuses a base arm whose prompts carry the
# head's mark, so the merge base is no control. The base no longer moves with main, so it differs
# from the head by main's later changes as well. The base arm takes that commit's role prompt
# files (`git archive <base> packages/daemon/internal/prompts/{roles,go}`), which the benchmark
# writes over the snapshot the daemon takes at boot. So the run needs the checkout's history down
# to the base, which a shallow clone lacks: the arguments check refuses with exit 2 a history in
# which no commit adds a news mark, or whose first such commit has no parent in the clone.
#
# Exit 0 is a pass or a measurement that reached its end; exit 2 is an input of the caller's the
# run refuses, in the arguments check or the plan check; exit 1 is every other failure. The last
# line reads PASS or MEASURED only for a run that reached the script's end, which calls run_end
# (lib/run-verdict.sh): a signal that ends the script leaves bash's EXIT trap a status of 0, and
# its line reads FAIL at the check it stopped in, with exit 1, or the signal's status.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# The benchmark's file, whose sessions…Mark constants are the news marks news_base finds the base
# by, and the prompts those marks are written in.
sessions_file=packages/daemon/internal/daemon/approved_version_news_sessions_live_test.go
prompts_dir=packages/daemon/internal/prompts
bench=BenchmarkRealSessionsTellAndAnswerANewVersion
# The benchmark's body, which it runs as one test through testing.RunTests: its `--- PASS` line
# under -v is the one sign that the body ran to its end rather than skipping.
body=RealSessionsTellAndAnswerANewVersion

# Part two's steps, the arms each runs in and how many runs each arm makes are the driver's step
# table's alone (sessionsSteps and pickSessions in
# packages/daemon/internal/daemon/approved_version_news_transcript_test.go), and this script keeps
# no copy of them: the plan check reads the benchmark's plan (driver_plan), once with no pick, a
# full run's plan (full_plan), and, for a run that picks, once more with the run's pick
# (part_two_plan, which is full_plan for a run that picks nothing). The run's deadline is
# part_two_minutes for each run this run's plan makes, the eight minutes the driver bounds a run at
# and one for its daemon to boot and stop, with part_two_setup_minutes more for what the driver
# builds and starts before its first run: eighteen runs of real sessions took 44 minutes in a
# measured run.
part_two_minutes=9
part_two_setup_minutes=20
# The measurement that retired a step's base arm, as `<word>:<why>`, which the last line prints in
# the step's place (head_only_why): the one fact of part two's steps the driver does not know. The
# driver's plan of a full run makes each such step in the head arm alone, and the plan check fails
# the run, naming the step, where that plan makes a step in the head arm alone that has no entry
# here, or makes the step of an entry here in both arms or not at all (check_plan). Each was
# measured by APPROVED_VERSION_NEWS_STEP=<word> APPROVED_VERSION_NEWS_ARM=base
# APPROVED_VERSION_NEWS_RUNS=10, then ARM=head RUNS=3, alone; that command repeats it, and a base
# arm that passed 3 or more of the 10 cannot be told from the head arm at that base.
#   - a4 drives R4 through the child's own architect, which main's #4203 gives every started
#     child, and the base commit's own prompts tell that architect to tell its workers of a
#     version once its parent approves it. At 26392323 against its merge base, main 578c6abb, the
#     base arm passed 10 of 10 runs (dispatch://INFRA-175/artifact/a4-base10-2639232-txt) and the
#     head arm 3 of 3 (dispatch://INFRA-175/artifact/a4-head3-2639232-txt).
#   - answers tests the rule that a holder whose work a new version makes stale moves back with a
#     reason naming the version and the change, and one whose work it leaves current writes a
#     comment naming the version and why. The daemon's own news task states that rule
#     (holderRule, packages/daemon/internal/workflow/design_news.go), and both arms run the head's
#     daemon, so the base's role prompts need not carry it. At e5081eb2 against its merge base,
#     main 578c6abb, the base arm passed 10 of 10 runs
#     (dispatch://INFRA-175/artifact/answers-base10-e5081eb-txt) and the head arm 3 of 3
#     (dispatch://INFRA-175/artifact/answers-head3-e5081eb-txt).
# off is the one step left whose base arm the full run makes: its base arm passed 0 of 3 runs.
head_only=(
  "a4:the base arm passed 10 of 10 at 578c6abb, main meets R4 since #4203"
  "answers:the base arm passed 10 of 10 at 578c6abb, the daemon's news task states the rule in both arms"
)

# The identity token, where the run mints one (the header says when). A token the metadata
# server mints lasts an hour, and the refresher mints the next once the one in the key file has
# gateway_keep_seconds left, 20 minutes after an hour's token was minted. The benchmark's counting
# proxy reads the file at each model request and forwards the token it holds then, so even after 31
# minutes of mints that failed, the token a request carries has at least part_two_minutes left, a
# whole run of the benchmark. A mint that fails is tried again gateway_retry_seconds later, and
# each mint has gateway_mint_seconds at the most, its curl's retries with it (timeout).
gateway_keep_seconds=2400
gateway_retry_seconds=30
gateway_mint_seconds=30

# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# lib/run-verdict.sh holds the end mark the script's last statement sets (run_end) and the last
# line finish prints from it (run_verdict).
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# lib/loopback-dsn.sh holds require_loopback_env, the guard the arguments check reads
# LEGION_TEST_PG_DSN with.
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"

# Each check prints `== <check>`, what it observed and `ok <check> (<s>s)`; the first that fails
# prints `FAIL <check>: <why>` and ends the run. refuse is for an input of the caller's (exit 2);
# fail is for the box the run is on, or a check that did not hold (exit 1).
begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
refuse() { echo "FAIL $check: $*" >&2; exit 2; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# The run's own state, which finish reads from the EXIT trap.
version_news_evidence=${APPROVED_VERSION_NEWS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-approved-version-news-evidence.XXXXXXXX")}
work=''
prompts_tree=''
verdict=''
sessions_ran=''
part_two_said=''
# The identity token's state (mint_gateway_token, refresh_gateway_token): the audience, empty for a
# run on a key file's key, the scratch directory its key file is in, the refresher's pid, the exp
# claim of the token in the key file, and the reason the last mint failed, empty after one that
# did not.
gateway_audience=''
gateway_tree=''
gateway_refresher=''
gateway_exp=0
gateway_said=''
check=setup
check_started=$SECONDS
version_news_started=$SECONDS

# finish stops the refresher of the identity token, removes the scratch trees the run made, by
# their exact paths, and prints the run's last line through run_verdict: what the run counted in
# each arm, or that the sessions ran and the run stopped before it counted them, or that they did
# not run, and, for a run that picks its runs, MEASURED in place of PASS (pick_said). PASS or
# MEASURED needs status 0 and a run that reached its end; a run that ended before that with status
# 0, as a signal leaves the EXIT trap, reads FAIL at the check it stopped in, and says so.
finish() {
  local status=$? said
  # The refresher first, so that it writes no token into the directory removed below.
  if [ -n "$gateway_refresher" ]; then
    kill "$gateway_refresher" 2>/dev/null || :
    wait "$gateway_refresher" 2>/dev/null || :
  fi
  for tree in "$work" "$prompts_tree" "$gateway_tree"; do
    [ -z "$tree" ] || rm -rf "$tree"
  done
  said=${part_two_said:-${sessions_ran:-the sessions did not run}}
  run_verdict "$status" \
    "approved version news: ${verdict:-PASS} in $((SECONDS - version_news_started))s ($said, evidence: $version_news_evidence)" \
    "approved version news: FAIL at $check after $((SECONDS - version_news_started))s ($said, evidence: $version_news_evidence)"
}

# check_jj fails the run unless the jj the daemon runs is 0.38 or later: LEGION_JJ_PATH where it is
# set, which the daemon reads first (packages/daemon/internal/daemon/tools.go, toolEnv), and the jj
# on PATH otherwise. Each run boots the whole daemon over the tmux runtime with a project, and its
# boot refuses a jj older than that (tools.go, minimumJJ), deep inside a benchmark this run has
# built by then. The release is read as the daemon reads it: `jj <major>.<minor>.<patch>` opening
# the first line of `jj --version`, a build's suffix after it ignored.
check_jj() {
  local jj=${LEGION_JJ_PATH:-jj} said
  said=$("$jj" --version 2>/dev/null) || fail "$jj --version failed, so this run cannot tell its jj is 0.38 or later"
  [[ "$said" =~ ^jj\ ([0-9]+)\.([0-9]+)\.[0-9]+ ]] ||
    fail "$jj --version printed '${said%%$'\n'*}', which names no release, so this run cannot tell its jj is 0.38 or later"
  ((BASH_REMATCH[1] > 0 || BASH_REMATCH[2] >= 38)) ||
    fail "$jj is jj ${BASH_REMATCH[1]}.${BASH_REMATCH[2]}, below 0.38, the oldest jj the daemon's boot starts with"
}

# news_base sets base_sha to the base: the first parent of the first commit, in HEAD's history,
# that adds a news mark to prompts_dir, which is the newest commit that carries none. The news
# marks are the text between the quotes of every sessions…Mark constant of sessions_file, the
# benchmark's file; a file that names none, writes one with a
# backslash or a quote in its text, or assigns one in another form than its name, = and its text
# in double quotes alone on the line, such as with a comment after it, fails the run, the last
# naming the line, since a mark left unread would move the base later. `git log -S<mark>` names
# each commit that adds or removes a mark and skips merge commits, so a forward merge that brings
# a mark in from main is never the commit found. Of those commits, the first in
# `git rev-list --topo-order --reverse HEAD`, where each commit comes after its parents, has none
# of the others before it in its history. A history in which no commit adds a mark, and a first
# such commit whose parent the clone lacks, as at the edge of a shallow clone, are refused with
# exit 2, naming the remedies.
news_base() {
  local line number=0 marks=() mark found sha adders=() order first remedy
  remedy="a shallow clone lacks that history: fetch it (git fetch --unshallow)"
  [ -r "$root/$sessions_file" ] || fail "this checkout holds no $sessions_file to read the news marks from"
  while IFS= read -r line; do
    number=$((number + 1))
    if [[ "$line" =~ ^[[:space:]]*(sessions[A-Za-z0-9_]*Mark)[[:space:]]*=[[:space:]]*\"(.*)\"[[:space:]]*$ ]]; then
      [[ "${BASH_REMATCH[2]}" != *[\\\"]* ]] ||
        fail "$sessions_file writes the news mark ${BASH_REMATCH[1]} with a backslash or a quote in its text, which this script does not read"
      marks+=("${BASH_REMATCH[2]}")
    elif [[ "$line" =~ (^|[^A-Za-z0-9_])(sessions[A-Za-z0-9_]*Mark)([[:space:]]+[A-Za-z_][A-Za-z0-9_.]*)?[[:space:]]*=([^=]|$) ]]; then
      fail "$sessions_file line $number assigns the news mark ${BASH_REMATCH[2]} in a form this script does not read, so the run would find the base without that mark: write it as ${BASH_REMATCH[2]} = \"<text>\", alone on its line; the line reads: ${line#"${line%%[![:space:]]*}"}"
    fi
  done <"$root/$sessions_file"
  [ "${#marks[@]}" -gt 0 ] ||
    fail "$sessions_file names no news mark (no sessions…Mark constant), so this run cannot find the base, the parent of the first commit that adds one"
  for mark in "${marks[@]}"; do
    found=$(git -C "$root" log --format=%H -S"$mark" HEAD -- "$prompts_dir") ||
      fail "git log could not read the history of $root for the commits that add a news mark"
    while IFS= read -r sha; do
      [ -z "$sha" ] || adders+=("$sha")
    done <<<"$found"
  done
  [ "${#adders[@]}" -gt 0 ] ||
    refuse "no commit in HEAD's history adds a news mark to $prompts_dir, so this run finds no base for its base arm: $remedy"
  order=$(git -C "$root" rev-list --topo-order --reverse HEAD) || fail "git rev-list could not read the history of $root"
  first=$(grep -m1 -Fx -f <(printf '%s\n' "${adders[@]}") <<<"$order") ||
    fail "git rev-list HEAD lists none of the commits git log names as adding a news mark: ${adders[*]}"
  base_sha=$(git -C "$root" rev-parse --verify --quiet "$first^1^{commit}") ||
    refuse "$first, the first commit in HEAD's history that adds a news mark to $prompts_dir, has no parent in this clone, so this run finds no base for its base arm: $remedy"
  note "the base: $base_sha, the parent of $first, the first commit that adds a news mark"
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

# mint_gateway_token mints the pod's identity token for gateway_audience from the GKE metadata
# server (format=full), as the deployment repository's cluster-grants/methodrun.sh does
# (read_gateway_token), and writes it alone to key_file, mode 600, beside it first and then moved
# over, so the driver never reads half a token. It sets gateway_exp to the token's exp claim, and
# adds the token's header, the part before its first dot, to the list the key-leak check reads
# (gateway_tree/headers). The token is in no output and in no command's arguments: curl writes it
# into this shell's variable, and printf, a builtin, writes it to the file. It turns the shell's
# xtrace off for itself (`local -`) before the token stands in a variable, so a run under `bash -x`
# traces no command that holds the token or a part of it. A mint that fails, an answer that is no
# JWT, and a token whose exp claim leaves it gateway_keep_seconds or less write nothing: each sets
# gateway_said to the reason and fails.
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

# refresh_gateway_token is the refresher, which the gateway-token check starts in the background
# after the first mint, and finish stops. It sleeps until the token in key_file has
# gateway_keep_seconds left, mints the next (mint_gateway_token) and says so, with the seconds the
# new token has. After a mint that fails it says why, with the seconds the token in the file has
# left, and tries again gateway_retry_seconds later, for as long as the script runs. It ends by
# itself, and mints nothing more, once the script's own process is gone, as after a KILL that ran
# no finish. Its sleep holds none of the script's output open, so a sleep it leaves behind keeps no
# reader of that output waiting. A TERM ends the refresher and its sleep: bash runs the trap as
# soon as the TERM interrupts the wait, or once a mint in flight has ended.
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

# key_leaks KEY_FILE EVIDENCE prints how many times the key in the file KEY_FILE, or a part of it,
# occurs in the evidence directory EVIDENCE (the key-leak check, once the run ended), and prints
# nothing of the key: grep reads what it looks for from a pipe, and only the count of matches
# leaves it. It looks for the key's first 8 characters, or, where the key is a JWT (three
# base64url parts joined by dots), for its header, the part before its first dot: a JWT's first 8
# characters are those of every JWT whose header names its algorithm first, so they would count
# any token the evidence holds. The key stands in a variable of this function alone, which turns
# the shell's xtrace off for itself (`local -`) before it reads the file, so a run under `bash -x`
# writes no part of the key into its transcript. It fails, and prints no count, where the key file
# cannot be read or holds nothing: its caller runs it in a command substitution, where bash clears
# -e, so a read that failed would otherwise count the empty key's no characters and pass the check.
key_leaks() {
  local -
  set +x
  local key needle
  key=$(<"$1") || return 1
  [ -n "$key" ] || return 1
  needle=${key:0:8}
  [[ ! "$key" =~ ^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$ ]] || needle=${key%%.*}
  { grep -rFoa -f <(printf '%s\n' "$needle") "$2" || true; } | wc -l
}

# head_only_why WORD prints the why of WORD's entry of head_only, and answers 1 for a step that
# has none, whose base arm the driver's plan of a full run makes (check_plan).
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

# A plan is the driver's lines `plan step <word> <name> <arm>…`, one for each step it makes, in
# the order it makes them, and `plan runs <n>`, how many runs each arm makes of each step
# (sessionsPick.plan in the driver's step table). plan_words PLAN prints the word of each step of
# the plan PLAN, in its order, one a line; plan_step PLAN WORD prints the name of WORD's step and
# each arm PLAN makes it in, `<name> <arm>…`, and nothing for a step PLAN does not make; plan_runs
# PLAN prints its count of runs.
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

# driver_plan STEP ARM RUNS prints the plan the benchmark makes of the pick that
# APPROVED_VERSION_NEWS_STEP, APPROVED_VERSION_NEWS_ARM and APPROVED_VERSION_NEWS_RUNS name as STEP,
# ARM and RUNS, each empty for none: the `plan …` lines it prints under -part-two-plan, which makes
# no run. The benchmark runs with no LEGION_TEST_PG_DSN, so its package's tests make no database.
# A pick the driver refuses (its line `plan refused: <why>`) is the caller's input, refused with
# exit 2 in the driver's words. A build or a benchmark that fails otherwise, or prints a plan of no
# step, a step of no arm or of an arm other than head and base, or no count of runs, fails the
# run. Its caller reads the plan through a command substitution, whose failure ends the run under
# set -e with the status of the refusal or the failure here.
driver_plan() {
  local out status=0 refused plan tag kind word name arms arm steps=0 runs=''
  out=$(env -u LEGION_TEST_PG_DSN APPROVED_VERSION_NEWS_STEP="$1" APPROVED_VERSION_NEWS_ARM="$2" \
    APPROVED_VERSION_NEWS_RUNS="$3" go -C "$root/packages/daemon" test -count=1 -run '^$' \
    -bench "^$bench\$" -benchtime=1x ./internal/daemon -args -part-two-plan 2>&1) ||
    status=$?
  refused=$(grep -m1 '^plan refused: ' <<<"$out" || true)
  [ -z "$refused" ] || refuse "the driver refuses the pick: ${refused#plan refused: }"
  [ "$status" -eq 0 ] ||
    fail "the benchmark's plan ended with status $status and printed no plan: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  plan=$(grep '^plan ' <<<"$out" || true)
  while read -r tag kind word name arms; do
    [ -n "$tag" ] || continue
    case "$tag $kind" in
      'plan step')
        steps=$((steps + 1))
        [ -n "$arms" ] || fail "the driver planned $word in no arm: $tag $kind $word $name"
        for arm in $arms; do
          [ "$arm" = head ] || [ "$arm" = base ] ||
            fail "the driver planned $word in the arm '$arm', which is neither head nor base"
        done
        ;;
      'plan runs')
        [[ "$word" =~ ^[1-9][0-9]*$ ]] && [ -z "$name$arms" ] ||
          fail "the driver planned '$word $name $arms' runs, which is no count of runs"
        runs=$word
        ;;
      *) fail "the driver printed a plan line this script does not read: $tag $kind $word $name $arms" ;;
    esac
  done <<<"$plan"
  [ "$steps" -gt 0 ] && [ -n "$runs" ] ||
    fail "the driver printed no plan of steps and runs: $(tail -n 5 <<<"$out" | tr '\n' ' ')"
  echo "$plan"
}

# check_plan fails the run, naming the step, where the driver's plan of a full run (full_plan) and
# head_only disagree: a step the plan makes in the head arm alone that head_only holds no
# measurement for, whose control would be gone with nothing to say why; a step the plan makes in
# both arms that head_only holds a measurement for, whose control the last line would print as
# retired where it can bite; and an entry of head_only for a step the plan does not make.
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

# part_two_deadline prints the run's deadline, a Go duration: part_two_minutes for each run this
# run's plan (part_two_plan) makes, its count of runs in each arm of each step, and
# part_two_setup_minutes more.
part_two_deadline() {
  local word name arms list armed=0
  for word in $(plan_words "$part_two_plan"); do
    read -r name arms <<<"$(plan_step "$part_two_plan" "$word")"
    read -ra list <<<"$arms"
    armed=$((armed + ${#list[@]}))
  done
  echo "$((armed * $(plan_runs "$part_two_plan") * part_two_minutes + part_two_setup_minutes))m"
}

# pick_said prints what a run that picks its runs made of a full run, which opens its part of the
# last line: that it is a partial run; the pick, by each variable it set; each step and arm the
# driver's plan of a full run (full_plan) makes and this run's plan (part_two_plan) does not; and
# this run's count of runs of each arm, where it is not a full run's. The plan check prints it
# once, into picked.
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

# part_two_step PROOF WORD reads the `run <step> <arm> <n>: <outcome> …` lines of WORD's step in
# the benchmark's output PROOF, for each arm this run's plan (part_two_plan) makes the step in,
# each of which the driver ran as many times as the plan says. A PASS or FAIL run reached the
# step's assertion, and it counts for its arm. A SETUP run stopped before the assertion, and a
# HARNESS run is a fault of the harness before or after it. Neither counts, and each is noted by
# its line. A line of an arm the plan does not make the step in is not read. It sets step_said,
# the step's part of the last line: WORD, each arm's passed runs of those that reached the
# assertion, the runs not counted, and the control's verdict. The control bites only when a base
# run failed at its assertion. A step that runs in the head arm alone has none: a step of
# head_only in a run that picks no arm says why (head_only_why), and a step whose base arm the
# pick left out says so. It also sets head_missed: each head run that did not reach its assertion
# and pass, by its line, each after `; `.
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

mkdir -p "$version_news_evidence"
transcript_to "$version_news_evidence/transcript.log"
trap finish EXIT

begin arguments
[ $# -eq 0 ] ||
  refuse "this script takes no argument, and was given '$*': APPROVED_VERSION_NEWS_STEP, APPROVED_VERSION_NEWS_ARM and APPROVED_VERSION_NEWS_RUNS pick its runs"
# The pick of the runs, which the driver reads from the same three variables: the plan check reads
# what the pick makes from the driver's plan of it (driver_plan), and the driver refuses a value
# that names no step, no arm or no count. pick is the three together, empty for a run that picks
# none.
pick_step=${APPROVED_VERSION_NEWS_STEP:-} pick_arm=${APPROVED_VERSION_NEWS_ARM:-} pick_runs=${APPROVED_VERSION_NEWS_RUNS:-}
pick=$pick_step$pick_arm$pick_runs
for tool in go git tar python3 bun; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
check_jj
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
# require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
# these three. It names the variable and not its value (require_loopback_env), so a run under
# `bash -x` traces no DSN.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
# A caller's own model key reaches nothing the run starts: no build, no Dispatch and no daemon
# holds it. The benchmark reads the key file in its counting proxy alone, which adds the key to
# each model request; a pane holds only a placeholder.
unset ANTHROPIC_API_KEY
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
note "store LEGION_TEST_PG_DSN on $db_host (not printed)"
[ -n "${LEGION_TEST_OMP:-}" ] ||
  refuse "LEGION_TEST_OMP is required: it names the Oh My Pi every pane runs (an absolute executable path). The run launches real agents and guesses no build"
[ -x "$LEGION_TEST_OMP" ] || refuse "LEGION_TEST_OMP ($LEGION_TEST_OMP) is not an executable file"
[ -n "${ANTHROPIC_BASE_URL:-}" ] || refuse "ANTHROPIC_BASE_URL is required: it names the model gateway the sessions reach"
# The model key: the key file's key where it holds one, and otherwise the pod's identity token for
# the audience APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names, which the gateway-token check below
# mints into a key file of the run's own.
key_file=${APPROVED_VERSION_NEWS_MODEL_KEY_FILE:-/var/run/model-gateway-key/key}
if [ -r "$key_file" ] && [ -s "$key_file" ]; then
  key_said="model key file $key_file (read by the benchmark, never printed)"
else
  gateway_audience=${APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE:-}
  [ -n "$gateway_audience" ] ||
    refuse "the model key file $key_file is not a readable file with a key in it, and APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names no audience of the pod's identity token to run on in its place: the sessions run their turns on one of the two (APPROVED_VERSION_NEWS_MODEL_KEY_FILE names another key file; APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE names the audience the cluster model gateway takes, and mints the token in a pod the gateway lets in so)"
  case "$gateway_audience" in
    *[!A-Za-z0-9._~:/-]*)
      refuse "APPROVED_VERSION_NEWS_GATEWAY_AUDIENCE holds a character other than letters, digits and ._~:/-, which the metadata server's URL would need escaped"
      ;;
  esac
  command -v curl >/dev/null || fail "curl is not on PATH: it mints the pod's identity token from the metadata server"
  key_said="the pod's identity token for the audience $gateway_audience in place of a key, since the model key file $key_file holds none (minted below, read by the benchmark, never printed)"
fi
news_base
[ -n "$(git -C "$root" ls-tree --name-only "$base_sha" "$prompts_dir/roles")" ] ||
  refuse "the base $base_sha holds no $prompts_dir/roles, so the base arm has no prompts"
note "the base $base_sha's prompts, Oh My Pi $LEGION_TEST_OMP, $key_said"
note "evidence: $version_news_evidence"
pass

# The pod's identity token, where the run uses it in place of a key file's key: the first mint,
# into a key file of the run's own scratch before anything is built, so a pod that cannot mint
# costs no build, and the refresher, which mints it again until the script ends (finish stops it).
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

# The plan is the driver's: the plan check runs the benchmark from this checkout under
# -part-two-plan and reads its plan of a full run and, for a run that picks, of its pick
# (driver_plan) before any session starts, so that a pick the driver refuses costs no run. It
# holds head_only to the plan of a full run (check_plan), and counts the run's deadline from this
# run's plan.
begin plan
picked=''
full_plan=$(driver_plan '' '' '')
part_two_plan=$full_plan
[ -z "$pick" ] || part_two_plan=$(driver_plan "$pick_step" "$pick_arm" "$pick_runs")
note "the driver's plan of a full run:"
while IFS= read -r line; do note "  $line"; done <<<"$full_plan"
if [ -n "$pick" ]; then
  picked=$(pick_said)
  note "the driver's plan of this run, $picked:"
  while IFS= read -r line; do note "  $line"; done <<<"$part_two_plan"
fi
check_plan
deadline=$(part_two_deadline)
note "the run's deadline is $deadline"
pass

# The run: the benchmark once, over this checkout, with the base commit's prompt files extracted
# for its base arm into a scratch directory of their own. Its output and its logs go in a fresh
# part-two.* directory of the evidence directory, so no proof.log an earlier run left there is
# read as this run's, and its temporary files in a work directory removed on any exit. Under -v
# its body prints `--- PASS: <body>` only once it ran to its end, so the check holds that line too.
begin sessions
prompts_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-approved-version-news-prompts.XXXXXXXX")
git -C "$root" archive "$base_sha" "$prompts_dir/roles" "$prompts_dir/go" |
  tar -x -C "$prompts_tree" || fail "git archive of $base_sha's prompts into $prompts_tree failed"
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-approved-version-news.XXXXXXXX")
part_two=$(mktemp -d "$version_news_evidence/part-two.XXXXXX")
proof=$part_two/proof.log
status=0
APPROVED_VERSION_NEWS_MODEL_KEY_FILE=$key_file APPROVED_VERSION_NEWS_BASE_PROMPTS=$prompts_tree \
  APPROVED_VERSION_NEWS_BASE_COMMIT=$base_sha LEGION_TEST_DAEMON_LOG_DIR=$part_two TMPDIR=$work \
  go -C "$root/packages/daemon" test -count=1 -v -timeout "$deadline" -run '^$' -bench "^$bench\$" \
  -benchtime=1x ./internal/daemon 2>&1 | tee "$proof" || status=$?
note "the benchmark ended with status $status; $proof keeps its output"
sessions_ran='the sessions ran, and the run stopped before it counted them'
pass

# The key, counted in every file the run kept and printed nowhere: grep reads what it looks for from
# a pipe or a file, and only the count of matches leaves it. For a key file's key that is the key's
# first 8 characters, or its header where the key is a JWT (key_leaks). For the identity token it
# is the header of each token the run minted, which mint_gateway_token lists: the first 8
# characters of a JWT are those of every JWT whose header names its algorithm first, while the
# header of a token Google signs also names the key it signs with, and every token signed with
# that key opens with it, so the list stands for every token a run of part two read.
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

# A run that picks its runs is a measurement, a partial run, and never a pass: its part of the
# last line opens with the pick and what it left out of a full run (picked, which the plan check
# made with pick_said), and, once every head run the pick makes reached its assertion and passed,
# its verdict is MEASURED.
begin counts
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
[ "$status" -eq 0 ] || fail "the benchmark failed (status $status); $proof keeps each run's evidence"
grep -q "^--- PASS: $body " "$proof" ||
  fail "the benchmark's body did not run to its end: it skipped, or the benchmark ran nothing; $proof says why"
[ -z "$pick" ] || verdict=MEASURED
pass
run_end
