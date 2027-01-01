# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets tmp, ns, fake, public_projects, mix_day, legion_sample, identity_no_record, file_store_no_record, file_store_why, stand_in_args, other_stand_in_args, embed_args, replay_mix_file, cloudsql_args, copy_args and commit_ok, and its replay_mix_setup sets run

stand_ins_samples() {
printf '%s\n' '{'"$mix_day"', "source": "Cloud Logging, Dispatch'"'"'s request lines of the routes that call the broker", "lines": [' \
  '"time=2026-11-30T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/credential-requests status=200 elapsed_ms=156 db_ms=2 db_wait_ms=76 roster_wait_ms=0"]}' >"$broker_sample"
printf '%s\n' '{'"$mix_day"', "source": "Cloud Logging, Dispatch'"'"'s meaning searches", "lines": [' \
  '"time=2026-11-30T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/search status=200 search_shape=meaning elapsed_ms=300 db_ms=40 db_wait_ms=0 roster_wait_ms=0"]}' >"$embed_sample"
printf '%s\n' '{'"$mix_day"', "source": "Cloud Logging, Dispatch'"'"'s container", "lines": [' \
  '"time=2026-11-30T10:00:00Z level=INFO msg=\"going: the short answer'"'"'s steps\" steps=\"model 0-900 drew 9000 spent 9100\""]}' >"$sample"
printf '%s\n' '{'"$mix_day"', "source": "Cloud Logging, Dispatch'"'"'s container, the model aid runs", "lines": [' \
  '"time=2026-11-30T10:00:00Z level=INFO msg=\"dispatch: model aid run\" aid=rewrite run=r1 outcome=rewritten build=abc started=2026-11-30T09:59:56Z first_text_ms=3300 whole_ms=3300 refined_ms=0",' \
  '"time=2026-11-30T10:00:01Z level=INFO msg=\"dispatch: model aid run\" aid=define run=d1 outcome=defined build=abc started=2026-11-30T09:59:54Z first_text_ms=6900 whole_ms=6900 refined_ms=0"]}' >"$gateway"
printf '%s\n' '{'"$mix_day"', "source": "Cloud Logging, Dispatch'"'"'s request lines of the routes that call the file store", "lines": [' \
  '"time=2026-11-30T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/api/v1/files/{id} status=200 elapsed_ms=80 db_ms=2 db_wait_ms=0 roster_wait_ms=0"]}' >"$store_sample"
jq '{day, source, lines}' "$sample" >"$utc_sample"
}

part_stand_ins() {

local sample=$tmp/chat-sample.json gateway=$tmp/gateway-sample.json broker_sample=$tmp/broker-sample.json
local embed_sample=$tmp/embed-sample.json store_sample=$tmp/file-store-sample.json utc_sample=$tmp/chat-sample-utc.json
local start token dispatch want bad flags broker_token delays=$tmp/query-delays no_record="--embed-no-record none --stub-embed-latency 250ms --stub-embed-documents-latency 100ms"
printf '%s\n' 0 180000 9123456789 >"$delays"
: >"$delays-none"
echo pairs >"$delays-title"
printf '%s\n' 180000 pairs >"$delays-late-title"
printf '%s\n' pairs 180000 1.5 >"$delays-fraction"
printf '%s\n' -5 >"$delays-negative"
printf '180000\n\n9123456789\n' >"$delays-blank"
local up_base=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy --legion-sample "$legion_sample")
local up_args=("${up_base[@]}" --broker-sample "$broker_sample" "${identity_no_record[@]}" "${file_store_no_record[@]}")
stand_ins_samples
replay_mix_setup "$tmp/root-stand-ins" --chat-sample "$sample" --gateway-sample "$gateway"
start=$(grep '^stub-chat ' "$fake/runner-starts") || fail "up started no loadgen stub-chat in the runner"
[[ $start == *"/work/loadgen stub-chat -listen 0.0.0.0:8444 -host stub-chat.$ns.svc -cert-out /work/stub-chat/cert.pem -sample /work/stub-chat/sample.json -gateway-sample /work/stub-chat/gateway-sample.json -token-file /work/secrets/stub-chat."*"/stub-chat-token"* ]] ||
  fail "the answerer's stand-in is not loadgen stub-chat on the run's sample with its token by file: $start"
