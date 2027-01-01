# shellcheck shell=bash

STUB_EMBED_PORT=8443
STUB_EMBED_DEPLOYMENT=embed-v-4-0
COPY_VECTORS_SECONDS=1900
STUB_EMBED_CERT_TRIES=40
MERGE_WINDOW_REPOS_PRODUCTION=(cybermonklabs/legion theorem-labs/agent-infra)
MERGE_BOT_MODES_COPY=(cybermonklabs/legion=print)
MERGE_BOT_GROUP_SIZES_PRODUCTION=(cybermonklabs/legion=8)
MERGE_GROUP_CANCELS_PRODUCTION=(cybermonklabs/legion/ci.yaml)
STUB_CHAT_PORT=8444
STUB_CHAT_CERT_TRIES=40
STUB_IDENTITY_PORT=8445
SIGN_IN_CLIENT_ID=dispatch-copy
SIGN_IN_DOMAIN=example.com
STUB_IDENTITY_DIR=/work/stub-identity
STUB_BROKER_PORT=8781
STUB_BROKER_TRIES=40
STUB_LEGION_DIR=/work/stub-legion
STUB_LEGION_TRIES=40
STUB_LEGION_ACTOR='loadgen-legion'
STUB_FILE_STORE_PORT=8446
STUB_FILE_STORE_BUCKET=dispatch-copy-files
STUB_FILE_STORE_CERT_TRIES=40
STUB_FILE_STORE_DIR=/work/stub-file-store
STAND_IN_SERVED_ROUTE=/loadgen/served

GITHUB_FAKE_LATENCY="" GITHUB_FAKE_IMAGE="" GITHUB_FAKE_GRAPHQL_COSTS=""
github_fake_opts() {
  GITHUB_FAKE_LATENCY=${OPT[github-fake]:-} GITHUB_FAKE_IMAGE=${OPT[github-fake-image]:-}
  GITHUB_FAKE_GRAPHQL_COSTS=${OPT[github-fake-graphql-costs]:-}
  if [ -z "$GITHUB_FAKE_LATENCY" ]; then
    [ -z "$GITHUB_FAKE_IMAGE" ] ||
      die "up: --github-fake-image is only for a run that names the GitHub fake (--github-fake sample|0)"
    [ -z "${OPT[github-fake-graphql-costs]+set}" ] ||
      die "up: --github-fake-graphql-costs is only for a run that names the GitHub fake (--github-fake sample|0)"
    return 0
  fi
  valid latency "$GITHUB_FAKE_LATENCY" || die "up: --github-fake '$GITHUB_FAKE_LATENCY' is not sample or 0: the fake's delay"
  [ -n "$GITHUB_FAKE_IMAGE" ] || die "up: --github-fake-image <ref@sha256> is required with --github-fake: the loadtest image whose loadgen github-fake serves the copy's GitHub"
  valid image "$GITHUB_FAKE_IMAGE" || die "up: --github-fake-image '$GITHUB_FAKE_IMAGE' is not registry/repository@sha256:<digest>"
  if [ -n "${OPT[github-fake-graphql-costs]+set}" ]; then
    [ -f "$GITHUB_FAKE_GRAPHQL_COSTS" ] ||
      die "up: --github-fake-graphql-costs '$GITHUB_FAKE_GRAPHQL_COSTS' is not a regular file: the fake's GraphQL cost table, one JSON array"
    [ -r "$GITHUB_FAKE_GRAPHQL_COSTS" ] || die "up: --github-fake-graphql-costs '$GITHUB_FAKE_GRAPHQL_COSTS' cannot be read"
    [ -s "$GITHUB_FAKE_GRAPHQL_COSTS" ] ||
      die "up: --github-fake-graphql-costs '$GITHUB_FAKE_GRAPHQL_COSTS' is empty: the fake reads one JSON array of cost entries from it"
    sample_file_ok up github-fake-graphql-costs
  fi
  command -v openssl >/dev/null || die "up needs openssl on PATH to make the run's throwaway App key for the GitHub fake"
}

stand_in_sample_opts() {
  local name
  [ -n "$GITHUB_FAKE_LATENCY" ] || [ -z "${OPT[merge-window-sample]:-}${OPT[merge-window-no-record]:-}" ] ||
    die "up: --merge-window-sample and --merge-window-no-record are only for a run that names the GitHub fake (--github-fake sample|0), whose merge window they time"
  for name in chat gateway broker identity; do stand_in_answer_opts up "$name"; done
  [ -z "$GITHUB_FAKE_LATENCY" ] || stand_in_answer_opts up merge-window
}

stand_in_answer_opts() {
  local cmd=$1 name=$2
  if [ -z "${OPT[$name-sample]:-}" ]; then
    [[ ${OPT[$name-no-record]:-} == *[![:space:]]* ]] ||
      die "$cmd: give --$name-sample FILE, a sample of production's record of the named day, or --$name-no-record WHY, the words that state that record lacks the day"
    valid words "${OPT[$name-no-record]}" ||
      die "$cmd: --$name-no-record '${OPT[$name-no-record]}' holds a quote, a backslash, |, & or a control character, or is over 200 characters: a manifest carries these words"
    return 0
  fi
  [ -z "${OPT[$name-no-record]:-}" ] ||
    die "$cmd: --$name-sample and --$name-no-record were both given: the words of --$name-no-record state that production's record lacks the day, which --$name-sample holds"
  sample_file_ok "$cmd" "$name-sample"
}

sample_file_ok() {
  local cmd=$1 flag=$2 file=${OPT[$2]} size
  [ -f "$file" ] || die "$cmd: --$flag '$file' is not a file"
  size=$(wc -c <"$file") || die "$cmd: could not read --$flag '$file'"
  ((size <= 1048576)) ||
    die "$cmd: --$flag '$file' is $size bytes, over the ConfigMap's 1 MiB (1048576-byte) limit; it cannot be carried in a ConfigMap"
}

mix_after_judged_hour() { jq -e '.agents.judged_hour | strings' "$1" >/dev/null 2>&1; }

# A step after the judged hour runs on that hour's copy, whose stand-ins hold the samples of that
# hour's day alone, while its webhook sender takes the day of the step's own mix.
named_day() {
  local file=$1 kind=$2 text from="" to="" day=""
  if [ "$kind" = copy ] && mix_after_judged_hour "$file"; then
    text=$(jq -r '(.agents.judged_hour | fromdate | . - . % 86400) | "\(todate)|\(. + 86400 | todate)"' "$file" 2>/dev/null) || return 1
    IFS='|' read -r from to <<<"$text"
  elif [ "$kind" != file ]; then
    text=$(jq -r '[.source.from // "", .source.to // ""] | join("|")' "$file" 2>/dev/null) || return 1
    IFS='|' read -r from to <<<"$text"
  else
    text=$(jq -r '[.from // "", .to // "", .day // ""] | join("|")' "$file" 2>/dev/null) || return 1
    IFS='|' read -r from to day <<<"$text"
    if [ -z "$from$to" ] && [[ $day =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]]; then
      from=${day}T00:00:00Z
      to=$(date -u -d "$day +1 day" +%Y-%m-%dT00:00:00Z 2>/dev/null) || return 1
    fi
  fi
  [ -n "$from" ] && [ -n "$to" ] || return 1
  from=$(date -u -d "$from" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null) && to=$(date -u -d "$to" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null) || return 1
  printf '%s %s\n' "$from" "$to"
}

named_day_words() {
  if [ "$2" = copy ] && mix_after_judged_hour "$1"; then echo "the day of the judged hour that the mix names"; else echo "the mix's named day"; fi
}

named_day_check() {
  local cmd=$1 of=$2 mix=${OPT[$2]} own copy want got flag kind
  shift 2
  own=$(named_day "$mix" mix) && copy=$(named_day "$mix" copy) || die "$cmd: --$of '$mix' states no named day (source.from and source.to)"
  for flag in "$@"; do
    [ -n "${OPT[$flag]:-}" ] || continue
    kind=copy want=$copy
    [ "$flag" != webhook-rates ] || kind=mix want=$own
    got=$(named_day "${OPT[$flag]}" file) || die "$cmd: --$flag '${OPT[$flag]}' states no named day (from and to, or day)"
    [ "$got" = "$want" ] ||
      die "$cmd: --$flag '${OPT[$flag]}' is of ${got/ / to }, not of $(named_day_words "$mix" "$kind"), ${want/ / to } (--$of '$mix'): the run replays that day, and each stand-in answers at its times; nothing was started"
  done
}

