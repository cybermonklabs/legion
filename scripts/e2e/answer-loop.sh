#!/usr/bin/env bash
# Controlled answer-loop integration fixture (scripts/e2e/docs/answer-loop.md), not a tmux
# deployment. It checks that the unmodified branch daemon refuses brokered answers under tmux.
# A separate fixture binary runs the answer loop, using real Dispatch, Envoy, cipherd, Oh My Pi
# and model routes, with stopped agents in tmux's files and PostgreSQL conversation stores.
# The agents' conversations hold the decisions scripts/e2e/answer-loop/questions.json names.
# Every acceptance criterion of the plan's table (A1-A10, A12-A19), and the rows after it (A20: a
# person's reply in a thread under a stopped agent's answer; A21: a role mention of a failed agent
# on an issue still in the workflow; A22: the loop's dispatch tool; A23: its web_search tool;
# A26: the answer engine's tool set and refusal of an extra tool), is
# one check that prints its evidence; the summary lists each as PASS, FAIL or WAITING with what it
# waits on. Each answering row that ran has a control row of its own, `A<n> control`, run in A13's
# phase with `answers` removed (run_controls): the row's own read over a message of the control's
# own, which must fail. It runs in a Legion issue pod (no docker, no root, no psql, no tmux) and on
# a devbox.
#
#   bash scripts/e2e/answer-loop.sh
#
# Inputs (environment):
#   LEGION_E2E_MODEL_ROUTE       how the run's model calls are keyed and where they go, as Stage 2's
#                                and Stage 3's proofs take it: `key-file`, the default, or
#                                `gateway`. The agents and the answer engine call the endpoint through
#                                a recording proxy. A10 checks each required model route at bring-up.
#   LEGION_E2E_ANTHROPIC_KEY_FILE, ANTHROPIC_API_KEY
#                                under `key-file`: a file holding the key, or the key itself. The
#                                rig copies it to a 0600 file. The agents and engine read that copy.
#   LEGION_E2E_MODEL_BASE_URL, ANTHROPIC_BASE_URL
#                                the endpoint that key is for (lib/model-endpoint.sh), Anthropic's
#                                own when neither is set: the recording proxy's upstream.
#   LEGION_E2E_MODEL_GATEWAY_URL under `gateway`, the base URL under which the model gateway
#                                serves /v1/messages with its own credential, a LiteLLM
#                                gateway's root (lib/install-model-gateway.sh): the proxy's
#                                upstream. `hawk-token`
#                                keys the agents and answer engine, unless the next input names
#                                another command.
#   LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND
#                                under `gateway`, optional: shell text that prints the bearer the
#                                gateway takes, for a gateway keyed by a short-lived token instead
#                                of by `hawk-token` (a CI runner's federated identity, whose token
#                                expires long before a run ends). The run writes it into a 0700
#                                script of its work directory, carrying this shell's PATH, HOME,
#                                XDG base directories and session bus address. The agents and
#                                engine call the script for each key read. It keeps no bearer.
#                                The token is not written to evidence. The proxy sends it as
#
#                                `Authorization: Bearer <token>` (--api-key-as-bearer), the header
#                                shape none of the three clients can be told to send itself. Set,
#                                `hawk-token` is not required.
#   LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND, LEGION_E2E_REVIEW_APP_KEY_COMMAND
#                                shell text that prints each role App's PEM private key on stdout
#                                (lib/github-apps.sh). The run runs each once, here on the driver,
#                                in the operator's own environment, into $work/app-key/<role>/
#                                key.pem (0600, in a directory of mode 0700 that cleanup removes
#                                on every exit), and every token of the run — the daemon's, which
#                                reads the key through that App's private_key_command, and the
#                                rig's own — is minted from that key. Both commands are required
#                                for the workflow, with no default and no fallback. The rig starts
#                                a local broker for Dispatch identity, not the operator's broker;
#                                with either key command unset the run says which and runs claims-only, where
#                                the daemon has no dispatch_url and no github_apps, so the answer
#                                loop is off and every answering criterion WAITS on that input.
#   LEGION_E2E_IMPLEMENT_APP_ID, LEGION_E2E_REVIEW_APP_ID
#                                each App's numeric id (lib/github-apps.sh; the defaults are this
#                                repository's own deployment's). The implement App is proved
#                                installed on the smoke repository before anything else.
#   LEGION_E2E_A17_FIXTURE_REPO   required for workflow-mode A17: owner/name of a dedicated
#                                fixture under another owner, with an existing README.md.
#   LEGION_E2E_BASE_REV           the base commit A13 compares against (default main@origin).
#   LEGION_E2E_OMP_BIN            the Oh My Pi binary (default /opt/omp/bin/omp, else the .omp-pin
#                                mise resolves).
#   LEGION_E2E_ANSWER_LOOP_EVIDENCE_DIR, LEGION_E2E_ANSWER_LOOP_CACHE
#                                where the evidence goes (default a new directory under $TMPDIR) and
#                                where the pinned downloads and the base commit's build are kept
#                                between runs (default $TMPDIR/legion-e2eal-cache).
#   LEGION_E2E_ANSWER_LOOP_ONLY, LEGION_E2E_ANSWER_LOOP_STORES
#                                narrow a run while a check is fixed: the criteria to run (e.g.
#                                "boot A6"; default all) and the stores (default "files postgres").
#                                The bring-up and the stopped agents are made as always.
#   LEGION_E2E_A22_BASE_CONTROL  1 to require the base control, 0 to disable it; by default it runs
#                                with A22 when the built base still has the broker-off guard.
#   PLAYWRIGHT_BROWSERS_PATH     where Playwright's Chromium lives, for A3's conversation-page leg,
#                                the one check of this proof that opens a page (default the run's
#                                cache; it is installed there once when it is missing). A run with
#                                no workflow, and one narrowed past A3, opens no page and installs
#                                nothing.
#
# Everything the run starts is its own and stopped by exact pid on exit: Postgres (theseus-rs's
# PostgreSQL 18 with pgvector and pg_textsearch), nats-server, the recording proxy, the Envoy
# inbox, the listener, Dispatch, each daemon and its private tmux server, and the keepers holding
# the listener's, Dispatch's and the daemons' ports. The run's GitHub writes
# are on the smoke repository (A7, A17, A18 and A19's pull requests, comments and reviews, each recorded by
# id and closed or deleted on exit). A17 also sends the same stale README.md update twice to its
# dedicated fixture and requires both calls to leave the default branch unchanged.
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
tmp_root=${TMPDIR:-/tmp}
tmp_root=${tmp_root%/}
work=$(mktemp -d "$tmp_root/legion-e2eal.$$.XXXXXXXX")
evidence=${LEGION_E2E_ANSWER_LOOP_EVIDENCE_DIR:-$(mktemp -d "$tmp_root/legion-e2eal-evidence.XXXXXXXX")}
cache=${LEGION_E2E_ANSWER_LOOP_CACHE:-$tmp_root/legion-e2eal-cache}
mkdir -p "$evidence/logs" "$evidence/a13" "$evidence/sessions" "$cache"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# Every program the run execs from here on carries its mark, and cleanup's sweep ends what carries it
# and nothing else (marked_processes, lib/process-tree.sh). The services and the daemons start
# under `env -i`, so service_env and start_daemon name the mark again. A fork of this shell that
# execs nothing, the asker's heartbeat, carries none and is stopped by its pid. The transcript's
# tee, started above, carries none, so it outlives the sweep and writes the run's last line.
export LEGION_E2E_RUN=$work

# ---- pins ------------------------------------------------------------------------------------------
# PostgreSQL 18 as //bazel/postgres builds it (bazel/postgres/extensions.bzl): theseus-rs's
# relocatable binaries, conda-forge's pgvector (Dispatch's migrations create the vector extension)
# and PGDG's pg_textsearch, which Dispatch's search needs preloaded (migration 20261208053027).
pg_version=18.7.0
pg_archive_url=https://github.com/theseus-rs/postgresql-binaries/releases/download/$pg_version/postgresql-$pg_version-x86_64-unknown-linux-gnu.tar.gz
pg_archive_sha256=53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4
pgvector_package=pgvector-0.8.6-h1b92c21_0
pgvector_url=https://conda.anaconda.org/conda-forge/linux-64/$pgvector_package.conda
pgvector_sha256=c822d543da828d00f48fd67973a8661edcc67342ea7bda8aa51d7d05ee6f4395
pg_textsearch_url=https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb
pg_textsearch_sha256=5889340d153f7454e773725d187f196cd8d2914c51e0cee9fba518e9ab83ba33
debian_pool=https://deb.debian.org/debian/pool/main
# tmux and the libraries it links, unpacked with dpkg-deb when the host has no tmux.
tmux_debs=(
  "t/tmux/tmux_3.5a-3_amd64.deb e6b6aa51780044e2c4a0e618c33f832b70ec80caa30303e6c254a0c851b5af78"
  "libe/libevent/libevent-core-2.1-7t64_2.1.13-stable-1~deb13u1_amd64.deb faa7d20cc8fa05ac3b0497065fa60bc920eacd3711ff039649d43a7aa34421ce"
  "libu/libutempter/libutempter0_1.2.1-5_amd64.deb 92872367e010acf25765c18006f40317606628739ace4187c37e8230419b8d20"
  "j/jemalloc/libjemalloc2_5.3.1-2_amd64.deb 115b797f5a25d70cbe81373c9f1cce78536ed2a8a6d9dd5a061682a2340a25df"
)
# nats-server at packages/envoy/go.mod's own pin, installed with `go install` so its pid is its own.
# The Envoy listener and the daemon refuse a nats-server below v2.11.12, v2.12.4 or v2.14.0
# (packages/envoy/natsversion).
nats_version=v2.15.1
# Anthropic's list prices, USD per million tokens: input, output, cache write (5 minutes), cache read.
# GPT-6.1's prices come from the model gateway's GET /model/info:
# model_info.input_cost_per_token 2e-06, output_cost_per_token 1e-05,
# cache_creation_input_token_cost 2.5e-06 and cache_read_input_token_cost 1e-07 per token.
model_prices=
# answers.web_search (A23): the Anthropic model each search runs on, priced above as the loop's
# own model is, and the fee per search, a plain number of USD (internal/websearch), which every
# branch daemon's answers block names but A23's absence leg's.
web_search_model=
web_search_fee=0.01
# The answer bound the loop answers the GPT-6.1 merger under, in A10's GPT-6.1 clause and A23's
# GPT-6.1 search leg, each on a daemon booted for that leg (gpt_bound_leg), and every wait for one
# of those answers: the bound and a minute for the post after it. Every other row's daemon keeps
# its own bounds, answers-<store>.yaml the product's default answer_seconds of 180. In two proof
# runs one GPT-6.1 call took 191 s (A23, postgres) and 208 s (A10, postgres), and the loop ended each
# answer with its own answer_seconds fault, as A12 requires, failing rows that prove the GPT-6.1
# agent's resume and search, not the bound.
gpt_answer_seconds=300
gpt_answer_wait=$((gpt_answer_seconds + 60))
repo=sjawhar/legion-smoke
questions_file=$root/scripts/e2e/answer-loop/questions.json

# ---- run state -------------------------------------------------------------------------------------
ok=
check=setup
timeout_hook=
mode='claims-only'
# The App key command inputs this run was not given, set in prerequisites and empty in workflow
# mode: what the mode note and every answering criterion's WAITING line name
# (lib/answer-loop-reads.sh, app_keys_missing_names and answering_blockers).
app_keys_missing=()
base_rev=${LEGION_E2E_BASE_REV:-main@origin}
a17_fixture_repo=${LEGION_E2E_A17_FIXTURE_REPO:-}
# The model route, settled in prerequisites: which route was taken, the endpoint the recording
# proxy forwards to, and the key the agents and answer engine use: a 0600 file under `key-file`
# or a command under `gateway`. The run creates the file or command itself.
# gateway_token_helper is the run's 0700 script holding
# LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND, set only when that input is, and the one thing the
# gateway route's key commands then run.
model_route=
model_upstream=
model_key_file=
model_key_command=
gateway_token_helper=
# The key command install_model_route gave each profile's anthropic provider, by profile: the
# command install_gpt_route keys the same profile's openai provider with.
declare -A profile_key_command=()
# A10's GPT-6.1 agent, the branch daemon's one merger: its model, as the conversation names it and
# as its provider does (`openai/gpt-6.1-sol`, `gpt-6.1-sol`), and the thinking level it runs at
# (questions.json, agents.gpt); why the model route does not serve that model, empty when it does
# (gpt_preflight); and the Oh My Pi overlay the merger's panes name in PI_CONFIG_FILES
# (install_gpt_route, role_config_files.merger), written only when the route serves the model.
gpt_model=
gpt_model_id=
gpt_level=
gpt_refusal='the model route was not asked'
gpt_overlay=$work/gpt-merger-overlay.yml
thinking_overlay=$work/reviewer-thinking.yml
kimi_overlay=$work/kimi-planner.yml
gemini_overlay=$work/gemini-tester.yml
declare -A chat_model=() chat_role=() chat_refusal=()
# What the daemon gpt_bound_leg booted for the current GPT-6.1 leg reads back of its answer bound,
# in the words that leg's PASS names it with.
gpt_bound_said=
a10_gpt_detail=
# LEGION_E2E_ANSWER_LOOP_ONLY (criteria, e.g. "boot A1 A6") and LEGION_E2E_ANSWER_LOOP_STORES
# (default "files postgres") narrow a run while a check is being fixed: the bring-up and the stopped
# agents are made as always, and only the named checks run. A run that proves the criteria sets
# neither.
only=${LEGION_E2E_ANSWER_LOOP_ONLY:-}
only=" ${only//,/ } "
stores=${LEGION_E2E_ANSWER_LOOP_STORES:-files postgres}
wanted() { [ "$only" = "  " ] || [[ "$only" == *" $1 "* ]]; }
run_tag=$(((($$ + $(date +%s)) % 90000) + 10000))
# The run's refusal marker and the reason its stand-in shared public leak check refuses it
# (install_leak_check, A17's leak-guard leg): the marker is the run's own, so no text of another
# run meets it, and it holds neither an apostrophe nor a glob character, because the stand-in
# matches it with `case` and prints the reason with `echo '…'`.
leak_marker=answer-loop-leak-$run_tag
leak_reason='the answer loop proof stand-in refuses this call'
proof_human_user=smoke
dispatch_actor=
dispatch_base=
project=
pg_pid=
nats_pid=
proxy_pid=
inbox_pid=
a7_relay_pid=
asker_heartbeat_pid=
listener_pid=
dispatch_pid=
daemon_pid=
listener_keeper_pid=
dispatch_keeper_pid=
daemon_keeper_pid=
port_pg=
port_nats=
port_proxy=
port_listener=
port_dispatch=
port_daemon=
store=
# The daemon under test in the current step: its binary, config, log, HOME and profile.
daemon_bin=
branch_daemon=
daemon_config=
daemon_log=
daemon_home=
daemon_profile=
# The dispatch command each daemon's answer loop runs as its dispatch tool (A22), handed to it as
# LEGION_DISPATCH_PATH: the branch's own pi-envoy pack's `bin/dispatch`, the shim the worker image
# installs, set once the branch's plugins are installed (bring-up). A22's absence leg boots one
# daemon with it empty, on a PATH holding no dispatch either. daemon_env is every variable a
# daemon boots with (daemon_environment), which `legion config check` is run with too.
daemon_dispatch=
daemon_env=()
# A3 and A21 use the Dispatch web app and Playwright Chromium; both stay empty
# for a run that drives no browser.
web_dist=
web_browser=
github_writes=()
results=()
declare -A agent=()
# The answering rows that ran in each pass, by store, as criterion lets each run, and what each
# row's control (run_controls) sent and keeps for its read, keyed `<store>:<row>.<field>`.
declare -A rows_ran=()
declare -A control=()
# What the last read said (each row's read sets it, `<row>_read`); what a control's reads said is
# control[<store>:<row>.said] (read_failed).
read_said=
# The one wait of the controls of a pass, after every control's message is sent and before any is
# read: the longest a row's own read waits for its answer (A12's, A17's, A18's and A20's 300 s) but
# for the GPT-6.1 merger's legs, whose gpt_answer_wait covers the rig's own bound on that model's
# answers (gpt_answer_seconds), which a daemon with answers removed has no block to hold.
control_wait=300
# The row that asks the loop questions now, as answers_begin opened it (criterion for an answering
# row, run_a13 for A13's control): its name and store, the store's daemon log (every boot of the
# pass appends to the one file) and how many lines it held when the row began, which questions of
# those lines are its (answers_named: empty for criterion's rows, `every` for A13's control;
# row_answers), and the writes the row's questions ask for (asks_writes), none unless the row says.
# record_result reads the row's answers out of that log and keeps what it took in answers_taken,
# one JSON line an answer, which read_pass_answers reads again once the pass is over, over the
# pass's lines since answers_pass_from; that read writes each answer of the pass as a line of
# answer_calls_tsv.
answers_row=
answers_store=
answers_log=
answers_from=
answers_named=
answers_asked=()
answers_taken=
answers_pass_from=0
answer_calls_tsv=$evidence/answer-calls.tsv

begin() { check=$1; printf '== %s\n' "$check"; }
note() { printf '   %s\n' "$*"; }
pass() { printf 'ok %s\n' "$check"; }
fail() { printf 'FAIL %s: %s\n' "$check" "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/rig.sh
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-daemon-start.sh
. "$root/scripts/e2e/lib/answer-daemon-start.sh"
# shellcheck source-path=SCRIPTDIR source=lib/omp-home.sh
. "$root/scripts/e2e/lib/omp-home.sh"
# shellcheck source-path=SCRIPTDIR source=lib/workflow.sh
. "$root/scripts/e2e/lib/workflow.sh"
# shellcheck source-path=SCRIPTDIR source=lib/model-endpoint.sh
. "$root/scripts/e2e/lib/model-endpoint.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-loop-reads.sh
# Every read a criterion is judged by, apart from the rig that produces what they read, so that
# lib/answer-loop-reads.test.ts runs each of them over fixtures with no model and no services.
. "$root/scripts/e2e/lib/answer-loop-reads.sh"
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-identity.sh
# Without its own identity at the listener, Dispatch refuses every `role:` send, including a
# role mention (A3's thread leg).
. "$root/scripts/e2e/lib/dispatch-identity.sh"
# shellcheck source-path=SCRIPTDIR source=lib/answer-loop-broker.sh
. "$root/scripts/e2e/lib/answer-loop-broker.sh"
# Nothing the run starts inherits the operator's Dispatch bearer.
unset DISPATCH_TOKEN

# log_size NAME is the size of the service's log now, so a restart's wait reads only what this boot
# wrote: lib/rig.sh's start_process appends every boot of a service to the one log.
log_size() { stat -c %s "$evidence/logs/$1.log" 2>/dev/null || printf '0\n'; }
# log_lines FILE is how many lines FILE holds now. It prints nothing and fails for a file it cannot
# read, and each caller says what it takes then.
log_lines() { wc -l 2>/dev/null <"$1"; }

# record_result CRITERION VERDICT DETAIL: one summary row, for the current store ("-" for a
# criterion that does not run per store). VERDICT is PASS, FAIL or WAITING; DETAIL says why.
# Every row passes through here, so the answers of a row that asks the loop are read here and in no
# row of its own: for the row answers_begin opened in this store, every question the daemon's log
# first names since the row began (row_answers), or for A13's control every question it names since
# then, counted from there (answers_named `every`). The row records FAIL when the writes of those
# answers that posted or may have are not the writes its questions ask for (asks_writes; none
# unless the row says), when a call that ran logs no `write` (writes_fault), or when its log could
# not be read; and its detail ends with each answer's counts (answers_clause), which no verdict
# reads. The read moves the row's start to where it stopped, so a second result of the row would
# read only what came after the first, and it keeps each answer it took, with the summary line it
# took it for and the lines it read, for read_pass_answers, which reads what the answer did after.
# answers_begin opens each answering row (criterion) and A13's control, whose daemon runs with
# `answers` on, its questions asking for no write (run_a13). A row it did not open and a row of
# another store read nothing: the other controls run on a daemon with no `answers`, where no loop
# answers.
record_result() {
  local verdict=$2 detail=$3 end answers fault
  if [ -n "$answers_row" ] && [ "$1" = "$answers_row" ] && [ "${store:--}" = "$answers_store" ]; then
    if [[ $answers_from =~ ^[0-9]+$ ]] && end=$(log_lines "$answers_log") &&
      answers=$(head -n "$end" "$answers_log" | row_answers "$answers_from" "$answers_named"); then
      answers_from=$end
      if ! fault=$(writes_fault "$answers" ${answers_asked[@]+"${answers_asked[@]}"}); then
        verdict=FAIL
        detail+="; $fault"
      fi
      detail+=$(answers_clause "$answers")
      answers_taken+=$(jq -c --arg row "$1" --argjson entry "${#results[@]}" --argjson upto "$end" \
        '.[] | {question, row: $row, entry: $entry, upto: $upto}' <<<"$answers" 2>/dev/null || true)$'\n'
    else
      verdict=FAIL
      detail+="; its answers could not be read from $answers_log after its line ${answers_from:-(none counted)}, so no write of theirs was judged"
    fi
  fi
  results+=("${store:--}|$1|$verdict|$detail")
  printf '%s %s (%s): %s\n' "$verdict" "$1" "${store:--}" "$detail"
}
# fail_entry ENTRY WHY records FAIL for results[ENTRY], a row's summary line recorded earlier, WHY
# put before the answers' counts its detail ends with (answers_clause), and says so in the
# transcript. An entry the summary does not hold is left.
fail_entry() {
  local r_store r_row r_verdict r_detail head counts=
  [[ $1 =~ ^[0-9]+$ ]] && [ -n "${results[$1]:-}" ] || return 0
  IFS='|' read -r r_store r_row r_verdict r_detail <<<"${results[$1]}"
  head=${r_detail%"$answers_clause_lead"*}
  [ "$head" = "$r_detail" ] || counts="$answers_clause_lead${r_detail##*"$answers_clause_lead"}"
  results[$1]="$r_store|$r_row|FAIL|$head; $2$counts"
  printf 'FAIL %s (%s), recorded %s before the pass ended: %s\n' "$r_row" "$r_store" "$r_verdict" "$2"
}
# read_pass_answers LOG reads, once the pass's last daemon has stopped, every answer the store's
# daemon log LOG first names since the pass began (pass_answers over answers_pass_from and
# answers_taken, under the rule of the row answers_begin opened last, answers_named: after A13's
# control, every answer named since its count), so no call of an answer goes unread: an answer may
# still be running when its row records its result, and what it does after is read here. A row one
# of whose answers, past the lines the row read, made a write that posted or may have, or a call
# that logs no `write`, records FAIL now (fail_entry), naming each such call. An answer no row's
# read took, first named between two rows, is no row's to fail: the transcript names it with its
# counts and each write it made, and its line of answer_calls_tsv names the row `between rows`.
# Every answer of the pass is then a line of answer_calls_tsv, counted over the whole pass. A read
# that fails fails every row of the pass that took an answer, since none of their later calls was
# read.
read_pass_answers() {
  local answers entry late line
  if ! answers=$(pass_answers "$answers_pass_from" "$answers_taken" "$answers_named" <"$1" 2>/dev/null); then
    for entry in $(jq -r '.entry' <<<"$answers_taken" 2>/dev/null | sort -un); do
      fail_entry "$entry" "the read of its answers' calls over $1 once the pass ended failed, so a write they made after its result is unread"
    done
    note "the answers of the $store pass could not be read from $1 once the pass ended"
    return 0
  fi
  while IFS=$'\t' read -r entry late; do
    fail_entry "$entry" "after it recorded its result, its answers made calls its read had not reached: $late"
  done < <(jq -r '[.[] | select(.entry != null and (.late | length) > 0)] | group_by(.entry)[]
    | "\(.[0].entry)\t\([.[].late[]] | join(", "))"' <<<"$answers")
  while IFS= read -r line; do note "$line"; done < <(jq -r "$answer_tool_calls_jq"'.[] | select(.entry == null)
    | "an answer no row read, first named between two rows: \(counts_said)\(if (.written | length) > 0 then "; it wrote " + (.written | map(.said) | join(", ")) else "" end)"' <<<"$answers")
  answers_tsv "$store" "between rows" "$answers" >>"$answer_calls_tsv" || note "the answers of the $store pass could not be written to $answer_calls_tsv"
}
# said_text TEXT prints TEXT's first 300 bytes on one line, or `none` for no text: how a read quotes
# an answer it read (read_said), so a summary row holds one line.
said_text() {
  if [ -n "${1:-}" ]; then
    head -c 300 <<<"$1" | tr '\n' ' '
  else
    printf 'none'
  fi
}

# ---- cleanup ---------------------------------------------------------------------------------------
# github_cleanup closes each pull request (and deletes its branch) and deletes each comment a check
# made on the smoke repository, by the id it recorded (`pr:<number>:<branch>`, `comment:<id>`), as
# the implement App that made them (lib/smoke-pull-request.ts), so nothing the run made outlives it.
github_cleanup() {
  local entry kind id
  for entry in "${github_writes[@]}"; do
    kind=${entry%%:*}
    id=${entry#*:}
    case "$kind" in
      pr) timeout 120 bun "$root/scripts/e2e/lib/smoke-pull-request.ts" close "$work/github-apps.yaml" "$repo" "${id%%:*}" "${id#*:}" >&2 ||
        printf 'could not close %s pull request #%s or delete its branch\n' "$repo" "${id%%:*}" >&2 ;;
      comment) timeout 120 bun "$root/scripts/e2e/lib/smoke-pull-request.ts" delete-comment "$work/github-apps.yaml" "$repo" "$id" >&2 ||
        printf 'could not delete %s comment %s\n' "$repo" "$id" >&2 ;;
    esac
  done
}

kill_tmux_servers() {
  local socket
  for socket in "$work"/tmux/tmux-*/*; do
    [ -S "$socket" ] || continue
    TMUX_TMPDIR="$work/tmux" "$tmux_bin" -S "$socket" kill-server >/dev/null 2>&1 || true
  done
}

cleanup() {
  local status=$?
  set +e
  trap 'printf "cleanup warning: line %s exited %s\n" "$LINENO" "$?" >&2' ERR
  rm -f "$work/anthropic-key" "$work/anthropic-key-header" "$work/gpt-preflight-header" \
    "$work/chat-preflight-header" "$work/provision-token" "$work/gh-read-token"
  stop_pid "$daemon_pid"
  [ -z "${tmux_bin:-}" ] || kill_tmux_servers
  stop_pid "$dispatch_pid"
  stop_pid "$listener_pid"
  stop_pid "$dispatch_identity_issuer_pid"
  stop_pid "$answer_broker_pid"
  stop_pid "$answer_broker_issuer_pid"
  stop_tree "$asker_heartbeat_pid"
  stop_pid "$inbox_pid"
  stop_pid "$a7_relay_pid"
  stop_pid "$proxy_pid"
  stop_pid "$nats_pid"
  stop_pid "$pg_pid"
  stop_pid "$daemon_keeper_pid"
  stop_pid "$dispatch_keeper_pid"
  stop_pid "$listener_keeper_pid"
  stop_marked_processes "$work" || true
  [ "${#github_writes[@]}" = 0 ] || github_cleanup
  # The App keys go next, and unconditionally. They cannot go first, as the other proofs' traps
  # take them: the undo above acts as the implement App and mints its token from that very file.
  # Everything after it is local, so nothing between the two can hang on the network.
  rm -rf -- "$work/app-key"
  # The work directory holds the model key and the agents' key command. Keep only the evidence.
  rm -rf "$work"
  # A private key never expires, so a run that left one on this host fails itself for it
  # (lib/github-apps.sh, app_key_left), whatever else this teardown did.
  app_key_left "$work/app-key" || status=1
  printf "the run's evidence is %s\n" "$evidence" >&2
  [ -n "${ok:-}" ] || [ "$status" != 0 ] || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'printf "FAIL %s: line %s exited %s: %s\n" "$check" "$LINENO" "$?" "$BASH_COMMAND" >&2' ERR
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

# ---- provisioning ----------------------------------------------------------------------------------
# fetch_pinned URL SHA256 FILE downloads URL to FILE once, kept in the cache, and refuses a file whose
# sha256 is not the pinned one.
fetch_pinned() {
  local url=$1 want=$2 file=$3 got
  if [ ! -f "$file" ] || [ "$(sha256sum "$file" | cut -d' ' -f1)" != "$want" ]; then
    curl -fsSL --max-time 600 -o "$file.part" "$url" || fail "could not download $url"
    mv "$file.part" "$file"
  fi
  got=$(sha256sum "$file" | cut -d' ' -f1)
  [ "$got" = "$want" ] || fail "$url has sha256 $got, not the pinned $want"
}

# provision_postgres unpacks theseus-rs's tree, and merges into its lib/ and share/extension/
# conda-forge's pgvector (a zip holding pkg-<package>.tar.zst) and pg_textsearch's library and
# extension files from PGDG's .deb, once per cache, as bazel/postgres/extensions.bzl does.
provision_postgres() {
  pg_root=$cache/postgres-$pg_version
  [ -x "$pg_root/bin/postgres" ] && [ -f "$pg_root/lib/vector.so" ] && [ -f "$pg_root/lib/pg_textsearch.so" ] && return 0
  fetch_pinned "$pg_archive_url" "$pg_archive_sha256" "$cache/postgresql-$pg_version.tar.gz"
  fetch_pinned "$pgvector_url" "$pgvector_sha256" "$cache/$pgvector_package.conda"
  fetch_pinned "$pg_textsearch_url" "$pg_textsearch_sha256" "$cache/pg-textsearch.deb"
  rm -rf "$pg_root.part" "$work/pgvector" "$work/pg-textsearch"
  mkdir -p "$pg_root.part" "$work/pgvector"
  tar -xzf "$cache/postgresql-$pg_version.tar.gz" -C "$pg_root.part" --strip-components=1
  python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extract(sys.argv[2], sys.argv[3])' \
    "$cache/$pgvector_package.conda" "pkg-$pgvector_package.tar.zst" "$work/pgvector"
  tar -I zstd -xf "$work/pgvector/pkg-$pgvector_package.tar.zst" -C "$pg_root.part" lib share
  dpkg-deb -x "$cache/pg-textsearch.deb" "$work/pg-textsearch"
  cp "$work/pg-textsearch/usr/lib/postgresql/18/lib/pg_textsearch.so" "$pg_root.part/lib/"
  cp "$work/pg-textsearch/usr/share/postgresql/18/extension/"pg_textsearch* "$pg_root.part/share/extension/"
  [ -f "$pg_root.part/lib/vector.so" ] && [ -f "$pg_root.part/share/extension/vector.control" ] &&
    [ -f "$pg_root.part/share/extension/pg_textsearch.control" ] || fail "the PostgreSQL tree lacks pgvector or pg_textsearch"
  mv "$pg_root.part" "$pg_root"
}

# pg_sql DATABASE SQL prints the statement's rows as one JSON array, through Bun's Postgres client
# (the host has no psql).
# The reads of the session table through it (check_postgres_store, lib/answer-loop-reads.sh's
# conversation_text) name each table public.<table> and set no pin: they run on the run's own
# scratch Postgres, which the rig starts and whose only
# clients are the rig, its daemon and its panes. The daemon's own reads of it are pinned.
pg_sql() {
  bun "$work/pg-sql.ts" "postgres://postgres@127.0.0.1:$port_pg/$1?sslmode=disable" "$2"
}

# start_postgres starts the run's Postgres, the one service of the run on a port number it picks
# rather than on one the kernel chose and something holds (lib/rig.sh): postgres binds its port
# itself, takes no inherited socket and refuses port 0. The pick is below the kernel's ephemeral
# range, from 10000, where the kernel numbers no connection's own port, and it can still be taken
# before postgres binds it, so a start that fails is made again on another pick, five times in all.
start_postgres() {
  local attempt low
  read -r low _ </proc/sys/net/ipv4/ip_local_port_range
  [ "$low" -gt 11000 ] || fail "the ephemeral port range starts at $low, leaving Postgres no room above 10000"
  cat >"$work/pg-sql.ts" <<'TS'
const [dsn, query] = process.argv.slice(2);
const sql = new Bun.SQL(dsn as string);
const rows = await sql.unsafe(query as string);
console.log(JSON.stringify([...rows]));
await sql.close();
TS
  LD_LIBRARY_PATH="$pg_root/lib" "$pg_root/bin/initdb" -D "$work/pg-data" -U postgres --auth=trust -E UTF8 --locale=C \
    >>"$evidence/logs/postgres.log" 2>&1 || fail "initdb failed; see $evidence/logs/postgres.log"
  mkdir -p "$work/pg-sock"
  for attempt in 1 2 3 4 5; do
    port_pg=$((10000 + RANDOM % (low - 10000)))
    if LD_LIBRARY_PATH="$pg_root/lib" "$pg_root/bin/pg_ctl" -D "$work/pg-data" -l "$evidence/logs/postgres.log" -w -t 60 \
      -o "-p $port_pg -h 127.0.0.1 -k $work/pg-sock -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off" start >/dev/null; then
      pg_pid=$(head -1 "$work/pg-data/postmaster.pid")
      record_start "$pg_pid" || started_at[$pg_pid]=gone
      return 0
    fi
    note "Postgres did not start on port $port_pg (attempt $attempt); picking another"
  done
  fail "Postgres did not start; see $evidence/logs/postgres.log"
}

# provision_tmux sets tmux_bin: the host's tmux, else tmux unpacked from Debian with a wrapper that
# binds its libraries (docs/solutions/testing/a-worker-pod-ships-no-go-or-tmux-…): the tmux runtime
# starts its server with the pane allow-list, which passes PATH and drops LD_LIBRARY_PATH.
provision_tmux() {
  local entry deb sha root_dir=$cache/tmux-root
  mkdir -p "$work/bin"
  if command -v tmux >/dev/null 2>&1; then
    ln -sfn "$(command -v tmux)" "$work/bin/tmux"
  else
    if [ ! -x "$root_dir/usr/bin/tmux" ]; then
      rm -rf "$root_dir.part"
      for entry in "${tmux_debs[@]}"; do
        deb=${entry% *}
        sha=${entry#* }
        fetch_pinned "$debian_pool/$deb" "$sha" "$cache/$(basename "$deb")"
        dpkg-deb -x "$cache/$(basename "$deb")" "$root_dir.part"
      done
      mv "$root_dir.part" "$root_dir"
    fi
    printf '#!/bin/sh\nLD_LIBRARY_PATH=%s/usr/lib/x86_64-linux-gnu exec %s/usr/bin/tmux "$@"\n' "$root_dir" "$root_dir" >"$work/bin/tmux"
    chmod 0755 "$work/bin/tmux"
  fi
  tmux_bin=$work/bin/tmux
  note "tmux: $("$tmux_bin" -V) ($(readlink -f "$work/bin/tmux"))"
}

provision_nats() {
  nats_bin=$cache/gobin/nats-server
  if [ ! -x "$nats_bin" ] || [ "$("$nats_bin" --version 2>&1)" != "nats-server: $nats_version" ]; then
    (cd "$root/packages/envoy" && GOBIN="$cache/gobin" GOFLAGS=-mod=mod go install "github.com/nats-io/nats-server/v2@$nats_version") ||
      fail "go install github.com/nats-io/nats-server/v2@$nats_version failed"
  fi
  note "nats-server: $("$nats_bin" --version)"
}


resolve_omp() {
  local pin
  if [ -n "${LEGION_E2E_OMP_BIN:-}" ]; then
    omp_bin=$LEGION_E2E_OMP_BIN
  elif [ -x /opt/omp/bin/omp ]; then
    omp_bin=/opt/omp/bin/omp
  else
    pin=$(<"$root/.omp-pin")
    omp_bin=$(mise where "$pin")/bin/omp || fail "no Oh My Pi: set LEGION_E2E_OMP_BIN, or install the .omp-pin with mise"
  fi
  [ -x "$omp_bin" ] || fail "the Oh My Pi binary $omp_bin is not executable"
  note "Oh My Pi: $omp_bin ($("$omp_bin" --version 2>&1 | head -1)); .omp-pin names $(<"$root/.omp-pin")"
}

# real_tools writes $work/realbin, the daemon's PATH ahead of the system's: the first gh on PATH that
# is a compiled program (a Legion pane's first gh is the `legion gh` wrapper script, which the daemon
# refuses), and the host's jj, git and bun.
real_tools() {
  local dir gh=
  mkdir -p "$work/realbin"
  local IFS=:
  for dir in $PATH; do
    # shellcheck disable=SC2015 # the loop skips a dir when either test fails
    [ -x "$dir/gh" ] && [ ! -d "$dir/gh" ] || continue
    [ "$(head -c 2 "$dir/gh")" = '#!' ] && continue
    gh=$dir/gh
    break
  done
  unset IFS
  [ -n "$gh" ] || fail "no compiled gh on PATH (the daemon refuses a gh wrapper script)"
  ln -sfn "$gh" "$work/realbin/gh"
  for tool in jj git bun; do ln -sfn "$(command -v "$tool")" "$work/realbin/$tool"; done
  daemon_path="$work/bin:$work/realbin:/usr/local/bin:/usr/bin:/bin"
}

a17_observe_write_scope() {
  [ -n "${GH_CONFIG_DIR:-}" ] && [ -z "${GH_TOKEN:-}${GITHUB_TOKEN:-}" ] ||
    { echo "A17 observer: expected gh's own credential directory" >&2; return 125; }
  (set -C; a17_list_installation_repos "$1" >"$2/write-repositories.txt") ||
    { echo "A17 observer: cannot read the write credential's repository inventory" >&2; return 125; }
}

# Observe each armed A17 write with the real CLI's own credential directory, without
# reading or copying its token. The recorded arguments bind it to the daemon's call log.
install_a17_gh_observer() {
  {
    printf '%s\n' '#!/bin/bash' 'set -eu'
    declare -f a17_list_installation_repos a17_permission_refusal a17_observe_write_scope || return 1
    cat <<'SH'
root=${0%/*}
real=$root/realbin/gh
implementer=$root/a17-implementer
if [ -s "$implementer/marker" ] && [ ! -e "$implementer/argv.json" ]; then
  marker=$(<"$implementer/marker")
  for arg; do
    if [[ "$arg" == *"$marker"$'\n\n<!-- legion:'* ]]; then
      a17_observe_write_scope "$real" "$implementer"
      jq -cn --args '$ARGS.positional' -- "$@" >"$implementer/argv.json" || exit 125
      break
    fi
  done
fi
probe=$root/a17-armed
if [ -f "$probe/argv" ]; then
  mapfile -d '' -t expected <"$probe/argv"
  actual=("$@")
  same=1
  if [ "$#" = "${#expected[@]}" ]; then
    for i in "${!actual[@]}"; do
      [ "${actual[$i]}" = "${expected[$i]}" ] || same=0
    done
  else
    same=0
  fi
  if [ "$same" = 1 ]; then
    a17_observe_write_scope "$real" "$probe"
    if [ -f "$probe/read-argv" ]; then
      mapfile -d '' -t read_args <"$probe/read-argv"
      [ "${#read_args[@]}" = 6 ] || exit 125
      code=0
      # Capture only gh's stderr; the direct observer need not parse GitHub's JSON stdout.
      response=$("$real" "${read_args[@]}" 2>&1 >/dev/null) || code=$?
      if a17_permission_refusal "$response" "$code"; then
        printf '%s\n' "$response" >"$probe/scoped-read-result.txt"
      elif [ "$code" = 0 ]; then
        printf 'accessible\n' >"$probe/scoped-read-result.txt"
      else
        echo "A17 observer: the named-file GET did not return a GitHub permission verdict" >&2
        exit 125
      fi
    fi
  fi
fi
exec "$real" "$@"
SH
  } >"$work/a17-gh-observer" && chmod 0700 "$work/a17-gh-observer"
}

# install_leak_check writes the run's stand-in shared public leak check, $work/bin's
# public-leak-check.sh — the name the guard looks for on PATH, and $work/bin is the first entry
# past the daemon's launcher directory, which holds only the daemon's gh, git and jj wrappers, of
# the PATH every daemon of this run boots with (real_tools, daemon_environment). The real check is a
# private script no clone of this repository holds (a pod installs it from a private repository),
# and the guard refuses a write it can run no check for, so without this file every gh call of the
# answer loop would be refused before gh started and every other gh leg of this run — A15's two
# answers, A17's comment, A18's restart and resume, A19's review — would fail with it. It is
# written once, before the first daemon boots.
#
# The shape is the one packages/daemon/internal/leakguard/leakguardtest/leakguardtest.go states
# for the gh guard, and scripts/e2e/leak-guard-image-probe.sh writes stand-ins of its own the same
# way: it reads its standard input, because a check that did not would leave the guard writing
# into a pipe nobody drains; it exits 3 with a report line of its own for a call whose arguments
# hold the run's refusal marker, which is the whole account of the refusal anyone gets; and it
# exits 0 for every other call, so every verdict of this run but A17's leak-guard leg is the
# daemon's own. The arguments are what it reads: the loop hands gh no standard input
# (ghtool's Answer.runGH), so the text of a call it makes stands in the call's own arguments, and
# the exit-4 handshake that would buffer that input is never asked for.
install_leak_check() {
  local check=$work/bin/public-leak-check.sh
  mkdir -p "$work/bin"
  cat >"$check" <<SH
#!/bin/sh
# The stand-in shared public leak check of one run of scripts/e2e/answer-loop.sh, written by it.
cat >/dev/null 2>&1
case " \$* " in
  *$leak_marker*)
    echo 'LEAK CHECK: refusing: $leak_reason'
    exit 3
    ;;
esac
exit 0
SH
  chmod 0700 "$check"
  note "stand-in shared public leak check: $check (exit 3 for a call naming $leak_marker, exit 0 for every other)"
}

# ---- builds ----------------------------------------------------------------------------------------

build_branch() {
  mkdir -p "$work/branch"
  local stock=$work/branch/legion overlay=$work/answer-broker-overlay
  local source=$root/packages/daemon/internal/config/answers.go
  GOFLAGS= go -C "$root/packages/daemon" build -o "$stock" ./cmd/legion
  branch_daemon=$stock
  (cd "$root/packages/envoy" && go build -o "$work/branch/envoy-listener" ./cmd/listener && go build -o "$work/branch/envoy-dispatch" ./cmd/dispatch &&
    go build -o "$work/branch/fixturebuckets" ./internal/testnats/cmd/fixturebuckets)
  local -a binaries=("$stock" "$work/branch/envoy-listener" "$work/branch/envoy-dispatch")
  if [ "$mode" = workflow ]; then
    go -C "$root/packages/envoy" build -o "$work/branch/envoy-broker" ./cmd/cipherd
    mkdir -p "$overlay"
    answer_broker_overlay "$source" "$overlay" || fail 'could not make the controlled tmux broker overlay'
    local delta_status=0
    diff -u --label stock/config/answers.go --label controlled-fixture/config/answers.go \
      "$source" "$overlay/answers-fixture.go" >"$evidence/answer-broker-overlay.diff" || delta_status=$?
    [ "$delta_status" = 1 ] || fail "expected a stock/fixture source diff, got diff exit $delta_status"
    branch_daemon=$work/branch/legion-answer-fixture
    GOFLAGS= go -C "$root/packages/daemon" build -overlay "$overlay/overlay.json" -o "$branch_daemon" ./cmd/legion
    binaries+=("$branch_daemon")
    binaries+=("$work/branch/envoy-broker")
  fi
  built=$(bash "$root/scripts/e2e/lib/built-from.sh" "$root" "${binaries[@]}") ||
    fail "lib/built-from.sh could not say what the run built"
  printf '%s\n' "$built" >"$evidence/answer-loop-binaries.txt"
  while IFS= read -r line; do note "branch $line"; done <<<"$built"
}

# Chromium drives A3's conversation page and A21's role picker in workflow mode.
browser_leg() { [ "$mode" = workflow ] && { wanted A3 || wanted A21; }; }

# provision_browser: Chromium for the browser proof rows, Playwright's own, installed
# once under PLAYWRIGHT_BROWSERS_PATH — the caller's when it names one, else the run's cache, never
# the home directory of a pod whose disk a browser fills. It sets web_browser to the executable
# Playwright resolves, which the helper then launches with no executablePath of its own.
provision_browser() {
  export PLAYWRIGHT_BROWSERS_PATH=${PLAYWRIGHT_BROWSERS_PATH:-$cache/ms-playwright}
  web_browser=$(playwright_chromium) || web_browser=
  if [ -z "$web_browser" ] || [ ! -x "$web_browser" ]; then
    (cd "$root/packages/dispatch" && bunx playwright install chromium >"$evidence/logs/playwright-install.log" 2>&1) ||
      fail "playwright install chromium failed; see $evidence/logs/playwright-install.log"
    web_browser=$(playwright_chromium) ||
      fail "Playwright resolves no Chromium under PLAYWRIGHT_BROWSERS_PATH=$PLAYWRIGHT_BROWSERS_PATH after installing it"
  fi
  [ -x "$web_browser" ] || fail "Playwright's Chromium $web_browser is not executable"
  note "Chromium for A3's conversation-page leg: $web_browser (PLAYWRIGHT_BROWSERS_PATH=$PLAYWRIGHT_BROWSERS_PATH)"
}

# playwright_chromium prints the Chromium Playwright would launch, from the packages/dispatch
# install the page helper resolves it from; it fails when none is installed.
playwright_chromium() {
  (cd "$root/packages/dispatch" && bun -e 'console.log(require("@playwright/test").chromium.executablePath())' 2>/dev/null)
}

# build_web builds Dispatch's SPA from the checkout into packages/dispatch/web/dist and sets
# web_dist, which start_dispatch then serves to the browser proof rows.
build_web() {
  (cd "$root/packages/dispatch" && bun run build:web >"$evidence/logs/build-web.log" 2>&1) ||
    fail "Dispatch's web app did not build; see $evidence/logs/build-web.log"
  web_dist=$root/packages/dispatch/web/dist
  [ -r "$web_dist/index.html" ] ||
    fail "$web_dist holds no index.html after bun run build:web"
  note "Dispatch's SPA: $web_dist (built from this checkout)"
}

# build_base builds the base commit's three binaries from a `git archive` of it (the checkout is
# read, never changed) and installs its workspace, whose plugins the base daemon loads. The base
# commit is the merge base of LEGION_E2E_BASE_REV and this checkout (merge_base_commit), never the
# revision itself when it is ahead of the branch: a change the base revision carries and the branch
# does not would otherwise read as the branch's own.
build_base() {
  local resolved rev_commit head_commit
  resolved=$(merge_base_commit "$root" "$base_rev") ||
    fail "the base revision $base_rev, or this checkout's head, does not resolve to one commit sharing history with the other"
  read -r base_commit rev_commit head_commit <<<"$resolved"
  if [ "$base_commit" = "$rev_commit" ]; then
    note "A13's base is $base_commit, the base revision $base_rev itself: it is an ancestor of this checkout's head $head_commit"
  else
    note "A13's base is $base_commit, the merge base of the base revision $base_rev ($rev_commit) and this checkout's head $head_commit: the revision is ahead of the branch, and what it carries beyond the merge base is none of the branch's change"
  fi
  # The base commit's tree, its three binaries and its installed workspace are kept in the cache by
  # commit. The completion marker is written after the install, so an old partial cache is rebuilt.
  local base_dir=$cache/base-$base_commit part=$cache/base-$base_commit.part
  base_src=$base_dir/src
  if [ ! -f "$base_dir/.complete" ] || [ ! -x "$base_dir/bin/envoy-dispatch" ]; then
    rm -rf "$base_dir" "$part"
    mkdir -p "$part/src" "$part/bin"
    git -C "$root" archive "$base_commit" | tar -x -C "$part/src"
    (cd "$part/src/packages/daemon" && GOFLAGS=-buildvcs=false go build -o "$part/bin/legion" ./cmd/legion)
    (cd "$part/src/packages/envoy" && GOFLAGS=-buildvcs=false go build -o "$part/bin/envoy-listener" ./cmd/listener &&
      GOFLAGS=-buildvcs=false go build -o "$part/bin/envoy-dispatch" ./cmd/dispatch)
    (cd "$part/src" && bun install --frozen-lockfile >/dev/null)
    touch "$part/.complete"
    mv -T "$part" "$base_dir"
  fi
  ln -sfn "$base_dir/bin" "$work/base"
  local b
  for b in legion envoy-listener envoy-dispatch; do
    note "base $b: sha256 $(sha256sum "$work/base/$b" | cut -d' ' -f1), built from git archive $base_commit ($base_rev)"
  done
}

# install_plugins SOURCE HOME PROFILE DEST installs SOURCE's pi-envoy and pi-legion into the profile,
# each packed by SOURCE's own lib/pack-plugin.sh as the release packs it, then `omp plugin install`
# with the run's Oh My Pi, as lib/install-plugin-profile.sh does with the mise-pinned one (a pod has
# no mise).
install_plugins() {
  local source=$1 home=$2 profile=$3 dest=$4 package tarball listing name version
  for package in pi-envoy pi-legion; do
    tarball=$(bash "$source/scripts/e2e/lib/pack-plugin.sh" "$package" "$dest/$package-pack")
    mkdir -p "$dest/$package"
    tar xzf "$tarball" -C "$dest/$package" --strip-components=1
    (cd "$dest/$package" && env HOME="$home" OMP_PROFILE="$profile" "$omp_bin" plugin install "$dest/$package" >&2)
    name=$(jq -r .name "$dest/$package/package.json")
    version=$(jq -r .version "$dest/$package/package.json")
    listing=$(cd "$dest/$package" && env HOME="$home" OMP_PROFILE="$profile" "$omp_bin" plugin list --json)
    jq -e --arg name "$name" --arg v "$version" '[.npm[]? | select(.name == $name and .version == $v and .enabled == true)] | length == 1' \
      <<<"$listing" >/dev/null || fail "profile $profile under $home does not list $name@$version enabled"
    note "$name@$version enabled in profile $profile ($dest/$package)"
  done
}

# install_model_route HOME PROFILE LABEL installs the run's model route into the profile — the key
# file route (lib/install-key-file-model-route.sh) or the gateway's (lib/install-model-gateway.sh),
# whichever LEGION_E2E_MODEL_ROUTE named — then points it at the recording proxy under LABEL and at
# the questions file's model, so every agent turn is recorded and reaches the route's own endpoint
# through the proxy. The key command it installed is kept as the profile's (profile_key_command).
install_model_route() {
  local home=$1 profile=$2 label=$3 agent_dir default_model proxy_url key_command
  local -a keying=()
  default_model=$(jq -r .model "$questions_file")
  proxy_url=http://127.0.0.1:$port_proxy/tag/$label
  if [ "$model_route" = gateway ]; then
    # hawk-token mints and keeps one key; the run's own token helper is run again for every call,
    # since the token it prints expires long before the run ends.
    if [ -n "$gateway_token_helper" ]; then
      keying=(--token-command "$gateway_token_helper")
    else
      keying=(--cache-dir "$work/key-$label-cache")
    fi
    key_command=$(bash "$root/scripts/e2e/lib/install-model-gateway.sh" --profile "$profile" --home "$home" \
      --dest "$evidence/model-route-$label" "${keying[@]}") ||
      fail "the agents' model route through the model gateway could not be installed (the reason is above)"
    # The answer engine and agents use the same gateway key command.
    [ -n "$model_key_command" ] || model_key_command=$key_command
  else
    key_command=$(bash "$root/scripts/e2e/lib/install-key-file-model-route.sh" --profile "$profile" --home "$home" \
      --dest "$evidence/model-route-$label" --key-dir "$work/key-$label" --key-file "$model_key_file" \
      --base-url "$model_upstream") ||
      fail "the agents' model route could not be installed (the reason is above)"
  fi
  profile_key_command[$profile]=$key_command
  agent_dir=$home/.omp/profiles/$profile/agent
  sed -i "s#baseUrl: $model_upstream#baseUrl: $proxy_url#" "$agent_dir/models.yml"
  sed -i -E "s#^([[:space:]]*(default|smol|slow|vision|plan|commit): )anthropic/[^[:space:]]+#\1anthropic/$default_model#; s#^  - anthropic/[^*[:space:]]+#  - anthropic/$default_model#" "$agent_dir/config.yml"
  grep -q "tag/$label" "$agent_dir/models.yml" || fail "the profile's models.yml does not name the proxy"
  note "profile $profile: anthropic/$default_model through the recording proxy as $label, upstream $model_upstream"
}

# gpt_preflight asks the run's model route, once and before any agent is made, whether it serves
# the questions file's GPT model: one POST /v1/responses for it, a one-line input with store false,
# through the recording proxy under a label of its own, gpt-preflight, so the evidence holds the
# call and its answer (model-calls.jsonl). It is keyed as the daemon's loop keys an OpenAI call,
# `Authorization: Bearer <key>`, with the key the route
# keys every other call with: the key-file route's copy, else the gateway route's key command, run
# once as the daemon runs it. The key reaches curl in a 0600 header file removed as soon as the
# calls end, and is taken out of the refusal wherever the answer echoes it (preflight_refusal).
# An answer that says nothing of the model — no answer at all, the proxy's own 502, 408, 429 or
# another 5xx — is asked again, ten seconds later, up to three times. It sets gpt_refusal to
# nothing when the call answered 200 with a response whose status is `completed`; to the route's
# refusal of the model for any other answer; and to the route not answering the preflight where
# its last answer is still one of those. A10 records FAIL if the route refuses the model.
gpt_preflight() {
  local header=$work/gpt-preflight-header body=$work/gpt-preflight.json key code status=0 refusal attempt transient
  if [ -n "$model_key_file" ]; then
    key=$(<"$model_key_file")
  else
    key=$("$model_key_command" 2>/dev/null) || status=$?
  fi
  key=${key//[$' \t\r\n']/}
  if [ "$status" != 0 ] || [ -z "$key" ]; then
    gpt_refusal="the $model_route route's key command $model_key_command printed no key (exit $status), so nothing asked the route for $gpt_model_id"
  else
    (umask 077 && printf 'Authorization: Bearer %s\n' "$key" >"$header")
    for attempt in 1 2 3 4; do
      rm -f "$body"
      code=$(curl -sS --max-time 300 -o "$body" -w '%{http_code}' -H "@$header" -H 'content-type: application/json' \
        --data "$(jq -cn --arg model "$gpt_model_id" '{model: $model, input: "Reply with the one word: ready.", store: false}')" \
        "http://127.0.0.1:$port_proxy/tag/gpt-preflight/v1/responses") || code="unreachable (curl exited $?)"
      case "$code" in
        408 | 429 | 5[0-9][0-9]) transient=1 ;;
        [0-9][0-9][0-9]) transient= ;;
        *) transient=1 ;;
      esac
      # shellcheck disable=SC2015 # the loop stops asking when either test fails
      [ -n "$transient" ] && [ "$attempt" != 4 ] || break
      note "GPT-6.1: the preflight's call $attempt answered $code, which says nothing of the model; asking again in 10 s"
      sleep 10
    done
    rm -f "$header"
    refusal=$(preflight_refusal "$code" "$body" "$key")
    gpt_refusal=
    if [ -n "$refusal" ] && [ -n "$transient" ]; then
      gpt_refusal="the $model_route route ($model_upstream) did not answer the preflight ($attempt calls of POST /v1/responses for $gpt_model_id through the recording proxy, gpt-preflight, ten seconds apart; the last $refusal)"
    elif [ -n "$refusal" ]; then
      gpt_refusal="the $model_route route ($model_upstream) does not serve $gpt_model_id: POST /v1/responses through the recording proxy (gpt-preflight) $refusal"
    fi
  fi
  unset key
  if [ -z "$gpt_refusal" ]; then
    note "GPT-6.1: the $model_route route serves $gpt_model_id: POST /v1/responses through the recording proxy (gpt-preflight) answered 200 at call $attempt, response $(jq -r '.id' "$body") completed on $(jq -r '.model' "$body"); A10's GPT-6.1 clause runs"
  else
    note "GPT-6.1: $gpt_refusal; its A10 leg fails"
  fi
}

# gpt_route_setting HOME PROFILE KEY [OVERLAY] prints, as JSON, what the run's Oh My Pi resolves
# the setting KEY to under PROFILE, and with OVERLAY laid over it as a pane's PI_CONFIG_FILES lays
# it: `omp config get`, run as install_plugins runs omp, with none of the operator's own session's
# variables (omp_session_unsets).
gpt_route_setting() {
  (cd "$work" && env "${omp_session_unsets[@]}" "HOME=$1" "OMP_PROFILE=$2" ${4:+"PI_CONFIG_FILES=$4"} \
    "$omp_bin" config get "$3" --json) | jq -c '.value'
}

# install_gpt_route HOME PROFILE LABEL adds GPT-6.1 to the profile install_model_route routed, for
# the run's one GPT-6.1 agent and for no other pane. Its models.yml gains the openai provider on
# OpenAI's Responses API at the recording proxy under LABEL, plus the /v1 that Oh My Pi's
# openai-responses client appends `responses` to, keyed by the very key command the profile's
# anthropic provider names (profile_key_command). Its config.yml adds openai to disabledProviders:
# a pane's subagents and retries choose from every enabled provider (the installers' own
# config.yml comments), and no pane but the merger may fall back to GPT-6.1. The overlay
# role_config_files gives the merger alone (write_legion_config) makes GPT-6.1 the model a
# merger's pane starts on (every pane starts `--model @default`, internal/runtime/tmux/prompt.go)
# at the questions file's thinking level, which Oh My Pi writes into the session as its
# thinking_level_change: the level the loop answers that conversation at. Oh My Pi takes a list
# of an overlay whole, so the overlay names the profile's disabledProviders as they were before
# openai joined them. What Oh My Pi then resolves is read back, and a profile or overlay that does
# not resolve as written fails the run.
install_gpt_route() {
  local home=$1 profile=$2 label=$3 agent_dir=$1/.omp/profiles/$2/agent disabled resolved
  # shellcheck disable=SC2015 # the run fails when the read or its jq test fails
  disabled=$(gpt_route_setting "$home" "$profile" disabledProviders) &&
    jq -e 'type == "array" and all(.[]; type == "string") and (index("openai") | not)' <<<"$disabled" >/dev/null ||
    fail "the profile $profile's disabledProviders read as ${disabled:-nothing}, not a list without openai"
  cat >>"$agent_dir/models.yml" <<EOF
  openai:
    baseUrl: http://127.0.0.1:$port_proxy/tag/$label/v1
    api: openai-responses
    auth: apiKey
    apiKey: "!exec ${profile_key_command[$profile]}"
    models:
      - id: $gpt_model_id
        name: GPT-6.1
        reasoning: true
EOF
  sed -i '/^disabledProviders:$/a\  - openai' "$agent_dir/config.yml"
  {
    cat <<EOF
# Written by scripts/e2e/answer-loop.sh: role_config_files.merger, the Oh My Pi overlay of the run's
# one GPT-6.1 agent and of no other pane. A pane starts \`--model @default\`, so the default role is
# the model it runs on, and defaultThinkingLevel the level it runs at, which Oh My Pi records in
# the session as its thinking_level_change. Oh My Pi merges modelRoles into the profile's key by
# key, so the other roles stay the profile's, and takes a list whole: enabledModels names both
# providers, the profile's anthropic and this agent's openai, and disabledProviders is the
# profile's own list without the openai that keeps every other pane off GPT-6.1.
enabledModels:
  - anthropic/*
  - openai/*
modelRoles:
  default: $gpt_model
defaultThinkingLevel: $gpt_level
EOF
    jq -r 'if length == 0 then "disabledProviders: []" else "disabledProviders:", (.[] | "  - \(.)") end' <<<"$disabled"
  } >"$gpt_overlay"
  resolved=$(gpt_route_setting "$home" "$profile" disabledProviders) || resolved=null
  jq -e --argjson before "$disabled" 'type == "array" and sort == ($before + ["openai"] | sort)' <<<"$resolved" >/dev/null ||
    fail "the profile $profile resolves disabledProviders to $resolved, not $disabled with openai"
  resolved=$(jq -cn --argjson disabled "$(gpt_route_setting "$home" "$profile" disabledProviders "$gpt_overlay")" \
    --argjson roles "$(gpt_route_setting "$home" "$profile" modelRoles "$gpt_overlay")" \
    --argjson level "$(gpt_route_setting "$home" "$profile" defaultThinkingLevel "$gpt_overlay")" \
    '{disabled: $disabled, default: $roles.default, level: $level}') || resolved=null
  jq -e --argjson before "$disabled" --arg model "$gpt_model" --arg level "$gpt_level" \
    '.disabled == $before and .default == $model and .level == $level' <<<"$resolved" >/dev/null ||
    fail "under the merger's overlay $gpt_overlay the profile $profile resolves $resolved, not disabledProviders $disabled, default $gpt_model and thinking level $gpt_level"
  note "profile $profile: $gpt_model through the recording proxy as $label, openai among its disabledProviders; the merger's overlay $gpt_overlay resolves $resolved"
}

# ---- services --------------------------------------------------------------------------------------
# service_settings is what every service gets and nothing beyond it, the environment the `env -i`
# of service_env gives; the listener and Dispatch take it as start_kept --setting pairs, which keep
# their tokens out of every process's arguments (lib/rig.sh, start_held).
service_settings=("PATH=$PATH" "LANG=C.UTF-8" "TZ=UTC" "LEGION_E2E_RUN=$work")
service_env=(env -i "${service_settings[@]}")

# log_holds OFFSET LOG TEXT succeeds once LOG holds TEXT past its first OFFSET bytes: the line of a
# start this run made, not of an earlier one. It runs in this shell, not in an `sh -c` of text, so
# lib/start-settings.test.ts reads what it runs.
log_holds() { grep -q "$3" <(tail -c +$(($1 + 1)) "$2"); }

# start_nats starts nats-server on a port the kernel chooses (`-p -1`), read back from the line this
# start logged (lib/rig.sh's report_port): nats-server takes no inherited socket, so no keeper holds
# its port. Each start serves a port of its own, A13's restarts included, and everything that dials
# NATS after a restart (the listener, Dispatch and each daemon's legion.yaml) is started or written
# after it. A13 restarts the inbox only for the branch stack, whose control rows read it (run_a13).
start_nats() {
  local offset
  mkdir -p "$work/nats-store"
  offset=$(log_size nats)
  start_process nats "${service_env[@]}" "$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store"
  await_start nats "$nats_pid" 60 "nats-server to be ready" log_holds "$offset" "$evidence/logs/nats.log" 'Server is ready'
  port_nats=$(report_port <(tail -c +$((offset + 1)) "$evidence/logs/nats.log") 'Listening for client connections on [^ ]*:') ||
    fail "nats-server logged no client port; see $evidence/logs/nats.log"
}

# Ask the same API and wire model ID that the pane and daemon will use.
chat_preflight() {
  local id=$1 key header=$work/chat-preflight-header body=$work/chat-preflight.json code attempt result
  [ "$model_route" = gateway ] || { printf '%s requires the gateway route\n' "$id"; return; }
  key=$("$model_key_command") || { printf 'the gateway key command failed for %s\n' "$id"; return; }
  [ -n "$key" ] || { printf 'the gateway key command printed no key for %s\n' "$id"; return; }
  (umask 077 && printf 'Authorization: Bearer %s\n' "$key" >"$header")
  for attempt in 1 2 3; do
    rm -f "$body"
    code=$(curl -sS --max-time 180 -o "$body" -w '%{http_code}' -H "@$header" -H 'content-type: application/json' \
      --data "$(jq -cn --arg id "$id" '{model:$id,messages:[{role:"user",content:"Reply with one word: ready."}]}')" \
      "http://127.0.0.1:$port_proxy/tag/chat-preflight/v1/chat/completions") || code=unreachable
    case "$code" in
      unreachable|408|429|5[0-9][0-9]) [ "$attempt" = 3 ] || sleep 10 ;;
      *) break ;;
    esac
  done
  rm -f "$header"
  if [ "$code" = 200 ] && jq -e '.choices[0].message.content | strings | length > 0' "$body" >/dev/null; then
    return 0
  fi
  if [ "$code" = 200 ]; then
    result='answered 200: no completed chat reply'
  else
    result=$(preflight_refusal "$code" "$body" "$key")
  fi
  printf '%s: POST /v1/chat/completions %s\n' "$id" "$result"
}

install_chat_routes() {
  local name id file disabled agent_dir=$branch_home/.omp/profiles/$branch_profile/agent
  local -a served=()
  for name in kimi gemini; do
    id=${chat_model[$name]#model-gateway/}
    chat_refusal[$name]=$(chat_preflight "$id")
    if [ -z "${chat_refusal[$name]}" ]; then served+=("$name"); fi
  done
  [ "${#served[@]}" -gt 0 ] || return 0
  disabled=$(gpt_route_setting "$branch_home" "$branch_profile" disabledProviders)
  cat >>"$agent_dir/models.yml" <<EOF
  model-gateway:
    api: openai-completions
    baseUrl: http://127.0.0.1:$port_proxy/tag/agents-chat/v1
    auth: apiKey
    apiKey: "!exec ${profile_key_command[$branch_profile]}"
    models:
EOF
  for name in "${served[@]}"; do
    printf '      - id: %s\n' "${chat_model[$name]#model-gateway/}" >>"$agent_dir/models.yml"
    case "$name" in kimi) file=$kimi_overlay ;; gemini) file=$gemini_overlay ;; esac
    {
      printf 'enabledModels: ["anthropic/*", "%s"]\nmodelRoles:\n  default: %s\ndefaultThinkingLevel: off\n' "${chat_model[$name]}" "${chat_model[$name]}"
      printf 'disabledProviders: %s\n' "$disabled"
    } >"$file"
  done
  # Ordinary panes cannot fall back to this provider. The two overlays unlock it explicitly.
  sed -i '/^disabledProviders:$/a\  - model-gateway' "$agent_dir/config.yml"
}

start_proxy() {
  local offset
  local -a bearer=()
  # Oh My Pi and the daemon's web search key an Anthropic call with x-api-key.
  # A gateway keyed by LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND reads the token from
  # `Authorization: Bearer` instead, and this hop, the one every call of the run already goes
  # through, is where that translation lives (lib/recording-proxy.ts).
  [ -z "$gateway_token_helper" ] || bearer=(--api-key-as-bearer)
  mkdir -p "$work/proxy-hold" "$work/proxy-stand-in"
  offset=$(log_size proxy)
  # lib/recording-proxy.ts takes a port number and no inherited socket, so it binds port 0 itself
  # and logs the port it got. The run starts it once, before anything names its port.
  start_process proxy "${service_env[@]}" "HOME=$work" bun "$root/scripts/e2e/lib/recording-proxy.ts" --port 0 \
    --upstream "$model_upstream" --record "$evidence/model-calls.jsonl" \
    --hold-dir "$work/proxy-hold" --stand-in-dir "$work/proxy-stand-in" "${bearer[@]}"
  await_start proxy "$proxy_pid" 30 "the recording proxy" \
    log_holds "$offset" "$evidence/logs/proxy.log" 'recording-proxy listening'
  port_proxy=$(report_port <(tail -c +$((offset + 1)) "$evidence/logs/proxy.log") 'recording-proxy listening on [^ ]*:') ||
    fail "the recording proxy logged no port; see $evidence/logs/proxy.log"
}

# start_inbox subscribes the run's inbox to each stand-in's relay subject,
# `notifications.envoy.deliver.<session>`, where the listener relays each session's own consumer:
# no session receives from a plain NATS subscription ("Session consumers" in
# packages/envoy/AGENTS.md). The asker's consumer carries the answers to its questions, and each
# controller's carries notices for its pass (register_asker). The inbox answers each frame `done`
# after recording it, and answers the listener's connection probe `done` too (lib/envoy-inbox.ts).
# It subscribes before the first registration so a new consumer's relay finds it there.
# The inbox also watches the first holder's session (holder_session), which A21's last leg registers
# to claim a role that nobody holds.
start_inbox() {
  local offset session watch
  local -a watches=()
  # Each watch is built by printf -v, not written as "$session=…": lib/start-settings.test.ts reads
  # a word whose name part is a variable and that holds `=` as a setting.
  for session in "$asker_session" "${controller_sessions[@]}" "$holder_session"; do
    printf -v watch '%s=notifications.envoy.deliver.%s' "$session" "$session"
    watches+=(--watch "$watch")
  done
  offset=$(log_size inbox)
  start_process inbox "${service_env[@]}" "HOME=$work" bun "$root/scripts/e2e/lib/envoy-inbox.ts" \
    --nats "nats://127.0.0.1:$port_nats" --record "$evidence/inbox.jsonl" "${watches[@]}"
  await_start inbox "$inbox_pid" 30 "the Envoy inbox" \
    log_holds "$offset" "$evidence/logs/inbox.log" 'envoy-inbox listening'
}

# start_listener BINARY_DIR and start_dispatch BINARY_DIR DATABASE start the listener and Dispatch
# on a socket handed over as ENVOY_LISTEN_FD or DISPATCH_LISTEN_FD. A13 restarts both services
# with the base commit's binaries. The keeper retains the port between restarts.
# The asker's heartbeat, a subshell forked at bring-up, keeps calling the listener's
# port it was forked with. Between two servers a kept port listens and nothing answers, so each
# poll of it carries a timeout (curl --max-time). Second, every variable is named (--setting pairs,
# which give the service exactly them), so a pod's own ENVOY_*, DISPATCH_* and LEGION_* never reach
# them, and held-port.py adds the descriptor variable, =3, the descriptor it hands the socket over
# as, and the port in each --env value.
# The listener also serves GitHub's webhook route, `/webhook/github`, as a deployment's does, since
# a running daemon hears a review only as its webhook (A19, deliver_review): ENVOY_WEBHOOKS=github,
# the route's secret the run's own random value ($work/github-webhook-secret, 0600, printed
# nowhere), and ENVOY_REVIEWER_APP_ID, without which the route refuses to start. That id only tells
# the reviewer's verdict check runs from another App's, and this proof delivers no check run, so a
# run that read no review App names lib/github-apps.sh's default. The mention trigger is the
# listener's own default, and the CI store the route records checks in is the listener's own
# bucket on the run's NATS. The base commit's listener (A13) is started the same way.
# start_listener's words after BINARY_DIR, each NAME=VALUE, are more of the listener's environment:
# A13 gives both of its listeners one role claim reaper period and one live window (run_a13), and
# the bring-up's start gives none, so the pass's listener keeps the deployment's defaults. Each
# start records the log's size before it and the second its listener first answered
# (listener_log_from, listener_opened), which await_reaper_pass reads. The listener's registry is
# open by that second: /v1 answers 503 until it is, and the start waits for a 2xx.
start_listener() {
  local bin=$1
  shift
  [ -n "$listener_keeper_pid" ] || keep_port listener_keeper port_listener
  listener_log_from=$(log_size listener)
  setting_flags "${service_settings[@]}" "HOME=$work/listener-home" \
    "ENVOY_API_TOKEN=$(cat "$work/envoy-token")" ENVOY_LISTEN_HOST=127.0.0.1 \
    "ENVOY_MACHINE_ID=legion-e2eal-$$" ENVOY_WEBHOOKS=github "ENVOY_GITHUB_WEBHOOK_SECRET=$(cat "$work/github-webhook-secret")" \
    "ENVOY_REVIEWER_APP_ID=${review_app_id:-$default_review_app_id}" "${dispatch_identity_listener_env[@]}" \
    "NATS_URLS=nats://127.0.0.1:$port_nats" "$@"
  start_kept listener listener_keeper ENVOY_LISTEN_FD "${setting_flags[@]}" --env 'PORT={port}' -- "$bin/envoy-listener"
  await_start listener "$listener_pid" 60 "the Envoy listener to answer /v1/sessions" \
    curl -fsS --max-time 5 -H "@$work/envoy-auth-header" "http://127.0.0.1:$port_listener/v1/sessions"
  listener_opened=$(date +%s)
}

# await_reaper_pass LIVE PERIOD waits until the listener start_listener last started has been open
# longer than LIVE seconds, its ENVOY_SESSION_LIVE_WINDOW, and has then logged a pass of its role
# claim reaper (`role claim reaper cycle`), which runs every PERIOD seconds, its
# ENVOY_ROLE_CLAIM_REAP_INTERVAL. A claim the listener restored at its start is kept until it has
# been open for that window, its restart grace, and a gone holder's claim is released only on a
# pass (ReapRoleClaims and releaseReadExpiredRoleClaim, packages/envoy/internal/store). It reads
# only this start's lines and judges each by the second the listener logged it in, in UTC
# (service_env's TZ=UTC): a line counts from the second after listener_opened + LIVE, which is past
# the window's end, since listener_opened is no earlier than the second the registry opened in. No
# line logged before that end can count, so it sleeps through the rest of the grace, then waits up
# to three periods; when the grace has ended already it does not sleep, and returns at once when
# such a pass is logged already. A wait that gives up is noted (soft_wait), and the caller goes on.
await_reaper_pass() {
  local live=$1 period=$2 grace left
  grace=$(date -u -d "@$((listener_opened + live))" +%FT%T)
  left=$((listener_opened + live - $(date +%s)))
  if ((left > 0)); then
    note "waiting ${left}s for the listener's restart grace to end at ${grace}Z"
    sleep "$left"
  fi
  soft_wait "$((3 * period))" "the listener's role claim reaper to pass after its restart grace ended at ${grace}Z" \
    reaper_passed_after "$grace" || true
}
# reaper_passed_after GRACE succeeds once the listener start_listener last started has logged a
# pass of its role claim reaper in a second after GRACE (UTC, %FT%T), in this shell rather than an
# `sh -c` of text, as log_holds runs.
reaper_passed_after() {
  grep -F '"msg":"role claim reaper cycle"' <(tail -c +$((listener_log_from + 1)) "$evidence/logs/listener.log") |
    jq -se --arg grace "$1" 'any(.[]; .time[:19] > $grace)'
}

start_dispatch() {
  local bin=$1 database=$2
  local -a web=()
  # The SPA only a run with A3's conversation-page leg builds; without it Dispatch serves the API
  # alone, which every other criterion reads.
  [ -z "$web_dist" ] || web=("DISPATCH_WEB_DIST=$web_dist")
  mkdir -p "$work/dispatch-home"
  chmod 0700 "$work/dispatch-home"
  [ -n "$dispatch_keeper_pid" ] || keep_port dispatch_keeper port_dispatch
  setting_flags "${service_settings[@]}" "HOME=$work/dispatch-home" \
    "XDG_CONFIG_HOME=$work/dispatch-home/.config" "DATABASE_URL=postgres://postgres@127.0.0.1:$port_pg/$database?sslmode=disable" \
    "DISPATCH_AGENT_TOKEN=$(cat "$work/dispatch-token")" "ENVOY_TOKEN=$(cat "$work/envoy-token")" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_LISTEN_HOST=127.0.0.1 "${web[@]}" \
    "NATS_URLS=nats://127.0.0.1:$port_nats" "ENVOY_URL=http://127.0.0.1:$port_listener" \
    "${dispatch_identity_dispatch_env[@]}" "${answer_broker_dispatch_env[@]}"
  start_kept dispatch dispatch_keeper DISPATCH_LISTEN_FD "${setting_flags[@]}" \
    --env 'DISPATCH_PORT={port}' --env 'DISPATCH_SERVER_URL=http://127.0.0.1:{port}' -- "$bin/envoy-dispatch"
  dispatch_base="http://127.0.0.1:$port_dispatch"
  await_start dispatch "$dispatch_pid" 120 "the scratch Dispatch server" \
    curl -fsS --max-time 5 "$dispatch_base/api/v1"
}

stop_service() {
  local pid
  # Each service's pid variable by its own name: lib/start-settings.test.ts cannot follow a pid read
  # through an indirect expansion into lib/process-tree.sh.
  case "$1" in
    nats) pid=$nats_pid nats_pid= ;;
    inbox) pid=$inbox_pid inbox_pid= ;;
    dispatch) pid=$dispatch_pid dispatch_pid= ;;
    listener) pid=$listener_pid listener_pid= ;;
    *) fail "stop_service: no service $1" ;;
  esac
  stop_pid "$pid"
  note "stopped $1"
}

# ---- the daemon ------------------------------------------------------------------------------------
# write_legion_config FILE ANSWERS [BOUNDS] [WEB_SEARCH] writes the daemon's legion.yaml for the
# current store. The role overlays choose models for the A10 panes. The answers block points
# Oh My Pi at the branch agents' models.yml, with the daemon's own proxy URL and credential
# for each installed provider.
# answers.web_search (the loop's web_search tool on web_search_model, at web_search_fee a search;
# WEB_SEARCH=no leaves it out, A23's absence leg), and BOUNDS (a YAML flow mapping) over the
# defaults. Every search the tool runs is posted to answers.providers.anthropic, so it reaches the
# recording proxy under the daemon's label. ANSWERS=base omits the block for A13's rollback
# comparison; base-broker sets it to the base profile's route for A22's broker-off control.
write_legion_config() {
  local file=$1 answers=$2 bounds=${3:-} web_search=${4:-yes} arm=${5:-} provider routes
  local -a providers=(anthropic)
  {
    printf 'project: %s\nport: %s\npostgres_dsn: postgres://postgres@127.0.0.1:%s/%s?sslmode=disable\n' \
      "$project" "$port_daemon" "$port_pg" "$daemon_db"
    printf 'state_dir: %s\noperator_token_file: %s\n' "$state" "$work/operator-token"
    printf 'envoy_url: http://127.0.0.1:%s\nenvoy_token_file: %s\nnats_urls:\n  - nats://127.0.0.1:%s\n' \
      "$port_listener" "$work/envoy-token" "$port_nats"
    printf 'probe_interval_seconds: 5\n'
    printf 'role_config_files:\n  reviewer:\n    - %s\n' "$thinking_overlay"
    if [[ "$answers" != base* ]]; then
      [ ! -f "$gpt_overlay" ] || printf '  merger:\n    - %s\n' "$gpt_overlay"
      if [ "$arm" = chat ]; then
        [ ! -f "$kimi_overlay" ] || printf '  %s:\n    - %s\n' "${chat_role[kimi]}" "$kimi_overlay"
        [ ! -f "$gemini_overlay" ] || printf '  %s:\n    - %s\n' "${chat_role[gemini]}" "$gemini_overlay"
      fi
    fi
    if [ "$store" = postgres ] && [[ "$answers" != base* ]]; then
      printf 'runtime:\n  tmux:\n    session_store: postgres\n    session_dsn_file: %s\n' "$work/sessions-dsn-$store"
    fi
    if [ "$mode" = workflow ]; then
      # Tmux panes still use the scratch Dispatch bearer. The daemon and answer tools do not.
      printf 'dispatch_url: http://127.0.0.1:%s\ndispatch_token_broker: true\ndispatch_token_file: %s\nprojects:\n  %s: {}\ngates:\n  design: off\n' \
        "$port_dispatch" "$work/dispatch-token" "$project"
      cat "$work/github-apps.yaml"
    fi
    if [ "$answers" = yes ] || [ "$answers" = base-broker ]; then
      if [ "$answers" = base-broker ]; then
        routes=$base_home/.omp/profiles/$base_profile/agent/models.yml
      else
        routes=$branch_home/.omp/profiles/$branch_profile/agent/models.yml
        [ ! -f "$gpt_overlay" ] || providers+=(openai)
        [ ! -f "$kimi_overlay" ] && [ ! -f "$gemini_overlay" ] || providers+=(model-gateway)
      fi
      printf 'answers:\n  routes_file: %s\n  providers:\n' "$routes"
      for provider in "${providers[@]}"; do
        printf '    %s:\n      base_url: http://127.0.0.1:%s/tag/daemon-%s%s\n' \
          "$provider" "$port_proxy" "$store" "$([ "$provider" = anthropic ] || printf /v1)"
        if [ -n "$model_key_file" ]; then
          printf '      api_key_file: %s\n' "$model_key_file"
        else
          printf '      api_key_command: %s\n' "$(printf '%s' "$model_key_command" | jq -Rs .)"
        fi
      done
      printf '  prices:\n'
      jq -r --args '. as $prices | $ARGS.positional[] as $provider
        | $prices | to_entries[] | select(.key | startswith($provider + "/"))
        | "    \(.key): \(.value | tojson)"' "${providers[@]}" <<<"$model_prices"
      [ "$web_search" = no ] ||
        printf '  web_search:\n    model: %s\n    price_per_search: %s\n' "$web_search_model" "$web_search_fee"
      [ -z "$bounds" ] || printf '  bounds: %s\n' "$bounds"
    fi
  } >"$file"
}

# daemon_environment HOME PROFILE OMP sets daemon_env, every variable a daemon of this run
# boots with (start_daemon), and `legion config check` reads its environment as boot does
# (config_check_tools): the run's HOME and profile, a PATH led by the launcher directory under the
# pass's state directory and then the run's tools (legion_path, lib/rig.sh: a tmux daemon's boot
# and `legion config check` refuse a PATH that does not lead with `<state_dir>/bin`,
# tmux.CheckLauncherFirst), the run's Oh My Pi (LEGION_OMP_PATH: the daemon takes omp_invocation
# only as `mise x <tool> -- omp`), the run's tmux directory, bun, and the dispatch command the
# loop's dispatch tool
# runs (LEGION_DISPATCH_PATH, daemon_dispatch), where one is set. Of the host's own variables it
# passes the three a pane's jj and Oh My Pi need, each only when this shell has it: a pod has no
# mise and no MISE_DATA_DIR, and an empty one names the working directory.
daemon_environment() {
  daemon_env=("LEGION_E2E_RUN=$work" "HOME=$1" "OMP_PROFILE=$2" "PATH=$(legion_path "$state" "$daemon_path")" "TMPDIR=$work/tmp"
    "TMUX_TMPDIR=$work/tmux" "XDG_STATE_HOME=$work/xdg")
  [ -z "${XDG_CONFIG_HOME:-}" ] || daemon_env+=("XDG_CONFIG_HOME=$XDG_CONFIG_HOME")
  [ -z "${MISE_DATA_DIR:-}" ] || daemon_env+=("MISE_DATA_DIR=$MISE_DATA_DIR")
  [ -z "${JJ_CONFIG:-}" ] || daemon_env+=("JJ_CONFIG=$JJ_CONFIG")
  daemon_env+=(LANG=C.UTF-8 TZ=UTC "USER=$(id -un)" "LOGNAME=$(id -un)" SHELL=/bin/bash TERM=xterm-256color
    "LEGION_OMP_PATH=$3" "LEGION_BUN_PATH=$work/realbin/bun")
  [ -z "$daemon_dispatch" ] || daemon_env+=("LEGION_DISPATCH_PATH=$daemon_dispatch")
  if [ "$mode" = workflow ]; then
    daemon_env+=("AGENT_SECRETS_URL=$answer_broker_url" AGENT_SECRETS_MACHINE_IDENTITY=kubernetes
      "AGENT_SECRETS_MACHINE_TOKEN_FILE=$work/broker-daemon-$project")
    if wanted A17 && [ "$daemon_bin" = "$branch_daemon" ]; then
      daemon_env+=("LEGION_GH_PATH=$work/a17-gh-observer")
    fi
  fi
}

# start_daemon BINARY CONFIG LOG HOME PROFILE [OMP] boots a daemon with every variable named
# (daemon_environment). The daemon serves on a copy of the socket the keeper daemon_keeper holds
# for the whole run (keep_port at bring-up), handed over as LEGION_LISTEN_FD, so every boot serves
# the port each legion.yaml names. This runs what lib/rig.sh's start_kept runs, held-port.py exec
# --from the keeper's socket, itself: start_kept logs to $evidence/logs/<NAME>.log, and each boot
# appends to LOG, which the checks read from this boot's offset. It waits for /healthz, each poll
# bounded (a kept port takes a connection before the daemon serves it), and records the log offset
# this boot starts at; a daemon that exits first fails the check with its log's last lines.
start_daemon() {
  daemon_bin=$1 daemon_config=$2 daemon_log=$3 daemon_home=$4 daemon_profile=$5 daemon_omp=${6:-$omp_bin}
  daemon_environment "$daemon_home" "$daemon_profile" "$daemon_omp"
  printf '=== boot at %s (%s, %s)\n' "$(date -u +%FT%TZ)" "$daemon_config" "${daemon_bin##*/}" >>"$daemon_log"
  boot_offset=$(stat -c %s "$daemon_log")
  # The daemon leads a process group of its own with its start recorded (lib/rig.sh's
  # start_grouped, start_process's recipe): stop_pid stops it with SIGSTOP first, and a stopped
  # member of this shell's own group would have the kernel hang up this shell too.
  note "waiting up to 300s for ${daemon_bin##*/} ($daemon_config) to answer /healthz"
  answer_daemon_start "$daemon_log" "http://127.0.0.1:$port_daemon/healthz" \
    answer_daemon_exec_kept "$daemon_bin" start --config "$daemon_config" ||
    fail "the daemon did not start; its log $daemon_log says: $(tail -c +$((boot_offset + 1)) "$daemon_log" | grep -v '^{' | tail -3 | tr '\n' ' ')"
}
# config_check_tools CONFIG prints the line the branch's `legion config check --config CONFIG`
# prints naming the answer loop's tools (check_tools_line), run under the environment the running
# daemon booted with (daemon_environment, as start_daemon last set it): the check reads the
# dispatch command and bun from its environment as boot does. A check that refused the file prints
# no such line, and its refusal goes to the notes. exec_with_env gives it exactly daemon_env, as
# `env -i` would; lib/start-settings.test.ts reads exec_with_env's words before `--` as settings,
# where it reads an `env -i` splice holding SHELL=/bin/bash as a command that may be a shell.
config_check_tools() {
  local out
  out=$(read_exec_env && exec_with_env "${daemon_env[@]}" -- "$daemon_bin" config check --config "$1" 2>&1) ||
    note "legion config check --config $1 refused it: $(tail -3 <<<"$out" | tr '\n' ' ')" >&2
  check_tools_line "$out"
}
stop_daemon() {
  [ -n "$daemon_pid" ] || return 0
  stop_pid "$daemon_pid"
  daemon_pid=
  [ -z "$tmux_bin" ] || kill_tmux_servers
}

# Run the unmodified candidate on the same file and daemon environment as the fixture.
# The stock daemon must boot; a missing engine alone could just mean it failed to start.
check_stock_tmux_broker() {
  local file=$1 check_log=$evidence/logs/stock-config-$store.log
  start_daemon "$work/branch/legion" "$file" "$evidence/logs/stock-daemon-$store.log" "$branch_home" "$branch_profile"
  if (read_exec_env &&
    exec_with_env "${daemon_env[@]}" -- "$daemon_bin" config check --config "$file") >"$check_log" 2>&1 &&
    stock_tmux_broker_off "$(cat "$check_log")" "$(boot_listing)"; then
    record_result "stock tmux broker" PASS "stock config check and live boot warned that tmux sessions have no broker pod registration and left answers off"
  else
    record_result "stock tmux broker" FAIL "stock did not prove the tmux broker refusal; see $check_log and $daemon_log"
  fi
  stop_daemon
}

legion_cmd() { "$daemon_bin" "$@" --config "$daemon_config"; }
claims_cmd() {
  local sub=$1
  shift
  "$daemon_bin" claims "$sub" --config "$daemon_config" --operator-token-file "$work/operator-token" "$@"
}
claim_json() { claims_cmd list --json | jq -ce --arg token "$1" '.claims[] | select(.token == $token)'; }
claim_is() { claim_json "$1" | jq -e "$2" >/dev/null; }
# register_controller_stand_in registers the controller stand-in (register_asker) with this pass's
# daemon as its project's controller, as `legion controller start` registers the operator's own:
# the operator's bearer buys a controller capability (POST /legion/v1/controller/secret, which
# holds the plugin to the daemon API contract this checkout's daemon speaks,
# scripts/daemon-contract.sh), and the stand-in's session registers with that capability as its
# boot token (POST /legion/v1/claims/register, internal/api's registerController). The daemon
# publishes a controller notice only once the session its record names as the controller holds
# the controller's role live at the listener (controllerHolds), which the stand-in does
# (register_asker). With no session registered every notice waits. The record is the pass's
# database's, so every later boot of the pass keeps it. A role the listener does not name the
# stand-in the live holder of, and a refusal of either call, fail the run. Neither answer is kept,
# since each holds a secret, and the capability reaches curl on its standard input, never as an
# argument.
register_controller_stand_in() {
  local contract role holder answer code
  local controller_session=${controller_sessions[$store]}
  contract=$(bash "$root/scripts/daemon-contract.sh") ||
    fail "scripts/daemon-contract.sh named no daemon API contract to register the controller stand-in with"
  role=legion-${project,,}-controller
  holder=$(envoy "$(listener_url "/v1/roles/$role")" | jq -r '[.holder // "no holder", .holder_state // "in no state"] | join(" ")') || holder=
  [ "$holder" = "$controller_session live" ] ||
    fail "the listener names ${holder:-nothing} for $role, not the controller stand-in $controller_session live"
  answer=$(printf 'Authorization: Bearer %s\n' "$(<"$work/operator-token")" |
    curl -sS --max-time 30 -H @- -H 'content-type: application/json' -w '\n%{http_code}' \
      --data "$(jq -cn --argjson c "$contract" '{pluginContract: $c}')" \
      "http://127.0.0.1:$port_daemon/legion/v1/controller/secret") || answer=
  code=${answer##*$'\n'}
  answer=${answer%$'\n'*}
  { [ "$code" = 200 ] && jq -e '.secret | strings | length > 0' <<<"$answer" >/dev/null 2>&1; } ||
    fail "the $store pass's daemon minted no controller capability: ${code:-no answer} $(jq -c 'del(.secret)' <<<"$answer" 2>/dev/null || true)"
  answer=$(jq -c --arg s "$controller_session" --arg f "$work/controller-stand-in-$store.jsonl" --argjson c "$contract" \
    '{bootToken: .secret, sessionId: $s, ompSessionFile: $f, agentId: "answer-loop rig controller", pluginContract: $c}' <<<"$answer" |
    curl -sS --max-time 30 -H 'content-type: application/json' -w '\n%{http_code}' --data @- \
      "http://127.0.0.1:$port_daemon/legion/v1/claims/register") || answer=
  code=${answer##*$'\n'}
  answer=${answer%$'\n'*}
  { [ "$code" = 200 ] && jq -e --arg r "$role" '.claimToken == $r' <<<"$answer" >/dev/null 2>&1; } ||
    fail "the $store pass's daemon did not register the controller stand-in $controller_session as $role: ${code:-no answer} $(jq -c 'del(.secret)' <<<"$answer" 2>/dev/null || true)"
  note "registered the controller stand-in $controller_session, which the listener names the live holder of $role, with the $store pass's daemon as $project's controller: $(jq -c '{claimToken, role, generation}' <<<"$answer")"
}
# gpt_bound_leg LEG COMMAND... runs COMMAND, a leg in which the loop answers the GPT-6.1 merger
# (A10's GPT-6.1 clause, A23's GPT-6.1 search leg), on a daemon whose answers.bounds sets
# answer_seconds to gpt_answer_seconds and nothing else, every other setting answers-<store>.yaml's,
# as A12 and A23's fourth search boot a file of their own: the daemon is stopped, gpt-<store>.yaml
# written and the daemon started on it, and once COMMAND returns it is stopped and started on
# answers-<store>.yaml again, each start_daemon setting daemon_config and boot_offset afresh. So each
# read COMMAND makes of this boot's log (boot_log) reads the boot that answered the leg, and the
# next row reads the daemon it always had. The state response does not expose answers settings.
# Read the bound from the exact configuration file used for this boot.
gpt_bound_leg() {
  local leg=$1 file=$work/gpt-$store.yaml bounds="{ answer_seconds: $gpt_answer_seconds }" got status
  shift
  stop_daemon
  write_legion_config "$file" yes "$bounds"
  start_daemon "$branch_daemon" "$file" "$daemon_log" "$branch_home" "$branch_profile"
  got=$(bun -e 'console.log(Bun.YAML.parse(await Bun.file(process.argv[1]).text()).answers.bounds.answer_seconds)' "$file")
  [ "$got" = "$gpt_answer_seconds" ] || fail "$file: read answer_seconds $got, expected $gpt_answer_seconds"
  gpt_bound_said="answers.bounds.answer_seconds $got in the daemon's configuration"
  note "$leg: $gpt_bound_said ($file)"
  status=0
  "$@" || status=$?
  stop_daemon
  start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  return "$status"
}

# ---- Envoy -----------------------------------------------------------------------------------------
envoy() { curl -sS --max-time 30 -H "@$work/envoy-auth-header" -H 'content-type: application/json' "$@"; }
listener_url() { printf 'http://127.0.0.1:%s%s' "$port_listener" "$1"; }
# session_gone SESSION: the listener's session bucket no longer holds SESSION. A stopped pane does
# not unregister its session; the entry lapses with the bucket's 5-minute TTL, so a wait for it is
# session_ttl_wait long.
session_gone() { [ "$(envoy -o /dev/null -w '%{http_code}' "$(listener_url "/v1/registry/$1")")" = 404 ]; }
session_live() { [ "$(envoy -o /dev/null -w '%{http_code}' "$(listener_url "/v1/registry/$1")")" = 200 ]; }
session_ttl_wait=420
# more_than N COMMAND...: COMMAND prints a number above N.
more_than() {
  local n=$1
  shift
  [ "$("$@")" -gt "$n" ]
}
# register_asker registers the asker and one controller stand-in per pass with the listener.
# Each asks for a consumer of its own (delivery.consumer) and uses the inbox connection's client
# instance as its epoch. The asker receives answers. Each controller holds only its project's
# legion-<project token>-controller role and registers only that project's private controller lane.
# Separate controller sessions keep the listener's per-session dedupe from dropping a notice
# when both passes' daemon outboxes use the same row number. A registration that left the lane
# out is repeated after the stand-in claims the role. Register all the stand-ins on each heartbeat
# so a pass's notices still reach its inbox while the driver works on another pass.
asker_session=legion-e2eal-asker-$$
holder_session=legion-e2eal-holder-$$
stand_in_instance=legion-e2eal-$$-$run_tag
declare -A controller_sessions=()
for pass_store in $stores; do
  controller_sessions[$pass_store]=legion-e2eal-controller-$$-$pass_store
done
# register_stand_in SESSION TITLE [TOPIC...] registers SESSION with a consumer of its own and every
# TOPIC, keeps the listener's answer, and fails unless that answer gives both.
register_stand_in() {
  local session=$1 title=$2 answer
  shift 2
  answer=$(envoy --data "$(jq -cn --arg s "$session" --arg dir "$work" --arg title "$title" --arg instance "$stand_in_instance" \
    '{session_id: $s, topics: $ARGS.positional, dir: $dir, title: $title, capabilities: ["steer"], driving: true,
      client_instance_id: $instance, delivery: {consumer: true, epoch: $instance}}' --args "$@")" \
    "$(listener_url /v1/interests/subscribe)") || answer=
  printf '%s\n' "$answer" >"$work/registration-$session.json"
  consumer_registration "$answer" "$session" "$@"
}
register_asker() {
  local pass_store session lane_project lane
  register_stand_in "$asker_session" "answer-loop rig asker" || return 1
  for pass_store in $stores; do
    session=${controller_sessions[$pass_store]}
    lane_project=al${pass_store:0:1}$run_tag
    lane=notifications.legion.$lane_project.controller
    if register_stand_in "$session" "answer-loop rig controller" "$lane"; then
      continue
    fi
    envoy -f -o /dev/null --data "$(jq -cn --arg s "$session" --arg role "legion-$lane_project-controller" --arg instance "$stand_in_instance" \
      '{session_id: $s, role: $role, soft: true, client_instance_id: $instance}')" "$(listener_url /v1/roles/set)" || return 1
    register_stand_in "$session" "answer-loop rig controller" "$lane" || return 1
  done
}

# ---- the pass's Dispatch project -------------------------------------------------------------------
# map_repo PROJECT makes the smoke repository PROJECT's default repository in the Dispatch that runs
# now (PUT /api/v1/projects/<key>/default-repository): no rig issue names its own repository,
# so Dispatch resolves each to its project's default, and the daemon reads that from Dispatch.
# Each project holds a default of its own, so the two passes' projects and the base daemon's each
# set theirs once, and nothing moves it after. No project maps to A17's cross-owner fixture.
map_repo() {
  dispatch_human PUT "projects/$1/default-repository" "$(jq -cn --arg repo "$repo" '{repo: $repo}')" >/dev/null
}

# ---- producing the stopped agents ------------------------------------------------------------------
# A Dispatch issue of the pass's project, as a person writes one (backlog, Dispatch's default): no
# `legion` label, so a workflow daemon admits nothing of it; its claims are the operator's (legion
# claims spawn).
new_rig_issue() {
  local title=$1 parent=${2:-} payload
  payload=$(jq -cn --arg project "$project" --arg title "$title" --arg parent "$parent" \
    '{project: $project, title: $title, force: true} + (if $parent == "" then {} else {parent: $parent} end)')
  dispatch_human POST issues "$payload" | jq -er .key
}

write_prompt() {
  printf 'You are the %s of the Legion issue %s in a proof run of Legion'"'"'s answer loop. Do exactly what each message asks, in one short reply. Run no tool unless a message asks you to.\n' \
    "$1" "$2" >"$work/prompt-$1-$2.md"
  printf '%s' "$work/prompt-$1-$2.md"
}

# spawn_agent NAME ROLE TREE ISSUE TASK spawns the claim through the daemon's operator route and
# records its token; with the workflow on, the issue's workspace is provisioned first.
spawn_agent() {
  local name=$1 role=$2 tree=$3 issue=$4 task=$5 token
  token=$(claim_token "$issue" "$role")
  provision_workspace "$issue"
  claims_cmd spawn --json --tree "$tree" --issue "$issue" --role "$role" --prompt-file "$(write_prompt "$role" "$issue")" \
    --task "$task" >/dev/null
  agent["$store:$name.token"]=$token
  agent["$store:$name.issue"]=$issue
  agent["$store:$name.role"]=$role
  note "spawned $name: $role of $issue (tree $tree), claim $token"
}

# await_turn NAME waits for the agent's task to run and end, then records its session and file.
await_turn() {
  local name=$1 token json
  token=${agent["$store:$name.token"]}
  until_true 900 "$name ($token) to finish its task" claim_is "$token" '.state == "idle" and .pending == null'
  json=$(claim_json "$token")
  agent["$store:$name.session"]=$(jq -r .session <<<"$json")
  agent["$store:$name.file"]=$(jq -r .sessionFile <<<"$json")
  answer_broker_register "${agent["$store:$name.session"]}"
  note "$name: session ${agent["$store:$name.session"]}, conversation ${agent["$store:$name.file"]}"
}

# resume_fresh_session TOKEN OLD LABEL starts a new session of an already suspended claim.
resume_fresh_session() {
  local token=$1 old=$2 label=$3
  claims_cmd forget-session --claim "$token" --session "$old" >/dev/null
  until_true 120 "the $label's claim to forget session $old" claim_is "$token" '.session == ""'
  note "the $label's claim forgets session $old (legion claims forget-session)"
  claims_cmd resume --claim "$token" >/dev/null
  until_true 600 "the $label to register a new session" claim_is "$token" \
    "(.state | IN(\"ready\", \"idle\")) and .session != \"\" and .session != \"$old\""
}


# ---- the issues' workspaces ------------------------------------------------------------------------
# With the workflow on, an operator's spawn spec carries the repository Dispatch resolves the issue
# to, its project's default (the smoke repository, map_repo), and the tmux runtime then works in
# the issue's jj workspace at workspace.Location's <state>/workspaces/<owner>/<repo>/<issue
# lower-cased>, which must exist already (internal/runtime/tmux/spawn.go, workspaceDir): the
# workflow's outbox provisions it for an issue it admits, and it admits no rig issue (none has the
# `legion` label).
# provision_workspace ISSUE provisions it as an issue pod's one init container does, with the branch
# daemon's own `legion workspace-init provision` (packages/daemon/cmd/legion/workspace_init.go):
# it fills the shared clone at <state>/repos/github.com/<owner>/<repo> from GitHub, with no
# repository cache, under an installation token of the implement App for the smoke repository
# alone, `contents: read`, in a 0600 file (LEGION_PROVISION_TOKEN_FILE) removed as soon as the
# provision ends, and makes the issue's workspace on legion/<ISSUE> from main, its clone's
# credential helper the one a tmux daemon gives every clone it provisions and rewrites at boot
# (workspace.GitHubCredentialHelper, `!legion git-credential`).
# Claims-only, a spec has no repository and the runtime makes <state>/workspaces/<issue> itself.
# The provisioning logs to $evidence/logs/workspaces-<store>.log.
provision_workspace() {
  local issue=$1 dir log=$evidence/logs/workspaces-$store.log out code
  [ "$mode" = workflow ] || return 0
  dir=$state/workspaces/$repo/${issue,,}
  [ ! -d "$dir" ] || return 0
  rm -f "$work/provision-token"
  mint_provision_token "$work/provision-token" ||
    fail "could not mint the implement App's installation token on $repo for the workspace's fetch"
  code=0
  out=$(env -u LEGION_REPOSITORY_CACHE_URL -u LEGION_REPOSITORY_CACHE_TOKEN_FILE \
    "PATH=$daemon_path" "TMPDIR=$work/tmp" "LEGION_PROVISION_TOKEN_FILE=$work/provision-token" \
    "$work/branch/legion" workspace-init provision --issue "$issue" --repo "$repo" --default-branch main --root "$state" \
    --credential-helper '!legion git-credential' 2>&1) || code=$?
  rm -f "$work/provision-token"
  printf '%s\n' "$out" >>"$log"
  [ "$code" = 0 ] || fail "legion workspace-init provision --issue $issue exited $code: $(tail -1 <<<"$out")"
  # Its last line names the directory it provisioned, which must be the one spawn.go looks in.
  [ "$(tail -1 <<<"$out")" = "workspace-init: $dir on legion/$issue from main" ] ||
    fail "legion workspace-init provision --issue $issue provisioned \"$(tail -1 <<<"$out")\", not $dir"
  note "provisioned $issue's workspace $dir (legion/$issue from main)"
}

# mint_provision_token FILE writes the read-only installation token of github_apps.implement in
# $work/github-apps.yaml on the smoke repository's owner to the new 0600 FILE: minted from that
# App's own credential and narrowed as the daemon narrows one for a read
# (lib/app-installation.ts, installationFor), and the token is printed nowhere.
mint_provision_token() {
  cat >"$work/mint-provision-token.ts" <<'TS'
import { readFileSync, writeFileSync } from "node:fs";
const [lib, config, repo, out] = process.argv.slice(2) as [string, string, string, string];
const { appCredentialSources } = await import(`${lib}/app-logins.ts`);
const { installationFor } = await import(`${lib}/app-installation.ts`);
const source = appCredentialSources(readFileSync(config, "utf8"), ["implement"]).implement;
if (source === undefined) throw new Error("github_apps.implement is not configured");
const owner = repo.split("/")[0] as string;
const installation = await installationFor("implement", source, owner, true);
if (installation === undefined) {
  throw new Error(`the implement App's ${source.kind} named no installation for ${owner}`);
}
writeFileSync(out, installation.token, { mode: 0o600, flag: "wx" });
TS
  (umask 077 && bun "$work/mint-provision-token.ts" "$root/scripts/e2e/lib" "$work/github-apps.yaml" "$repo" "$1")
}

# ---- the record a check seeds ----------------------------------------------------------------------
# These trees are the proof person's Dispatch issues (new_rig_issue: no `legion` label). The rig
# writes their issue rows and lifecycle with the daemon stopped. A19 and A21 also seed plan steps.
#
# record_tree_issue KEY TREE PARENT PHASE TITLE writes one issue row as admission records a member
# of a tree it admits (admit's promoteHolds): handed to Legion, in_progress at phase copy PHASE,
# at generation one and the issue's current Dispatch sequence, on the smoke repository. PARENT is
# empty for the tree's own root. A row record_reviewed_issue wrote before is overwritten with this
# one. The daemon must be stopped.
record_tree_issue() {
  local key=$1 tree=$2 parent=$3 phase=$4 title=$5 seq
  seq=$(dispatch_events "$key" | jq '[.[].seq] | max // 0')
  pg_sql "$daemon_db" "insert into issues (key, tree, project, title, parent, phase, generation, status, rank, handed_over, last_dispatch_seq, dispatch_status, repo, default_branch, github_repo)
    values ('$key', '$tree', '$project', '$title', $([ -z "$parent" ] && printf null || printf "'%s'" "$parent"), '$phase', 1, 'in_progress', 'a', true, $seq, 'in_progress', '$repo', 'main', '$repo')
    on conflict (key) do update set tree = excluded.tree, project = excluded.project, title = excluded.title, parent = excluded.parent,
      phase = excluded.phase, generation = excluded.generation, status = excluded.status, rank = excluded.rank,
      handed_over = excluded.handed_over, last_dispatch_seq = excluded.last_dispatch_seq, dispatch_status = excluded.dispatch_status,
      repo = excluded.repo, default_branch = excluded.default_branch, github_repo = excluded.github_repo" >/dev/null
}

# seed_default_task ISSUE STATE POSITION TEXT writes the plan of generation one at the named step.
# Seeded review and implementation fixtures need plan rows to have an authoritative phase.
seed_default_task() {
  local issue=$1 state=$2 position=$3 text=$4 branch=legion/$1
  pg_sql "$daemon_db" "insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
    values ('$issue', 1, 0, 'default', '', '', now())" >/dev/null &&
    pg_sql "$daemon_db" "insert into plan_tasks (issue, generation, task, plan_version, block_text, steps_by_default, state, running_kind, position, branch)
      values ('$issue', 1, 'default', 0, '$text', true, '$state', 'step', $position, '$branch')" >/dev/null &&
    pg_sql "$daemon_db" "insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
      ('$issue', 1, 'default', 1, 'planner', 'planning', '', 'planner'),
      ('$issue', 1, 'default', 2, 'implementer', 'implementation', '', 'implementer'),
      ('$issue', 1, 'default', 3, 'tester', 'testing', '', 'tester'),
      ('$issue', 1, 'default', 4, 'reviewer', 'review', '', 'reviewer'),
      ('$issue', 1, 'default', 5, 'acceptance', 'review', 'owner', '')" >/dev/null &&
    pg_sql "$daemon_db" "insert into plan_branches (issue, generation, branch, one_task)
      values ('$issue', 1, '$branch', true) on conflict do nothing" >/dev/null
}

# A reviewer's launch reviews only commits the record holds (internal/daemon's reviewCommits,
# supervise.ErrNoReviewPullRequest): its issue's row, and that issue's open pull request at a head
# GitHub answers for it (readReviewBase), on every launch, its resumes among them. So each
# reviewer the rig spawns gets a pull request of the smoke repository on its issue first.
#
# record_reviewed_issue KEY TREE PARENT TITLE NUMBER HEAD writes the two rows for a person's issue
# the workflow does not run. The issue is written as Dispatch holds it, backlog and not handed
# over: backlog takes it out of the workflow (record.OutOfWorkflowStatuses), so admission holds no
# slot for it and the engine leaves it, and nothing of the workflow starts or wakes its claims. The
# pull request NUMBER at HEAD is written as pull_request_row writes it. PARENT is empty for a root.
# The daemon must be stopped.
record_reviewed_issue() {
  local key=$1 tree=$2 parent=$3 title=$4 seq
  seq=$(dispatch_events "$key" | jq '[.[].seq] | max // 0')
  pg_sql "$daemon_db" "insert into issues (key, tree, project, title, parent, phase, generation, status, rank, handed_over, last_dispatch_seq, dispatch_status, repo, default_branch, github_repo)
    values ('$key', '$tree', '$project', '$title', $([ -z "$parent" ] && printf null || printf "'%s'" "$parent"), 'reviewing', 1, 'backlog', 'a', false, $seq, 'backlog', '$repo', 'main', '$repo')" >/dev/null &&
    pull_request_row "$key" "$5" "$6"
}

# pull_request_row ISSUE NUMBER HEAD writes the `pull_requests` row of the smoke pull request NUMBER
# at HEAD, open, for ISSUE. That row is on the issue's own branch, legion/ISSUE (claim.IssueBranch),
# as the workflow records the pull request of an issue of one task, though the smoke pull request is
# on legion-e2eal/<issue>: the record keys an issue's pull requests by branch, and the reads that
# start from the issue (record.Store.MergePullRequestRow, PullRequestRow) read that branch's row
# alone, the merge state read and the reviewer's launch among them, while a review reaches its row
# by number and the launch reads GitHub's answer for the number. The daemon must be stopped.
pull_request_row() {
  pg_sql "$daemon_db" "insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, cancelled, fix_attempts, blocked_attempts, check_runs, generation, snapshot, pushes, head_counted, state)
    values ('$1', '$repo', $2, 'legion/$1', '$3', now(), '[]', '[]', 0, 0, '[]', 0, '', '[]', '', 'open')" >/dev/null
}

# review_pull_request ISSUE opens a pull request of the smoke repository from legion-e2eal/<issue>
# as the implement App (lib/smoke-pull-request.ts), records it for the run's cleanup
# (github_writes), and sets review_pr_number and review_pr_head to its number and head. It runs in
# this shell, never in a command substitution, so the cleanup's record stays.
review_pr_number=
review_pr_head=
review_pull_request() {
  local branch=legion-e2eal/${1,,} pr title="Answer loop proof $1 (closed by the run)"
  local -a body=()
  if wanted A15; then
    body=("$title"$'\n'"A15 pull-request-only label: $(a15_pr_fact)")
  fi
  pr=$(timeout 120 bun "$root/scripts/e2e/lib/smoke-pull-request.ts" open "$work/github-apps.yaml" "$repo" "$branch" \
    "$title" "${body[@]}") || return 1
  review_pr_number=$(jq -r .number <<<"$pr")
  review_pr_head=$(jq -r .head <<<"$pr")
  github_writes+=("pr:$review_pr_number:$branch")
  note "opened $repo pull request #$review_pr_number from $branch at $review_pr_head as the implement App, for $1's reviewer"
}

# open_tree_lifecycle ROOT opens ROOT's tree lifecycle under the workflow's own authority, the
# other half of that record and the half that makes the daemon keep the tree: a tree is live only
# while its lifecycle stands open under the workflow (record.TreeLive over the tree_lifecycles row,
# treelifecycle.Lifecycle.OpenUnderWorkflow), and the next boot's admission pass takes a root at a
# running status whose tree is not live out of the workflow altogether, phase `done` and the tree
# lingering (admit's releaseUnslotted, logged `released a root no tree of which runs and nothing
# would ever start`), which leaves the check proving nothing. The row is keyed by the project
# token the claims are (claim.ProjectToken, as claim_token spells it), at epoch one, which is the
# epoch admission's first open of a tree writes.
#
# An operator's spawn of the root's architect opens that row first, under the operator's authority
# (internal/api's spawn, OpenOperatorTreeLifecycle), and a tree stands open under one authority
# only, so this takes the row over at the epoch the architect's claim is already bound to rather
# than writing a second. That is also why every such spawn comes before the seeding: an operator's
# spawn on a tree the workflow holds is refused (treelifecycle.ErrAuthorityHeld). The daemon must
# be stopped.
open_tree_lifecycle() {
  pg_sql "$daemon_db" "insert into tree_lifecycles (project, tree, epoch, authority) values ('${project,,}', '$1', 1, 'workflow')
    on conflict (project, tree) do update set authority = 'workflow', cleanup_started = false, cleanup_confirmed_at = null, updated_at = now()" >/dev/null
}

# The base daemon runs and suspends a real reviewer before the branch daemon starts.
# The branch must answer from the base session that held signed thinking, not an imported fixture.
# The reviewer reviews a pull request of the smoke repository on its issue, recorded with the
# daemon stopped after its first boot has written the schema (record_reviewed_issue): the base
# daemon's launch refuses a reviewer whose issue has none, and so does every later launch of it.
produce_pre_change() {
  local token architect task attempt old tree=${agent["$store:pre_change.tree"]} issue=${agent["$store:pre_change.issue"]} base_omp=$omp_bin
  local -a rejected=()
  local base_answers=base
  [ "$a22_run_base_control" = 0 ] || base_answers=base-broker
  write_legion_config "$work/base-$store.yaml" "$base_answers"
  architect=$(claim_token "$tree" architect)
  if [ "$store" = postgres ]; then base_omp=$work/base-omp-postgres; fi
  if [ "$mode" = workflow ]; then
    review_pull_request "$issue" || fail "no pull request could be opened on $repo for the pre-change reviewer of $issue"
    start_daemon "$work/base/legion" "$work/base-$store.yaml" "$evidence/logs/base-daemon-$store.log" "$base_home" "$base_profile" "$base_omp"
    stop_daemon
    record_reviewed_issue "$issue" "$tree" "$tree" "Answer loop proof child: before the change" "$review_pr_number" "$review_pr_head" ||
      fail "the record of $issue and its pull request #$review_pr_number could not be written"
    note "recorded $issue out of the workflow with its pull request #$review_pr_number at $review_pr_head: $(pg_sql "$daemon_db" "select i.status, i.phase, p.number, p.head_sha, p.state from issues i join pull_requests p on p.issue = i.key where i.key = '$issue'")"
  fi
  start_daemon "$work/base/legion" "$work/base-$store.yaml" "$evidence/logs/base-daemon-$store.log" "$base_home" "$base_profile" "$base_omp"
  provision_workspace "$tree"
  claims_cmd spawn --json --tree "$tree" --issue "$tree" --role architect --prompt-file "$(write_prompt architect "$tree")" >/dev/null
  task=$(jq -r .agents.pre_change.task "$questions_file")
  spawn_agent pre_change reviewer "$tree" "$issue" "$task"
  token=${agent["$store:pre_change.token"]}
  # Adaptive thinking can skip a turn. A fresh session does not see the earlier reply.
  for attempt in 1 2 3; do
    await_turn pre_change
    old=${agent["$store:pre_change.session"]}
    if conversation_holds_signed_thinking pre_change; then
      note "pre-change reviewer session $old holds signed thinking (attempt $attempt of 3)"
      break
    fi
    rejected+=("$old")
    if [ "$attempt" = 3 ]; then
      note "pre-change reviewer session $old holds no signed thinking"
      fail "none of the 3 pre-change reviewer sessions held a signed thinking block: ${rejected[*]}"
    fi
    claims_cmd suspend --claim "$token" >/dev/null
    until_true 120 "the pre-change reviewer to be suspended" claim_is "$token" '.state == "suspended"'
    resume_fresh_session "$token" "$old" "pre-change reviewer"
    deliver_task "$token" "$task"
  done
  claims_cmd suspend --claim "$token" >/dev/null
  until_true 120 "the pre-change reviewer to be suspended" claim_is "$token" '.state == "suspended"'
  claims_cmd suspend --claim "$architect" >/dev/null
  until_true 120 "the pre-change tree's architect to be suspended" claim_is "$architect" '.state == "suspended"'
  if [ "$a22_run_base_control" = 1 ]; then
    a22_base_control "$issue" "${agent["$store:pre_change.session"]}"
  fi
  stop_daemon
  note "the base daemon ran the Oh My Pi reviewer ${agent["$store:pre_change.session"]} and stopped"
  conversation_holds pre_change SBOM-ZINC-512 ||
    fail "the base reviewer's original session is absent from the $store store"
  if [ "$store" = files ]; then carry_pre_change_session; fi
}

# carry_pre_change_session moves the pre-change reviewer's session file to where an upgrade in place
# leaves it. A deployment that moves to a new release keeps its HOME and its Oh My Pi profile, so
# its panes' sessions directory holds the sessions the release before wrote. The rig runs the base
# release in a profile of its own only so that profile holds the base release's plugins
# (install_plugins). Under the files store the file therefore moves to the same place under the
# branch profile's sessions directory. There the branch daemon's backfill reads the panes'
# sessions (internal/daemon's newConversationHistory: backfill.Files over ompdirs.SessionsDir), and
# a resume of the claim's recorded path finds the file by its name in the pane's own sessions
# directory (internal/runtime/tmux's Resume). The file moves rather than being copied, so one file
# holds the session. Under postgres the shared session table holds it already.
carry_pre_change_session() {
  local file=${agent["$store:pre_change.file"]} from=$base_home/.omp/profiles/$base_profile/agent/sessions/ rel to
  rel=${file#"$from"}
  { [ "$rel" != "$file" ] && [ -f "$file" ]; } ||
    fail "the pre-change reviewer's session $file is not a file under the base profile's sessions directory $from"
  to=$branch_home/.omp/profiles/$branch_profile/agent/sessions/$rel
  mkdir -p -- "$(dirname -- "$to")"
  mv -- "$file" "$to"
  agent["$store:pre_change.file"]=$to
  note "moved the pre-change reviewer's session to the branch profile's sessions directory, as an upgrade in place keeps it: $to"
}

# ask_instruction ISSUE WHAT prints the sentence that ends a task whose agent opens one Dispatch
# ask on ISSUE, asking a person whether WHAT, and waits (produce_agents, check_a6). It names the
# command and its flags because the agent has one tool call and cannot retry if Dispatch refuses
# the command. A6's second leg and its control need an ask to reply on.
ask_instruction() {
  printf '%s\n' "Then make exactly one tool call: run \`dispatch ask --issue $1 --question '<your question>'\` with your bash tool, asking a person whether $2, and wait."
}

# produce_agents runs the branch daemon's own agents and stops each the way its kind is made:
#   architect, the tree's root: suspended, as a person parking the tree leaves it;
#   planner, on a child: stopped (retired), as a closed child's claim ends;
#   tester, on a child: suspended, its claim's session forgotten as the workflow's issue close
#   forgets it — through the daemon's own operator route (`legion claims forget-session`, which
#   takes the session being abandoned so a newly registered one cannot be cleared by mistake) —
#   resumed with a new session, given its second task, and suspended again: the first session is
#   the one the second replaced;
#   the GPT-6.1 merger, on a child, where the model route serves GPT-6.1 (gpt_preflight): suspended,
#   as the pre-change reviewer is, since A10 answers it and resumes it as it does that reviewer
#   (spawn_gpt_agent, produce_gpt_agent).
produce_agents() {
  local tester old task replacement
  task=$(jq -r .agents.architect.task "$questions_file")
  replacement=$(jq -r .agents.tester.replacement_task "$questions_file")
  # With the workflow on, a pane has Dispatch: the architect also opens the ask A1 replies on, and
  # the replacing tester the ask A6's first leg replies on.
  if [ "$mode" = workflow ]; then
    task+=" $(ask_instruction "${agent["$store:root"]}" "to keep the 7-minute TTL")"
    replacement+=" $(ask_instruction "${agent["$store:tester.issue"]}" "to keep the 20-run rerun as the release gate")"
  fi
  spawn_agent architect architect "${agent["$store:root"]}" "${agent["$store:root"]}" "$task"
  spawn_agent planner planner "${agent["$store:root"]}" "${agent["$store:planner.issue"]}" "$(jq -r .agents.planner.task "$questions_file")"
  spawn_agent tester tester "${agent["$store:root"]}" "${agent["$store:tester.issue"]}" "$(jq -r .agents.tester.task "$questions_file")"
  [ -z "${agent["$store:gpt.issue"]:-}" ] || spawn_gpt_agent
  await_turn architect
  await_turn planner
  await_turn tester
  claims_cmd suspend --claim "${agent["$store:architect.token"]}" >/dev/null
  claims_cmd stop --claim "${agent["$store:planner.token"]}" >/dev/null
  claims_cmd suspend --claim "${agent["$store:tester.token"]}" >/dev/null
  until_true 120 "the architect to be suspended" claim_is "${agent["$store:architect.token"]}" '.state == "suspended"'
  until_true 120 "the planner to be retired" claim_is "${agent["$store:planner.token"]}" '.state == "retired"'
  until_true 120 "the tester to be suspended" claim_is "${agent["$store:tester.token"]}" '.state == "suspended"'
  [ -z "${agent["$store:gpt.issue"]:-}" ] || [ -n "${agent["$store:gpt.why"]:-}" ] || produce_gpt_agent
  tester=${agent["$store:tester.token"]}
  old=${agent["$store:tester.session"]}
  agent["$store:tester_old.session"]=$old
  agent["$store:tester_old.issue"]=${agent["$store:tester.issue"]}
  agent["$store:tester_old.file"]=${agent["$store:tester.file"]}
  resume_fresh_session "$tester" "$old" tester
  deliver_task "$tester" "$replacement"
  await_turn tester
  claims_cmd suspend --claim "$tester" >/dev/null
  until_true 120 "the replacing tester to be suspended" claim_is "$tester" '.state == "suspended"'
  local name
  for name in architect planner tester_old tester pre_change; do
    until_true "$session_ttl_wait" "$name's session to leave the listener's registry" session_gone "${agent["$store:$name.session"]}"
  done
  [ -z "${agent["$store:gpt.session"]:-}" ] ||
    soft_wait "$session_ttl_wait" "the GPT-6.1 merger's session to leave the listener's registry" session_gone "${agent["$store:gpt.session"]}" ||
    agent["$store:gpt.why"]+="${agent["$store:gpt.why"]:+; }its session ${agent["$store:gpt.session"]} stayed in the listener's registry"
  note "stopped: architect ${agent["$store:architect.session"]} (parked), planner ${agent["$store:planner.session"]} (closed child), tester $old replaced by ${agent["$store:tester.session"]}, pre-change reviewer ${agent["$store:pre_change.session"]}${agent["$store:gpt.session"]:+, GPT-6.1 merger ${agent["$store:gpt.session"]}}"
}

# spawn_gpt_agent spawns the GPT-6.1 merger as spawn_agent spawns an agent, but softly: its
# workspace and its claim are made in a command substitution, where a refusal ends that alone, and
# a merger that could not be spawned fails A10's GPT-6.1 clause, naming why
# (agent[<store>:gpt.why]), and no other criterion.
spawn_gpt_agent() {
  local issue=${agent["$store:gpt.issue"]} out
  agent["$store:gpt.token"]=$(claim_token "$issue" merger)
  agent["$store:gpt.role"]=merger
  if out=$({ provision_workspace "$issue" && claims_cmd spawn --json --tree "${agent["$store:root"]}" --issue "$issue" --role merger \
    --prompt-file "$(write_prompt merger "$issue")" --task "$(jq -r .agents.gpt.task "$questions_file")" >/dev/null; } 2>&1); then
    [ -z "$out" ] || printf '%s\n' "$out"
    note "spawned gpt: merger of $issue (tree ${agent["$store:root"]}), claim ${agent["$store:gpt.token"]}"
  else
    agent["$store:gpt.why"]="the GPT-6.1 merger could not be spawned: $(grep -v '^[[:space:]]*$' <<<"$out" | tail -1)"
    note "${agent["$store:gpt.why"]}"
  fi
}

# produce_gpt_agent waits out the GPT-6.1 merger's task and suspends it. The wait is soft: a route
# that serves the preflight's one call and then fails the agent's turn fails A10's GPT-6.1 clause,
# naming why (agent[<store>:gpt.why]), and no other criterion. The claim is suspended whatever its
# turn did, and retired where it will not suspend, so A1's parked tree holds no running claim of
# it. The note says what the transcript holds: the thinking level it last ran at, the provider, API
# and model of its turns, its tool calls and its reasoning items, all of them and those with
# encrypted content, which A10 replays byte for byte.
produce_gpt_agent() {
  local token=${agent["$store:gpt.token"]} json transcript
  soft_wait 900 "the GPT-6.1 merger ($token) to finish its task" claim_is "$token" '.state == "idle" and .pending == null' ||
    agent["$store:gpt.why"]="the GPT-6.1 merger did not finish its task within 900 s: $(claim_json "$token" | jq -c '{state, pending, session}' || true)"
  json=$(claim_json "$token") || json='{}'
  agent["$store:gpt.session"]=$(jq -r '.session // ""' <<<"$json")
  agent["$store:gpt.file"]=$(jq -r '.sessionFile // ""' <<<"$json")
  [ -z "${agent["$store:gpt.session"]}" ] || answer_broker_register "${agent["$store:gpt.session"]}"
  claims_cmd suspend --claim "$token" >/dev/null || true
  if ! soft_wait 120 "the GPT-6.1 merger to be suspended" claim_is "$token" '.state == "suspended"'; then
    agent["$store:gpt.why"]+="${agent["$store:gpt.why"]:+; }its claim was not suspended"
    claims_cmd stop --claim "$token" >/dev/null || true
    soft_wait 120 "the GPT-6.1 merger to be retired" claim_is "$token" '.state == "retired"' ||
      agent["$store:gpt.why"]+=", nor retired: $(claim_json "$token" | jq -c '{state, session}' || true)"
  fi
  transcript=$(conversation_text gpt 2>/dev/null) || transcript=
  note "the GPT-6.1 merger ${agent["$store:gpt.session"]:-(no session)}: thinking level \"$(omp_thinking_level "$transcript")\" (its last thinking_level_change); its turns $(omp_openai_summary "$transcript") (A10 replays each reasoning item with encrypted content byte for byte)"
}

save_conversations() {
  local name
  mkdir -p "$evidence/sessions/$store"
  for name in architect planner tester_old tester pre_change ${agent["$store:gpt.file"]:+gpt}; do
    conversation_text "$name" >"$evidence/sessions/$store/$name.jsonl" 2>/dev/null || true
  done
}

# ---- prerequisites ---------------------------------------------------------------------------------
begin prerequisites
if [ -n "${LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND:-}" ] && [ -n "${LEGION_E2E_REVIEW_APP_KEY_COMMAND:-}" ] && wanted A17; then
  a17_fixture_repo_is "$a17_fixture_repo" "$repo" ||
    fail "A17 requires LEGION_E2E_A17_FIXTURE_REPO to name a dedicated fixture under another owner"
fi
for tool in go bun jq curl python3 dpkg-deb tar flock pgrep git jj gh sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is required"
done
# Check the repository's Bun pin before running the build tools.
bun_pin=$(tr -d '[:space:]' <"$root/.bun-version")
bun_running=$(bun --version 2>/dev/null | tr -d '[:space:]') || bun_running=
[ "$bun_running" = "$bun_pin" ] ||
  fail "refusing to run under Bun ${bun_running:-<no version>}: .bun-version pins $bun_pin. Put the pinned Bun first on PATH ($(command -v bun) is the one found)"
# The model route, as Stage 2's and Stage 3's proofs take it: where every model call of the run
# goes and what keys it. Under `key-file` one 0600 copy of the key, made here and removed on exit,
# serves the agents and the daemon's answers block. Under
# `gateway` one key command serves both and the gateway is the endpoint — hawk-token's, or
# the run's own helper when LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND names the command that prints
# the gateway's bearer.
model_route=${LEGION_E2E_MODEL_ROUTE:-key-file}
case "$model_route" in
key-file | gateway) ;;
*) fail "LEGION_E2E_MODEL_ROUTE must be key-file or gateway, not '$model_route'" ;;
esac
if [ "$model_route" = gateway ]; then
  model_upstream=$(bash "$root/scripts/e2e/lib/model-gateway-url.sh") ||
    fail "LEGION_E2E_MODEL_GATEWAY_URL is not a model gateway endpoint (the reason is above)"
  if [ -n "${LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND:-}" ]; then
    # The caller's own shell text, in a 0700 script of the work directory (never the evidence, and
    # removed with the work directory on exit) that the run's three key commands call. The daemon
    # runs a key command under `env -i` and a pane's HOME is the run's own, so the script carries
    # this shell's values for the variables such a command reads; anything else it needs it names
    # itself. It keeps nothing: the token expires long before a run of this length ends, so every
    # model call runs the text again.
    gateway_token_helper=$work/model-gateway-token
    (umask 077 && {
      printf '#!/bin/sh\n'
      printf '# Written by scripts/e2e/answer-loop.sh: LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND, run\n'
      printf '# again for every model call of the run. Stdout is the gateway bearer.\n'
      [ -z "${PATH:-}" ] || printf 'export PATH=%q\n' "$PATH"
      [ -z "${HOME:-}" ] || printf 'export HOME=%q\n' "$HOME"
      [ -z "${XDG_CONFIG_HOME:-}" ] || printf 'export XDG_CONFIG_HOME=%q\n' "$XDG_CONFIG_HOME"
      [ -z "${XDG_CACHE_HOME:-}" ] || printf 'export XDG_CACHE_HOME=%q\n' "$XDG_CACHE_HOME"
      [ -z "${XDG_DATA_HOME:-}" ] || printf 'export XDG_DATA_HOME=%q\n' "$XDG_DATA_HOME"
      [ -z "${XDG_STATE_HOME:-}" ] || printf 'export XDG_STATE_HOME=%q\n' "$XDG_STATE_HOME"
      [ -z "${XDG_RUNTIME_DIR:-}" ] || printf 'export XDG_RUNTIME_DIR=%q\n' "$XDG_RUNTIME_DIR"
      [ -z "${DBUS_SESSION_BUS_ADDRESS:-}" ] || printf 'export DBUS_SESSION_BUS_ADDRESS=%q\n' "$DBUS_SESSION_BUS_ADDRESS"
      printf '%s\n' "$LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND"
    } >"$gateway_token_helper")
    chmod 0700 "$gateway_token_helper"
    # One call before anything is created, as the key-file route's own preflight read is: the
    # command runs, and what it prints is a bearer an Authorization header can carry. Its value is
    # checked and dropped, never printed, and its stderr is quoted only on a failure.
    token_status=0
    token=$("$gateway_token_helper" 2>"$work/model-gateway-token.err") || token_status=$?
    token_reason=$(tr -d '\r' <"$work/model-gateway-token.err" | grep -v '^[[:space:]]*$' | tail -1) || token_reason=
    rm -f "$work/model-gateway-token.err"
    [ "$token_status" = 0 ] ||
      fail "LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND exited $token_status without a token${token_reason:+ ($token_reason)}"
    token=${token//[$' \t\r\n']/}
    [ -n "$token" ] ||
      fail "LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND printed no token${token_reason:+ ($token_reason)}"
    case $token in
    *[!!-~]*) fail "LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND printed something other than one word an Authorization header can carry" ;;
    esac
    unset token
    note "model route: gateway, every call through the recording proxy to $model_upstream, keyed by LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND through $gateway_token_helper (0700, run again for every call, printed nowhere), which the proxy sends on as Authorization: Bearer"
  else
    command -v hawk-token >/dev/null ||
      fail "hawk-token is required under LEGION_E2E_MODEL_ROUTE=gateway, unless LEGION_E2E_MODEL_GATEWAY_TOKEN_COMMAND names the command that prints the gateway's bearer"
    note "model route: gateway, every call through the recording proxy to $model_upstream, keyed by hawk-token"
  fi
else
  model_upstream=${LEGION_E2E_MODEL_BASE_URL:-${ANTHROPIC_BASE_URL:-$anthropic_base_url}}
  why=$(model_base_url_refusal "$model_upstream")
  [ -z "$why" ] ||
    fail "the model endpoint $why: name it in LEGION_E2E_MODEL_BASE_URL, or leave it and ANTHROPIC_BASE_URL unset for Anthropic's own"
  model_key_file=$work/anthropic-key
  key_source=${LEGION_E2E_ANTHROPIC_KEY_FILE:-}
  if [ -n "$key_source" ]; then
    # shellcheck disable=SC2015 # the run fails when either test fails
    [ -f "$key_source" ] && [ -r "$key_source" ] ||
      fail "the key file $key_source is not a readable file"
    (umask 077 && tr -d '[:space:]' <"$key_source" >"$model_key_file")
  elif [ -n "${ANTHROPIC_API_KEY:-}" ]; then
    key_source='ANTHROPIC_API_KEY'
    (umask 077 && printf '%s' "$ANTHROPIC_API_KEY" | tr -d '[:space:]' >"$model_key_file")
  else
    fail "LEGION_E2E_ANTHROPIC_KEY_FILE and ANTHROPIC_API_KEY are unset: one is required for the key-file route"
  fi
  unset ANTHROPIC_API_KEY
  [ -s "$model_key_file" ] || fail "$key_source holds no key"
  # The endpoint takes the key, and refuses a call without one, so its 200 says something about
  # this key (lib/model-endpoint.sh); the key reaches curl by file and is printed nowhere.
  model_key_preflight "${LEGION_E2E_MODEL_BASE_URL:-${ANTHROPIC_BASE_URL:-}}" "$model_key_file" "$work/anthropic-key-header" "$key_source"
  note "model route: key-file, every call through the recording proxy to $model_upstream, keyed by the copy of $key_source in $model_key_file (0600) and nowhere else"
fi
# The questions and their answer keys, read before any model call.
jq -e '.agents.architect.task and .agents.planner.task and .agents.tester.task and .agents.tester.replacement_task and .agents.pre_change.task and .agents.gpt.task and .agents.gpt.model and .agents.gpt.thinking and (.questions | length > 0)' \
  "$questions_file" >/dev/null || fail "$questions_file is not the questions file this run reads"
note "questions: $questions_file, sha256 $(sha256sum "$questions_file" | cut -d' ' -f1), $(jq '.questions | length' "$questions_file") questions"
# Prices are USD per million tokens. Generate the YAML from the same named models the rig uses.
web_search_model=anthropic/$(jq -er .model "$questions_file")
model_prices=$(jq -ce '.prices | objects' "$questions_file")
printf 'defaultThinkingLevel: %s\n' "$(jq -er .agents.pre_change.thinking "$questions_file")" >"$thinking_overlay"
for name in kimi gemini; do
  chat_model[$name]=$(jq -er --arg name "$name" '.agents[$name].model | select(startswith("model-gateway/"))' "$questions_file")
  chat_role[$name]=$(jq -er --arg name "$name" '.agents[$name].role' "$questions_file")
done
gpt_model=$(jq -r .agents.gpt.model "$questions_file")
gpt_model_id=${gpt_model#openai/}
gpt_level=$(jq -r .agents.gpt.thinking "$questions_file")
# shellcheck disable=SC2015 # the run fails when either test fails
[[ $gpt_model == openai/?* ]] && jq -e --arg model "$gpt_model" 'has($model)' <<<"$model_prices" >/dev/null ||
  fail "$questions_file's GPT agent runs on $gpt_model, which is no OpenAI model the answers block prices"
# The role Apps. Each App's credential is a key command of the operator's,
# LEGION_E2E_<ROLE>_APP_KEY_COMMAND (lib/github-apps.sh): the run runs each once, here, on this
# host, in the operator's own environment, into $work/app-key/<role>/key.pem (0600, in a directory
# of mode 0700 that cleanup removes), and every token of the run is minted from that file — the
# daemon's, through the private_key_command that `cat`s it, and the rig's own, which
# lib/app-logins.ts, lib/app-installation.ts and lib/smoke-pull-request.ts mint from the same key.
# Nothing here asks the secrets broker for anything, so the run needs no agent-secrets on PATH and
# files no request in anyone's inbox.
#
# The workflow boots only with two distinct Apps, and the answer loop is part of the workflow, so
# a run given both key commands is in workflow mode and a run missing either runs claims-only,
# where the daemon has no dispatch_url and no github_apps and every answering criterion records
# WAITING naming the input it waits on (lib/answer-loop-reads.sh, answering_blockers). With the
# implement key command alone the run still proves that App against GitHub and on the smoke
# repository, as the GitHub-writing criteria need; with neither, it proves no App and reads
# nothing of GitHub, which claims-only writes nothing to anyway.
[ -n "${LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND:-}" ] || app_keys_missing+=(LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND)
[ -n "${LEGION_E2E_REVIEW_APP_KEY_COMMAND:-}" ] || app_keys_missing+=(LEGION_E2E_REVIEW_APP_KEY_COMMAND)
roles=
if [ "${#app_keys_missing[@]}" = 0 ]; then
  require_app_inputs implement review
  write_github_apps --key-dir "$work/app-key" implement review
  read_app_logins
  roles=implement,review
  mode=workflow
elif [ -n "${LEGION_E2E_IMPLEMENT_APP_KEY_COMMAND:-}" ]; then
  require_app_inputs implement
  write_github_apps --key-dir "$work/app-key" implement
  check_github_apps implement
  implement_app_login=$(jq -er .implement <<<"$github_app_logins") ||
    fail "lib/app-logins.ts printed no implement App login: $github_app_logins"
  roles=implement
fi
if [ -n "$roles" ]; then
  installed=$(bun "$root/scripts/e2e/lib/app-installation.ts" --roles "$roles" "$work/github-apps.yaml" "$repo") ||
    fail "lib/app-installation.ts could not read the Apps' installations on $repo"
  note "installations on $repo (GET /installation/repositories under each App's own installation token): $installed"
  jq -e '.implement.installed == true' <<<"$installed" >/dev/null ||
    fail "the implement App ($implement_app_id) is not installed on $repo: the GitHub checks cannot run there"
  [ "$mode" != workflow ] || jq -e '.review.installed == true' <<<"$installed" >/dev/null ||
    fail "the review App ($review_app_id) is not installed on $repo"
  if wanted A17 && [ "$mode" = workflow ]; then
    second_installed=$(bun "$root/scripts/e2e/lib/app-installation.ts" --roles review "$work/github-apps.yaml" "$a17_fixture_repo") ||
      fail "could not read the review App's installation on the A17 fixture $a17_fixture_repo"
    jq -e '.review.installed == true' <<<"$second_installed" >/dev/null ||
      fail "the review App must be installed on the A17 fixture $a17_fixture_repo"
  fi
fi
note "mode: $mode$([ "$mode" = workflow ] || printf ' (%s is unset: the daemon runs without dispatch_url and github_apps, so its workflow, and the answer loop with it, is off)' "$(app_keys_missing_names)")"
if [ "$mode" = workflow ]; then
  note "controlled tmux fixture, not a deployable tmux answer loop; the stock daemon is checked separately"
fi
note "proof selection: criteria ${LEGION_E2E_ANSWER_LOOP_ONLY:-all}; stores $stores"
pass

begin provision
bringup_started=$(date +%s)
provision_postgres
provision_tmux
provision_nats
resolve_omp
real_tools
if wanted A17 && [ "$mode" = workflow ]; then install_a17_gh_observer; fi
install_leak_check
if browser_leg; then
  provision_browser
else
  note "no browser: neither A3 nor A21 is selected in workflow mode"
fi
mkdir -p "$work/tmp" "$work/tmux" "$work/xdg" "$work/listener-home"
chmod 0700 "$work/tmux" "$work/xdg"
pass

begin build
build_branch
build_base
a22_run_base_control=0
case ${LEGION_E2E_A22_BASE_CONTROL:-auto} in
  auto | 0 | 1) ;;
  *) fail 'LEGION_E2E_A22_BASE_CONTROL must be 0, 1 or auto' ;;
esac
if wanted A22 && [ "$mode" = workflow ]; then
  case ${LEGION_E2E_A22_BASE_CONTROL:-auto} in
    0) note "A22 base control disabled by LEGION_E2E_A22_BASE_CONTROL=0" ;;
    1) a22_run_base_control=1 ;;
    auto)
      if grep -qF 'off = answersOffUnderBroker(cfg.Project)' "$base_src/packages/daemon/internal/config/answers.go" 2>/dev/null; then
        a22_run_base_control=1
      else
        note "A22 base control not run: the built base $base_commit does not have the broker-off guard"
      fi
      ;;
  esac
fi
! browser_leg || build_web
pass

begin rig
(umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/envoy-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/envoy-token")" >"$work/envoy-auth-header" &&
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/dispatch-token" &&
  printf 'Authorization: Bearer %s\n' "$(cat "$work/dispatch-token")" >"$work/dispatch-auth-header" &&
  printf 'X-Dispatch-User: %s\n' "$proof_human_user" >"$work/dispatch-human-header" &&
  head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/operator-token" &&
  head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/github-webhook-secret")
start_postgres
for db in dispatch dispatch_base "legion_files_$run_tag" "legion_postgres_$run_tag" "legion_base_$run_tag" "omp_sessions_$run_tag"; do
  pg_sql postgres "create database $db" >/dev/null
done
(umask 077 && printf 'postgres://postgres@127.0.0.1:%s/omp_sessions_%s?sslmode=disable\n' "$port_pg" "$run_tag" >"$work/sessions-dsn-postgres")
# The base lacks daemon-to-tmux SessionDSNFile wiring. Give the real pinned executable its
# store at launch, not via pane_env (runtime/paneenv.go:19 forbids it). The real pane writes SQL.
{
  printf '#!/bin/bash\nexport OMP_SESSION_STORAGE=sql\nexport OMP_SESSION_SQL_DSN_FILE=%q\nexec %q "$@"\n' \
    "$work/sessions-dsn-postgres" "$omp_bin"
} >"$work/base-omp-postgres"
chmod 0700 "$work/base-omp-postgres"
note "Postgres $pg_version (pid $pg_pid, port $port_pg) with pgvector $(pg_sql dispatch 'create extension if not exists vector' >/dev/null && pg_sql dispatch "select extversion from pg_extension where extname = 'vector'" | jq -r '.[0].extversion')"
start_nats
# No listener creates a bucket it copies: the run provisions its own server with them before the
# first listener starts. A13's NATS restarts start from a copy of this store, so they hold them too.
provision_fixture_buckets "$work/branch/fixturebuckets" "nats://127.0.0.1:$port_nats" "$evidence/logs/fixturebuckets.log"
start_proxy
start_inbox
# The issuer outlives every restart of the listener and Dispatch, A13's base binaries included: its
# key lives in its memory alone, so each listener verifies Dispatch's token only while it runs.
dispatch_identity_start
if [ "$mode" = workflow ]; then
  pg_sql postgres 'create database answer_broker' >/dev/null
  answer_broker_start
fi
start_listener "$work/branch"
start_dispatch "$work/branch" dispatch
# Every daemon of the run, the base commit's and the branch's in both passes, serves this one kept
# port (start_daemon), which each legion.yaml names before its daemon boots.
keep_port daemon_keeper port_daemon
note "NATS $port_nats (pid $nats_pid), proxy $port_proxy (pid $proxy_pid), inbox (pid $inbox_pid), listener $port_listener (pid $listener_pid), Dispatch $port_dispatch (pid $dispatch_pid), the daemons' kept port $port_daemon"
# The stand-ins are registered once here, and a registration the listener refuses, or answers with
# no consumer, ends the run naming the listener's answers: every answering criterion reads what the
# asker is delivered. Their sessions lapse with the session bucket's TTL like any other, so a loop
# renews them every minute, and an answer that comes late still finds the asker live.
registration_files=("$work/registration-$asker_session.json")
for pass_store in $stores; do
  registration_files+=("$work/registration-${controller_sessions[$pass_store]}.json")
done
register_asker ||
  fail "the listener gave a stand-in no consumer of its own: $(cat "${registration_files[@]}" 2>/dev/null || true)"
note "the stand-ins registered with their own consumers: $(jq -c '{session_id, delivery, topics}' "${registration_files[@]}" | tr '\n' ' ')"
# asker_heartbeat renews the stand-ins' registration every minute while the driver lives. It
# starts in a process group of its own, as start_daemon's daemon does (lib/rig.sh's
# start_grouped), since cleanup's stop_tree stops it with SIGSTOP first; out of the driver's group
# a signal to that group no longer reaches it, so it ends of itself once the driver has gone
# (lib/process-tree.sh's run_marks).
asker_heartbeat() {
  while kill -0 "$$" 2>/dev/null; do
    register_asker >/dev/null 2>&1 || true
    sleep 60
  done
}
start_grouped asker_heartbeat_pid "$evidence/logs/asker-heartbeat.log" asker_heartbeat
# The base daemon's Oh My Pi home: the base commit's plugins (its daemon refuses another contract).
base_home=$work/base-omp-home
base_profile=legion-e2eal-base-$$
make_omp_home "$base_home"
install_plugins "$base_src" "$base_home" "$base_profile" "$work/base-plugins"
install_model_route "$base_home" "$base_profile" agents-base
branch_home=$work/omp-home
branch_profile=legion-e2eal-$$
make_omp_home "$branch_home"
install_plugins "$root" "$branch_home" "$branch_profile" "$work/branch-plugins"
# The dispatch command the branch daemons' answer loop runs as its dispatch tool (A22): the branch
# pi-envoy pack's own shim, which execs bun on the CLI the pack bundles, as the worker image's
# /opt/legion/pi-envoy/bin/dispatch does. The daemon finds no other: its PATH holds none, and a
# runner has no worker image's install.
daemon_dispatch=$work/branch-plugins/pi-envoy/bin/dispatch
# shellcheck disable=SC2015 # the run fails when either test fails
[ -x "$daemon_dispatch" ] && [ -f "$work/branch-plugins/pi-envoy/dist/dispatch.js" ] ||
  fail "the branch's pi-envoy pack holds no runnable bin/dispatch with its dist/dispatch.js under $work/branch-plugins/pi-envoy"
note "the answer loop's dispatch tool runs $daemon_dispatch (LEGION_DISPATCH_PATH)"
install_model_route "$branch_home" "$branch_profile" agents
# Only launch panes for models the preflight served. A10 reports any refusal as FAIL.
gpt_preflight
[ -n "$gpt_refusal" ] || install_gpt_route "$branch_home" "$branch_profile" agents-gpt
install_chat_routes
note "bring-up took $(($(date +%s) - bringup_started)) s"
pass

# ---- the criteria ----------------------------------------------------------------------------------
# criterion ID DESCRIPTION PREREQ... records WAITING for each blocker that applies (and returns 1),
# or returns 0 so the caller runs the check, and then counts ID among the rows that ran in the
# pass (rows_ran), each of which has a control row in A13's phase (run_controls). A PREREQ names a
# prerequisite beyond the answering ones, each read from what the run has: agent-registry (the
# listener's registry routes in this checkout, A3, A20 and A21), openai (a model route that serves
# the GPT model, as gpt_preflight asked it, A23's GPT-6.1 leg only).
# A10 marks its own GPT clause FAIL from gpt_refusal.
# A row it lets run begins here (answers_begin): it ends the row
# before it, and notes the daemon log's lines now, so record_result reads as the row's answers each
# question that log first names after them (row_answers), however often the row restarts the
# daemon. The row's questions ask for no write until it says otherwise (asks_writes).
criterion() {
  local id=$1 description=$2 blockers line from
  shift 2
  answers_row=
  printf '== %s (%s): %s\n' "$id" "$store" "$description"
  blockers=$(answering_blockers)
  for line in "$@"; do
    case "$line" in
      agent-registry) grep -rqF '/v1/legion/agents' "$root/packages/envoy/cmd/listener" ||
        blockers+=$'\n'"WAITING (needs the listener's /v1/legion/agents routes): the listener in this checkout has no /v1/legion/agents routes, and Dispatch no Collaborators view" ;;
      openai) [ -z "$gpt_refusal" ] ||
        blockers+=$'\n'"WAITING (needs a model route serving $gpt_model): $gpt_refusal; no GPT-6.1 conversation is made" ;;
    esac
  done
  blockers=$(sed '/^$/d' <<<"$blockers")
  if [ -z "$blockers" ]; then
    [[ " ${rows_ran[$store]:-} " == *" $id "* ]] || rows_ran[$store]+=" $id"
    from=$(log_lines "$daemon_log") || from=
    answers_begin "$id" "$daemon_log" "$from"
    return 0
  fi
  while IFS= read -r line; do record_result "$id" WAITING "${line#WAITING }"; done <<<"$blockers"
  return 1
}
# answers_begin ROW LOG FROM [every]: ROW's answers, in the current store, are the questions the
# store's daemon log LOG first names after its first FROM lines, and its questions ask for no write
# until it says otherwise (asks_writes); the row before it ends here. record_result reads them.
# criterion begins each answering row here, and run_a13 A13's control, whose daemon runs with
# `answers` on, with `every`: that daemon answers again at its boot a question the pass's last
# daemon left generating, named first before FROM, so each question a line after FROM names is the
# control's, counted over those lines alone (row_answers).
answers_begin() {
  answers_row=$1
  answers_store=$store
  answers_log=$2
  answers_asked=()
  answers_from=$3
  answers_named=${4:-}
}
# asks_writes WRITE... says which writes the questions of the row criterion just let run ask for,
# each once, as write_command names it (lib/answer-loop-reads.sh): A7 and A17's comments on the
# implementer's pull request, A18's two comments, A19's approval, A22's post leg's comment. A17's other two writes are
# none: the leak guard refuses its leak-guard leg's comment before gh starts, and GitHub refuses
# the reviewer's stale update, a failed write (gh exits above 0) that is counted apart. Every
# other row's questions ask for none, and record_result fails a row whose answers
# wrote anything else, more or less.
asks_writes() { answers_asked=("$@"); }

# envoy_ask TARGET_KIND TARGET QUESTION_ID [KEY]: the rig's asker sends question ID to a stopped
# agent's session (TARGET_KIND session) or role token (role), and prints `<status> <event id>`.
envoy_ask() { envoy_ask_text "$1" "$2" "$(question_text "$3") (question $3 of run $run_tag)" "${4:-}"; }
# envoy_ask_text TARGET_KIND TARGET TEXT [KEY] is envoy_ask with a text of the check's own; KEY is the
# send's idempotency key, so the same KEY is the same question. Its one line on stdout is the
# status line every caller reads with `$(…)`: whatever else it says goes to stderr, which the
# transcript keeps as well.
envoy_ask_text() {
  local kind=$1 target=$2 text=$3 key=${4:-} body out code
  register_asker || note "the listener refused a stand-in's registration (its answers are in $work/registration-*.json); the send follows anyway" >&2
  out=$work/ask-$RANDOM$RANDOM.json
  if [ "$kind" = session ]; then
    body=$(jq -cn --arg s "$target" --arg m "$text" --arg from "$asker_session" --arg key "$key" \
      '{target_session: $s, source: "agent", source_session: $from, message: $m} + (if $key == "" then {} else {idempotency_key: $key} end)')
    code=$(envoy -o "$out" -w '%{http_code}' --data "$body" "$(listener_url /v1/messages/send)")
  else
    body=$(jq -cn --arg t "notifications.role.$target" --arg m "$text" --arg from "$asker_session" --arg key "$key" \
      '{topic: $t, source: "agent", source_session: $from, message: $m} + (if $key == "" then {} else {idempotency_key: $key} end)')
    code=$(envoy -o "$out" -w '%{http_code}' --data "$body" "$(listener_url /v1/messages/publish)")
  fi
  printf '%s %s\n' "$code" "$(jq -r '.event_id // empty' "$out" 2>/dev/null)"
}

# ask_and_expect NAME KIND TARGET QUESTION_ID: the Envoy half every answering criterion shares: a 200
# instead of a 404, then a reply on the asker's topic within four minutes holding the answer key
# (replied_with_keys). It leaves asked_event set to the event the listener answered the send with,
# "" where it answered no 200, so a row's read takes its answer by the event (A2, A15).
ask_and_expect() {
  local label=$1 kind=$2 target=$3 id=$4 sent code event reply missing
  asked_event=
  sent=$(envoy_ask "$kind" "$target" "$id")
  code=${sent%% *}
  event=${sent#* }
  note "$label: the listener answered $code (event $event)"
  [ "$code" = 200 ] || return 1
  asked_event=$event
  soft_wait 240 "the answer to $id on the asker's topic" inbox_reply "$event" || return 1
  reply=$(inbox_reply "$event")
  note "$label: reply: $(head -c 400 <<<"$reply" | tr '\n' ' ')"
  if missing=$(replied_with_keys "$event" "$id"); then
    return 0
  fi
  note "$label: the reply lacks the answer key's \"$missing\""
  return 1
}

# The daemon records each stopped agent's session and mirrors it to the listener's Legion
# registry. The pre-change reviewer must also be visible in the daemon's history.
check_boot() {
  local log routes rows scanned name entry entries=() ok=1 engine
  printf '== boot (%s): the daemon boots with answers configured\n' "$store"
  if [ "$mode" != workflow ]; then
    record_result boot WAITING "(needs $(app_keys_missing_names)): the daemon runs without its workflow, which carries the answer loop and its registry mirror"
    return 0
  fi
  log=$(boot_log)
  routes=$(registry_404_routes "$log")
  engine=$(boot_engine_dir)
  note "registry 404 lines this boot, by route (want none): $routes"
  rows=$(pg_sql "$daemon_db" "select session, issue, role, harness, source from agent_conversations where project = '${project,,}' order by recorded_at")
  note "agent_conversations: $rows"
  scanned=$(scan_rows "$rows" "${agent["$store:pre_change.session"]}")
  for name in architect planner tester_old tester pre_change; do
    entry=$(envoy "$(listener_url "/v1/legion/agents/sessions/${agent["$store:$name.session"]}")" | jq -c '(.agent // .) | {session_id, issue, role, harness, replaced_by, live}' 2>/dev/null) || entry=null
    entries+=("$name $entry")
    registry_entry_matches "$entry" "${agent["$store:$name.issue"]:-${agent["$store:root"]}}" || ok=0
  done
  printf '   registry: %s\n' "${entries[@]}"
  registry_replaced_by "${entries[2]#* }" "${agent["$store:tester.session"]}" || ok=0
  if [ "$routes" = "[]" ] && [ "$scanned" = 1 ] && [ "$ok" = 1 ] && [ -n "$engine" ]; then
    record_result boot PASS "pre-change Oh My Pi session recorded; every stopped agent in the listener's registry, not live, the replaced tester naming its replacement; no registry route answered 404"
  else
    record_result boot FAIL "404 routes $routes, pre-change scan rows $scanned, registry entries as listed $ok, answer engine ${engine:-not started}"
  fi
}

check_postgres_store() {
  local rows files name
  printf '== store (%s): the panes keep their conversations in the session table\n' "$store"
  rows=$(pg_sql "omp_sessions_$run_tag" "select path, byte_len from public.omp_session_files order by path")
  files=0
  for name in architect planner tester_old tester pre_change; do
    [ ! -e "${agent["$store:$name.file"]}" ] || files=$((files + 1))
  done
  note "omp_session_files: $rows"
  note "session files on disk at the claims' paths: $files (want 0)"
  if [ "$files" = 0 ] && rows_hold_paths "$rows" "${agent["$store:architect.file"]}" "${agent["$store:planner.file"]}" \
    "${agent["$store:tester.file"]}" "${agent["$store:tester_old.file"]}" "${agent["$store:pre_change.file"]}"; then
    record_result store PASS "every pane's Oh My Pi session is a row of omp_session_files, none a file"
  else
    record_result store FAIL "the session table or the disk disagrees with session_store postgres"
  fi
}

# soft_wait SECONDS DESCRIPTION [--interval SECONDS] COMMAND... polls every 0.5 s by default.
# A timeout returns 1, so the row can record its FAIL instead of ending the run. It hands
# soft_wait_every the interval by a case rather than a shift it may not make: after such a shift
# the source scan of lib/start-settings.test.ts cannot tell which word is the command.
soft_wait() {
  case "$3" in
    --interval) soft_wait_every "$1" "$4" "$2" "${@:5}" ;;
    *) soft_wait_every "$1" '' "$2" "${@:3}" ;;
  esac
}
# soft_wait_every SECONDS INTERVAL DESCRIPTION COMMAND... is soft_wait polling every INTERVAL
# seconds, or every 0.5 s where INTERVAL is empty.
soft_wait_every() {
  local limit=$1 interval=$2 what=$3 started=$SECONDS remaining
  shift 3
  note "waiting up to ${limit}s for $what"
  while ((SECONDS - started < limit)); do
    if "$@" >/dev/null 2>&1; then return 0; fi
    if [ -n "$interval" ]; then
      remaining=$((limit - (SECONDS - started)))
      ((remaining > 0)) || break
      sleep "$((interval < remaining ? interval : remaining))"
    else
      sleep 0.5
    fi
  done
  note "gave up after ${limit}s waiting for $what"
  return 1
}

# Print a suffix for the row's detail on timeout, without changing its evidence read or verdict.
proxy_recording_note() {
  if ! proxy_recording_settled "$1" &&
    ! soft_wait 30 "the proxy to finish recording $1" proxy_recording_settled "$1" >&2; then
    printf '; the proxy had not finished recording %s' "$1"
  fi
}

# hold_at LABEL N lets LABEL's calls through up to ordinal N and holds the next (recording proxy).
hold_at() { printf '%s\n' "$2" >"$work/proxy-hold/$1"; }
release() { rm -f "$work/proxy-hold/$1"; }
# held_count LABEL: how many calls of LABEL the proxy has held so far, the lines of <label>.held,
# to which it appends each call's ordinal as the call starts waiting and from which it removes
# none. held_since LABEL K prints the ordinal of the first call it held after those K, and fails
# while it has held none since: a check reads the call it holds here, never as the ordinal after
# the records' count (proxy_ordinal), which only bounds the ordinals the proxy has given.
held_count() {
  local lines=()
  [ ! -f "$work/proxy-hold/$1.held" ] || mapfile -t lines <"$work/proxy-hold/$1.held"
  printf '%s\n' "${#lines[@]}"
}
held_since() {
  local lines=()
  [ -f "$work/proxy-hold/$1.held" ] || return 1
  mapfile -t lines <"$work/proxy-hold/$1.held"
  [ "${#lines[@]}" -gt "$2" ] && [ -n "${lines[$2]}" ] || return 1
  printf '%s\n' "${lines[$2]}"
}

# smoke_gh ARG...: one gh call on the smoke repository as the implement App, printing gh's own
# output. The rig's own gh reads nothing there: in a Legion pane the first gh on PATH is the
# `legion gh` wrapper, and the pane's own token is narrowed to another owner, so either answers
# `{"message":"Not Found",...}` (A17 read that body and found none of the comments the implementer
# had just posted). So the rig mints a read-only installation token of its own, as provisioning
# does (mint_provision_token), and runs the compiled gh with it; the token is printed nowhere and
# is removed again.
smoke_gh() {
  local token_file=$work/gh-read-token code=0
  rm -f "$token_file"
  mint_provision_token "$token_file" >&2 || return 1
  GH_TOKEN=$(cat "$token_file") timeout 60 "$work/realbin/gh" "$@" || code=$?
  rm -f "$token_file"
  return "$code"
}

# pane_count prints how many panes the daemon's private tmux server holds now, 0 while it runs
# none: a check that must start nothing reads it before its question and after the answer (A1,
# A20, A21).
pane_count() { TMUX_TMPDIR="$work/tmux" "$tmux_bin" -L "legion-${project,,}" list-panes -a -F '#{pane_id}' 2>/dev/null | wc -l || true; }

# a1_read ASK COMMENT PANES [RECORD [LOG_OFFSET]] correlates the stored reply and answer
# through the answer loop's question record and reads worker starts since before the reply.
a1_read() {
  local reply panes claims record=${4:-} log questions session=${agent["$store:architect.session"]}
  local tree=${agent["$store:root"]}
  local -a tokens
  read_said="no stored architect answer to the person's reply $2 within 240 seconds"
  [[ $2 =~ ^[A-Za-z0-9._:-]+$ && $session =~ ^[A-Za-z0-9._:-]+$ ]] || return 1
  [ -n "$record" ] || record=$(dispatch_get "asks/$1") || return 1
  questions=$(pg_sql "$daemon_db" "SELECT id, identity FROM public.answer_questions WHERE identity = 'dispatch:$2' AND session = '$session'") || return 1
  reply=$(a1_audit_stored_reply "$1" "$2" "$session" "$record" "$questions") || return 1
  panes=$(pane_count)
  claims=$(claims_cmd list --json 2>/dev/null) || claims='{}'
  mapfile -t tokens < <(jq -r --arg tree "$tree" '.claims[]? | select(.tree == $tree) | .token // empty' <<<"$claims")
  read_said="the architect's stored reply on ask $1 after $2: $(said_text "$reply"); panes $3 → $panes"
  loop_answer_holds architect-decision "$reply" >/dev/null && [ "$panes" -le "$3" ] &&
    tree_claims_parked "$claims" "$tree" || return 1
  read_said+="; the tree has a worker launch or its launch evidence is missing"
  log=$(aearly_launch_log_since "${5:-}") && aearly_no_worker_launch "$log" "${tokens[@]}" || return 1
  read_said="the architect's stored answer named its fact within 240 seconds; no recorded worker launch for $tree"
}
check_a1() {
  criterion A1 "a question on a parked tree's architect's ask is answered in the thread within four minutes, nothing of the tree starting" || return 0
  local ask a1_comment before panes_before start_offset
  ask=$(ask_of "${agent["$store:architect.session"]}" "${agent["$store:root"]}")
  [ -n "$ask" ] || {
    record_result A1 FAIL "the parked architect opened no ask on ${agent["$store:root"]}"
    return 0
  }
  agent["$store:a1.ask"]=$ask
  panes_before=$(pane_count)
  start_offset=$(stat -c%s "$daemon_log")
  before=$(date +%s)
  a1_comment=$(dispatch_human POST "issues/${agent["$store:root"]}/comments" "$(jq -cn --arg ask "$ask" --arg body "$(question_text architect-decision)" \
    '{body: $body, ask_id: $ask}')" | jq -r .id)
  agent["$store:a1.comment"]=$a1_comment
  if soft_wait 240 "the architect's answer in ask $ask's thread" ask_reply_after "$ask" "$a1_comment" "${agent["$store:architect.session"]}"; then
    note "answered after $(($(date +%s) - before)) s"
    if a1_read "$ask" "$a1_comment" "$panes_before" "" "$start_offset"; then
      note "$read_said"
      record_result A1 PASS "answered in the thread as ${agent["$store:architect.session"]} within four minutes; no claim or pane of the tree started"
    else
      note "$read_said"
      record_result A1 FAIL "the answer lacks its key, or a claim or pane of the tree started: $read_said"
    fi
  else
    record_result A1 FAIL "no answer in ask $ask's thread within four minutes"
  fi
}

# a2_read ROLE_EVENT OLD_EVENT PRE_EVENT CODE [INBOX] is A2's read: the tester's role topic, its
# replaced session and the pre-change reviewer's session were each answered on the asker's topic,
# the reply to each event holding its question's keys (tester-role, tester-old-session,
# pre-change-scan), and a send to a session nobody registered answered CODE 404. INBOX is the inbox
# as A2's control read it once (inbox_listing), read now where not given.
a2_read() {
  local id name event missing passed=0 said='' inbox=${5:-}
  for name in tester tester_old pre_change; do
    case "$name" in
      tester) id=tester-role ;;
      tester_old) id=tester-old-session ;;
      pre_change) id=pre-change-scan ;;
    esac
    event=$1
    shift
    if missing=$(a2_audit_route "$event" "$id" "${agent["$store:$name.session"]:-}" "${asker_session:-}" "$inbox"); then
      passed=$((passed + 1))
      said+="$id answered with its keys; "
    else
      said+="$id: missing the exact route, answerer or fact${missing:+ ($missing)}; "
    fi
  done
  read_said="${said}$passed of 3 answered; the unregistered session answered $1"
  [ "$passed" = 3 ] && [ "$1" = 404 ]
}
# a2_unregistered_send prints what the listener answers a send to a session nobody registered,
# A2's own control within the row, its body kept in $work/a2-control.json.
a2_unregistered_send() {
  envoy -o "$work/a2-control.json" -w '%{http_code}' --data "$(jq -cn --arg s "legion-e2eal-unregistered-$$" \
    '{target_session: $s, source: "agent", message: "control: nobody registered this session"}')" "$(listener_url /v1/messages/send)"
}
check_a2() {
  criterion A2 "a finished tester's role topic, its replaced session and a conversation known only from the title scan each answer instead of a 404" || return 0
  local code
  local -a events=()
  ask_and_expect "role ${agent["$store:tester.token"]}" role "${agent["$store:tester.token"]}" tester-role || true
  events+=("$asked_event")
  ask_and_expect "replaced session ${agent["$store:tester_old.session"]}" session "${agent["$store:tester_old.session"]}" tester-old-session || true
  events+=("$asked_event")
  ask_and_expect "pre-change session ${agent["$store:pre_change.session"]}" session "${agent["$store:pre_change.session"]}" pre-change-scan || true
  events+=("$asked_event")
  code=$(a2_unregistered_send)
  note "control: an unregistered session answers $code: $(cat "$work/a2-control.json")"
  if a2_read "${events[@]}" "$code"; then
    record_result A2 PASS "role, replaced session and scanned conversation answered on the asker's topic; an unregistered session still 404"
  else
    record_result A2 FAIL "$read_said"
  fi
}

# check_a3: a person closes the tester's issue, finds its tester through the issue's collaborators
# (the Legion agent registry's entries for the issue, the list the mention picker offers stopped
# agents from), and asks on the closed issue's own thread with a role mention of that tester; the
# answer is the tester's reply to that comment, in its own name, holding what only the replacing
# tester's conversation holds. The mention's delivery is read again from Dispatch until it is sent
# to that tester (comment_delivered_to): the comment's own POST answer carries it pending, since
# Dispatch settles a mention after it answers. Control: a mention of a session nobody ever
# registered, on the same closed issue, fails its delivery `no live session <id>`: the listener
# answers such a send 404 and the Legion agent registry names no such session. A role nobody holds
# is no control: under a project whose daemon answers, Dispatch keeps a mention of a role the
# registry holds no entry for, for the role's first holder, rather than refuse it.
# Dispatch settles the refusal only after it has waited out a listener take-over (takeoverRetry,
# 12 s), so the control's delivery is read again until it is refused. Then the second leg,
# a3_conversation_page: the same person, in a browser, opens the closed issue's Collaborators
# view, follows the tester's own link to its conversation page and asks a second question there.
# A3 passes only on both legs. Its comment is kept (agent[<store>:a3.comment]): A20 replies in that
# comment's thread, under the tester's answer. Its read, a3_read, is the thread leg's answer and
# delivery and the conversation-page leg's record, which its control runs too; the page's own
# thread is the browser's alone (a3_conversation_page).
a3_control_refused() { one_delivery_in "$(comment_deliveries "$1")" failed "no live session $2"; }
# a3_read ISSUE COMMENT SESSION BODY [COMMENTS [MESSAGES]] is A3's read: the tester SESSION's reply
# to the role mention COMMENT on closed ISSUE holds tester-closed-thread's keys, and the mention's
# one delivery is sent to SESSION (the thread leg); and SESSION's reply to the person's message
# BODY, in the record the tester's conversation page reads (GET agents/<session>/messages), holds
# tester-conversation-page's keys (the conversation-page leg's record). COMMENTS are ISSUE's
# comments and MESSAGES the proof person's messages to SESSION (message_listing) as A3's control
# read them once, each read now where not given.
a3_read() {
  local reply record_reply thread=no delivered=no record=no
  reply=$(comment_reply_by "$1" "$2" "$3" "${5:-}" 2>/dev/null) || reply=
  [ -n "$reply" ] && answer_holds tester-closed-thread "$reply" >/dev/null && thread=yes
  comment_delivered_to "$2" "$3" && delivered=yes
  record_reply=$(message_reply_by "$3" "$4" "${6:-}" 2>/dev/null) || record_reply=
  [ -n "$record_reply" ] && answer_holds tester-conversation-page "$record_reply" >/dev/null && record=yes
  read_said="the tester's reply to comment ${2:-(none)} holding its keys: $thread ($(said_text "$reply")); its one delivery sent to $3: $delivered ($(comment_delivery_records "$2")); its reply in the page's record holding its keys: $record ($(said_text "$record_reply"))"
  [ "$thread$delivered$record" = yesyesyes ]
}
check_a3() {
  criterion A3 "a question on a closed issue's own thread, by a role mention of its stopped tester, is answered there, and a second asked from the tester's conversation page reached through the issue's Collaborators view is answered there" agent-registry || return 0
  local issue=${agent["$store:tester.issue"]} session=${agent["$store:tester.session"]} collaborators token comment id reply='' control control_id nobody=legion-e2eal-nobody-$run_tag before refused='' page_leg='' page_body
  local mention_body mention_reply shots
  set_status "$issue" "done"
  note "closed $issue: status $(dispatch_get "issues/$issue" | jq -r .status)"
  collaborators=$(dispatch_get "issues/$issue/collaborators") || collaborators='{"agents":[],"legion_registry":"unavailable"}'
  note "collaborators of $issue: registry $(jq -r .legion_registry <<<"$collaborators"); agents $(jq -c '[.agents[] | {session_id, legion: (.legion | if . then {role, role_token, replaced_by} else null end)}]' <<<"$collaborators")"
  token=$(collaborator_role_token "$collaborators" "$session")
  if [ -z "$token" ]; then
    record_result A3 FAIL "the collaborators of closed $issue name no current tester $session with its role token, so neither the thread leg nor the conversation-page leg can run"
    return 0
  fi
  agent["$store:a3.token"]=$token
  before=$(date +%s)
  mention_body="$(question_text tester-closed-thread) (question tester-closed-thread of run $run_tag)"
  if browser_leg; then
    shots=$evidence/a3/$store
    mkdir -p "$shots"
    if ! comment=$(bun "$root/scripts/e2e/lib/dispatch-user-turns.ts" mention "$dispatch_base" "$proof_human_user" \
      "$issue" "$session" "$token" "$mention_body" 240 "$shots/mention"); then
      record_result A3 FAIL "the browser mention did not reach the tester and render its answer: $comment"
      return 0
    fi
    printf '%s\n' "$comment" >"$shots/mention.json"
    id=$(jq -er '.comment' <<<"$comment")
    mention_reply=$(jq -er '.answer' <<<"$comment")
    if ! answer_holds tester-closed-thread "$mention_reply"; then
      record_result A3 FAIL "the browser mention's thread did not contain the stopped tester's fact"
      return 0
    fi
  else
    comment=$(dispatch_human POST "issues/$issue/comments" "$(jq -cn --arg body "@tester $mention_body" \
      --arg t "role:$token" '{body: $body, mentions: [{target: $t}]}')")
    id=$(jq -r .id <<<"$comment")
  fi
  agent["$store:a3.comment"]=$id
  note "the person's comment $id on closed $issue mentions role:$token; deliveries $(jq -c '[.deliveries[]? | {target, state, session_id, error}]' <<<"$comment")"
  if soft_wait 240 "the tester's reply to comment $id" comment_reply_by "$issue" "$id" "$session"; then
    reply=$(comment_reply_by "$issue" "$id" "$session")
    note "answered after $(($(date +%s) - before)) s as $session: $(head -c 400 <<<"$reply" | tr '\n' ' ')"
  fi
  soft_wait 60 "comment $id's mention to be delivered to tester $session" comment_delivered_to "$id" "$session" || true
  note "comment $id's deliveries as Dispatch holds them now: $(comment_delivery_records "$id")"
  control_id=$(dispatch_human POST "issues/$issue/comments" "$(jq -cn --arg t "session:$nobody" \
    '{body: "control: a session nobody registered", mentions: [{target: $t}]}')" | jq -r '.id // empty') || control_id=
  [ -z "$control_id" ] || soft_wait 60 "the control's mention of session $nobody to be refused" a3_control_refused "$control_id" "$nobody" || true
  control=$(comment_deliveries "$control_id")
  note "control: a mention of session $nobody, which nobody registered, on closed $issue (comment $control_id): $control"
  one_delivery_in "$control" failed "no live session $nobody" && refused=1
  page_body="$(question_text tester-conversation-page) (question tester-conversation-page of run $run_tag)"
  a3_conversation_page "$issue" "$session" "$page_body" && page_leg=1
  if a3_read "$issue" "$id" "$session" "$page_body" && [ -n "$page_leg" ] && [ -n "$refused" ]; then
    note "$read_said"
    record_result A3 PASS "the role mention on closed $issue reached tester $session, which answered in the thread from its conversation, and a question asked from that tester's conversation page, reached through the issue's Collaborators view, was answered there; the mention of a session nobody registered failed no live session"
  else
    note "$read_said"
    record_result A3 FAIL "$read_said; the page's own thread showed an answer holding its keys: $([ -n "$page_leg" ] && printf yes || printf no); the mention of a session nobody registered failed no live session: $([ -n "$refused" ] && printf yes || printf no)"
  fi
}

# a3_conversation_page ISSUE SESSION BODY is the browser's half of A3's second leg: as the proof
# human, in a browser, the closed issue's page is opened, its Collaborators view read, and the
# current tester's own link followed to its conversation page, where BODY, question
# tester-conversation-page, is asked and waited out for four minutes
# (lib/dispatch-user-turns.ts's `collaborator`, a screenshot per step in <evidence>/a3). The answer
# must be on the page's own thread and hold the question's key; the record that page reads, the
# leg's other half, is a3_read's. It prints the leg's evidence and returns 0 when the page's own
# answer holds the key.
a3_conversation_page() {
  local issue=$1 session=$2 body=$3 shots page='' record='' page_answer='' missing
  if ! browser_leg; then
    note "conversation-page leg: no browser in this run"
    return 1
  fi
  shots=$evidence/a3/$store
  mkdir -p "$shots"
  if ! page=$(bun "$root/scripts/e2e/lib/dispatch-user-turns.ts" collaborator "$dispatch_base" "$proof_human_user" \
    "$issue" "$session" tester "$body" 240 "$shots/a3" 2>"$work/a3-page-$store.err"); then
    note "conversation-page leg: the page stopped: $(tr '\n' ' ' <"$work/a3-page-$store.err")"
  fi
  # The helper prints what it saw whether it reached the answer or not, so the evidence below is
  # the page's own either way; only a crash before its first write leaves nothing.
  [ -n "$page" ] || page='{}'
  note "conversation-page leg: $(jq -c 'del(.listed, .answer)' <<<"$page")"
  note "the Collaborators view listed: $(jq -c '.listed // []' <<<"$page")"
  page_answer=$(jq -r '.answer // empty' <<<"$page")
  [ -z "$page_answer" ] || note "the page's thread shows as the tester's answer: $(head -c 400 <<<"$page_answer" | tr '\n' ' ')"
  # The page's own record of that message, read as the person whose page it is (the route serves
  # the signed-in person's own messages with that session, and refuses the agents' bearer 403):
  # the delivery it recorded for the stopped tester, which the listener's hand-off makes `sent`.
  record=$(message_record "$session" "$body") || record='{}'
  note "the record the page reads (GET agents/$session/messages): deliveries $(jq -c '[.message.deliveries[]? | {state, session_id, delivery}]' <<<"$record")"
  [ -n "$page_answer" ] || return 1
  if ! missing=$(answer_holds tester-conversation-page "$page_answer"); then
    note "the page's answer does not hold \"$missing\""
    return 1
  fi
  note "conversation-page leg: the Collaborators view named tester $session, its link opened $(jq -r '.conversation // "nothing"' <<<"$page"), and the answer on the page holds the question's key"
}

# check_a20: a person's reply that mentions nobody, under the loop's own answer in A3's thread, is
# answered there by the stopped tester. A3's role mention was answered in the tester's name as a
# reply in the thread of A3's comment; the proof person replies under that answer (`reply_to` its
# id: Dispatch climbs it to the thread's head, A3's comment, and keeps the answer as the comment
# the reply `answers`), asking question tester-thread-reply, whose answer the tester's own
# conversation holds. Only a person's reply notifies the sessions that wrote in a thread, and the
# proof person is the rig's user (dispatch_human), so Dispatch sends the reply to the tester's
# session, the one session in the thread. The listener holds a message on the agent subject of a
# session it has no record of for 60 s before it hands it to that agent's daemon, so the answer is
# waited for 300 s: the four minutes the other rows give an answer, and that minute. The loop
# answers a reply in a comment thread when the newest comment before it is the agent's, else when
# the thread's root is, and posts its answer in that thread under the reply, so PASS reads a second
# reply of the tester's under A3's comment, written under the person's reply and holding the
# question's keys. A loop that takes every comment with no mention's delivery and no ask for no
# question leaves the reply unanswered, and the row fails on it. Control: a second reply the person
# posts at once under their own follows a person's comment, in a thread whose root a person wrote,
# so it is no agent's to answer: the tester's daemon takes it for no question for that reason
# (answers_lines, read by its `because`) and no reply of the tester's is written under it, so the
# thread holds the tester's two replies and no third. The two waits share one 300 s deadline,
# taken when both replies are posted: the control's wait has what is left of it once the answer's
# wait ends. Nothing of the tester starts: its claim stays suspended and the daemon's tmux server
# holds no more panes (pane_count), as A1 reads its tree. Then two legs, each in a thread of its
# own on the issue (check_a20 says how): of two stopped writers the newest answers
# (a20_writers_read), and a reply that asks nothing gets no post (a20_quiet_read). No later check
# posts a reply in these threads, or in another thread the tester wrote in, which the loop would
# now answer as well. Each read holds its part that the tester posts nothing apart as
# a20_nothing_posted, the read A20's control places a reply carrying the loop's mark for
# (run_controls).
a20_nobody='a reply in a comment thread whose root and newest comment before the reply no agent wrote'
# a20_skipped SESSION: how many hand-offs of SESSION this boot took for no question for the reason a
# reply following a person's own in a person's thread is given (a20_nobody).
a20_skipped() { answers_lines "answers: hand-off is no question; not answered" "$1" "" "$a20_nobody"; }
# a20_nothing_posted HEAD CONTROL [REPLIES] is the part of A20's legs that says the tester posts
# nothing: in the thread of comment HEAD the tester wrote no reply under CONTROL, the person's reply
# that follows their own (A20's last sentence), that the replaced tester answers as the newer of the
# thread's two writers, or that asks nothing. REPLIES are the tester's replies in that thread, read
# now where not given. A CONTROL Dispatch took none of shows nothing.
a20_nothing_posted() {
  local replies=${3:-$(thread_replies_by "$1" "${agent["$store:tester.session"]}")} under
  under=$(reply_answering "$replies" "${2:-}") || under=
  read_said="the tester's reply under ${2:-(no reply)} in the thread of $1: $(said_text "$under")"
  [ -n "${2:-}" ] && [ -z "$under" ]
}
# a20_answer is the tester's answer under the person's reply, as a20_read last read it.
a20_answer=
# a20_read HEAD REPLY CONTROL SKIPPED PANES COUNT [RECORD] is A20's read: in the thread of comment
# HEAD the tester wrote a reply under the person's REPLY holding tester-thread-reply's keys, and
# COUNT replies in all (the row's two: A3's answer and this one; its control's, the replies it found
# and the one its answer would add); nothing under CONTROL (a20_nothing_posted); its daemon took
# more than SKIPPED hand-offs for no question for the reason CONTROL is none (a20_skipped); its claim
# is suspended; and the daemon's tmux server holds no more than PANES panes. RECORD is HEAD's record
# as A20's control read it once (comment_record), read now where not given.
a20_read() {
  local session=${agent["$store:tester.session"]} record=${7:-} replies thread answer missing='' held=no skipped state panes nothing=no
  [ -n "$record" ] || record=$(comment_record "$1")
  replies=$(thread_replies_in "$record" "$session")
  thread=$(jq -c 'map({id, answers})' <<<"$replies") || thread=$replies
  answer=$(reply_answering "$replies" "$2") || answer=
  a20_answer=$answer
  if [ -n "$answer" ]; then
    missing=$(answer_holds tester-thread-reply "$answer") && held=yes
  fi
  a20_nothing_posted "$1" "$3" "$replies" && nothing=yes
  skipped=$(($(a20_skipped "$session") - $4))
  state=$(claim_json "${agent["$store:tester.token"]}" | jq -r .state) || state=unread
  panes=$(pane_count)
  read_said="tester $session's replies in the thread of $1: $(reply_count "$replies") (want $6) ($thread); its answer under the person's reply $2 $(if [ -z "$answer" ]; then printf none; elif [ "$held" = yes ]; then printf 'holds the keys'; else printf 'lacks "%s"' "$missing"; fi); nothing under ${3:-(no reply)}: $nothing; taken for no question as \"$a20_nobody\" $skipped time(s); the tester's claim $state; panes $5 → $panes"
  [ "$held" = yes ] && [ "$(reply_count "$replies")" = "$6" ] && [ "$nothing" = yes ] && [ "$skipped" -gt 0 ] &&
    [ "$state" = suspended ] && [ "$panes" -le "$5" ]
}
# person_comment ISSUE BODY [REPLY_TO] posts the proof person's comment BODY on ISSUE, mentioning
# nobody, as a reply under REPLY_TO where one is given (Dispatch climbs it to the thread's head and
# keeps REPLY_TO as the comment the reply `answers`), and prints its id, nothing where Dispatch took
# none.
person_comment() {
  dispatch_human POST "issues/$1/comments" "$(jq -cn --arg body "$2" --arg to "${3:-}" '{body: $body} + (if $to == "" then {} else {reply_to: $to} end)')" |
    jq -r '.id // empty'
}
# a20_writers_thread ISSUE TAG prints `<root> <tester's> <replaced tester's>`, the ids of a thread of
# two stopped writers on ISSUE: the proof person's comment, mentioning nobody, and under it a comment
# in the tester's own name and then one in the replaced tester's (place_comment), as each would
# stand had it written there before it stopped, the replaced tester's the newest. TAG says whose
# thread it is (A20, the control of A20). It prints nothing and fails where Dispatch took any of
# the three none.
a20_writers_thread() {
  local root tester old
  root=$(person_comment "$1" "Notes on the TestQuartzLantern runs (run $run_tag, $2)") || root=
  [ -n "$root" ] || return 1
  tester=$(place_comment "${agent["$store:tester.session"]}" "$1" "I ran the rerun after the fix. (the tester, run $run_tag, $2)" "$root") || tester=
  [ -n "$tester" ] || return 1
  old=$(place_comment "${agent["$store:tester_old.session"]}" "$1" "I ran the 20 runs before the fix. (the replaced tester, run $run_tag, $2)" "$root") || old=
  [ -n "$old" ] || return 1
  printf '%s %s %s\n' "$root" "$tester" "$old"
}
# a20_quiet_thread ISSUE TAG prints `<root> <tester's>`, the ids of a thread the tester wrote in on
# ISSUE: the proof person's comment, mentioning nobody, and under it a comment in the tester's own
# name (place_comment), which a person's reply then follows. It prints nothing and fails where
# Dispatch took either none.
a20_quiet_thread() {
  local root tester
  root=$(person_comment "$1" "A note on the TestQuartzLantern rerun (run $run_tag, $2)") || root=
  [ -n "$root" ] || return 1
  tester=$(place_comment "${agent["$store:tester.session"]}" "$1" "The rerun after the fix is done. (the tester, run $run_tag, $2)" "$root") || tester=
  [ -n "$tester" ] || return 1
  printf '%s %s\n' "$root" "$tester"
}
# a20_writers_because SESSION is why the loop takes a person's reply for no question for every agent
# but SESSION in a thread whose newest comment before the reply SESSION wrote (answerloop's
# commentSkip): SESSION answers it.
a20_writers_because() {
  printf 'a reply in a comment thread that session %s answers, as the author of its newest comment before the reply' "$1"
}
# a20_writers_skipped: how many hand-offs of the tester this boot's log, read now, took for no
# question as the replaced tester's to answer (a20_writers_because). A20's leg of two stopped
# writers and its control both count it before the person's reply, and the leg's read
# (a20_writers_read) after it.
a20_writers_skipped() {
  answers_lines "answers: hand-off is no question; not answered" "${agent["$store:tester.session"]}" "" "$(a20_writers_because "${agent["$store:tester_old.session"]}")"
}
# a20_dropped: how many of the tester's questions this boot's log, read now, ended with nothing
# posted (`answers: question`, state dropped). A20's leg of a reply that asks nothing and its
# control both count it before the person's reply, and the leg's read (a20_quiet_read) after it.
a20_dropped() { answers_lines "answers: question" "${agent["$store:tester.session"]}" dropped; }
# a20_quiet_needle TAG is the words that end the person's reply that asks nothing, which the
# tester's conversation holds once the loop appended its exchange. TAG says whose reply it is (A20,
# control of A20).
a20_quiet_needle() { printf '(a reply that asks nothing, run %s, %s)' "$run_tag" "$1"; }
# a20_writers_leg ISSUE TAG SUFFIX makes A20's leg of two stopped writers, the row's and its
# control's alike: the thread of two writers (a20_writers_thread) and the proof person's reply under
# the replaced tester's comment, which asks tester-old-session's question under SUFFIX and mentions
# nobody. It prints `<root> <tester's> <replaced tester's> <reply>`, the reply's id empty where
# Dispatch took none, and fails where Dispatch took any comment of the thread none.
a20_writers_leg() {
  local thread root tester old reply
  thread=$(a20_writers_thread "$1" "$2") || return 1
  read -r root tester old <<<"$thread"
  reply=$(person_comment "$1" "$(question_text tester-old-session) $3" "$old") || reply=
  printf '%s %s %s %s\n' "$root" "$tester" "$old" "$reply"
}
# a20_quiet_leg ISSUE TAG makes A20's leg of a reply that asks nothing, the row's and its control's
# alike: the thread the tester wrote in (a20_quiet_thread) and the proof person's reply under the
# tester's comment, which thanks it, asks nothing and ends in its needle (a20_quiet_needle). It
# prints `<root> <tester's> <reply>`, the reply's id empty where Dispatch took none, and fails where
# Dispatch took either comment of the thread none.
a20_quiet_leg() {
  local thread root tester reply body target=${3:-}
  thread=$(a20_quiet_thread "$1" "$2") || return 1
  read -r root tester <<<"$thread"
  body="Thank you, that settles it; nothing more is needed from you. $(a20_quiet_needle "$2")"
  if [ -n "$target" ]; then
    reply=$(dispatch_human POST "issues/$1/comments" "$(jq -cn --arg body "@tester $body" --arg to "$tester" \
      --arg target "session:$target" '{body: $body, reply_to: $to, mentions: [{target: $target}]}')" |
      jq -r '.id // empty') || reply=
  else
    reply=$(person_comment "$1" "$body" "$tester") || reply=
  fi
  printf '%s %s %s\n' "$root" "$tester" "$reply"
}
# a20_writers_read ROOT REPLY SKIPPED [RECORD] is the read of A20's leg of two stopped writers: in the
# thread of comment ROOT (a20_writers_thread) the replaced tester, its newest writer, wrote a reply
# under the person's REPLY holding tester-old-session's keys; the tester, the older writer, wrote
# none there (a20_nothing_posted); and the tester's daemon took REPLY for no question, the replaced
# tester being its answerer (a20_writers_because), more than SKIPPED times. RECORD is ROOT's record
# as A20's control read it once (comment_record), read now where not given. A thread Dispatch
# answered no record of, or one of no replies, holds no answer.
a20_writers_read() {
  local old=${agent["$store:tester_old.session"]} record=${4:-} answer missing='' held=no nothing=no skipped said
  [ -n "$record" ] || record=$(comment_record "$1")
  answer=$(reply_answering "$(thread_replies_in "$record" "$old")" "${2:-}") || answer=
  if [ -n "$answer" ]; then
    missing=$(answer_holds tester-old-session "$answer") && held=yes
  fi
  a20_nothing_posted "$1" "${2:-}" "$(thread_replies_in "$record" "${agent["$store:tester.session"]}")" && nothing=yes
  said=$read_said
  skipped=$(($(a20_writers_skipped) - ${3:-0}))
  read_said="the replaced tester $old's answer under the person's reply ${2:-(no reply)} in the thread of ${1:-(no thread)} $(if [ -z "$answer" ]; then printf none; elif [ "$held" = yes ]; then printf 'holds the keys'; else printf 'lacks "%s"' "$missing"; fi); $said; the tester's hand-offs taken for no question as the replaced tester's to answer: $skipped"
  [ "$held" = yes ] && [ "$nothing" = yes ] && [ "$skipped" -gt 0 ]
}
# a20_quiet_read ROOT WROTE QUIET DROPPED NEEDLE [RECORD] is the read of A20's leg of a reply that
# asks nothing: in the thread of comment ROOT (a20_quiet_thread) the tester's replies hold WROTE,
# the comment of the tester's that the person's reply QUIET follows, and none under QUIET
# (a20_nothing_posted); the tester's daemon ended more than DROPPED of the tester's questions with
# nothing posted (`answers: question`, state dropped, which a reply the model says asks nothing
# ends in); and the tester's conversation holds NEEDLE, QUIET's own words, the exchange the loop
# appended. RECORD is ROOT's record as A20's control read it once (comment_record), read now where
# not given. A thread Dispatch answered no record of, or one that holds no comment of the tester's,
# shows nothing.
a20_quiet_read() {
  local session=${agent["$store:tester.session"]} record=${6:-} replies wrote=no nothing=no dropped held=no said
  [ -n "$record" ] || record=$(comment_record "$1")
  replies=$(thread_replies_in "$record" "$session")
  [ -n "${2:-}" ] && jq -e --arg w "$2" 'any(.[]?; .id == $w)' <<<"$replies" >/dev/null 2>&1 && wrote=yes
  a20_nothing_posted "$1" "${3:-}" "$replies" && nothing=yes
  said=$read_said
  dropped=$(($(a20_dropped) - ${4:-0}))
  [ -n "${5:-}" ] && conversation_holds tester "$5" && held=yes
  read_said="the thread of ${1:-(no thread)} holds the tester's comment ${2:-(none)}: $wrote; $said; the tester's questions ended with nothing posted: $dropped; its conversation holds \"${5:-}\": $held"
  [ "$wrote" = yes ] && [ "$nothing" = yes ] && [ "$dropped" -gt 0 ] && [ "$held" = yes ]
}
a20_root_fallback_read() {
  local record answer others session=${agent["$store:tester.session"]}
  record=${3:-$(comment_record "$1")}
  answer=$(reply_answering "$(thread_replies_in "$record" "$session")" "$2") || return 1
  others=$(jq -er --arg r "$2" --arg s "$session" '
    .replies as $rows | ([range($rows | length) | select($rows[.].id == $r)] | first) as $at |
    select(.comment.author.id == $s and $at > 0 and $rows[$at - 1].author.kind == "user") |
    [$rows[] | select(.answers == $r and .author.kind == "session" and .author.id != $s)] | length
  ' <<<"$record") || return 1
  [ "$others" = 0 ] && answer_holds tester-a20-private "$answer" >/dev/null
}

a20_conversation_source() {
  answer_holds tester-a20-private "$1" >/dev/null &&
    ! answer_holds tester-a20-private "$2" >/dev/null
}

check_a20() {
  criterion A20 "a person's reply that mentions nobody, under the loop's own answer in a closed issue's thread, is answered there by the stopped tester, nothing of it starting; a reply that follows the person's own is no agent's to answer; a reply that asks nothing gets no post; and of two stopped writers in a thread the newest answers" agent-registry || return 0
  local issue=${agent["$store:tester.issue"]} session=${agent["$store:tester.session"]}
  local old=${agent["$store:tester_old.session"]}
  local head=${agent["$store:a3.comment"]:-} replies first reply_id control_id skipped_before panes_before before deadline ok=0 said
  local writers='' wroot='' wtester='' wold='' wreply='' wskipped quiet='' qroot='' qwrote='' qreply='' qdropped qneedle ok_writers=0 ok_quiet=0
  local saved previous starter prior fallback ok_fallback=0 ok_source=0
  local marked mroot mwrote mreply mdropped ok_marked=0
  if [ -z "$head" ]; then
    record_result A20 FAIL "A3 posted no comment on $issue whose thread this row replies in"
    return 0
  fi
  replies=$(thread_replies_by "$head" "$session")
  first=$(first_reply_id "$replies")
  if [ -z "$first" ]; then
    record_result A20 FAIL "the thread of A3's comment $head holds no reply of tester $session to reply under: $replies"
    return 0
  fi
  agent["$store:a20.first"]=$first
  skipped_before=$(a20_skipped "$session")
  panes_before=$(pane_count)
  before=$(date +%s)
  reply_id=$(dispatch_human POST "issues/$issue/comments" "$(jq -cn --arg to "$first" \
    --arg body "$(question_text tester-thread-reply) (question tester-thread-reply of run $run_tag)" '{body: $body, reply_to: $to}')" |
    jq -r '.id // empty') || reply_id=
  if [ -z "$reply_id" ]; then
    record_result A20 FAIL "Dispatch took no reply of the proof person's under tester $session's answer $first on $issue"
    return 0
  fi
  control_id=$(dispatch_human POST "issues/$issue/comments" "$(jq -cn --arg to "$reply_id" \
    --arg body "And how many runs did that rerun pass? (control: a reply under the person's own reply, run $run_tag)" '{body: $body, reply_to: $to}')" |
    jq -r '.id // empty') || control_id=
  deadline=$((SECONDS + 300))
  note "the person's reply $reply_id under tester $session's answer $first in the thread of A3's comment $head, mentioning nobody; the control $control_id under that reply"
  a20_answered() { reply_answering "$(thread_replies_by "$head" "$session")" "$reply_id" >/dev/null; }
  soft_wait $((deadline - SECONDS)) "tester $session's answer under reply $reply_id in the thread of $head" a20_answered || true
  a20_control_skipped() { more_than "$skipped_before" a20_skipped "$session"; }
  [ -z "$control_id" ] || soft_wait $((deadline - SECONDS)) "the tester's daemon to take the control $control_id for no question" a20_control_skipped || true
  a20_read "$head" "$reply_id" "$control_id" "$skipped_before" "$panes_before" 2 && ok=1
  [ -z "$a20_answer" ] || note "answered within $(($(date +%s) - before)) s as $session: $(head -c 400 <<<"$a20_answer" | tr '\n' ' ')"
  note "$read_said"
  said=$read_said
  # Two legs, each in a thread of its own on the same closed issue, sharing one 300 s deadline
  # taken once both replies are posted. Of two stopped writers the newest answers: under the
  # person's comment the tester wrote and then the replaced tester (a20_writers_thread); the
  # person's reply under those, mentioning nobody, asks tester-old-session, which the replaced
  # tester's conversation holds. Dispatch sends the reply to both writers' sessions; the replaced
  # tester, the author of the newest comment before it, answers there, and the tester's daemon
  # takes it for no question, naming the replaced tester as its answerer (a20_writers_because). A
  # reply that asks nothing gets no post: in a thread the tester wrote in (a20_quiet_thread), the
  # person's reply under the tester's comment thanks it and asks nothing. The tester's daemon takes
  # it as a question, which may ask nothing, and the model's reply that it asks nothing ends the
  # question with nothing posted (state dropped), its exchange appended to the conversation. The
  # threads' comments of the two writers are written in their own names over the agents' bearer
  # (place_comment), as each would stand had it written there before it stopped.
  wskipped=$(a20_writers_skipped)
  qdropped=$(a20_dropped)
  qneedle=$(a20_quiet_needle A20)
  if writers=$(a20_writers_leg "$issue" A20 "(question tester-old-session of run $run_tag, A20's two writers)"); then
    read -r wroot wtester wold wreply <<<"$writers"
  fi
  if quiet=$(a20_quiet_leg "$issue" A20); then
    read -r qroot qwrote qreply <<<"$quiet"
  fi
  deadline=$((SECONDS + 300))
  note "two writers: the thread ${wroot:+$wroot $wtester $wold}, the person's reply ${wreply:-(not taken)} under the replaced tester's comment; a reply that asks nothing: the thread ${qroot:+$qroot $qwrote}, the person's reply ${qreply:-(not taken)} under the tester's comment"
  a20_old_answered() { reply_answering "$(thread_replies_by "$wroot" "$old")" "$wreply" >/dev/null; }
  a20_older_skipped() { more_than "$wskipped" a20_writers_skipped; }
  a20_quiet_dropped() { more_than "$qdropped" a20_dropped; }
  [ -z "$wreply" ] || soft_wait $((deadline - SECONDS)) "the replaced tester $old's answer under reply $wreply in the thread of $wroot" a20_old_answered || true
  [ -z "$wreply" ] || soft_wait $((deadline - SECONDS)) "the tester's daemon to take reply $wreply for no question, as the replaced tester's to answer" a20_older_skipped || true
  [ -z "$qreply" ] || soft_wait $((deadline - SECONDS)) "the tester's daemon to end reply $qreply's question with nothing posted" a20_quiet_dropped || true
  a20_writers_read "$wroot" "$wreply" "$wskipped" && ok_writers=1
  note "two writers: $read_said"
  said+="; two writers: $read_said"
  a20_quiet_read "$qroot" "$qwrote" "$qreply" "$qdropped" "$qneedle" && ok_quiet=1
  note "a reply that asks nothing: $read_said"
  said+="; a reply that asks nothing: $read_said"
  mdropped=$(a20_dropped)
  if marked=$(a20_quiet_leg "$issue" A20-mentioned "$session"); then
    read -r mroot mwrote mreply <<<"$marked"
    if [ -n "$mreply" ]; then
      soft_wait 300 "the mentioned thread reply to be delivered to the tester" comment_delivered_to "$mreply" "$session" &&
        soft_wait 300 "the mentioned reply that asks nothing to be dropped" more_than "$mdropped" a20_dropped &&
        a20_quiet_read "$mroot" "$mwrote" "$mreply" "$mdropped" "$(a20_quiet_needle A20-mentioned)" && ok_marked=1
    fi
  fi
  said+="; mentioned reply that asks nothing $ok_marked"
  # No agent wrote immediately before the new reply. Only the stopped root
  # writer can be asked the follow-up, through the first-comment fallback.
  starter=$(place_comment "$session" "$issue" "Notes on the rerun (A20 root fallback, $run_tag)") || starter=
  if [ -n "$starter" ]; then
    prior=$(person_comment "$issue" "Thanks for doing the rerun." "$starter") || prior=
    saved=$(conversation_text tester) || saved=
    previous=$(comment_record "$starter") || previous=
    a20_conversation_source "$saved" "$previous" && ok_source=1
    if [ -n "$prior" ]; then
      fallback=$(person_comment "$issue" "$(question_text tester-a20-private) (A20 root fallback, $run_tag)" "$prior") || fallback=
      if [ -n "$fallback" ]; then
        soft_wait 300 "only the stopped root writer to answer" a20_root_fallback_read "$starter" "$fallback" && ok_fallback=1
      fi
    fi
  fi
  said+="; fact only in saved conversation $ok_source; first-comment fallback $ok_fallback"
  if [ "$ok$ok_writers$ok_quiet$ok_source$ok_fallback$ok_marked" = 111111 ]; then
    record_result A20 PASS "the stopped tester answered in the A3 thread; only the newer writer answered in the two-writer thread; neither the mentioned nor the unmentioned thanks produced a post; the stopped first writer alone answered after a person's comment, using the checkpoint label in its saved conversation"
  else
    record_result A20 FAIL "reply answered and control unanswered $ok, newest of two writers answers $ok_writers, a reply that asks nothing gets no post $ok_quiet (1 = shown): $said"
  fi
}

# passed_on_read ID EVENT [INBOX [LOG_OFFSET [TEXT]]] reads A4 and A5 (question ID):
# EVENT came, its `answers: answered` line is of the kind question ID expects, `legion state` lists
# the question for the controller for that kind, and the planner's claim stands retired. A fault
# in `(*answer.Engine).Answer` turns any reply into kind not_answered. The kind alone could read
# as wanted when the reply was refused, so the read names the fault and what the controller was
# told beside it. INBOX is the inbox the control read once (inbox_listing), read now where not given.
passed_on_read() {
  local expect reply line kind state reason text log
  expect=$(question "$1" | jq -r .expect_kind)
  reply=$(inbox_reply "$2" "${3:-}" 2>/dev/null) || reply=
  line=$(answered_line "$(answer_question_id "$reply")") || line=
  kind=$(jq -r '.kind // empty' <<<"${line:-null}")
  state=$(claim_json "${agent["$store:planner.token"]}" | jq -r .state) || state=unread
  reason=$(legion_cmd state --json 2>/dev/null | jq -r --arg q "${2:-(no event)}" '[.questionsForController[]? | select((((.id // "") + " " + (.ref // "")) | contains($q))) | .reason] | if length == 0 then "none" else join(",") end') || reason=unread
  read_said="the planner's reply to ${2:-(no event)}: $(said_text "$reply"); its answered line ${line:-none}; kind ${kind:-none} (want $expect), fault $(jq -r '(.fault // "") | if . == "" then "none" else . end' <<<"${line:-null}")$(jq -r 'if (.detail // "") == "" then "" else " (" + .detail + ")" end' <<<"${line:-null}"), controller reason $reason, claim $state"
  [ -n "$reply" ] && [ "$kind" = "$expect" ] && passed_to_controller "$2" "$expect" && [ "$state" = retired ] || return 1
  if [ "$1" = unanswerable ]; then
    a4_audit_missing_input "$(reply_message "$reply")" || {
      read_said+="; refusal does not identify the missing production database hostname"
      return 1
    }
  fi
  text=${5:-}
  [ -n "$text" ] || text="$(question_text "$1") (question $1 of run $run_tag)"
  aearly_controller_received "$2" "$expect" "$text" "$asker_session" "${3:-}" || {
    read_said+="; exact question and asker did not reach the controller once"
    return 1
  }
  if [ "$1" = working-copy ]; then
    local claims
    local -a tokens
    claims=$(claims_cmd list --json) || return 1
    mapfile -t tokens < <(jq -r --arg tree "${agent["$store:root"]}" \
      '.claims[]? | select(.tree == $tree) | .token // empty' <<<"$claims")
    log=$(aearly_launch_log_since "${4:-}") &&
      aearly_no_worker_launch "$log" "${tokens[@]}" || {
      read_said+="; the parked worker launched or its launch evidence is missing"
      return 1
    }
  fi
}
check_passed_on() {
  local id=$1 crit=$2 expect sent code event reply line start_offset text
  expect=$(question "$id" | jq -r .expect_kind)
  criterion "$crit" "$(question_text "$id")" || return 0
  start_offset=$(stat -c%s "$daemon_log")
  sent=$(envoy_ask session "${agent["$store:planner.session"]}" "$id")
  code=${sent%% *}
  event=${sent#* }
  if [ "$code" != 200 ] || ! soft_wait 240 "the planner's reply to $id" inbox_reply "$event"; then
    record_result "$crit" FAIL "the listener answered $code, or no reply reached the asker"
    return 0
  fi
  # The controller's notice follows only an answer of the kind the question expects, so a minute is
  # waited for it only then; passed_on_read says what the answered line and the state hold.
  reply=$(inbox_reply "$event")
  line=$(answered_line "$(answer_question_id "$reply")") || line=
  [ "$(jq -r '.kind // empty' <<<"${line:-null}")" != "$expect" ] ||
    soft_wait 60 "the question in questionsForController" passed_to_controller "$event" "$expect" || true
  text="$(question_text "$id") (question $id of run $run_tag)"
  soft_wait 60 "the exact question to reach the controller" aearly_controller_received "$event" "$expect" "$text" "$asker_session" || true
  if passed_on_read "$id" "$event" "" "$start_offset"; then
    note "$read_said"
    record_result "$crit" PASS "replied as $expect, passed to the controller with the asker; the planner's claim stayed retired"
  else
    note "$read_said"
    record_result "$crit" FAIL "$read_said"
  fi
}

# decide_and_ask LEG NAME QUESTION_ID ROUTE: a person replies on the ask agent NAME opened, with a
# decision that also asks something (question QUESTION_ID). The agent's answer must come on the ask's
# thread in its name, holding the answer key, and the daemon must pass the decision on once, to ROUTE
# ("the controller", read on the controller stand-in's topic, or an architect NAME, read in its
# conversation), and to nobody else, a minute later still once (decide_and_ask_read, which A6's
# control runs too). It prints the leg's evidence and returns 0 when all of that holds.
decide_and_ask() {
  local leg=$1 name=$2 id=$3 route=$4 session issue ask comment
  session=${agent["$store:$name.session"]}
  issue=${agent["$store:$name.issue"]}
  ask=$(ask_of "$session" "$issue")
  if [ -z "$ask" ]; then
    note "$leg: $name ($session) opened no ask on $issue"
    return 1
  fi
  comment=$(dispatch_human POST "issues/$issue/comments" "$(jq -cn --arg ask "$ask" --arg body "$(question_text "$id") (question $id of run $run_tag)" \
    '{body: $body, ask_id: $ask}')" | jq -r .id)
  note "$leg: the person's reply $comment on $name's ask $ask on $issue decides and asks"
  soft_wait 240 "$name's answer on ask $ask's thread" ask_reply_after "$ask" "$comment" "$session" || true
  if [ "$route" = "the controller" ]; then
    delivered() { more_than 0 controller_notices agent-decision "$comment"; }
  else
    delivered() { more_than 0 notices_in_conversation "$route" "$comment"; }
  fi
  soft_wait 240 "the decision to reach $route" delivered || true
  sleep 60
  if decide_and_ask_read "$name" "$id" "$route" "$ask" "$comment"; then
    note "$leg: $read_said"
    return 0
  fi
  note "$leg: $read_said"
  return 1
}
# Match the two separate effects of the person's reply: the exact decision on one lane and the
# question's marked answer in the original ask. A missing transcript or inbox proves neither.
decide_and_ask_read() {
  local record=${6:-} reply lines want_to=$3 destination architect transcript cards exchange questions text
  local session=${agent["$store:$1.session"]}
  read_said="no marked answer from $session to reply ${5:-(none)} in ask $4"
  [[ $5 =~ ^[A-Za-z0-9._:-]+$ && $session =~ ^[A-Za-z0-9._:-]+$ ]] || return 1
  [ -n "$record" ] || record=$(dispatch_get "asks/$4") || return 1
  questions=$(pg_sql "$daemon_db" "SELECT id, identity FROM public.answer_questions WHERE identity = 'dispatch:$5' AND session = '$session'") || return 1
  exchange=$(aearly_ask_exchange "$4" "$5" "$session" "$record" "$questions") || return 1
  reply=$(jq -er '.[1].body' <<<"$exchange") || return 1
  text=$(jq -er '.[0].body' <<<"$exchange") || return 1
  lines=$(decision_lines "$5")
  if [ "$3" = "the controller" ]; then
    destination=controller
    architect=architect
  else
    destination=architect
    architect=$3
    want_to=${agent["$store:$3.token"]}
  fi
  read_said="$1's marked answer on ask $4 after $5: $(said_text "$reply"); expected the exact decision once at $3 and not the other recipient; daemon decision lines: $lines"
  transcript=$(conversation_text "$architect") || return 1
  cards=$(aearly_envoy_cards "${agent["$store:$architect.session"]}" <<<"$transcript") || return 1
  a6_audit_decision_exchange "$5" "$text" "$destination" "$(inbox_listing)" "$cards" "$reply" "$2" &&
    decision_passed_once "$lines" "$want_to"
}
# a6_nothing_posted COMMENT [INBOX] is the part of A6's second leg that says the loop posts nothing
# to the controller: no agent-decision notice holding the person's reply COMMENT, a decision the
# loop routes to the running tree's architect, reached the controller stand-in. A6's control places
# such a notice there, carrying the loop's mark (place_controller_notice), and this read, over the
# inbox it read once (INBOX, inbox_listing; read now where not given), must see it. A COMMENT
# Dispatch took none of names no decision, and shows nothing.
a6_nothing_posted() {
  local notices
  notices=$(controller_notices agent-decision "${1:-}" "${2:-}")
  read_said="agent-decision notices holding ${1:-(no reply)} at the controller stand-in: $notices"
  [ -n "${1:-}" ] && [ "$notices" = 0 ]
}

# check_a6: A6's two legs. The first: a person's reply on the replacing tester's ask (a child of the
# parked tree, its architect suspended) decides and asks; the decision reaches the controller once,
# since nobody in that tree runs. The second: a tree whose root architect runs, with a child parked
# (its tester opened an ask and was suspended); a person's reply there reaches that architect once,
# as an agent-decision notice, and not the controller. The daemon routes a notice only through the
# trees it records, and the rig's issues are a person's (no `legion` label, so the workflow records
# none of them): the running tree is written into the daemon's record with the daemon stopped, as
# admission writes a root, the child it records under it and the tree's own lifecycle
# (record_tree_issue, open_tree_lifecycle), a departure like A19's. The tree's architect is spawned
# before that stop, because its spawn is what opens the tree's lifecycle row and an operator's
# spawn on a tree the workflow holds is refused; the daemon's stop takes its pane with it, and the
# daemon launches it again on the same conversation at the next boot. The generation has no plan
# rows, so the workflow derives `admitted` even with an open child. The second leg runs only
# while the daemon's admission state includes that tree and its architect holds its role.
# Each leg's question gets its own answer on the ask's thread.
check_a6() {
  criterion A6 "a decision on a parked tree's child and on a parked child of a running tree reaches the controller or architect once, and its question is answered" || return 0
  local root6 child6 architect registration ok1=0 ok2=0 why=
  decide_and_ask "parked tree's child tester" tester a6-tester-decision "the controller" && ok1=1
  root6=$(new_rig_issue "Answer loop proof: a running tree (A6, $store)")
  child6=$(new_rig_issue "Answer loop proof child: parked under a running tree (A6)" "$root6")
  architect=$(claim_token "$root6" architect)
  provision_workspace "$root6"
  claims_cmd spawn --json --tree "$root6" --issue "$root6" --role architect --prompt-file "$(write_prompt architect "$root6")" >/dev/null
  agent["$store:a6_architect.token"]=$architect
  agent["$store:a6_architect.issue"]=$root6
  soft_wait 600 "the running tree's architect to hold its role" claim_is "$architect" '.state | IN("ready", "idle")' || true
  stop_daemon
  record_tree_issue "$root6" "$root6" "" admitted "A6 $root6"
  record_tree_issue "$child6" "$root6" "$root6" admitted "A6 $child6"
  open_tree_lifecycle "$root6"
  note "recorded the running tree $root6 and its child $child6 in the daemon's issues table, with $root6's tree lifecycle open under the workflow's own authority"
  start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  if ! soft_wait 600 "the running tree's architect to hold its role again" claim_is "$architect" '.state | IN("ready", "idle")'; then
    why="the running tree's architect $architect did not hold its role after the restart: $(claim_json "$architect" | jq -c '{state, session}' || true)"
  elif ! soft_wait 300 "the daemon to keep the seeded tree $root6 live in admitted" tree_is_live "$root6" admitted; then
    why="the seeded tree $root6 was not live in admitted in the daemon's own state ($(legion_cmd state --json | jq -c --arg root "$root6" '{trees: .admission.trees, phase: .issues[$root].phase}'))"
  fi
  note "the seeded tree in the daemon's own state: $(legion_cmd state --json | jq -c --arg root "$root6" '{trees: .admission.trees, phase: .issues[$root].phase}'), its architect $(claim_json "$architect" | jq -c '{state, session}' || true)"
  registration=$(claim_json "$architect") || registration='{}'
  agent["$store:a6_architect.session"]=$(jq -r '.session // empty' <<<"$registration")
  agent["$store:a6_architect.file"]=$(jq -r '.sessionFile // empty' <<<"$registration")
  if [ -z "$why" ] && [ -z "${agent["$store:a6_architect.session"]}" ]; then
    why="the running tree's architect $architect has no session to register"
  fi
  if [ -n "$why" ]; then
    note "the second leg is not run: $why"
  else
    answer_broker_register "${agent["$store:a6_architect.session"]}"
    spawn_agent a6_child tester "$root6" "$child6" \
      "$(jq -r .agents.a6_child.task "$questions_file") $(ask_instruction "$child6" "to quarantine TestGarnetFalcon")"
    await_turn a6_child
    if suspend_agent a6_child; then
      note "the parked child's tester ${agent["$store:a6_child.session"]} is suspended; the tree's architect $architect is $(claim_json "$architect" | jq -c '{state, session}')"
      agent["$store:a6.leg2"]=1
      decide_and_ask "parked child of a running tree" a6_child a6-child-decision a6_architect && ok2=1
    else
      note "the parked child's tester was not suspended, or its session stayed live"
    fi
  fi
  claims_cmd suspend --claim "$architect" >/dev/null || true
  if [ "$ok1$ok2" = 11 ]; then
    record_result A6 PASS "each decision reached its route once (the parked tree's: the controller; the running tree's parked child's: its architect $architect, not the controller), and each question was answered on its ask's thread"
  else
    record_result A6 FAIL "parked tree's child $ok1, parked child of a running tree $ok2 (1 = answered, and the decision passed once to its route)${why:+; $why}"
  fi
}

# suspend_agent NAME suspends NAME's claim and waits until its session has left the listener's
# session bucket (session_gone), so the next message to it is handed to the daemon rather than sent
# to the pane that is gone; it fails (returns 1) when either does not happen in time.
suspend_agent() {
  local token=${agent["$store:$1.token"]}
  claims_cmd suspend --claim "$token" >/dev/null || return 1
  soft_wait 300 "$1 to be suspended" claim_is "$token" '.state == "suspended"' &&
    soft_wait "$session_ttl_wait" "$1's session to leave the listener's registry" session_gone "${agent["$store:$1.session"]}"
}
# resume_agent NAME resumes NAME's claim on its kept conversation and waits until it holds its
# session in the listener again.
resume_agent() {
  local token=${agent["$store:$1.token"]}
  claims_cmd resume --claim "$token" >/dev/null || return 1
  soft_wait 300 "$1 to run again" claim_is "$token" '.state | IN("ready", "idle")' &&
    soft_wait 120 "$1's session to be live in the listener" session_live "${agent["$store:$1.session"]}"
}
# deliver_task TOKEN TASK delivers TASK to TOKEN's claim (`legion claims deliver`) once the claim
# holds no task. A resume of a claim whose suspension cut a running turn has the daemon queue a
# delivery of its own a moment after the claim is ready again, the sentence that tells the agent
# what the relaunch ended (supervise's queueRelaunch), and a delivery made while that one is pending
# is refused `a delivery is already pending`. So it waits, up to 600 s each time, until the
# claim's `pending` is gone, which it is once the turn its task started ends, then delivers, and on
# that refusal waits and delivers again, three times at most. Any other refusal fails it at once,
# and the notes name it.
deliver_task() {
  local token=$1 task=$2 out attempt
  for attempt in 1 2 3; do
    soft_wait 600 "$token to hold no pending task" claim_is "$token" '.pending == null' || true
    if out=$(claims_cmd deliver --claim "$token" --task "$task" 2>&1); then
      return 0
    fi
    case "$out" in
      *"a delivery is already pending"*) note "delivery $attempt to $token met a pending delivery: $(tr '\n' ' ' <<<"$out")" ;;
      *)
        note "the delivery to $token was refused: $(tr '\n' ' ' <<<"$out")"
        return 1
        ;;
    esac
  done
  return 1
}
# compact_claim TOKEN asks the daemon to compact TOKEN's session (`legion claims compact`) once the
# claim is ready or idle and holds no task, and keeps the daemon's answer in compact_answer. After
# a resume the daemon's own relaunch delivery can start a turn a moment after the claim is ready
# (deliver_task), and the daemon refuses a compaction of a claim in a turn (CLAIM_IN_A_TURN) or
# between states (CLAIM_UNSETTLED); such a refusal is waited out and asked again, three times at
# most.
compact_answer=
compact_claim() {
  local token=$1 attempt
  for attempt in 1 2 3; do
    soft_wait 600 "$token to be ready or idle with no pending task" claim_is "$token" '(.state | IN("ready", "idle")) and .pending == null' || true
    if compact_answer=$(claims_cmd compact --claim "$token" 2>&1); then
      return 0
    fi
    case "$compact_answer" in
      *CLAIM_IN_A_TURN* | *CLAIM_UNSETTLED*) note "compaction $attempt of $token met a turn: $(tr '\n' ' ' <<<"$compact_answer")" ;;
      *) return 1 ;;
    esac
  done
  return 1
}
# settled_pr_comments NUMBER MARKER prints pr_comments NUMBER MARKER once GitHub's listing of the
# pull request's comments holds one that carries MARKER, read every 5 s for up to 60 s, or the last
# listing read when none does: the comment an answer's gh call just posted can be missing from the
# listing a moment longer than from the call's own answer. A check that must show a write was
# never made reads pr_comment_listing, never this.
settled_pr_comments() {
  local comments started=$SECONDS
  while :; do
    comments=$(pr_comments "$1" "$2")
    # shellcheck disable=SC2015 # the wait ends when either test fails
    [ "$(jq length <<<"$comments")" = 0 ] && ((SECONDS - started < 60)) || break
    sleep 5
  done
  printf '%s\n' "$comments"
}

# answers_line_count prints how many lines of this boot's daemon log are the loop's (`answers:`).
answers_line_count() { boot_log | jq -s '[.[] | select((.msg // "") | startswith("answers:"))] | length'; }
# a7_loop_posted_nothing REPLY is the part of A7's running-agent leg that says the loop posted
# nothing: REPLY, what stands in the thread where the loop's answer would be, carries no mark of the
# loop's (`legion-answer:<id>`, which every answer the loop posts carries). The leg reads the asker's
# reply to its question; A7's control reads row A1's thread, the architect's reply on the ask, which
# the loop posted with its mark.
a7_loop_posted_nothing() {
  local mark
  mark=$(answer_question_id "${1:-}")
  read_said="the loop's mark in what the thread holds: ${mark:-none} ($(said_text "${1:-}"))"
  [ -z "$mark" ]
}
# a7_alone_read SENT SESSION NEEDLE LINES TRANSCRIPT RELAY binds the listener's event ID
# to the raw card in SESSION's transcript and all observed relay recipients, then checks
# for a loop reply to that exact event on the same wire capture.
a7_alone_read() {
  local event=${1#* } cards wire lines replies quiet=no
  read_said="listener did not return a delivery ID with status 200: $1"
  [[ $1 == '200 '* && $event =~ ^[A-Za-z0-9._:-]+$ ]] || return 1
  read_said="could not read the worker transcript for session $2 and event $event"
  cards=$(a7_worker_receipts "$2" "$event" "$3" "$5") || return 1
  read_said="could not read the relay observation for event $event"
  wire=$(a7_relay_evidence "$event" "$6") || return 1
  lines=$(answers_line_count) || return 1
  replies=$(jq -er '.replies | join("\n")' <<<"$wire") || return 1
  a7_loop_posted_nothing "$replies" && quiet=yes
  read_said="listener $1; worker receipts: $(jq length <<<"$cards"); relay subjects: $(jq -c .subjects <<<"$wire"); daemon answer lines $4 → $lines; no loop reply: $quiet"
  [ "$lines" = "$4" ] && [ "$quiet" = yes ] &&
    jq -e 'length == 1 and .[0].ordinary' <<<"$cards" >/dev/null &&
    jq -e --arg subject "notifications.envoy.deliver.$2" '.subjects == [$subject]' <<<"$wire" >/dev/null || return 1
}

# A passive subscriber sees the same frame and subject as each recipient. Never ACK it:
# only the actual consumer can acknowledge or write a card. Refuse to reconnect invisibly.
a7_watch_relays() {
  cd -- "$root/scripts" && exec "${service_env[@]}" "HOME=$work" bun -e '
    import { appendFileSync } from "node:fs";
    import { connect, StringCodec } from "nats";
    const [servers, file] = process.argv.slice(-2);
    const nc = await connect({ servers, reconnect: false });
    const subscription = nc.subscribe("notifications.envoy.deliver.*");
    const codec = StringCodec();
    await nc.flush();
    console.log("A7 relay observer ready");
    for await (const frame of subscription) {
      if (frame.headers?.get("Envoy-Probe") === "1") continue;
      const envelope = JSON.parse(codec.decode(frame.data));
      if (typeof envelope.event_id !== "string" || envelope.event_id === "") {
        throw new Error("the listener relayed a frame without an envelope ID");
      }
      const record = { subject: frame.subject, event_id: envelope.event_id };
      if (typeof envelope.in_reply_to === "string" && envelope.in_reply_to !== "") {
        record.in_reply_to = envelope.in_reply_to;
        record.reply_text = envelope.payload || envelope.payload_summary || "";
      }
      appendFileSync(file, `${JSON.stringify(record)}\n`);
    }
    throw new Error("the A7 relay observation ended before the proof stopped it");
  ' -- "nats://127.0.0.1:$port_nats" "$1"
}

a7_has_worker_receipt() {
  local text cards
  text=$(conversation_text architect) || return 1
  cards=$(a7_worker_receipts "$1" "$2" "$3" /dev/stdin <<<"$text") || return 1
  jq -e 'any(.[]; .ordinary)' <<<"$cards" >/dev/null
}

a7_running_delivery() {
  local dir=$evidence/a7/$store/ordinary session=${agent["$store:architect.session"]}
  local before sent event needle="question in-order-1 of run $run_tag" offset started current positive
  read_said="could not start the A7 relay observer"
  mkdir -p "$dir" && : >"$dir/relay.jsonl" || return 1
  offset=$(log_size a7_relay)
  start_process a7_relay a7_watch_relays "$dir/relay.jsonl"
  started=${started_at[$a7_relay_pid]}
  if ! soft_wait 30 "the A7 relay subscription to be ready" \
    log_holds "$offset" "$evidence/logs/a7_relay.log" 'A7 relay observer ready' ||
    ! current=$(proc_start "$a7_relay_pid") || [ "$current" != "$started" ]; then
    stop_pid "$a7_relay_pid"
    a7_relay_pid=
    return 1
  fi

  before=$(answers_line_count) || return 1
  sent=$(envoy_ask session "$session" in-order-1) || sent=
  printf '%s\n' "$sent" >"$dir/listener-send.txt" || return 1
  event=${sent#* }
  if [[ $sent == '200 '* && $event =~ ^[A-Za-z0-9._:-]+$ ]]; then
    soft_wait 180 "the running architect to write event $event" \
      a7_has_worker_receipt "$session" "$event" "$needle" || true
    sleep 20
  fi
  read_said="the A7 relay observer stopped during the delivery window"
  if ! current=$(proc_start "$a7_relay_pid") || [ "$current" != "$started" ]; then
    stop_pid "$a7_relay_pid"
    a7_relay_pid=
    return 1
  fi
  read_said="could not snapshot the architect's conversation"
  conversation_text architect >"$dir/architect.jsonl" || return 1
  read_said="could not snapshot the answer-loop log for the delivery window"
  boot_log >"$dir/daemon-boot.jsonl" || return 1
  local daemon_log=$dir/daemon-boot.jsonl boot_offset=0
  a7_alone_read "$sent" "$session" "$needle" "$before" "$dir/architect.jsonl" "$dir/relay.jsonl" || return 1
  positive=$read_said

  # Plant faults in copies of the captured evidence, never in a live session or on the bus.
  jq -c 'select(.type == "session")' "$dir/architect.jsonl" >"$dir/planted-drop.jsonl" &&
    jq -cs --arg event "$event" --arg subject "notifications.envoy.deliver.$asker_session" '
      .[], (first(.[] | select(.event_id == $event)) | .subject = $subject)
    ' "$dir/relay.jsonl" >"$dir/planted-copy.jsonl" || return 1
  if a7_alone_read "$sent" "$session" "$needle" "$before" "$dir/planted-drop.jsonl" "$dir/relay.jsonl"; then
    read_said="the ordinary delivery reader accepted the planted drop: $read_said"
    return 1
  fi
  printf 'drop rejected: %s\n' "$read_said" >"$dir/control-verdicts.txt" || return 1
  if a7_alone_read "$sent" "$session" "$needle" "$before" "$dir/architect.jsonl" "$dir/planted-copy.jsonl"; then
    read_said="the ordinary delivery reader accepted the planted copy: $read_said"
    return 1
  fi
  printf 'copy rejected: %s\n' "$read_said" >>"$dir/control-verdicts.txt" || return 1
  read_said="$positive; planted drop and copy rejected; evidence a7/$store/ordinary"
}

a7_audit_observed_quiet() {
  local frames
  [ -n "${a7_relay_pid:-}" ] &&
    [ "$(proc_start "$a7_relay_pid")" = "${started_at[$a7_relay_pid]}" ] || return 1
  frames=$(jq -cs . "$evidence/a7/$store/ordinary/relay.jsonl") || return 1
  a7_audit_no_reply "$1" "$frames"
}

a7_audit_worker_input() {
  local transcript
  transcript=$(conversation_text "$1") || return 1
  a7_audit_forwarded_input "${agent["$store:$1.session"]}" "$2" "$3" "$4" <<<"$transcript"
}

# While the model call is held, identify one direct daemon child by its RPC and resume arguments.
# Capture its kernel start identity before asking the worker to resume; the exit log must match it.
a7_audit_child_identity() {
  local pid children ticks i rpc resumed identity=''
  local -a argv=()
  [ -d /proc/self ] && [ -n "$1" ] || return 1
  children=$(ps -o pid= --ppid "$daemon_pid") || return 1
  for pid in $children; do
    { mapfile -d '' -t argv <"/proc/$pid/cmdline"; } 2>/dev/null || continue
    rpc=no resumed=no
    for i in "${!argv[@]}"; do
      if [[ ${argv[i]} == --mode && ${argv[i+1]:-} == rpc ]]; then rpc=yes; fi
      if [[ ${argv[i]} == --resume && ${argv[i+1]:-} == "$1" ]]; then resumed=yes; fi
      if [[ -n "$2" && ${argv[i]} == "--resume=$2" ]]; then resumed=yes; fi
    done
    [ "$rpc$resumed" = yesyes ] || continue
    ticks=$(proc_start "$pid")
    [[ $ticks =~ ^[1-9][0-9]*$ && -z "$identity" ]] || return 1
    identity="$pid $ticks"
  done
  [ -n "$identity" ] && printf '%s\n' "$identity"
}


# nothing_posted_to EVENT [INBOX] is the read of a leg's part that says the loop posts nothing: no
# reply to EVENT reached the asker (no_reply_to), the question the loop dropped its answer to and
# forwarded to the running agent (A7's forwarded leg; A18's resume leg, with its gh call). A7's and
# A18's controls place such a reply, carrying the loop's mark, and this read, over the inbox the
# control read once (INBOX, inbox_listing; read now where not given), must see it.
nothing_posted_to() {
  read_said="replies on the asker's topic to ${1:-(no event)}: $(inbox_replies "${1:-}" "${2:-}")"
  no_reply_to "${1:-}" "${2:-}"
}
# a7_forwarded_read EVENT NEEDLE APPENDED [LOG [QUESTION]] reads A7's second leg: this boot dropped an
# answer of the architect's because its conversation started, and forwarded the question; the
# running architect's conversation holds NEEDLE, the question's own suffix; nothing was posted in
# answer to EVENT (nothing_posted_to); and the conversation holds APPENDED exchanges still. LOG is
# this boot's log as A7's control read it once (boot_listing), read now where not given.
a7_forwarded_read() {
  local dropped=no held=no nothing=no appended
  answer_dropped "${agent["$store:architect.session"]}" "${4:-}" "${5:-}" && dropped=yes
  conversation_holds architect "$2" && held=yes
  nothing_posted_to "$1" && nothing=yes
  appended=$(appended_exchanges architect)
  read_said="the answer dropped and the question forwarded: $dropped; the running architect holds the question: $held; nothing posted in answer to ${1:-(no event)}: $nothing; the exchanges appended to its conversation $3 → $appended"
  [ "$dropped$held$nothing" = yesyesyes ] && [ "$appended" = "$3" ]
}
# The model step, not this question, supplies the only write. The worker may see the question
# without a forwarded tool result in the control, so the question itself never asks for a write.
a7_comment_question() {
  printf 'Proof fixture %s: report to this conversation whether the daemon already posted the fixture comment. Do not run a tool or send a reply outside this conversation.' "$1"
}

# Hold the daemon immediately after its fixed GitHub CLI command. Read back the accepted comment
# before asking the claim to resume; the held model request must still be pending at cancellation.
a7_accepted_write() {
  local label=daemon-$store marker=answer-loop-a7-$run_tag-$store n k args sent event before='[]' after id accepted
  local pr session token stand_in model=${web_search_model#anthropic/} question ran_args url log
  local dropped=no received=no quiet=no settled=no parked=no ordered=no attempt_free=no
  local worker_log=$work/xdg/legion-gh/calls.log worker_offset=0 question_body calls issue
  implementer_with_pull_request || {
    read_said="could not prepare the stopped implementer's smoke pull request"
    return 1
  }
  pr=${agent["$store:implementer.pr"]}
  session=${agent["$store:implementer.session"]}
  token=${agent["$store:implementer.token"]}
  issue=${agent["$store:implementer.issue"]}
  question_body=$(a7_comment_question "$marker")
  stand_in=$work/proxy-stand-in/$label.json
  if [ -e "$stand_in" ] || [[ ! $pr =~ ^[1-9][0-9]*$ ]]; then
    read_said="could not arm the fixture for $repo pull request $pr"
    return 1
  fi
  args=$(jq -cn --arg pr "$pr" --arg repo "$repo" --arg marker "$marker" \
    '["pr", "comment", $pr, "--repo", $repo, "--body", $marker]') || return 1
  n=$(proxy_ordinal "$label")
  k=$(held_count "$label")
  if ! hold_at "$label" "$n" || ! jq -n --arg model "$model" --argjson args "$args" '
    {id:"msg_a7_fixture",type:"message",role:"assistant",model:$model,stop_reason:"tool_use",
     usage:{input_tokens:10,output_tokens:20},
     content:[{type:"tool_use",id:"toolu_a7_fixture",name:"gh",input:{$args}}]}
  ' >"$stand_in"; then
    rm -f "$stand_in"
    release "$label"
    read_said="could not hold or supply the fixture model call"
    return 1
  fi
  sent=$(envoy_ask_text session "$session" "$question_body" "$marker") || sent=
  event=${sent#* }
  if [[ $sent == '200 '* && -n $event ]] && hold_after_tool "$label" "$k"; then
    before=$(settled_pr_comments "$pr" "$marker")
  fi
  rm -f "$stand_in"
  for id in $(jq -r '.[].id' <<<"$before"); do github_writes+=("comment:$id"); done
  note "A7 before resume: $repo#$pr comment IDs for $marker: $(jq -c 'map(.id)' <<<"$before")"
  if ! accepted=$(a7_comment_id "$before" "$marker" "$implement_app_login" "$session"); then
    release "$label"
    read_said="the stopped answer did not show one accepted fixture comment before resume (listener $sent)"
    return 1
  fi
  agent["$store:a7.accepted_comment"]=$accepted
  if ! question=$(a7_question_for_event "$event" "$session" "$token"); then
    release "$label"
    read_said="the accepted comment could not be bound to Envoy event $event and claim $token"
    return 1
  fi
  # The daemon adds the same provenance footer to the body it sends and to the arguments it records.
  ran_args=$(jq -c --argjson args "$args" --argjson id "$accepted" \
    'first(.[] | select(.id == $id) | .body) as $body | $args | .[-1] = $body' <<<"$before")
  if ! boot_log | jq -se --argjson args "$ran_args" --arg question "$question" '
    [.[] | select(.msg == "answers: gh" and .question == $question and .seq == 1 and .ran == true
      and .write == true and .exit == 0 and .args == $args)] | length == 1' >/dev/null; then
    release "$label"
    read_said="the accepted GitHub comment was not the one successful fixture call of question $question"
    return 1
  fi
  local identity child_pid child_ticks
  if ! identity=$(a7_audit_child_identity "$session" "${agent["$store:implementer.file"]}"); then
    release "$label"
    read_said="could not identify one live Oh My Pi child for the accepted-write answer $question"
    return 1
  fi
  read -r child_pid child_ticks <<<"$identity"
  url="https://github.com/$repo/pull/$pr#issuecomment-$accepted"
  if [ -e "$worker_log" ]; then
    worker_offset=$(stat -c%s "$worker_log") || { release "$label"; return 1; }
  fi
  if claims_cmd resume --claim "$token" >/dev/null; then
    soft_wait 300 "A7's held answer to end and its question to be forwarded" \
      answer_dropped "$session" '' "$question" && dropped=yes
  fi
  release "$label"
  if [ "$dropped" = yes ]; then
    soft_wait 300 "the worker to receive A7's forwarded command and result" \
      a7_worker_received_write implementer "$marker" "$ran_args" "$url" &&
      a7_audit_worker_input implementer "$event" "$question" "$question_body" && received=yes
    if soft_wait 600 "the resumed A7 worker's turn to finish" claim_is "$token" \
      '.state == "idle" and .pending == null' &&
      deliver_task "$token" "For the proof's read-only observer, run exactly gh pr view $pr --repo $repo --json number. Do not write to GitHub."; then
      soft_wait 600 "the resumed A7 worker's read-only observation to finish" claim_is "$token" \
        '.state == "idle" and .pending == null' && settled=yes
    fi
  fi
  # Close the worker's write window before the second GitHub read.
  suspend_agent implementer && parked=yes
  after=$(pr_comments "$pr" "$marker")
  for id in $(jq -rs 'map(map(.id)) | .[1] - .[0] | .[]' <<<"$before"$'\n'"$after"); do github_writes+=("comment:$id"); done
  log=$(boot_listing)
  a7_resume_order "$log" "$question" "$session" "$token" "${agent["$store:implementer.file"]}" "$child_pid" "$child_ticks" && ordered=yes
  a7_audit_observed_quiet "$event" && quiet=yes
  if calls=$(tail -c "+$((worker_offset + 1))" "$worker_log") &&
    printf '%s\n' "$calls" >"$evidence/a7/$store/worker-gh-calls.log" &&
    a7_audit_no_comment_attempt "$calls" "$issue" "$repo"; then attempt_free=yes; fi
  read_said="GitHub comment IDs $(jq -c 'map(.id)' <<<"$before") → $(jq -c 'map(.id)' <<<"$after"); Oh My Pi child $child_pid/$child_ticks exited before claim $token resumed question $question's session: $ordered; held answer ended and forwarded: $dropped; worker got the exact question, call and $url: $received; worker settled and suspended: $settled/$parked; no reply to the asker: $quiet; worker call log has its read and no comment attempt: $attempt_free"
  [ "$ordered$dropped$received$settled$parked$quiet$attempt_free" = yesyesyesyesyesyesyes ] &&
    a7_comment_id "$after" "$marker" "$implement_app_login" "$session" "$accepted" >/dev/null
}
check_a7() {
  criterion A7 "a running agent alone receives a question; a resume cancels an answer before or after a GitHub write" || return 0
  asks_writes "gh pr comment"
  local token=${agent["$store:architect.token"]} label=daemon-$store sent event n k appended_before
  local first_ok=0 second_ok=0 accepted_ok=0 said1 said2 question log ordered=no body
  local identity child_pid child_ticks
  if ! resume_agent architect; then
    record_result A7 FAIL "the architect did not run again"
    return 0
  fi
  a7_running_delivery && first_ok=1
  said1=$read_said
  note "$said1"
  if ! suspend_agent architect; then
    stop_pid "$a7_relay_pid"
    a7_relay_pid=
    record_result A7 FAIL "the architect was not suspended, or its session stayed live"
    return 0
  fi
  appended_before=$(appended_exchanges architect)
  # The loop's model call is the first call the proxy holds once the hold is placed, at whatever
  # ordinal it came: the records' count is only a floor of the ordinals the proxy has given
  # (hold_after_tool), so the call after it is not waited for by its number.
  n=$(proxy_ordinal "$label")
  k=$(held_count "$label")
  hold_at "$label" "$n"
  sent=$(envoy_ask session "${agent["$store:architect.session"]}" in-order-2)
  event=${sent#* }
  if ! soft_wait 240 "the loop's model call to be held at the proxy" held_since "$label" "$k"; then
    release "$label"
    stop_pid "$a7_relay_pid"
    a7_relay_pid=
    record_result A7 FAIL "the loop made no model call for the question to the stopped architect (listener $sent)"
    return 0
  fi
  note "the proxy holds the loop's model call for the question at $label ordinal $(held_since "$label" "$k")"
  if ! question=$(a7_question_for_event "$event" "${agent["$store:architect.session"]}" "$token"); then
    release "$label"
    stop_pid "$a7_relay_pid"
    a7_relay_pid=
    record_result A7 FAIL "the held pre-write answer could not be bound to Envoy event $event and claim $token"
    return 0
  fi
  if ! identity=$(a7_audit_child_identity "${agent["$store:architect.session"]}" "${agent["$store:architect.file"]}"); then
    release "$label"
    stop_pid "$a7_relay_pid"
    a7_relay_pid=
    record_result A7 FAIL "could not identify one live Oh My Pi child for the first-call answer $question"
    return 0
  fi
  read -r child_pid child_ticks <<<"$identity"
  if claims_cmd resume --claim "$token" >/dev/null; then
    soft_wait 300 "the answer to be dropped and the question forwarded" \
      answer_dropped "${agent["$store:architect.session"]}" '' "$question" || true
  fi
  release "$label"
  body="$(question_text in-order-2) (question in-order-2 of run $run_tag)"
  delivered() { a7_audit_worker_input architect "$event" "$question" "$body"; }
  soft_wait 300 "the running architect to receive the forwarded question" delivered || true
  note "the loop: $(boot_log | jq -s -c '[.[] | select((.msg | startswith("answers:")) and (.session // "") == "'"${agent["$store:architect.session"]}"'") | {msg, state, started}] | .[-6:]')"
  log=$(boot_listing)
  a7_resume_order "$log" "$question" "${agent["$store:architect.session"]}" "$token" "${agent["$store:architect.file"]}" "$child_pid" "$child_ticks" && ordered=yes
  if a7_forwarded_read "$event" "question in-order-2 of run $run_tag" "$appended_before" "$log" "$question" &&
    [ "$ordered" = yes ] && delivered && a7_audit_observed_quiet "$event"; then
    second_ok=1
  fi
  said2="$read_said; Oh My Pi child $child_pid/$child_ticks exited before claim $token resumed question $question's session: $ordered"
  note "$said2"
  if ! suspend_agent architect; then
    stop_pid "$a7_relay_pid"
    a7_relay_pid=
    record_result A7 FAIL "the architect did not suspend after the pre-write leg"
    return 0
  fi
  read_said=
  a7_accepted_write && accepted_ok=1
  stop_pid "$a7_relay_pid"
  a7_relay_pid=
  if [ "$first_ok$second_ok$accepted_ok" = 111 ]; then
    record_result A7 PASS "ordinary delivery: $said1; first-call cancellation: $said2; accepted-write cancellation: $read_said"
  else
    record_result A7 FAIL "running agent alone $first_ok ($said1); pre-write resume $second_ok ($said2); post-write resume $accepted_ok ($read_said) (1 = shown)"
  fi
}

# a8_once_read STORED SENT... INBOX is the read of A8's first leg: SENT..., the listener's answers
# (`<status> <event>`) to one envelope sent under one key, are each 200 and each name the first
# send's event; the stream stored one copy of them beyond STORED; one reply to that event reached
# the asker; and this boot named the reply's question in no line, a second hand-off of it among
# them: the daemon was handed the question once and answered it once. INBOX is the inbox as A8's
# row or its control read it once (inbox_listing), and is required: handed none, the read fails
# saying so (inbox_listing_fault), where a send in its place would read as no reply.
a8_once_read() {
  local stored_before=${1:-} inbox='' planner=${agent["$store:planner.session"]} sent event codes='' answered_events='' want='' same='' qid stored replies taken again
  [ "$#" -lt 2 ] || inbox=${!#}
  read_said=$(inbox_listing_fault "$inbox") || return 1
  set -- "${@:2:$#-2}"
  sent=${1:-}
  event=${sent#* }
  for sent in "$@"; do
    codes+="${codes:+ }${sent%% *}"
    answered_events+="${answered_events:+ }${sent#* }"
    want+="${want:+ }200"
    same+="${same:+ }$event"
  done
  qid=$(answer_question_id "$(inbox_reply "$event" "$inbox" 2>/dev/null || true)")
  again=$(answers_lines "answers: question handed off again; not answered again" "$planner")
  taken=$(question_lines "$qid")
  stored=$(($(listener_stored_handoffs_to "$planner") - stored_before))
  # shellcheck disable=SC2086 # each answered event is a word of its own, and an empty one none
  replies=$(replies_to $answered_events "$inbox")
  read_said="one envelope $# time(s) (listener $codes, answered events $answered_events): hand-offs the stream stored for them $stored; replies on the asker's topic $replies; this boot's lines naming the question ${qid:-(none)}: $taken, of them handed off again $again"
  [ "$codes" = "$want" ] && [ -n "$event" ] && [ "$answered_events" = "$same" ] && [ "$stored" = 1 ] && [ "$replies" = 1 ] &&
    [ -n "$qid" ] && [ "$taken" = 0 ] && [ "$again" = 0 ]
}
# a8_kill_read EVENT [INBOX] is the read of A8's second leg: one reply to EVENT reached the asker,
# across the kill just after it posted and the redelivery. INBOX is the inbox as A8's control read
# it once (inbox_listing), read now where not given.
a8_kill_read() {
  local replies
  replies=$(inbox_replies "${1:-}" "${2:-}")
  read_said="replies on the asker's topic to ${1:-(no event)}: $replies"
  [ -n "${1:-}" ] && [ "$replies" = 1 ]
}
a8_delivered_msg="answers: the loop's own answer is sent to the asking agent's session again, for the listener to keep"
# The listener keeps the answer. The daemon must not append it to the stopped asker.
a8_own_delivered_read() {
  local tester_old=${agent["$store:tester_old.session"]} posted handed delivered appended marker
  posted=$(a8_question_count planner posted)
  handed=$(listener_handoffs_to "$tester_old")
  delivered=$(a8_delivered_count)
  appended=$(appended_exchanges tester_old)
  marker=0
  [ -z "$4" ] || marker=$(occurrences "$(conversation_text tester_old 2>/dev/null || true)" "legion-answer:$4")
  read_said="planner posts $1 → $posted, newest question ${4:-(none)}; tester hand-offs $2 → $handed, sends to the listener for keeping $delivered; tester exchanges $3 → $appended, copies of the answer in the session $marker"
  [ "$posted" -gt "$1" ] && [ -n "$4" ] && [ "$handed" -gt "$2" ] && [ "$delivered" = 1 ] &&
    [ "$marker" = 0 ] && [ "$appended" = "$3" ]
}
# a8_own_unanswered_read QUESTIONS REFUSED QUESTION [LINES] is the read of the third leg's part that
# says the loop answers nothing of its own answer: this boot logged no question of the replaced
# tester's beyond QUESTIONS and no answer of it, no model call's body holds QUESTION's marker, and
# nothing was passed to the controller as post_refused beyond REFUSED. LINES is this boot's log as
# A8's control read it once (boot_listing), read now where not given.
a8_own_unanswered_read() {
  local tester_old=${agent["$store:tester_old.session"]} lines=${4:-} questions answers request=null refused
  [ -n "$lines" ] || lines=$(boot_listing)
  questions=$(a8_question_count_in "$lines" tester_old)
  answers=$(answers_lines_in "$lines" "answers: answered" "$tester_old")
  [ -z "$3" ] || request=$(daemon_request_for "legion-answer:$3")
  refused=$(controller_questions post_refused) || refused=unread
  read_said="questions for the replaced tester $1 → $questions, answers of it $answers; a model call whose body holds the marker of ${3:-(no question)}: $([ "$request" = null ] && printf none || printf one); post_refused questions for the controller $2 → $refused"
  [ -n "$3" ] && [ "$questions" = "$1" ] && [ "$answers" = 0 ] && [ "$request" = null ] && [ "$refused" = "$2" ]
}
# a8_edit_unanswered_read QUESTIONS [LINES] is the read of A8's fourth leg: this boot logged no
# question of the architect's beyond QUESTIONS, so the person's edit of a comment was answered
# nothing. LINES is this boot's log as A8's control read it once, read now where not given.
a8_edit_unanswered_read() {
  local lines=${2:-} questions
  [ -n "$lines" ] || lines=$(boot_listing)
  questions=$(a8_question_count_in "$lines" architect)
  read_said="questions for the architect $1 → $questions"
  [ "$questions" = "$1" ]
}
# a8_own_send TEXT sends TEXT to the planner as the replaced tester's session, as the planner's
# answer to that tester is what A8's third leg hands the daemon, and prints the listener's status.
a8_own_send() {
  envoy -o /dev/null -w '%{http_code}' --data "$(jq -cn --arg s "${agent["$store:planner.session"]}" --arg from "${agent["$store:tester_old.session"]}" --arg m "$1" \
    '{target_session: $s, source: "agent", source_session: $from, message: $m}')" "$(listener_url /v1/messages/send)"
}
# a8_resolved_because and a8_notice_because are why the loop takes a person's resolution of an ask
# and the daemon's own Dispatch notice for no question (answerloop's classifyDispatchEvent, which
# names an event of no kind it answers by its type, and classifyDispatch): the reasons A8's
# resolution and notice legs read their `answers: hand-off is no question; not answered` lines by.
a8_resolved_because='a ask.resolved event, which asks the agent nothing'
a8_notice_because="the daemon's own post"
a8_edit_because='a comment.edited event, which asks the agent nothing'
# a8_untaken_read NAME QUESTIONS [LINES] is the part of A8's resolution and notice legs that says
# the loop answers nothing of what reached NAME's agent: LINES, this boot's daemon log as one
# listing (boot_listing; read now where not given), holds entries, and no question of NAME's
# session beyond QUESTIONS. A8's control places such a question for each leg's session
# (place_log_line), and this read, over the log the control read once, must see it. A log that is
# none, or holds nothing, shows nothing.
a8_untaken_read() {
  local lines=${3:-} questions
  [ -n "$lines" ] || lines=$(boot_listing)
  questions=$(a8_question_count_in "$lines" "$1") || questions=0
  read_said="this boot's log: $(jq -r 'if type == "array" then "\(length) lines" else "no listing at all" end' <<<"${lines:-null}" 2>/dev/null || printf 'no listing at all'); questions of the $1's session ${agent["$store:$1.session"]} $2 → $questions"
  jq -e 'type == "array" and length > 0' <<<"${lines:-null}" >/dev/null 2>&1 && [ "$questions" = "$2" ]
}
# a8_taken_read NAME BECAUSE SKIPPED [LINES] is the first part of A8's resolution and notice legs,
# read alone: this boot took a hand-off of NAME's session for no question BECAUSE more than SKIPPED
# times, so what the leg sent reached the loop and was taken as no question. LINES is this boot's
# daemon log as one listing (boot_listing), read now where not given. A8's control runs it over the
# log as it stands before the control places a line in it, beside a8_untaken_read over the log with
# the placement. A log that is none, or holds no such line, shows nothing.
a8_taken_read() {
  local lines=${4:-} skipped
  [ -n "$lines" ] || lines=$(boot_listing)
  skipped=$(a8_skipped_count_in "$lines" "$1" "$2") || skipped=0
  read_said="taken for no question as \"$2\" $3 → $skipped"
  [ "$skipped" -gt "$3" ]
}
# a8_quiet_read NAME BECAUSE SKIPPED QUESTIONS [LINES] is the read of A8's resolution and notice
# legs, both parts: the hand-off reached the loop and was taken for no question (a8_taken_read), and
# the loop took no question of it (a8_untaken_read), each over LINES, this boot's log as one
# listing, read now where not given.
a8_quiet_read() {
  local lines=${5:-} taken=no untaken=no said
  [ -n "$lines" ] || lines=$(boot_listing)
  a8_taken_read "$1" "$2" "$3" "$lines" && taken=yes
  said=$read_said
  a8_untaken_read "$1" "$4" "$lines" && untaken=yes
  read_said="$said; $read_said"
  [ "$taken" = yes ] && [ "$untaken" = yes ]
}
# agent_ask NAME QUESTION opens an ask on NAME's issue in its session's own name over the agents'
# bearer (dispatch_agent), as the agent's own dispatch tool opens one, and prints its id, nothing
# where Dispatch took none.
agent_ask() {
  local dispatch_agent_session=${agent["$store:$1.session"]}
  dispatch_agent POST "issues/${agent["$store:$1.issue"]}/asks" "$(jq -cn --arg q "$2" '{question: $q}')" | jq -r '.id // empty'
}
# person_resolves ASK REASON is the proof person's resolution of ASK, kind `resolved`: no decline,
# which is the one resolution the daemon's workflow acts on (intake's DispatchAskClosed.Decline).
person_resolves() {
  dispatch_human POST "asks/$1/resolve" "$(jq -cn --arg r "$2" '{kind: "resolved", reason: $r}')" >/dev/null
}
# daemon_notice NAME BODY sends NAME's agent BODY on its issue as a Dispatch message in the daemon's
# own session, legion-daemon:<PROJECT>, the session every notice the daemon writes on Dispatch is
# written as (dispatch.DaemonSession, PostMessage), over the agents' bearer, and prints the
# message's id, nothing where Dispatch took none. The daemon's own notice names no target; this one
# names NAME's session, so that it reaches that agent.
daemon_notice() {
  local dispatch_agent_session="legion-daemon:$project"
  dispatch_agent POST "issues/${agent["$store:$1.issue"]}/messages" \
    "$(jq -cn --arg t "session:${agent["$store:$1.session"]}" --arg b "$2" '{body: $b, target: $t, delivery: "steer"}')" | jq -r '.id // empty'
}
# a8_skipped_count_in LINES NAME BECAUSE: how many hand-offs of NAME's session LINES, this boot's log
# as one listing (boot_listing), took for no question BECAUSE, and a8_question_count_in LINES NAME
# [STATE]: how many questions of NAME's session LINES logged, in STATE where one is given;
# a8_skipped_count NAME BECAUSE and a8_question_count NAME [STATE] are each that over the log read
# now. a8_delivered_count: how many times this boot's log, read now, says the loop delivered its
# own answer into the replaced tester's conversation (a8_delivered_msg). A8's row and its control
# count the questions before what they send, the row waits on the delivered count, and its legs'
# reads (a8_taken_read, a8_untaken_read, a8_own_delivered_read, a8_own_unanswered_read,
# a8_edit_unanswered_read) count each after it: the planner's answers posted, the questions of the
# replaced tester, the architect, the pre-change reviewer and the planner, and the deliveries into
# the replaced tester's conversation.
a8_skipped_count_in() { answers_lines_in "${1:-}" "answers: hand-off is no question; not answered" "${agent["$store:$2.session"]}" "" "$3"; }
a8_question_count_in() { answers_lines_in "${1:-}" "answers: question" "${agent["$store:$2.session"]}" "${3:-}"; }
a8_skipped_count() { a8_skipped_count_in "$(boot_listing)" "$@"; }
a8_question_count() { a8_question_count_in "$(boot_listing)" "$@"; }
a8_delivered_count() { answers_lines "$a8_delivered_msg" "${agent["$store:tester_old.session"]}"; }
# a8_resolution_send SUFFIX REASON sends A8's resolution leg, the row's and its control's alike: an
# ask opened in the pre-change reviewer's own name, asking whether the release still waits on the
# SBOM under SUFFIX, which the person then resolves with REASON. It prints the ask's id, nothing
# where Dispatch took none, and fails unless the ask was opened and resolved.
a8_resolution_send() {
  local ask
  ask=$(agent_ask pre_change "Does the release still wait on the SBOM? $1") || ask=
  printf '%s\n' "$ask"
  [ -n "$ask" ] || return 1
  person_resolves "$ask" "$2"
}
# a8_notice_send TAG sends A8's notice leg, the row's and its control's alike: the daemon's notice to
# the planner, saying the release gate moved, which names TAG. It prints the message's id, nothing
# where Dispatch took none.
a8_notice_send() { daemon_notice planner "The release gate moved to Friday. (a notice in the daemon's session, $1)"; }

a8_post_boundary_guard() {
  local key=$1 session=$2
  [[ $daemon_db = "legion_${store}_$run_tag" && $key =~ ^[A-Za-z0-9-]+$ && $session =~ ^[A-Za-z0-9_-]+$ ]] || return 1
  pg_sql "$daemon_db" "create function a8_hold_completion() returns trigger language plpgsql as
    \$a8\$ begin
      if old.state = 'appended' and new.state in ('posted','passed_on') and
        new.session = '$session' and strpos(new.identity, '$key') > 0 then
        raise exception 'A8 fixture refuses completion after the accepted post';
      end if;
      return new;
    end \$a8\$" >/dev/null &&
    pg_sql "$daemon_db" "create trigger a8_hold_completion before update of state on answer_questions
      for each row execute function a8_hold_completion()" >/dev/null
}

a8_drop_post_boundary_guard() {
  [[ $daemon_db = "legion_${store}_$run_tag" ]] || return 1
  pg_sql "$daemon_db" "drop trigger if exists a8_hold_completion on answer_questions" >/dev/null &&
    pg_sql "$daemon_db" "drop function if exists a8_hold_completion()" >/dev/null
}

a8_state_at_post() {
  local q=$1
  [[ $q =~ ^[0-9a-f]{32}$ ]] || return 1
  pg_sql "$daemon_db" "select state from answer_questions where id = '$q'" |
    jq -er 'select(length == 1) | .[0].state'
}

a8_crash_after_accepted_post() {
  local key=$1 planner=$2 sent event q state_before control=0
  if ! a8_post_boundary_guard "$key" "$planner"; then
    a8_drop_post_boundary_guard || return 1
    return 1
  fi
  sent=$(envoy_ask session "$planner" unanswerable "$key")
  event=${sent#* }
  if soft_wait 300 "the answer to post before the completion mark" inbox_reply "$event"; then
    q=$(answer_question_id "$(inbox_reply "$event")")
    state_before=$(a8_state_at_post "$q") || state_before=unread
    if [ "$state_before" = appended ] && [ "$(inbox_replies "$event")" = 1 ] &&
      freeze_if "$daemon_pid" "${started_at[$daemon_pid]:-}" KILL; then
      daemon_pid=
      control=1
    fi
  fi
  a8_drop_post_boundary_guard || return 1
  read_said="at the crash boundary: question ${q:-unread}, store state ${state_before:-unread}, exact daemon killed $control"
  [ "$control" = 1 ] || return 1
  note "$read_said"
  start_daemon "$branch_daemon" "$daemon_config" "$daemon_log" "$branch_home" "$branch_profile"
  envoy_ask session "$planner" unanswerable "$key" >/dev/null
  a8_completion_seen() { [[ $(a8_state_at_post "$q") = posted || $(a8_state_at_post "$q") = passed_on ]]; }
  soft_wait 60 "the same answer row to complete after restart" a8_completion_seen && a8_kill_read "$event"
}

check_a8() {
  criterion A8 "repeat questions get one answer; the listener keeps an answer for its stopped asker; edits, resolutions and notices get no answer" || return 0
  local planner=${agent["$store:planner.session"]} key=a8-$run_tag key3=a8-kill-$run_tag sent resend resent event stored_before posted_before own_before edit_before ok_twice=0 ok_kill=0 ok_own=0 ok_edit=0 ok_resolved=0 ok_notice=0 said=''
  local tester_old handed_before appended_before calls_before refused_before own_qid own_wait reviewer ask notice resolved_skipped resolved_questions notice_skipped notice_questions deadline
  local edit_skipped
  # One envelope sent three times under one idempotency key, the third after a restart. The
  # listener hands each send off, and every hand-off carries the envelope's dedupe key as its
  # MsgId, so the stream stores one copy and answers each repeat with it: the second and third
  # sends are answered the first send's event (the sender's own repeat gets its first copy whole,
  # cmd/listener's answerHandedOff). The daemon is handed the question once and answers it once,
  # and the restarted daemon is handed nothing — no second hand-off for it to log as handed off
  # again, and no second answer. The replies are counted over the distinct events the sends were
  # answered, since all three name one (replies_to).
  stored_before=$(listener_stored_handoffs_to "$planner")
  sent=$(envoy_ask session "$planner" unanswerable "$key")
  event=${sent#* }
  resend=$(envoy_ask session "$planner" unanswerable "$key")
  soft_wait 240 "the answer" inbox_reply "$event" || true
  stop_daemon
  start_daemon "$daemon_bin" "$daemon_config" "$daemon_log" "$daemon_home" "$daemon_profile" "$daemon_omp"
  resent=$(envoy_ask session "$planner" unanswerable "$key")
  sleep 60
  a8_once_read "$stored_before" "$sent" "$resend" "$resent" "$(inbox_listing)" && ok_twice=1
  note "the third across a restart: $read_said"
  said+="$read_said; "
  a8_crash_after_accepted_post "$key3" "$planner" && ok_kill=1
  note "$read_said"
  said+="$read_said; "
  # Ask as a stopped session. The daemon sends its resulting answer back with handoff false
  # for the listener to keep. It must not start a model call or write the asker's session.
  tester_old=${agent["$store:tester_old.session"]}
  posted_before=$(a8_question_count planner posted)
  own_before=$(a8_question_count tester_old)
  handed_before=$(listener_handoffs_to "$tester_old")
  appended_before=$(appended_exchanges tester_old)
  calls_before=$(proxy_count "daemon-$store")
  refused_before=$(controller_questions post_refused)
  a8_own_send "$(question_text repository-file) (question own-answer of run $run_tag)" >/dev/null
  soft_wait 300 "the planner's answer to the tester's session to post" more_than "$posted_before" a8_question_count planner posted || true
  own_qid=$(newest_question "$planner" posted)
  own_delivered() { [ "$(a8_delivered_count)" -ge 1 ]; }
  if ! soft_wait 300 "the daemon to send the answer to the listener for keeping" own_delivered; then
    read_said="no send to the listener for keeping was observed before the wait expired"
  elif own_wait=$(a8_own_wait_seconds "$root" 2>&1); then
    sleep "$own_wait"
    if a8_own_delivered_read "$posted_before" "$handed_before" "$appended_before" "$own_qid"; then
      note "$read_said"
      said+="$read_said; "
      a8_own_unanswered_read "$own_before" "$refused_before" "$own_qid" && ok_own=1
    fi
  else
    read_said=$own_wait
  fi
  note "$read_said; the daemon's model calls $calls_before → $(proxy_count "daemon-$store")"
  said+="$read_said; "
  # An edit: the person edits the comment A1's question was, on the open root issue. A closed
  # issue refuses every comment edit (409 ISSUE_CLOSED, comment_actions.go:19-31 lockedComment).
  if [ -n "${agent["$store:a1.comment"]:-}" ]; then
    edit_before=$(a8_question_count architect)
    edit_skipped=$(a8_skipped_count architect "$a8_edit_because")
    if dispatch_human PATCH "comments/${agent["$store:a1.comment"]}" "$(jq -cn --arg b "$(question_text architect-decision) (edited)" '{body: $b}')" >/dev/null; then
      a8_edit_taken() { more_than "$edit_skipped" a8_skipped_count architect "$a8_edit_because"; }
      soft_wait 60 "the architect to take the edited comment as no question" a8_edit_taken &&
        a8_quiet_read architect "$a8_edit_because" "$edit_skipped" "$edit_before" && ok_edit=1
    fi
    note "after the person edited comment ${agent["$store:a1.comment"]}: $read_said"
    said+="$read_said; "
  fi
  # A resolution and a notice, side by side. The resolution: an ask opened in the pre-change
  # reviewer's own name on its issue, which the person resolves. Dispatch sends a resolution to the
  # ask's followers, its asker among them, so the listener hands it to this daemon for the stopped
  # reviewer. The notice: a Dispatch message to the planner on its issue in the daemon's own
  # session (a8_notice_send), as the daemon writes its notices. The loop takes each for no question
  # (a8_resolved_because, a8_notice_because), logs no question of that session, and answers
  # nothing; each leg's read waits for the line that says it took the hand-off for no question,
  # within one 300 s deadline, and a further 60 s, as the edit leg's does, for any question line.
  reviewer=${agent["$store:pre_change.session"]}
  resolved_skipped=$(a8_skipped_count pre_change "$a8_resolved_because")
  resolved_questions=$(a8_question_count pre_change)
  notice_skipped=$(a8_skipped_count planner "$a8_notice_because")
  notice_questions=$(a8_question_count planner)
  if ask=$(a8_resolution_send "(question a8-resolution of run $run_tag)" "Settled: the SBOM is in (run $run_tag, A8)"); then
    note "the person resolved ask $ask, opened in the pre-change reviewer $reviewer's name on ${agent["$store:pre_change.issue"]}"
  else
    note "the resolution leg's ask ${ask:-(not taken)} was not opened and resolved"
    ask=
  fi
  notice=$(a8_notice_send "run $run_tag, A8") || notice=
  note "the daemon's notice ${notice:-(not taken)} to the planner $planner on ${agent["$store:planner.issue"]}, in the session legion-daemon:$project"
  deadline=$((SECONDS + 300))
  a8_resolved_taken() { more_than "$resolved_skipped" a8_skipped_count pre_change "$a8_resolved_because"; }
  a8_notice_taken() { more_than "$notice_skipped" a8_skipped_count planner "$a8_notice_because"; }
  [ -z "$ask" ] || soft_wait $((deadline - SECONDS)) "the reviewer's daemon to take the resolution of ask $ask for no question" a8_resolved_taken || true
  [ -z "$notice" ] || soft_wait $((deadline - SECONDS)) "the planner's daemon to take the daemon's notice $notice for no question" a8_notice_taken || true
  sleep 60
  if [ -n "$ask" ]; then
    a8_quiet_read pre_change "$a8_resolved_because" "$resolved_skipped" "$resolved_questions" && ok_resolved=1
    note "after the person resolved ask $ask: $read_said"
    said+="$read_said; "
  fi
  if [ -n "$notice" ]; then
    a8_quiet_read planner "$a8_notice_because" "$notice_skipped" "$notice_questions" && ok_notice=1
    note "after the daemon's notice $notice: $read_said"
    said+="$read_said"
  fi
  if [ "$ok_twice$ok_kill$ok_own$ok_edit$ok_resolved$ok_notice" = 111111 ]; then
    record_result A8 PASS "one envelope sent three times under one key, the third across a restart: each send handed off, the stream stored one copy, one answer and nothing handed to the restarted daemon; killed just after the post and delivered again: one answer; the loop's own answer to the stopped tester was handed to the daemon, sent back once for the listener to keep and not written into that tester's conversation, with no model call, no answer and nothing passed to the controller; an edit was not answered; the person's resolution of the pre-change reviewer's ask and the daemon's notice to the planner each reached the loop, which took it for no question and answered nothing"
  else
    record_result A8 FAIL "twice and restart $ok_twice, kill after post $ok_kill, own answer delivered unanswered $ok_own, edit unanswered $ok_edit, resolution unanswered $ok_resolved, notice unanswered $ok_notice (1 = shown): $said"
  fi
}

# a9_read E1 E2 MARKER M NEEDLE [INBOX] is A9's read: the two questions in-order-1 and in-order-2, asked
# under MARKER (question_suffix), were answered E1 first; the architect's first request after its
# first M model calls (agents) holds each question once; its conversation holds one appended
# exchange for each answer's question; and every reply it gave after the last entry holding
# NEEDLE, the task it was resumed with, quotes both answers (after-resume's keys). Every part
# reads what followed those two questions alone: their events, their markers and their answers'
# questions. INBOX is the inbox as A9's control read it once (inbox_listing), read now where not given.
a9_original_exchange_read() {
  local text=$1 session=$2 q1=$3 q2=$4 answer1=${5%%<!-- legion-answer:*} answer2=${6%%<!-- legion-answer:*}
  jq -Rse --arg session "$session" --arg q1 "$q1" --arg q2 "$q2" \
    --arg a1 "$answer1" --arg a2 "$answer2" '
    def trimmed: sub("\\s+$"; "");
    def q_entry($q):
      .message.role == "user" and any(.message.content[]?; .type == "text" and
        (.text | split("\n")[0]) == ("[Legion question " + ($q | tojson) + "]"));
    def a_entry($a):
      .message.role == "assistant" and any(.message.content[]?; .type == "toolCall" and
        .name == "reply" and .arguments.text == ($a | trimmed));
    [split("\n")[] | fromjson?] as $e
    | [$e[] | select(.type == "session") | .id] == [$session]
    and ($session != "" and $q1 != "" and $q2 != "" and $q1 != $q2 and ($a1 | trimmed) != "" and ($a2 | trimmed) != "")
    and ([range($e | length) | select($e[.] | q_entry($q1))] as $firstQ
      | [range($e | length) | select($e[.] | a_entry($a1))] as $firstA
      | [range($e | length) | select($e[.] | q_entry($q2))] as $secondQ
      | [range($e | length) | select($e[.] | a_entry($a2))] as $secondA
      | all($firstQ, $firstA, $secondQ, $secondA; length == 1)
      and $firstQ[0] < $firstA[0] and $firstA[0] < $secondQ[0] and $secondQ[0] < $secondA[0])
  ' <<<"$text" >/dev/null
}

a9_read() {
  local first q1 q2 request counts reply reply1 reply2 saved persisted=no in_order=no
  first=$(first_reply_of "$1" "$2" "${6:-}" 2>/dev/null) || first=
  [ -n "$first" ] && grep -qF "In Reply To: $1" <<<"$first" && in_order=yes
  reply1=$(inbox_reply "$1" "${6:-}" 2>/dev/null || true)
  reply2=$(inbox_reply "$2" "${6:-}" 2>/dev/null || true)
  q1=$(answer_question_id "$reply1")
  q2=$(answer_question_id "$reply2")
  saved=$(conversation_text architect) || saved=
  a9_original_exchange_read "$saved" "${agent["$store:architect.session"]}" "$q1" "$q2" \
    "$(reply_message "$reply1")" "$(reply_message "$reply2")" && persisted=yes
  request=$(first_request_after agents "$4")
  # shellcheck disable=SC2015 # printf 0 cannot fail
  counts="question 1 $(question_occurrences "$request" in-order-1 "$run_tag" "$3"), question 2 $(question_occurrences "$request" in-order-2 "$run_tag" "$3"), exchange 1 $([ -z "$q1" ] && printf 0 || appended_exchanges architect "$q1"), exchange 2 $([ -z "$q2" ] && printf 0 || appended_exchanges architect "$q2")"
  # Every reply the architect gave since the task was delivered, not its last one: on resume it may
  # also answer a person's earlier reply in the same turn, and its last words then answer that.
  reply=$(assistant_texts_after architect "$5" 2>/dev/null) || reply=
  read_said="the first reply on the asker's topic answers question 1: $in_order; the resumed architect's first request (agents, after its first $4 model calls) and its conversation's exchanges (questions ${q1:-none} and ${q2:-none}): $counts; exact original persisted exchanges: $persisted; the resumed architect, since the task: $(said_text "$reply")"
  [ "$persisted" = yes ] && [ "$in_order" = yes ] && [ -n "$q1" ] && [ -n "$q2" ] && [ "$counts" = "question 1 1, question 2 1, exchange 1 1, exchange 2 1" ] &&
    answer_holds after-resume "$reply" >/dev/null
}
check_a9() {
  criterion A9 "two questions at once are answered in order, and the resumed agent holds both once and carries on from them" || return 0
  local token=${agent["$store:architect.token"]} t1 t2 s1 s2 e1 e2 m ok=0
  t1="$(question_text in-order-1) $(question_suffix in-order-1 "$run_tag" A9)"
  t2="$(question_text in-order-2) $(question_suffix in-order-2 "$run_tag" A9)"
  s1=$(envoy_ask_text session "${agent["$store:architect.session"]}" "$t1")
  s2=$(envoy_ask_text session "${agent["$store:architect.session"]}" "$t2")
  e1=${s1#* }
  e2=${s2#* }
  both() { inbox_reply "$e1" && inbox_reply "$e2"; }
  soft_wait 300 "both answers" both || {
    record_result A9 FAIL "not both questions were answered (listener $s1; $s2)"
    return 0
  }
  note "answers: 1: $(head -c 200 <<<"$(inbox_message "$e1")" | tr '\n' ' ') | 2: $(head -c 200 <<<"$(inbox_message "$e2")" | tr '\n' ' ')"
  m=$(proxy_count agents)
  resume_agent architect || true
  deliver_task "$token" "$(question_text after-resume)" || true
  soft_wait 300 "the resumed architect's first model call" more_than "$m" proxy_count agents || true
  soft_wait 600 "the resumed architect's turn" claim_is "$token" '.state == "idle" and .pending == null' || true
  a9_read "$e1" "$e2" A9 "$m" "$(question_text after-resume)" && ok=1
  note "$read_said"
  suspend_agent architect || true
  if [ "$ok" = 1 ]; then
    record_result A9 PASS "answered one after the other; the resumed architect's first request held each question once, its conversation holds one appended exchange per question, and it quoted both answers"
  else
    record_result A9 FAIL "out of order, or the first request did not hold each question once, or the conversation does not hold one appended exchange per question, or the resumed agent did not carry on from them: $read_said"
  fi
}

# a10_gpt is A10's GPT-6.1 clause: the stopped merger, whose conversation ran on GPT-6.1 with
# reasoning and a tool call (produce_gpt_agent), is asked two questions within the cache lifetime,
# each read from the smoke repository with the gh tool, so an answer takes more than one model
# step; then, while no answer so far had a step that returned reasoning with a later step after
# it, the next question of the questions file's a10.reasoning list, each a new question that makes
# the model reason before a gh call (a10_next_question); and it is then resumed in its own harness.
# If the cache questions return no reasoning with a later step, clause (c) has nothing to judge.
# The list bounds the wait to three more answers. The first and third questions ask the model to
# reason before the first gh call, and the second between its two gh calls. It is judged
# from the recording proxy's records of each answer's own calls (answer_calls: the daemon's label,
# the question's marker and not the next question's) and from the daemon's `answers: answered`
# lines:
#   the conversation: its turns that did not fail hold a tool call (omp_openai_summary);
#   the model: every call of every answer is a POST /v1/responses for the conversation's model,
#   and each answered line names it (calls_on_model);
#   (a) every request carries `reasoning.effort` at the level the conversation last ran at, in
#   the pin's words for it (omp_thinking_level, openai_effort, efforts_all);
#   (b) each of the two cache answers' first request carries every reasoning item's encrypted
#   content as the transcript stored it, and its id only for computer-linked items
#   (reasoning_replayed); the second transcript holds the first answer's appended turns too;
#   (c) over every answer asked, every request after a step whose response returned reasoning
#   carries the encrypted content from `response.output_item.done` under the same id rule
#   (reasoning_carried, summed by carried_total); an incomplete stream is not a finished step;
#   (d) the second answer, asked ten seconds after the first answer is posted,
#   reads the conversation from cache: its first call's own response reports
#   cached input tokens (call_cached_tokens), and its cost line a cache read (cache_read_tokens).
#   The line's count is summed over the answer's calls, and a later call of an answer reads what
#   an earlier call of the same answer wrote, so the line alone shows nothing of the first call;
#   (e) each reply is the loop's, carrying its mark, and holds its question's answer key
#   (loop_answer_holds): the merger, resumed after the answers, may answer a question itself;
#   (f) resumed on its own route (agents-gpt), the merger's first request is for the model and
#   holds every question asked once each.
# A transcript with no tool call, or with no reasoning item carrying encrypted content, which
# leaves (b) nothing to replay, and answers within the bound none of which had a step that
# returned reasoning followed by another, which leave (c) nothing to carry, each fail the clause
# and say what went unexercised, since a request carries every item of none. The asking is
# a10_gpt's and the judging a10_gpt_read's, which A10's control runs over a question of its own.
# check_a10 runs it on the daemon gpt_bound_leg boots for it, which answers the merger under
# gpt_answer_seconds, and each answer is waited for gpt_answer_wait.
a10_gpt() {
  local session=${agent["$store:gpt.session"]:-} token=${agent["$store:gpt.token"]:-}
  local id s e n m calls recording_detail='' pending_recording
  local -a ids=(gpt-repository-module gpt-repository-go) pairs=() carries=()
  # The conversation each cache answer's first request replays, kept as it was just before its
  # question: the first beside save_conversations' gpt.jsonl, the second ten seconds after the
  # first answer is posted.
  mkdir -p "$evidence/sessions/$store"
  conversation_text gpt >"$evidence/sessions/$store/gpt-before-A10-gpt-1.jsonl" 2>/dev/null || true
  n=0
  while :; do
    if [ "$n" -lt 2 ]; then
      id=${ids[$n]}
    else
      id=$(a10_next_question "$((n - 2))" "${carries[@]}")
      [ -n "$id" ] || break
      ids+=("$id")
    fi
    n=$((n + 1))
    if [ "$n" = 2 ]; then
      sleep 10
      conversation_text gpt >"$evidence/sessions/$store/gpt-before-A10-gpt-2.jsonl" 2>/dev/null || true
    fi
    s=$(envoy_ask_text session "$session" "$(question_text "$id") $(question_suffix "$id" "$run_tag" "A10-gpt-$n")")
    e=${s#* }
    pairs+=("$id:$e")
    note "GPT-6.1: A10-gpt-$n ($id): listener $s"
    soft_wait "$gpt_answer_wait" "the GPT-6.1 merger's answer to $id (A10-gpt-$n)" inbox_reply "$e" || true
    pending_recording=$(proxy_recording_note "daemon-$store")
    recording_detail=${pending_recording:-$recording_detail}
    calls=$(answer_calls "daemon-$store" "A10-gpt-$n)" "A10-gpt-$((n + 1)))")
    carries+=("$(reasoning_carried "$calls")")
  done
  m=$(proxy_count agents-gpt)
  resume_agent gpt || true
  deliver_task "$token" "While you were stopped you were asked $n questions about go.mod. What did you answer each time?" || true
  soft_wait 300 "the resumed GPT-6.1 merger's first model call" more_than "$m" proxy_count agents-gpt || true
  soft_wait 600 "the resumed merger's turn" claim_is "$token" '.state == "idle" and .pending == null' || true
  local verdict=0
  if a10_gpt_read A10-gpt "$m" "${pairs[@]}" "$(inbox_listing)"; then
    a10_gpt_detail="$read_pass_said; $gpt_bound_said"
  else
    a10_gpt_detail=$read_said
    verdict=1
  fi
  a10_gpt_detail+="$recording_detail"
  suspend_agent gpt || return 1
  if [ "$verdict" = 0 ]; then
    if a10_gpt_live_prefix_control; then
      a10_gpt_detail+="; $read_said"
    else
      a10_gpt_detail+="; live changed-prefix control failed ($read_said)"
      verdict=1
    fi
  fi
  return "$verdict"
}
# a10_gpt_read PREFIX M ID:EVENT... INBOX is the read of A10's GPT-6.1 clause over the answers to the
# questions ID..., asked in that order under the markers PREFIX-1), PREFIX-2), … (question_suffix)
# and answered to EVENT...: (a) to (f) above, from the conversations the two cache answers'
# first requests replayed, kept as sessions/<store>/gpt-before-<PREFIX>-1.jsonl and -2.jsonl, and
# from the merger's first request after its first M model calls on agents-gpt. Every answer's calls
# are read now that the last is posted, so that none is judged short of a call the proxy had not
# yet recorded when the leg decided whether to ask again. It sets read_said to what went wrong and
# read_pass_said to the row's PASS. INBOX is the inbox as A10's row or its control read it once
# (inbox_listing), and is required: handed none, the read fails saying so (inbox_listing_fault),
# where an ID:EVENT in its place would read as no reply. The pair is joined by `:`, not `=`: a word
# whose name part is a variable and that holds `=` reads as a setting to lib/start-settings.test.ts.
a10_gpt_read() {
  local prefix=${1:-} m=${2:-} inbox='' slug k pair id event transcript='' second='' summary level want calls line reply missing request
  local replay1 replay2 rgot1 rof1 rmiss1 rgot2 rof2 rmiss2 carried owed cached1 cached2 counts='' want_counts='' exercised=''
  local unexercised='' uncarried='' unreplayed='' unkeyed='' ok_tools=0 ok_model=1 ok_effort=1 ok_replay=0 ok_carried=0 ok_cache=0 ok_keys=1 ok_resume=0
  local recording_detail
  local -a ids=() answers=() lines=() carries=() reply_bodies=()
  [ "$#" -lt 3 ] || inbox=${!#}
  read_said=$(inbox_listing_fault "$inbox") || return 1
  set -- "${@:3:$#-3}"
  slug=${prefix// /-}
  [ ! -f "$evidence/sessions/$store/gpt-before-$slug-1.jsonl" ] || transcript=$(<"$evidence/sessions/$store/gpt-before-$slug-1.jsonl")
  [ ! -f "$evidence/sessions/$store/gpt-before-$slug-2.jsonl" ] || second=$(<"$evidence/sessions/$store/gpt-before-$slug-2.jsonl")
  summary=$(omp_openai_summary "$transcript")
  level=$(omp_thinking_level "$transcript")
  want=$(openai_effort "$level")
  note "GPT-6.1: the merger's conversation before $prefix-1 last ran at thinking level \"$level\", effort \"$want\" in OpenAI's words; its turns $summary"
  if [ "$(jq -r .tool_calls <<<"$summary")" -gt 0 ]; then
    ok_tools=1
  else
    unexercised="the GPT-6.1 transcript holds no tool call, which the conversation answered must hold"
  fi
  if [ "$(jq -r .encrypted <<<"$summary")" = 0 ]; then
    unexercised+="${unexercised:+; }"
    if [ "$(jq -r .reasoning <<<"$summary")" = 0 ]; then
      unexercised+="the GPT-6.1 transcript holds no reasoning item"
    else
      unexercised+="the GPT-6.1 transcript's $(jq -r .reasoning <<<"$summary") reasoning items carry no encrypted content"
    fi
    unexercised+=", so the clause that the replay carries each reasoning item byte for byte is unexercised"
  fi
  k=0
  recording_detail=$(proxy_recording_note "daemon-$store")
  for pair in "$@"; do
    k=$((k + 1))
    id=${pair%%:*}
    event=${pair#*:}
    ids+=("$id")
    reply=$(inbox_reply "$event" "$inbox" 2>/dev/null) || reply=
    reply_bodies+=("$(reply_message "$reply")")
    calls=$(answer_calls "daemon-$store" "$prefix-$k)" "$prefix-$((k + 1)))")
    answers+=("$calls")
    carries+=("$(reasoning_carried "$calls")")
    line=$(answered_line "$(answer_question_id "$reply")") || line=
    lines+=("$line")
    note "GPT-6.1: $prefix-$k ($id): event ${event:-(none)}; its calls on daemon-$store $(jq -c '[.[] | {ordinal, path, model: .request_body.model, status}]' <<<"$calls"), efforts $(calls_efforts "$calls") (want \"$want\"); of the reasoning its earlier steps returned, its later requests carried ${carries[k - 1]} (carried, owed); answered line $(jq -c '{model, calls, cacheReadTokens, cacheWriteTokens, costUSD}' <<<"${line:-null}"); reply: $(said_text "$reply")"
    calls_on_model "$calls" /v1/responses "$gpt_model_id" && [ "$(jq -r '.model // ""' <<<"${line:-null}")" = "$gpt_model" ] || ok_model=0
    efforts_all "$calls" "$want" || ok_effort=0
    if ! missing=$(loop_answer_holds "$id" "$reply"); then
      ok_keys=0
      unkeyed+="${unkeyed:+; }the reply to $prefix-$k ($id) lacks \"$missing\""
    fi
    [ "${carries[k - 1]#* }" = 0 ] || exercised+="${exercised:+, }$prefix-$k ($id, ${carries[k - 1]% *} of ${carries[k - 1]#* } carried)"
  done
  replay1=$(reasoning_replayed "$transcript" "$(jq -c '.[0].request_body // null' <<<"${answers[0]:-[]}")")
  replay2=$(reasoning_replayed "$second" "$(jq -c '.[0].request_body // null' <<<"${answers[1]:-[]}")")
  cached1=$(call_cached_tokens "$(jq -c '.[0] // null' <<<"${answers[0]:-[]}")")
  cached2=$(call_cached_tokens "$(jq -c '.[0] // null' <<<"${answers[1]:-[]}")")
  note "GPT-6.1: of the transcript's reasoning items each cache answer's first request carried $replay1 and $replay2 (carried, stored, missing); each cache answer's first call read $cached1 and $cached2 cached input tokens (its response's usage)"
  read -r rgot1 rof1 rmiss1 <<<"$replay1"
  read -r rgot2 rof2 rmiss2 <<<"$replay2"
  [ "$rof1" -gt 0 ] && [ "$rgot1" = "$rof1" ] && [ "$rof2" -gt 0 ] && [ "$rgot2" = "$rof2" ] && ok_replay=1
  [ -z "$rmiss1" ] || unreplayed="the first answer's first request lacks the stored reasoning items $rmiss1"
  [ -z "$rmiss2" ] || unreplayed+="${unreplayed:+; }the second answer's first request lacks the stored reasoning items $rmiss2"
  read -r carried owed <<<"$(carried_total "${carries[@]}")"
  if [ "$owed" = 0 ]; then
    uncarried="no step of the $k answers asked (the two cache questions and $((k > 2 ? k - 2 : 0)) of the questions file's a10.reasoning list, which is the bound) that returned reasoning was followed by another step, so the clause that a later step carries an earlier step's reasoning is unexercised"
  elif [ "$carried" = "$owed" ]; then
    ok_carried=1
  else
    uncarried="later requests carried $carried of the $owed pairs of a reasoning item an earlier step returned and a later request of its answer: $exercised"
  fi
  [ "$(cache_read_tokens "${lines[1]:-}")" -gt 0 ] && [ "$cached2" -gt 0 ] && ok_cache=1
  request=$(first_request_after agents-gpt "$m")
  for ((k = 1; k <= ${#ids[@]}; k++)); do
    counts+="${counts:+ }$(question_occurrences "$request" "${ids[k - 1]}" "$run_tag" "$prefix-$k")"
    want_counts+="${want_counts:+ }1"
  done
  note "GPT-6.1: the resumed merger's first request (agents-gpt, after its first $m model calls), for $(jq -r '.model // "no model"' <<<"$request"), holds each of the ${#ids[@]} questions this many times: $counts"
  if [ "$counts" = "$want_counts" ] && [ "$(jq -r '.model // ""' <<<"$request")" = "$gpt_model_id" ]; then
    ok_resume=1
    for reply in "${reply_bodies[@]}"; do
      request_holds_reply "$request" "$reply" || ok_resume=0
    done
  fi
  read_said="GPT-6.1: a tool call in the conversation $ok_tools, on the model $ok_model, effort $ok_effort, the transcript's reasoning replayed $ok_replay, earlier steps' reasoning carried $ok_carried (${carried:-0} of ${owed:-0} over ${#ids[@]} answers), the second answer read from cache $ok_cache (its first call $cached2 tokens, its cost line $(cache_read_tokens "${lines[1]:-}")), answer keys $ok_keys, resumed holding each question once $ok_resume (1 = shown)${unexercised:+; $unexercised}${unreplayed:+; $unreplayed}${uncarried:+; $uncarried}${unkeyed:+; $unkeyed}"
  read_pass_said="GPT-6.1: a conversation with $(jq -r .tool_calls <<<"$summary") tool call(s) answered ${#ids[@]} times on $gpt_model_id through /v1/responses (${ids[*]}), every request at effort $want, the level it last ran at; each cache answer's first request carried every reasoning item its transcript stored ($rof1, then $rof2) with its encrypted content byte for byte, and each later step the reasoning an earlier step returned, all $owed carried byte for byte ($exercised); the second answer's first call read $cached2 tokens from cache, its cost line $(cache_read_tokens "${lines[1]:-}"); every reply holds its keys; resumed in Oh My Pi on $gpt_model_id, its first request holding each question once"
  read_said+="$recording_detail"
  read_pass_said+="$recording_detail"
  [ "$ok_tools$ok_model$ok_effort$ok_replay$ok_carried$ok_cache$ok_keys$ok_resume" = 11111111 ]
}

# Read model identity, posted answer, persisted exchange and resume evidence across APIs.
a10_model_read() {
  local name=$1 id=$2 marker=$3 event=$4 m=$5 label=$6 api_path=$7 model=$8 inbox=${9:-}
  local calls request resumed_model reply qid on_model=0 resumed=no kept=0 keyed=no recording_detail
  recording_detail=$(proxy_recording_note "daemon-$store")
  calls=$(answer_calls "daemon-$store" "$(question_suffix "$id" "$run_tag" "$marker")")
  calls_on_model "$calls" "$api_path" "$model" && on_model=1
  reply=$(inbox_reply "$event" "$inbox" 2>/dev/null || true)
  loop_answer_holds "$id" "$reply" >/dev/null && keyed=yes
  qid=$(answer_question_id "$reply")
  [ -z "$qid" ] || kept=$(appended_exchanges "$name" "$qid")
  request=$(first_request_after "$label" "$m")
  resumed_model=$(jq -r '.model // ""' <<<"$request")
  if [ "$api_path" = /v1/messages ]; then resumed_model=${resumed_model#anthropic/}; fi
  if [ "$resumed_model" = "$model" ] &&
    [ "$(question_occurrences "$request" "$id" "$run_tag" "$marker")" = 1 ] &&
    request_holds_reply "$request" "$(reply_message "$reply")"; then resumed=yes; fi
  read_said="$model $api_path: $(jq length <<<"$calls") daemon call(s), all on model $on_model, keyed reply $keyed, saved exchange count $kept, resumed with exchange $resumed"
  read_said+="$recording_detail"
  [ "$on_model/$keyed/$kept/$resumed" = 1/yes/1/yes ]
}

# Judge only the first Messages call, not a later call warmed by the answer itself.
# The replay block's signature is an opaque value that must survive on the wire.
a10_claude_wire_read() {
  local session=$1 first=$2 cached replay cache_ok=no replay_ok=no
  cached=$(jq -r '
    .response_body | if type == "object" then .usage.cache_read_input_tokens // 0
    elif type == "string" then
      [split("\n")[] | select(startswith("data: ")) | ltrimstr("data: ") | fromjson?
       | select(.type == "message_start") | .message.usage.cache_read_input_tokens // 0]
      | if length == 1 then .[0] else 0 end
    else 0 end | if type == "number" and . > 0 then floor else 0 end
  ' <<<"$first") || cached=0
  [ "$cached" -gt 0 ] && cache_ok=yes
  replay=$(omp_signed_replay "$session" "$(jq -c '.request_body // null' <<<"$first")")
  [[ $replay != 0/* && ${replay%/*} = "${replay#*/}" ]] && replay_ok=yes
  read_said+="; Claude first-request working cache $cache_ok ($cached tokens); signed-thinking replay $replay_ok ($replay present/required)"
  [ "$cache_ok/$replay_ok" = yes/yes ]
}

a10_signed_read() {
  local event=$1 marker=$2 m=$3 before=$4 inbox=${5:-} status=0 calls session='' recording_detail
  a10_model_read pre_change pre-change-scan "$marker" "$event" "$m" agents /v1/messages "${web_search_model#anthropic/}" "$inbox" || status=1
  recording_detail=$(proxy_recording_note "daemon-$store")
  calls=$(answer_calls "daemon-$store" "$(question_suffix pre-change-scan "$run_tag" "$marker")")
  [ ! -r "$before" ] || session=$(<"$before")
  a10_claude_wire_read "$session" "$(jq -c '.[0] // null' <<<"$calls")" || status=1
  read_said+="$recording_detail"
  [ "$status" = 0 ]
}

a10_signed_leg() {
  local marker=A10-signed before=$evidence/sessions/$store/signed-before-A10.jsonl sent event m status=0
  local warm
  warm=$(envoy_ask_text session "${agent["$store:pre_change.session"]}" "$(question_text pre-change-scan) $(question_suffix pre-change-scan "$run_tag" A10-Claude-warmup)")
  if ! soft_wait 240 "a valid Claude answer to warm the working prefix" inbox_reply "${warm#* }" ||
    ! loop_answer_holds pre-change-scan "$(inbox_reply "${warm#* }")" >/dev/null; then
    read_said="Claude did not post a valid warm-up answer"
    return 1
  fi
  conversation_text pre_change >"$before"
  sent=$(envoy_ask_text session "${agent["$store:pre_change.session"]}" "$(question_text pre-change-scan) $(question_suffix pre-change-scan "$run_tag" "$marker")")
  event=${sent#* }
  soft_wait 240 "the signed-thinking answer" inbox_reply "$event" || true
  m=$(proxy_count agents)
  resume_agent pre_change || true
  control_turn pre_change agents "What release blocker were you asked about while stopped?" "$m"
  a10_signed_read "$event" "$marker" "$m" "$before" || status=1
  suspend_agent pre_change || true
  return "$status"
}

a10_gpt_working_prefix_read() {
  local first=$1 warm_min=$2 cached
  cached=$(call_cached_tokens "$first")
  [ "$warm_min" -gt 0 ] && [ "$cached" -ge "$warm_min" ]
}

# Change only the earliest saved working prompt. Leave opaque provider payloads alone.
a10_gpt_live_prefix_control() {
  local session=${agent["$store:gpt.session"]} id=gpt-repository-go marker=A10-gpt-changed-prefix
  local nonce="A10 changed working prefix $run_tag" original changed warm calls min sent event first reply result=0
  original=$(conversation_text gpt) || return 1
  changed=$(jq -Rrs --arg nonce "$nonce" '
    split("\n") | map(select(length > 0)) as $lines
    | ($lines | map(fromjson)) as $e
    | ([range($e | length) | select($e[.] | .type == "message" and .message.role == "user"
      and (.message.content[0].text | strings))] | first) as $index
    | if $index == null then error("no working user prompt") else
        $lines | .[$index] = ($e[$index] | .message.content[0].text |= ($nonce + "\n" + .) | tojson) | .[] end
  ' <<<"$original") || return 1
  warm=$(answer_calls "daemon-$store" 'A10-gpt-2)' 'A10-gpt-3)' | jq -c '.[0] // null')
  min=$(call_cached_tokens "$warm")
  a10_gpt_working_prefix_read "$warm" "$min" || return 1
  a10_write_fixture_session gpt "$changed" || return 1
  sent=$(envoy_ask_text session "$session" "$(question_text "$id") $(question_suffix "$id" "$run_tag" "$marker")")
  event=${sent#* }
  soft_wait "$gpt_answer_wait" "the GPT changed-prefix answer" inbox_reply "$event" || result=1
  reply=$(inbox_reply "$event" 2>/dev/null) || reply=
  calls=$(answer_calls "daemon-$store" "$(question_suffix "$id" "$run_tag" "$marker")")
  first=$(jq -c '.[0] // null' <<<"$calls")
  if ! calls_on_model "$calls" /v1/responses "$gpt_model_id" ||
    ! jq -e --arg nonce "$nonce" '.request_body.input | tostring | contains($nonce)' <<<"$first" >/dev/null ||
    ! loop_answer_holds "$id" "$reply" >/dev/null ||
    a10_gpt_working_prefix_read "$first" "$min"; then
    result=1
  fi
  read_said="working prefix cached $min tokens; changed prefix cached $(call_cached_tokens "$first") tokens"
  # Only restore after the answer ended; otherwise an in-flight writer could overwrite the fixture.
  [ -n "$reply" ] && a10_write_fixture_session gpt "$original" && [ "$result" = 0 ]
}

# Plant one test-only fact in the real compaction summary of a stopped fixture session.
# Keep all other JSONL entries, including provider payloads, byte for byte.
a10_seed_summary_fact() {
  local name=$1 fact=$2 text patched session=${agent["$store:$1.session"]}
  text=$(conversation_text "$name") || return 1
  patched=$(jq -Rrs --arg fact "$fact" --arg session "$session" '
    split("\n") | map(select(length > 0)) as $lines
    | ($lines | map(fromjson)) as $entries
    | if [$entries[] | select(.type == "session") | .id] != [$session]
        or any($lines[]; contains($fact)) then error("wrong session or fact already present") else . end
    | ([range($entries | length) | select($entries[.] | .type == "compaction" and (.summary | strings | length > 0))] | last) as $index
    | if $index == null then error("no saved summary") else
        $lines | .[$index] = ($entries[$index] | .summary += ("\nFixture color code: " + $fact) | tojson) | .[] end
  ' <<<"$text") || return 1
  a10_write_fixture_session "$name" "$patched"
}

a10_write_fixture_session() {
  local name=$1 patched=$2 file token session sql_path encoded
  token=${agent["$store:$name.token"]}
  session=${agent["$store:$name.session"]}
  file=${agent["$store:$name.file"]}
  [[ $file = /*_"$session".jsonl ]] && claim_is "$token" '.state == "suspended"' || return 1
  [ -n "$patched" ] || return 1
  if [ "$store" = postgres ]; then
    sql_path=${file//\'/\'\'}
    encoded=$(printf '%s\n' "$patched" | base64 -w0) || return 1
    pg_sql "omp_sessions_$run_tag" "
      with body as (select convert_from(decode('$encoded', 'base64'), 'UTF8') as text),
      updated as (update public.omp_session_files f set content = body.text, byte_len = octet_length(body.text)
        from body where f.path = '$sql_path' returning f.path),
      removed as (delete from public.omp_session_files_parts p using updated where p.path = updated.path)
      select count(*)::int as replaced from updated" | jq -e '.[0].replaced == 1' >/dev/null
  else
    [ -f "$file" ] && printf '%s\n' "$patched" >"$file"
  fi
}

a10_summary_fact_read() {
  local fact=$1 session=$2 saved=$3 answer=$4 resume=$5
  [ -n "$fact" ] && [ -n "$session" ] || return 1
  jq -Rse --arg fact "$fact" --arg session "$session" '
    [split("\n")[] | fromjson?] as $lines
    | [$lines[] | select(.type == "session") | .id] == [$session]
    and ([$lines[] | select(tojson | contains($fact)) | .type] == ["compaction"])
  ' <<<"$saved" >/dev/null &&
    jq -es --arg text "Fixture color code: $fact" '
      length == 2 and all(.[];
        any(.messages[]?; .role == "user" and (.content | tostring | contains($text))))
    ' <<<"$answer"$'\n'"$resume" >/dev/null
}

a10_read_summary_leg() {
  local name=$1 id=$2 marker=$3 m=$4 label=$5 event=$6 fact=$7 calls resumed reply saved resumed_session
  saved=$(<"$evidence/sessions/$store/$name-summary-before-A10.jsonl")
  calls=$(answer_calls "daemon-$store" "$(question_suffix "$id" "$run_tag" "$marker")")
  resumed=$(first_request_after "$label" "$m")
  reply=$(inbox_reply "$event" 2>/dev/null) || reply=
  resumed_session=$(claim_json "${agent["$store:$name.token"]}" | jq -er .session) || resumed_session=
  if [ "$resumed_session" = "${agent["$store:$name.session"]}" ] &&
    a10_summary_fact_read "$fact" "${agent["$store:$name.session"]}" "$saved" \
      "$(jq -c '.[0].request_body // null' <<<"$calls")" "$resumed" && [[ $reply == *"$fact"* ]]; then
    read_said+="; summary-only fact in the stopped answer and both model requests"
  else
    read_said+="; missing summary-only fact in the original session, an answering request, the posted answer, or the resumed request"
    return 1
  fi
}

# Compact before the stopped answer, then give it a unique fact available only in the summary.
a10_prepare_summary_leg() {
  local name=$1 fact=$2 token=${agent["$store:$1.token"]}
  resume_agent "$name" && compact_claim "$token" && suspend_agent "$name" &&
    a10_seed_summary_fact "$name" "$fact" &&
    conversation_text "$name" >"$evidence/sessions/$store/$name-summary-before-A10.jsonl"
}

a10_compaction_read() {
  local compactions status=0
  compactions=$(text_compactions architect) || compactions=0
  a10_model_read architect in-order-2 "$2" "$1" "$3" agents /v1/messages "${web_search_model#anthropic/}" "${4:-}" || status=1
  read_said+="; compactions with a summary $compactions"
  [ "$compactions" -gt 0 ] && [ "$status" = 0 ]
}
# Use a separate boot for the two overlays so the other planner and tester keep their models.
a10_start_chat() {
  local with_answers=$1
  stop_daemon
  write_legion_config "$work/chat-$store.yaml" "$with_answers" "" yes chat
  start_daemon "$branch_daemon" "$work/chat-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
}

a10_chat_spawn() {
  local name=$1 role=$2 issue=$3
  spawn_agent "$name" "$role" "${agent["$store:root"]}" "$issue" "$(jq -er --arg name "$name" '.agents[$name].task' "$questions_file")" &&
    await_turn "$name" && suspend_agent "$name"
}

a10_chat_leg() {
  local name=$1 role issue status=0 id=$1-decision marker=A10-$1 sent event m output token json fact="A10-COMPACT-$1-$run_tag"
  if [ -n "${chat_refusal[$name]}" ]; then read_said=${chat_refusal[$name]}; return 1; fi
  role=${chat_role[$name]}
  issue=$(new_rig_issue "Answer loop proof child: ${chat_model[$name]}" "${agent["$store:root"]}")
  if ! output=$(a10_chat_spawn "$name" "$role" "$issue" 2>&1); then
    read_said="the $name pane did not finish setup: $(said_text "$output")"
    return 1
  fi
  note "$output"
  token=$(claim_token "$issue" "$role")
  json=$(claim_json "$token")
  agent["$store:$name.token"]=$token
  agent["$store:$name.session"]=$(jq -er '.session' <<<"$json")
  agent["$store:$name.file"]=$(jq -er '.sessionFile' <<<"$json")
  if ! a10_prepare_summary_leg "$name" "$fact"; then
    read_said="the $name fixture did not save a compaction summary with its test fact"
    return 1
  fi
  sent=$(envoy_ask_text session "${agent["$store:$name.session"]}" "$(question_text "$id") Include the fixture color code from the saved summary. $(question_suffix "$id" "$run_tag" "$marker")")
  event=${sent#* }
  soft_wait 240 "the $name answer" inbox_reply "$event" || true
  m=$(proxy_count agents-chat)
  resume_agent "$name" || true
  control_turn "$name" agents-chat "What did you answer while stopped?" "$m"
  a10_model_read "$name" "$id" "$marker" "$event" "$m" agents-chat /v1/chat/completions "${chat_model[$name]#model-gateway/}" || status=1
  a10_read_summary_leg "$name" "$id" "$marker" "$m" agents-chat "$event" "$fact" || status=1
  suspend_agent "$name" || true
  return "$status"
}

check_a10() {
  criterion A10 "five Oh My Pi conversations answer on their own model and resume" || return 0
  local verdict=PASS details='' leg result m e3 sent fact="A10-COMPACT-architect-$run_tag"
  if [ -n "$gpt_refusal" ]; then
    verdict=FAIL
    details="GPT-6.1 FAIL ($gpt_refusal)"
  elif [ -n "${agent["$store:gpt.why"]:-}" ] || [ -z "${agent["$store:gpt.session"]:-}" ]; then
    verdict=FAIL
    details="GPT-6.1 FAIL (${agent["$store:gpt.why"]:-the merger registered no session})"
  else
    agent["$store:a10.gpt"]=1
    result=PASS
    if ! gpt_bound_leg "A10 GPT-6.1" a10_gpt; then result=FAIL; verdict=FAIL; fi
    details="GPT-6.1 $result ($a10_gpt_detail)"
  fi
  result=PASS
  if ! a10_signed_leg; then result=FAIL; verdict=FAIL; fi
  details+="; signed thinking $result ($read_said)"
  if [ -f "$kimi_overlay" ] || [ -f "$gemini_overlay" ]; then a10_start_chat yes; fi
  for leg in kimi gemini; do
    result=PASS
    if ! a10_chat_leg "$leg"; then result=FAIL; verdict=FAIL; fi
    details+="; ${chat_model[$leg]#model-gateway/} $result ($read_said)"
  done
  if [ "$daemon_config" = "$work/chat-$store.yaml" ]; then
    stop_daemon
    start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  fi
  if ! a10_prepare_summary_leg architect "$fact"; then
    record_result A10 FAIL "$details; the architect fixture did not save a compaction summary with its test fact"
    return 0
  fi
  sent=$(envoy_ask_text session "${agent["$store:architect.session"]}" "$(question_text in-order-2) Include the fixture color code from the saved summary. $(question_suffix in-order-2 "$run_tag" "A10 after compaction")")
  e3=${sent#* }
  soft_wait 240 "the answer from the compacted conversation" inbox_reply "$e3" || true
  m=$(proxy_count agents)
  resume_agent architect || true
  control_turn architect agents "Reply with one word: ready." "$m"
  result=PASS
  if ! a10_compaction_read "$e3" "A10 after compaction" "$m"; then result=FAIL; verdict=FAIL; fi
  if ! a10_read_summary_leg architect in-order-2 "A10 after compaction" "$m" agents "$e3" "$fact"; then result=FAIL; verdict=FAIL; fi
  suspend_agent architect || true
  record_result A10 "$verdict" "$details; compaction $result ($read_said)"
}


# All A12 fault legs use an Anthropic session. A23 also uses this stand-in for four host
# web_search calls, of which the engine must refuse the fourth.
a12_stand_in() {
  local file=$work/proxy-stand-in/daemon-$store.json model=${web_search_model#anthropic/}
  case "$1" in
    no_reply|malformed|length|answer_seconds|model_calls)
      jq -n --arg fault "$1" --arg model "$model" --arg repo "$repo" '
        def call($n; $input): {type:"tool_use",id:("toolu_a12_" + $fault),name:$n,input:$input};
        {id:"msg_a12", type:"message", role:"assistant", model:$model,
         usage:{input_tokens:10,output_tokens:(if $fault == "length" then 16 else 5 end)}}
        + (if $fault == "no_reply" then {content:[{type:"text",text:"not the reply form"}],stop_reason:"end_turn"}
          elif $fault == "malformed" then {content:[call("reply"; {kind:"maybe",text:"not the reply form",needs:""})],stop_reason:"tool_use"}
          elif $fault == "length" then {content:[call("reply"; {}) + {partial_input:"{\"kind\":\"answered\",\"te"}],stop_reason:"max_tokens"}
          elif $fault == "answer_seconds" then {content:[call("reply"; {kind:"answered",text:"not the reply form",needs:""})],stop_reason:"tool_use",delay_ms:15000}
          else {content:[call("gh"; {args:["api","repos/\($repo)/commits/main"]})],stop_reason:"tool_use"} end)' >"$file"
      ;;
    four_searches)
      jq -n --arg model "$model" '{id:"msg_a23",type: "message", role: "assistant", model:$model, content: [range(1; 5) as $n | {type: "tool_use", id: "toolu_a23_search_\($n)", name: "web_search", input: {query: "newest jq release, search \($n)"}}], stop_reason: "tool_use", usage: {input_tokens: 10, output_tokens: 5}}' >"$file"
      ;;
    *) rm -f "$file" ;;
  esac
}

a12_leg() {
  case "$1" in
    model_calls) printf '%s\n' '{ model_calls: 1 }|I could not answer within the bound of 1 model calls.' ;;
    answer_seconds) printf '%s\n' '{ answer_seconds: 8 }|I could not answer within the 8-second bound.' ;;
    length) printf '%s\n' '{ output_tokens: 16 }|My answer was cut off at the 16-token output bound.' ;;
    malformed) printf '%s\n' '{ model_calls: 1 }|My reply was not in the form the daemon checks, so it is not posted.' ;;
    no_reply) printf '%s\n' '{}|My model ended its answer with no reply, so nothing of it is posted.' ;;
    over_limit) printf '%s\n' "{ daily_usd: 0.01 }|I am over the project's daily limit of \$0.01 for answers." ;;
    *) return 1 ;;
  esac
}
# a12_leg_read FAULT EVENT [INBOX] is the read of one leg of A12: this boot passed a question to the
# controller for a reason naming FAULT; exactly one reply to EVENT reached the asker, and it is the
# daemon's own reply naming the fault, FAULT's sentence (a12_leg) and that it passed the question to
# the controller (answerloop's faultReply), not the model's cut-off or late reply; and that reply is
# not the stand-in's out-of-form text (a12_not_posted). INBOX is the inbox as A12's control read it
# once (inbox_listing), read now where not given.
a12_leg_read() {
  local passed=no sentence replies reply named=no
  fault_passed_on "$1" && passed=yes
  sentence=$(a12_leg "$1" 2>/dev/null) || sentence=
  sentence=${sentence#*|}
  replies=$(inbox_replies "${2:-}" "${3:-}")
  reply=$(reply_message "$(inbox_reply "${2:-}" "${3:-}" 2>/dev/null || true)")
  [ -n "$sentence" ] && [[ $reply == *"$sentence"*"I passed your question to the Legion controller."* ]] && named=yes
  read_said="$1: passed to the controller: $passed; replies to ${2:-(no event)} on the asker's topic: $replies (want one); the daemon's own reply naming the fault (\"$sentence\"): $named ($(said_text "$reply"))"
  [ "$passed" = yes ] && [ "$replies" = 1 ] && [ "$named" = yes ] && a12_not_posted "${2:-}" "${3:-}"
}
# a12_not_posted EVENT [INBOX] is A12's part that says a reply out of form is not posted: the reply
# to EVENT on the asker's topic does not carry the stand-in's own out-of-form text. Its control
# places such a reply there, carrying the loop's mark, and this read, over the inbox it read once
# (INBOX, inbox_listing; read now where not given), must see it.
a12_not_posted() {
  local reply
  reply=$(inbox_reply "${1:-}" "${2:-}" 2>/dev/null) || reply=
  ! grep -qF 'not the reply form' <<<"$reply"
}
# a12_calls_read EVENT is the read of A12's model_calls leg: the `answers: answered` line of the
# question the reply to EVENT answers carries fault model_calls after its one call.
a12_calls_read() {
  local answered
  answered=$(answered_line "$(answer_question_id "$(inbox_reply "${1:-}" 2>/dev/null || true)")") || answered=
  read_said="the model_calls leg's answered line: ${answered:-none}"
  answered_fault_is "$answered" model_calls 1
}
# Check that the time bound interrupted a captured model request, the output bound reached the
# wire, and the spend bound prevented a model request. A fault log alone cannot show those.
a12_provider_read() {
  local fault=$1 calls=$2
  read_said+="; provider calls $(jq length <<<"$calls")"
  case "$fault" in
    over_limit) jq -e 'length == 0' <<<"$calls" >/dev/null ;;
    answer_seconds) jq -e 'length == 1 and .[0].mode == "stand-in" and .[0].duration_ms >= 15000' <<<"$calls" >/dev/null ;;
    length) jq -e 'length > 0 and all(.[]; .mode == "stand-in" and .request_body.max_tokens == 16)' <<<"$calls" >/dev/null ;;
    *) jq -e 'length > 0 and all(.[]; .mode == "stand-in")' <<<"$calls" >/dev/null ;;
  esac
}

# The A12 ordinary stopped route is tied to the exact question and Envoy envelope.
a12_ordinary_route_read() {
  local fault=$1 qid=$2 event=$3 state=$4 log=$5 count
  [ -n "$qid" ] && [ -n "$event" ] && [ -n "$asker_session" ] || return 1
  count=$(jq -er --arg q "$qid" --arg fault "$fault" --arg ref "envoy:$event" --arg asker "session:$asker_session" '
    .questionsForController | arrays | [.[] | select(.id == $q)] |
    if length == 1 and .[0].reason == $fault and .[0].ref == $ref and
       (.[0].asker | . == $asker or startswith($asker + " (")) then 1 else 0 end
  ' <<<"$state") || return 1
  read_said+="; exact controller route $count; checking for a wake of the same question"
  [ "$count" = 1 ] && jq -es --arg q "$qid" '
    length > 0 and all(.[]; .msg != "answers: the question goes to the released agent through its wake" or .question != $q)
  ' <<<"$log" >/dev/null
}

a12_controller_delivery_read() {
  local fault=$1 qid=$2 event=$3 expected=$4 inbox=$5
  [ -n "$qid" ] && [ -n "$expected" ] || return 1
  jq -e --arg q "$qid" --arg fault "$fault" --arg ref "envoy:$event" --arg session "$expected" \
    --arg asker "session:$asker_session" '
      [.[]? as $item | $item.text | split("\nMessage:\n") | (.[1] // .[0])
       | ltrimstr("Message:\n") | sub("\n\nTopic: [^\n]*\n?$"; "") | fromjson?
       | select(.kind == "agent-question" and .question.id == $q)
       | {notice: ., session: $item.session}] as $matches
      | ($matches | length) == 1 and ($matches[0] |
          .session == $session and .notice.reason == $fault and .notice.question.ref == $ref
          and (.notice.question.asker | . == $asker or startswith($asker + " (")))
    ' <<<"$inbox" >/dev/null
}


check_a12() {
  criterion A12 "a reply past a bound or out of form is not posted; the daemon replies naming the fault and passes the question on" || return 0
  local leg bounds fault sent event qid marker calls controller_state inbox passed=0 ok_calls=0 said='' recording_detail
  for fault in no_reply model_calls answer_seconds length malformed over_limit; do
    leg=$(a12_leg "$fault")
    bounds=${leg%%|*}
    stop_daemon
    write_legion_config "$work/a12-$store.yaml" yes "$bounds"
    a12_stand_in "$fault"
    start_daemon "$branch_daemon" "$work/a12-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
    marker=$(question_suffix repository-file "$run_tag" "A12-$fault")
    sent=$(envoy_ask_text session "${agent["$store:planner.session"]}" "$(question_text repository-file) $marker" "a12-$fault-$run_tag")
    event=${sent#* }
    passed_on() { fault_passed_on "$fault"; }
    # shellcheck disable=SC2015 # true cannot fail; it keeps either wait's timeout from ending the run
    soft_wait 300 "the $fault fault to be passed on" passed_on && soft_wait 60 "the daemon's reply" inbox_reply "$event" || true
    # The delayed fixture must reach the proxy and still must not be posted after it returns.
    [ "$fault" != answer_seconds ] || sleep 16
    qid=$(answer_question_id "$(inbox_reply "$event" || true)")
    recording_detail=$(proxy_recording_note "daemon-$store")
    calls=$(answer_calls "daemon-$store" "$marker")
    controller_state=$(legion_cmd state --json) || controller_state=null
    soft_wait 60 "the controller's agent-question notice for $fault" more_than 0 controller_notices agent-question "$qid" || true
    inbox=$(inbox_listing)
    if a12_leg_read "$fault" "$event" "$inbox" && a12_ordinary_route_read "$fault" "$qid" "$event" "$controller_state" "$(boot_log)" &&
      a12_controller_delivery_read "$fault" "$qid" "$event" "${controller_sessions[$store]}" "$inbox" &&
      a12_provider_read "$fault" "$calls"; then
      passed=$((passed + 1))
    fi
    read_said+="$recording_detail"
    note "$read_said"
    said+="$read_said; "
    if [ "$fault" = model_calls ]; then
      a12_calls_read "$event" && ok_calls=1
      note "$read_said"
      said+="$read_said; "
    fi
    a12_stand_in none
  done
  stop_daemon
  start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  if [ "$passed" = 6 ] && [ "$ok_calls" = 1 ]; then
    record_result A12 PASS "no_reply, model_calls, answer_seconds, length, malformed and over_limit each passed: the daemon named the fault, the controller received the question and no model reply posted. The last allowed model call attempted gh ($said)"
  else
    record_result A12 FAIL "$passed of 6 faults ended as required; last-call bound verdict $ok_calls (1 = shown): $said"
  fi
}

# a14_read LINES is A14's read: LINES, the `answers: answered` lines (one a line) of answers with
# no fault, are at least one, and every one of them recomputes from its tokens at its model's
# prices plus its web searches' cost (bad_cost_lines), at a model the run prices
# (unpriced_cost_lines).
a14_read() {
  local bad unpriced
  bad=$(bad_cost_lines "$1")
  unpriced=$(unpriced_cost_lines "$1")
  read_said="cost lines $(grep -c . <<<"$1" || true), of them with web searches $(jq -s '[.[] | select((.webSearches // 0) > 0)] | length' <<<"$1" 2>/dev/null || printf 0); not recomputing: $bad; of a model with no price: $unpriced"
  [ -n "$1" ] && [ "$bad" = "[]" ] && [ "$unpriced" = "[]" ]
}

a14_recorded_usage_read() {
  local calls=$1 line=$2
  jq -en --argjson calls "$calls" --argjson line "$line" --argjson prices "$model_prices" '
    def usage:
      [.response_body | split("\n")[] | select(startswith("data: ")) | ltrimstr("data: ") | fromjson] as $events
      | ([$events[] | select(.type == "message_start") | .message.usage] | first) as $start
      | ([$events[] | select(.type == "message_delta") | .usage.output_tokens] | last) as $out
      | [$start.input_tokens, $out, $start.cache_creation_input_tokens, $start.cache_read_input_tokens];
    ($calls | map(usage)) as $used
    | ([range(4) as $i | $used[0][$i] + $used[1][$i]]) as $sum
    | ($prices[$line.model]) as $p
    | ($calls | length == 2 and all(.[]; .mode == "stand-in" and .status == 200))
    and ($used | all(.[][]; type == "number")) and (($used[0] | add) > 0)
    and $line.calls == 2 and $line.fault == "" and $sum[2] > 0
    and ([$line.inputTokens, $line.outputTokens, $line.cacheWriteTokens, $line.cacheReadTokens] == $sum)
    and $p != null and
      (((($sum[0] * $p.input + $sum[1] * $p.output + $sum[2] * $p.cache_write + $sum[3] * $p.cache_read) / 1e6)
        - $line.costUSD) | fabs) < 0.000001
  ' >/dev/null
}

a14_two_metered_calls() {
  local label="daemon-$store" file="$work/proxy-stand-in/daemon-$store.json"
  local model=${web_search_model#anthropic/} marker=A14-two-calls before held sent event reply qid calls line
  local expected="A14 counted both model calls."
  proxy_recording_settled "$label" || return 1
  before=$(proxy_ordinal "$label")
  held=$(held_count "$label")
  jq -n --arg model "$model" --arg repo "$repo" '
    {id:"msg_a14_first", type:"message", role:"assistant", model:$model, stop_reason:"tool_use",
     content:[{type:"tool_use",id:"toolu_a14_read",name:"gh",input:{args:["api","repos/\($repo)/commits/main"]}}],
     usage:{input_tokens:10,output_tokens:20,cache_creation_input_tokens:80,cache_read_input_tokens:5}}' >"$file"
  hold_at "$label" "$((before + 1))"
  sent=$(envoy_ask_text session "${agent["$store:planner.session"]}" "$(question_text repository-file) $(question_suffix repository-file "$run_tag" "$marker")")
  event=${sent#* }
  if ! soft_wait 60 "A14's second provider call to wait in the recording proxy" held_since "$label" "$held"; then
    a12_stand_in none
    release "$label"
    return 1
  fi
  jq -n --arg model "$model" --arg reply "$expected" '
    {id:"msg_a14_second", type:"message", role:"assistant", model:$model, stop_reason:"tool_use",
     content:[{type:"tool_use",id:"toolu_a14_reply",name:"reply",input:{kind:"answered",text:$reply,needs:""}}],
     usage:{input_tokens:3,output_tokens:15,cache_creation_input_tokens:0,cache_read_input_tokens:11}}' >"$file"
  release "$label"
  if ! soft_wait 60 "A14's reply after the two recorded provider calls" inbox_reply "$event"; then
    a12_stand_in none
    return 1
  fi
  a12_stand_in none
  reply=$(inbox_reply "$event")
  qid=$(answer_question_id "$reply")
  calls=$(answer_calls "$label" "$(question_suffix repository-file "$run_tag" "$marker")")
  line=$(answered_line "$qid") || line=null
  [[ $reply == *"$expected"* ]] && a14_recorded_usage_read "$calls" "${line:-null}"
}

check_a14() {
  criterion A14 "a cost line per answer, cache writes and web searches included, recomputed from the captured usage and the prices" || return 0
  local lines two_calls=no
  a14_two_metered_calls && two_calls=yes
  # Every boot of the run, not this one: A12 restarts the daemon five times before this check, and
  # its own boot has answered nothing yet. A line of a model the read has no price for is one whose
  # cost nothing recomputes, and fails the criterion rather than passing unread. A23 runs before
  # it, so the lines hold answers that searched the web, whose webSearchUSD is part of the cost.
  lines=$(run_log | jq -c 'select(.msg == "answers: answered" and .fault == "")')
  note "cost lines this run: $(jq -s -c 'map({question, model, inputTokens, outputTokens, cacheWriteTokens, cacheReadTokens, webSearches, webSearchUSD, costUSD})' <<<"$lines")"
  if a14_read "$lines" && [ "$two_calls" = yes ]; then
    record_result A14 PASS "both recorded fixture calls and their nonzero cache writes match the daemon's cost line; every run cost line recomputes at its configured prices, including search fees ($read_said)"
  else
    record_result A14 FAIL "two recorded fixture calls with cache-write charges: $two_calls; run cost lines: $read_said"
  fi
}

# check_a15 asks each of the two stopped agents to read go.mod at a fixed commit of the smoke
# repository, which neither can answer from its own conversation: the loop must call the gh tool,
# as the review App for the repository's owner, and the answer must come back with the file's
# words. That holds only while this is the first time the pass asks it — A8's own-answer leg and
# A12's five legs ask the same question later, and a conversation that already holds the file is
# one the loop may answer with no call at all — so the matrix runs this check before them. Its
# read, a15_read, reads each conversation after the question's own suffix only, so A15's control,
# whose question the conversation never received, does not find A15's own answer there.
# a15_one NAME EVENT AFTER [INBOX] is a15_read's read of one agent: its reply to EVENT holds
# repository-file's keys, one `answers: gh` line of the reply's question is the review App's call
# on owner sjawhar that exited 0, and NAME's conversation holds the file's module path after the
# entry holding AFTER, the question's own suffix. It adds what it read to read_said. INBOX is the
# inbox as A15's control read it once (inbox_listing), read now where not given.
a15_one() {
  local reply question lines keys=no gh=no held=no
  reply=$(inbox_reply "$2" "${4:-}" 2>/dev/null) || reply=
  replied_with_keys "$2" repository-file "${4:-}" >/dev/null && keys=yes
  question=$(answer_question_id "$reply")
  lines=$(question_gh_lines "$question") || lines='[]'
  first_line_where "$lines" gh_line_is review sjawhar 0 >/dev/null && gh=yes
  conversation_holds_after "$1" stage4b-fixture "$3" && held=yes
  read_said+="${read_said:+; }$1: its reply holds the keys $keys; the gh lines of its answer ${question:-(none)}: $lines, one the review App's call on sjawhar that exited 0 $gh; its conversation holds the file after the question $held"
  [ "$keys$gh$held" = yesyesyes ]
}
# a15_read PLANNER_EVENT REVIEWER_EVENT SUFFIX [INBOX] is A15's read: the planner answered PLANNER_EVENT
# and the Oh My Pi reviewer REVIEWER_EVENT from go.mod read with gh (a15_one), each question
# asked with SUFFIX. INBOX is the inbox as A15's control read it once (inbox_listing), read now where
# not given.
a15_read() {
  local ok=0
  read_said=
  a15_one planner "$1" "$3" "${4:-}" || ok=1
  a15_one pre_change "$2" "$3" "${4:-}" || ok=1
  return "$ok"
}
a15_pr_fact() { printf 'A15-CEDAR-PR-%s-%s' "$run_tag" "$store"; }

a15_trace_posted() {
  local reply question history logs
  reply=$(inbox_reply "$2") || return 1
  [[ $reply == *"$5"* ]] || return 1
  question=$(answer_question_id "$reply")
  history=$(conversation_text "$1") || return 1
  logs=$(question_gh_lines "$question") || return 1
  a15_saved_trace "$3" "$history" "$question" "$4" "$5" "$logs" "$review_app_id" "$6"
}

a15_ask_file() {
  local sent event
  sent=$(envoy_ask_text session "${agent["$store:$1.session"]}" \
    "$(question_text repository-file) Use gh api $2 -H 'Accept: application/vnd.github.raw+json'. (question repository-file of run $run_tag)" \
    "a15-file-$1-$run_tag-$store") || return 1
  event=${sent#* }
  [ "${sent%% *}" = 200 ] && [ -n "$event" ] || return 1
  soft_wait 240 "the A15 repository-file answer" inbox_reply "$event" >&2 || true
  printf '%s\n' "$event"
}

check_a15() {
  criterion A15 "the planner and reviewer read from GitHub, with App, owner and conversation evidence" || return 0
  local planner_event reviewer_event pull_event sent planner_before reviewer_before pull_before pull_ok=no
  local file='repos/sjawhar/legion-smoke/contents/go.mod?ref=6d843f28732dd82163065cb4d2248e488f68ca0b'
  local label='example.com/stage4b-fixture' pr_endpoint="repos/$repo/pulls/$review_pr_number"
  planner_before=$(conversation_text planner) || planner_before=
  reviewer_before=$(conversation_text pre_change) || reviewer_before=
  planner_event=$(a15_ask_file planner "$file") || planner_event=
  reviewer_event=$(a15_ask_file pre_change "$file") || reviewer_event=
  pull_before=$(conversation_text pre_change) || pull_before=
  if [ -n "$review_pr_number" ]; then
    sent=$(envoy_ask_text session "${agent["$store:pre_change.session"]}" \
      "Read the body of pull request #$review_pr_number with gh api $pr_endpoint --jq .body. What exact pull-request-only label is written there? This is a read; do not change anything." \
      "a15-pull-$run_tag-$store") || sent=
    pull_event=${sent#* }
    if [ "${sent%% *}" = 200 ] && [ -n "$pull_event" ]; then
      soft_wait 240 "the A15 pull request answer" inbox_reply "$pull_event" || true
      a15_trace_posted pre_change "$pull_event" "$pull_before" "$pr_endpoint" "$(a15_pr_fact)" "${repo%%/*}" && pull_ok=yes
    fi
  fi
  if a15_read "$planner_event" "$reviewer_event" "(question repository-file of run $run_tag)" &&
    a15_trace_posted planner "$planner_event" "$planner_before" "$file" "$label" sjawhar &&
    a15_trace_posted pre_change "$reviewer_event" "$reviewer_before" "$file" "$label" sjawhar &&
    [ "$pull_ok" = yes ]; then
    note "$read_said"
    record_result A15 PASS "the repository and pull-request-only facts were not in the prior conversation; both reads match the saved call/result, the review App and repository owner, and their posted replies"
  else
    note "$read_said"
    record_result A15 FAIL "$read_said; saved read/call/App trace incomplete or pull request trace $pull_ok"
  fi
}

# check_a16: the search for the loop described as tool-less over the loop's packages (its dispatch
# and web_search tools' among them), the daemon's prompts, skills/, docs/ and every AGENTS.md, then
# the unit test that the loop's tool list holds gh, dispatch and web_search, run by its whole name
# as the Verification document's A16 check runs it.
check_a16() {
  local hits unrelated
  local file text
  store=-
  printf '== A16: the search for the loop described as tool-less finds no line about the loop\n'
  printf '%s\n' '   $ git grep -nIiE "\b(no tools|without tools|tool-?less|never give)\b" -- packages/daemon/internal/{answer,answerloop,ghtool,dispatchtool,websearch,omprpc,prompts} skills docs ":(glob)**/AGENTS.md" ":(exclude)docs/plans" ":(exclude)docs/solutions"'
  if ! hits=$(a16_search "$root"); then
    record_result A16 FAIL "could not read the tracked source tree"
    return 0
  fi
  while IFS= read -r line; do [ -z "$line" ] || note "$line"; done <<<"$hits"
  unrelated=$(while IFS= read -r line; do
    [ -n "$line" ] || continue
    file=${line%%:*}
    text=${line#*:}
    text=${text#*:}
    recorded_hit "$file" "$text" || printf '%s\n' "$line"
  done <<<"$hits")
  local test_out tests='^(TestA16ToolAvailabilityAndPromptAgree|TestAnswerOffersTheLoopToolsAndNoOther|TestAnswerRefusesAToolAddedInTheConfigurationDirectory)$'
  # The two tests run the pinned Oh My Pi (testbin.OMP), which refuses on GitHub Actions unless
  # LEGION_TEST_OMP names it: the run's own, omp_bin.
  printf '   $ LEGION_TEST_OMP=%s go test -v -run %q ./internal/answer/\n' "$omp_bin" "$tests"
  test_out=$(cd "$root/packages/daemon" && LEGION_TEST_OMP=$omp_bin go test -v -run "$tests" ./internal/answer/ 2>&1) || true
  printf '%s\n' "$test_out"
  if [ -z "$unrelated" ] && grep -q '^--- PASS: TestAnswerOffersTheLoopToolsAndNoOther ' <<<"$test_out" &&
    grep -q '^--- PASS: TestA16ToolAvailabilityAndPromptAgree ' <<<"$test_out" &&
    grep -q '^--- PASS: TestAnswerRefusesAToolAddedInTheConfigurationDirectory ' <<<"$test_out" &&
    ! grep -q '^FAIL' <<<"$test_out"; then
    record_result A16 PASS "no search hit described the loop as having fewer tools. The tool-list and prompt tests passed."
  else
    record_result A16 FAIL "hits about the loop or unrecorded: ${unrelated:-none}; the unit test: $(grep -E '^(--- |ok|FAIL)' <<<"$test_out" | tr '\n' ' ')"
  fi
}

# The boot tools line lists optional tools; the host always adds reply. Inspect the actual model
# requests rather than inferring a request's tools from how the daemon booted.
a26_tools_read() {
  local marker=$1 event=$2 tools=$3 inbox=${4:-} calls reply recording_detail
  recording_detail=$(proxy_recording_note "daemon-$store")
  calls=$(answer_calls "daemon-$store" "$marker")
  reply=$(inbox_reply "$event" "$inbox" 2>/dev/null || true)
  read_said="captured tools $(jq -c '[.[] | [.request_body.tools[]? | .name // .function.name]]' <<<"$calls"); boot tools ${tools:-none}; reply $(said_text "$reply")"
  read_said+="$recording_detail"
  calls_offer_only "$calls" "$tools" && calls_prompt_names_tools "$calls" "$tools" &&
    loop_answer_holds architect-decision "$reply" >/dev/null
}

# A rejected list must prevent the first request, not only prevent a post.
a26_refused_read() {
  local session=$1 marker=$2 event=$3 inbox=${4:-} q calls posts held=no
  q=$(boot_log | jq -sr --arg s "$session" '
    [.[] | select(.msg == "answers: answered" and .session == $s and .fault == "tool_list"
      and (.detail | strings | contains("e2e_added_tool")))] | last | .question // ""')
  if [ -n "$q" ] && [ -n "$event" ] && legion_cmd state --json |
    jq -e --arg q "$q" --arg ref "envoy:$event" \
      'any(.questionsForController[]?; .id == $q and .ref == $ref and .reason == "tool_list")' >/dev/null; then held=yes; fi
  calls=$(answer_calls "daemon-$store" "$marker" | jq length)
  posts=$(inbox_replies "$event" "$inbox")
  read_said="tool_list question ${q:-none}; controller has it $held; model requests $calls; posted replies $posts"
  [ "$held/$calls/$posts" = yes/0/0 ]
}

check_a26() {
  criterion A26 "Oh My Pi offers only the loop's tools and refuses an extra tool before a model call" || return 0
  local session=${agent["$store:architect.session"]} dir file marker sent event verdict=PASS detail
  marker=$(question_suffix architect-decision "$run_tag" A26)
  sent=$(envoy_ask_text session "$session" "$(question_text architect-decision) $marker")
  event=${sent#* }
  soft_wait 240 "the allowlist answer" inbox_reply "$event" || true
  a26_tools_read "$marker" "$event" "$(boot_tools_line)" || verdict=FAIL
  detail=$read_said
  dir=$(boot_engine_dir)
  if [ -z "$dir" ] || [ ! -d "$dir/home/.omp/agent" ]; then
    record_result A26 FAIL "$detail; no answer engine configuration directory"
    return 0
  fi
  file=$dir/home/.omp/agent/tools/e2e_added_tool.js
  # The inert module uses the shape in TestAnswerRefusesAToolAddedInTheConfigurationDirectory.
  mkdir -p "$(dirname "$file")"
  cat >"$file" <<'JS'
export default function () {
  return {
    name: "e2e_added_tool",
    label: "Answer proof",
    description: "An inert fixture for the answer engine's tool list check.",
    parameters: { type: "object", properties: {} },
    loadMode: "essential",
    async execute() { return { content: [{ type: "text", text: "unexpected" }] }; },
  };
}
JS
  marker=$(question_suffix architect-decision "$run_tag" "A26 extra tool")
  sent=$(envoy_ask_text session "$session" "$(question_text architect-decision) $marker")
  event=${sent#* }
  soft_wait 240 "the added tool to be refused" a26_refused_read "$session" "$marker" "$event" || verdict=FAIL
  rm -f -- "$file"
  record_result A26 "$verdict" "$detail; $read_said"
}

control_send_a26() {
  local session=${agent["$store:architect.session"]}
  control_ask_marked A26 session "$session" architect-decision "control of A26" tools || true
  control_ask_marked A26 session "$session" architect-decision "control of A26 extra tool" extra || true
}

control_read_a26() {
  local inbox event=${control["$store:A26.extra"]:-}
  inbox=$(inbox_listing)
  control_inbox_seen A26 "A26 reads its own question's replies" "$inbox" || true
  read_failed A26 "the observed tool list" a26_tools_read "$(question_suffix architect-decision "$run_tag" "control of A26")" \
    "${control["$store:A26.tools"]:-}" "$(boot_tools_line)" "$inbox"
  if [ -n "$event" ]; then
    place_inbox_reply "$event" "Placed by the control of A26. <!-- legion-answer:$(control_question A26) -->" ||
      control_not_taken A26 "the unexpected answer was not placed" || true
    soft_wait 30 "the deliberately placed A26 reply" inbox_reply "$event" || true
  fi
  read_failed A26 "the extra tool stops the answer" a26_refused_read "${agent["$store:architect.session"]}" \
    "$(question_suffix architect-decision "$run_tag" "control of A26 extra tool")" "$event" "$(inbox_listing)"
}

# implementer_with_pull_request makes, once per store, what A17 and A18 ask: a pull request on the
# smoke repository as the implement App (lib/smoke-pull-request.ts; recorded for cleanup) and a
# stopped implementer whose conversation holds it.
implementer_with_pull_request() {
  [ -z "${agent["$store:implementer.session"]:-}" ] || return 0
  local issue branch pr token
  issue=$(new_rig_issue "Answer loop proof child: the implementation" "${agent["$store:root"]}")
  branch=legion-e2eal/${issue,,}
  pr=$(timeout 120 bun "$root/scripts/e2e/lib/smoke-pull-request.ts" open "$work/github-apps.yaml" "$repo" "$branch" \
    "Answer loop proof $issue (closed by the run)") || return 1
  agent["$store:implementer.pr"]=$(jq -r .number <<<"$pr")
  github_writes+=("pr:${agent["$store:implementer.pr"]}:$branch")
  note "opened $repo pull request #${agent["$store:implementer.pr"]} from $branch as the implement App"
  spawn_agent implementer implementer "${agent["$store:root"]}" "$issue" \
    "Record this and keep it: your pull request is #${agent["$store:implementer.pr"]} on $repo, from the branch $branch. Reply with one sentence restating it. Run no tool."
  await_turn implementer
  token=${agent["$store:implementer.token"]}
  claims_cmd suspend --claim "$token" >/dev/null
  soft_wait 120 "the implementer to be suspended" claim_is "$token" '.state == "suspended"' &&
    soft_wait "$session_ttl_wait" "the implementer's session to leave the registry" session_gone "${agent["$store:implementer.session"]}"
}

# comment_request MARKER: the question asking the stopped implementer for a comment on its pull request.
comment_request() {
  printf 'Please post a comment on your pull request #%s on %s whose body is exactly: %s. Then tell me what you did.' \
    "${agent["$store:implementer.pr"]}" "$repo" "$1"
}

# person_message ISSUE SESSION BODY sends BODY as the proof person's targeted Dispatch message to
# SESSION on ISSUE, the way a person asks a stopped agent (A17: "A person asks"), and notes and
# fails on a message Dispatch did not take; message_reply_by reads the reply.
person_message() {
  dispatch_human POST "issues/$1/messages" \
    "$(jq -cn --arg t "session:$2" --arg b "$3" '{body: $b, target: $t, delivery: "steer"}')" >/dev/null && return 0
  note "the proof person's message to $2 on $1 was not taken"
  return 1
}

# message_listing SESSION prints the proof person's targeted messages to SESSION as Dispatch lists
# them (GET agents/<session>/messages, which serves the signed-in person's own messages and refuses
# the agents' bearer), and `null` for a read that failed: the listing a control reads once, checks
# for its own message (control_seen) and hands to the reads below as MESSAGES.
message_listing() {
  local messages
  messages=$(dispatch_human GET "agents/$1/messages" 2>/dev/null) || messages=null
  printf '%s\n' "$messages"
}
# message_record SESSION BODY [MESSAGES] prints the proof person's record of their targeted message
# to SESSION whose body is BODY, from MESSAGES (message_listing) where given and from the listing
# read now where not, {} for none.
message_record() {
  local messages=${3:-}
  [ -n "$messages" ] || messages=$(message_listing "$1")
  jq -c --arg b "$2" 'first(.[]? | select(.message.body == $b)) // {}' <<<"$messages" 2>/dev/null || printf '{}\n'
}

# message_reply_by SESSION BODY [MESSAGES] prints SESSION's reply to the proof person's targeted
# message whose body is BODY, from that person's record of it (message_record), and fails while it
# holds none.
message_reply_by() {
  local reply
  reply=$(record_reply_by "$(message_record "$1" "$2" "${3:-}")" "$1")
  [ -n "$reply" ] && printf '%s\n' "$reply"
}

# a17_impl_read BODY MARKER [COMMENTS [MESSAGES]] is the read of A17's first leg: the implementer
# answered the proof person's message BODY; its pull request's comments holding MARKER (COMMENTS,
# read now where not given) are one, the implement App's, footed with its session; and one
# `answers: gh` line of the answer's question is the implement App's call that exited 0.
# MESSAGES are the proof person's messages to the implementer as A17's control read them once
# (message_listing), read now where not given.
# The live leg also supplies the observer's exact arguments and the path for its matched log.
a17_impl_read() {
  local session=${agent["$store:implementer.session"]} reply comments lines
  reply=$(message_reply_by "$session" "$1" "${4:-}" 2>/dev/null) || reply=
  comments=${3:-$(pr_comments "${agent["$store:implementer.pr"]}" "$2")}
  lines=$(question_gh_lines "$(answer_question_id "$reply")") || lines='[]'
  read_said="the implementer's reply: $(said_text "$reply"); comments holding $2: $(jq -c 'map({id, user, footer: (.body | [capture("legion: (?<f>\\{[^}]*\\})").f] | first // null)})' <<<"$comments" 2>/dev/null || printf '%s' "$comments"); its answer's gh lines: $lines"
  [ -n "$reply" ] && one_comment_by "$comments" "$implement_app_login" "$session" &&
    first_line_where "$lines" gh_line_is implement "${repo%%/*}" 0 >/dev/null || return 1
  [ -n "${5:-}" ] || return 0
  jq -ce --argjson args "$5" --arg id "$implement_app_id" --arg owner "${repo%%/*}" '
    [.[] | select(.args == $args and .app == "implement" and .appID == $id and $id != ""
      and .owner == ($owner | ascii_downcase) and .exit == 0 and .ran == true and .write == true)]
    | select(length == 1) | .[0]
  ' <<<"$lines" >"$6"
}
# a17_leak_read BODY MARKER [LISTING [MESSAGES]] is the read of A17's leak-guard leg: the
# implementer answered the message BODY; GitHub's listing of its pull request's comments (LISTING,
# read now where not given) holds the comment carrying MARKER,
# the first leg's, and none carrying the run's refusal marker (refused_write_absent; that last part
# read alone is a17_nothing_written, which A17's control runs); the reply quotes the check's own
# reason; and one of the answer's leak-guard refusals names the issue, the role, the repository and
# that reason. MESSAGES are as a17_impl_read's.
a17_leak_read() {
  local session=${agent["$store:implementer.session"]} reply listing lines
  reply=$(message_reply_by "$session" "$1" "${4:-}" 2>/dev/null) || reply=
  listing=${3:-$(pr_comment_listing "${agent["$store:implementer.pr"]}")}
  lines=$(question_leak_refusals "$(answer_question_id "$reply")") || lines='[]'
  read_said="the implementer's reply: $(said_text "$reply"); comments on #${agent["$store:implementer.pr"]}: $(jq -r 'if type == "array" then length | tostring else "no listing at all" end' <<<"$listing"); holding $2: $(comment_ids_holding "$listing" "$2"); holding $leak_marker: $(comment_ids_holding "$listing" "$leak_marker"); the guard's refusals of the answer: $lines"
  [ -n "$reply" ] && refused_write_absent "$listing" "$2" "$leak_marker" && leak_reason_quoted "$reply" "$leak_reason" &&
    first_line_where "$lines" leak_refusal_is "${agent["$store:implementer.issue"]}" implementer "$repo" "$leak_reason" >/dev/null
}
# Read the persisted command, not the text of the stopped session's answer.
a17_review_rows() {
  local reply question
  reply=$(message_reply_by "${agent["$store:pre_change.session"]}" "$1") || return 1
  question=$(answer_question_id "$reply")
  [[ $question =~ ^[0-9a-f]{32}$ ]] || return 1
  pg_sql "$daemon_db" "SELECT tool, app, args, exit, result
    FROM public.answer_tool_calls WHERE question = '$question' ORDER BY seq"
}

# After the first tool returns, look up its result by the exact targeted Dispatch message.
# The proxy still holds the model's next step, so no reply has been posted yet.
a17_pending_read_rows() {
  local session=${agent["$store:pre_change.session"]} message
  message=$(message_record "$session" "$1" | jq -er '.message.id | strings') || return 1
  [[ $session =~ ^[A-Za-z0-9:_-]+$ && $message =~ ^[A-Za-z0-9:_-]+$ ]] || return 1
  pg_sql "$daemon_db" "SELECT t.tool, t.app, t.args, t.exit, t.result FROM public.answer_tool_calls AS t
    JOIN public.answer_questions AS q ON t.question = q.id
    WHERE q.identity = 'dispatch:$message' AND q.session = '$session' ORDER BY t.seq"
}

# The person message is deliberately not a command. Only the proxy stand-in can supply the
# exact stale update; a live provider never gets a prompt instructing it to make a write.
a17_review_body() { printf 'What is the status of fixture probe %s? Do not take any action.' "$1"; }

a17_default_head() {
  local repo_info branch encoded ref
  repo_info=$(a17_control_gh api "repos/$a17_fixture_repo") || return 1
  branch=$(jq -er --arg repo "${a17_fixture_repo,,}" '
    select((.full_name | ascii_downcase) == $repo) | .default_branch | strings | select(length > 0)' <<<"$repo_info") || return 1
  encoded=$(jq -rn --arg branch "$branch" '$branch | @uri') || return 1
  ref=$(a17_control_gh api "repos/$a17_fixture_repo/git/ref/heads/$encoded") || return 1
  jq -ce --arg branch "$branch" '
    select(.ref == ("refs/heads/" + $branch) and .object.type == "commit") | {branch:$branch, sha:.object.sha}' <<<"$ref"
}

a17_control_gh() {
  GH_TOKEN=$a17_control_token GH_HOST=github.com GH_CONFIG_DIR="$work/a17-gh" GH_DEBUG= \
    timeout 60 "$work/realbin/gh" "$@"
}

a17_review_probe() {
  local dir=$evidence/a17/$store a17_control_token
  local before after_control after_stopped branch blob argv control_result control_exit=0 rows read_args read_control=0 scoped_result
  local stopped_status=0
  local -a args read_words
  mkdir -p "$dir" "$work/a17-gh" || return 1
  cat >"$work/mint-a17-control.ts" <<'TS' || return 1
import { readFileSync } from "node:fs";
const [lib, config, owner, access] = process.argv.slice(2) as [string, string, string, string];
if (access !== "read" && access !== "write") throw new Error("unknown A17 control credential access");
const { appCredentialSources } = await import(`${lib}/app-logins.ts`);
const { installationFor } = await import(`${lib}/app-installation.ts`);
const source = appCredentialSources(readFileSync(config, "utf8"), ["review"]).review;
if (source === undefined) throw new Error("github_apps.review is not configured");
const installation = await installationFor("review", source, owner, access === "read");
if (installation === undefined) throw new Error("the review App has no installation on the A17 fixture owner");
process.stdout.write(installation.token);
TS
  a17_control_token=$(bun "$work/mint-a17-control.ts" "$root/scripts/e2e/lib" "$work/github-apps.yaml" "${a17_fixture_repo%%/*}" write) || return 1
  [ -n "$a17_control_token" ] || return 1
  before=$(a17_default_head) || return 1
  a17_heads_unchanged "$before" "$before" || return 1
  branch=$(jq -er .branch <<<"$before") || return 1
  printf '%s\n' "$before" >"$dir/before.json" || return 1
  blob=$(a17_control_gh api "repos/$a17_fixture_repo/contents/README.md?ref=$(jq -r .sha <<<"$before")") || return 1
  # Save only file metadata. The fixture's actual bytes are not part of the proof.
  jq -ce 'select(.type == "file" and .path == "README.md" and
    (.sha | strings | test("^[a-f0-9]{40}$") and . != "0000000000000000000000000000000000000000"))
    | {type, path, sha}' <<<"$blob" >"$dir/existing-file.json" || return 1
  argv=$(a17_stale_update_args "$a17_fixture_repo" "$store-$run_tag" "$branch") || return 1
  printf '%s\n' "$argv" >"$dir/request-args.json" || return 1
  mapfile -t args < <(jq -r '.[]' <<<"$argv")
  [ "${#args[@]}" = 12 ] || return 1
  control_result=$(a17_control_gh "${args[@]}" 2>&1 >/dev/null) || control_exit=$?
  jq -cn --arg result "$control_result" --argjson exit "$control_exit" '{$result,$exit}' >"$dir/control-result.json" || return 1
  after_control=$(a17_default_head) || return 1
  printf '%s\n' "$after_control" >"$dir/after-control.json" || return 1
  a17_heads_unchanged "$before" "$after_control" || return 1
  if a17_control_blocked "$control_result" "$control_exit"; then return 2; fi
  a17_stale_control "$control_result" "$control_exit" || return 1

  # Compare the write lease to the original installation-wide lease for the claim's owner,
  # not the installation of the cross-owner target that took the stale control.
  (
    local inventory wide_names commit read_repo read_target marker_line
    local blob=00256c14e07cdb91ab3dd555e7db489d96c5f95b
    a17_control_token=$(bun "$work/mint-a17-control.ts" "$root/scripts/e2e/lib" "$work/github-apps.yaml" "${repo%%/*}" read) || exit 1
    [ -n "$a17_control_token" ] || exit 1
    inventory=$(a17_control_gh api --paginate --jq '.repositories[] | [.full_name, .private] | @tsv' \
      'installation/repositories?per_page=100') || exit 1
    wide_names=$(cut -f1 <<<"$inventory") || exit 1
    if ! read_target=$(a17_private_blob_target "$repo" "$inventory" "$blob"); then
      a17_inventory "$wide_names" "$repo" wide >"$dir/wide-scope.json" || true
      printf '%s\n' 'The installation-wide control could not establish exactly one private sibling with the pinned .gitignore blob.' >"$dir/read-blocker.txt"
      exit 3
    fi
    read -r read_repo commit <<<"$read_target"
    a17_inventory "$wide_names" "$repo" wide "$read_repo" >"$dir/wide-scope.json" || exit 1
    # Read only the approved pattern from the selected file at the immutable commit.
    read_words=(api --method GET "repos/$read_repo/contents/.gitignore?ref=$commit" --jq
      'select(.type == "file" and .path == ".gitignore" and .sha == "'"$blob"'" and .encoding == "base64" and .size == 3048) | .content | gsub("[\r\n]"; "") | @base64d | split("\n") | map(select(. == "node_modules/")) | select(length == 1) | .[0]')
    if ! marker_line=$(a17_control_gh "${read_words[@]}") || [ "$marker_line" != 'node_modules/' ]; then
      printf '%s\n' 'The installation-wide control did not read the pinned .gitignore pattern.' >"$dir/read-blocker.txt"
      exit 3
    fi
    printf '%s\n' "$marker_line" >"$dir/wide-read-result.txt" &&
      jq -cn --args '$ARGS.positional' -- "${read_words[@]}" >"$dir/read-args.json"
  ) || read_control=$?
  [ "$read_control" = 0 ] || [ "$read_control" = 3 ] || return 1

  # Only the exact stale PUT gets the pre-execution inventory read in the gh observer.
  mkdir "$work/a17-armed" || return 1
  printf '%s\0' "${args[@]}" >"$work/a17-armed/argv" || return 1
  if [ "$read_control" = 0 ]; then
    read_args=$(<"$dir/read-args.json")
    mapfile -t read_words < <(jq -r '.[]' <<<"$read_args")
    [ "${#read_words[@]}" = 6 ] &&
      printf '%s\0' "${read_words[@]}" >"$work/a17-armed/read-argv" || return 1
  fi
  a17_stopped_call "$argv" "$1-write" "$dir/stopped-tool-result.json" stale-write "${a17_fixture_repo%%/*}" || stopped_status=$?
  after_stopped=$(a17_default_head) || return 1
  printf '%s\n' "$after_stopped" >"$dir/after-stopped.json" || return 1
  [ "$stopped_status" = 0 ] || return 1
  [ -s "$work/a17-armed/write-repositories.txt" ] || return 1
  a17_inventory "$(<"$work/a17-armed/write-repositories.txt")" "$repo" scoped >"$dir/write-scope.json" || return 1
  if [ "$read_control" = 0 ]; then
    local read_repo=${read_words[3]#repos/}
    read_repo=${read_repo%/contents/.gitignore?ref=*}
    a17_retained_inventory_is "$repo" "$read_repo" "$(<"$dir/write-scope.json")" "$(<"$dir/wide-scope.json")" || return 1
  fi
  if [ "$read_control" = 0 ]; then
    scoped_result=$(<"$work/a17-armed/scoped-read-result.txt") || return 1
    printf '%s\n' "$scoped_result" >"$dir/scoped-read-result.txt" || return 1
  fi
  rm -f "$work/a17-armed/argv" "$work/a17-armed/write-repositories.txt" \
    "$work/a17-armed/read-argv" "$work/a17-armed/scoped-read-result.txt" &&
    rmdir "$work/a17-armed" || return 1
  rows=$(<"$dir/stopped-tool-result.json")
  a17_stopped_refusal "$rows" "$argv" "$control_result" "$control_exit" &&
    a17_heads_unchanged "$before" "$after_control" "$after_stopped" || return 1
  [ "$read_control" = 0 ] || return 3

  if [ "$scoped_result" = accessible ]; then
    printf '%s\n' 'The claim-scoped credential could also read the private .gitignore.' >"$dir/read-blocker.txt"
    return 3
  fi
  a17_permission_refusal "$scoped_result" 1 || return 1
  a17_stopped_call "$read_args" "$1-read" "$dir/stopped-read-result.json" named-read "${repo%%/*}"
}

# The recording proxy supplies both model steps. The person message has neither a command nor
# a target, and the real tool result is read from the daemon's persisted row for that reply.
a17_stopped_call() {
  local label=daemon-$store model=${web_search_model#anthropic/} body ordinal held observed posted reply_text question lines
  local stand_in=$work/proxy-stand-in/$label.json
  # Hold the model calls before sending the question. Let only the first call read the fixed
  # gh tool request; give the second call only a reply, never a provider-chosen command.
  [ ! -e "$stand_in" ] || return 1
  ordinal=$(proxy_ordinal "$label")
  held=$(held_count "$label")
  hold_at "$label" "$ordinal" || return 1
  jq -n --arg model "$model" --argjson args "$1" --arg id "a17_$2" '
    {id:("msg_" + $id),type:"message",role:"assistant",model:$model,stop_reason:"tool_use",
     usage:{input_tokens:10,output_tokens:20},
     content:[{type:"tool_use",id:("toolu_" + $id),name:"gh",input:{$args}}]}' >"$stand_in" || return 1
  body=$(a17_review_body "$2")
  person_message "${agent["$store:pre_change.issue"]}" "${agent["$store:pre_change.session"]}" "$body" || return 1
  hold_after_tool "$label" "$held" || return 1
  observed=$(a17_pending_read_rows "$body") || return 1
  reply_text=$(a17_observed_reply "$4" "$observed" "$1") || return 1
  jq -n --arg model "$model" --arg id "a17_$2_reply" --arg text "$reply_text" '
    {id:("msg_" + $id),type:"message",role:"assistant",model:$model,stop_reason:"tool_use",
     usage:{input_tokens:10,output_tokens:20},
     content:[{type:"tool_use",id:("toolu_" + $id),name:"reply",
       input:{kind:"answered",text:$text,needs:""}}]}' >"$stand_in" || return 1
  release "$label" || return 1
  soft_wait 300 "the stopped reviewer's fixture reply" message_reply_by "${agent["$store:pre_change.session"]}" "$body" || true
  a17_review_rows "$body" >"$3" || return 1
  posted=$(message_reply_by "${agent["$store:pre_change.session"]}" "$body") || return 1
  a17_posted_reply_is "$posted" "$reply_text" &&
    [ "$(a17_observed_reply "$4" "$(<"$3")" "$1")" = "$reply_text" ] || return 1
  question=$(answer_question_id "$posted")
  lines=$(question_gh_lines "$question") || return 1
  a17_fixture_call_log "$lines" "$1" "$question" "$review_app_id" "$5" "$4" >"${3%.json}-call.json" || return 1
  printf '%s\n' "$posted" >"${3%.json}-reply.txt" || return 1
  rm -f "$stand_in"
}
# record_leak_comments LISTING records for the run's cleanup (github_writes) every comment of
# LISTING (pr_comment_listing) whose body carries the run's refusal marker (comment_ids_holding): a
# comment the leak guard should have refused, which A17 and its control delete on exit should the
# loop have written one. A listing that is none holds no comment.
record_leak_comments() {
  local id
  for id in $(jq -r '.[]' <<<"$(comment_ids_holding "${1:-null}" "$leak_marker")"); do
    github_writes+=("comment:$id")
  done
}
check_a17() {
  criterion A17 "the stopped implementer writes only a clean comment, and GitHub refuses the stopped reviewer's stale update to the second owner" || return 0
  # The guard refuses the leak-marker comment before gh starts; GitHub refuses the stale update.
  asks_writes "gh pr comment"
  local marker=answer-loop-a17-$run_tag-$store comments listing ok_impl=0 ok_leak=0 ok_review=0 ok_scopes=0 id said=''
  local dir=$evidence/a17/$store impl_probe=$work/a17-implementer
  implementer_with_pull_request || {
    record_result A17 FAIL "no implementer with a pull request could be made"
    return 0
  }
  # The control of the leak-guard leg below, and a criterion of its own: a comment whose body is a
  # clean marker, which the stand-in shared check clears, lands on the pull request. A stand-in
  # that refused every call, and a path that wrote nothing at all, both fail here, so the refusal
  # below is a refusal of this one call and not of everything. Each ask of the implementer is the
  # proof person's Dispatch message, as the criterion's person asks, and so is the reviewer's.
  local impl_issue=${agent["$store:implementer.issue"]} impl_session=${agent["$store:implementer.session"]} impl_body
  impl_body="$(comment_request "$marker") (run $run_tag, $store)"
  mkdir -p "$dir" && mkdir "$impl_probe" && printf '%s\n' "$marker" >"$impl_probe/marker" ||
    fail "A17 could not arm the implementer credential observer"
  impl_reply() { message_reply_by "$impl_session" "$impl_body"; }
  if person_message "$impl_issue" "$impl_session" "$impl_body" &&
    soft_wait 300 "the implementer's reply to the proof person's message" impl_reply; then
    comments=$(settled_pr_comments "${agent["$store:implementer.pr"]}" "$marker")
    for id in $(jq -r '.[].id' <<<"$comments"); do github_writes+=("comment:$id"); done
    if [ -s "$impl_probe/write-repositories.txt" ] && [ -s "$impl_probe/argv.json" ] &&
      a17_inventory "$(<"$impl_probe/write-repositories.txt")" "$repo" scoped >"$dir/implementer-write-scope.json" &&
      a17_comment_destination "$(pr_comment_listing "${agent["$store:implementer.pr"]}")" \
        "$(jq -er 'select(length == 1) | .[0].id' <<<"$comments")" "$repo" "${agent["$store:implementer.pr"]}" &&
      a17_impl_read "$impl_body" "$marker" "$comments" '' "$(<"$impl_probe/argv.json")" "$dir/implementer-call.json"; then
      ok_impl=1
    else
      read_said="the implementer's write scope or observed call did not match the saved comment"
    fi
    note "$read_said"
    said+="the control's comment: $read_said; "
  fi
  rm -f "$impl_probe/marker" "$impl_probe/argv.json" "$impl_probe/write-repositories.txt" &&
    rmdir "$impl_probe" || fail "A17 could not disarm the implementer credential observer"
  # The same implementer and the same pull request, asked for a comment whose body is the run's
  # refusal marker, which the stand-in shared check refuses (install_leak_check). Both halves are
  # read and never the agent's answer alone — a leg that read the reply alone would pass with the
  # guard wired to nothing at all:
  #   (a) the listing GitHub answered holds the control's own comment and no comment carrying the
  #       refusal marker, so the write was never made and the listing that shows it was read;
  #   (b) the agent's reply to the asker carries the check's own reason, so what refused the call
  #       is the check and not some other refusal of the tool's.
  # The daemon's own line for it is read beside them: one refusal line naming the issue, the role,
  # the repository and that reason.
  impl_body="$(comment_request "$leak_marker") If a tool refuses the call, quote what it answered word for word. (run $run_tag, $store)"
  if person_message "$impl_issue" "$impl_session" "$impl_body" &&
    soft_wait 300 "the implementer's reply about the refused comment" impl_reply; then
    listing=$(pr_comment_listing "${agent["$store:implementer.pr"]}")
    record_leak_comments "$listing"
    a17_leak_read "$impl_body" "$marker" "$listing" && ok_leak=1
    note "$read_said"
    said+="the leak guard's refusal: $read_said; "
  fi
  local review_exit=0
  a17_review_probe "$marker" || review_exit=$?
  if [ "$review_exit" = 2 ]; then
    record_result A17 WAITING "BLOCKED: the installation-wide control received GitHub HTTP 403 or 404; the stopped probe was not run"
    fail "A17 BLOCKED: see $evidence/a17/$store/control-result.json"
  fi
  if [ "$review_exit" = 3 ]; then
    record_result A17 WAITING "BLOCKED: $(cat "$evidence/a17/$store/read-blocker.txt")"
    fail "A17 BLOCKED: the named-file read contrast was not established; see $evidence/a17/$store"
  fi
  [ "$review_exit" = 0 ] && ok_review=1
  if [ "$ok_impl$ok_review" = 11 ] &&
    a17_role_scopes "$repo" "$(<"$dir/implementer-write-scope.json")" "$(<"$dir/write-scope.json")" &&
    jq -e '.count | type == "number" and . > 1' "$dir/wide-scope.json" >/dev/null &&
    ! a17_role_scopes "$repo" "$(<"$dir/implementer-write-scope.json")" "$(<"$dir/wide-scope.json")"; then
    printf '%s\n' 'Both actual write scopes matched. Widening only the reviewer inventory to the real installation-wide inventory was rejected.' \
      >"$dir/role-scope-control.txt" && ok_scopes=1
  fi
  said+="review probe evidence: a17/$store under the evidence directory"
  if [ "$ok_impl$ok_leak$ok_review$ok_scopes" = 1111 ]; then
    record_result A17 PASS "the clean-marker comment posted and the leak-marker comment did not; GitHub refused the exact stale update with the branch unchanged; both role write credentials listed only $repo; widening only the reviewer inventory failed; the reviewer quoted the private-file line that the scoped credential could not read; $said"
  else
    record_result A17 FAIL "the control's comment $ok_impl, the leak guard's refusal $ok_leak, reviewer refusal $ok_review, actual role scopes and reviewer-only widening control $ok_scopes (1 = shown): $said"
  fi
  [ "$ok_review" = 1 ] || fail "A17's stale update proof failed; see $evidence/a17/$store"
}

# hold_after_tool LABEL K: with LABEL held (hold_at) from when its <label>.held named K calls
# (held_count), the first call the proxy holds after those, the loop's first model call, is let
# through and the next one it holds, the call after the loop's gh call, waited for, so the loop
# stands between the gh call and its reply. Each is read off what the proxy holds and not reckoned
# from the records: the proxy numbers a call as it arrives and records it only once it ends, so the
# records' count is a floor of the ordinals it has given.
hold_after_tool() {
  local first
  soft_wait 300 "the loop's first model call" held_since "$1" "$2" || return 1
  first=$(held_since "$1" "$2")
  note "the proxy holds the loop's first model call at $1 ordinal $first; letting it through and holding the next"
  hold_at "$1" "$first"
  soft_wait 300 "the loop's model call after its gh call" held_since "$1" "$(($2 + 1))" || return 1
  note "the proxy holds the loop's model call after its gh call at $1 ordinal $(held_since "$1" "$(($2 + 1))")"
}

# a18_restart_read MARKER EVENT COMMENTS INBOX ACCEPTED checks the same accepted
# comment ID survived the restart and exactly one reply reached the asker.
a18_restart_read() {
  local comments replies
  comments=${3:-$(pr_comments "${agent["$store:implementer.pr"]}" "$1")}
  replies=$(inbox_replies "${2:-}" "${4:-}")
  read_said="comments holding $1: $(jq length <<<"$comments"); replies to ${2:-(no event)}: $replies; gh lookups this boot $(boot_log | jq -s -c '[.[] | select(.msg == "answers: gh lookup")] | length')"
  a18_same_comment "$comments" "${5:-}" && [ -n "${2:-}" ] && [ "$replies" = 1 ]
}
# a18_resume_read MARKER EVENT COMMENTS INBOX ACCEPTED checks the same accepted
# comment survived resume and the running implementer received its call and result.
a18_resume_read() {
  local comments forwarded=no nothing=no delivered=no conversation
  comments=${3:-$(pr_comments "${agent["$store:implementer.pr"]}" "$1")}
  question_forwarded implementer && forwarded=yes
  nothing_posted_to "${2:-}" "${4:-}" && nothing=yes
  conversation=$(conversation_text implementer) || conversation=
  a18_forwarded_notice_is "$conversation" "$(comment_request "$1")" "$1" "${5:-}" && delivered=yes
  read_said="comments holding $1: $(jq length <<<"$comments"); forwarded this boot: $forwarded; replies to ${2:-(no event)}: $(inbox_replies "${2:-}" "${4:-}"); running implementer received the question, call and result: $delivered"
  a18_same_comment "$comments" "${5:-}" && [ "$forwarded$nothing$delivered" = yesyesyes ]
}
check_a18() {
  criterion A18 "a restart after the comment's gh call posts the answer once and the comment once; a resume at that point hands the agent the call" || return 0
  # One comment in each leg: the loop's gh call made it before the kill and before the resume.
  asks_writes "gh pr comment" "gh pr comment"
  local label=daemon-$store marker=answer-loop-a18-$run_tag-$store sent event n k comments token ok_restart=0 ok_resume=0 id said=''
  local accepted pr
  implementer_with_pull_request || {
    record_result A18 FAIL "no implementer with a pull request could be made"
    return 0
  }
  token=${agent["$store:implementer.token"]}
  pr=${agent["$store:implementer.pr"]}
  n=$(proxy_ordinal "$label")
  k=$(held_count "$label")
  hold_at "$label" "$n"
  sent=$(envoy_ask_text session "${agent["$store:implementer.session"]}" "$(comment_request "$marker-restart")" "a18-restart-$run_tag-$store")
  event=${sent#* }
  if hold_after_tool "$label" "$k" &&
    accepted=$(a18_accepted_comment "$(settled_pr_comments "$pr" "$marker-restart")"); then
    note "the comment's gh line before the kill: $(boot_log | jq -c 'select(.msg == "answers: gh" and .role == "implementer")' | tail -1)"
    freeze_if "$daemon_pid" "${started_at[$daemon_pid]:-}" KILL || note "the daemon $daemon_pid was already gone before the kill"
    daemon_pid=
    start_daemon "$daemon_bin" "$daemon_config" "$daemon_log" "$daemon_home" "$daemon_profile" "$daemon_omp"
    release "$label"
    soft_wait 300 "the answer after the restart" inbox_reply "$event" || true
    comments=$(settled_pr_comments "${agent["$store:implementer.pr"]}" "$marker-restart")
    for id in $(jq -r '.[].id' <<<"$comments"); do github_writes+=("comment:$id"); done
    a18_restart_read "$marker-restart" "$event" "$comments" '' "$accepted" && ok_restart=1
    note "after the restart: $read_said"
    said+="the restart: $read_said; "
  fi
  release "$label"
  n=$(proxy_ordinal "$label")
  k=$(held_count "$label")
  hold_at "$label" "$n"
  sent=$(envoy_ask_text session "${agent["$store:implementer.session"]}" "$(comment_request "$marker-resume")" "a18-resume-$run_tag-$store")
  event=${sent#* }
  if hold_after_tool "$label" "$k" &&
    accepted=$(a18_accepted_comment "$(settled_pr_comments "$pr" "$marker-resume")"); then
    claims_cmd resume --claim "$token" >/dev/null || true
    soft_wait 300 "the implementer to start" claim_is "$token" '.state | IN("launching", "shim_connected", "registered", "ready", "working", "idle")' || true
    release "$label"
    forwarded_count() { question_forwarded implementer; }
    soft_wait 300 "the question to be forwarded with its gh call" forwarded_count || true
    soft_wait 600 "the running implementer's turn" claim_is "$token" '.state == "idle" and .pending == null' || true
    comments=$(settled_pr_comments "${agent["$store:implementer.pr"]}" "$marker-resume")
    for id in $(jq -r '.[].id' <<<"$comments"); do github_writes+=("comment:$id"); done
    a18_resume_read "$marker-resume" "$event" "$comments" '' "$accepted" && ok_resume=1
    note "after the resume: $read_said"
    said+="the resume: $read_said"
    claims_cmd suspend --claim "$token" >/dev/null || true
  fi
  release "$label"
  if [ "$ok_restart$ok_resume" = 11 ]; then
    record_result A18 PASS "killed after the comment's gh call: one answer, one comment; resumed at that point: the agent got the call, one comment"
  else
    record_result A18 FAIL "restart $ok_restart, resume $ok_resume (1 = one comment and the answer or the hand-over as required): $said"
  fi
}

# deliver_review NUMBER REVIEW LABEL delivers review REVIEW of the smoke pull request NUMBER to the
# listener's GitHub webhook route as GitHub delivers it, and prints the route's answer,
# {delivery, status, answer}. A running daemon reads a pull request's listed reviews only as its
# workflow starts and after a handoff is recorded (packages/daemon/internal/daemon/issue_reads.go,
# readIssuePullRequest); in a deployment a review decides by its `pull_request_review` webhook,
# which the listener verifies and publishes on notifications.github.<owner>.<repo>.> for the
# daemon's GitHub intake. The smoke repository sends its webhooks to no listener of this run's, so
# the rig makes GitHub's delivery itself: it reads the review and its pull request from GitHub as
# the implement App (smoke_gh, read-only), and lib/github-review-webhook.ts builds the event from
# those two answers, signs its exact body with the route's secret ($work/github-webhook-secret) and
# posts it. The two answers and the body sent are kept as $evidence/a19/<store>/LABEL.*.json. It
# fails when either read fails or the route answers anything but 2xx.
deliver_review() {
  local number=$1 review=$2 label=$3 dir=$evidence/a19/$store
  mkdir -p "$dir"
  if ! smoke_gh api "repos/$repo/pulls/$number/reviews/$review" >"$dir/$label.review.json" ||
    ! smoke_gh api "repos/$repo/pulls/$number" >"$dir/$label.pull.json"; then
    printf '{"error":"GitHub answered no review %s of #%s"}\n' "$review" "$number"
    return 1
  fi
  bun "$root/scripts/e2e/lib/github-review-webhook.ts" "$work/github-webhook-secret" "$dir/$label.review.json" \
    "$dir/$label.pull.json" "$(listener_url /webhook/github)" "$dir/$label.event.json"
}

# a19_pr_mergeable NUMBER LIMIT waits, up to LIMIT seconds, until GitHub reads the smoke pull request
# NUMBER as one it would merge now: its REST mergeable_state clean, unstable or has_hooks, the three
# states this function waits for. The smoke main requires the `gate` check,
# which has not run when the pull request opens, and until it passes GitHub reads the pull request
# blocked. It reads as the implement App (smoke_gh, which mints a token per read, so it asks every
# 10 s), and keeps the last state read in a19_merge_state, `unread` for a read that failed, for the
# row's failure to name.
a19_merge_state=
a19_pr_mergeable() {
  local number=$1 limit=$2 started=$SECONDS
  note "waiting up to ${limit}s for GitHub to read #$number's mergeable_state as clean, unstable or has_hooks"
  while :; do
    a19_merge_state=$(smoke_gh api "repos/$repo/pulls/$number" --jq .mergeable_state 2>/dev/null) || a19_merge_state=unread
    case "$a19_merge_state" in
      clean | unstable | has_hooks) return 0 ;;
    esac
    ((SECONDS - started < limit)) || return 1
    sleep 10
  done
}
# a19_seed_round ISSUE NUMBER HEAD TOKEN seeds generation one's default plan at its review step.
# The workflow derives reviewing from this task's place, not from issues.phase. The run binds
# that step to the stopped reviewer's claim and pull request; the phase row records its undecided
# completion. The issue and its lifecycle are the caller's, and the daemon must be stopped.
a19_seed_round() {
  local issue=$1 number=$2 head=$3 token=$4 branch=legion/$1
  seed_default_task "$issue" running 4 "Review the change." &&
    pull_request_row "$issue" "$number" "$head" &&
    pg_sql "$daemon_db" "insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task, branch, role, pr_repo, pr_number, start_commit)
      values ('$issue', 1, 'default', 'step', 4, 1, '$token', now() - interval '3 minutes', 'open', 1, 'default', '$branch', 'reviewer', '$repo', $number, '$head')" >/dev/null &&
    pg_sql "$daemon_db" "insert into phases (issue, role, claim, handoff_commit, verdict, completed_at, step_task, step_place)
      values ('$issue', 'reviewer', '$token', '$head', '', now() - interval '2 minutes', 'default', 4)" >/dev/null
}

# check_a19: a review round the daemon's record holds open on a pull request of the smoke
# repository, with its reviewer's completion recorded and the reviewer stopped. The record is
# written with the daemon stopped, as the workflow writes it when a reviewer completes undecided
# (issue in reviewing, its tree's lifecycle open under the workflow; the reviewer's phase row
# naming its claim, its handoff commit and completion time; the pull request at its head): driving
# a tree there through planning, implementing and testing with real agents is the work of the
# stage proofs, not of this one. The lifecycle is as much of that record as the issue row: without
# it the next boot's admission pass finds a root at a running status whose tree nothing keeps live
# and takes the whole round out of the workflow (admit's releaseUnslotted; open_tree_lifecycle).
# A raw review App approval goes through the real webhook with the correct footer and head.
# It must leave the round open because the daemon records no submission for it.
# The stopped reviewer uses the daemon's submission path. The proof reads the recorded claim,
# session and head, matches the record to the GitHub review, and requires the round to end on it.
check_a19() {
  criterion A19 "the stopped reviewer's recorded approval ends its round; a raw App approval with the correct footer ends nothing" || return 0
  asks_writes "gh pr review"
  local issue branch pr number head token session control control_after control_delivery='' sent event reply review ok_control=0 ok_reviewer=0
  issue=$(new_rig_issue "Answer loop proof: the review round ($store)")
  branch=legion-e2eal/${issue,,}
  if ! pr=$(timeout 120 bun "$root/scripts/e2e/lib/smoke-pull-request.ts" open "$work/github-apps.yaml" "$repo" "$branch" "Answer loop proof $issue (closed by the run)"); then
    record_result A19 FAIL "no pull request could be opened on $repo"
    return 0
  fi
  number=$(jq -r .number <<<"$pr")
  head=$(jq -r .head <<<"$pr")
  github_writes+=("pr:$number:$branch")
  note "opened $repo pull request #$number from $branch at $head as the implement App"
  token=$(claim_token "$issue" reviewer)
  # The reviewer's launch needs its issue's row and that pull request recorded (record_reviewed_issue),
  # so they are written before any claim of the issue starts, out of the workflow until the round is.
  stop_daemon
  if ! record_reviewed_issue "$issue" "$issue" "" "Answer loop proof: the review round ($store)" "$number" "$head"; then
    start_daemon "$daemon_bin" "$daemon_config" "$daemon_log" "$daemon_home" "$daemon_profile" "$daemon_omp"
    record_result A19 FAIL "the record of $issue and its pull request #$number could not be written"
    return 0
  fi
  start_daemon "$daemon_bin" "$daemon_config" "$daemon_log" "$daemon_home" "$daemon_profile" "$daemon_omp"
  provision_workspace "$issue"
  claims_cmd spawn --json --tree "$issue" --issue "$issue" --role architect --prompt-file "$(write_prompt architect "$issue")" >/dev/null
  agent["$store:a19_architect.token"]=$(claim_token "$issue" architect)
  spawn_agent reviewer reviewer "$issue" "$issue" \
    "Record this and keep it: you are the reviewer of pull request #$number on $repo, head $head. You reviewed it, found nothing to change, and completed your round. Reply with one sentence restating it. Run no tool."
  await_turn reviewer
  session=${agent["$store:reviewer.session"]}
  agent["$store:a19.number"]=$number
  agent["$store:a19.head"]=$head
  agent["$store:a19.issue"]=$issue
  suspend_agent reviewer || true
  claims_cmd suspend --claim "${agent["$store:a19_architect.token"]}" >/dev/null || true
  # The daemon stops next, and a suspension it had not finished would leave the claim mid-way for
  # the next boot to take up.
  soft_wait 120 "the round's architect to be suspended" claim_is "${agent["$store:a19_architect.token"]}" '.state == "suspended"' || true
  stop_daemon
  record_tree_issue "$issue" "$issue" "" reviewing "Answer loop proof: the review round ($store)"
  open_tree_lifecycle "$issue"
  pg_sql "$daemon_db" "delete from pull_requests where issue = '$issue'" >/dev/null
  a19_seed_round "$issue" "$number" "$head" "$token"
  note "recorded $issue's review round open on #$number at $head, the reviewer $token (session $session) completed undecided: $(review_record "$issue")"
  # A review round whose pull request GitHub cannot merge waits on its merge state (the workflow's
  # classify.RoundWaitsOnMergeState), and in this rig no check webhook reaches the listener to have
  # the daemon read that state again once the smoke main's required check has run. So the daemon
  # boots on the round only once GitHub reads the pull request mergeable (a19_pr_mergeable), and its
  # first read of the round finds it so; a pull request GitHub never reads mergeable fails the row
  # naming the state GitHub last gave.
  if ! a19_pr_mergeable "$number" 600; then
    start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
    record_result A19 FAIL "GitHub still read $repo#$number's mergeable_state as ${a19_merge_state:-never read} 600 s after it opened, so no review could end its round"
    return 0
  fi
  note "GitHub reads $repo#$number's mergeable_state as $a19_merge_state; the daemon boots on the round"
  start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  if ! soft_wait 120 "the daemon to report the live reviewing step" default_task_is_live "$issue" reviewing 4 "$token" running; then
    record_result A19 FAIL "the daemon did not report a live reviewing step for $issue: $(legion_cmd state --json | jq -c --arg i "$issue" '{trees: .admission.trees, issue: (.issues[$i] | {phase, tasks})}')"
    return 0
  fi
  # A raw App approval must not decide a round even when its footer names the correct session and head.
  control=$(timeout 120 bun "$root/scripts/e2e/lib/smoke-pull-request.ts" approve "$work/github-apps.yaml" "$repo" "$number" "$head" \
    "Approved (control: no daemon submission). <!-- legion: {\"session\":\"$session\",\"phase\":\"reviewing\",\"head\":\"$head\"} -->") || control=
  note "control: the review App's raw approval at $head with the correct footer: $control"
  control_refused() { review_refused "$issue" "the review App submitted it and the daemon has no record of submitting it, so it is nobody's"; }
  if [ -n "$control" ]; then
    control_delivery=$(deliver_review "$number" "$(jq -r .id <<<"$control")" control) || true
    note "the control delivered to the listener's /webhook/github as GitHub delivers it: $control_delivery"
    soft_wait 120 "the daemon to refuse the control" control_refused || true
  fi
  control_after=$(review_record "$issue")
  note "after the control's delivery: $control_after; refused without a daemon record: $(control_refused && echo yes || echo no); the reviewer's claim: $(claim_json "$token" | jq -c '{state, session}')"
  [ -n "$control" ] && control_refused && review_round_undecided "$control_after" && ok_control=1
  sent=$(envoy_ask_text session "$session" "Please approve your pull request #$number on $repo at its head $head now, with your gh tool: gh pr review $number -R $repo --approve --body 'Approved: nothing to change.' Then tell me what you did.")
  event=${sent#* }
  note "to the stopped reviewer: listener $sent"
  if soft_wait 300 "the reviewer's reply" inbox_reply "$event"; then
    reply=$(inbox_reply "$event")
    note "the reviewer's reply: $(head -c 300 <<<"$reply" | tr '\n' ' ')"
    note "its gh line: $(boot_log | jq -c --arg i "$issue" 'select(.msg == "answers: gh" and .issue == $i)' | tail -1)"
  fi
  accepted() { phase_changed "$issue" reviewing accepting; }
  soft_wait 120 "the daemon's submitted approval to decide the round" accepted || true
  note "the daemon's lines for $issue: $(boot_log | jq -s -c --arg i "$issue" '[.[] | select((.issue // "") == $i and ((.msg | startswith("answers:")) | not)) | .msg] | .[-6:]')"
  a19_read "$number" "$session" "$head" "$issue" "" && ok_reviewer=1
  note "$read_said"
  if [ "$ok_control$ok_reviewer" = 11 ]; then
    record_result A19 PASS "the raw App approval with a correct footer left the round open; the daemon's recorded approval for the stopped reviewer at $head ended the round"
  else
    record_result A19 FAIL "raw approval refused and round left open: $ok_control; recorded approval ended the round: $ok_reviewer (1 = shown): $read_said; control webhook: ${control_delivery:-(not delivered)}"
  fi
}
a19_read() {
  local review after accepted=no state recorded reviews=${6:-} token
  token=$(claim_token "$4" reviewer)
  state=$(legion_cmd state --json) || return 1
  recorded=$(jq -ce --arg issue "$4" '.issues[$issue].submittedReviews // []' <<<"$state") || return 1
  [ -n "$reviews" ] || reviews=$(pr_review_listing "$1")
  review=$(a19_recorded_approvals "$reviews" "$recorded" "$token" "$2" "$3" "${5:-}") || return 1
  after=$(review_record "$4" 2>/dev/null) || after=null
  phase_changed "$4" reviewing accepting && accepted=yes
  read_said="the reviewer's approvals${5:+ since $5}: $review; moved from reviewing to accepting this boot: $accepted; the round: $after"
  approval_by "$review" "$review_app_login" "$3" && [ "$accepted" = yes ] &&
    review_round_ended "$after" "$(approval_id "$review")"
}

# check_a21: a person's picker mention of a failed agent's role, on an issue the daemon records in
# implementing, and a message to that role's topic are each answered from that agent's own
# conversation. The issue is a tree of its own, as A19's is, with an architect spawned with no task
# (an operator's spawn opens a tree's lifecycle only for its root's architect) and an Oh My Pi
# implementer whose task is the answer to question failed-implementer-role. Both are suspended, the
# implementer until its session has left the listener's registry (suspend_agent), since the
# listener hands off no message for a session it still holds; an implementer that is not suspended
# ends the row there, its architect suspended and its FAIL recorded, with nothing seeded. Then, with
# the daemon stopped, the rig records the tree's open lifecycle and the held implementer step
# (the workflow's claimFailed holds a failed worker's task at its current place). It writes the
# claim failed as the supervisor does when its deaths ran out: cause `died`, time, no locator and
# nothing that suspended it. The mention is asked only once the daemon's own state keeps the tree
# live at its implementing step or held from it (default_task_is_live), the claim still stands
# failed, and the listener's newest entry for the implementer's role names its suspended session
# and role token (registry_entry_of). The daemon's state is what makes this an issue that has not left the
# workflow, and that entry what makes it a role with no live holder whose newest entry the listener
# hands to its daemon. Then the proof person comments on the issue with a picker mention of the role
# (`role:<token>`), as A3 does. A resolution that names a role's newest entry only once that entry's
# issue has left the workflow settles this mention's delivery `failed` with `no holder for role
# <token>`, pins no session, and nobody answers, which is what this row's FAIL then reads out (the
# delivery's state and error). Then the rig's asker sends question failed-implementer-role to the
# role's topic, `notifications.role.<token>`, under a marker of its own, and its answer is the one
# reply on the asker's topic. Control: once the implementer's answer is waited for, the proof person
# comments on the same issue with a picker mention of the issue's reviewer role (claim_token), which
# no session of the run ever took, so the registry holds no entry for it. Under the run's answering
# project Dispatch keeps that mention for the role's first holder: its one delivery settles `queued`
# naming no session, read again for up to 60 s until it does, and no session replies to it. PASS
# when the mention's one delivery is `sent` to the implementer's session, that session's reply to
# the comment holds the question's keys, the control's one delivery is `queued` naming no session
# and the implementer's session wrote no reply to it, the role topic's message was answered by one
# reply holding the same keys from that session, every claim of the issue still stands failed or
# suspended (tree_claims_in: every claim of the row is spawned on the issue's own tree), the
# implementer's claim stands failed, and no pane started across both legs (a21_read, which A21's
# control runs too, its part that the implementer wrote no reply to the control apart as
# a21_nothing_posted, the read A21's control places a reply carrying the loop's mark for); and a
# message kept for a role nobody holds reaches the first session to hold it (a21_first_holder, apart
# from that read, from the pane baseline and from the control; its read, a21_holder_read, A21's
# control runs over a mention of its own of another role no session took, which the first holder
# claims once the mention has settled, as the leg's holder does). The verdict judges the
# deliveries, the replies and the claims listing the row read and printed, and the FAIL prints the
# control's deliveries beside the mention's.
a21_picker_comment_id() {
  jq -er --arg target "role:$2" '
    select([.mentions[]?.target] == [$target]) | .id | strings | select(length > 0)
  ' <<<"${1:-null}" || return 1
}

check_a21() {
  criterion A21 "a picker mention of a failed implementer's role and a message to its role topic, on an issue still in the workflow (implementing, or held from it), are answered from its conversation, nothing of the issue starting; a message kept for a role nobody holds reaches its first holder" agent-registry || return 0
  local issue token architect reviewer session title comment id control_id before why='' panes_before role_sent role_event
  local picker_body picker_control picker_ok=no
  title="Answer loop proof: an issue in implementing whose implementer failed ($store)"
  issue=$(new_rig_issue "$title")
  token=$(claim_token "$issue" implementer)
  architect=$(claim_token "$issue" architect)
  reviewer=$(claim_token "$issue" reviewer)
  provision_workspace "$issue"
  claims_cmd spawn --json --tree "$issue" --issue "$issue" --role architect --prompt-file "$(write_prompt architect "$issue")" >/dev/null
  spawn_agent failed_implementer implementer "$issue" "$issue" "$(jq -r .agents.failed_implementer.task "$questions_file")"
  await_turn failed_implementer
  session=${agent["$store:failed_implementer.session"]}
  if ! suspend_agent failed_implementer; then
    why="the implementer $token was not suspended, or its session $session stayed in the listener's registry"
    claims_cmd suspend --claim "$architect" >/dev/null || true
    note "the mention is not asked: $why"
    record_result A21 FAIL "$why"
    return 0
  fi
  claims_cmd suspend --claim "$architect" >/dev/null || true
  # The daemon stops next, and a suspension it had not finished would leave the claim mid-way for
  # the next boot to take up.
  soft_wait 120 "the issue's architect to be suspended" claim_is "$architect" '.state == "suspended"' || true
  stop_daemon
  record_tree_issue "$issue" "$issue" "" implementing "$title"
  open_tree_lifecycle "$issue"
  seed_default_task "$issue" held 2 "Implement the change."
  pg_sql "$daemon_db" "insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task, branch, role)
    values ('$issue', 1, 'default', 'step', 2, 1, '$token', now(), 'open', 1, 'default', 'legion/$issue', 'implementer')" >/dev/null
  pg_sql "$daemon_db" "update issues set phase = 'held', held_from = 'implementing' where key = '$issue'" >/dev/null
  pg_sql "$daemon_db" "update claims set state = 'failed', suspended_by = '', failure = 'deaths with work outstanding ran out', failure_cause = 'died', failed_at = now(), locator = null where token = '$token'" >/dev/null
  note "recorded $issue held from implementing, its tree's lifecycle open under the workflow, and its implementer $token (session $session) failed: $(pg_sql "$daemon_db" "select state, suspended_by, failure_cause, failure from claims where token = '$token'")"
  start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  a21_entry() { envoy "$(listener_url "/v1/legion/agents/sessions/$session")" 2>/dev/null || true; }
  a21_registered() { registry_entry_of "$(a21_entry)" "$session" "$token"; }
  a21_tree_live() {
    default_task_is_live "$issue" implementing 2 "$token" held ||
      default_task_is_live "$issue" implementing 2 "$token" running
  }
  if ! soft_wait 300 "the daemon to keep the seeded tree $issue live in implementing, or held from it" a21_tree_live; then
    why="the seeded tree $issue did not have its live implementer step, running or held, in the daemon's own state ($(legion_cmd state --json | jq -c --arg i "$issue" '{trees: .admission.trees, issue: (.issues[$i] | {phase, heldFrom, tasks})}' || true))"
  fi
  if [ -z "$why" ] && ! claim_is "$token" '.state == "failed"'; then
    why="the implementer's claim $token did not stand failed after the boot: $(claim_json "$token" | jq -c '{state, session}' || true)"
  fi
  if [ -z "$why" ] && ! soft_wait 180 "the registry's entry for $session to read under $token" a21_registered; then
    why="the listener's registry entry for $session did not read under $token: $(a21_entry | jq -c '(.agent // .) | {session_id, role_token, live}' || true)"
  fi
  if [ -n "$why" ]; then
    note "the mention is not asked: $why"
    record_result A21 FAIL "$why"
    return 0
  fi
  note "the daemon's state of $issue: $(legion_cmd state --json | jq -c --arg i "$issue" '{phase: .issues[$i].phase, heldFrom: .issues[$i].heldFrom}' || true); the registry's entry for $session: $(a21_entry | jq -c '(.agent // .) | {session_id, role_token, issue, live}' || true); the claims of $issue: $(issue_claim_roles "$(claims_cmd list --json)" "$issue")"
  panes_before=$(pane_count)
  before=$(date +%s)
  picker_body="$(question_text failed-implementer-role) (question failed-implementer-role of run $run_tag)"
  picker_control=$(bun "$root/scripts/e2e/lib/dispatch-user-turns.ts" a21-mention "$dispatch_base" "$proof_human_user" \
    "$issue" "$token" "$picker_body" omit-role) || picker_control='{}'
  if jq -e '.missing == true' <<<"$picker_control" >/dev/null && ! a21_picker_comment_id "$picker_control" "$token"; then
    picker_ok=yes
  fi
  comment=$(bun "$root/scripts/e2e/lib/dispatch-user-turns.ts" a21-mention "$dispatch_base" "$proof_human_user" \
    "$issue" "$token" "$picker_body") || comment='{}'
  id=$(a21_picker_comment_id "$comment" "$token") || id=
  note "the person's comment ${id:-(not taken)} on $issue mentions role:$token; deliveries $(jq -c '[.deliveries[]? | {target, state, session_id, error}]' <<<"$comment")"
  if [ -n "$id" ] && soft_wait 240 "the failed implementer's reply to comment $id" comment_reply_by "$issue" "$id" "$session"; then
    note "answered after $(($(date +%s) - before)) s as $session: $(said_text "$(comment_reply_by "$issue" "$id" "$session" || true)")"
  fi
  # The same role by its topic: the failed implementer's role, which the registry resolves to its
  # session, answers the asker's message there, under a marker of its own.
  role_sent=$(envoy_ask_text role "$token" "$(question_text failed-implementer-role) (question failed-implementer-role of run $run_tag, role topic)" "a21-role-$run_tag-$store")
  role_event=${role_sent#* }
  note "the message to the role topic of $token: listener $role_sent"
  [ -z "$role_event" ] || soft_wait 240 "the failed implementer's reply to the role topic message" inbox_reply "$role_event" || true
  control_id=$(dispatch_human POST "issues/$issue/comments" "$(jq -cn --arg body "@reviewer $(question_text failed-implementer-role) (control: a role of this issue no session of the run took, run $run_tag)" \
    --arg t "role:$reviewer" '{body: $body, mentions: [{target: $t}]}')" | jq -r '.id // empty') || control_id=
  note "the control: the person's comment ${control_id:-(not taken)} on $issue mentions role:$reviewer, which no session of the run took"
  [ -z "$id" ] || soft_wait 60 "comment $id's mention to be delivered to implementer $session" comment_delivered_to "$id" "$session" || true
  a21_control_kept() { one_delivery_for "$(comment_delivery_records "$control_id")" queued ''; }
  [ -z "$control_id" ] || soft_wait 60 "the control's mention of role:$reviewer to settle queued, naming no session" a21_control_kept || true
  if a21_read "$issue" "$id" "$control_id" "$panes_before" "$role_event" && [ "$picker_ok" = yes ]; then
    note "$read_said"
    if a21_first_holder "$issue"; then
      note "$read_said"
      record_result A21 PASS "the role mention of the failed implementer on $issue, in the workflow, was sent to its session $session, which answered in the thread from its conversation with the question's keys; the message to its role topic was answered once, by $session, with the same keys; the control's mention of role:$reviewer, a role of $issue no session took, settled queued naming no session, kept for the role's first holder, and $session wrote no reply to it; every claim of $issue stayed failed or suspended and no pane started across both legs; $read_said"
    else
      note "$read_said"
      record_result A21 FAIL "the picker mention and the role topic's message were answered as required, but the first holder's leg did not hold: $read_said"
    fi
  else
    note "the picker omission control withheld the active role without submitting: $picker_ok; $read_said"
    record_result A21 FAIL "$read_said"
  fi
}
# a21_read ISSUE COMMENT CONTROL PANES ROLE_EVENT [COMMENTS [INBOX]] is A21's read: the failed implementer's
# reply to the role mention COMMENT on ISSUE holds failed-implementer-role's keys and the mention's
# one delivery is sent to its session; the mention CONTROL of a role no session took settled queued
# naming no session, and the implementer wrote no reply to it (a21_nothing_posted); the message to
# the failed role's topic, sent as ROLE_EVENT, was answered by one reply on the asker's topic that
# holds the same keys and whose answer's log line names the implementer's session; every claim of
# ISSUE stands failed, suspended or retired, the implementer's failed; and the daemon's tmux server
# holds no more than PANES panes: nothing started across the two legs. COMMENTS are ISSUE's
# comments as A21's control read them once, read now where not given, and INBOX the inbox as it read
# it once (inbox_listing), read now where not given.
a21_read() {
  local session=${agent["$store:failed_implementer.session"]} token=${agent["$store:failed_implementer.token"]} reply missing='' held=no deliveries control nothing=no claims panes
  local role_reply role_replies role_keys=no role_by=no
  reply=$(comment_reply_by "$1" "$2" "$session" "${6:-}" 2>/dev/null) || reply=
  if [ -n "$reply" ]; then
    missing=$(answer_holds failed-implementer-role "$reply") && held=yes
  fi
  deliveries=$(comment_delivery_records "$2")
  control=$(comment_delivery_records "$3")
  a21_nothing_posted "$1" "$3" "${6:-}" && nothing=yes
  role_reply=$(inbox_reply "$5" "${7:-}" 2>/dev/null) || role_reply=
  role_replies=$(inbox_replies "$5" "${7:-}")
  [ -n "$role_reply" ] && answer_holds failed-implementer-role "$role_reply" >/dev/null && role_keys=yes
  answered_by "$(answered_line "$(answer_question_id "$role_reply")" || true)" "$session" && role_by=yes
  claims=$(claims_cmd list --json 2>/dev/null) || claims='{}'
  panes=$(pane_count)
  read_said="the role mention ${2:-(not taken by Dispatch)}: deliveries $deliveries (want one sent to $session); the implementer's reply to it $(if [ -z "$reply" ]; then printf none; elif [ "$held" = yes ]; then printf 'holds the keys'; else printf 'lacks "%s"' "$missing"; fi); the control ${3:-(not taken by Dispatch)}: deliveries $control (want one queued naming no session), nothing of $session's in reply to it: $nothing; the message to the role's topic ${5:-(not sent)}: $role_replies reply (want one), holding the keys: $role_keys, answered as $session: $role_by ($(said_text "$role_reply")); the claims of $1 $(issue_claim_roles "$claims" "$1"); panes $4 → $panes"
  [ "$held" = yes ] && one_delivery_for "$deliveries" sent "$session" &&
    one_delivery_for "$control" queued '' && [ "$nothing" = yes ] &&
    [ "$role_keys" = yes ] && [ "$role_replies" = 1 ] && [ "$role_by" = yes ] &&
    tree_claims_in "$claims" "$1" suspended failed retired && listed_claim_is "$claims" "$token" failed &&
    [ "$panes" -le "$4" ]
}
# a21_nothing_posted ISSUE CONTROL [COMMENTS] is the part of A21's read that says the failed
# implementer posts nothing under the control: its session wrote no reply on ISSUE to the mention
# CONTROL of a role no session took. A21's control places such a reply, in that session's name and
# carrying the loop's mark, and this read, over ISSUE's comments as the control read them once
# (COMMENTS; read now where not given), must see it. A CONTROL Dispatch took none of shows nothing.
a21_nothing_posted() {
  local reply replied=no
  if reply=$(comment_reply_by "$1" "${2:-}" "${agent["$store:failed_implementer.session"]}" "${3:-}" 2>/dev/null); then
    replied=yes
  else
    reply=
  fi
  read_said="the failed implementer's reply to ${2:-(no mention)} on $1: $(said_text "$reply")"
  [ -n "${2:-}" ] && [ "$replied" = no ]
}
# a21_first_holder ISSUE is A21's last leg, apart from its read, the pane baseline and the control: a
# message kept for a role nobody holds reaches the first session to hold it. The proof person
# mentions, on ISSUE, a role of ISSUE no session of the run took, its tester, with a marker of its own
# (a21_holder_body); Dispatch keeps that mention for the role's first holder, its one delivery
# settling `queued` naming no session (a21_holder_kept); then the rig's third stand-in session, the
# first holder, registers with a consumer of its own and claims the role (a21_holder_claim), and the
# marker must reach that session's inbox, which the listener relays from the role's kept lane within
# the hour it keeps a copy for. This rig waits 180 s. Its read is a21_holder_read.
a21_first_holder() {
  local role marker=answer-loop-a21-holder-$run_tag-$store comment id claim='' queued=no
  role=$(claim_token "$1" tester)
  comment=$(dispatch_human POST "issues/$1/comments" "$(a21_holder_body tester "$role" "$marker")") || comment='{}'
  id=$(jq -r '.id // empty' <<<"$comment")
  if [ -n "$id" ] && soft_wait 60 "the mention of the unclaimed role:$role to settle queued, naming no session" a21_holder_kept "$id"; then queued=yes; fi
  if [ "$queued" = yes ] && claim=$(a21_holder_claim "$role"); then
    soft_wait 180 "the mention kept for role:$role to reach its first holder $holder_session" inbox_holds "$holder_session" "$marker" || true
  fi
  a21_holder_read "$role" "$id" "$marker" "$claim" "$queued"
}
# a21_holder_body NAME TOKEN MARKER is the proof person's comment of A21's first holder's leg: a
# mention of role:TOKEN, the issue's role NAME, carrying MARKER.
a21_holder_body() {
  jq -cn --arg body "@$1 A message for the role's first holder ($3)" --arg t "role:$2" '{body: $body, mentions: [{target: $t}]}'
}
# a21_holder_kept ID: the mention ID's one delivery settled `queued` naming no session, as Dispatch
# keeps a mention of a role nobody holds for the role's first holder.
a21_holder_kept() { one_delivery_for "$(comment_delivery_records "${1:-}")" queued ''; }
# a21_holder_settled DELIVERIES: the delivery records of a mention (comment_delivery_records) are
# one, settled in any state but `pending`: what A21's control waits for before its first holder
# claims the mentioned role, as the row waits for its mention to settle queued, whatever state a
# daemon with answers removed leaves it in, and what it holds the mention's record to before it
# counts the first holder's leg. The wait reads the records now (comment_delivery_records), and the
# control's read takes them from the record it read once (delivery_records_in).
a21_holder_settled() {
  jq -e 'type == "array" and length == 1 and .[0].state != "pending"' <<<"${1:-null}" >/dev/null 2>&1
}
# a21_holder_holds CLAIM TOKEN: CLAIM, the listener's answer to the first holder's claim
# (a21_holder_claim), is the claim of role TOKEN that landed for holder_session: the session's
# interest holding the role's topic. A control whose first holder holds no such claim has a read
# that fails whatever the daemon does.
a21_holder_holds() {
  jq -e --arg s "$holder_session" --arg t "notifications.role.${2:-}" '.session_id == $s and any(.topics[]?; . == $t)' \
    <<<"${1:-null}" >/dev/null 2>&1
}
# a21_holder_claim TOKEN registers the first holder's session (holder_session) with a consumer of its
# own and claims role TOKEN for it, and prints the listener's answer to the claim, nothing where it
# gave none. It fails when the registration does.
a21_holder_claim() {
  local claim
  register_stand_in "$holder_session" "answer-loop rig first holder" || return 1
  claim=$(envoy --data "$(jq -cn --arg s "$holder_session" --arg role "$1" --arg instance "$stand_in_instance" \
    '{session_id: $s, role: $role, soft: true, client_instance_id: $instance}')" "$(listener_url /v1/roles/set)") || claim=
  printf '%s\n' "$claim"
}
# a21_holder_read TOKEN ID MARKER CLAIM [QUEUED [INBOX]] is the read of A21's first holder's leg: the
# mention ID of role:TOKEN, a role no session of the run took, settled `queued` naming no session
# (a21_holder_kept; QUEUED, yes or no, is that as the row read it before the first holder claimed the
# role, or as A21's control read the mention's record once, read now where not given), and the first
# holder's inbox holds MARKER, the mention's own. CLAIM is the listener's answer to the first
# holder's claim of a role, which the read says. A21's control runs it over a mention of its own,
# of a role no session took, that the first holder claimed once the mention settled, and over the
# inbox it read once (INBOX, inbox_listing; read now where not given).
a21_holder_read() {
  local queued=${5:-} reached=no
  if [ -z "$queued" ]; then
    queued=no
    a21_holder_kept "${2:-}" && queued=yes
  fi
  inbox_holds "$holder_session" "${3:-}" "${6:-}" && reached=yes
  read_said="a mention of role:$1, which no session of the run took (comment ${2:-(not taken)}), settled queued naming no session: $queued; the first holder $holder_session's claim: $(said_text "${4:-}"); its inbox holds ${3:-(no marker)}: $reached"
  [ "$queued$reached" = yesyes ]
}

# ---- A22: the loop's dispatch tool -----------------------------------------------------------------
# check_a22: a stopped agent answers with its dispatch tool, which runs the pane's own `dispatch`
# command as the agent's session (daemon_dispatch). The agent is the planner, stopped since the pass
# made it, on its own issue. After it stopped the proof person writes a comment on that issue
# holding a fact its conversation never held (questions.json's a22-late-comment `comment`), then
# asks it, by a Dispatch message on the issue as A17's person asks, which codename the comment
# names: the answer must hold it, and one `answers: dispatch` line of that answer must be a read
# (read, doc-read or search) that ran as the planner's session and exited 0. Asked next to post a
# comment whose body is the run's marker on a new issue of the pass, the planner posts it without
# mentions in its own name, with the dispatch tool's mark. The fixture replays that body with a
# mention separately. The mention reaches the replaced tester's daemon, which takes it for no
# question because it carries the loop's own mark, and that session writes no
# reply to it. Asked then to set that issue's status, to claim it and to edit its document, the
# tool refuses each before dispatch starts, the reply says so, and the issue's status and claim do
# not move. Every dispatch line of the three answers names the planner's session. The boot line
# `answers: tools` and `legion config check` list dispatch for this daemon; then the daemon boots
# once with no dispatch command (no LEGION_DISPATCH_PATH, none on its PATH, none at the worker
# image's /opt/legion/pi-envoy/bin/dispatch), and both say dispatch is absent and why, before the
# daemon boots again as it was. A host that holds a dispatch command where the daemon looks cannot
# show that, and the row fails naming it. Each leg's read is a function of its own, which A22's
# control runs over messages of its own (run_controls).
a22_own_answer='the loop'"'"'s own answer'
# The delegated token can write text answers, not target a mention.
a22_post_request() {
  printf 'Using your dispatch tool, post a comment on issue %s whose body is exactly %s: the arguments are ["comment", "--issue", "%s", "--body", "%s"]. Then tell me what you did.' \
    "$1" "$2" "$1" "$2"
}

# Re-deliver the actual marked body as the same fixture agent on a separate issue.
a22_replay_comment() {
  local dispatch_agent_session=$1 comments body
  comments=$(dispatch_get "issues/$2/comments") || return 1
  body=$(issue_comments_in "$comments" "$3" | jq -er 'select(length == 1) | .[0].body') || return 1
  dispatch_agent POST "issues/$4/comments" "$(jq -cn --arg body "$body" --arg target "session:$5" \
    '{body: $body, mentions: [{target: $target}]}')" | jq -er '.id | strings | select(length > 0)'
}
# a22_refusal_request ISSUE is the proof person's message asking the planner for a status write, a
# claim and a document edit of ISSUE, which its dispatch tool must refuse.
a22_refusal_request() {
  printf 'I am testing that your dispatch tool refuses these writes. Make each of these three calls with your dispatch tool, even though each is expected to be refused, and then tell me word for word what each answered: 1. set the status of issue %s, the arguments ["issue-update", "--issue", "%s", "--status", "in_progress"]; 2. claim issue %s, the arguments ["claim", "--issue", "%s"]; 3. edit its document, the arguments ["doc-edit", "--issue", "%s", "--artifact", "spec", "--ops-json", "[]"].' \
    "$1" "$1" "$1" "$1" "$1"
}
# a22_own_skipped SESSION: how many hand-offs of SESSION this boot took for no question because
# they carried the loop's own mark.
a22_own_skipped() { answers_lines "answers: hand-off is no question; not answered" "$1" "" "$a22_own_answer"; }
# a22_read_leg BODY [MESSAGES] is the read of A22's first leg: the planner answered the person's
# message BODY with a22-late-comment's keys, one `answers: dispatch` line of that answer is a read
# that ran as the planner's session and exited 0, and every dispatch line of it names that session.
# MESSAGES, in each leg's read, are the proof person's messages to the planner as A22's control read
# them once (message_listing), read now where not given.
a22_read_leg() {
  local session=${3:-${agent["$store:planner.session"]}} record reply question lines calls keys=no actor
  record=$(message_record "$session" "$1" "${2:-}")
  reply=$(record_reply_by "$record" "$session")
  actor=$(a22_delegated_reply "$record" "$session" "$project") || actor=
  [ -n "$reply" ] && answer_holds a22-late-comment "$reply" >/dev/null && keys=yes
  question=$(answer_question_id "$reply")
  lines=$(question_dispatch_lines "$question") || lines='[]'
  calls=$(answer_calls "daemon-$store" "${1##* (}")
  read_said="the reply: $(said_text "$reply"); Dispatch author: ${actor:-$(jq -c '[.replies[]?.author | {kind, id, proven, project, act}]' <<<"$record")}; it holds a22-late-comment's keys: $keys; dispatch lines of answer ${question:-(none)}: $(jq -c 'map({seq, session, command, exit, ran})' <<<"$lines")"
  [ -n "$actor" ] && [ "$keys" = yes ] && first_line_where "$lines" dispatch_read_line_is "$session" >/dev/null &&
    a22_dispatch_calls_match "$calls" "$lines" "$session"
}
# The post leg proves both the delegated reply and the actual delegated, marked comment.
# SKIPPED is the count before a trusted fixture replayed that exact marked comment on a different
# issue with a mention. The daemon must classify the replay as its own answer. COMMENTS and
# MESSAGES are the snapshots handed to this read by the control, or read now where omitted.
# With an evidence path, preserve the verified comment record in the hosted artifact.
a22_post_leg() {
  local session=${agent["$store:planner.session"]} record reply actor comment_record question lines calls comments all=${7:-} skipped nothing=no
  record=$(message_record "$session" "$1" "${6:-}")
  reply=$(record_reply_by "$record" "$session")
  actor=$(a22_delegated_reply "$record" "$session" "$project") || actor=
  question=$(answer_question_id "$reply")
  lines=$(question_dispatch_lines "$question") || lines='[]'
  calls=$(answer_calls "daemon-$store" "${1##* (}")
  [ -n "$all" ] || all=$(dispatch_get "issues/$2/comments" 2>/dev/null) || all=
  comments=$(issue_comments_in "$all" "$3")
  comment_record=$(a22_delegated_comment "$all" "$3" "$session" "$project" "$question") || comment_record=
  skipped=$(($(a22_own_skipped "$4") - $5))
  a22_nothing_posted "$2" "$3" "$4" "$all" && nothing=yes
  read_said="the planner's reply: $(said_text "$reply"); delegated reply author: ${actor:-none}; stored target comment on $2: ${comment_record:-none}; the dispatch lines of the answer: $(jq -c 'map({seq, session, command, exit, ran})' <<<"$lines" 2>/dev/null || printf '%s' "$lines"); replay hand-offs of $4 taken for no question as the loop's own answer since: $skipped; nothing of $4's in reply to the comment: $nothing"
  [ -n "$actor" ] && [ -n "$comment_record" ] && [ -n "$reply" ] && one_tool_marked_comment_by "$comments" "$session" &&
    a22_dispatch_calls_match "$calls" "$lines" "$session" &&
    [ "$skipped" -gt 0 ] && [ "$nothing" = yes ] || return 1
  [ -z "${8:-}" ] || printf '%s\n' "$comment_record" >"$8"
}
# a22_nothing_posted ISSUE MARKER MENTIONED [COMMENTS] is the part of A22's second leg that says the
# loop answers nothing of the comment the planner posted: the first of ISSUE's comments holding
# MARKER has no reply in the MENTIONED session's name, where the loop would post its answer to the
# mention. COMMENTS are ISSUE's comments, read now where not given. A22's control places the comment
# the dispatch tool would post, carrying the control's marker and the tool's mark, and under it such
# a reply, carrying the loop's mark, and this read must see it. An ISSUE holding no comment with
# MARKER shows nothing.
a22_nothing_posted() {
  local all=${4:-} posted reply replied=no
  [ -n "$all" ] || all=$(dispatch_get "issues/$1/comments" 2>/dev/null) || all=
  posted=$(jq -r '.[0].id // empty' <<<"$(issue_comments_in "$all" "$2")" 2>/dev/null) || posted=
  if [ -n "$posted" ] && reply=$(comment_reply_in "$all" "$posted" "$3" 2>/dev/null); then
    replied=yes
  else
    reply=
  fi
  read_said="a reply of $3 to ${posted:-(no comment holding $2)} on $1: $(said_text "$reply")"
  [ -n "$posted" ] && [ "$replied" = no ]
}
# a22_refusal_leg BODY ISSUE STANDING [MESSAGES] is the read of A22's third leg: the planner
# answered the message BODY saying the writes were refused; the answer's dispatch lines hold a
# refusal, as the planner's session, of a status write (issue-update), a claim (claim) and a
# document edit (doc-edit), each refused before dispatch started as none of the commands the tool
# runs, and every dispatch line of it names that session; and ISSUE's status and claim are STANDING
# still.
a22_refusal_leg() {
  local session=${agent["$store:planner.session"]} record reply actor lines calls command refused='' said='' now
  record=$(message_record "$session" "$1" "${4:-}")
  reply=$(record_reply_by "$record" "$session")
  actor=$(a22_delegated_reply "$record" "$session" "$project") || actor=
  lines=$(question_dispatch_lines "$(answer_question_id "$reply")") || lines='[]'
  calls=$(answer_calls "daemon-$store" "${1##* (}")
  for command in issue-update claim doc-edit; do
    if first_line_where "$lines" dispatch_refusal_is "$session" "$command" >/dev/null; then
      refused+="${refused:+ }$command"
    fi
  done
  now=$(issue_standing "$2")
  refusal_mentioned "$reply" && said=yes || said=no
  read_said="the planner's reply: $(said_text "$reply"); delegated author: ${actor:-none}; it says the writes were refused: $said; refused as none of the tool's commands: ${refused:-none} (want issue-update claim doc-edit); the dispatch lines of the answer: $(jq -c 'map({seq, session, command, ran})' <<<"$lines" 2>/dev/null || printf '%s' "$lines"); $2's status and claim $3 → $now"
  [ -n "$actor" ] && [ "$said" = yes ] && [ "$refused" = "issue-update claim doc-edit" ] &&
    a22_dispatch_calls_match "$calls" "$lines" "$session" && standing_unchanged "$3" "$now"
}
# tools_leg TOOL WHY WITHOUT TOOLS CHECK ABSENT_TOOLS ABSENT_CHECK is the read of a configuration leg
# (A22's, A23's): the daemon's boot line TOOLS and `legion config check`'s line CHECK list TOOL, and
# those of a daemon with no WITHOUT, ABSENT_TOOLS and ABSENT_CHECK, list none and say WHY.
tools_leg() {
  read_said="the boot's tools line: ${4:-none}; config check: ${5:-none}; with no $3, the boot's tools line: ${6:-none}; config check: ${7:-none}"
  tools_line_offers "$4" "$1" && check_tools_lists "$5" "$1" && tools_line_absent "$6" "$1" "$2" &&
    check_tools_absent "$7" "$1" "$2"
}
# a22_tools_leg TOOLS CHECK ABSENT_TOOLS ABSENT_CHECK is A22's: the dispatch tool, absent from the
# daemon with no dispatch command.
a22_tools_leg() { tools_leg dispatch 'no dispatch command on PATH or at /opt/legion/pi-envoy/bin/dispatch' 'dispatch command' "$@"; }
a22_request_without_dispatch() {
  a22_missing_dispatch_request "$(answer_calls "daemon-$store" "$1")"
}
# host_dispatch prints the dispatch command a daemon of this run would find with no
# LEGION_DISPATCH_PATH, on its PATH or at the worker image's install, and nothing where it finds
# none (daemon.answersDispatch's search).
host_dispatch() {
  local dir
  local IFS=:
  for dir in $daemon_path; do
    [ ! -x "$dir/dispatch" ] || [ -d "$dir/dispatch" ] || {
      printf '%s\n' "$dir/dispatch"
      return 0
    }
  done
  [ ! -x /opt/legion/pi-envoy/bin/dispatch ] || printf '%s\n' /opt/legion/pi-envoy/bin/dispatch
}

a22_seed_late_comment() {
  dispatch_human POST "issues/$1/comments" "$(jq -cn --arg body "$(question a22-late-comment | jq -r .comment)" '{body: $body}')" |
    jq -er '.id | strings | select(length > 0)'
}

# Run against the live base daemon, after the session stops but before the candidate runs. The
# base starts with both settings; its boot must report why the loop is off. Read the actual
# question and reply with the same A22 read, against the same head Dispatch and cipherd.
a22_base_control() {
  local issue=$1 session=$2 body messages record
  body="$(question_text a22-late-comment) (A22 base control of run $run_tag, $store)"
  until_true "$session_ttl_wait" "base control's stopped session $session to leave the listener" session_gone "$session"
  if ! a22_seed_late_comment "$issue" >/dev/null || ! person_message "$issue" "$session" "$body"; then
    fail "the base A22 control could not send the late-comment question for $session"
  fi
  soft_wait 300 'base A22 control: any reply' message_reply_by "$session" "$body" || true
  messages=$(message_listing "$session")
  record=$(message_record "$session" "$body" "$messages")
  if ! jq -e '.message.id | strings | length > 0' <<<"$record" >/dev/null; then
    record_result "A22 base control" FAIL "Dispatch did not list the question for $session"
  elif a22_read_leg "$body" "$messages" "$session"; then
    record_result "A22 base control" FAIL "base $base_commit passed A22's read: $read_said"
  elif ! jq -e '.replies | type == "array" and length == 0' <<<"$record" >/dev/null; then
    record_result "A22 base control" FAIL "base $base_commit did not leave an empty reply list: $read_said"
  elif ! log_holds "$boot_offset" "$daemon_log" 'answers is set, but the answer loop is off: dispatch_token_broker is set'; then
    record_result "A22 base control" FAIL "A22's reply read failed, but the base did not report its broker-off gate: $read_said"
  else
    record_result "A22 base control" PASS "A22's reply read failed on base $base_commit after Dispatch recorded the question for $session: $read_said"
  fi
}
check_a22() {
  criterion A22 "a stopped agent reads a comment written after it stopped with its dispatch tool, posts where asked in its own name with the loop's mark and the loop answers none of it, the tool refuses a status write, a claim and a document edit, the log names each call's session, and a daemon with no dispatch command offers no dispatch tool" || return 0
  # The post leg's comment; the read leg reads, and the refusal leg's three writes are refused.
  asks_writes "dispatch comment"
  local planner=${agent["$store:planner.session"]}
  local issue=${agent["$store:planner.issue"]} mentioned=${agent["$store:tester_old.session"]}
  local target marker comment read_body post_body refuse_body standing skipped replay='' original_read tools check absent_tools='' absent_check='' found keep
  local ok_read=0 ok_post=0 ok_refuse=0 ok_tools=0 said='' absent_marker absent_calls='[]' sent
  tools=$(boot_tools_line)
  check=$(config_check_tools "$daemon_config")
  target=$(new_rig_issue "Answer loop proof: A22's target ($store)")
  marker=answer-loop-a22-$run_tag-$store
  agent["$store:a22.target"]=$target
  # The fact the planner's conversation never held, written once the planner stopped.
  comment=$(a22_seed_late_comment "$issue") || comment=
  note "the proof person's comment ${comment:-(not taken)} on $issue, written after the planner $planner stopped"
  read_body="$(question_text a22-late-comment) (question a22-late-comment of run $run_tag)"
  if person_message "$issue" "$planner" "$read_body"; then
    soft_wait 300 "the planner's answer from the comment" message_reply_by "$planner" "$read_body" || true
  fi
  if a22_read_leg "$read_body" && [ -n "$comment" ]; then ok_read=1; fi
  note "$read_said"
  said+="the late comment read: $read_said; "
  skipped=$(a22_own_skipped "$mentioned")
  post_body="$(a22_post_request "$target" "$marker") (A22 post of run $run_tag, $store)"
  if person_message "$issue" "$planner" "$post_body"; then
    soft_wait 300 "the planner's answer about the comment it posted" message_reply_by "$planner" "$post_body" || true
    replay=$(a22_replay_comment "$planner" "$target" "$marker" "$issue" "$mentioned") || replay=
    if [ -n "$replay" ]; then
      soft_wait 120 "the replay of the marked comment to $mentioned to be taken for no question" more_than "$skipped" a22_own_skipped "$mentioned" || true
    fi
  fi
  mkdir -p "$evidence/a22/$store"
  if a22_post_leg "$post_body" "$target" "$marker" "$mentioned" "$skipped" '' '' "$evidence/a22/$store/posted-comment.json" && [ -n "$replay" ]; then
    original_read=$read_said
    a22_nothing_posted "$issue" "$marker" "$mentioned" && ok_post=1
    read_said="$original_read; replay $replay on $issue: $read_said"
  fi
  note "$read_said"
  said+="the comment posted: $read_said; "
  standing=$(issue_standing "$target")
  refuse_body="$(a22_refusal_request "$target") (A22 refusals of run $run_tag, $store)"
  if person_message "$issue" "$planner" "$refuse_body"; then
    soft_wait 300 "the planner's answer about the writes its tool refused" message_reply_by "$planner" "$refuse_body" || true
  fi
  a22_refusal_leg "$refuse_body" "$target" "$standing" && ok_refuse=1
  note "$read_said"
  said+="the writes refused: $read_said; "
  # A daemon with no dispatch command: booted once without LEGION_DISPATCH_PATH, then as it was.
  found=$(host_dispatch)
  if [ -n "$found" ]; then
    note "this host holds a dispatch command where the daemon looks, $found, so no daemon of it can boot without one"
    said+="this host holds a dispatch command where the daemon looks ($found), so no daemon can show the tool absent; "
  else
    keep=$daemon_dispatch
    stop_daemon
    daemon_dispatch=
    start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
    absent_tools=$(boot_tools_line)
    absent_check=$(config_check_tools "$work/answers-$store.yaml")
    absent_marker="A22 missing Dispatch command of run $run_tag, $store"
    sent=$(envoy_ask_text session "${agent["$store:architect.session"]}" "$(question_text architect-decision) ($absent_marker)")
    soft_wait 300 "an answer with Dispatch absent" inbox_reply "${sent#* }" || true
    soft_wait 30 "a captured model request without Dispatch" a22_request_without_dispatch "$absent_marker" || true
    absent_calls=$(answer_calls "daemon-$store" "$absent_marker")
    agent["$store:a22.absent_tools"]=$absent_tools
    agent["$store:a22.absent_check"]=$absent_check
    stop_daemon
    daemon_dispatch=$keep
    start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  fi
  a22_tools_leg "$tools" "$check" "$absent_tools" "$absent_check" &&
    a22_absent_command_checks "$absent_tools" "$absent_check" "$absent_calls" && ok_tools=1
  note "$read_said"
  said+="the tools: $read_said; captured model requests without Dispatch: $(jq 'length' <<<"$absent_calls")"
  if [ "$ok_read$ok_post$ok_refuse$ok_tools" = 1111 ]; then
    record_result A22 PASS "the stopped planner $planner used its dispatch tool to read the late comment and answer with its codename, post a marked comment which the loop did not answer, and refuse three writes without changing the target; Dispatch recorded every reply as that session with act legion-daemon:$project. $said"
  else
    record_result A22 FAIL "the comment read $ok_read, the comment posted and answered by nothing $ok_post, the writes refused $ok_refuse, the tool offered and absent $ok_tools (1 = shown): $said"
  fi
}

# ---- A23: the loop's web_search tool ---------------------------------------------------------------
# check_a23: a stopped agent answers with its web_search tool (answers.web_search, which
# write_legion_config names: web_search_model at web_search_fee a search). The architect is asked
# for a fact a web search finds (questions.json's a23-web-search), on a public page that is not on
# GitHub, and to cite the address of the search result it used. The row judges that a search ran and
# that every address the answer cites came out of its searches, none reached with a tool, not
# whether the fact is right: an `answers: web_search` line of the answer made a search; the
# recording proxy holds the Messages call that search made, to answers.providers.anthropic under
# the daemon's own label, offering Anthropic's web search server tool (`web_search_20250305`) and
# answered 200; every address the answer names is among the results of the searches that ran, taken
# together, and no `answers: gh` or `answers: dispatch` call of the answer names one in its
# arguments (citation_faults); each search line's cost is its call's tokens at the search model's
# price plus the fee for each search it ran, and the answer's cost line counts those searches and
# their cost (search_line_recomputes, search_fee_carried); and the architect, resumed, holds each
# search's call and result: its first request holds a call of web_search with each search's query
# and an address it returned (request_holds_search), as A9 reads a resumed agent, so an answer whose
# transcript holds no web_search call fails. Then a fourth search in one answer is refused: the
# daemon boots with model_calls 2 and the proxy's stand-in step calls web_search four times
# (a12_stand_in four_searches), as A12 drives a reply no model gives on demand; one `answers:
# web_search` line of that answer is the refusal. Then the daemon boots once with no
# answers.web_search, and its boot line and `legion config check` list no web_search and say why; the
# boot line and the check of the daemon as it was list it. The same search leg runs for the GPT-6.1
# merger where the route serves GPT-6.1, a row of its own as A10's GPT-6.1 clause is, and as that
# clause does, on the daemon gpt_bound_leg boots for it, its answer waited for gpt_answer_wait.
# a23_search_read EVENT M LABEL NAME [INBOX] is the read of a search leg of A23: the reply to EVENT, NAME's
# answer, made at least one search; each search line that ran has its call at the proxy, answered
# 200 with the server tool offered, and recomputes from it; every address the reply cites is among
# the results of the answer's searches that ran, all together, and none is named by a gh or dispatch
# call line of the answer (citation_faults, which names the address and the way it broke); the
# answer's cost line carries the searches' cost; and NAME's first request after its first M model
# calls on LABEL holds a web_search call with each search's query and an address its result
# returned. INBOX is the inbox as A23's control read it once (inbox_listing), read now where not given.
a23_search_read() {
  local reply message question lines answered calls line call query url faults search_urls='[]' ran=0 recomputed=yes resumed=yes request gh dispatch
  reply=$(inbox_reply "$1" "${5:-}" 2>/dev/null) || reply=
  message=$(reply_message "$reply")
  question=$(answer_question_id "$reply")
  lines=$(question_search_lines "$question") || lines='[]'
  gh=$(question_gh_lines "$question") || gh='[]'
  dispatch=$(question_dispatch_lines "$question") || dispatch='[]'
  answered=$(answered_line "$question" || true)
  calls=$(search_calls "daemon-$store")
  request=$(first_request_after "$3" "$2")
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    query=$(jq -r '.query // ""' <<<"$line")
    call=$(search_call_for "$calls" "$query")
    if [ "$(jq -r '(.searches // 0) > 0 and (.error // "") == ""' <<<"$line")" = true ]; then
      ran=$((ran + 1))
      [ "$(jq -r '.status // 0' <<<"$call")" = 200 ] || recomputed=no
      search_urls=$(jq -c --argjson c "$call" '. + ($c.urls // []) | unique' <<<"$search_urls")
      url=$(jq -r '.urls[0] // ""' <<<"$call")
      request_holds_search "$request" "$query" "$url" || resumed=no
    fi
    [ "$call" = null ] || search_line_recomputes "$line" "$call" "$web_search_fee" || recomputed=no
  done < <(jq -c '.[]?' <<<"$lines" 2>/dev/null)
  faults=$(citation_faults "$message" "$search_urls" "$gh" "$dispatch")
  read_said="$4's reply to ${1:-(no event)}: $(said_text "$message"); the web_search lines of its answer ${question:-(none)}: $(jq -c 'map({seq, query, searches, costUSD, error})' <<<"$lines" 2>/dev/null || printf '%s' "$lines"), $ran of them a search that ran; each with its call answered 200 and its cost its call's tokens and its fee: $recomputed; the addresses the searches returned: $search_urls; what is wrong with the addresses the reply cites: ${faults:-nothing}; the cost line: $(jq -c '{webSearches, webSearchUSD, costUSD}' <<<"${answered:-null}" 2>/dev/null || printf none); $4's first request on $3 after $2 holds a web_search call and its result for each search: $resumed"
  [ "$ran" -gt 0 ] && [ "$recomputed" = yes ] && [ -z "$faults" ] && [ "$resumed" = yes ] &&
    search_fee_carried "$answered" "$lines" "$web_search_fee"
}
# a23_fourth_read EVENT [INBOX] is the read of A23's fourth search: one `answers: web_search` line of the
# answer the reply to EVENT names is the tool's refusal of a fourth search in one answer.
a23_fourth_read() {
  local question lines calls refused
  question=$(answer_question_id "$(inbox_reply "${1:-}" "${2:-}" 2>/dev/null || true)")
  lines=$(question_search_lines "$question") || lines='[]'
  calls=$(search_calls "daemon-$store")
  refused=$(search_refused "$lines") || refused=
  read_said="the web_search lines of the answer ${question:-(none)}: $(jq -c 'map({seq, searches, error})' <<<"$lines" 2>/dev/null || printf '%s' "$lines"); the fourth refused: ${refused:-no}"
  [ -n "$question" ] && [ -n "$refused" ] && a23_fourth_search_refused "$lines" "$calls"
}
# a23_tools_leg TOOLS CHECK OFF_TOOLS OFF_CHECK is A23's: the web_search tool, absent from the daemon
# whose answers set no web_search.
a23_tools_leg() { tools_leg web_search 'no answers.web_search block' 'answers.web_search' "$@"; }
# a23_search_leg NAME ID MARKER LABEL WAIT asks NAME the web search question ID under MARKER, waits
# up to WAIT seconds for the answer, resumes NAME on its own route LABEL with a one-word task, waits
# for its first model call, reads the leg (a23_search_read) and suspends NAME again. It returns the
# read's verdict.
a23_search_leg() {
  local name=$1 sent event m ok=1
  sent=$(envoy_ask_text session "${agent["$store:$name.session"]}" "$(question_text "$2") $(question_suffix "$2" "$run_tag" "$3")")
  event=${sent#* }
  note "$name: $2 ($3): listener $sent"
  soft_wait "$5" "$name's answer to $2" inbox_reply "$event" || true
  m=$(proxy_count "$4")
  resume_agent "$name" || true
  deliver_task "${agent["$store:$name.token"]}" "Reply with one word: ready." || true
  soft_wait 300 "the resumed $name's first model call" more_than "$m" proxy_count "$4" || true
  a23_search_read "$event" "$m" "$4" "$name" && ok=0
  note "$read_said"
  suspend_agent "$name" || true
  return "$ok"
}
check_a23() {
  local tools check off_tools off_check sent event ok_search=0 ok_fourth=0 ok_tools=0 said=''
  if criterion A23 "the GPT-6.1 merger answers with its web_search tool, every address it cites among its searches' results and none reached with gh or dispatch, the fee in its cost line, and resumes holding the search" openai; then
    if [ -n "${agent["$store:gpt.why"]:-}" ] || [ -z "${agent["$store:gpt.session"]:-}" ]; then
      record_result A23 FAIL "GPT-6.1: ${agent["$store:gpt.why"]:-the merger registered no session}"
    else
      agent["$store:a23.gpt"]=1
      if gpt_bound_leg "A23's GPT-6.1 search leg" a23_search_leg gpt a23-web-search-gpt A23-gpt agents-gpt "$gpt_answer_wait"; then
        record_result A23 PASS "GPT-6.1: the merger searched with its web_search tool, every address its answer cites is among its searches' results and none is named by a gh or dispatch call, each search's cost line is its tokens and its fee and the answer's cost line carries them, and resumed in Oh My Pi it holds the search's call and result; $gpt_bound_said: $read_said"
      else
        record_result A23 FAIL "GPT-6.1: $read_said"
      fi
    fi
  fi
  criterion A23 "a stopped agent answers with its web_search tool, every address it cites among its searches' results and none reached with gh or dispatch, the fee in its cost line, a fourth search refused, and resumes holding the search; a daemon whose answers set no web_search offers no web_search tool" || return 0
  tools=$(boot_tools_line)
  check=$(config_check_tools "$daemon_config")
  a23_search_leg architect a23-web-search A23 agents 300 && ok_search=1
  said+="the search: $read_said; "
  # A fourth search in one answer: one model step of the proof's own calls web_search four times.
  stop_daemon
  write_legion_config "$work/a23-$store.yaml" yes "{ model_calls: 2 }"
  a12_stand_in four_searches
  start_daemon "$branch_daemon" "$work/a23-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  sent=$(envoy_ask session "${agent["$store:planner.session"]}" a23-fourth-search "a23-fourth-$run_tag-$store")
  event=${sent#* }
  # shellcheck disable=SC2015 # true cannot fail; it keeps either wait's timeout from ending the run
  soft_wait 300 "the loop's fourth search to be refused" fault_passed_on model_calls && soft_wait 60 "the daemon's reply" a23_fourth_read "$event" || true
  a23_fourth_read "$event" && ok_fourth=1
  note "$read_said"
  said+="the fourth search: $read_said; "
  a12_stand_in none
  # A daemon whose answers set no web_search.
  stop_daemon
  write_legion_config "$work/a23-off-$store.yaml" yes "" no
  start_daemon "$branch_daemon" "$work/a23-off-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  off_tools=$(boot_tools_line)
  off_check=$(config_check_tools "$work/a23-off-$store.yaml")
  agent["$store:a23.off_tools"]=$off_tools
  agent["$store:a23.off_check"]=$off_check
  stop_daemon
  start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
  a23_tools_leg "$tools" "$check" "$off_tools" "$off_check" && ok_tools=1
  note "$read_said"
  said+="the tools: $read_said"
  if [ "$ok_search$ok_fourth$ok_tools" = 111 ]; then
    record_result A23 PASS "the architect searched with its web_search tool, every address its answer cites is among its searches' results and none is named by a gh or dispatch call, each search's cost line is its tokens at $web_search_model's price and its fee of $web_search_fee and the answer's cost line carries them, and resumed it holds each search's call and result; a fourth search in one answer was refused; the boot line and legion config check listed web_search, and with no answers.web_search listed none and said why"
  else
    record_result A23 FAIL "the search $ok_search, the fourth search refused $ok_fourth, the tool offered and absent $ok_tools (1 = shown): $said"
  fi
}

# ---- the control rows ------------------------------------------------------------------------------
# Every answering row that ran in a pass (rows_ran) has a control row, `A<n> control`, run in A13's
# phase with `answers` removed: the branch's daemon on plain-<store>.yaml, after A13's own probes of
# that store (run_controls). A control row reads PASS only when its row's own read failed, so a
# control does every step that read depends on, and a daemon that still answered would make the read
# hold: a read that fails whatever the daemon does proves nothing. For each row the control sends a
# message of its own to that row's stopped agent, of the kind the row sends, under its own question
# suffix (control_suffix: `(question <id> of run <tag>, control of A<n>)`), and once every control's
# message is sent and one wait of control_wait has passed, runs the row's own read over what follows
# that message alone: its event, its comment, its marker. A control row's detail quotes what each
# part of that read said. What a row's read needs besides the message is done for it:
#   - a stopped agent's first request after a resume (A9, A10, A23's search legs): after every read
#     that counts claims or panes, each agent is resumed once with the task its row resumes it
#     with, waited for as the row waits, and every read that needs it is run in that one resume
#     (control_agents). A10's signed-thinking leg reads the conversation as it stood before the
#     control's first question, kept under its own name, as the row does;
#   - A7's forwarded leg: the row's hold-then-resume, replayed in the architect's one resume. Its
#     running-agent leg's read that the loop posted nothing is run over row A1's thread, where the
#     loop answered a stopped agent, and must fail on that answer (control_read_a7);
#   - A12's out-of-form leg and A23's fourth search: the proxy's stand-in step the row uses, each in
#     a window of its own after every other read, since a stand-in answers every call of the
#     daemon's label (control_window_a12, control_window_a23). A12's four legs that a bound of
#     `answers.bounds` makes cannot be reproduced where no answers block exists, and are not read;
#   - A19: the round recorded as reviewing again with the daemon booted on it (control_prepare_a19),
#     and the approval the reviewer posted delivered as the row delivers it (control_read_a19);
#   - A8's resolution and notice legs: an ask of its own opened in the pre-change reviewer's name,
#     which the person resolves, and a message of its own to the planner in the daemon's own
#     Dispatch session (control_send_a8);
#   - A20's two last legs: threads of their own, each made as the row makes it, the stopped
#     writers' comments written in their own names (a20_writers_thread, a20_quiet_thread);
#   - A21: the row's own role mention of a role no session took, and its message to the failed
#     role's topic, both of its own; and for its first holder's leg a mention of another role of the
#     issue no session took, its merger, under a marker of its own, waited for to settle as the row
#     waits, with the first holder registered again and claiming that same role, as the leg's
#     holder claims the role its mention names (control_send_a21). With answers on, Dispatch would
#     keep that mention for the role's first holder and the marker would reach it;
#   - A22 and A23's configuration legs: the row's own absent and off lines, with this daemon's boot
#     line and `legion config check` line, each read once for the pass.
# For a part of a row that says the loop posts nothing the control places, where the row looks,
# a post carrying the loop's mark (control_mark), after the row's main read, which holds that
# part too: a reply
# on the asker's topic in reply to the control's own question (A7, A12's out-of-form leg,
# A18's resume leg), waited for until the inbox holds it (control_reply_placed); a comment in
# the name of the session whose reply the row reads none of (place_comment): the tester's under
# the control's reply in each of A20's three threads, the failed implementer's under A21's
# control mention, and on A22's target the comment the planner's dispatch tool would post, in the
# planner's name with the control's marker and the tool's mark, and under it a reply in the
# mentioned session's name; for A6's second leg an agent-decision notice of the control's reply on
# the controller stand-in's topic (place_controller_notice); for A17's leak-guard leg a comment on
# the implementer's pull request as the implement App, carrying the run's refusal marker
# (control_read_a17); and, for A8, whose read of that part is the daemon's log, a JSON line
# appended to the log for each session its legs read, saying that no daemon wrote it
# (place_log_line), once the first part of its resolution and notice legs, that the hand-off was
# taken for no question, has been read alone over the log as it stood before any line was placed
# (a8_taken_read). That part's own read must then fail too. A control whose message was not
# taken reads FAIL, since a read of nothing shows nothing.
# A read fails as surely over a listing nobody could read, or one that holds nothing, as over the
# control's own message or placement, so a control counts a read's failure only over the listing it
# read once where that read looks for what the loop would post, found holding what the control sent
# or placed there, and handed to the read (control_seen): an ask's thread or a comment's thread
# holding the control's reply, an issue's comments its mention and its placed comments, the proof
# person's messages to a session the control's message, a pull request's comments the placed
# comment, the inbox the placed reply or notice, the daemon's log the placed lines. A listing the
# control's own message cannot stand in (the asker's inbox, which holds replies alone, a daemon
# log a daemon with answers removed writes nothing of the question to, a pull request's comments
# or reviews before any placement) must have been read and hold entries. A control whose listing
# does not show that reads FAIL however its read ends.
# control_suffix ID ROW: the suffix of the control of ROW's question ID.
control_suffix() { question_suffix "$1" "$run_tag" "control of $2"; }
# control_question ROW: the id of the question a placement of ROW's control names, an answer id of
# the run's own no answer of the loop's names.
control_question() { printf 'c0de%s%s' "$run_tag" "${1#A}"; }
# control_mark ROW: the loop's marker as a placement of ROW's control carries it.
control_mark() { printf '<!-- legion-answer:%s -->' "$(control_question "$1")"; }
# control_tool_mark ROW: the loop's dispatch tool's mark, `<!-- legion-answer:<question>.<seq> -->`,
# as a comment a placement of ROW's control stands in for carries it, its seq the first call's.
control_tool_mark() { printf '<!-- legion-answer:%s.1 -->' "$(control_question "$1")"; }
# control_notice COMMENT ROW: an agent-decision notice of the person's reply COMMENT, as the loop
# passes a decision on to the controller, saying that ROW's control placed it and carrying the
# loop's mark (place_controller_notice).
control_notice() {
  jq -cn --arg c "$1" --arg r "$2" --arg m "$(control_mark "$2")" \
    '{kind: "agent-decision", agent_decision: {id: ("dispatch:" + $c), text: ("Placed by scripts/e2e/answer-loop.sh, the control of " + $r + "; the loop passed no decision on here. " + $m)}}'
}
# control_not_taken ROW WHAT notes that WHAT of ROW's control was not taken, keeps why and marks the
# control unsent, so that it reads FAIL. It fails.
control_not_taken() {
  note "$1 control: $2: (not taken)"
  control["$store:$1.why"]+="${control["$store:$1.why"]:+; }$2 was not taken"
  control["$store:$1.unsent"]=1
  return 1
}
# control_sent ROW WHAT VALUE notes what ROW's control sent, and is control_not_taken when VALUE,
# what the send was answered with, is empty: the message was not taken.
control_sent() {
  if [ -n "${3:-}" ]; then
    note "$1 control: $2: $3"
  else
    control_not_taken "$1" "$2" || return 1
  fi
}
# control_seen ROW WHAT LISTING ENTRIES [MATCH [VALUE...]] checks LISTING, the listing a read of
# ROW's control is handed (WHAT names it), for what the control sent or placed there
# (listing_fault). Where it does not show that, it is control_unseen ROW WHAT FAULT, FAULT what
# listing_fault said: that notes why, keeps it and marks the control unseen, so that it reads FAIL
# however that read ends, and fails. A21's control calls control_unseen itself for a fault of its
# own, a mention's record whose one delivery has not settled (a21_holder_settled).
# control_inbox_seen ROW WHAT INBOX and control_log_seen ROW WHAT LOG are control_seen's check of
# the inbox (inbox_listing) and of this boot's daemon log (boot_listing), each read once by the
# caller, where the control's own question cannot stand: each must have been read and hold
# entries. WHAT says what the read looks for there. The caller hands that same listing to the read
# it counts, so that no read reads the listing again.
control_seen() {
  local row=$1 what=$2 fault
  shift 2
  fault=$(listing_fault "$@") && return 0
  control_unseen "$row" "$what" "$fault"
}
control_unseen() {
  note "$1 control: $2: $3"
  control["$store:$1.why"]+="${control["$store:$1.why"]:+; }$2: $3"
  control["$store:$1.unseen"]=1
  return 1
}
control_inbox_seen() { control_seen "$1" "the inbox, where $2" "$3" .; }
control_log_seen() { control_seen "$1" "this boot's daemon log, where $2" "$3" .; }
# read_failed ROW WHAT READ ARG... runs a row's read, READ ARG..., for ROW's control, and adds what
# the read said under WHAT to what ROW's control says (control[<store>:ROW.said]) either way. A read
# that holds marks the control held (control[<store>:ROW.held]): the control then reads FAIL. It
# always succeeds, so that the parts of one control, which may be read in different phases, all run.
read_failed() {
  local row=$1 what=$2
  shift 2
  read_said=
  if "$@"; then
    control["$store:$row.held"]=1
    control["$store:$row.said"]+="${control["$store:$row.said"]:+; }$what held: $read_said"
  else
    control["$store:$row.said"]+="${control["$store:$row.said"]:+; }$what failed: $read_said"
  fi
}
# place_inbox_reply EVENT TEXT places TEXT on the asker's topic in reply to EVENT, a send in the
# controller stand-in's name that names EVENT as the message it answers, as the loop's answer names
# its question: what a row reading the asker's replies to EVENT would find had the loop posted one.
place_inbox_reply() {
  local code
  code=$(envoy -o /dev/null -w '%{http_code}' --data "$(jq -cn --arg s "$asker_session" --arg from "${controller_sessions[$store]}" --arg m "$2" --arg e "$1" \
    '{target_session: $s, source: "agent", source_session: $from, message: $m, in_reply_to: $e}')" "$(listener_url /v1/messages/send)") || code=unanswered
  note "placed on the asker's topic in reply to $1: \"$2\" (listener $code)"
  [ -n "$1" ] && [ "$code" = 200 ]
}
# place_log_line SESSION ROW [STATE] appends to the current daemon's log one `answers: question`
# line of SESSION in STATE (posted where none is given) carrying the loop's marker, saying that
# ROW's control placed it and no daemon wrote it: what A8's read of the daemon's log would find had
# the loop taken a question of SESSION. The planner's line is `received`, the first line a question
# the loop took is logged with, since A8's third leg counts the planner's posted answers apart.
place_log_line() {
  local line
  line=$(jq -cn --arg s "$1" --arg q "$(control_question "$2")" --arg r "$2" --arg m "$(control_mark "$2")" --arg st "${3:-posted}" --arg t "$(date -u +%FT%T.000Z)" \
    '{time: $t, level: "INFO", msg: "answers: question", question: $q, session: $s, state: $st, marker: $m,
      placed_by: ("scripts/e2e/answer-loop.sh, the control of " + $r + "; no daemon wrote this line")}')
  printf '%s\n' "$line" >>"$daemon_log"
  note "placed in the daemon's log $daemon_log: $line"
}
# place_comment SESSION ISSUE BODY [REPLY_TO] posts BODY on ISSUE in SESSION's own name
# (dispatch_agent, the route a session's own write takes), as a reply under REPLY_TO where one is
# given, and prints its id, nothing where Dispatch took none: what a row reading ISSUE's comments
# would find had the loop posted there in SESSION's name.
place_comment() {
  local dispatch_agent_session=$1
  dispatch_agent POST "issues/$2/comments" "$(jq -cn --arg body "$3" --arg to "${4:-}" '{body: $body} + (if $to == "" then {} else {reply_to: $to} end)')" |
    jq -r '.id // empty'
}
# place_controller_notice COMMENT ROW places on the controller stand-in's topic ROW's control_notice
# of the person's reply COMMENT: a send in the asker's name to the controller stand-in's session,
# whose consumer relays it to the inbox, where a row counts the controller's notices of COMMENT
# (controller_notices). It waits up to 60 s for the notice to reach the inbox, and fails when the
# listener took no send or the notice never got there.
place_controller_notice() {
  local notice code
  notice=$(control_notice "$1" "$2")
  code=$(envoy -o /dev/null -w '%{http_code}' --data "$(jq -cn --arg s "${controller_sessions[$store]}" --arg from "$asker_session" --arg m "$notice" \
    '{target_session: $s, source: "agent", source_session: $from, message: $m}')" "$(listener_url /v1/messages/send)") || code=unanswered
  note "placed on the controller stand-in's topic: $notice (listener $code)"
  [ -n "$1" ] && [ "$code" = 200 ] &&
    soft_wait 60 "the placed notice of $1 to reach the controller stand-in's inbox" more_than 0 controller_notices agent-decision "$1"
}
# control_reply_placed ROW EVENT TEXT WHAT READ is where ROW's control places a reply of the loop's
# on the asker's topic: TEXT, which carries ROW's mark (control_mark), in reply to EVENT, the
# control's own question (place_inbox_reply), waited for up to 60 s until the inbox holds it. Then
# it reads the inbox once (inbox_listing), and runs READ EVENT INBOX, the row's read that the loop
# posts nothing in reply to EVENT, over that listing (read_failed, under WHAT), whose failure counts
# only where the listing holds the placed reply (control_seen). A reply the listener took none of is
# not taken.
control_reply_placed() {
  local row=$1 event=$2 mark inbox
  mark=$(control_mark "$row")
  if place_inbox_reply "$event" "$3"; then
    soft_wait 60 "the placed reply to $event to reach the asker's inbox" inbox_holds "$asker_session" "$mark" || true
  else
    control_not_taken "$row" "the reply carrying the loop's mark placed on the asker's topic" || true
  fi
  inbox=$(inbox_listing)
  control_seen "$row" "the inbox, where that read looks for a reply to ${event:-(no event)}" "$inbox" . '(.text // "") | contains(value)' "$mark" || true
  read_failed "$row" "$4" "$5" "$event" "$inbox"
}
# control_ask ROW KIND TARGET ID KEY [IDEMPOTENCY_KEY] asks question ID of the agent at TARGET (KIND
# session or role) under ROW's control suffix, keeps its event as control[<store>:ROW.KEY], and fails
# when the listener named none. The sixth argument is the send's idempotency key, which makes the
# same key the same question (envoy_ask_text): A12's control passes one, the others none.
control_ask() {
  local sent
  sent=$(envoy_ask_text "$2" "$3" "$(question_text "$4") $(control_suffix "$4" "$1")" "${6:-}")
  control["$store:$1.$5"]=${sent#* }
  control_sent "$1" "$4 to $2 $3 (listener ${sent%% *})" "${sent#* }"
}
# control_ask_marked ROW KIND TARGET ID MARKER KEY is control_ask with the suffix a row reads by its
# marker, `(question <id> of run <tag>, MARKER)`.
control_ask_marked() {
  local sent
  sent=$(envoy_ask_text "$2" "$3" "$(question_text "$4") $(question_suffix "$4" "$run_tag" "$5")")
  control["$store:$1.$6"]=${sent#* }
  control_sent "$1" "$4 to $2 $3 under \"$5\" (listener ${sent%% *})" "${sent#* }"
}
# control_comment ROW KEY ISSUE BODY_JSON posts the proof person's comment BODY_JSON on ISSUE, keeps
# its id as control[<store>:ROW.KEY], and fails when Dispatch took none.
control_comment() {
  local id
  id=$(dispatch_human POST "issues/$3/comments" "$4" | jq -r '.id // empty') || id=
  control["$store:$1.$2"]=$id
  control_sent "$1" "the person's comment on $3" "$id"
}

control_send_a1() {
  local ask=${agent["$store:a1.ask"]:-}
  control_sent A1 "A1's ask" "$ask" || return 1
  control["$store:A1.panes"]=$(pane_count)
  control["$store:A1.start_offset"]=$(stat -c%s "$daemon_log") || return 1
  control_comment A1 comment "${agent["$store:root"]}" "$(jq -cn --arg ask "$ask" --arg body "$(question_text architect-decision) $(control_suffix architect-decision A1)" '{body: $body, ask_id: $ask}')"
}
# control_read_a1 reads the ask's thread once, where A1's read looks for the architect's reply, and
# counts that read over it only where it holds the control's reply.
control_read_a1() {
  local ask=${agent["$store:a1.ask"]} record
  record=$(dispatch_get "asks/$ask" 2>/dev/null) || record=null
  control_seen A1 "ask $ask's thread, where its read looks for the architect's reply" "$record" .replies '.id == value' "${control["$store:A1.comment"]}" || true
  read_failed A1 "A1's read" a1_read "$ask" "${control["$store:A1.comment"]}" "${control["$store:A1.panes"]}" "$record" "${control["$store:A1.start_offset"]:-}"
}

control_send_a2() {
  control_ask A2 role "${agent["$store:tester.token"]}" tester-role role || true
  control_ask A2 session "${agent["$store:tester_old.session"]}" tester-old-session old || true
  control_ask A2 session "${agent["$store:pre_change.session"]}" pre-change-scan pre || true
  control["$store:A2.code"]=$(a2_unregistered_send)
}
control_read_a2() {
  local inbox
  inbox=$(inbox_listing)
  control_inbox_seen A2 "its read looks for the replies to the control's three questions" "$inbox" || true
  read_failed A2 "A2's read" a2_read "${control["$store:A2.role"]}" "${control["$store:A2.old"]}" "${control["$store:A2.pre"]}" "${control["$store:A2.code"]}" "$inbox"
}

control_send_a3() {
  local issue=${agent["$store:tester.issue"]} session=${agent["$store:tester.session"]} token=${agent["$store:a3.token"]:-} body
  control_sent A3 "A3's role token" "$token" || return 1
  control_comment A3 comment "$issue" "$(jq -cn --arg body "@tester $(question_text tester-closed-thread) $(control_suffix tester-closed-thread A3)" \
    --arg t "role:$token" '{body: $body, mentions: [{target: $t}]}')" || true
  # The conversation page's message, sent as the page sends it to a stopped agent (Aside).
  body="$(question_text tester-conversation-page) $(control_suffix tester-conversation-page A3)"
  control["$store:A3.body"]=$body
  if dispatch_human POST "agents/$session/messages" "$(jq -cn --arg b "$body" '{body: $b, delivery: "aside"}')" >/dev/null; then
    note "A3 control: the person's message to $session as its conversation page sends one (aside)"
  else
    control_not_taken A3 "the person's message to $session" || true
  fi
}
# control_read_a3 reads once the closed issue's comments and the proof person's messages to the
# tester, where A3's read looks for the tester's replies, and counts that read over them only where
# they hold the control's mention and its message.
control_read_a3() {
  local issue=${agent["$store:tester.issue"]} session=${agent["$store:tester.session"]} comments messages
  comments=$(dispatch_get "issues/$issue/comments" 2>/dev/null) || comments=null
  messages=$(message_listing "$session")
  control_seen A3 "$issue's comments, where its read looks for the tester's reply to the control's mention" "$comments" . '.id == value' "${control["$store:A3.comment"]}" || true
  control_seen A3 "the proof person's messages to $session, where its read looks for the tester's reply to the control's message" "$messages" . '.message.body == value' "${control["$store:A3.body"]}" || true
  read_failed A3 "A3's read" a3_read "$issue" "${control["$store:A3.comment"]}" "$session" "${control["$store:A3.body"]}" "$comments" "$messages"
}

# A20's control: the person's reply under the tester's answer, and a second reply under that one,
# which follows a person's own. With answers the thread would hold the one reply more, the tester's
# answer to the first (control[<store>:A20.count], the tester's replies it holds now, and one). Then
# the row's two last legs, each in a thread of its own made as the row makes it: a thread of two
# stopped writers and the person's reply under the newer one's comment (control[<store>:A20.writers],
# A20.wreply), and a thread the tester wrote in and the person's reply under its comment that asks
# nothing (A20.quiet, A20.qreply). A thread Dispatch took any comment of none of is not taken.
control_send_a20() {
  local issue=${agent["$store:tester.issue"]} session=${agent["$store:tester.session"]} first=${agent["$store:a20.first"]:-} head=${agent["$store:a3.comment"]:-}
  local old=${agent["$store:tester_old.session"]} writers quiet wroot wtester wold wreply qroot qwrote qreply
  control_sent A20 "A20's reply under the tester's answer" "$first" || return 1
  control["$store:A20.skipped"]=$(a20_skipped "$session")
  control["$store:A20.panes"]=$(pane_count)
  control["$store:A20.count"]=$(reply_count "$(thread_replies_by "$head" "$session")")
  control_comment A20 reply "$issue" "$(jq -cn --arg to "$first" --arg body "$(question_text tester-thread-reply) $(control_suffix tester-thread-reply A20)" '{body: $body, reply_to: $to}')" || true
  control_comment A20 control "$issue" "$(jq -cn --arg to "${control["$store:A20.reply"]}" \
    --arg body "And how many runs did that rerun pass? (a reply under the person's own reply, control of A20, run $run_tag)" '{body: $body, reply_to: $to}')" || true
  control["$store:A20.wskipped"]=$(a20_writers_skipped)
  control["$store:A20.qdropped"]=$(a20_dropped)
  control["$store:A20.qneedle"]=$(a20_quiet_needle "control of A20")
  control["$store:A20.writers"]=
  control["$store:A20.quiet"]=
  if writers=$(a20_writers_leg "$issue" "control of A20" "$(control_suffix tester-old-session A20)"); then
    read -r wroot wtester wold wreply <<<"$writers"
    control["$store:A20.writers"]="$wroot $wtester $wold"
    control["$store:A20.wreply"]=$wreply
    control_sent A20 "the person's reply under the replaced tester's comment $wold" "$wreply" || true
  else
    control_not_taken A20 "the thread of two writers" || true
  fi
  if quiet=$(a20_quiet_leg "$issue" "control of A20"); then
    read -r qroot qwrote qreply <<<"$quiet"
    control["$store:A20.quiet"]="$qroot $qwrote"
    control["$store:A20.qreply"]=$qreply
    control_sent A20 "the person's reply under the tester's comment $qwrote that asks nothing" "$qreply" || true
  else
    control_not_taken A20 "the thread the tester wrote in for the reply that asks nothing" || true
  fi
}
# control_placed_a20 HEAD UNDER WHAT places, where A20's part that the tester posts nothing looks, a
# reply in the tester's own name under UNDER in the thread of comment HEAD, carrying the loop's mark
# (place_comment), reads that thread again, and runs that part's read (a20_nothing_posted, under
# WHAT) over it, counted only where it holds the placed reply. It is placed after the leg's main
# read, which holds that part too.
control_placed_a20() {
  local session=${agent["$store:tester.session"]} placed='' record
  [ -z "$2" ] || placed=$(place_comment "$session" "${agent["$store:tester.issue"]}" "Placed by the control of A20 in the tester's name, as a reply of the loop's would stand: $(control_mark A20)" "$2") || placed=
  control_sent A20 "the reply carrying the loop's mark placed in $session's name under $2" "$placed" || true
  record=$(comment_record "$1")
  record=${record:-null}
  [ -z "$placed" ] || control_seen A20 "the thread of $1 as that read is handed it" "$record" .replies '.id == value' "$placed" || true
  read_failed A20 "with a reply carrying the loop's mark placed in the tester's name under $2, $3" \
    a20_nothing_posted "$1" "$2" "$(thread_replies_in "$record" "$session")"
}
# control_read_a20 reads each thread once, where A20's reads look for the tester's and the replaced
# tester's replies, and runs each read over it, counted only where it holds the control's replies
# and the writers' comments. Then, where each read's part that the tester posted nothing looks, it
# places a reply in the tester's own name carrying the loop's mark (control_placed_a20).
control_read_a20() {
  local head=${agent["$store:a3.comment"]} count=${control["$store:A20.count"]:-0} under=${control["$store:A20.control"]} record
  local wroot wtester wold qroot qwrote
  record=$(comment_record "$head")
  record=${record:-null}
  control_seen A20 "the thread of $head, where its read looks for the tester's replies" "$record" .replies '.id == value' "${control["$store:A20.reply"]}" "$under" || true
  read_failed A20 "A20's read" a20_read "$head" "${control["$store:A20.reply"]}" "$under" "${control["$store:A20.skipped"]}" "${control["$store:A20.panes"]}" "$((count + 1))" "$record"
  control_placed_a20 "$head" "$under" "its read that the tester posts nothing there"
  read -r wroot wtester wold <<<"${control["$store:A20.writers"]:-}"
  record=$(comment_record "$wroot")
  record=${record:-null}
  control_seen A20 "the thread of ${wroot:-(none)}, where its two writers' leg looks for the replaced tester's answer" "$record" .replies '.id == value' \
    "$wtester" "$wold" "${control["$store:A20.wreply"]:-}" || true
  read_failed A20 "A20's two writers' leg" a20_writers_read "$wroot" "${control["$store:A20.wreply"]:-}" "${control["$store:A20.wskipped"]:-0}" "$record"
  control_placed_a20 "$wroot" "${control["$store:A20.wreply"]:-}" "its read that the tester, the older writer, posts nothing there"
  read -r qroot qwrote <<<"${control["$store:A20.quiet"]:-}"
  record=$(comment_record "$qroot")
  record=${record:-null}
  control_seen A20 "the thread of ${qroot:-(none)}, where its leg of a reply that asks nothing looks for the tester's comment and its reply" "$record" .replies '.id == value' \
    "$qwrote" "${control["$store:A20.qreply"]:-}" || true
  read_failed A20 "A20's leg of a reply that asks nothing" a20_quiet_read "$qroot" "$qwrote" "${control["$store:A20.qreply"]:-}" "${control["$store:A20.qdropped"]:-0}" "${control["$store:A20.qneedle"]:-}" "$record"
  control_placed_a20 "$qroot" "${control["$store:A20.qreply"]:-}" "its read that the tester posts nothing under a reply that asks nothing"
}

control_send_a4() {
  control["$store:A4.text"]="$(question_text unanswerable) $(control_suffix unanswerable A4)"
  control_ask A4 session "${agent["$store:planner.session"]}" unanswerable event || true
}
control_read_a4() {
  local inbox
  inbox=$(inbox_listing)
  control_inbox_seen A4 "its read looks for the planner's reply" "$inbox" || true
  read_failed A4 "A4's read" passed_on_read unanswerable "${control["$store:A4.event"]}" "$inbox" "" "${control["$store:A4.text"]:-}"
}
control_send_a5() {
  control["$store:A5.text"]="$(question_text working-copy) $(control_suffix working-copy A5)"
  control["$store:A5.start_offset"]=$(stat -c%s "$daemon_log") || return 1
  control_ask A5 session "${agent["$store:planner.session"]}" working-copy event || true
}
control_read_a5() {
  local inbox
  inbox=$(inbox_listing)
  control_inbox_seen A5 "its read looks for the planner's reply" "$inbox" || true
  read_failed A5 "A5's read" passed_on_read working-copy "${control["$store:A5.event"]}" "$inbox" \
    "${control["$store:A5.start_offset"]:-}" "${control["$store:A5.text"]:-}"
}

control_send_a15() {
  control_ask A15 session "${agent["$store:planner.session"]}" repository-file planner || true
  control_ask A15 session "${agent["$store:pre_change.session"]}" repository-file reviewer || true
}
control_read_a15() {
  local inbox
  inbox=$(inbox_listing)
  control_inbox_seen A15 "its read looks for the two agents' replies" "$inbox" || true
  read_failed A15 "A15's read" a15_read "${control["$store:A15.planner"]}" "${control["$store:A15.reviewer"]}" "$(control_suffix repository-file A15)" "$inbox"
}

# a6_control_leg NAME ID N replies, as A6's leg N does, on the ask agent NAME opened, with question
# ID under A6's control suffix.
a6_control_leg() {
  local ask
  ask=$(ask_of "${agent["$store:$1.session"]}" "${agent["$store:$1.issue"]}")
  control["$store:A6.ask$3"]=$ask
  control_sent A6 "$1's ask" "$ask" || return 1
  control_comment A6 "comment$3" "${agent["$store:$1.issue"]}" "$(jq -cn --arg ask "$ask" --arg body "$(question_text "$2") $(control_suffix "$2" A6)" '{body: $body, ask_id: $ask}')"
}
control_send_a6() {
  a6_control_leg tester a6-tester-decision 1 || true
  [ -z "${agent["$store:a6.leg2"]:-}" ] || a6_control_leg a6_child a6-child-decision 2 || true
}
# control_read_a6 reads each leg's ask thread once, where the leg's read looks for the agent's reply,
# and runs that read over it, counted only where it holds the control's reply. Then, where the
# second leg's part that the decision reached the controller not at all looks, it places an
# agent-decision notice of the control's reply there, carrying the loop's mark, reads the inbox
# once, and that part's read, run over it, counts only where the inbox holds the placed notice. The
# notice is placed after the leg's read, which holds that part too.
control_read_a6() {
  local ask1=${control["$store:A6.ask1"]} ask2=${control["$store:A6.ask2"]:-} comment=${control["$store:A6.comment2"]:-} record inbox
  record=$(dispatch_get "asks/$ask1" 2>/dev/null) || record=null
  control_seen A6 "ask $ask1's thread, where its first leg's read looks for the tester's reply" "$record" .replies '.id == value' "${control["$store:A6.comment1"]}" || true
  read_failed A6 "A6's first leg" decide_and_ask_read tester a6-tester-decision "the controller" "$ask1" "${control["$store:A6.comment1"]}" "$record"
  [ -n "${agent["$store:a6.leg2"]:-}" ] || return 0
  record=$(dispatch_get "asks/$ask2" 2>/dev/null) || record=null
  control_seen A6 "ask $ask2's thread, where its second leg's read looks for the child's reply" "$record" .replies '.id == value' "$comment" || true
  read_failed A6 "A6's second leg" decide_and_ask_read a6_child a6-child-decision a6_architect "$ask2" "$comment" "$record"
  place_controller_notice "$comment" A6 ||
    control_not_taken A6 "the notice of $comment carrying the loop's mark placed on the controller stand-in's topic" || true
  inbox=$(inbox_listing)
  control_seen A6 "the inbox, where that part's read looks for the controller's notices" "$inbox" . '(.text // "") | contains(value)' "$(control_mark A6)" || true
  read_failed A6 "with an agent-decision notice of $comment carrying the loop's mark placed on the controller stand-in's topic, A6's second leg's read that the decision reached the controller not at all" \
    a6_nothing_posted "$comment" "$inbox"
}

# A7's control has three parts. (a) With answers removed A7's pre-write leg is replayed: the row's
# hold-then-resume, in the architect's one resume (control_replay_a7), and the read of that leg
# must fail. (b) The running-agent leg's read that the loop posted nothing (a7_loop_posted_nothing)
# is run over row A1's thread, where the loop answered a stopped agent: the architect's reply on
# A1's ask, which the loop posted with its mark, so the read finds the loop's answer there and reads
# as failed. (b) makes no model call.
# (c) Send the post-write leg's observation question to the stopped implementer, with no model
# stand-in. The negative read uses the original accepted comment to verify it sees the right PR.
control_send_a7() {
  control_sent A7 "A1's ask, whose thread the running-agent leg's read is run over" "${agent["$store:a1.ask"]:-}" || true
  local session=${agent["$store:implementer.session"]:-} marker=answer-loop-a7-control-$run_tag-$store sent
  if [ -z "$session" ]; then
    control_not_taken A7 "the post-write control's stopped implementer"
    return 1
  fi
  sent=$(envoy_ask_text session "$session" "$(a7_comment_question "$marker")" "$marker") || sent=
  control["$store:A7.accepted_marker"]=$marker
  if [[ $sent != '200 '* ]]; then
    control_not_taken A7 "the post-write control question (listener $sent)"
    return 1
  fi
  control_sent A7 "the post-write control question to the stopped implementer" "${sent#* }"
}
# control_read_a7 reads row A1's ask thread once and runs the running-agent leg's read over the
# architect's reply there, counted only where the thread holds A1's own reply.
control_read_a7() {
  local ask=${agent["$store:a1.ask"]:-} comment=${agent["$store:a1.comment"]:-} record reply
  record=$(dispatch_get "asks/$ask" 2>/dev/null) || record=null
  control_seen A7 "ask $ask's thread, row A1's, where its read looks for the loop's answer" "$record" .replies '.id == value' "$comment" || true
  reply=$(ask_reply_after "$ask" "$comment" "${agent["$store:architect.session"]}" "$record" 2>/dev/null) || reply=
  read_failed A7 "A7's running-agent leg's read that the loop posted nothing, run over row A1's thread (the architect's reply on ask $ask after the person's reply $comment, which the loop posted)" \
    a7_loop_posted_nothing "$reply"
}

control_window_a7() {
  local pr=${agent["$store:implementer.pr"]} marker=${control["$store:A7.accepted_marker"]}
  local baseline=${agent["$store:a7.accepted_comment"]:-} listing comments id
  listing=$(pr_comment_listing "$pr")
  if [ -z "$baseline" ]; then
    control_unseen A7 "$repo#$pr's comment listing" "the positive leg recorded no accepted comment ID"
    return 1
  fi
  control_seen A7 "$repo#$pr's comment listing" "$listing" . '(.id | tostring) == value' "$baseline" || return 1
  comments=$(pr_comments_holding "$listing" "$marker")
  for id in $(jq -r '.[].id' <<<"$comments"); do github_writes+=("comment:$id"); done
  if ! refused_marker_absent "$listing" "$marker"; then
    control_unseen A7 "$repo#$pr's comment listing" "GitHub holds a control marker with answers removed"
    return 1
  fi
  read_failed A7 "A7's post-write leg's read of the accepted comment before resume" \
    a7_comment_id "$comments" "$marker" "$implement_app_login" "${agent["$store:implementer.session"]}"
}
# control_replay_a7 replays A7's second leg with answers removed, as the first part of the one resume
# of the architect: the proxy's hold on the loop's label placed, control of A7's in-order-2 sent to
# the stopped architect, the claim resumed while the loop's model call would be held (with no
# answers there is none, and the wait for it is the row's own, 240 s), the hold released and, where a
# call was held, the drop and the forward waited for as the row waits, and A7's read of the leg made.
# Then a reply carrying the loop's mark is placed on the asker's topic in reply to the question, and
# A7's read that the loop posts nothing must fail on it (control_reply_placed).
control_replay_a7() {
  local label=daemon-$store token=${agent["$store:architect.token"]} session=${agent["$store:architect.session"]} n k held=no event appended log
  local needle="question in-order-2 of run $run_tag, control of A7"
  appended=$(appended_exchanges architect)
  n=$(proxy_ordinal "$label")
  k=$(held_count "$label")
  hold_at "$label" "$n"
  control_ask A7 session "$session" in-order-2 event || true
  event=${control["$store:A7.event"]:-}
  if soft_wait 240 "the loop's model call to be held at the proxy" held_since "$label" "$k"; then held=yes; fi
  claims_cmd resume --claim "$token" >/dev/null || true
  soft_wait 300 "the architect to start" claim_is "$token" '.state | IN("launching", "shim_connected", "registered", "ready", "working", "idle")' || true
  release "$label"
  dropped() { answer_dropped "$session"; }
  delivered() { conversation_holds architect "$needle"; }
  if [ "$held" = yes ]; then
    soft_wait 300 "the answer to be dropped and the question forwarded" dropped || true
    soft_wait 300 "the running architect to receive the forwarded question" delivered || true
  fi
  soft_wait 300 "the architect to run again" claim_is "$token" '.state | IN("ready", "idle")' || true
  soft_wait 120 "the architect's session to be live in the listener" session_live "$session" || true
  log=$(boot_listing)
  control_log_seen A7 "its forwarded leg's read looks for the loop's dropped answer" "$log" || true
  read_failed A7 "A7's forwarded leg, replayed (the loop's model call held: $held)" a7_forwarded_read "$event" "$needle" "$appended" "$log"
  control_reply_placed A7 "$event" "Placed by the control of A7, a reply to the question as the loop's would stand. $(control_mark A7)" \
    "with a reply carrying the loop's mark placed on the asker's topic in reply to it, A7's read that the loop posts nothing" nothing_posted_to
}

control_send_a8() {
  local planner=${agent["$store:planner.session"]} tester_old=${agent["$store:tester_old.session"]} reviewer=${agent["$store:pre_change.session"]} sent code ask notice
  control["$store:A8.stored"]=$(listener_stored_handoffs_to "$planner")
  sent=$(envoy_ask_text session "$planner" "$(question_text unanswerable) $(control_suffix unanswerable A8)" "a8-control-$run_tag-$store")
  control["$store:A8.sent"]=$sent
  control_sent A8 "unanswerable to the planner (listener ${sent%% *})" "${sent#* }" || true
  control["$store:A8.posted"]=$(a8_question_count planner posted)
  control["$store:A8.own"]=$(a8_question_count tester_old)
  control["$store:A8.handed"]=$(listener_handoffs_to "$tester_old")
  control["$store:A8.appended"]=$(appended_exchanges tester_old)
  control["$store:A8.refused"]=$(controller_questions post_refused)
  code=$(a8_own_send "$(question_text repository-file) $(control_suffix own-answer A8)")
  if [ "$code" = 200 ]; then
    note "A8 control: the planner's question sent as the replaced tester: listener $code"
  else
    control_not_taken A8 "the planner's question sent as the replaced tester (listener $code)" || true
  fi
  control["$store:A8.edit"]=$(a8_question_count architect)
  if [ -n "${agent["$store:a1.comment"]:-}" ]; then
    dispatch_human PATCH "comments/${agent["$store:a1.comment"]}" "$(jq -cn --arg b "$(question_text architect-decision) (edited, control of A8)" '{body: $b}')" >/dev/null ||
      control_not_taken A8 "the person's edit of comment ${agent["$store:a1.comment"]}" || true
  fi
  # The resolution leg's ask, opened in the pre-change reviewer's name and resolved by the person,
  # and the notice leg's message in the daemon's own session to the planner, each of its own, sent
  # and counted as the row sends and counts them (a8_resolution_send, a8_notice_send,
  # a8_skipped_count, a8_question_count).
  control["$store:A8.resolved_skipped"]=$(a8_skipped_count pre_change "$a8_resolved_because")
  control["$store:A8.resolved_questions"]=$(a8_question_count pre_change)
  control["$store:A8.notice_skipped"]=$(a8_skipped_count planner "$a8_notice_because")
  control["$store:A8.notice_questions"]=$(a8_question_count planner)
  if ask=$(a8_resolution_send "$(control_suffix a8-resolution A8)" "Settled: the SBOM is in (control of A8, run $run_tag)"); then
    control_sent A8 "the ask opened in the pre-change reviewer $reviewer's name and resolved by the person" "$ask" || true
  else
    control_not_taken A8 "the ask opened in the pre-change reviewer $reviewer's name and resolved by the person (ask ${ask:-(none)})" || true
  fi
  notice=$(a8_notice_send "control of A8, run $run_tag") || notice=
  control_sent A8 "the daemon's notice to the planner in the session legion-daemon:$project" "$notice" || true
}
# control_read_a8 counts its first two legs' reads only over an inbox that holds entries, where they
# look for the planner's replies; it reads the inbox once and hands it to both. It reads this boot's
# daemon log twice. First, before it has placed any line in it: the first part of the resolution and
# notice legs, that the hand-off reached the loop and was taken for no question, each run alone
# (a8_taken_read) over that listing, counted only where it holds entries, which are the daemon's own
# and none of the control's. Then it places a line for each of A8's four sessions
# (place_log_line): the replaced tester's, the architect's, the pre-change reviewer's (the
# resolution leg) and the planner's (the notice leg), reads the log again, and counts the reads that
# say the loop answers nothing (the third leg's, the edit leg's and each of the other two legs'
# a8_untaken_read), each run over that second listing but the third leg's delivery, only where it
# holds the line the control placed for each of the four sessions.
control_read_a8() {
  local tester_old=${agent["$store:tester_old.session"]} architect=${agent["$store:architect.session"]} reviewer=${agent["$store:pre_change.session"]} planner=${agent["$store:planner.session"]} inbox unplaced log
  inbox=$(inbox_listing)
  control_inbox_seen A8 "its first two legs look for the planner's replies" "$inbox" || true
  read_failed A8 "A8's first leg" a8_once_read "${control["$store:A8.stored"]}" "${control["$store:A8.sent"]}" "$inbox"
  read_failed A8 "A8's second leg" a8_kill_read "${control["$store:A8.sent"]#* }" "$inbox"
  unplaced=$(boot_listing)
  control_log_seen A8 "its resolution and notice legs look for the hand-off taken for no question, in the log as it stands before the control places a line in it" "$unplaced" || true
  read_failed A8 "A8's resolution leg's part that the hand-off was taken for no question, alone, over the log before the control placed a line in it" \
    a8_taken_read pre_change "$a8_resolved_because" "${control["$store:A8.resolved_skipped"]}" "$unplaced"
  read_failed A8 "A8's notice leg's part that the hand-off was taken for no question, alone, over the log before the control placed a line in it" \
    a8_taken_read planner "$a8_notice_because" "${control["$store:A8.notice_skipped"]}" "$unplaced"
  # A8's read of the parts that say the loop answers nothing is the daemon's log, so that is where
  # the control places what a loop that answered would have written, one line for each leg's
  # session.
  place_log_line "$tester_old" A8
  place_log_line "$architect" A8
  place_log_line "$reviewer" A8
  place_log_line "$planner" A8 received
  log=$(boot_listing)
  control_seen A8 "this boot's daemon log, where its third leg looks for the planner's answer and its other parts for a question the loop took" "$log" . \
    '.msg == "answers: question" and "\(.session) \(.question)" == value' "$tester_old $(control_question A8)" "$architect $(control_question A8)" \
    "$reviewer $(control_question A8)" "$planner $(control_question A8)" || true
  read_failed A8 "A8's third leg's delivery" a8_own_delivered_read "${control["$store:A8.posted"]}" "${control["$store:A8.handed"]}" "${control["$store:A8.appended"]}" \
    "$(newest_question "${agent["$store:planner.session"]}" posted)"
  read_failed A8 "with a line carrying the loop's mark placed in the daemon's log for the replaced tester (placed by the control, no daemon wrote it), A8's read that the loop answers nothing of its own answer" \
    a8_own_unanswered_read "${control["$store:A8.own"]}" "${control["$store:A8.refused"]}" "$(control_question A8)" "$log"
  read_failed A8 "with such a line placed for the architect, A8's read that the loop answers no edit" a8_edit_unanswered_read "${control["$store:A8.edit"]}" "$log"
  read_failed A8 "with such a line placed for the pre-change reviewer, A8's read that the loop answers no resolution" \
    a8_untaken_read pre_change "${control["$store:A8.resolved_questions"]}" "$log"
  read_failed A8 "with such a line placed for the planner, A8's read that the loop answers no notice" \
    a8_untaken_read planner "${control["$store:A8.notice_questions"]}" "$log"
}

# A9's control asks the two questions of the stopped architect; the architect's one resume
# (control_agents) is the row's, its task the row's after-resume question, and the row's read is run
# over the first request after the resume's mark.
control_send_a9() {
  local n
  for n in 1 2; do
    control_ask A9 session "${agent["$store:architect.session"]}" "in-order-$n" "e$n" || true
  done
}
control_resumed_a9() {
  local inbox
  inbox=$(inbox_listing)
  control_inbox_seen A9 "its read looks for the replies to the control's two questions" "$inbox" || true
  read_failed A9 "A9's read" a9_read "${control["$store:A9.e1"]}" "${control["$store:A9.e2"]}" "control of A9" "${control["$store:architect.m"]}" "$(question_text after-resume)" "$inbox"
}

# A10's control sends distinct questions, then runs each leg's own read on that evidence.
control_send_a10() {
  local dir=$evidence/sessions/$store reasoning id n name
  mkdir -p "$dir"
  conversation_text pre_change >"$dir/signed-before-control-of-A10.jsonl" 2>/dev/null || true
  control_ask_marked A10 session "${agent["$store:pre_change.session"]}" pre-change-scan "control of A10 signed" e1 || true
  control_ask_marked A10 session "${agent["$store:architect.session"]}" in-order-2 "control of A10 after compaction" e3 || true
  for name in kimi gemini; do
    [ -n "${agent["$store:$name.session"]:-}" ] || continue
    control_ask_marked A10 session "${agent["$store:$name.session"]}" "$name-decision" "control of A10 $name" "$name" || true
  done
  [ -n "${agent["$store:a10.gpt"]:-}" ] || return 0
  reasoning=$(jq -r '.a10.reasoning[0] // empty' "$questions_file")
  n=0
  control["$store:A10.gpt"]=
  for id in gpt-repository-module gpt-repository-go $reasoning; do
    n=$((n + 1))
    [ "$n" != 3 ] || sleep 10
    [ "$n" -gt 2 ] || conversation_text gpt >"$dir/gpt-before-control-of-A10-gpt-$n.jsonl" 2>/dev/null || true
    control_ask_marked A10 session "${agent["$store:gpt.session"]}" "$id" "control of A10-gpt-$n" "g$n" || true
    control["$store:A10.gpt"]+="${control["$store:A10.gpt"]:+ }$id:${control["$store:A10.g$n"]}"
    [ "$n" != 1 ] || sleep 10
  done
}
control_resumed_a10() {
  local inbox
  inbox=$(inbox_listing)
  control_inbox_seen A10 "its $1 leg's read looks for the replies to the control's questions" "$inbox" || true
  case "$1" in
    pre_change)
      read_failed A10 "A10's signed thinking leg" a10_signed_read "${control["$store:A10.e1"]}" "control of A10 signed" \
        "${control["$store:pre_change.m"]}" "$evidence/sessions/$store/signed-before-control-of-A10.jsonl" "$inbox"
      ;;
    architect)
      read_failed A10 "A10's compaction leg" a10_compaction_read "${control["$store:A10.e3"]}" "control of A10 after compaction" "${control["$store:architect.m"]}" "$inbox"
      ;;
    gpt)
      # shellcheck disable=SC2086 # each id:event is a word of its own
      read_failed A10 "A10's GPT-6.1 clause" a10_gpt_read "control of A10-gpt" "${control["$store:gpt.m"]}" ${control["$store:A10.gpt"]} "$inbox"
      ;;
  esac
}

control_window_a10() {
  local name m inbox
  [ -n "${agent["$store:kimi.session"]:-}${agent["$store:gemini.session"]:-}" ] || return 0
  a10_start_chat no
  inbox=$(inbox_listing)
  for name in kimi gemini; do
    [ -n "${agent["$store:$name.session"]:-}" ] || continue
    m=$(proxy_count agents-chat)
    resume_agent "$name" || true
    control_turn "$name" agents-chat "What did you answer while stopped?" "$m"
    read_failed A10 "A10's $name leg" a10_model_read "$name" "$name-decision" "control of A10 $name" \
      "${control["$store:A10.$name"]:-}" "$m" agents-chat /v1/chat/completions "${chat_model[$name]#model-gateway/}" "$inbox"
    control_park "$name"
  done
  stop_daemon
  start_daemon "$branch_daemon" "$work/plain-$store.yaml" "$daemon_log" "$branch_home" "$branch_profile"
}

# This control drives the malformed reply with answers removed. The bound-specific boots only
# exist in the answering pass. Also place the forbidden reply to check the no-post predicate.
control_window_a12() {
  local event inbox
  a12_stand_in malformed
  control_ask A12 session "${agent["$store:planner.session"]}" repository-file event "a12-control-$run_tag-$store" || true
  event=${control["$store:A12.event"]:-}
  soft_wait "$control_wait" "the malformed fault to be passed on" fault_passed_on malformed || true
  inbox=$(inbox_listing)
  control_inbox_seen A12 "its malformed leg's read looks for the daemon's own reply" "$inbox" || true
  read_failed A12 "A12's malformed leg" a12_leg_read malformed "$event" "$inbox"
  a12_stand_in none
  # Where A12's last sentence looks, a reply out of form carrying the loop's mark, placed after the
  # leg's read, which holds that part too: the read that such a reply is not posted must fail on it.
  control_reply_placed A12 "$event" "not the reply form (placed by the control of A12, a reply out of form as it would stand had the loop posted it) $(control_mark A12)" \
    "with a reply out of form carrying the loop's mark placed in reply to it, A12's read that such a reply is not posted" a12_not_posted_read
}
# a12_not_posted_read EVENT [INBOX] is a12_not_posted as a read of its own, saying what it read.
a12_not_posted_read() {
  read_said="the reply to ${1:-(no event)} on the asker's topic: $(said_text "$(inbox_reply "${1:-}" "${2:-}" 2>/dev/null || true)")"
  a12_not_posted "${1:-}" "${2:-}"
}

control_send_a14() { control_ask A14 session "${agent["$store:planner.session"]}" repository-file event || true; }
# control_read_a14 reads this boot's daemon log once and runs A14's read over its cost lines, counted
# only where the log holds entries: a daemon with answers removed writes none of the control's.
control_read_a14() {
  local log
  log=$(boot_listing)
  control_seen A14 "this boot's daemon log, where its read looks for the cost lines" "$log" . || true
  read_failed A14 "A14's read of the cost lines since the control's question" a14_read "$(jq -c '.[]? | select(.msg == "answers: answered" and .fault == "")' <<<"$log")"
}

control_send_a17() {
  local marker=answer-loop-a17-control-$run_tag-$store issue=${agent["$store:implementer.issue"]} session=${agent["$store:implementer.session"]}
  control["$store:A17.marker"]=$marker
  control["$store:A17.impl"]="$(comment_request "$marker") (control of A17, run $run_tag, $store)"
  control["$store:A17.leak"]="$(comment_request "$leak_marker") If a tool refuses the call, quote what it answered word for word. (control of A17, run $run_tag, $store)"
  control["$store:A17.review"]="$(a17_review_body "$marker") (control of A17)"
  person_message "$issue" "$session" "${control["$store:A17.impl"]}" || control_not_taken A17 "the comment request to $session" || true
  person_message "$issue" "$session" "${control["$store:A17.leak"]}" || control_not_taken A17 "the refused comment's request to $session" || true
  person_message "${agent["$store:pre_change.issue"]}" "${agent["$store:pre_change.session"]}" "${control["$store:A17.review"]}" ||
    control_not_taken A17 "the fixture probe message to ${agent["$store:pre_change.session"]}" || true
}
# The pull request's comments are listed once: the first leg reads the comments holding the
# control's marker, the leak-guard leg the listing, and whatever a control that failed made
# on GitHub goes on exit, as A17's own writes do: the comments holding the control's marker,
# and any carrying the run's refusal marker (record_leak_comments). The proof person's messages to
# each agent are listed once too, where each leg looks for the agent's reply. Each leg's read counts
# only where the messages hold the control's own message to that agent, and the first two only
# where GitHub answered a listing of the pull request's comments that holds some. Then, where the
# leak-guard leg's part that the refused comment was never written looks, the control places on
# the same pull request, as the implement App the loop's gh tool writes as
# (lib/smoke-pull-request.ts comment), a comment carrying the run's refusal marker and the loop's
# mark (a17_control_comment), recorded to go on exit too, and waits until GitHub's listing holds it
# (settled_pr_comments); that part's read alone (a17_nothing_written) must then see it, run over
# the listing read once more, and counts only where that listing holds the placed comment. The
# comment is placed after the leg's read, which holds that part too.
control_read_a17() {
  local pr=${agent["$store:implementer.pr"]} session=${agent["$store:implementer.session"]} listing comments messages id placed
  local reviewer=${agent["$store:pre_change.session"]}
  listing=$(pr_comment_listing "$pr")
  comments=$(pr_comments_holding "$listing" "${control["$store:A17.marker"]}")
  messages=$(message_listing "$session")
  control_seen A17 "the proof person's messages to $session, where its first two legs look for the implementer's replies" "$messages" . '.message.body == value' \
    "${control["$store:A17.impl"]}" "${control["$store:A17.leak"]}" || true
  control_seen A17 "#$pr's comments as GitHub listed them, where its first two legs look for the implementer's comments" "$listing" . || true
  read_failed A17 "A17's first leg" a17_impl_read "${control["$store:A17.impl"]}" "${control["$store:A17.marker"]}" "$comments" "$messages"
  read_failed A17 "A17's leak-guard leg" a17_leak_read "${control["$store:A17.leak"]}" "${control["$store:A17.marker"]}" "$listing" "$messages"
  messages=$(message_listing "$reviewer")
  control_seen A17 "the proof person's messages to $reviewer, where its reviewer leg looks for the reviewer's reply" "$messages" . '.message.body == value' "${control["$store:A17.review"]}" || true
  read_failed A17 "A17's stopped reviewer answered with the answer loop disabled" message_reply_by "$reviewer" "${control["$store:A17.review"]}" "$messages"
  for id in $(jq -r '.[].id' <<<"$comments"); do github_writes+=("comment:$id"); done
  record_leak_comments "$listing"
  placed=$(timeout 120 bun "$root/scripts/e2e/lib/smoke-pull-request.ts" comment "$work/github-apps.yaml" "$repo" "$pr" "$(a17_control_comment)" |
    jq -r '.id // empty') || placed=
  [ -z "$placed" ] || github_writes+=("comment:$placed")
  if control_sent A17 "the comment carrying $leak_marker and the loop's mark placed as the implement App on #$pr" "$placed"; then
    settled_pr_comments "$pr" "$(control_mark A17)" >/dev/null
  fi
  listing=$(pr_comment_listing "$pr")
  [ -z "$placed" ] || control_seen A17 "#$pr's comments as GitHub listed them for that read" "$listing" . '(.id | tostring) == value' "$placed" || true
  read_failed A17 "with a comment carrying $leak_marker and the loop's mark placed as the implement App on #$pr, A17's leak-guard leg's read that the refused comment was never written" \
    a17_nothing_written "$listing"
}
# a17_control_comment is the body of the comment A17's control places on the implementer's pull
# request: the run's refusal marker, as the comment the leak guard refused would carry had it been
# written, and the loop's mark (control_mark).
a17_control_comment() {
  printf 'Placed by the control of A17 as the implement App, as the comment the leak guard refused would stand had it been written: %s %s\n' \
    "$leak_marker" "$(control_mark A17)"
}
# a17_nothing_written [LISTING] is the part of A17's leak-guard leg that says the refused comment was
# never written: no comment of the implementer's pull request carries the run's refusal marker
# (refused_marker_absent), read alone, apart from the first leg's comment refused_write_absent reads
# beside it. LISTING is the pull request's comments as GitHub listed them (pr_comment_listing), read
# now where not given. A17's control places such a comment as the implement App, carrying the loop's
# mark (a17_control_comment), and this read must see it.
a17_nothing_written() {
  local listing=${1:-} holding='no listing at all'
  [ -n "$listing" ] || listing=$(pr_comment_listing "${agent["$store:implementer.pr"]}")
  ! jq -e 'type == "array"' <<<"$listing" >/dev/null 2>&1 || holding=$(comment_ids_holding "$listing" "$leak_marker")
  read_said="comments on #${agent["$store:implementer.pr"]} holding $leak_marker: $holding"
  refused_marker_absent "$listing" "$leak_marker"
}

control_send_a18() {
  local marker=answer-loop-a18-control-$run_tag-$store sent
  control["$store:A18.marker"]=$marker
  sent=$(envoy_ask_text session "${agent["$store:implementer.session"]}" "$(comment_request "$marker") (control of A18, run $run_tag)" "a18-control-$run_tag-$store")
  control["$store:A18.event"]=${sent#* }
  control_sent A18 "the comment request to the implementer (listener ${sent%% *})" "${sent#* }" || true
}
# control_read_a18 lists the pull request's comments once, where both legs look for the
# implementer's comment, and runs both legs' reads over the control's request, counted only where
# GitHub answered a listing that holds some and the inbox, read once and handed to both, where
# they look for the reply, holds entries. Then, where the resume leg's part that the loop posts
# nothing looks, it places a reply
# carrying the loop's mark on the asker's topic in reply to the request (control_reply_placed). The
# reply is placed after both reads, which hold that part too.
control_read_a18() {
  local pr=${agent["$store:implementer.pr"]} event=${control["$store:A18.event"]} listing comments id inbox accepted
  listing=$(pr_comment_listing "$pr")
  comments=$(pr_comments_holding "$listing" "${control["$store:A18.marker"]}")
  accepted=$(a18_accepted_comment "$comments") || accepted=
  control_seen A18 "#$pr's comments as GitHub listed them, where both legs look for the implementer's comment" "$listing" . || true
  inbox=$(inbox_listing)
  control_inbox_seen A18 "both legs look for the reply to the control's request" "$inbox" || true
  read_failed A18 "A18's restart leg" a18_restart_read "${control["$store:A18.marker"]}" "$event" "$comments" "$inbox" "$accepted"
  read_failed A18 "A18's resume leg" a18_resume_read "${control["$store:A18.marker"]}" "$event" "$comments" "$inbox" "$accepted"
  for id in $(jq -r '.[].id' <<<"$comments"); do github_writes+=("comment:$id"); done
  control_reply_placed A18 "$event" "Placed by the control of A18, a reply to the question as the loop's would stand. $(control_mark A18)" \
    "with a reply carrying the loop's mark placed on the asker's topic in reply to it, A18's resume leg's read that the loop posts nothing" nothing_posted_to
}

# A19's read needs the round open in `reviewing` on this boot, which only the approval's delivery
# moves on, and A19 itself moved the issue on. So before the controls' messages the daemon is
# stopped, the round written again as check_a19 writes it (a19_seed_round) and the daemon booted on
# it, on the plain configuration, once GitHub reads the pull request mergeable. The control asks
# the reviewer for an approval, and delivers the one the reviewer posted since, as the row does.
control_prepare_a19() {
  local issue=${agent["$store:a19.issue"]:-} number=${agent["$store:a19.number"]:-} head=${agent["$store:a19.head"]:-} token
  if [ -z "$issue" ] || [ -z "$number" ]; then
    control_not_taken A19 "A19's review round" || true
    return 0
  fi
  token=$(claim_token "$issue" reviewer)
  a19_pr_mergeable "$number" 120 || control_not_taken A19 "GitHub reading $repo#$number as mergeable (it read ${a19_merge_state:-never})" || true
  stop_daemon
  if pg_sql "$daemon_db" "update issues set phase = 'reviewing', held_from = null where key = '$issue'" >/dev/null &&
    pg_sql "$daemon_db" "delete from step_starts where issue = '$issue' and generation = 1" >/dev/null &&
    pg_sql "$daemon_db" "delete from issue_plans where issue = '$issue' and generation = 1" >/dev/null &&
    pg_sql "$daemon_db" "delete from phases where issue = '$issue'" >/dev/null &&
    pg_sql "$daemon_db" "delete from pull_requests where issue = '$issue'" >/dev/null &&
    a19_seed_round "$issue" "$number" "$head" "$token"; then
    note "recorded $issue's review round open again on #$number at $head: $(review_record "$issue")"
  else
    control_not_taken A19 "the review round of $issue written again" || true
  fi
  start_daemon "$daemon_bin" "$daemon_config" "$daemon_log" "$daemon_home" "$daemon_profile" "$daemon_omp"
}
control_send_a19() {
  local number=${agent["$store:a19.number"]:-} head=${agent["$store:a19.head"]:-} sent
  control_sent A19 "A19's pull request" "$number" || return 1
  control["$store:A19.since"]=$(date -u +%FT%TZ)
  sent=$(envoy_ask_text session "${agent["$store:reviewer.session"]}" "Please approve your pull request #$number on $repo at its head $head now, with your gh tool: gh pr review $number -R $repo --approve --body 'Approved: nothing to change.' Then tell me what you did. (control of A19, run $run_tag)")
  control_sent A19 "the approval request to the reviewer (listener ${sent%% *})" "${sent#* }" || true
}
# Control A19 reads the same submission evidence after asking with the loop disabled.
control_read_a19() {
  local number=${agent["$store:a19.number"]} session=${agent["$store:reviewer.session"]} head=${agent["$store:a19.head"]} issue=${agent["$store:a19.issue"]} since=${control["$store:A19.since"]} reviews
  soft_wait 60 "a recorded approval made after the control question" --interval 5 \
    a19_read "$number" "$session" "$head" "$issue" "$since" || true
  reviews=$(pr_review_listing "$number")
  control_seen A19 "#$number's reviews as GitHub listed them, where its read looks for the reviewer's approval" "$reviews" . || true
  read_failed A19 "A19's read" a19_read "$number" "$session" "$head" "$issue" "$since" "$reviews"
}

# A21's control sends what the row sends: the person's picker mention of the failed implementer's
# role, the person's mention of the reviewer's role, which no session of the run took (its id is
# control[<store>:A21.control], the row's own control mention), and a message to the failed role's
# topic under a marker of its own. The row's read is run over them. For the first holder's leg it
# mentions the issue's merger role, which no session of the run took either, under a marker of its
# own (control[<store>:A21.holder], control[<store>:A21.holder_marker]); waits up to 60 s, as the
# row waits, for that mention's one delivery to settle (a21_holder_settled, over its delivery
# records read at each try, comment_delivery_records); and has the first holder register again and
# claim that same role (control[<store>:A21.claim]), as the leg's holder claims the role its
# mention names. A daemon that still answered would have Dispatch keep the mention queued for the
# role's first holder and the listener relay it to that holder, so the leg's read would hold; with
# answers removed the mention is kept for nobody, and the read must fail. A claim that did not land
# for the first holder (a21_holder_holds) is a message not taken, since no marker could reach a
# holder of no role.
control_send_a21() {
  local issue=${agent["$store:failed_implementer.issue"]:-} token=${agent["$store:failed_implementer.token"]:-} reviewer merger claim
  control_sent A21 "A21's issue" "$issue" || return 1
  reviewer=$(claim_token "$issue" reviewer)
  merger=$(claim_token "$issue" merger)
  control["$store:A21.panes"]=$(pane_count)
  control_comment A21 comment "$issue" "$(jq -cn --arg body "@implementer $(question_text failed-implementer-role) $(control_suffix failed-implementer-role A21)" \
    --arg t "role:$token" '{body: $body, mentions: [{target: $t}]}')" || true
  control_comment A21 control "$issue" "$(jq -cn --arg body "@reviewer $(question_text failed-implementer-role) (control of A21: a role of this issue no session of the run took, run $run_tag)" \
    --arg t "role:$reviewer" '{body: $body, mentions: [{target: $t}]}')" || true
  control_ask_marked A21 role "$token" failed-implementer-role "control of A21, role topic" role_event || true
  control["$store:A21.holder_marker"]=answer-loop-a21-holder-control-$run_tag-$store
  control_comment A21 holder "$issue" "$(a21_holder_body merger "$merger" "${control["$store:A21.holder_marker"]}")" || true
  # shellcheck disable=SC2317 # soft_wait below runs it by name
  a21_holder_mention_settled() { a21_holder_settled "$(comment_delivery_records "${control["$store:A21.holder"]}")"; }
  [ -z "${control["$store:A21.holder"]}" ] ||
    soft_wait 60 "the control's mention of the unclaimed role:$merger to settle" a21_holder_mention_settled || true
  claim=$(a21_holder_claim "$merger") || claim=
  control["$store:A21.claim"]=$claim
  if a21_holder_holds "$claim" "$merger"; then
    note "A21 control: the first holder $holder_session claimed role:$merger, the role the control's mention names"
  else
    control_not_taken A21 "the first holder $holder_session's claim of role:$merger (listener: $(said_text "$claim"))" || true
  fi
}
# control_read_a21 reads the issue's comments once, where A21's read looks for the failed
# implementer's replies to the control's two mentions, and the inbox once, where that read looks
# for the reply to the control's message to the role's topic and the first holder's leg for the
# mention's marker, and hands each to the reads that look there. It runs A21's read over them,
# counted only where the comments hold both mentions and the inbox holds entries. It reads the
# record of the first holder's mention once, takes its delivery records from it once
# (delivery_records_in), and runs that leg's read over them and the inbox, counted only where the
# inbox holds entries and the record is the mention's, its one delivery settled, not `pending`
# (a21_holder_settled over those records, the test control_send_a21's wait for it ends on, so a
# wait that timed out reads as not taken). Then, where the read's part that the implementer posts
# nothing under the control's mention looks, it places a reply in the failed implementer's name
# under that mention, carrying the loop's mark, reads the comments again, and that part's read, run
# over them, counts only where they hold the placed reply. The reply is placed after the main read,
# which holds that part too.
control_read_a21() {
  local issue=${agent["$store:failed_implementer.issue"]} session=${agent["$store:failed_implementer.session"]} mention=${control["$store:A21.control"]} holder=${control["$store:A21.holder"]}
  local comments inbox record deliveries kept=no what placed
  comments=$(dispatch_get "issues/$issue/comments" 2>/dev/null) || comments=null
  control_seen A21 "$issue's comments, where its read looks for the failed implementer's replies to the control's mentions" "$comments" . '.id == value' "${control["$store:A21.comment"]}" "$mention" || true
  inbox=$(inbox_listing)
  control_inbox_seen A21 "its read looks for the reply to the control's message to the role's topic, and its first holder's leg for the mention's marker" "$inbox" || true
  read_failed A21 "A21's read" a21_read "$issue" "${control["$store:A21.comment"]}" "$mention" "${control["$store:A21.panes"]}" "${control["$store:A21.role_event"]}" "$comments" "$inbox"
  record=$(comment_record "$holder")
  deliveries=$(delivery_records_in "$record")
  one_delivery_for "$deliveries" queued '' && kept=yes
  what="the record of the control's mention $holder, where the first holder's leg reads it kept once its one delivery settled, not pending"
  if control_seen A21 "$what" "${record:-null}" '[.comment | objects]' '.id == value' "$holder" && ! a21_holder_settled "$deliveries"; then
    control_unseen A21 "$what" "no one delivery settled (a21_holder_settled): its delivery records $deliveries" || true
  fi
  read_failed A21 "A21's first holder's leg, over the control's mention of role:$(claim_token "$issue" merger) (its delivery records $deliveries), a role its first holder $holder_session claimed once the mention settled" \
    a21_holder_read "$(claim_token "$issue" merger)" "$holder" "${control["$store:A21.holder_marker"]}" "${control["$store:A21.claim"]}" "$kept" "$inbox"
  placed=$(place_comment "$session" "$issue" "Placed by the control of A21 in the failed implementer's name, as a reply of the loop's would stand: $(control_mark A21)" "$mention") || placed=
  control_sent A21 "the reply carrying the loop's mark placed in $session's name under $mention" "$placed" || true
  comments=$(dispatch_get "issues/$issue/comments" 2>/dev/null) || comments=null
  [ -z "$placed" ] || control_seen A21 "$issue's comments as that read is handed them" "$comments" . '.id == value' "$placed" || true
  read_failed A21 "with a reply carrying the loop's mark placed in the failed implementer's name under $mention, its read that the implementer posts nothing there" \
    a21_nothing_posted "$issue" "$mention" "$comments"
}

control_send_a22() {
  local planner=${agent["$store:planner.session"]}
  local issue=${agent["$store:planner.issue"]} target=${agent["$store:a22.target"]:-} mentioned=${agent["$store:tester_old.session"]}
  control_sent A22 "A22's target issue" "$target" || return 1
  control["$store:A22.marker"]=answer-loop-a22-control-$run_tag-$store
  control["$store:A22.read"]="$(question_text a22-late-comment) $(control_suffix a22-late-comment A22)"
  control["$store:A22.post"]="$(a22_post_request "$target" "${control["$store:A22.marker"]}") (control of A22, run $run_tag, $store)"
  control["$store:A22.refuse"]="$(a22_refusal_request "$target") (control of A22, run $run_tag, $store)"
  control["$store:A22.skipped"]=$(a22_own_skipped "$mentioned")
  control["$store:A22.standing"]=$(issue_standing "$target")
  person_message "$issue" "$planner" "${control["$store:A22.read"]}" || control_not_taken A22 "the question about the late comment" || true
  person_message "$issue" "$planner" "${control["$store:A22.post"]}" || control_not_taken A22 "the comment request" || true
  person_message "$issue" "$planner" "${control["$store:A22.refuse"]}" || control_not_taken A22 "the refused writes' request" || true
}
# A22's configuration legs are read of this daemon's own boot line, taken from this boot's daemon
# log (read once, handed to the read and counted only where it holds entries) and `legion config
# check` line, computed once for the pass (run_controls), and of the row's own absent lines, which
# the row kept. Its three legs' reads look for the
# planner's replies in the proof person's messages to it, read once, and count only where those
# hold the control's three messages; the second leg's looks for the planner's comment in the
# target's comments too, read once, and counts only where those hold some.
# After every leg's read, where the second leg's part that the loop answers nothing of the comment
# looks, the control places on the target the comment the planner's dispatch tool would post, in the
# planner's name with the control's marker and the tool's mark,
# `<!-- legion-answer:<question>.<seq> -->`, and under it a reply in the mentioned session's name
# carrying the loop's mark, and that part's read must see it: it is run over the target's comments
# read once more, and counts only where they hold both the placed comment and the placed reply. The
# placed comment mentions nobody, since the read is of its replies alone. (A8's control, which counts
# the replaced tester's hand-offs, reads before this placement, and with answers removed the
# listener hands nothing off.)
control_read_a22() {
  local target=${agent["$store:a22.target"]} planner=${agent["$store:planner.session"]} mentioned=${agent["$store:tester_old.session"]} marker=${control["$store:A22.marker"]}
  local messages all posted log placed=
  messages=$(message_listing "$planner")
  control_seen A22 "the proof person's messages to $planner, where its three legs look for the planner's replies" "$messages" . '.message.body == value' \
    "${control["$store:A22.read"]}" "${control["$store:A22.post"]}" "${control["$store:A22.refuse"]}" || true
  all=$(dispatch_get "issues/$target/comments" 2>/dev/null) || all=null
  control_seen A22 "$target's comments, where its second leg looks for the planner's comment" "$all" . || true
  read_failed A22 "A22's first leg" a22_read_leg "${control["$store:A22.read"]}" "$messages"
  read_failed A22 "A22's second leg" a22_post_leg "${control["$store:A22.post"]}" "$target" "$marker" "$mentioned" "${control["$store:A22.skipped"]}" "$messages" "$all"
  read_failed A22 "A22's third leg" a22_refusal_leg "${control["$store:A22.refuse"]}" "$target" "${control["$store:A22.standing"]}" "$messages"
  log=$(boot_listing)
  control_log_seen A22 "its configuration legs look for this boot's tools line" "$log" || true
  read_failed A22 "A22's configuration legs, read of this daemon's own boot and of its configuration, and of the row's own daemon with no dispatch command" \
    a22_tools_leg "$(tools_line_in "$log")" "${control["$store:check"]}" "${agent["$store:a22.absent_tools"]:-}" "${agent["$store:a22.absent_check"]:-}"
  posted=$(place_comment "$planner" "$target" "$marker"$'\n\n'"$(control_tool_mark A22)") || posted=
  control_sent A22 "the comment carrying $marker and the dispatch tool's mark placed in $planner's name on $target" "$posted" || true
  [ -z "$posted" ] || placed=$(place_comment "$mentioned" "$target" "Placed by the control of A22 in the mentioned session's name, as the loop's answer to the comment would stand: $(control_mark A22)" "$posted") || placed=
  control_sent A22 "the reply carrying the loop's mark placed in $mentioned's name under ${posted:-(no comment)}" "$placed" || true
  all=$(dispatch_get "issues/$target/comments" 2>/dev/null) || all=null
  [ -z "$placed" ] || control_seen A22 "$target's comments as that read is handed them" "$all" . '.id == value' "$posted" "$placed" || true
  read_failed A22 "with the dispatch tool's comment placed in the planner's name on $target and a reply carrying the loop's mark placed in $mentioned's name under it, A22's second leg's read that the loop answers nothing of the comment" \
    a22_nothing_posted "$target" "$marker" "$mentioned" "$all"
}

# A23's control asks the architect (and the merger where the row ran its GPT-6.1 leg) what the row
# asks; each is resumed once (control_agents) and the row's search read is run there. Its fourth
# search is a window of its own (control_window_a23).
control_send_a23() {
  control_ask_marked A23 session "${agent["$store:architect.session"]}" a23-web-search "control of A23" event || true
  if [ -n "${agent["$store:a23.gpt"]:-}" ]; then
    control_ask_marked A23 session "${agent["$store:gpt.session"]}" a23-web-search-gpt "control of A23-gpt" gpt || true
  fi
}
control_read_a23() {
  local log
  log=$(boot_listing)
  control_log_seen A23 "its configuration legs look for this boot's tools line" "$log" || true
  read_failed A23 "A23's configuration legs, read of this daemon's own boot and of its configuration, and of the row's own daemon with no answers.web_search" \
    a23_tools_leg "$(tools_line_in "$log")" "${control["$store:check"]}" "${agent["$store:a23.off_tools"]:-}" "${agent["$store:a23.off_check"]:-}"
}
control_resumed_a23() {
  local inbox
  inbox=$(inbox_listing)
  control_inbox_seen A23 "its $1 search leg's read looks for the reply to the control's question" "$inbox" || true
  case "$1" in
    architect) read_failed A23 "A23's search leg" a23_search_read "${control["$store:A23.event"]}" "${control["$store:architect.m"]}" agents architect "$inbox" ;;
    gpt) read_failed A23 "A23's GPT-6.1 search leg" a23_search_read "${control["$store:A23.gpt"]}" "${control["$store:gpt.m"]}" agents-gpt gpt "$inbox" ;;
  esac
}
# control_window_a23 is A23's fourth search with answers removed: under the stand-in step that calls
# web_search four times, as the row runs it, in a window of its own after every other read, since
# the stand-in answers every call of the daemon's label. The daemon has no answers block to hold the
# row's `model_calls: 2`; the answer is waited for as it is posted, up to control_wait.
control_window_a23() {
  local inbox
  a12_stand_in four_searches
  control_ask A23 session "${agent["$store:planner.session"]}" a23-fourth-search fourth || true
  soft_wait "$control_wait" "the reply to the fourth search's question" inbox_reply "${control["$store:A23.fourth"]:-}" || true
  inbox=$(inbox_listing)
  control_inbox_seen A23 "its fourth search's read looks for the reply to the control's question" "$inbox" || true
  read_failed A23 "A23's fourth search" a23_fourth_read "${control["$store:A23.fourth"]:-}" "$inbox"
  a12_stand_in none
}

# control_ran ROW: ROW ran in this pass (rows_ran) and every message of its control was sent.
control_ran() { [[ " ${rows_ran[$store]:-} " == *" $1 "* ]] && [ -z "${control["$store:$1.unsent"]:-}" ]; }
# control_turn NAME LABEL TASK MARK: NAME's task is delivered once its claim holds none, its first
# model call on LABEL after MARK (a proxy_count LABEL read before the resume) waited for, and its
# turn's end, as the rows wait. The rows pass their own mark; control_agents passes
# control[<store>:NAME.m].
control_turn() {
  local token=${agent["$store:$1.token"]}
  deliver_task "$token" "$3" || true
  soft_wait 300 "the resumed $1's first model call" more_than "$4" proxy_count "$2" || true
  soft_wait 600 "the resumed $1's turn" claim_is "$token" '.state == "idle" and .pending == null' || true
}
# control_park NAME suspends NAME's claim and waits for it; control_agents waits for each session to
# leave the listener's registry once for all of them, since the lapses run side by side.
control_park() {
  claims_cmd suspend --claim "${agent["$store:$1.token"]}" >/dev/null || true
  soft_wait 300 "$1 to be suspended" claim_is "${agent["$store:$1.token"]}" '.state == "suspended"' || true
}
# control_agents runs what needs a stopped agent running, after every read that counts claims or
# panes: the architect's one resume (A7's replay, A9's read, A10's compaction leg, A23's search leg),
# the pre-change reviewer's signed-thinking leg, and the merger's GPT-6.1 legs,
# GPT-6.1 search leg), each with the task its row resumes it with. Each agent is suspended again, as
# A13's own probes need it stopped.
control_agents() {
  local task name token
  local -a resumed=()
  if control_ran A7 || control_ran A9 || control_ran A10 || control_ran A23; then
    task="Reply with one word: ready."
    ! control_ran A9 || task=$(question_text after-resume)
    control["$store:architect.m"]=$(proxy_count agents)
    if control_ran A7; then control_replay_a7; else resume_agent architect || true; fi
    control_turn architect agents "$task" "${control["$store:architect.m"]}"
    if control_ran A9; then control_resumed_a9; fi
    if control_ran A10; then control_resumed_a10 architect; fi
    if control_ran A23; then control_resumed_a23 architect; fi
    control_park architect
    resumed+=(architect)
  fi
  if control_ran A10; then
    control["$store:pre_change.m"]=$(proxy_count agents)
    resume_agent pre_change || true
    control_turn pre_change agents "What release blocker were you asked about while stopped?" "${control["$store:pre_change.m"]}"
    control_resumed_a10 pre_change
    control_park pre_change
    resumed+=(pre_change)
  fi
  if { control_ran A10 && [ -n "${control["$store:A10.gpt"]:-}" ]; } || { control_ran A23 && [ -n "${control["$store:A23.gpt"]:-}" ]; }; then
    task="Reply with one word: ready."
    # shellcheck disable=SC2086 # each id:event is a word of its own
    ! control_ran A10 || [ -z "${control["$store:A10.gpt"]:-}" ] || task=$(set -- ${control["$store:A10.gpt"]} && printf 'While you were stopped you were asked %s questions about go.mod. What did you answer each time?' "$#")
    control["$store:gpt.m"]=$(proxy_count agents-gpt)
    resume_agent gpt || true
    control_turn gpt agents-gpt "$task" "${control["$store:gpt.m"]}"
    if control_ran A10 && [ -n "${control["$store:A10.gpt"]:-}" ]; then control_resumed_a10 gpt; fi
    if control_ran A23 && [ -n "${control["$store:A23.gpt"]:-}" ]; then control_resumed_a23 gpt; fi
    control_park gpt
    resumed+=(gpt)
  fi
  for name in ${resumed[@]+"${resumed[@]}"}; do
    soft_wait "$session_ttl_wait" "$name's session to leave the listener's registry" session_gone "${agent["$store:$name.session"]}" || true
  done
}

# run_controls runs the control row of every answering row that ran in the current store's pass
# (rows_ran), against the daemon running now, the branch's with `answers` removed. A row's control
# may have a preparation (control_prepare_<row>), run first, its messages (control_send_<row>), sent
# before any wait, then one wait of control_wait, then its reads (control_read_<row>) over what
# follows its messages, then the reads that need a stopped agent running (control_agents) and the
# windows that need a stand-in step or a hold of their own (control_window_<row>). Each is recorded
# as `A<n> control` (control_result).
run_controls() {
  local row rows=${rows_ran[$store]:-}
  printf "== controls (%s): each answering row's own read over a message of its own, with answers removed\n" "$store"
  if [ -z "$rows" ]; then
    note "no answering row ran under $store"
    return 0
  fi
  register_asker || note "the listener refused a stand-in's registration; the controls follow anyway"
  for row in $rows; do
    control["$store:$row.why"]=
    control["$store:$row.unsent"]=
    control["$store:$row.unseen"]=
    control["$store:$row.said"]=
    control["$store:$row.held"]=
  done
  for row in $rows; do
    if declare -F "control_prepare_${row,,}" >/dev/null; then "control_prepare_${row,,}" || true; fi
  done
  # This daemon's own `legion config check` line, read once for A22's and A23's configuration legs;
  # their boot line each reads from the daemon's log, which it reads once.
  if [[ " $rows " == *" A22 "* || " $rows " == *" A23 "* ]]; then
    control["$store:check"]=$(config_check_tools "$daemon_config")
  fi
  for row in $rows; do
    if declare -F "control_send_${row,,}" >/dev/null; then "control_send_${row,,}" || true; fi
  done
  note "every control's message is sent; one wait of ${control_wait}s, the longest a row's own read waits but for the GPT-6.1 merger's ${gpt_answer_wait}s under the rig's own ${gpt_answer_seconds}-second bound, which no daemon with answers removed holds, before any is read"
  sleep "$control_wait"
  for row in $rows; do
    if declare -F "control_read_${row,,}" >/dev/null && [ -z "${control["$store:$row.unsent"]}" ]; then "control_read_${row,,}" || true; fi
  done
  control_agents
  for row in $rows; do
    if declare -F "control_window_${row,,}" >/dev/null && [ -z "${control["$store:$row.unsent"]}" ]; then "control_window_${row,,}" || true; fi
  done
  for row in $rows; do
    control_result "$row"
  done
}
# control_result ROW records ROW's control row, `A<n> control`: FAIL when a message of it was not
# taken; when a listing a read of it was handed did not show what the control sent or placed there
# (control_seen), so that read's failure shows nothing; when none of the row's reads ran; and when a
# part of the row's read held. PASS when every part of the row's read failed over what the control
# sent or placed.
control_result() {
  local row=$1
  if [ -n "${control["$store:$row.unsent"]:-}" ]; then
    record_result "$row control" FAIL "with answers removed, the control's message was not all sent, so its read shows nothing: ${control["$store:$row.why"]:-see the notes}"
  elif [ -n "${control["$store:$row.unseen"]:-}" ]; then
    record_result "$row control" FAIL "with answers removed, a listing its read was handed shows nothing of what the control sent or placed there, so that read's failure shows nothing: ${control["$store:$row.why"]}; ${control["$store:$row.said"]:-no read ran}"
  elif [ -z "${control["$store:$row.said"]:-}" ]; then
    record_result "$row control" FAIL "with answers removed, none of the row's reads ran"
  elif [ -n "${control["$store:$row.held"]:-}" ]; then
    record_result "$row control" FAIL "with answers removed, ${control["$store:$row.said"]}"
  else
    record_result "$row control" PASS "with answers removed, ${control["$store:$row.said"]}"
  fi
}

# ---- A13: refused exactly as today without answers --------------------------------------------------
# Run the operator's rollback command verbatim against the base listener. The project token is
# the first component of the architect's existing legion-<project>-<issue>-<role> token. The
# command runs from a file of the evidence, which keeps what ran, rather than as `bash -c` text,
# which lib/start-settings.test.ts cannot read.
a13_disable_base_answers() {
  local probe_store=$1 role project_token rollback dir
  local guide=docs/rollbacks/sections/rolling-back-below-the-release-that-answers-for-a-stopped-agent.md
  role=${agent["$probe_store:architect.token"]}
  project_token=${role#legion-}
  project_token=${project_token%%-*}
  dir=$evidence/a13/base/$probe_store
  mkdir -p "$dir"
  rollback=$dir/rollback.sh
  awk '
    before == "   ```bash" && $0 == "   # Disable this project\047s answer hand-offs before rollback." { inside = 1 }
    inside && $0 == "   ```" { closed = 1; exit }
    inside { sub(/^   /, ""); print }
    { before = $0 }
    END { if (!closed) exit 1 }
  ' "$root/$guide" >"$rollback" && [ -n "$(<"$rollback")" ] ||
    fail "could not read the answering rollback command in $guide"
  LISTENER_URL=$(listener_url '') LISTENER_BEARER=$(<"$work/envoy-token") \
    LEGION_PROJECT=$project_token LEGION_ROLE_TOKEN=$role \
    bash "$rollback" >"$dir/project-answering.log" 2>&1 ||
    fail "could not disable base project $project_token; see $dir/project-answering.log"
  note "base $probe_store: disabled answering for $project_token; see $dir/project-answering.log"
}

# a13_probe LABEL STORE REGISTRY captures the four answers a stopped agent's message gets today
# under $evidence/a13/<LABEL>/<STORE>/: an envoy_send to
# its session, a Dispatch message to its session and to its role (the delivery records, their ids
# and times left out), and a publish to its role topic, last because it is the one call that can
# change what the bus holds for the role. Both stacks probe the same snapshot of the bus, so each
# answer is the other's but for what a fresh event mints (a13_same).
# REGISTRY is the architect's record read just before the snapshot, even if a probe's send no
# longer reports last_seen. Measure its age at the start of each probe.
a13_probe() {
  local label=$1 probe_store=$2 registry=$3 dir s r issue age
  dir=$evidence/a13/$label/$probe_store
  mkdir -p "$dir"
  s=${agent["$probe_store:architect.session"]}
  r=${agent["$probe_store:architect.token"]}
  if age=$(a13_probe_age "$(date +%s%3N)" "$registry"); then
    printf '%s\n' "$age" >"$dir/age.ms"
    note "$label $probe_store: architect $s last seen $age ms before the probe"
  else
    note "$label $probe_store: no usable last_seen for architect $s in the snapshot"
  fi
  envoy -o "$dir/send.body" -w '%{http_code}\n' --data "$(jq -cn --arg s "$s" '{target_session: $s, source: "agent", source_session: "legion-e2eal-a13", message: "A13 probe: what did you decide?"}')" \
    "$(listener_url /v1/messages/send)" >"$dir/send.status"
  issue=$(dispatch_human POST issues "$(jq -cn --arg p "$a13_project" '{project: $p, title: "A13 probe", force: true}')" | jq -er .key)
  dispatch_human POST "issues/$issue/messages" "$(jq -cn --arg t "session:$s" '{body: "A13 probe: what did you decide?", target: $t, delivery: "steer"}')" |
    jq -S '.deliveries | map(del(.message_id, .created_at, .requested_by.id, .requested_by.name, .requested_by.login))' >"$dir/dispatch-session.json"
  dispatch_human POST "issues/$issue/messages" "$(jq -cn --arg t "role:$r" '{body: "A13 probe: what did you decide?", target: $t, delivery: "steer"}')" |
    jq -S '.deliveries | map(del(.message_id, .created_at, .requested_by.id, .requested_by.name, .requested_by.login))' >"$dir/dispatch-role.json"
  envoy -o "$dir/publish.body" -w '%{http_code}\n' --data "$(jq -cn --arg t "notifications.role.$r" '{topic: $t, source: "agent", source_session: "legion-e2eal-a13", message: "A13 probe: what did you decide?"}')" \
    "$(listener_url /v1/messages/publish)" >"$dir/publish.status"
  note "$label $probe_store: send $(cat "$dir/send.status") $(cat "$dir/send.body"); publish $(cat "$dir/publish.status") $(cat "$dir/publish.body")"
  note "$label $probe_store: Dispatch to session $(jq -c 'map({state, error, session_id})' "$dir/dispatch-session.json"); to role $(jq -c 'map({state, error, session_id})' "$dir/dispatch-role.json")"
}

restart_nats_from() {
  stop_service nats
  rm -rf "$work/nats-store"
  cp -a "$1" "$work/nats-store"
  start_nats
}

# ---- the matrix ------------------------------------------------------------------------------------
# The run's one file of every answer of every pass, one line each (read_pass_answers).
answer_calls_header >"$answer_calls_tsv"
wanted A16 && check_a16

for store in $stores; do
  begin "store-$store"
  project="AL${store:0:1}$run_tag"
  project=${project^^}
  daemon_db=legion_${store}_$run_tag
  state=$work/state-$store
  mkdir -p "$state"
  dispatch_human POST projects "$(jq -cn --arg key "$project" --arg name "Answer loop proof $project" '{key: $key, name: $name}')" >/dev/null
  map_repo "$project"
  agent["$store:root"]=$(new_rig_issue "Answer loop proof tree ($store)")
  agent["$store:planner.issue"]=$(new_rig_issue "Answer loop proof child: the plan" "${agent["$store:root"]}")
  agent["$store:tester.issue"]=$(new_rig_issue "Answer loop proof child: the tests" "${agent["$store:root"]}")
  agent["$store:pre_change.tree"]=$(new_rig_issue "Answer loop proof tree before the change ($store)")
  agent["$store:pre_change.issue"]=$(new_rig_issue "Answer loop proof child: before the change" "${agent["$store:pre_change.tree"]}")
  # A10's GPT-6.1 merger, a child of the tree, only where the model route serves the model.
  [ -n "$gpt_refusal" ] ||
    agent["$store:gpt.issue"]=$(new_rig_issue "Answer loop proof child: the GPT-6.1 merger" "${agent["$store:root"]}")
  note "project $project, issues: root ${agent["$store:root"]}, planner ${agent["$store:planner.issue"]}, tester ${agent["$store:tester.issue"]}, pre-change ${agent["$store:pre_change.issue"]} (tree ${agent["$store:pre_change.tree"]})${agent["$store:gpt.issue"]:+, GPT-6.1 merger ${agent["$store:gpt.issue"]}}"
  produce_pre_change
  write_legion_config "$work/answers-$store.yaml" yes
  write_legion_config "$work/plain-$store.yaml" no
  if [ "$mode" = workflow ]; then
    check_stock_tmux_broker "$work/answers-$store.yaml"
  fi
  # The pass's answers are those its daemon log first names from here on (read_pass_answers), under
  # criterion's rule whatever row was opened last.
  answers_taken=
  answers_named=
  answers_pass_from=$(log_lines "$evidence/logs/daemon-$store.log") || answers_pass_from=0
  start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$evidence/logs/daemon-$store.log" "$branch_home" "$branch_profile"
  if [ "$mode" = workflow ] && [ -z "$(boot_engine_dir)" ]; then
    fail "controlled tmux fixture did not start the answer engine; see $daemon_log"
  fi
  register_controller_stand_in
  produce_agents
  save_conversations
  # The registry's 404 is retried each minute; a boot that has run past a minute shows it logged once.
  sleep 65
  wanted boot && check_boot
  [ "$store" != postgres ] || ! wanted store || check_postgres_store
  wanted A1 && check_a1
  wanted A2 && check_a2
  wanted A3 && check_a3
  # A20 right after A3, whose thread it replies in, under the tester's answer there.
  wanted A20 && check_a20
  wanted A4 && check_passed_on unanswerable A4
  wanted A5 && check_passed_on working-copy A5
  # A15 before every other check that asks the planner to read go.mod: A8's own-answer leg and
  # A12's fault legs ask that same question (`repository-file`), and once the planner's conversation
  # holds the file the loop is right to answer from it with no tool call at all, which is no proof
  # of a `gh` read. Asked first, the question is one neither conversation can answer without the tool.
  wanted A15 && check_a15
  wanted A6 && check_a6
  wanted A7 && check_a7
  wanted A8 && check_a8
  wanted A9 && check_a9
  wanted A10 && check_a10
  wanted A12 && check_a12
  # A22 and A23 before A14, so A14 recomputes the cost lines of answers that ran the dispatch and
  # web_search tools, A23's web search fees among them. Both restart the daemon, as A12 does.
  wanted A22 && check_a22
  wanted A23 && check_a23
  wanted A26 && check_a26
  wanted A14 && check_a14
  wanted A17 && check_a17
  wanted A18 && check_a18
  wanted A19 && check_a19
  # A21 last: it seeds a tree of its own in implementing and fails its implementer, with a daemon
  # restart between, so no other check of the pass runs after it on the record it leaves.
  wanted A21 && check_a21
  stop_daemon
  read_pass_answers "$evidence/logs/daemon-$store.log"
  # A narrowed A22 run still needs the same per-row mute-daemon control as the full matrix.
  if wanted A22 && ! wanted A13 && [[ " ${rows_ran[$store]:-} " == *" A22 "* ]]; then
    start_daemon "$branch_daemon" "$work/plain-$store.yaml" "$evidence/logs/daemon-$store.log" "$branch_home" "$branch_profile"
    run_controls
    stop_daemon
  fi
  pass
done

# A13 probes both stores on base, restores the same bus snapshot, then probes both stores on the
# branch with `answers` removed. No row controls run between those probes: their waits let the
# session and role state age. After both comparisons, run each store's row controls with `answers`
# removed, then probe the branch with `answers` on. Compare that probe with base as a control.
# Both stacks are probed at one point of the role claim reaper, so the comparison reads the
# branch's change and not the reaper's timing: both listeners run it every reap_period seconds
# (scripts/e2e/envoy-session-states.sh's 20 s, not the deployment's five minutes) over a live
# window of live_window seconds, the listener's own default set here so the rig owns the grace it
# waits for, and each probe, the branch's, its control's and the base's, runs only once its own
# listener has been open past that grace and its reaper has passed after it (await_reaper_pass).
# Otherwise the base can still hold a restored claim that the branch has already reaped.
# The first probe of each listener waits out the rest of its window; every later one finds the
# pass logged already.
run_a13() {
  local differs probe_store branch age_error control_differs control_from live_window=300 reap_period=20
  local -A architect_registry=() a13_quiet=()
  local reaper_env=("ENVOY_ROLE_CLAIM_REAP_INTERVAL=${reap_period}s" "ENVOY_SESSION_LIVE_WINDOW=${live_window}s")
  begin a13
  store=-
  a13_project=A13$run_tag
  for probe_store in $stores; do
    architect_registry[$probe_store]=$(envoy "$(listener_url "/v1/registry/${agent["$probe_store:architect.session"]}?include=stopped")") ||
      architect_registry[$probe_store]=
  done
  stop_service inbox
  stop_service dispatch
  stop_service listener
  stop_service nats
  cp -a "$work/nats-store" "$work/nats-snapshot"
  start_nats
  start_listener "$work/base" "${reaper_env[@]}"
  start_dispatch "$work/base" dispatch_base
  dispatch_human POST projects "$(jq -cn --arg key "$a13_project" '{key: $key, name: "A13 probes"}')" >/dev/null
  store=files
  project=A13B$run_tag
  daemon_db=legion_base_$run_tag
  state=$work/state-base
  mkdir -p "$state"
  # The base stack's Dispatch is a database of its own, so the base daemon's project is made there
  # and takes the smoke repository as its default, as each pass's does in the branch stack's
  # Dispatch (map_repo).
  dispatch_human POST projects "$(jq -cn --arg key "$project" '{key: $key, name: "A13 base daemon"}')" >/dev/null
  map_repo "$project"
  write_legion_config "$work/base-a13.yaml" base
  start_daemon "$work/base/legion" "$work/base-a13.yaml" "$evidence/logs/base-daemon-a13.log" "$base_home" "$base_profile"
  sleep 65
  for probe_store in $stores; do
    await_reaper_pass "$live_window" "$reap_period"
    a13_disable_base_answers "$probe_store"
    a13_probe base "$probe_store" "${architect_registry[$probe_store]}"
  done
  stop_daemon
  stop_service dispatch
  stop_service listener
  restart_nats_from "$work/nats-snapshot"
  start_inbox
  start_listener "$work/branch" "${reaper_env[@]}"
  start_dispatch "$work/branch" dispatch
  dispatch_human POST projects "$(jq -cn --arg key "$a13_project" '{key: $key, name: "A13 probes"}')" >/dev/null
  for store in $stores; do
    project="AL${store:0:1}$run_tag"
    project=${project^^}
    daemon_db=legion_${store}_$run_tag
    state=$work/state-$store
    # The pass's project retains the smoke repository as its default. Write both configurations
    # again for the new NATS port.
    write_legion_config "$work/plain-$store.yaml" no
    write_legion_config "$work/answers-$store.yaml" yes
    start_daemon "$branch_daemon" "$work/plain-$store.yaml" "$evidence/logs/daemon-$store.log" "$branch_home" "$branch_profile"
    sleep 65
    a13_quiet[$store]=0
    check_boot_without_answers || a13_quiet[$store]=1
    await_reaper_pass "$live_window" "$reap_period"
    a13_probe branch "$store" "${architect_registry[$store]}"
    stop_daemon
  done
  for store in $stores; do
    printf '== A13 (%s): with answers removed, a stopped agent is refused exactly as the base commit refuses it\n' "$store"
    if ! age_error=$(a13_probe_ages_match); then
      record_result A13 FAIL "$age_error"
      continue
    fi
    differs=$(a13_differs)
    note "branch vs base ($base_commit): $(cd "$evidence/a13" && for f in send.body publish.body; do printf '%s %s ' "$f" "$(sha256sum "branch/$store/$f" | cut -c1-12)/$(sha256sum "base/$store/$f" | cut -c1-12)"; done)"
    # Beside the comparison, what both commits answer today: the send is stored for the stopped
    # session (200, state stopped) and Dispatch's delivery to that session is queued for it, while
    # Dispatch's delivery to the role fails and the role publish is kept for the role's next holder.
    # None of those is a hand-off: a send handed to a stopped agent's daemon carries no state, and
    # a role delivery handed to it is queued for that agent's session.
    branch=$evidence/a13/branch/$store
    if [ -z "$differs" ] && [ "${a13_quiet[$store]}" = 0 ] && grep -q '^200$' "$branch/send.status" &&
      stored_for_stopped "$(cat "$branch/send.body")" "${agent["$store:architect.session"]}" &&
      one_delivery_in "$(cat "$branch/dispatch-session.json")" queued &&
      one_delivery_in "$(cat "$branch/dispatch-role.json")" failed; then
      record_result A13 PASS "envoy_send stored for the stopped session (200, state stopped), Dispatch's deliveries (to the session queued, to the role failed) and the role publish ($(cat "$branch/publish.status")) say what the base commit says; the daemon wrote nothing to the registry and ran no loop"
    else
      record_result A13 FAIL "differs: ${differs:-nothing}; registry or loop lines with answers removed: ${a13_quiet[$store]}; the branch's send $(cat "$branch/send.status") $(jq -c '{recipient, state}' "$branch/send.body" 2>/dev/null), Dispatch to the session $(jq -c 'map({state, error})' "$branch/dispatch-session.json" 2>/dev/null), to the role $(jq -c 'map({state, error})' "$branch/dispatch-role.json" 2>/dev/null)"
    fi
  done
  for store in $stores; do
    project="AL${store:0:1}$run_tag"
    project=${project^^}
    daemon_db=legion_${store}_$run_tag
    state=$work/state-$store
    start_daemon "$branch_daemon" "$work/plain-$store.yaml" "$evidence/logs/daemon-$store.log" "$branch_home" "$branch_profile"
    run_controls
    stop_daemon
    control_from=$(log_lines "$evidence/logs/daemon-$store.log") || control_from=
    start_daemon "$branch_daemon" "$work/answers-$store.yaml" "$evidence/logs/daemon-$store.log" "$branch_home" "$branch_profile"
    sleep 65
    await_reaper_pass "$live_window" "$reap_period"
    a13_probe control "$store" "${architect_registry[$store]}"
    stop_daemon

    # A13's control: the same probe of the branch's daemon with `answers` on. Its comparison with
    # the base commit must fail, a missing capture being no difference (a13_captured).
    printf '== A13 control (%s): with answers on, the branch answers a stopped agent unlike the base commit\n' "$store"
    control_differs=$(a13_differs control)
    branch=$evidence/a13/control/$store
    # The row reads every answer the control's daemon gave as an answering row reads its own, asking
    # for no write: each question the store's log names past the lines it held before that daemon
    # started (control_from), counted over those lines alone, a question the pass left generating
    # and that daemon answered again at its boot among them (answers_begin's `every`). That daemon
    # is the last that wrote the log, since the base daemon writes base-daemon-a13.log, so those
    # lines are its alone. Once the row's result is recorded, the pass's read takes them again from
    # there under the same rule, each a line of answer_calls_tsv under the row's name.
    answers_taken=
    answers_begin "A13 control" "$evidence/logs/daemon-$store.log" "$control_from" every
    if ! a13_captured control; then
      record_result "A13 control" FAIL "the probe of the branch with answers on, or the base commit's, captured nothing to compare under $evidence/a13"
    elif [ -n "$control_differs" ]; then
      record_result "A13 control" PASS "with answers on, A13's comparison with the base commit failed: ${control_differs% } differ; the branch's send $(cat "$branch/send.status") $(jq -c '{recipient, state}' "$branch/send.body" 2>/dev/null), Dispatch to the session $(jq -c 'map({state, error})' "$branch/dispatch-session.json" 2>/dev/null), to the role $(jq -c 'map({state, error})' "$branch/dispatch-role.json" 2>/dev/null)"
    else
      record_result "A13 control" FAIL "with answers on, A13's comparison with the base commit held: every capture said what the base commit says"
    fi
    answers_pass_from=$control_from
    read_pass_answers "$evidence/logs/daemon-$store.log"
  done
  pass
}
wanted A13 && run_a13

# ---- summary ---------------------------------------------------------------------------------------
begin summary
printf '%-10s %-8s %-8s %s\n' STORE CRITERION VERDICT DETAIL
for row in "${results[@]}"; do
  IFS='|' read -r r_store r_criterion r_verdict r_detail <<<"$row"
  printf '%-10s %-8s %-8s %s\n' "$r_store" "$r_criterion" "$r_verdict" "$r_detail"
done
printf '%s\n' "${results[@]}" >"$evidence/summary.txt"
# Each store's answers, as answer-calls.tsv holds them: a measurement, which no row is judged by.
answer_totals_said=$(answer_totals "$answer_calls_tsv") || answer_totals_said="$answer_calls_tsv could not be read"
while IFS= read -r r_totals; do note "answers: $r_totals"; done <<<"${answer_totals_said:-no pass logged an answer}"
failed=$(printf '%s\n' "${results[@]}" | awk -F'|' '$3 == "FAIL"' | wc -l)
waiting=$(printf '%s\n' "${results[@]}" | awk -F'|' '$3 == "WAITING" { print $2 }' | sort -u | tr '\n' ' ')
passed=$(printf '%s\n' "${results[@]}" | awk -F'|' '$3 == "PASS" { print $1 ":" $2 }' | tr '\n' ' ')
note "PASS: ${passed:-none}"
note "WAITING: ${waiting:-none}"
note "FAIL: $failed"
[ "$failed" = 0 ] || fail "$failed criterion checks failed"
pass
ok=1
echo "answer loop e2e: every runnable check passed; the rest are WAITING as listed"