token=$(jq -r .secrets.stub_chat_token "$run_dir/state.json")
[[ $token =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no throwaway stub-chat token: $token"
grep -qE "^stub-chat stub-chat-token 600 700 $token\$" "$fake/runner-credentials" ||
  fail "the stand-in read no token of mode 600 in a directory of mode 700 holding the run's: $(grep stub-chat "$fake/runner-credentials")"
{ cmp -s "$sample" "$run_dir/tmp/chat-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/chat-sample.json [^ ]+:/work/stub-chat/sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --chat-sample into the runner: $(grep -- '/work/stub-chat' "$fake/kubectl.log")"
{ cmp -s "$gateway" "$run_dir/tmp/gateway-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/gateway-sample.json [^ ]+:/work/stub-chat/gateway-sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --gateway-sample into the runner: $(grep -- '/work/stub-chat' "$fake/kubectl.log")"
jq -e '.stub_chat == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, Dispatch'"'"'s container", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-chat -describe's answer time of the sample: $(jq -c .stub_chat "$run_dir/state.json")"
grep -qF "the copy's Dispatch answers questions through loadgen stub-chat, its answer time drawn from 1 answers of production's on 2026-11-30" "$tmp/out" ||
  fail "up did not say the stand-in's answer time: $(grep -F stub-chat "$tmp/out")"
jq -e '.stub_model_gateway == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, Dispatch'"'"'s container, the model aid runs", answers: 2, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-chat -describe's answer time of the gateway sample: $(jq -c .stub_model_gateway "$run_dir/state.json")"
grep -qF "the copy's Dispatch rewrites and defines through loadgen stub-chat's Messages route in place of the model gateway, its answer time drawn from 2 answers of production's on 2026-11-30" "$tmp/out" ||
  fail "up did not say the gateway stand-in's answer time: $(grep -F stub-chat "$tmp/out")"
jq -e '.named_days == {"chat-sample": "2026-11-30T04:00:00Z 2026-12-01T04:00:00Z", "gateway-sample": "2026-11-30T04:00:00Z 2026-12-01T04:00:00Z",
    "broker-sample": "2026-11-30T04:00:00Z 2026-12-01T04:00:00Z", "legion-sample": "2026-11-30T04:00:00Z 2026-12-01T04:00:00Z"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep each sample's named day: $(jq -c .named_days "$run_dir/state.json")"
selects "$(doc_of Service stub-chat)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service stub-chat does not select the runner pod: $(doc_of Service stub-chat)"
{ grep -qF '"name": "stub-chat-cert"' "$fake/applied.yaml" && grep -qF 'Y2hhdA==' "$fake/applied.yaml"; } ||
  fail "the stand-in's certificate did not go into ConfigMap stub-chat-cert"
dispatch=$(doc_of Deployment dispatch)
for want in '- name: DISPATCH_COMMAND_BAR_MODEL_KIND|  value: anthropic' "- name: DISPATCH_COMMAND_BAR_MODEL_ENDPOINT|  value: https://stub-chat.$ns.svc:8444/command-bar" \
  '- name: DISPATCH_COMMAND_BAR_MODEL_DEPLOYMENT|  value: claude-opus-5-5' '- name: DISPATCH_COMMAND_BAR_MODEL_KEY_FILE|  value: /var/run/secrets/stub-chat/token' \
  '- name: DISPATCH_COMMAND_BAR_MODEL_TOKENS_PER_MINUTE|  value: "200000"' \
  '- name: SSL_CERT_DIR|  value: /var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store' \
  '- name: DISPATCH_REWRITE_DEFINE_MODEL_KIND|  value: anthropic' "- name: DISPATCH_REWRITE_DEFINE_MODEL_ENDPOINT|  value: https://stub-chat.$ns.svc:8444" \
  '- name: DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT|  value: claude-opus-5-5' '- name: DISPATCH_REWRITE_DEFINE_MODEL_KEY_FILE|  value: /var/run/secrets/stub-chat/token' \
  '- name: DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE|  value: "200000"'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not call the stand-in with ${want%%|*} ${want#*|}: $(grep -A1 -E 'DISPATCH_(COMMAND_BAR|MODEL|REWRITE_DEFINE)|SSL_CERT' <<<"$dispatch")"
done
! grep -qE 'DISPATCH_REWRITE_DEFINE_MODEL_(API_VERSION|SCOPE)' <<<"$dispatch" ||
  fail "the copy's Dispatch sets an api-version or a scope for Rewrite and Define's anthropic group, which production sets none of: $(grep -A1 DISPATCH_REWRITE_DEFINE <<<"$dispatch")"
! grep -q -- '- name: DISPATCH_MODEL_DEPLOYMENT_QUOTAS' <<<"$dispatch" ||
  fail "the copy's Dispatch sets a deployment's quota, which production sets none of: $(grep -A1 DISPATCH_MODEL_DEPLOYMENT_QUOTAS <<<"$dispatch")"
! grep -qE -- '- name: DISPATCH_(ANSWERER|CHAT_|AZURE_CHAT_)' <<<"$dispatch" ||
  fail "the copy's Dispatch sets a setting of the answerer the command bar's model group replaced, which the server reads no longer: $(grep -A1 -E 'DISPATCH_(ANSWERER|CHAT_|AZURE_CHAT_)' <<<"$dispatch")"
{ grep -A2 -- '- name: stub-chat-cert' <<<"$dispatch" | grep -q 'name: stub-chat-cert' &&
  grep -A5 -- '- name: stub-chat-token' <<<"$dispatch" | grep -q 'key: STUB_CHAT_KEY'; } ||
  fail "the copy's Dispatch does not mount the stand-in's certificate and the run's token"
grep -qxF "  STUB_CHAT_KEY: $token" <<<"$(doc_of Secret dispatch-credentials)" ||
  fail "the run's Secret does not hold state.json's stub-chat token"
! grep -qF -- "$token" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the stub-chat token is on a recorded command line or in the output"

start=$(grep '^stub-broker ' "$fake/runner-starts") || fail "up started no loadgen stub-broker in the runner"
[[ $start == *"/work/loadgen stub-broker -listen 0.0.0.0:8781 -sample /work/stub-broker/sample.json -token-file /work/secrets/stub-broker."*"/stub-broker-token"* ]] ||
  fail "the broker's stand-in is not loadgen stub-broker on the run's sample with its token by file: $start"
broker_token=$(jq -r .secrets.stub_broker_token "$run_dir/state.json")
[[ $broker_token =~ ^[0-9a-f]{64}$ ]] && [ "$broker_token" != "$token" ] || fail "state.json holds no throwaway stub-broker token of its own: $broker_token"
grep -qE "^stub-broker stub-broker-token 600 700 $broker_token\$" "$fake/runner-credentials" ||
  fail "the broker's stand-in read no token of mode 600 in a directory of mode 700 holding the run's: $(grep stub-broker "$fake/runner-credentials")"
{ cmp -s "$broker_sample" "$run_dir/tmp/broker-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/broker-sample.json [^ ]+:/work/stub-broker/sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --broker-sample into the runner: $(grep -- '/work/stub-broker' "$fake/kubectl.log")"
jq -e '.stub_broker == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, Dispatch'"'"'s request lines of the routes that call the broker", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-broker -describe's answer time of the sample: $(jq -c .stub_broker "$run_dir/state.json")"
grep -qxF "  STUB_BROKER_KEY: $broker_token" <<<"$(doc_of Secret dispatch-credentials)" ||
  fail "the run's Secret does not hold state.json's stub-broker token"
for want in "- name: DISPATCH_AGENT_SECRETS_URL|  value: http://stub-broker.$ns.svc:8781" '- name: DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE|  value: /var/run/secrets/stub-broker/token'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not call the broker's stand-in with ${want%%|*} ${want#*|}"
done
grep -A5 -- '- name: stub-broker-token' <<<"$dispatch" | grep -q 'key: STUB_BROKER_KEY' || fail "the copy's Dispatch does not mount the run's stub-broker token"
selects "$(doc_of Service stub-broker)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service stub-broker does not select the runner pod: $(doc_of Service stub-broker)"
! grep -qF -- "$broker_token" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the stub-broker token is on a recorded command line or in the output"

FAKE_SERVED_ABANDONED=2 FAKE_SERVED_FAILED_PUBLISHES=3 FAKE_SERVED_PUBLISHED=40 \
  run_cluster replay-mix --namespace "$ns" si --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
jq -e --slurpfile st "$run_dir/state.json" 'map_values(del(.served)) == {chat: $st[0].stub_chat, model_gateway: $st[0].stub_model_gateway, identity: $st[0].stub_identity,
    secrets_broker: $st[0].stub_broker,
    embed: {answer_time: "fallback", latency: "250ms", why: "no record of production'"'"'s embedding calls holds the test'"'"'s day"},
    embed_documents: {answer_time: "fallback", latency: "100ms", why: "production logs no line of a document embedding call"},
    legion: $st[0].stub_legion, file_store: $st[0].stub_file_store}
  and .model_gateway.answer_time == "sample" and .secrets_broker.answer_time == "sample" and .identity.answer_time == "fallback"
  and .chat.served == {alive: true, answered: 10, refused: 0, abandoned: 2, failed_publishes: 0}
  and .legion.served == {alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 3, published: 40}
  and ([del(.chat, .legion)[].served] | all(. == {alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0}))' \
  "$run_dir/steps/si/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name each stand-in's answer time and what it served: $(cat "$run_dir/steps/si/stand-ins.json" 2>/dev/null)"
start=$(grep '^stub-embed-si ' "$fake/runner-starts") || fail "replay-mix started no stub embedder"
[[ $start == *" -cert-out /work/stub-embed/si/cert.pem -pair /work/stub-embed/pair.pem -no-record no record of production's embedding calls holds the test's day -latency 250ms -documents-latency 100ms -key-file "* ]] ||
  fail "the stub embedder does not answer at --embed-no-record's fallback with its words, and each document embedding call at --stub-embed-documents-latency: $start"
grep -qE -- "^-n $ns cp $run_dir/steps/si/stand-ins.json [^ ]+:/work/steps/si/stand-ins.json " "$fake/kubectl.log" ||
  fail "replay-mix did not put stand-ins.json into the runner's step directory"
grep -qE '^si [^ ]+ .* stand-ins\.json( |$)' "$fake/job-files-runs" || fail "replay-mix did not ship stand-ins.json with the step's files: $(cat "$fake/job-files-runs")"
FAKE_SERVED_NO_ABANDONED=stub-broker \
  run_cluster replay-mix --namespace "$ns" sn --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}" --embed-query-delays "$delays"
((RC == 0)) || fail "replay-mix with a stand-in that counts no abandoned call exited $RC: $(cat "$tmp/out")"
start=$(grep '^stub-embed-sn ' "$fake/runner-starts") || fail "replay-mix --embed-query-delays started no stub embedder"
{ [[ $start == *" -documents-latency 100ms -query-delays /work/stub-embed/sn/query-delays.txt -key-file "* ]] &&
  grep -qE -- "^-n $ns cp $delays [^ ]+:/work/stub-embed/sn/query-delays.txt " "$fake/kubectl.log"; } ||
  fail "the stub embedder does not draw from --embed-query-delays, or the file did not reach the runner: $start"
jq -e --arg sha "$(sha256sum "$delays" | cut -d' ' -f1)" '.embed.query_delays == {sha256: $sha, lines: 3}' "$run_dir/steps/sn/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name --embed-query-delays by its SHA-256 and its lines: $(jq -c .embed "$run_dir/steps/sn/stand-ins.json" 2>/dev/null)"
! grep -qF 9123456789 "$run_dir/state.json" "$run_dir/steps/sn/stand-ins.json" || fail "a record of the stub embedder holds --embed-query-delays' times"
jq -e '.secrets_broker.served == {alive: false, answered: 0, refused: 0, abandoned: 0, failed_publishes: 0} and .chat.served.alive == true' "$run_dir/steps/sn/stand-ins.json" >/dev/null ||
  fail "a stand-in that answered no abandoned count read as alive in stand-ins.json: $(jq -c '{secrets_broker, chat}' "$run_dir/steps/sn/stand-ins.json" 2>/dev/null)"
run_cluster replay-mix --namespace "$ns" se --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m --embed-sample "$embed_sample" \
  --stub-embed-documents-latency 100ms
((RC == 0)) || fail "replay-mix --embed-sample exited $RC: $(cat "$tmp/out")"
start=$(grep '^stub-embed-se ' "$fake/runner-starts") || fail "replay-mix --embed-sample started no stub embedder"
[[ $start == *" -cert-out /work/stub-embed/se/cert.pem -pair /work/stub-embed/pair.pem -sample /work/stub-embed/se/sample.json -documents-latency 100ms -key-file "* ]] ||
  fail "the stub embedder does not answer on the run's --embed-sample: $start"
grep -qE -- "^-n $ns cp $embed_sample [^ ]+:/work/stub-embed/se/sample.json " "$fake/kubectl.log" || fail "replay-mix did not put --embed-sample into the runner"
jq -e '.embed == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, Dispatch'"'"'s meaning searches", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4,
    served: {alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0}}' \
  "$run_dir/steps/se/stand-ins.json" >/dev/null || fail "the step's stand-ins.json does not name the embedder's sample: $(cat "$run_dir/steps/se/stand-ins.json" 2>/dev/null)"
for bad in "|give --embed-sample FILE, a sample of production's record of the named day, or --embed-no-record WHY" \
  "--embed-sample $embed_sample --embed-no-record none|--embed-sample and --embed-no-record were both given" \
  "--embed-no-record none --stub-embed-latency 0|--stub-embed-latency '0' is not a whole number of ms or s above 0" \
  "--embed-no-record none --stub-embed-latency 0s|--stub-embed-latency '0s' is not a whole number of ms or s above 0" \
  "--embed-no-record none|--embed-no-record needs --stub-embed-latency <duration>" \
  "--embed-sample $embed_sample --stub-embed-latency 250ms|--stub-embed-latency is the stub embedder's fallback where production's record lacks the day" \
  "--embed-no-record none --stub-embed-latency 250ms|--stub-embed-documents-latency <duration> is required" \
  "--embed-no-record none --stub-embed-latency 250ms --stub-embed-documents-latency 0s|--stub-embed-documents-latency '0s' is not a whole number of ms or s above 0" \
  "--embed-sample $embed_sample --stub-embed-documents-latency 100ms --embed-query-delays $delays|--embed-query-delays is for a stub embedder with a stated answer time (--embed-no-record), and --embed-sample was given" \
  "$no_record --embed-query-delays $delays-absent|--embed-query-delays '$delays-absent' is not a file" \
  "$no_record --embed-query-delays $delays-none|--embed-query-delays '$delays-none' holds no line of a time" \
  "$no_record --embed-query-delays $delays-title|--embed-query-delays '$delays-title' holds no line of a time" \
  "$no_record --embed-query-delays $delays-late-title|--embed-query-delays '$delays-late-title' line 2, 'pairs', is no whole number of microseconds" \
  "$no_record --embed-query-delays $delays-fraction|--embed-query-delays '$delays-fraction' line 3, '1.5', is no whole number of microseconds" \
  "$no_record --embed-query-delays $delays-negative|--embed-query-delays '$delays-negative' line 1, '-5', is no whole number of microseconds" \
  "$no_record --embed-query-delays $delays-blank|--embed-query-delays '$delays-blank' line 2, '', is no whole number of microseconds" \
  "--embed-sample $utc_sample --stub-embed-documents-latency 100ms|--embed-sample '$utc_sample' is of 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z, not of the mix's named day, 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" sx --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m ${flags[@]+"${flags[@]}"}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "replay-mix took '${bad%%|*}', or refused it otherwise than '${bad#*|}': $(tail -n 3 "$tmp/out")"
done
[ ! -d "$run_dir/steps/sx" ] || fail "a refused replay-mix made its step directory"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the stand-ins' replay-mix exited $RC: $(cat "$tmp/out")"
pass "up starts loadgen stub-chat and loadgen stub-broker in the runner, each with the run's own token by file; the copy's Dispatch calls stub-chat through the command bar's model group and Rewrite and Define's, sets none of the answerer settings the command bar's group replaced, and calls stub-broker as its secrets broker; every replay-mix starts the stub embedder; each stand-in answers on its sample, which up or replay-mix puts into the runner and each step's stand-ins.json names; a replay-mix given neither embedder flag or both, or a fallback of no time, is refused by name"
}

part_stand_ins_days() {

local sample=$tmp/chat-sample.json gateway=$tmp/gateway-sample.json broker_sample=$tmp/broker-sample.json
local embed_sample=$tmp/embed-sample.json store_sample=$tmp/file-store-sample.json utc_sample=$tmp/chat-sample-utc.json
local start stub_at scale_at serve_at bad flags
local up_base=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy --legion-sample "$legion_sample")
local up_args=("${up_base[@]}" --broker-sample "$broker_sample" "${identity_no_record[@]}" "${file_store_no_record[@]}")
stand_ins_samples
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-ins-day
run_cluster up "${up_args[@]}" "${cloudsql_args[@]}" --dispatch-commit "$commit_ok" --chat-sample "$utc_sample" --gateway-no-record "the test's gateway has none" \
  --mix "$replay_mix_file"
{ ((RC != 0)) && grep -qF -- "up: --chat-sample '$utc_sample' is of 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z, not of the mix's named day, 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z (--mix '$replay_mix_file')" "$tmp/out"; } ||
  fail "up --mix took a sample of the mix's UTC date: exit $RC: $(tail -n 3 "$tmp/out")"
no_create || fail "up created something before refusing a sample of another day than the mix's"
[ ! -f "$fake/lock.json" ] || fail "up took the lock before refusing a sample of another day than the mix's"
run_cluster up "${up_args[@]}" "${cloudsql_args[@]}" --dispatch-commit "$commit_ok" --chat-sample "$utc_sample" --gateway-no-record "the test's gateway has none"
((RC == 0)) || fail "up with a sample of the UTC date and no --mix exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
run_cluster replay-mix --namespace "$ns" sd --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF -- "replay-mix: up's --chat-sample of run $(jq -r .run "$run_dir/state.json") is of 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z, not of the mix's named day, 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z" "$tmp/out"; } ||
  fail "replay-mix took a run whose answerer's sample is of another day than the mix's: exit $RC: $(tail -n 3 "$tmp/out")"
[ ! -d "$run_dir/steps/sd" ] || fail "replay-mix made its step directory before refusing a sample of another day"
jq -n '{from: "2026-11-30T00:00:00Z", to: "2026-12-01T00:00:00Z", source: "a test", lines: 1, deliveries: [{event: "push", count: 1}]}' >"$tmp/judged-rates.json"
jq 'del(.routes[] | select(.route | endswith("/forward-merge")))' "$after_mix_file" >"$tmp/after-mix-no-github.json"
for bad in "|up's --broker-sample of run $(jq -r .run "$run_dir/state.json") is of 2026-11-30T04:00:00Z to 2026-12-01T04:00:00Z, not of the day of the judged hour that the mix names, 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z" \
  "--webhook-rates $tmp/judged-rates.json|--webhook-rates '$tmp/judged-rates.json' is of 2026-11-30T00:00:00Z to 2026-12-01T00:00:00Z, not of the mix's named day, 2026-12-02T00:00:00Z to 2026-12-03T00:00:00Z"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster replay-mix --namespace "$ns" sd --mix "$tmp/after-mix-no-github.json" --rate-multiple 11 --session-multiple 11 --mix-hour peak --duration 1m "${embed_args[@]}" ${flags[@]+"${flags[@]}"}
  { ((RC != 0)) && grep -qF -- "replay-mix: ${bad#*|}" "$tmp/out" && [ ! -d "$run_dir/steps/sd" ]; } ||
    fail "a step after the judged hour does not hold the copy's samples to the judged hour's day and its webhooks to its own mix's: exit $RC: $(tail -n 3 "$tmp/out")"
done
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the named day's refusal exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-ins-file-store-sample
run_cluster up "${up_base[@]}" "${other_stand_in_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok" --file-store-sample "$store_sample"
((RC == 0)) || fail "up --file-store-sample exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
start=$(grep '^stub-file-store ' "$fake/runner-starts") || fail "up started no loadgen stub-file-store"
[[ $start == *" -sizes /work/stub-file-store/sizes.json -sample /work/stub-file-store/sample.json" ]] ||
  fail "the file store's stand-in does not answer on the run's --file-store-sample: $start"
{ cmp -s "$store_sample" "$run_dir/tmp/file-store-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/file-store-sample.json [^ ]+:/work/stub-file-store/sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --file-store-sample into the runner: $(grep -- '/work/stub-file-store' "$fake/kubectl.log")"
jq -e '.stub_file_store.answer_time == "sample" and .stub_file_store.day == "2026-11-30" and .named_days["file-store-sample"] == "2026-11-30T04:00:00Z 2026-12-01T04:00:00Z"' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the file store's sample's answer time and day: $(jq -c '{stub_file_store, named_days}' "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up --file-store-sample exited $RC: $(cat "$tmp/out")"
reset_fake
for bad in "--file-store-sample $store_sample --file-store-no-record none|--file-store-sample and --file-store-no-record or --file-store-latency were both given" \
  "--file-store-sample $store_sample --file-store-latency 1s|--file-store-sample and --file-store-no-record or --file-store-latency were both given" \
  "--file-store-sample $tmp/no-such-store-sample.json|--file-store-sample '$tmp/no-such-store-sample.json' is not a file" \
  "|give --file-store-sample FILE"; do
  read -r -a flags <<<"${bad%%|*}"
  run_cluster up "${up_base[@]}" "${other_stand_in_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok" ${flags[@]+"${flags[@]}"}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took '${bad%%|*}', or refused it otherwise than '${bad#*|}': $(tail -n 3 "$tmp/out")"
  no_create || fail "up created something before refusing '${bad%%|*}'"
done

reset_fake
# shellcheck disable=SC2031 # this export is the calling shell's own; the subshell shellcheck ties it to is an earlier part's ( … ) group
export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-ins-fallback
run_cluster up "${up_base[@]}" "${stand_in_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with no sample exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
start=$(grep '^stub-chat ' "$fake/runner-starts") || fail "up with no sample started no loadgen stub-chat"
[[ $start == *" -cert-out /work/stub-chat/cert.pem -no-record the test's answerer has no record of the day -latency 1s -gateway-no-record the test's model gateway has no record of the day -gateway-latency 5s -token-file /work/secrets/stub-chat."* ]] ||
  fail "the stand-in given no sample does not answer after loadgen's fallbacks for --chat-no-record's and --gateway-no-record's words: $start"
start=$(grep '^stub-broker ' "$fake/runner-starts") || fail "up with no sample started no loadgen stub-broker"
[[ $start == *" -listen 0.0.0.0:8781 -no-record the test's broker has no record of the day -latency 1s -token-file /work/secrets/stub-broker."* ]] ||
  fail "the broker's stand-in given no sample does not answer after loadgen's fallback for --broker-no-record's words: $start"
jq -e '.stub_chat == {answer_time: "fallback", latency: "1s", why: "the test'"'"'s answerer has no record of the day"}
  and .stub_model_gateway == {answer_time: "fallback", latency: "5s", why: "the test'"'"'s model gateway has no record of the day"}
  and .stub_broker == {answer_time: "fallback", latency: "1s", why: "the test'"'"'s broker has no record of the day"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the fallbacks' answer times with the no-record words: $(jq -c '{stub_chat, stub_model_gateway, stub_broker}' "$run_dir/state.json")"
stub_at=$(grep -n -m1 'cat /work/stub-chat/cert.pem' "$fake/kubectl.log" | cut -d: -f1)
serve_at=$(grep -n -m1 'grep -qF loadgen stub-broker: serving' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$stub_at" ] && [ -n "$serve_at" ] && [ -n "$scale_at" ] && ((stub_at < scale_at && serve_at < scale_at)); } ||
  fail "the stand-ins were not seen serving before the copy's Dispatch started (stub-chat's certificate $stub_at, stub-broker's line $serve_at, scale $scale_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with no sample exited $RC: $(cat "$tmp/out")"
pass "up and replay-mix refuse an answerer's sample of another day than the mix's; up puts --file-store-sample into the runner, which state.json keeps, and refuses it doubled or missing; given no sample, each stand-in answers after loadgen's fallback for the no-record words, which state.json keeps, and stub-chat and stub-broker serve before the copy's Dispatch starts (stub-chat's certificate in ConfigMap stub-chat-cert, stub-broker's line that it serves)"
}

part_stand_ins_refusals() {

local sample=$tmp/chat-sample.json gateway=$tmp/gateway-sample.json big=$tmp/chat-sample-big.json bad flags
local up_base=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${identity_no_record[@]}" "${file_store_no_record[@]}")
echo '{"day": "2026-12-01", "source": "a test", "lines": ["chat"]}' >"$sample"
echo '{"day": "2026-12-01", "source": "a test", "lines": ["gateway"]}' >"$gateway"
for bad in "stub-chat|up: the answerer's stand-in did not serve within 120 s" \
  "stub-identity|up: the sign-in stand-in did not serve within 120 s" \
  "stub-broker|up: the secrets broker's stand-in did not serve within 120 s"; do
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-in-down
  FAKE_STAND_IN_DOWN=${bad%%|*} run_cluster up "${up_base[@]}" "${other_stand_in_args[@]}" --dispatch-commit "$commit_ok"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up went on past a ${bad%%|*} that never served: exit $RC: $(tail -n 3 "$tmp/out")"
  ! grep -q 'scale deployment dispatch --replicas [1-9]' "$fake/kubectl.log" || fail "up started the copy's Dispatch with a ${bad%%|*} that never served"
  run_cluster down --namespace "$ns" >/dev/null 2>&1 || true
done

head -c 1048577 /dev/zero | tr '\0' x >"$big"
for bad in "--gateway-no-record none --broker-no-record none|up: give --chat-sample FILE, a sample of production's record of the named day, or --chat-no-record WHY" \
  "--chat-no-record none --broker-no-record none|up: give --gateway-sample FILE" \
  "--chat-no-record none --gateway-no-record none|up: give --broker-sample FILE" \
  "--chat-sample $sample --chat-no-record none --gateway-no-record none --broker-no-record none|up: --chat-sample and --chat-no-record were both given" \
  "--chat-sample $tmp/no-such-sample.json --gateway-no-record none --broker-no-record none|is not a file" \
  "--chat-sample $big --gateway-no-record none --broker-no-record none|over the ConfigMap's 1 MiB" \
  "--chat-sample $sample --gateway-no-record none --broker-no-record none|loadgen stub-chat refused --chat-sample" \
  "--chat-no-record none --gateway-sample $tmp/no-such-sample.json --broker-no-record none|--gateway-sample '$tmp/no-such-sample.json' is not a file" \
  "--chat-no-record none --gateway-sample $big --broker-no-record none|--gateway-sample '$big' is 1048577 bytes, over the ConfigMap's 1 MiB" \
  "--chat-no-record none --gateway-sample $gateway --broker-no-record none|loadgen stub-chat refused --chat-no-record 'none' --gateway-sample" \
  "--chat-no-record none --gateway-no-record none --broker-sample $big|--broker-sample '$big' is 1048577 bytes, over the ConfigMap's 1 MiB" \
  "--chat-no-record no\"record --gateway-no-record none --broker-no-record none|up: --chat-no-record 'no\"record' holds a quote, a backslash, |, & or a control character, or is over 200 characters" \
  "--chat-no-record none --gateway-no-record none --broker-no-record none --merge-window-no-record none|only for a run that names the GitHub fake"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  FAKE_LOADGEN_FAIL=stub-chat run_cluster up "${up_base[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
  [ ! -f "$fake/lock.json" ] || fail "up refused ${bad%%|*} after it took the lock"
done
pass "a stand-in that never serves stops up before the copy's Dispatch starts; a stand-in given neither a sample nor the no-record words, or both, a sample that is no file, over 1 MiB or refused by loadgen, words a manifest cannot carry, and a merge window's flags beside no fake are refused by name before the lock"
}

# copy_dispatch_applied: the line of applies-ok.log that first places an object of the copy's
# Dispatch. dispatch-listener is the run's own listener, which no person signs in to.
copy_dispatch_applied() {
  awk '{ for (i = 1; i <= NF; i++) if ($i ~ /^(Service|Deployment)\/dispatch(-[^ ]+)?$/ && $i !~ /\/dispatch-listener$/) { print NR; exit } }' "$fake/applies-ok.log" 2>/dev/null || true
}

part_sign_in() {

local sample=$tmp/identity-sample.json big=$tmp/identity-sample-big.json start secret dispatch runner_doc want stub_at dispatch_at scale_at aliased bad flags
local up_args=(--namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${other_stand_in_args[@]}" "${file_store_no_record[@]}")
printf '%s\n' '{"day": "2026-12-01", "source": "Cloud Logging, Dispatch'"'"'s container", "lines": [' \
  '"time=2026-12-01T10:00:00Z level=INFO msg=\"dispatch: request\" method=GET route=/auth/callback path=/auth/callback caller_kind=user caller=a@example.com status=302 elapsed_ms=300 bytes=0"]}' >"$sample"
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sign-in
run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" --identity-sample "$sample"
((RC == 0)) || fail "up with --identity-sample exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
start=$(grep '^stub-identity ' "$fake/runner-starts") || fail "up started no loadgen stub-identity in the runner"
[[ $start == *"/work/loadgen stub-identity -listen 0.0.0.0:8445 -host stub-identity.$ns.svc -host 127.0.0.1 -client-id dispatch-copy -domain example.com -cert-out /work/stub-identity/cert.pem -sample /work/stub-identity/sample.json -client-secret-file /work/secrets/stub-identity."*"/sign-in-client-secret"* ]] ||
  fail "the sign-in stand-in is not loadgen stub-identity on the run's sample, for the copy's client and domain, with its secret by file: $start"
secret=$(jq -r .secrets.sign_in_client_secret "$run_dir/state.json")
[[ $secret =~ ^[0-9a-f]{64}$ ]] || fail "state.json holds no throwaway sign-in client secret: $secret"
grep -qE "^stub-identity sign-in-client-secret 600 700 $secret\$" "$fake/runner-credentials" ||
  fail "the stand-in read no client secret of mode 600 in a directory of mode 700 holding the run's: $(grep stub-identity "$fake/runner-credentials")"
{ cmp -s "$sample" "$run_dir/tmp/identity-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/identity-sample.json [^ ]+:/work/stub-identity/sample.json " "$fake/kubectl.log"; } ||
  fail "up did not put the run's --identity-sample into the runner: $(grep -- '/work/stub-identity' "$fake/kubectl.log")"
jq -e '.stub_identity == {answer_time: "sample", day: "2026-12-01", source: "Cloud Logging, Dispatch'"'"'s container", answers: 1, p50_seconds: 1.2, p95_seconds: 3.4}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep loadgen stub-identity -describe's answer time of the sample: $(jq -c .stub_identity "$run_dir/state.json")"
selects "$(doc_of Service stub-identity)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$(jq -r .run "$run_dir/state.json")")" ||
  fail "the Service stub-identity does not select the runner pod: $(doc_of Service stub-identity)"
{ grep -qzF $'      port: 443\n      targetPort: 8445\n' <<<"$(doc_of Service stub-identity)" &&
  grep -qzF $'      port: 8445\n      targetPort: 8445\n' <<<"$(doc_of Service stub-identity)"; } ||
  fail "the Service stub-identity does not serve 443 and 8445 on the stand-in's 8445: $(doc_of Service stub-identity)"
jq -e '.sign_in_issuer_ip == "10.96.0.77"' "$run_dir/state.json" >/dev/null || fail "state.json does not keep Service stub-identity's cluster IP: $(jq -c .sign_in_issuer_ip "$run_dir/state.json")"
dispatch=$(doc_of Deployment dispatch)
grep -qzF $'      hostAliases:\n        - ip: "10.96.0.77"\n          hostnames: [accounts.google.com]\n' <<<"$dispatch" ||
  fail "the copy's Dispatch pods do not resolve accounts.google.com to the stand-in's cluster IP: $(grep -A2 hostAliases <<<"$dispatch")"
aliased=$(awk '/^---$/ { if (a && !(d && k)) print n; a = d = k = 0; n = ""; next } /^kind: Deployment$/ { k = 1 } /^  name: / && n == "" { n = $2 }
  /- name: envoy-dispatch$/ { d = 1 } /^ *hostnames: \[accounts\.google\.com\]$/ { a = 1 } END { if (a && !(d && k)) print n }' "$fake/applied.yaml" "$fake/created.yaml" "$fake/jobs.yaml" 2>/dev/null || true)
[ -z "$aliased" ] || fail "objects other than the Dispatch Deployments resolve accounts.google.com: $aliased"
for want in '- name: DISPATCH_SIGNIN_ISSUER|  value: https://accounts.google.com' '- name: DISPATCH_SIGNIN_CLIENT_ID|  value: dispatch-copy' \
  '- name: DISPATCH_SIGNIN_DOMAIN|  value: example.com' '- name: SSL_CERT_DIR|  value: /var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not sign people in with ${want%%|*} ${want#*|}: $(grep -A1 -E 'DISPATCH_SIGNIN|SSL_CERT' <<<"$dispatch")"
done
grep -A4 -- '- name: DISPATCH_SIGNIN_CLIENT_SECRET' <<<"$dispatch" | grep -q 'key: SIGN_IN_CLIENT_SECRET' ||
  fail "the copy's Dispatch does not read its sign-in client secret from the run's Secret"
! grep -qE 'DISPATCH_IDENTITY' <<<"$dispatch" || fail "the copy's Dispatch still names a person from a header: $(grep -A1 DISPATCH_IDENTITY <<<"$dispatch")"
grep -qxF "  SIGN_IN_CLIENT_SECRET: $secret" <<<"$(doc_of Secret dispatch-credentials)" ||
  fail "the run's Secret does not hold state.json's sign-in client secret"
! grep -qF -- "$secret" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the sign-in client secret is on a recorded command line or in the output"
{ grep -A2 -- '- name: stub-identity-cert' <<<"$dispatch" | grep -q 'mountPath: /var/run/stub-identity' &&
  grep -qF '"name": "stub-identity-cert"' "$fake/applied.yaml" && grep -qF 'aWRlbnRpdHk=' "$fake/applied.yaml"; } ||
  fail "the stand-in's certificate did not go into ConfigMap stub-identity-cert, mounted where SSL_CERT_DIR names"
runner_doc=$(doc_of Job runner "$fake/created.yaml")
for want in "- name: LOADTEST_SIGN_IN_ISSUER|  value: https://127.0.0.1:8445" '- name: LOADTEST_SIGN_IN_ROOTS|  value: /work/stub-identity/cert.pem'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$runner_doc" | grep -qxF -- "            ${want#*|}" ||
    fail "the runner does not sign its people in with ${want%%|*} ${want#*|}: $(grep -A1 LOADTEST_SIGN_IN <<<"$runner_doc")"
done
stub_at=$(awk '{ for (i = 1; i <= NF; i++) if ($i == "Service/stub-identity") { print NR; exit } }' "$fake/applies-ok.log")
dispatch_at=$(copy_dispatch_applied)
{ [ -n "$stub_at" ] && [ -n "$dispatch_at" ] && ((stub_at < dispatch_at)); } ||
  fail "up applied a Dispatch object before a separate apply of Service stub-identity: $(cat "$fake/applies-ok.log")"
stub_at=$(grep -n -m1 'cat /work/stub-identity/cert.pem' "$fake/kubectl.log" | cut -d: -f1)
scale_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$stub_at" ] && [ -n "$scale_at" ] && ((stub_at < scale_at)); } ||
  fail "the sign-in stand-in's certificate was not read before the copy's Dispatch started (certificate $stub_at, scale $scale_at)"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with --identity-sample exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sign-in-fallback
run_cluster up "${up_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with --identity-no-record exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
[[ $(grep '^stub-identity ' "$fake/runner-starts") == *" -cert-out /work/stub-identity/cert.pem -no-record the test's sign-in has no record of the day -latency 1s -client-secret-file "* ]] ||
  fail "the sign-in stand-in given --identity-no-record does not answer after loadgen's fallback for its words: $(grep '^stub-identity ' "$fake/runner-starts")"
jq -e '.stub_identity == {answer_time: "fallback", latency: "1s", why: "the test'"'"'s sign-in has no record of the day"}' "$run_dir/state.json" >/dev/null ||
  fail "state.json does not keep the sign-in stand-in's fallback: $(jq -c .stub_identity "$run_dir/state.json")"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with --identity-no-record exited $RC: $(cat "$tmp/out")"

head -c 1048577 /dev/zero | tr '\0' x >"$big"
for bad in "|give --identity-sample FILE, a sample of production's record of the named day, or --identity-no-record WHY" \
  "--identity-sample $sample --identity-no-record none|--identity-sample and --identity-no-record were both given" \
  "--identity-sample $big|--identity-sample '$big' is 1048577 bytes, over the ConfigMap's 1 MiB" "--identity-sample $sample|loadgen stub-identity refused --identity-sample"; do
  reset_fake
  read -r -a flags <<<"${bad%%|*}"
  FAKE_LOADGEN_FAIL=stub-identity run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" ${flags[@]+"${flags[@]}"}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
  [ ! -f "$fake/lock.json" ] || fail "up refused ${bad%%|*} after it took the lock"
done
reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-sign-in-no-ip
FAKE_STUB_IDENTITY_IP=None run_cluster up "${up_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok"
{ ((RC != 0)) && grep -qF "Service stub-identity has no cluster IP the Dispatch pods can resolve accounts.google.com to: 'None'" "$tmp/out"; } ||
  fail "up went on, or stopped otherwise, with Service stub-identity holding no cluster IP: exit $RC: $(tail -n 3 "$tmp/out")"
[ -z "$(copy_dispatch_applied)" ] || fail "up rendered the copy's Dispatch with no cluster IP for Google's host"
pass "up places Service stub-identity before any Dispatch render and keeps its cluster IP, which each Dispatch Deployment's pods alone resolve accounts.google.com to; it starts loadgen stub-identity in the runner for the copy's client and domain with the run's client secret by file, before the copy's Dispatch, its certificate in ConfigMap stub-identity-cert beside stub-chat's in SSL_CERT_DIR; the copy's Dispatch takes production's DISPATCH_SIGNIN_* settings and no header identity, the runner signs its people in through the stand-in, the stand-in answers on --identity-sample or, with --identity-no-record, after loadgen's fallback for its words; neither or both, a sample over 1 MiB or refused by loadgen, and a Service with no cluster IP, are refused"
}

part_stand_ins_legion_file_store() {

local start state account tokens dispatch want rewrite_at legion_at bg_at served_at run_at other bad flags big=$tmp/legion-sample-big.json
replay_mix_setup "$tmp/root-stand-ins-legion"
state=$run_dir/state.json
start=$(grep '^stub-file-store ' "$fake/runner-starts") || fail "up started no loadgen stub-file-store in the runner"
[[ $start == *"/work/loadgen stub-file-store -listen 0.0.0.0:8446 -host storage.$ns.svc.cluster.local -cert-out /work/stub-file-store/cert.pem -bucket dispatch-copy-files -account dispatch-copy@loadtest.invalid -sizes /work/stub-file-store/sizes.json -no-record $file_store_why -latency 1s" ]] ||
  fail "the file store's stand-in is not loadgen stub-file-store on the run's bucket, account, sizes and stated fallback: $start"
jq -e --arg w "$file_store_why" '.stub_file_store == {answer_time: "fallback", latency: "1s", why: $w}' "$state" >/dev/null ||
  fail "state.json does not keep the file store's stated fallback: $(jq -c .stub_file_store "$state")"
account=$(jq -c .secrets.file_store_account "$state")
jq -e --arg u "$ns.svc.cluster.local" '.type == "service_account" and .client_email == "dispatch-copy@loadtest.invalid" and .universe_domain == $u
  and (.private_key | startswith("-----BEGIN" + " PRIVATE KEY-----"))' <<<"$account" >/dev/null ||
  fail "state.json holds no throwaway service account of the copy's universe: $(jq -c 'del(.private_key)' <<<"$account")"
grep -qF "\"account.json\": \"$(jq -r 'tojson | @base64' <<<"$account")\"" "$fake/applied.yaml" ||
  fail "Secret stub-file-store-account does not hold state.json's service account"
! grep -qF 'PRIVATE KEY' "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "the service account's key is on a recorded command line or in the output"
{ grep -qF '"name": "stub-file-store-cert"' "$fake/applied.yaml" && grep -qF 'c3RvcmU=' "$fake/applied.yaml"; } ||
  fail "the file store's stand-in's certificate did not go into ConfigMap stub-file-store-cert"
selects "$(doc_of Service storage)" "$(printf '  template:\n    metadata:\n      labels:\n        dispatch-loadtest/run: %s\n        dispatch-loadtest/role: runner\n' "$run")" ||
  fail "the Service storage does not select the runner pod: $(doc_of Service storage)"
jq -e '.stub_legion == {answer_time: "sample", day: "2026-11-30", source: "Cloud Logging, Dispatch'"'"'s container", answers: 2, p50_seconds: 1.2, p95_seconds: 2.4}
  and ([.stub_legion_projects[].project] == ["LGA", "LGB"])' "$state" >/dev/null ||
  fail "state.json does not keep loadgen stub-legion -describe's answer time and projects: $(jq -c '{stub_legion, stub_legion_projects}' "$state")"
tokens=$(jq -c .secrets.stub_legion_tokens "$state")
jq -e '(keys == ["LGA", "LGB"]) and (map_values(test("^[0-9a-f]{64}$")) | all) and (.LGA != .LGB)' <<<"$tokens" >/dev/null ||
  fail "state.json holds no throwaway bearer of its own for each project of the sample: $tokens"
grep -qF "\"LGA\": \"$(jq -r '.LGA | @base64' <<<"$tokens")\"" "$fake/applied.yaml" ||
  fail "Secret stub-legion-tokens does not hold the run's bearer of each project"
! grep -qF -- "$(jq -r .LGA <<<"$tokens")" "$fake/kubectl-calls.log" "$tmp/out" 2>/dev/null || fail "a Legion bearer is on a recorded command line or in the output"
dispatch=$(doc_of Deployment dispatch)
for want in '- name: DISPATCH_FILE_STORE_BUCKET|  value: gs://dispatch-copy-files' "- name: GOOGLE_CLOUD_UNIVERSE_DOMAIN|  value: $ns.svc.cluster.local" \
  '- name: GOOGLE_APPLICATION_CREDENTIALS|  value: /var/run/secrets/stub-file-store/account.json' \
  '- name: SSL_CERT_DIR|  value: /var/run/stub-chat:/var/run/stub-identity:/var/run/stub-file-store' '- name: DISPATCH_LEGION_STATE_TOKEN_DIR|  value: /var/run/secrets/legion-state'; do
  grep -A1 -xF -- "            ${want%%|*}" <<<"$dispatch" | grep -qxF -- "            ${want#*|}" ||
    fail "the copy's Dispatch does not reach the stand-ins with ${want%%|*} ${want#*|}"
done
grep -qxF "            - {name: DISPATCH_LEGION_STATE_TOKEN_URLS, value: \"LGA=http://stub-legion.$ns.svc:8782,LGB=http://stub-legion.$ns.svc:8782\"}" <<<"$dispatch" ||
  fail "the copy's Dispatch binds no project's bearer to the Legion stand-in: $(grep LEGION <<<"$dispatch")"

run_cluster replay-mix --namespace "$ns" lf --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix exited $RC: $(cat "$tmp/out")"
grep -qE '^file-store-rewrite-lf .*/work/loadgen file-store-rewrite -pg-file /work/secrets/[^ ]+/pg-url -sizes-out /work/stub-file-store/sizes.json' "$fake/runner-starts" ||
  fail "replay-mix ran no loadgen file-store-rewrite on the copy's DSN into the stand-in's sizes: $(grep file-store-rewrite "$fake/runner-starts")"
start=$(grep '^stub-legion-lf ' "$fake/runner-starts") || fail "replay-mix started no loadgen stub-legion"
[[ $start == *"/work/loadgen stub-legion -listen 0.0.0.0:8782 -sample /work/stub-legion/sample.json -token-file /work/secrets/stub-legion-lf."*"/stub-legion-tokens -nats nats://nats.$ns.svc:4222 -multiple 10 -dispatch-url http://dispatch.$ns.svc:8766" ]] ||
  fail "the Legion stand-in is not loadgen stub-legion on the sample, the run's bearers by file, the copy's NATS and the run's multiple: $start"
grep -qxF "stub-legion-lf stub-legion-tokens 600 700 $tokens" "$fake/runner-credentials" ||
  fail "the Legion stand-in read no file of mode 600 in a directory of mode 700 holding the run's bearers: $(grep stub-legion "$fake/runner-credentials")"
{ cmp -s "$legion_sample" "$run_dir/tmp/legion-sample.json" && grep -qE -- "^-n $ns cp $run_dir/tmp/legion-sample.json [^ ]+:/work/stub-legion/sample.json " "$fake/kubectl.log"; } ||
  fail "replay-mix did not put the run's --legion-sample into the runner"
grep -qF "/work/loadgen legion-settings -dispatch-url http://dispatch.$ns.svc:8766 -state-url http://stub-legion.$ns.svc:8782 -person loadgen-legion -projects LGA,LGB" "$fake/legion-settings-runs" ||
  fail "replay-mix did not name the Legion stand-in in each project's Legion setting through loadgen legion-settings: $(cat "$fake/legion-settings-runs" 2>/dev/null)"
rewrite_at=$(rline 'file-store-rewrite -pg-file') legion_at=$(rline 'stub-legion -listen') settings_at=$(rline 'loadgen legion-settings') bg_at=$(rline 'background -phase start')
served_at=$(rline "storage.$ns.svc.cluster.local/loadgen/served") run_at=$(rline 'run -source mix')
{ [ -n "$rewrite_at" ] && [ -n "$legion_at" ] && [ -n "$settings_at" ] && [ -n "$bg_at" ] && [ -n "$served_at" ] && [ -n "$run_at" ] &&
  ((rewrite_at < legion_at && legion_at < settings_at && settings_at < bg_at && bg_at < served_at && served_at < run_at)); } ||
  fail "replay-mix's order is not the rewrite, the Legion stand-in, its settings, the first count, the served read and the run (lines $rewrite_at $legion_at $settings_at $bg_at $served_at $run_at)"
(($(grep -c "storage.$ns.svc.cluster.local/loadgen/served" "$fake/kubectl.log") == 2)) || fail "replay-mix did not read what the file store served once before and once after the run"
start=$(grep '^replay-mix-lf ' "$fake/runner-starts") || fail "replay-mix started no loadgen run"
[[ $start == *" -stand-ins chat=https://127.0.0.1:8444,model_gateway=https://127.0.0.1:8444,identity=https://127.0.0.1:8445,secrets_broker=http://127.0.0.1:8781,file_store=https://127.0.0.1:8446,"*"legion=http://127.0.0.1:8782 "* ]] ||
  fail "the run was not told to read what each stand-in had served as its window opens: $start"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh
  source "$cluster"
  NS=$ns
  set_run "$run"
  jq '.github_fake.merge_window = {} | .stub_embed.answer_time = "fallback" | .session_list = {}' "$state" >"$tmp/every-stand-in.json"
  P=own7- STATE=$tmp/every-stand-in.json
  stand_in_flag every
  [ "$(tr , '\n' <<<"${STAND_IN_FLAG[1]}" | wc -l)" = 10 ] || fail "the run is not told of each of the ten stand-ins: ${STAND_IN_FLAG[*]}"
  other=$(tr , '\n' <<<"${STAND_IN_FLAG[1]}" | grep -vE "^[a-z_]+=https?://(127\.0\.0\.1|own7-[-a-z0-9]+\.$ns\.svc):[0-9]+$" || true)
  [ -z "$other" ] || fail "own7's runner reads a stand-in at a host that is neither its own pod nor of its run: $other"
)
grep -qx 'stub-legion-lf' "$fake/runner-stops" || fail "replay-mix did not stop the Legion stand-in: $(cat "$fake/runner-stops" 2>/dev/null)"
jq -e --slurpfile st "$state" '.legion == $st[0].stub_legion + {served: {alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0}}
  and .file_store == $st[0].stub_file_store + {served: {alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0}}
  and .chat.served == {alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0}' "$run_dir/steps/lf/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not name the Legion and file store stand-ins and what each served: $(cat "$run_dir/steps/lf/stand-ins.json")"

FAKE_SERVED_REFUSED=2 FAKE_SERVED_DOWN=stub-chat FAKE_SERVED_DOWN_AT_START=stub-broker run_cluster replay-mix --namespace "$ns" lg --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "replay-mix with a stand-in not reached exited $RC: $(cat "$tmp/out")"
jq -e '.file_store.served == {alive: true, answered: 10, refused: 2, abandoned: 0, failed_publishes: 0} and .chat.served == {alive: false, answered: 0, refused: 0, abandoned: 0, failed_publishes: 0}
  and .model_gateway.served == {alive: false, answered: 0, refused: 0, abandoned: 0, failed_publishes: 0}
  and .secrets_broker.served == {alive: false, answered: 0, refused: 0, abandoned: 0, failed_publishes: 0,
    from_before_warmup: {alive: true, answered: 10, refused: 0, abandoned: 0, failed_publishes: 0}}' "$run_dir/steps/lg/stand-ins.json" >/dev/null ||
  fail "the step's stand-ins.json does not count the file store's refusals, mark the stand-in it could not reach and keep the counts since before the warm-up of the one with no count as the window opened: $(cat "$run_dir/steps/lg/stand-ins.json")"
FAKE_LEGION_SETTINGS_FAIL=1 run_cluster replay-mix --namespace "$ns" lh --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'loadgen legion-settings did not name the Legion daemons'"'"' stand-in in each project'"'"'s Legion setting' "$tmp/out"; } ||
  fail "replay-mix went on past a refused Legion setting: exit $RC: $(tail -n 3 "$tmp/out")"
! grep -q '^replay-mix-lh ' "$fake/runner-starts" || fail "replay-mix ran the window after a refused Legion setting"
FAKE_RC_FAIL_JOB=file-store-rewrite-li run_cluster replay-mix --namespace "$ns" li --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'loadgen file-store-rewrite ended with 1' "$tmp/out"; } || fail "replay-mix went on past a failed file-store-rewrite: exit $RC"
! grep -q '^replay-mix-li ' "$fake/runner-starts" || fail "replay-mix ran the window after a failed file-store-rewrite"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after the stand-ins' replay-mix exited $RC: $(cat "$tmp/out")"

reset_fake
export LOADTEST_CLUSTER_ROOT=$tmp/root-stand-ins-no-legion
run_cluster up --namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${stand_in_args[@]}" --dispatch-commit "$commit_ok"
((RC == 0)) || fail "up with no --legion-sample exited $RC: $(cat "$tmp/out")"
run_dir=$LOADTEST_CLUSTER_ROOT/$(jq -r .data.run "$fake/lock.json")
start=$(grep -n -m1 'cat /work/stub-file-store/cert.pem' "$fake/kubectl.log" | cut -d: -f1)
run_at=$(grep -n -m1 'scale deployment dispatch --replicas 1' "$fake/kubectl.log" | cut -d: -f1)
{ [ -n "$start" ] && [ -n "$run_at" ] && ((start < run_at)); } ||
  fail "the file store's certificate was not read before the copy's Dispatch started (certificate $start, scale $run_at)"
jq -e '.stub_legion == null and .secrets.stub_legion_tokens == null' "$run_dir/state.json" >/dev/null || fail "up with no --legion-sample recorded a Legion stand-in"
! grep -qF '"name": "stub-legion-tokens"' "$fake/applied.yaml" || fail "up with no --legion-sample applied Secret stub-legion-tokens"
! grep -qF DISPATCH_LEGION_STATE_TOKEN_URLS <<<"$(doc_of Deployment dispatch)" || fail "up with no --legion-sample bound a Legion bearer"
bg_at=$(wc -l <"$fake/kubectl.log")
run_cluster replay-mix --namespace "$ns" ln --mix "$replay_mix_file" --rate-multiple 1 --session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'was brought up with no --legion-sample' "$tmp/out"; } || fail "replay-mix ran on a run with no --legion-sample: exit $RC"
! awk -v b="$bg_at" 'NR > b' "$fake/kubectl.log" | grep -qE "^-n $ns (create|apply|scale) " || fail "replay-mix changed the copy before refusing a run with no --legion-sample"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down after up with no --legion-sample exited $RC: $(cat "$tmp/out")"

head -c 1048577 /dev/zero | tr '\0' x >"$big"
for bad in "--file-store-no-record|give --file-store-sample FILE" "--file-store-latency 0|--file-store-latency '0' is not a time above 0" \
  "--legion-sample $big|--legion-sample '$big' is 1048577 bytes" "--legion-sample $tmp/no-such-sample.json|--legion-sample '$tmp/no-such-sample.json' is not a file"; do
  reset_fake
  if [ "${bad%%|*}" = --file-store-no-record ]; then
    run_cluster up "${up_args[@]:0:8}" "${other_stand_in_args[@]}" "${identity_no_record[@]}" --dispatch-commit "$commit_ok"
  else
    read -r -a flags <<<"${bad%%|*}"
    run_cluster up "${up_args[@]:0:8}" "${stand_in_args[@]}" --dispatch-commit "$commit_ok" "${flags[@]}"
  fi
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out"; } || fail "up took ${bad%%|*}, or refused it otherwise than '${bad#*|}': exit $RC: $(tail -n 3 "$tmp/out")"
  [ ! -f "$fake/lock.json" ] || fail "up refused ${bad%%|*} after it took the lock"
done
reset_fake
run_cluster tenfold --namespace "$ns" --storage-class premium-rwo --pg-major 18 --production-repo example/deploy "${stand_in_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}" "${copy_args[@]}" \
  --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 1 --mix-hour peak --duration 2m --name tf "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'tenfold: --legion-sample FILE is required' "$tmp/out"; } || fail "tenfold took a run with no --legion-sample: exit $RC"
no_create || fail "tenfold created something before refusing a run with no --legion-sample"
pass "up starts loadgen stub-file-store in the runner on every run before the copy's Dispatch, on its stated fallback, with a throwaway service account of the copy's own universe and its certificate in their objects, and every Dispatch render reaches it; with --legion-sample it keeps a bearer of each project, bound to the Legion stand-in alone; replay-mix rewrites the versions whose rows hold no bytes, starts loadgen stub-legion on the sample and the run's bearers at its multiple, names it in each project's Legion setting as a signed-in person (loadgen legion-settings) before the window's first count, reads what every stand-in served before and after the run into stand-ins.json (refusals counted, a stand-in not reached alive false), stops the Legion stand-in, stops on a refused setting and on a failed rewrite, and is refused on a run with no --legion-sample; up and tenfold refuse a missing or bad flag before anything is taken"
}

part_session_list() {
local start applied_at scale_at reuse_file=$tmp/session-list-copy.json kept=$tmp/session-list-kept.json
replay_mix_setup "$tmp/root-session-list"
dispatch_calls() { grep -A1 -- '- name: ENVOY_URL$' <<<"$(doc_of Deployment dispatch)" | grep -qF "http://$1.$ns.svc:9020"; }
embedder_runs() {
  jq '.stub_embed_job = "stub-embed-seed"' "$run_dir/state.json" >"$run_dir/state.json.new" && mv -- "$run_dir/state.json.new" "$run_dir/state.json"
}
run_cluster replay-mix --namespace "$ns" plain --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 10 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "plain replay failed: $(cat "$tmp/out")"
dispatch_calls dispatch-listener || fail "a replay that registers all sessions does not call Dispatch's own listener"
! grep -q '^session-list-' "$fake/runner-starts" || fail "a replay that registers all sessions started the front"
run_cluster replay-mix --namespace "$ns" padded --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 10 --registered-session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "padded replay failed: $(cat "$tmp/out")"
dispatch_calls session-list || fail "Dispatch does not call session-list"
start=$(grep '^session-list-padded ' "$fake/runner-starts") || fail "the front was not started"
[[ $start == *" -upstream http://dispatch-listener.$ns.svc:9020 -sessions /work/steps/padded/roster-sessions.json"* && $start != *" -upstream http://listener.$ns.svc:9020 "* ]] ||
  fail "the front does not call Dispatch's own listener with the shared ids: $start"
start=$(grep '^replay-mix-padded ' "$fake/runner-starts") || fail "the driver was not started"
[[ $start == *" -roster-sessions /work/steps/padded/roster-sessions.json "* && $start == *" -listener http://listener.$ns.svc:9020 "* ]] ||
  fail "the driver does not keep the real listener and the front's id file: $start"
jq -e '.session_list | .answer_time == "listener" and .served.alive == true and .served.answered > 0
  and (.sessions | .registered == 2289 and .added == 20601 and .added_without_events == 20165 and .added_registry_live == true and .traffic.writes.registered_sender == 17 and .traffic.writes.daemon_writes == 3 and (has("ids") | not) and (has("registered_ids") | not))' \
  "$run_dir/steps/padded/stand-ins.json" >/dev/null ||
  fail "stand-ins.json does not state the population, shortfall, registry lookup, write classes and what the front served: $(jq -c .session_list "$run_dir/steps/padded/stand-ins.json")"

jq -n '{schema: 1, copy_id: "copy-20261201T040000Z-m10", finished_at: "2026-12-01T05:00:00Z"}' >"$reuse_file"
base=$(wc -l <"$fake/kubectl.log")
run_cluster start --namespace "$ns" --reuse-copy "$reuse_file" --private-projects none --public-projects "$public_projects"
((RC == 0)) || fail "start after a window behind session-list exited $RC: $(cat "$tmp/out")"
applied_at=$(awk -v b="$base" 'NR > b && / apply / { n = NR } END { print n }' "$fake/kubectl.log") scale_at=$(rline 'scale deployment dispatch --replicas 1')
{ dispatch_calls dispatch-listener && [ -n "$applied_at" ] && [ -n "$scale_at" ] && ((applied_at < scale_at)); } ||
  fail "a start between windows does not put Dispatch back on its own listener before it scales it up (apply ${applied_at:-none}, scale ${scale_at:-none})"
jq -e '.session_list == null and .session_list_job == "session-list-padded"' "$run_dir/state.json" >/dev/null ||
  fail "a start between windows does not drop the session list, or loses the job whose port the next front needs: $(jq -c '{session_list, session_list_job}' "$run_dir/state.json")"

embedder_runs
FAKE_SESSION_REGISTRY_FAIL=1 run_cluster replay-mix --namespace "$ns" again --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 10 --registered-session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "a padded replay beside a running embedder failed: $(cat "$tmp/out")"
dispatch_calls session-list || fail "a replay whose embedder already runs did not roll Dispatch to session-list"
grep -qxF session-list-padded "$fake/runner-stops" || fail "a second front started while the first held its port: $(cat "$fake/runner-stops")"
jq -e '.session_list.sessions.added_registry_live == false' "$run_dir/steps/again/stand-ins.json" >/dev/null ||
  fail "stand-ins.json does not say that no added session was read live: $(jq -c .session_list "$run_dir/steps/again/stand-ins.json")"
embedder_runs
run_cluster replay-mix --namespace "$ns" all --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 10 --mix-hour day --duration 1m "${embed_args[@]}"
((RC == 0)) || fail "a replay of all sessions after a padded one failed: $(cat "$tmp/out")"
{ dispatch_calls dispatch-listener && jq -e 'has("session_list") | not' "$run_dir/steps/all/stand-ins.json" >/dev/null; } ||
  fail "a replay that registers all sessions keeps the front of the replay before it: $(jq -c .session_list "$run_dir/steps/all/stand-ins.json")"

FAKE_STAND_IN_DOWN=session-list run_cluster replay-mix --namespace "$ns" down --mix "$replay_mix_file" --rate-multiple 10 --session-multiple 10 --registered-session-multiple 1 --mix-hour day --duration 1m "${embed_args[@]}"
{ ((RC != 0)) && grep -qF 'replay-mix down: the session-list stand-in did not serve within' "$tmp/out" && ! grep -q '^replay-mix-down ' "$fake/runner-starts"; } ||
  fail "a replay went on past a front that never served: exit $RC: $(tail -n 3 "$tmp/out")"
jq -e '.session_list_job == "session-list-down"' "$run_dir/state.json" >/dev/null || fail "state.json does not name the front that never served, so the next one cannot stop it"
run_cluster down --namespace "$ns"
((RC == 0)) || fail "down failed: $(cat "$tmp/out")"

mkdir -p "$tmp/root-session-list-kept"
echo '{}' >"$tmp/root-session-list-kept/state.json"
(
  # shellcheck source=packages/envoy/loadtest/cluster/cluster.sh disable=SC1091
  source "$cluster"
  # shellcheck disable=SC2034 # the sourced cluster.sh reads them
  CMD=tenfold NS=$ns LOADTEST_TENFOLD_STEP=window RUN_DIR=$tmp/root-session-list-kept STATE=$tmp/root-session-list-kept/state.json OPT=() MIX_CHANGES=()
  # shellcheck disable=SC2329 # session_list_start calls each by name
  {
    copy_is_ours() { :; }
    copy_detached() { :; }
    apply_manifest() { :; }
    runner_start() { :; }
    runner_exec() { echo '{"registered": 1, "added": 2, "ids": ["a", "b"]}'; }
    run_state_keep() { cp -- "$STATE" "$kept"; }
    stand_in_wait() { [ -s "$kept" ] || die "the kept state does not name the front before it serves"; }
  }
  session_list_start held /work/steps/held/mix.json 12.5 peak fewer
) || fail "a held run's front started before the state that a take-over reads named it"
jq -e '.session_list.sessions.added == 2 and .session_list_job == "session-list-held"' "$kept" >/dev/null ||
  fail "the kept state of a held run does not name the front that Dispatch calls: $(cat "$kept")"
pass "a smaller registered population puts Dispatch behind session-list, whose upstream is dispatch-listener, and keeps the driver on the sessions' listener with the same added ids, also where the embedder already runs; registering all calls dispatch-listener directly; a start between windows puts Dispatch back on dispatch-listener before it scales up; a new front first stops the one before it, one that never serves stops the replay, and a held run keeps the front's name for a take-over"
}