named_days_check() {
  local mix=$1 want text flag from to
  want=$(named_day "$mix" copy) || die "replay-mix: --mix '$mix' states no named day (source.from and source.to)"
  text=$(state 'if has("named_days") then .named_days | to_entries[] | "\(.key) \(.value)" else "none" end') ||
    die "replay-mix: reading each sample's named day from $STATE failed"
  [ "$text" != none ] ||
    die "replay-mix: run $RUN's state.json records no sample's named day: a cluster.sh from before it recorded them brought the copy up, so its samples cannot be held to the mix's day; bring the copy up again"
  while read -r flag from to; do
    [ -n "$flag" ] || continue
    [ "$from $to" = "$want" ] ||
      die "replay-mix: up's --$flag of run $RUN is of $from to $to, not of $(named_day_words "$mix" copy), ${want/ / to } (--mix '$mix'): the run replays that day, and each stand-in answers at its times; nothing was started"
  done <<<"$text"
}

stand_in_describe() {
  local cmd=$1 bin=$2 name=$3 answers=$4 pair flag out given_args=() given_flags=()
  shift 4
  for pair in "$@"; do
    flag=${pair%%=*}
    [ -n "${OPT[$flag]:-}" ] || continue
    given_args+=("${pair#*=}" "${OPT[$flag]}")
    given_flags+=("--$flag '${OPT[$flag]}'")
  done
  out=$("$bin" "stub-$name" "${given_args[@]}" -describe 2>&1) ||
    die "$cmd: loadgen stub-$name refused ${given_flags[*]}: $out"
  jq -ce "select(all($answers; .answer_time == \"sample\" or .answer_time == \"fallback\"))" <<<"$out" ||
    die "$cmd: loadgen stub-$name -describe printed no answer time at each of $answers: $out"
}

stand_in_says() {
  jq -r 'if .answer_time == "sample" then "drawn from \(.answers) answers of production'"'"'s on \(.day) (\(.source)), p50 \(.p50_seconds)s, p95 \(.p95_seconds)s"
    else "the fallback \(.latency), since \(.why)" end' <<<"$1"
}

stand_in_answer_args() {
  local -n into=$1
  local key=$2 prefix=$3 local_file=$4 remote=$5 values v why
  values=$(jq -r --arg k "$key" '.[$k] | .answer_time, .latency, .why' "$STATE") || values=""
  mapfile -t v <<<"$values"
  if [ "${v[0]}" = sample ]; then
    runner_put "$local_file" "$remote"
    into+=("-${prefix}sample" "$remote")
  else
    printf -v why '%s\n' "${v[@]:2}"
    into+=("-${prefix}no-record" "${why%$'\n'}" "-${prefix}latency" "${v[1]:-}")
  fi
}

stand_in_wait() {
  local kind=$1 scheme=$2 tries=$3 job=$4 who=$5 attempt command=stub-$1
  [ "$kind" != roster-front ] || command=roster-front
  for ((attempt = 0; attempt < tries; attempt++)); do
    if kube_read exec "$RUNNER_POD" -c runner -- grep -qF "loadgen $command: serving $scheme://" "/work/logs/$job.log" 2>/dev/null; then
      return 0
    fi
    sleep 3
  done
  die "$who did not serve within $((tries * 3)) s; its log is /work/logs/$job.log in the runner pod"
}

stand_in_cert() {
  local configmap=$1 cert_dir=$2 attempts=$3 job=$4 who=$5 cert kind
  kind=${configmap#"$P"}
  kind=${kind#stub-}
  kind=${kind%-cert}
  stand_in_wait "$kind" https "$attempts" "$job" "$who"
  cert=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$cert_dir/cert.pem") ||
    die "$who served but its certificate could not be read from $cert_dir/cert.pem"
  [ -n "$cert" ] || die "$who served but wrote no certificate to $cert_dir/cert.pem"
  # shellcheck disable=SC2016 # $ns, $l, $r, $n and $c are jq's variables
  jq -n --arg ns "$NS" --arg l "$RUN_LABEL" --arg r "$RUN" --arg n "$configmap" --arg c "$cert" '{apiVersion: "v1", kind: "ConfigMap",
      metadata: {name: $n, namespace: $ns, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r}},
      data: {"cert.pem": ($c + "\n")}}' | kube "${SSA[@]}" >/dev/null || die "kubectl could not apply ConfigMap $configmap"
}

stub_chat_start() {
  local job=stub-chat dir=/work/stub-chat secrets answer=()
  copy_is_ours "the Service ${P}stub-chat and ConfigMap ${P}stub-chat-cert" ||
    die "up: refusing to start the copy's answerer stand-in: the lock does not give this run the copy (above)"
  apply_manifest stub-chat.yaml
  runner_exec mkdir -p "$dir" || die "up: mkdir $dir in the runner failed"
  stand_in_answer_args answer stub_chat "" "$RUN_DIR/tmp/chat-sample.json" "$dir/sample.json"
  stand_in_answer_args answer stub_model_gateway gateway- "$RUN_DIR/tmp/gateway-sample.json" "$dir/gateway-sample.json"
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  runner_start -t "$secrets" "$job" /work/loadgen stub-chat -listen "0.0.0.0:$STUB_CHAT_PORT" -host "${P}stub-chat.$NS.svc" \
    -cert-out "$dir/cert.pem" "${answer[@]}" -token-file "$secrets/stub-chat-token"
  stand_in_cert "${P}stub-chat-cert" "$dir" "$STUB_CHAT_CERT_TRIES" "$job" "up: the answerer's stand-in"
  note "the copy's Dispatch answers questions through loadgen stub-chat, its answer time $(stand_in_says "$(state '.stub_chat | tojson')")"
  note "the copy's Dispatch rewrites and defines through loadgen stub-chat's Messages route in place of the model gateway, its answer time $(stand_in_says "$(state '.stub_model_gateway | tojson')")"
}

sign_in_issuer_place() {
  local ip
  copy_is_ours "the Service ${P}stub-identity" ||
    die "up: refusing to place the copy's sign-in stand-in: the lock does not give this run the copy (above)"
  apply_manifest stub-identity.yaml
  ip=$(kube_read get service "${P}stub-identity" -o 'jsonpath={.spec.clusterIP}') ||
    die "up: kubectl could not read the cluster IP of Service ${P}stub-identity"
  valid ip "$ip" || die "up: Service ${P}stub-identity has no cluster IP the Dispatch pods can resolve accounts.google.com to: '$ip'"
  # shellcheck disable=SC2016 # $i is jq's variable
  state_set '.sign_in_issuer_ip = $i' --arg i "$ip"
}

file_store_place() {
  local ip
  copy_is_ours "the Service ${P}storage" ||
    die "up: refusing to place the copy's file store stand-in: the lock does not give this run the copy (above)"
  apply_manifest stub-file-store.yaml
  ip=$(kube_read get service "${P}storage" -o 'jsonpath={.spec.clusterIP}') ||
    die "up: kubectl could not read the cluster IP of Service ${P}storage"
  valid ip "$ip" || die "up: Service ${P}storage has no cluster IP the Dispatch pods can resolve storage.$NS.svc.cluster.local to: '$ip'"
  # shellcheck disable=SC2016
  state_set '.file_store_ip = $i' --arg i "$ip"
}

stub_identity_start() {
  local job=stub-identity secrets answer=()
  copy_is_ours "ConfigMap ${P}stub-identity-cert" ||
    die "up: refusing to start the copy's sign-in stand-in: the lock does not give this run the copy (above)"
  runner_exec mkdir -p "$STUB_IDENTITY_DIR" || die "up: mkdir $STUB_IDENTITY_DIR in the runner failed"
  stand_in_answer_args answer stub_identity "" "$RUN_DIR/tmp/identity-sample.json" "$STUB_IDENTITY_DIR/sample.json"
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  runner_start -i "$secrets" "$job" /work/loadgen stub-identity -listen "0.0.0.0:$STUB_IDENTITY_PORT" -host "${P}stub-identity.$NS.svc" -host 127.0.0.1 \
    -client-id "$SIGN_IN_CLIENT_ID" -domain "$SIGN_IN_DOMAIN" -cert-out "$STUB_IDENTITY_DIR/cert.pem" "${answer[@]}" \
    -client-secret-file "$secrets/sign-in-client-secret"
  stand_in_cert "${P}stub-identity-cert" "$STUB_IDENTITY_DIR" "$STUB_CHAT_CERT_TRIES" "$job" "up: the sign-in stand-in"
  note "the copy's Dispatch signs people in with Google at loadgen stub-identity ($(state .sign_in_issuer_ip), accounts.google.com in its pods alone), its token endpoint's answer time $(stand_in_says "$(state '.stub_identity | tojson')")"
}

stub_broker_start() {
  local job=stub-broker dir=/work/stub-broker secrets answer=() introspections=()
  [ -z "${1:-}" ] || introspections=(-introspections "$1")
  copy_is_ours "the Service ${P}stub-broker" ||
    die "up: refusing to start the copy's secrets broker stand-in: the lock does not give this run the copy (above)"
  apply_manifest stub-broker.yaml
  runner_exec mkdir -p "$dir" || die "up: mkdir $dir in the runner failed"
  stand_in_answer_args answer stub_broker "" "$RUN_DIR/tmp/broker-sample.json" "$dir/sample.json"
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  runner_start -b "$secrets" "$job" /work/loadgen stub-broker -listen "0.0.0.0:$STUB_BROKER_PORT" "${answer[@]}" \
    -token-file "$secrets/stub-broker-token" "${introspections[@]}"
  stand_in_wait broker http "$STUB_BROKER_TRIES" "$job" "up: the secrets broker's stand-in"
  note "the copy's Dispatch calls loadgen stub-broker in place of production's secrets broker, its answer time $(stand_in_says "$(state '.stub_broker | tojson')")"
}

legion_file_store_opts() {
  local why=${OPT[file-store-no-record]:-} latency=${OPT[file-store-latency]:-}
  [ -z "${OPT[legion-sample]:-}" ] || sample_file_ok up legion-sample
  if [ -n "${OPT[file-store-sample]:-}" ]; then
    [ -z "$why$latency" ] ||
      die "up: --file-store-sample and --file-store-no-record or --file-store-latency were both given: those two are the fallback where production's record lacks the day, which --file-store-sample holds"
    sample_file_ok up file-store-sample
  else
    [ -n "$why" ] ||
      die "up: give --file-store-sample FILE, Dispatch's request lines of the named day of the routes that call the file store, or --file-store-no-record WHY, the words that state that record lacks the day, so that the copy's file store answers after a stated fallback"
    [[ $why =~ ^[[:print:]]{1,500}$ ]] || die "up: --file-store-no-record is one line of 1 to 500 printable characters"
    [ -z "$latency" ] || [[ $latency =~ ^[1-9][0-9]{0,5}(ms|s)$ ]] ||
      die "up: --file-store-latency '$latency' is not a time above 0 in ms or s, the file store's stated fallback"
  fi
  command -v openssl >/dev/null || die "up needs openssl on PATH to make the file store's throwaway service account"
}

stub_file_store_start() {
  local job=stub-file-store answer=()
  copy_is_ours "the Secret ${P}stub-file-store-account and ConfigMap ${P}stub-file-store-cert" ||
    die "up: refusing to start the copy's file store stand-in: the lock does not give this run the copy (above)"
  # shellcheck disable=SC2016 # $ns, $l, $r and $p are jq's variables
  jq --arg ns "$NS" --arg l "$RUN_LABEL" --arg r "$RUN" --arg p "$P" '{apiVersion: "v1", kind: "Secret", type: "Opaque",
      metadata: {name: ($p + "stub-file-store-account"), namespace: $ns, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r}},
      data: {"account.json": (.secrets.file_store_account | tojson | @base64)}}' "$STATE" | kube "${SSA[@]}" >/dev/null ||
    die "up: kubectl could not apply Secret ${P}stub-file-store-account"
  runner_exec mkdir -p "$STUB_FILE_STORE_DIR" || die "up: mkdir $STUB_FILE_STORE_DIR in the runner failed"
  stand_in_answer_args answer stub_file_store "" "$RUN_DIR/tmp/file-store-sample.json" "$STUB_FILE_STORE_DIR/sample.json"
  runner_start "$job" /work/loadgen stub-file-store -listen "0.0.0.0:$STUB_FILE_STORE_PORT" -host "storage.$NS.svc.cluster.local" \
    -cert-out "$STUB_FILE_STORE_DIR/cert.pem" -bucket "$STUB_FILE_STORE_BUCKET" -account "$STUB_FILE_STORE_ACCOUNT" \
    -sizes "$STUB_FILE_STORE_DIR/sizes.json" "${answer[@]}"
  stand_in_cert "${P}stub-file-store-cert" "$STUB_FILE_STORE_DIR" "$STUB_FILE_STORE_CERT_TRIES" "$job" "up: the file store's stand-in"
  note "the copy's Dispatch keeps its files in loadgen stub-file-store's bucket gs://$STUB_FILE_STORE_BUCKET, its answer time $(stand_in_says "$(state '.stub_file_store | tojson')")"
}

stub_legion_tokens_apply() {
  [ -n "$(state '.stub_legion // empty | .answer_time')" ] || return 0
  # shellcheck disable=SC2016 # $ns, $l, $r and $p are jq's variables
  jq --arg ns "$NS" --arg l "$RUN_LABEL" --arg r "$RUN" --arg p "$P" '{apiVersion: "v1", kind: "Secret", type: "Opaque",
      metadata: {name: ($p + "stub-legion-tokens"), namespace: $ns, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r}},
      data: (.secrets.stub_legion_tokens | map_values(@base64))}' "$STATE" | kube "${SSA[@]}" >/dev/null ||
    die "up: kubectl could not apply Secret ${P}stub-legion-tokens"
}

ATTRIBUTION_ISSUE_GIVE_SQL="with given as (update issues set repo = null where key = (
    select i.key from issues i join projects p on p.key = i.project_key
    where i.project_key not in ('PROBEA', 'PROBEB') and i.parent_key is null and p.default_repo is null
    order by i.project_key, i.number limit 1)
  returning key) select key from given"
ATTRIBUTION_STAGE_ISSUE_SQL="	with recursive subjects as (select key from issues), repo_chain as (
		select i.key as start, i.project_key, i.parent_key, i.repo, 0 as depth
		from subjects s join issues i on i.key = s.key
		union all
		select c.start, c.project_key, p.parent_key, p.repo, c.depth + 1
		from repo_chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key
		where c.repo is null and c.depth < 32
	), repo as (
		select c.start as key,
		       max(c.repo) as owned,
		       bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null) as too_deep
		from repo_chain c
		group by c.start
	)
	select i.key from issues i left join repo on repo.key = i.key
	left join projects repo_default on repo_default.key = i.project_key
	where not coalesce(repo.too_deep, false) and coalesce(repo.owned, repo_default.default_repo) is null and coalesce(i.project_key, '') not in ('PROBEA', 'PROBEB')
	order by i.project_key, i.number
	limit 1"

EVERY_EVENT_COMMIT_SQL="create table if not exists public.loadtest_every_event_commit (event_id bigint primary key);
create or replace function public.loadtest_record_every_event_commit() returns trigger language plpgsql as 'begin insert into public.loadtest_every_event_commit (event_id) values (new.id); return null; end';
drop trigger if exists loadtest_every_event_commit on public.events;
create trigger loadtest_every_event_commit after insert on public.events for each row execute function public.loadtest_record_every_event_commit();"
EVERY_EVENT_COMMIT_READ_SQL="select count(*) || ' ' || count(c.event_id) || ' ' || count(pg_xact_commit_timestamp(c.xmin)) from events e left join public.loadtest_every_event_commit c on c.event_id = e.id
  where e.id >= (select min(event_id) from public.loadtest_every_event_commit)"

every_event_commit_give() {
  psql_write dispatch "$EVERY_EVENT_COMMIT_SQL" >/dev/null || die "copy: installing the trigger that keeps each event's commit time failed"
  state_set '.every_event_commit = true'
  note "copy: each event from here on leaves its id in public.loadtest_every_event_commit in its own transaction, whose commit time is the event's"
}

every_event_commit_check() {
  local events rows times
  [ "$(state '.every_event_commit // false')" = true ] || return 0
  read -r events rows times <<<"$(psql_at dispatch "$EVERY_EVENT_COMMIT_READ_SQL")" || true
  [[ $events =~ ^[0-9]+$ && $rows =~ ^[0-9]+$ && $times =~ ^[0-9]+$ ]] || die "$1: reading the events' commit times failed; no load was started"
  ((events > 0 && rows == events && times == events)) ||
    die "$1: of $events events since the trigger's first, $rows have a row in public.loadtest_every_event_commit and $times a commit time; no load was started"
  note "$1: each of the $events events since the trigger's first has its commit time"
}

PUBLISHED_CONTROLLERS_SQL="select count(*) from project_controllers where publication_revision is not null"

# A project whose controller has published gets controller.feed events, each unsent until a session holds the controller's role.
published_controllers_check() {
  local published
  [ "$(state '.every_event_commit // false')" = true ] || return 0
  published=$(psql_at dispatch "$PUBLISHED_CONTROLLERS_SQL") || published=
  [[ $published =~ ^[0-9]+$ ]] || die "$1: reading the published controllers failed; no load was started"
  ((published == 0)) ||
    die "$1: $published projects have a published controller, so events of type controller.feed would wait unsent for a session that holds its role; no load was started"
  note "$1: no project has a published controller (0 rows of project_controllers with a publication_revision)"
}

OUTBOX_NO_FAST_BATCH_LINE='dispatch outbox: the stream takes no fast batch, so each lane sends one publish at a time'

# Without ENVOY_MACHINE_ID, or on a stream that takes no batch, Dispatch serves as well and sends one publish at a time.
outbox_batches_check() {
  local name=$1 dir=$2 window pod answer said lines found records='[]' problems
  window=$(state '.dispatch_env.DISPATCH_OUTBOX_LANE_WINDOW // empty') || die "replay-mix $name: reading the run's lane window from $STATE failed; no load was started"
  [[ $window =~ ^[0-9]+$ ]] && ((window > 1)) || return 0
  while IFS= read -r pod; do
    answer=$(kube_read exec "$pod" -c envoy-dispatch -- curl -sS --max-time 5 http://127.0.0.1:8766/healthz 2>/dev/null) || answer=null
    jq -e 'type == "object"' <<<"$answer" >/dev/null 2>&1 || answer=null
    said=null
    found=$(kube_read exec "$pod" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" 2>/dev/null |
      awk -v line="$OUTBOX_NO_FAST_BATCH_LINE" 'index($0, line) { n++ } END { print NR, n + 0 }') || found=""
    read -r lines found <<<"$found" || true
    if ((${lines:-0} > 0)); then said=$([ "$found" = 0 ] && echo false || echo true); fi
    # shellcheck disable=SC2016 # $p, $h and $s are jq's variables
    records=$(jq -c --arg p "$pod" --argjson h "$answer" --argjson s "$said" '. + [{pod: $p, healthz: $h, no_fast_batch_line: $s}]' <<<"$records")
  done < <(replay_dispatch_pods)
  # shellcheck disable=SC2016 # $w and $pods are jq's variables
  jq -n --argjson w "$window" --argjson pods "$records" '{lane_window: $w, pods: $pods, problems: ([$pods[] | . as {$pod, $healthz} |
      (if $healthz == null then "\($pod) gave no /healthz" else empty end),
      (if ($healthz.outbox_inbox // "confirmed") != "confirmed" then "\($pod) has outbox_inbox \($healthz.outbox_inbox)" else empty end),
      (if $healthz.outbox_one_at_a_time == true then "\($pod) sends one at a time" else empty end),
      (if .no_fast_batch_line then "\($pod) logged that the stream takes no fast batch" else empty end),
      (if .no_fast_batch_line == null then "the log of \($pod) could not be read" else empty end)]
    + (if any($pods[]; .healthz.outbox_inbox == "confirmed" and .healthz.outbox_one_at_a_time == false) then [] else ["no pod runs an outbox that sends batches"] end))}' >"$dir/outbox-healthz.json" ||
    die "replay-mix $name: writing outbox-healthz.json failed; no load was started"
  runner_put "$dir/outbox-healthz.json" "/work/steps/$name/outbox-healthz.json"
  problems=$(jq -r '.problems | join("; ")' "$dir/outbox-healthz.json")
  [ -z "$problems" ] || die "replay-mix $name: the run sets a lane window of $window, and Dispatch sends no batches: $problems; no load was started"
  note "replay-mix $name: Dispatch's outbox sends batches, at a lane window of $window (outbox-healthz.json)"
}

VERSION_PASS_SQL="select not exists (select from artifact_version_pass_owed) and (select finished_at is not null from artifact_version_pass_sweep), (select count(*) from artifact_version_pass_owed)"
VERSION_PASS_HELD=""

# The copy multiplies no version that the server stored packed, so the servers of a seed run no version pass before the multiply.
version_pass_hold() {
  # shellcheck disable=SC2016 # $p is jq's variable
  jq -e --argjson p "$PRODUCTION_ENV_JSON" '. + $p | has("DISPATCH_VERSION_PASS") | not' <<<"$DISPATCH_ENV_JSON" >/dev/null || return 0
  DISPATCH_ENV_JSON=$(jq -c '.DISPATCH_VERSION_PASS = "off"' <<<"$DISPATCH_ENV_JSON") || die "$CMD: holding the version pass for the seed failed"
  VERSION_PASS_HELD=yes
}

version_pass_release() {
  local line
  state_is '.version_pass_held // false' || return 0
  while IFS= read -r line; do
    kube set env "deployment/${line% *}" DISPATCH_VERSION_PASS- >/dev/null || die "copy: kubectl could not let the version pass of deployment ${line% *} run again"
  done < <(dispatch_replicas)
  state_set 'del(.dispatch_env.DISPATCH_VERSION_PASS)'
  note "copy: the servers of the copy run the version pass, which was held while the seed was written and multiplied"
}

version_pass_check() {
  local limit=${LOADTEST_VERSION_PASS_SECONDS:-1500} began=$EPOCHSECONDS finished owed
  state_is '.version_pass_held // false' || return 0
  while :; do
    IFS='|' read -r finished owed <<<"$(psql_at dispatch "$VERSION_PASS_SQL")" || true
    [ "$finished" != t ] || break
    ((EPOCHSECONDS - began < limit)) ||
      die "$1: the version pass still owes ${owed:-an unread number of} documents after ${limit}s, so it would work off the copy's versions inside the window; no load was started"
    sleep 5
  done
  note "$1: the version pass owes nothing, after a wait of $((EPOCHSECONDS - began))s"
}

# A stall of the volume under the load counts as the outbox's. So with LOADTEST_COMMIT_LOOK_SECONDS set, a step starts no load on a volume
# whose commits are slow before it, while the look writes as much as the load does.
commit_look() {
  local file=$2/commit-look.json seconds=${LOADTEST_COMMIT_LOOK_SECONDS:-}
  [ -n "$seconds" ] || return 0
  note "$1: timing the commits of the copy's Postgres for ${seconds}s"
  # shellcheck disable=SC2016 # the Postgres pod's shell expands it
  postgres_exec -t "$((seconds + 120))" sh -c 'sql=$1; shift; printf "%s\n" "$sql" | psql -X -q -At -U dispatch -d postgres "$@" -f -' commit-look \
    "$(cat "$here/commit-look.sql")" -v ON_ERROR_STOP=1 -v "seconds=$seconds" -v per_second=10 -v kib=100 \
    -v "p99_ms=${LOADTEST_COMMIT_LOOK_P99_MS:-50}" -v "max_ms=${LOADTEST_COMMIT_LOOK_SLOWEST_MS:-250}" >"$file" ||
    die "$1: timing the commits of the copy's Postgres failed; no load was started"
  jq -e '.start == true' "$file" >/dev/null ||
    die "$1: the commits of the copy's Postgres are too slow or too few to start: $(cat "$file"); no load was started"
  note "$1: the commits of the copy's Postgres are within their bounds: $(cat "$file")"
}

attribution_issue_give() {
  local kind issue
  kind=$(runner_exec cat "$COPY_DIR/copy.json" | jq -er '.source.kind | strings') || die "copy: reading the kind of the copy's source from $COPY_DIR/copy.json failed"
  [ "$kind" = seed ] || return 0
  # psql_write's own first statement prints a line, SET.
  issue=$(psql_write dispatch "$ATTRIBUTION_ISSUE_GIVE_SQL" | tail -n 1) || die "copy: taking the repository from one issue of the seed's copy failed"
  [[ $issue =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || die "copy: the seed's copy holds no issue whose repository can be taken ('$issue'), so a window on it would hold no attribution pass"
  # shellcheck disable=SC2016 # $i is jq's variable
  state_set '.attribution_issue = $i' --arg i "$issue"
  note "copy: $issue, the first issue by project and number that has no parent, names no repository from here on, so the pull requests the replay stages for it as its window opens move in one attribution pass"
}

attribution_issue_check() {
  local issue given
  given=$(state '.attribution_issue // empty')
  issue=$(psql_at dispatch "$ATTRIBUTION_STAGE_ISSUE_SQL") || die "$1: reading the issue that the staged pull requests credit failed; no load was started"
  [ -n "$issue" ] || die "$1: the copy holds no issue of no repository, so the run could stage no attribution pass; no load was started"
  [ -z "$given" ] || [ "$issue" = "$given" ] || die "$1: loadgen would stage its pull requests for $issue, not for $given, the issue that the copy gave them; no load was started"
  note "$1: loadgen stages its pull requests for $issue, an issue of no repository"
}

github_fake_start() {
  [ -n "$(state '.github_fake // empty | .latency')" ] || return 0
  local script repos heads=$RUN_DIR/tmp/seeded-heads.json r e window="" modes="" sizes=""
  note "github fake: writing the copy's pull request heads at its multiple (loadgen pr-heads)"
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  script=$(printf '# pr-heads\n%s\n/work/loadgen pr-heads -pg-file "$f" -copy %s -out %s -seed-repos %s\n' "$COPY_DSN_ENV_PREFIX" "$COPY_DIR/copy.json" "$COPY_DIR/seeded-heads.json" "$(IFS=,; echo "${MERGE_WINDOW_REPOS_PRODUCTION[*]}")")
  copy_detached pr-heads 7200 "loadgen pr-heads" "$script"
  attribution_issue_give
  every_event_commit_give
  version_pass_release
  mkdir -p -- "$RUN_DIR/tmp"
  runner_exec cat "$COPY_DIR/seeded-heads.json" >"$heads" || die "github fake: could not read the runner's $COPY_DIR/seeded-heads.json"
  repos=$(jq -r '[.heads[].repo] | unique | join(",")' "$heads") ||
    die "github fake: the runner's $COPY_DIR/seeded-heads.json is not loadgen pr-heads' list"
  valid repos "$repos" || die "github fake: the copy's heads name no repository the fake can serve ('$repos')"
  # shellcheck disable=SC2016 # $r is jq's variable
  state_set '.github_fake.repos = $r' --arg r "$repos"
  if [ -n "$(state '.github_fake.graphql_costs.sha256 // empty')" ]; then
    # shellcheck disable=SC2016 # $ns, $l and $r are jq's variables
    base64 -w0 <"$RUN_DIR/tmp/github-fake-graphql-costs.json" |
      jq -Rs --arg ns "$NS" --arg l "$RUN_LABEL" --arg r "$RUN" '{
        apiVersion: "v1", kind: "ConfigMap",
        metadata: {name: "github-fake-graphql-costs", namespace: $ns, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r}},
        binaryData: {"graphql-costs.json": .}}' | kube "${SSA[@]}" >/dev/null ||
      die "github fake: kubectl could not apply ConfigMap github-fake-graphql-costs"
  fi
  apply_manifest github-fake.yaml
  kube_for $((POD_WAIT_SECONDS + 60)) rollout status "deployment/${P}github-fake" --timeout="${POD_WAIT_SECONDS}s" >/dev/null || die "the GitHub fake (deployment ${P}github-fake) was not ready within $((POD_WAIT_SECONDS / 60)) min"
  note "github fake: serving the copy's $(tr ',' '\n' <<<"$repos" | wc -l | tr -d ' ') repositories at -latency $(state .github_fake.latency)"
  for r in "${MERGE_WINDOW_REPOS_PRODUCTION[@]}"; do
    if [[ ",${repos,,}," == *",${r,,},"* ]]; then
      window+="${window:+,}$r"
    else
      note "merge window: the copy holds no head of production's merge window repository $r under that name (none, or its project is private and the scrub renamed it), so the copy's window runs without it"
    fi
  done
  local cancels=""
  for e in "${MERGE_GROUP_CANCELS_PRODUCTION[@]}"; do
    r=${e%/*}
    if [[ ",${repos,,}," == *",${r,,},"* ]]; then
      cancels+="${cancels:+,}$e"
    else
      note "merge-group cancel: the copy holds no head of production's repository $r under that name, so the copy's cancel acts without $e"
    fi
  done
  # shellcheck disable=SC2016 # $c is jq's variable
  state_set '.github_fake.merge_group_cancels = $c' --arg c "$cancels"
  [ -z "$cancels" ] || note "merge-group cancel: the copy's Dispatch cancels the merge-group runs of $cancels under its throwaway cancel App, whose calls the fake counts apart"
  if [ -z "$window" ]; then
    [ -z "$cancels" ] || apply_dispatch
    return 0
  fi
  for e in "${MERGE_BOT_MODES_COPY[@]}"; do [[ ",${window,,}," != *",${e%%=*},"* ]] || modes+="${modes:+,}$e"; done
  for e in "${MERGE_BOT_GROUP_SIZES_PRODUCTION[@]}"; do [[ ",${window,,}," != *",${e%%=*},"* ]] || sizes+="${sizes:+,}$e"; done
  # shellcheck disable=SC2016 # $w, $m and $s are jq's variables
  state_set '.github_fake.merge_window = {repos: $w, bot_modes: $m, bot_group_sizes: $s}' --arg w "$window" --arg m "$modes" --arg s "$sizes"
  if [ "$(state .stub_merge_window.answer_time)" = sample ]; then
    # shellcheck disable=SC2016 # $ns, $l, $r, $p and $s are jq's variables
    jq -n --arg ns "$NS" --arg l "$RUN_LABEL" --arg r "$RUN" --arg p "$P" --rawfile s "$RUN_DIR/tmp/merge-window-sample.json" '{
        apiVersion: "v1", kind: "ConfigMap",
        metadata: {name: ($p + "stub-merge-window-sample"), namespace: $ns, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r}},
        data: {"sample.json": $s}}' | kube "${SSA[@]}" >/dev/null ||
      die "merge window: kubectl could not apply ConfigMap ${P}stub-merge-window-sample"
  fi
  apply_manifest stub-merge-window.yaml
  kube_for $((POD_WAIT_SECONDS + 60)) rollout status "deployment/${P}stub-merge-window" --timeout="${POD_WAIT_SECONDS}s" >/dev/null ||
    die "the merge window's stand-in worker (deployment ${P}stub-merge-window) was not ready within $((POD_WAIT_SECONDS / 60)) min"
  apply_dispatch
  note "merge window: the copy's Dispatch runs production's merge window for $window (bot ${modes:-off}, sizes ${sizes:-none}, no queue cap), asking loadgen stub-merge-window, which answers each question clean, its answer time $(stand_in_says "$(state '.stub_merge_window | tojson')")"
}

replay_stand_ins() {
  local start end traffic
  start=$(cat -- "$1/stand-ins-served-start.json" 2>/dev/null) || start='{}'
  end=$(cat -- "$1/stand-ins-served-end.json" 2>/dev/null) || end='{}'
  traffic=null
  if [ -n "$(state '.session_list // empty')" ]; then
    traffic=$(runner_exec cat "/work/steps/${1##*/}/summary.json" 2>/dev/null | jq -c '.mix.session_traffic // null') || traffic=null
  fi
  jq --argjson traffic "${traffic:-null}" --argjson start "$start" --argjson end "$end" '["answered", "refused", "abandoned", "failed_publishes"] as $counts
    | {merge_window: (if .github_fake.merge_window != null then .stub_merge_window else null end), chat: .stub_chat,
      model_gateway: .stub_model_gateway, identity: .stub_identity, secrets_broker: .stub_broker, embed: .stub_embed,
      embed_documents: .stub_embed_documents, legion: .stub_legion, file_store: .stub_file_store, session_list: .session_list}
    | with_entries(select(.value != null))
    | if .session_list then .session_list.sessions.traffic = $traffic else . end
    | with_entries(.key as $k | $start[$k] as $s | $end[$k] as $e
        | .value.served = (if $s.alive == true and $e.alive == true
              and all($counts[]; ($s[.] | type) == "number" and ($e[.] | type) == "number" and $e[.] >= $s[.])
              and ($e.published // 0) >= ($s.published // 0)
            then {alive: true} + ([$counts[] | {(.): ($e[.] - $s[.])}] | add) + (if $e.published then {published: ($e.published - ($s.published // 0))} else {} end)
            else {alive: false} + ([$counts[] | {(.): 0}] | add) end))' "$STATE"
}

stand_in_served_rows() {
  local values v
  printf '%s %s\n' chat "https://${P}stub-chat.$NS.svc:$STUB_CHAT_PORT" model_gateway "https://${P}stub-chat.$NS.svc:$STUB_CHAT_PORT" \
    identity "https://${P}stub-identity.$NS.svc:$STUB_IDENTITY_PORT" secrets_broker "http://${P}stub-broker.$NS.svc:$STUB_BROKER_PORT" \
    file_store "https://storage.$NS.svc.cluster.local"
  values=$(jq -r '(.github_fake.merge_window != null), (if .stub_embed then .stub_embed.answer_time else "" end),
    (if .stub_legion then .stub_legion.answer_time else "" end)' "$STATE") || values=""
  mapfile -t v <<<"$values"
  [ "${v[0]}" != true ] || printf 'merge_window http://%sstub-merge-window.%s.svc:%s\n' "$P" "$NS" "$STUB_MERGE_WINDOW_PORT"
  [ -z "${v[1]:-}" ] ||
    printf 'embed https://%sstub-embed.%s.svc:%s\nembed_documents https://%sstub-embed.%s.svc:%s\n' "$P" "$NS" "$STUB_EMBED_PORT" "$P" "$NS" "$STUB_EMBED_PORT"
  [ -z "${v[2]:-}" ] || printf 'legion http://%sstub-legion.%s.svc:%s\n' "$P" "$NS" "$STUB_LEGION_PORT"
  [ -z "$(state '.session_list // empty')" ] || printf 'session_list http://%ssession-list.%s.svc:9020\n' "$P" "$NS"
}

stand_in_served() {
  local name=$1 phase=$2 pod key url rows out n=0 filter='{}' args=()
  local -A answers=()
  rows=$(stand_in_served_rows) || {
    note "replay-mix $name: reading the run's stand-ins from $STATE failed, so what they served at the window's $phase is not read"
    return 0
  }
  pod=$(find_pod dispatch || true)
  while read -r key url; do
    if [ -z "${answers[$url]+read}" ]; then
      answers[$url]=""
      [ -z "$pod" ] || answers[$url]=$(kube_read exec "$pod" -c envoy-dispatch -- curl -fsSk --max-time 5 "$url$STAND_IN_SERVED_ROUTE" </dev/null 2>/dev/null) || answers[$url]=""
    fi
    args+=(--arg "k$n" "$key" --arg "a$n" "${answers[$url]}")
    # shellcheck disable=SC2016
    filter+=' + {($k'"$n"'): served($k'"$n"'; $a'"$n"')}'
    n=$((n + 1))
  done <<<"$rows"
  # shellcheck disable=SC2016
  out=$(jq -nc "${args[@]}" 'def served($k; $a): ($a | try fromjson catch null) as $s
    | if ($s | type) == "object" and ($s[$k] | type) == "object" then $s[$k] | {alive: (.alive == true), answered, refused, abandoned, failed_publishes} + (if .published then {published} else {} end)
      else {alive: false, answered: 0, refused: 0, abandoned: 0, failed_publishes: 0} end; '"$filter")
  printf '%s\n' "$out" >"$RUN_DIR/steps/$name/stand-ins-served-$phase.json"
}

file_store_rewrite() {
  local name=$1 job=file-store-rewrite-$1 rc
  endpoints "$job"
  note "replay-mix $name: giving each version whose row holds no bytes generated bytes of its size in the file store's stand-in (loadgen file-store-rewrite)"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen file-store-rewrite -pg-file "$JOB_SECRETS/pg-url" -sizes-out "$STUB_FILE_STORE_DIR/sizes.json"
  rc=$(runner_wait "$job" "$BACKGROUND_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] || die "replay-mix $name: loadgen file-store-rewrite ended with $rc, so a read of a version whose row holds no bytes would be refused; see $RUN_DIR/steps/$name/$job.log"
}

stub_legion_start() {
  local name=$1 rate=$2 url pod
  url=http://${P}stub-legion.$NS.svc:$STUB_LEGION_PORT
  copy_is_ours "the Service ${P}stub-legion and each project's Legion setting" ||
    die "replay-mix: refusing to start the Legion daemons' stand-in: the lock does not give this run the copy (above)"
  apply_manifest stub-legion.yaml
  runner_exec mkdir -p "$STUB_LEGION_DIR" || die "replay-mix: mkdir $STUB_LEGION_DIR in the runner failed"
  runner_put "$RUN_DIR/tmp/legion-sample.json" "$STUB_LEGION_DIR/sample.json"
  stub_legion_serve "$name" "$rate" "replay-mix $name: the Legion daemons' stand-in"
  pod=$(find_pod dispatch || true)
  [ -n "$pod" ] || die "replay-mix $name: no running Dispatch pod to name the Legion daemons' stand-in in each project's setting"
  runner_exec /work/loadgen legion-settings -dispatch-url "http://${P}dispatch.$NS.svc:8766" -state-url "$url" -person "$STUB_LEGION_ACTOR" \
    -projects "$(state '[.stub_legion_projects[].project] | join(",")')" ||
    die "replay-mix $name: loadgen legion-settings did not name the Legion daemons' stand-in in each project's Legion setting (above)"
  note "replay-mix $name: each project's Legion daemon is loadgen stub-legion, publishing $rate times each one's day ($(state '[.stub_legion_projects[] | "\(.project): \(.events_per_day) events and \(.whole_reads_per_day) whole reads"] | join("; ")')), its answer time $(stand_in_says "$(state '.stub_legion | tojson')")"
}

stub_legion_serve() {
  local name=$1 rate=$2 who=$3 job=stub-legion-$1 secrets
  shift 3
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  runner_start -l "$secrets" "$job" /work/loadgen stub-legion -listen "0.0.0.0:$STUB_LEGION_PORT" -sample "$STUB_LEGION_DIR/sample.json" \
    -token-file "$secrets/stub-legion-tokens" -nats "nats://${P}nats.$NS.svc:4222" -multiple "$rate" -dispatch-url "http://${P}dispatch.$NS.svc:8766" "$@"
  stand_in_wait legion http "$STUB_LEGION_TRIES" "$job" "$who"
}

stub_embed_check_opts() {
  local cmd=$1
  stand_in_answer_opts "$cmd" embed
  if [ -n "${OPT[embed-sample]:-}" ]; then
    [ -z "${OPT[stub-embed-latency]:-}" ] ||
      die "$cmd: --stub-embed-latency is the stub embedder's fallback where production's record lacks the day (--embed-no-record), and --embed-sample was given"
  else
    [ -n "${OPT[stub-embed-latency]:-}" ] ||
      die "$cmd: --embed-no-record needs --stub-embed-latency <duration>, the stub embedder's stated answer time (for example 300ms)"
    valid embed_latency "${OPT[stub-embed-latency]}" ||
      die "$cmd: --stub-embed-latency '${OPT[stub-embed-latency]}' is not a whole number of ms or s above 0 (for example 300ms): a stand-in that answers at once stands for no service"
  fi
  [ -n "${OPT[stub-embed-documents-latency]:-}" ] ||
    die "$cmd: --stub-embed-documents-latency <duration> is required: the stub embedder's stated answer time of a document embedding call, which production's record holds no line of"
  valid embed_latency "${OPT[stub-embed-documents-latency]}" ||
    die "$cmd: --stub-embed-documents-latency '${OPT[stub-embed-documents-latency]}' is not a whole number of ms or s above 0 (for example 300ms): a stand-in that answers at once stands for no service"
}

stub_embed_describe() {
  stand_in_describe "$1" "$LOADGEN" embed '.embed, .embed_documents' embed-sample=-sample embed-no-record=-no-record \
    stub-embed-latency=-latency stub-embed-documents-latency=-documents-latency
}

stub_embed_says() {
  printf "a meaning search's answer time %s, a document embedding call's %s" \
    "$(stand_in_says "$(jq -c .embed <<<"$1")")" "$(stand_in_says "$(jq -c .embed_documents <<<"$1")")"
}

stub_embed_state() { state '{embed: .stub_embed, embed_documents: .stub_embed_documents} | tojson'; }

stub_embed_delays_sum() {
  [ -z "${OPT[embed-query-delays]:-}" ] || sha256sum <"${OPT[embed-query-delays]}" | cut -d' ' -f1
}

stub_embed_reuse_check() {
  local name=$1 job described running
  job=$(state '.stub_embed_job // empty') || die "replay-mix $name: reading the run's stub embedder from $STATE failed; nothing was started"
  [ -n "$job" ] || return 0
  described=$(stub_embed_describe "replay-mix $name") || exit 1
  running=$(stub_embed_state)
  # shellcheck disable=SC2016 # $d is jq's variable
  jq -e --argjson d "$described" '. == $d' <<<"$running" >/dev/null ||
    die "replay-mix $name: the run's running stub embedder (runner job $job) answers at $(stub_embed_says "$running"); this replay-mix states $(stub_embed_says "$described"). Give replay-mix the answer times that stub embedder was started with; nothing was started"
  [ "$(state '.stub_embed_query_delays // ""')" = "$(stub_embed_delays_sum)" ] ||
    die "replay-mix $name: the run's running stub embedder (runner job $job) was started with another file of --embed-query-delays than this replay-mix gives, or one of the two with none. Give replay-mix what that stub embedder was started with; nothing was started"
}

# LISTED is whether the servers call the session list now. session_list_start changes that in state.json alone, so
# the roll here is what gives it to the servers, also where their embedder is running already.
stub_embed_start() {
  local name=$1 listed=$2
  REPLAY_EMBED_JOB=$(state '.stub_embed_job // empty') || die "replay-mix $name: reading the run's stub embedder from $STATE failed"
  if [ -z "$REPLAY_EMBED_JOB" ]; then
    REPLAY_EMBED_JOB=stub-embed-$name
    stub_embed_up "$name" replay-mix "/work/steps/$name"
    stub_embed_roll "replay-mix $name"
    return 0
  fi
  copy_vectors_count "/work/steps/$name" before >/dev/null ||
    die "replay-mix $name: loadgen copy-vectors did not count the copy's vectors, or found those of more than one embedder (above), so no load was sent"
  if [ "$(state '.session_list != null')" = "$listed" ]; then stub_embed_resolves "replay-mix $name"; else stub_embed_roll "replay-mix $name"; fi
  note "replay-mix $name: the copy's Dispatch embeds through the run's running stub embedder (runner job $REPLAY_EMBED_JOB), $(stub_embed_says "$(stub_embed_state)")"
}

stub_embed_roll() {
  local cmd=$1 i
  for i in $(dispatch_roll_order); do dispatch_roll "$i"; done
  stub_embed_resolves "$cmd"
  note "$cmd: the copy's Dispatch embeds through the stub embedder, $(stub_embed_says "$(stub_embed_state)")"
}

stub_embed_stop() {
  local cmd=$1 job
  job=$(state '.stub_embed_job // empty') || {
    note "$cmd: reading the run's stub embedder from $STATE failed, so it is not stopped"
    return 0
  }
  [ -n "$job" ] || return 0
  runner_stop "$job" TERM || note "$cmd: stopping the stub embedder (runner job $job) returned non-zero"
  state_set 'del(.stub_embed_job)'
}

stub_embed_up() {
  local name=$1 cmd=$2 dir=$3 described
  copy_is_ours "the run's Secret and the Service ${P}stub-embed" ||
    die "$cmd: refusing to start the stub embedder: the lock does not give this run the copy (above)"
  described=$(stub_embed_describe "$cmd") || exit 1
  note "$cmd $name: starting the copy's stub embedder (loadgen stub-embed) in the runner pod, behind the Service stub-embed"
  if [ -z "$(state '.secrets.stub_embed_key // empty')" ]; then
    # shellcheck disable=SC2016 # $k is jq's variable
    state_set '.secrets.stub_embed_key = $k' --rawfile k <(random_hex 32)
  fi
  # shellcheck disable=SC2016 # $e, $j and $q are jq's variables
  state_set '.stub_embed = $e.embed | .stub_embed_documents = $e.embed_documents | .stub_embed_job = $j | .stub_embed_query_delays = $q' \
    --argjson e "$described" --arg j "stub-embed-$name" --arg q "$(stub_embed_delays_sum)"
  apply_manifest secrets.yaml.tmpl
  stub_embed_place "$cmd" "$dir"
  stub_embed_serve "$name" "$cmd $name: the stub embedder"
}

# Dispatch deletes each vector whose identity, its embedder's host and deployment, is not its own
# embedder's. So the stand-in answers under the host that made the copy's vectors, which the pods
# resolve to its Service. A database that holds no vector yet, as before a seed, is given no DIR to count them in.
stub_embed_place() {
  local cmd=$1 dir=$2 said="" host deployment ip
  if [ -z "$(state '.stub_embed_host // empty')" ]; then
    [ -z "$dir" ] || said=$(copy_vectors_count "$dir" before) ||
      die "$cmd: loadgen copy-vectors named no one embedder that made the copy's vectors (above), so no server was given an embedder and no load was sent"
    read -r host deployment <<<"${said:-stub-embed.$NS.svc $STUB_EMBED_DEPLOYMENT}"
    case $host in
    *:443 | *:"$STUB_EMBED_PORT") ;;
    *:*) die "$cmd: the copy's vectors were made at port ${host##*:}, and the Service ${P}stub-embed serves 443 and $STUB_EMBED_PORT alone" ;;
    esac
    # shellcheck disable=SC2016
    state_set '.stub_embed_host = $h | .stub_embed_deployment = $d' --arg h "$host" --arg d "$deployment"
  fi
  apply_manifest stub-embed.yaml
  ip=$(kube_read get service "${P}stub-embed" -o 'jsonpath={.spec.clusterIP}') ||
    die "$cmd: kubectl could not read the cluster IP of Service ${P}stub-embed"
  valid ip "$ip" || die "$cmd: Service ${P}stub-embed has no cluster IP the Dispatch pods can resolve the embedder's host to: '$ip'"
  # shellcheck disable=SC2016
  state_set '.stub_embed_ip = $i' --arg i "$ip"
}

# The servers name the host of the embedder that made the copy's vectors, production's for a dump,
# so no server takes load until each resolves it to the stand-in.
stub_embed_resolves() {
  local cmd=$1 pods pod said ip
  ip=$(state .stub_embed_ip)
  pods=$(kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json |
    jq -r '.items[] | select(.status.phase == "Running" and .metadata.deletionTimestamp == null) | .metadata.name') ||
    die "$cmd: kubectl could not list the Dispatch pods to check where they reach their embedder"
  [ -n "$pods" ] || die "$cmd: the run has no running Dispatch pod to check where it reaches its embedder"
  for pod in $pods; do
    # shellcheck disable=SC2016
    said=$(kube_read exec "$pod" -c envoy-dispatch -- sh -c 'h=${DISPATCH_AZURE_EMBED_ENDPOINT#https://}; h=${h%%/*}; getent hosts "${h%%:*}"') || said=""
    said=$(awk '{ print $1 }' <<<"$said" | sort -u)
    [ "$said" = "$ip" ] ||
      die "$cmd: the pod $pod resolves its embedder's host to '$said', not to the stand-in's $ip, so no load was sent"
  done
  note "$cmd: each Dispatch pod resolves its embedder's host to the stand-in"
}

copy_vectors_count() {
  # shellcheck disable=SC2016
  runner_exec -t "$COPY_VECTORS_SECONDS" sh -c "$(printf '# copy-vectors\n%s\n/work/loadgen copy-vectors -pg-file "$f" -step %s -phase %s\n' "$COPY_DSN_ENV_PREFIX" "$1" "$2")" sh
}

copy_vectors_after() {
  local name=$1
  runner_exec test -e "/work/steps/$name/vectors-before.json" || return 0
  note "replay-mix $name: counting the copy's vectors by their embedder again (loadgen copy-vectors)"
  copy_vectors_count "/work/steps/$name" after ||
    note "replay-mix $name: the second count of the copy's vectors failed, so the judge finds void.embed.vectors_dropped unmeasured"
}

stub_embed_serve() {
  local who=$2 job=stub-embed-$1 dir=/work/stub-embed/$1 secrets answer=() delays=()
  runner_exec mkdir -p "$dir" || die "$who: mkdir $dir in the runner failed"
  stand_in_answer_args answer stub_embed "" "${OPT[embed-sample]:-}" "$dir/sample.json"
  if [ -n "${OPT[embed-query-delays]:-}" ]; then
    runner_put "${OPT[embed-query-delays]}" "$dir/query-delays"
    delays=(-query-delays "$dir/query-delays")
  fi
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  runner_start -k "$secrets" "$job" /work/loadgen stub-embed -listen "0.0.0.0:$STUB_EMBED_PORT" -host "${P}stub-embed.$NS.svc" \
    -host "$(state '.stub_embed_host | sub(":[0-9]+$"; "")')" -cert-out "$dir/cert.pem" -pair /work/stub-embed/pair.pem "${answer[@]}" ${delays[@]+"${delays[@]}"} -documents-latency "$(state .stub_embed_documents.latency)" -key-file "$secrets/stub-embed-key"
  stand_in_cert "${P}stub-embed-cert" "$dir" "$STUB_EMBED_CERT_TRIES" "$job" "$who"
}

stub_legion_publishing() {
  local name=$1 mode=$2 pod
  pod=$(find_pod dispatch) || die "replay-mix $name: kubectl could not list the Dispatch pods to set the Legion daemons' stand-in's publishing to $mode"
  [ -n "$pod" ] || die "replay-mix $name: no running Dispatch pod to set the Legion daemons' stand-in's publishing to $mode"
  copy_exec "$pod" envoy-dispatch "the Legion daemons' stand-in" curl -fsS -X POST --max-time 10 \
    "http://${P}stub-legion.$NS.svc:$STUB_LEGION_PORT/loadgen/publishing?mode=$mode" </dev/null >/dev/null ||
    die "replay-mix $name: the Legion daemons' stand-in did not take publishing mode $mode (above); its log is /work/logs/stub-legion-$name.log in the runner pod"
}

replay_credentials_prepare() {
  local name=$1 script service stopped
  REPLAY_CREDENTIAL_DIR=$RUNNER_SECRETS/mix-$name.$(random_hex 8)
  copy_load_state
  script=$(printf '%s\n/work/loadgen mix-credentials %s -copy %s -out %s -lifetime %s\n' \
    "$COPY_DSN_ENV_PREFIX" "${COPY_TARGET/-dsn-file/-pg-file}" "$COPY_DIR/copy.json" "$REPLAY_CREDENTIAL_DIR" "$ACCOUNT_TOKEN_LIFETIME")
  copy_detached "mix-credentials-$name" "$BACKGROUND_SECONDS" "loadgen mix-credentials" "$script"
  service=$(state .secrets.service_token) || die "reading the replay's service token failed"
  # shellcheck disable=SC2016 # expanded by the runner's sh
  runner_exec -i sh -c 'umask 077; IFS= read -r token && printf "%s\n" "$token" >"$1/service-token"' sh "$REPLAY_CREDENTIAL_DIR" <<<"$service" ||
    die "writing the replay's service token in the runner failed"
  # shellcheck disable=SC2034 # cluster.sh's replay_mix_run and prewindow.sh's replay_prewindow read it
  REPLAY_CREDENTIAL_FLAGS=(-personal-token-file "$REPLAY_CREDENTIAL_DIR/personal-token"
    -service-token-file "$REPLAY_CREDENTIAL_DIR/service-token"
    -broker-token-file "$REPLAY_CREDENTIAL_DIR/broker-token" -broker-key-file "$REPLAY_CREDENTIAL_DIR/broker-key.pem"
    -daemon-broker-tokens-file "$REPLAY_CREDENTIAL_DIR/daemon-broker-tokens.json")
  runner_stop stub-broker TERM || die "stopping the broker before installing replay introspections failed"
  stopped=$(runner_wait stub-broker 60)
  [[ $stopped =~ ^[0-9]+$ ]] || die "waiting for the old broker to stop failed"
  stub_broker_start "$REPLAY_CREDENTIAL_DIR/introspections.json"
}

delivery_settings_give() {
  local name=$1 said
  [ -n "${OPT[merges-per-day]:-}" ] || return 0
  note "replay-mix $name: giving a copy that holds no delivery settings those the merges driver reads (loadgen delivery-settings)"
  said=$(runner_exec /work/loadgen delivery-settings -url "http://${P}dispatch.$NS.svc:8766" \
    -token-file "$REPLAY_CREDENTIAL_DIR/personal-token" -out "$COPY_DIR/delivery-settings.json" 2>&1) ||
    die "replay-mix $name: loadgen delivery-settings gave the copy no delivery settings: $said"
  note "replay-mix $name: $said"
}

REPLAY_SESSION_FLAGS=()
REPLAY_PHASE_SESSION_FLAGS=()
session_list_start() {
  local name=$1 mix=$2 multiple=$3 hour=$4 fewer=$5 registered=${OPT[registered-session-multiple]:-$3} dir=/work/steps/$1
  local old script rec rc given
  REPLAY_SESSION_FLAGS=()
  REPLAY_PHASE_SESSION_FLAGS=(-session-multiple 1)
  given="-registered-session-multiple $registered"
  # A load by agents states in its file how many sessions it registers, and the replay refuses a multiple of them.
  if [ -n "$fewer" ]; then
    given=""
  elif ! awk -v s="$multiple" -v g="$registered" 'BEGIN { exit !(g < s) }'; then
    state_set 'del(.session_list)'
    return 0
  fi
  copy_is_ours "the Service ${P}session-list" ||
    die "replay-mix $name: refusing to start the session-list stand-in: the lock does not give this run the copy"
  script=$(printf '%s\n/work/loadgen roster-sessions -pg-file "$f" -mix %s -copy %s -mix-hour %s -session-multiple %s%s -out %s/roster-sessions.json\n' \
    "$COPY_DSN_ENV_PREFIX" "$mix" "$COPY_DIR/copy.json" "$hour" "$multiple" "${given:+ $given}" "$dir")
  [ -z "${OPT[mix-change]:-}" ] || script="${script%$'\n'} -mix-change $(printf '%q' "${OPT[mix-change]}")"$'\n'
  copy_detached "roster-sessions-$name" 660 "loadgen roster-sessions" "$script"
  rec=$(runner_exec cat "$dir/roster-sessions.json" | jq -c 'del(.ids, .registered_ids)') ||
    die "replay-mix $name: could not read roster-sessions.json: no shared session population was installed"
  old=$(state '.session_list_job // empty')
  if [ -n "$old" ]; then
    runner_stop "$old" TERM || die "replay-mix $name: stopping the preceding session-list failed"
    rc=$(runner_wait "$old" 30)
    [[ $rc =~ ^[0-9]+$ ]] || die "replay-mix $name: the preceding session-list still holds its port"
  fi
  apply_manifest session-list.yaml
  runner_start "session-list-$name" /work/loadgen roster-front -listen 0.0.0.0:8783 \
    -upstream "http://${P}dispatch-listener.$NS.svc:9020" -sessions "$dir/roster-sessions.json"
  stand_in_wait roster-front http 40 "session-list-$name" "replay-mix $name: the session-list stand-in"
  state_set "$ONE_DOCUMENT_JQ"'.session_list = {answer_time: "listener", sessions: ($s | one("the shared session population"))} | .session_list_job = $j' \
    --slurpfile s <(printf '%s' "$rec") --arg j "session-list-$name"
  REPLAY_SESSION_FLAGS=(-roster-sessions "$dir/roster-sessions.json")
  # The pre-window phase of a load by agents replays a day's capture, whose sessions are another count than the roster's.
  [ -n "$fewer" ] || REPLAY_PHASE_SESSION_FLAGS=(-session-multiple "$multiple" -registered-session-multiple "$registered" "${REPLAY_SESSION_FLAGS[@]}")
  note "replay-mix $name: Dispatch sees $(jq '.registered + .added' <<<"$rec") sessions, $(jq .registered <<<"$rec") registered; neither the bus nor the listener registers the added sessions"
}

session_list_registry_live() {
  local name=$1 file=/work/steps/$1/roster-sessions.json id pod answer live=false
  [ -n "$(state '.session_list // empty')" ] || return 0
  id=$(runner_exec cat "$file" | jq -er '.ids[0]') || id=""
  pod=$(find_pod dispatch || true)
  if [ -n "$id" ] && [ -n "$pod" ]; then
    answer=$(kube_read exec "$pod" -c envoy-dispatch -- sh -c \
      'printf "Authorization: Bearer %s\n" "$(cat "$ENVOY_ACCOUNT_TOKEN_FILE")" | curl -fsS --max-time 5 -H @- "$ENVOY_URL/v1/registry/$1"' sh "$id" 2>/dev/null) || answer=""
    live=$(jq -Rs --arg id "$id" 'try (fromjson | .session_id == $id and .state == "live") catch false' <<<"$answer") || live=false
  fi
  state_set '.session_list.sessions.added_registry_live = $live' --argjson live "$live"
  note "replay-mix $name: added session read live through Dispatch's session-list registry: $live"
}
