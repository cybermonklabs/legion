# shellcheck shell=bash
# standins.sh: cluster.sh's stand-ins, sourced by cluster.sh, not executable. Each stand-in answers
# a call the copy's Dispatch would make to an outside service in production (the answerer, the
# model gateway, Google's sign-in, the secrets broker, the merge window's worker, the embedder, the
# Legion daemons, the file store and GitHub), at the times production's record of the mix's named
# day gives, or after a stated fallback where that record lacks the day. cluster.sh's help says
# what each flag does; the functions here use its globals and its common.sh.

# The stub embedder's port in the runner pod (manifests/stub-embed.yaml) and the bound on its
# certificate's appearing there once it starts.
STUB_EMBED_PORT=8443
STUB_EMBED_CERT_TRIES=40
# Production's merge window, as agent-infra's dispatch/Pulumi.prod.yaml:199-221 sets it (at
# d20bd5f8): the repositories it runs for (mergeWindowRepos), its merge bot's modes and group sizes
# (mergeBotModes, mergeBotGroupSizes), and no queue cap and no proven stack, which it sets for no
# repository. A run of --github-fake runs the window for each of these repositories the fake
# serves, since the window needs the GitHub App.
MERGE_WINDOW_REPOS_PRODUCTION=(cybermonklabs/legion theorem-labs/agent-infra)
MERGE_BOT_MODES_PRODUCTION=(cybermonklabs/legion=off)
MERGE_BOT_GROUP_SIZES_PRODUCTION=(cybermonklabs/legion=8)
# Production's merge-group cancel (agent-infra dispatch/Pulumi.prod.yaml:392-394's mergeGroupCancels
# at d20bd5f8): each owner/name/workflow entry it acts on. A run of --github-fake sets it for each
# entry whose repository the fake serves, under a throwaway cancel App at production's
# cancelAppId (manifests/dispatch.yaml), since the cancel's worker runs only beside an entry.
MERGE_GROUP_CANCELS_PRODUCTION=(cybermonklabs/legion/ci.yaml)
# The copy's model gateway, which the command bar's card and Rewrite and Define call: loadgen
# stub-chat in the runner pod (manifests/stub-chat.yaml), which up starts on every run, its port and
# the bound on its certificate's appearing there once it starts. The card's calls take the times
# and tokens of the run's sample of production's answerer runs (--chat-sample), and Rewrite and
# Define's the times of the run's sample of production's runs of them (--gateway-sample), or, where
# the record lacks the named day (--chat-no-record, --gateway-no-record), loadgen stub-chat's
# stated fallbacks.
STUB_CHAT_PORT=8444
STUB_CHAT_CERT_TRIES=40
# The copy's Google sign-in: loadgen stub-identity in the runner pod (manifests/stub-identity.yaml),
# which up starts on every run, its port, the client and the Workspace domain dispatch.yaml's
# DISPATCH_SIGNIN_CLIENT_ID and DISPATCH_SIGNIN_DOMAIN name (no production value: production's
# client and domain are its own), and the directory of its certificate in the runner, which
# runner.yaml's LOADTEST_SIGN_IN_ROOTS names. Each answer of its token endpoint takes the time of
# the run's sample of production's sign-ins (--identity-sample), or, where that record lacks the
# day (--identity-no-record), its stated fallback.
STUB_IDENTITY_PORT=8445
SIGN_IN_CLIENT_ID=dispatch-copy
SIGN_IN_DOMAIN=example.com
STUB_IDENTITY_DIR=/work/stub-identity
# The copy's secrets broker: loadgen stub-broker in the runner pod (manifests/stub-broker.yaml),
# which up starts on every run, its port and the bound on its first line that it serves. It answers
# at times drawn from the run's sample of production's request lines of the routes that call the
# broker (--broker-sample), or, where the record lacks the named day (--broker-no-record), after
# its stated fallback.
STUB_BROKER_PORT=8781
STUB_BROKER_TRIES=40
# Where the Legion daemons' stand-in's sample goes in the runner, the bound on its first answer, in
# tries 3 s apart, and the person who names it in each project's Legion setting, signed in through
# the sign-in stand-in as the runner's people are.
STUB_LEGION_DIR=/work/stub-legion
STUB_LEGION_TRIES=40
STUB_LEGION_ACTOR='loadgen-legion'
# The copy's file store: loadgen stub-file-store in the runner pod behind the Service storage
# (manifests/stub-file-store.yaml), which up starts on every run before any Dispatch pod, on the
# answer time --file-store-no-record states; its port, the bucket dispatch.yaml names, the bound on
# its certificate's appearing, and where the sizes loadgen file-store-rewrite writes for it go in
# the runner.
STUB_FILE_STORE_PORT=8446
STUB_FILE_STORE_BUCKET=dispatch-copy-files
STUB_FILE_STORE_CERT_TRIES=40
STUB_FILE_STORE_DIR=/work/stub-file-store
# Where every stand-in answers what it served since it started, by its stand-ins.json key
# (loadgen's standInServedRoute), which replay-mix reads before and after loadgen run.
STAND_IN_SERVED_ROUTE=/loadgen/served

# github_fake_opts: --github-fake sample|0 names the GitHub fake of the run, with its delay, and
# --github-fake-image the loadtest image by digest whose loadgen serves it; --ci-revisions-seed
# seeds the copy of intake's CI record through the copy's Dispatch, for a build that reads it. It
# sets GITHUB_FAKE_LATENCY and GITHUB_FAKE_IMAGE ("" for a run with no fake). A run with no fake
# runs Dispatch with no GitHub App.
GITHUB_FAKE_LATENCY="" GITHUB_FAKE_IMAGE=""
github_fake_opts() {
  GITHUB_FAKE_LATENCY=${OPT[github-fake]:-} GITHUB_FAKE_IMAGE=${OPT[github-fake-image]:-}
  if [ -z "$GITHUB_FAKE_LATENCY" ]; then
    [ -z "$GITHUB_FAKE_IMAGE${OPT[ci-revisions-seed]:-}" ] ||
      die "up: --github-fake-image and --ci-revisions-seed are only for a run that names the GitHub fake (--github-fake sample|0)"
    return 0
  fi
  valid latency "$GITHUB_FAKE_LATENCY" || die "up: --github-fake '$GITHUB_FAKE_LATENCY' is not sample or 0: the fake's delay"
  [ -n "$GITHUB_FAKE_IMAGE" ] || die "up: --github-fake-image <ref@sha256> is required with --github-fake: the loadtest image whose loadgen github-fake serves the copy's GitHub"
  valid image "$GITHUB_FAKE_IMAGE" || die "up: --github-fake-image '$GITHUB_FAKE_IMAGE' is not registry/repository@sha256:<digest>"
  command -v openssl >/dev/null || die "up needs openssl on PATH to make the run's throwaway App key for the GitHub fake"
}

# stand_in_sample_opts: each stand-in up starts takes its answer time from production's record of
# the named day, --<name>-sample FILE, or, where that record lacks the day, --<name>-no-record WHY,
# the words that say so, which become its fallback's reason (stand_in_answer_opts): --chat-*,
# --gateway-*, --broker-* and --identity-* on every run, --merge-window-* with --github-fake
# (loadgen stub-chat -sample and -gateway-sample, stub-broker -sample, stub-identity -sample and
# stub-merge-window -sample say each shape).
stand_in_sample_opts() {
  local name
  [ -n "$GITHUB_FAKE_LATENCY" ] || [ -z "${OPT[merge-window-sample]:-}${OPT[merge-window-no-record]:-}" ] ||
    die "up: --merge-window-sample and --merge-window-no-record are only for a run that names the GitHub fake (--github-fake sample|0), whose merge window they time"
  for name in chat gateway broker identity; do stand_in_answer_opts up "$name"; done
  [ -z "$GITHUB_FAKE_LATENCY" ] || stand_in_answer_opts up merge-window
}

# stand_in_answer_opts CMD NAME: CMD's --NAME-sample FILE or --NAME-no-record WHY, exactly one:
# the sample a file of at most 1 MiB, which a ConfigMap carries (run-job's, and
# stub-merge-window-sample), and the words not blank and of the words kind, which a manifest
# carries (stub-merge-window.yaml). A fallback stands only where production's record lacks the
# day, so neither flag is refused.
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

# sample_file_ok CMD FLAG: --FLAG names a file of at most 1 MiB, which a ConfigMap carries (run-job's,
# and stub-merge-window-sample), or CMD dies naming it.
sample_file_ok() {
  local cmd=$1 flag=$2 file=${OPT[$2]} size
  [ -f "$file" ] || die "$cmd: --$flag '$file' is not a file"
  size=$(wc -c <"$file") || die "$cmd: could not read --$flag '$file'"
  ((size <= 1048576)) ||
    die "$cmd: --$flag '$file' is $size bytes, over the ConfigMap's 1 MiB (1048576-byte) limit; it cannot be carried in a ConfigMap"
}

# named_day FILE KIND: the named day FILE's lines are of, "FROM TO" in RFC 3339 UTC: a mix's
# source.from and source.to (KIND mix), else FILE's from and to, which a webhook rates file states
# and a sample states where its day is a window other than its UTC date, else its day's UTC date
# (loadgen's stubSample). The mix's day runs 04:00Z to 04:00Z, so a sample of the mix's UTC date is
# of another day. Fails where FILE states no day.
named_day() {
  local file=$1 kind=$2 text from="" to="" day=""
  if [ "$kind" = mix ]; then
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

# named_day_check CMD MIX FLAG...: each --FLAG of OPT that names a file is of MIX's named day, the one
# the run replays, since each stand-in answers at that day's times and the sender sends that day's
# deliveries; CMD dies naming the first that is not, its day and the mix's, before anything is made.
named_day_check() {
  local cmd=$1 mix=$2 want got flag
  shift 2
  want=$(named_day "$mix" mix) || die "$cmd: --mix '$mix' states no named day (source.from and source.to)"
  for flag in "$@"; do
    [ -n "${OPT[$flag]:-}" ] || continue
    got=$(named_day "${OPT[$flag]}" file) || die "$cmd: --$flag '${OPT[$flag]}' states no named day (from and to, or day)"
    [ "$got" = "$want" ] ||
      die "$cmd: --$flag '${OPT[$flag]}' is of ${got/ / to }, not of the mix's named day, ${want/ / to } (--mix '$mix'): the run replays that day, and each stand-in answers at its times; nothing was started"
  done
}

# named_days_check MIX: each sample up was given (state.json named_days) is of MIX's named day, or
# replay-mix dies naming the first that is not, before anything of the replay is made.
named_days_check() {
  local mix=$1 want text flag from to
  want=$(named_day "$mix" mix) || die "replay-mix: --mix '$mix' states no named day (source.from and source.to)"
  text=$(state 'if has("named_days") then .named_days | to_entries[] | "\(.key) \(.value)" else "none" end') ||
    die "replay-mix: reading each sample's named day from $STATE failed"
  [ "$text" != none ] ||
    die "replay-mix: run $RUN's state.json records no sample's named day: a cluster.sh from before it recorded them brought the copy up, so its samples cannot be held to the mix's day; bring the copy up again"
  while read -r flag from to; do
    [ -n "$flag" ] || continue
    [ "$from $to" = "$want" ] ||
      die "replay-mix: up's --$flag of run $RUN is of $from to $to, not of the mix's named day, ${want/ / to } (--mix '$mix'): the run replays that day, and each stand-in answers at its times; nothing was started"
  done <<<"$text"
}

# stand_in_describe CMD BIN NAME ANSWERS FLAG=OPTION...: what the loadgen BIN prints for stub-NAME
# -describe, given each --FLAG's value as its OPTION (a sample's file, or the no-record words): the
# answer time of each stand-in it serves, as stand-ins.json carries it, at the jq paths ANSWERS (.
# for the one answer time of a stand-in that serves one). loadgen's refusal stops CMD, naming what
# it was given.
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

# stand_in_says ANSWER: a stand-in's answer time (state.json stub_chat, stub_model_gateway,
# stub_merge_window, stub_broker or stub_embed) in words.
stand_in_says() {
  jq -r 'if .answer_time == "sample" then "drawn from \(.answers) answers of production'"'"'s on \(.day) (\(.source)), p50 \(.p50_seconds)s, p95 \(.p95_seconds)s"
    else "the fallback \(.latency), since \(.why)" end' <<<"$1"
}

# stand_in_answer_args VAR KEY PREFIX LOCAL REMOTE: into the array VAR, the loadgen flags that give
# a stand-in the answer time state.json KEY records: for a sample, -PREFIXsample REMOTE, the file
# put into the runner from LOCAL; for the fallback, -PREFIXno-record with its words and
# -PREFIXlatency.
stand_in_answer_args() {
  local -n into=$1
  local key=$2 prefix=$3 local_file=$4 remote=$5
  if [ "$(state ".$key.answer_time")" = sample ]; then
    runner_put "$local_file" "$remote"
    into+=("-${prefix}sample" "$remote")
  else
    into+=("-${prefix}no-record" "$(state ".$key.why")" "-${prefix}latency" "$(state ".$key.latency")")
  fi
}

# A bound stand-in logs this prefix only after writing its certificate, if it has one.
stand_in_wait() {
  local kind=$1 scheme=$2 tries=$3 job=$4 who=$5 attempt
  for ((attempt = 0; attempt < tries; attempt++)); do
    if kube_read exec "$RUNNER_POD" -c runner -- grep -qF "loadgen stub-$kind: serving $scheme://" "/work/logs/$job.log" 2>/dev/null; then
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

# stub_chat_start: the copy's answerer and Rewrite and Define's model gateway, loadgen stub-chat in
# the runner pod behind the Service stub-chat, with the run's throwaway token by file
# (runner_start -t), at the answer times up recorded (state.json stub_chat and stub_model_gateway):
# each sample's, put into the runner, or the fallback. Its certificate goes into ConfigMap
# stub-chat-cert, which every Dispatch pod and migrate Job mounts as its SSL_CERT_DIR, so up runs
# it before any of them starts.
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

# sign_in_issuer_place: the Service the copy's Dispatch signs people in at (manifests/stub-identity.yaml),
# applied before any Dispatch renders, and its cluster IP into state.json (sign_in_issuer_ip),
# which each Dispatch pod's hostAliases resolve the host of production's issuer to.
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

# file_store_place: the Service the copy's Dispatch reaches its file store at
# (manifests/stub-file-store.yaml), applied before any Dispatch renders, and its cluster IP into
# state.json (file_store_ip). Dispatch's Cloud Storage client dials storage.<its universe>, and
# the universe is the namespace's, so the host is storage.<namespace>.svc.cluster.local whatever
# the run's names: each Dispatch pod and migrate Job resolves it to this run's Service by its
# hostAliases, and a run with a name of its own reaches its own stand-in.
file_store_place() {
  local ip
  copy_is_ours "the Service ${P}storage" ||
    die "up: refusing to place the copy's file store stand-in: the lock does not give this run the copy (above)"
  apply_manifest stub-file-store.yaml
  ip=$(kube_read get service "${P}storage" -o 'jsonpath={.spec.clusterIP}') ||
    die "up: kubectl could not read the cluster IP of Service ${P}storage"
  valid ip "$ip" || die "up: Service ${P}storage has no cluster IP the Dispatch pods can resolve storage.$NS.svc.cluster.local to: '$ip'"
  # shellcheck disable=SC2016 # $i is jq's variable
  state_set '.file_store_ip = $i' --arg i "$ip"
}

# stub_identity_start: the copy's Google sign-in, loadgen stub-identity in the runner pod behind the
# Service stub-identity, for the client and domain dispatch.yaml names with the run's client secret
# by file (runner_start -i), at the answer time up recorded (state.json stub_identity): the
# sample's, put into the runner, or the fallback. It makes its signing key and certificate as it
# starts and keeps them in its memory; its certificate goes into ConfigMap stub-identity-cert,
# which every Dispatch pod, migrate Job and drive mounts, so up runs it before any of them starts.
# Its certificate covers its Service's name, which other pods dial, and 127.0.0.1, which the
# runner's own people dial (manifests/runner.yaml).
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

# stub_broker_start: the copy's secrets broker, loadgen stub-broker in the runner pod behind the
# Service stub-broker, with the run's throwaway token by file (runner_start -b), which the copy's
# Dispatch presents as its account token, at the answer time up recorded (state.json stub_broker).
# up runs it before any Dispatch pod starts, and waits for its log's line that it serves, which it
# writes once it holds its port.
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

# legion_file_store_opts: up's flags of the Legion daemons' and the file store's stand-ins, each
# refused by name before anything is taken. --legion-sample FILE is production's whole read lines of
# one day (loadgen stub-legion -h gives the shape), of at most 1 MiB, which a ConfigMap carries;
# replay-mix needs it, since the stand-in answers and publishes from it. The file store answers at
# the times of --file-store-sample FILE, Dispatch's request lines of the named day of the routes
# that call it (loadgen stub-file-store -h gives the shape), of at most 1 MiB, or, where that record
# lacks the day, after a stated fallback (--file-store-latency, else loadgen's), which
# --file-store-no-record WHY, one line of text, states why. openssl makes the file store's
# throwaway service account.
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

# stub_file_store_start: the copy's file store, loadgen stub-file-store in the runner pod behind the
# Service storage (file_store_place), at the answer time up recorded (state.json stub_file_store):
# the sample's, put into the runner, or the fallback. It holds the bucket dispatch.yaml names and
# admits the run's throwaway service account, which goes into Secret stub-file-store-account; its
# certificate goes into ConfigMap stub-file-store-cert. Every Dispatch pod and migrate Job mounts
# both, so up runs it before any of them starts. The certificate covers the host Dispatch dials,
# storage.<namespace>.svc.cluster.local.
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

# stub_legion_tokens_apply: for a run given --legion-sample, the run's bearer of each of its
# projects (state.json secrets.stub_legion_tokens) into Secret stub-legion-tokens, a file of each
# project's key, which every Dispatch pod mounts as DISPATCH_LEGION_STATE_TOKEN_DIR.
stub_legion_tokens_apply() {
  [ -n "$(state '.stub_legion // empty | .answer_time')" ] || return 0
  # shellcheck disable=SC2016 # $ns, $l, $r and $p are jq's variables
  jq --arg ns "$NS" --arg l "$RUN_LABEL" --arg r "$RUN" --arg p "$P" '{apiVersion: "v1", kind: "Secret", type: "Opaque",
      metadata: {name: ($p + "stub-legion-tokens"), namespace: $ns, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r}},
      data: (.secrets.stub_legion_tokens | map_values(@base64))}' "$STATE" | kube "${SSA[@]}" >/dev/null ||
    die "up: kubectl could not apply Secret ${P}stub-legion-tokens"
}

# github_fake_start: for a run that names the GitHub fake, before the copy's Dispatch starts, so its
# first call to GitHub reaches the fake: the copy's pull request heads at its multiple (loadgen
# pr-heads in the runner, which lists every head in seeded-heads.json and writes none twice, and
# on the copy of a seed, which holds none, first writes one for each clone issue in production's
# merge window repositories, so the window below has them), then
# the fake's Deployment and Service, serving an installation for each owner of those heads'
# repositories, and reading the copy's open and merged heads from the copy's database at its start
# (-pg-file, the DSN its pod composes from the run's address and login), from which it answers each
# repository's open pull requests and finds its merged ones in a search. Then production's merge
# window for each of its repositories the fake serves (MERGE_WINDOW_REPOS_PRODUCTION, its bot at
# production's settings): its conflict worker, loadgen stub-merge-window, rolled out at the answer
# time up recorded (state.json stub_merge_window), the sample's carried in ConfigMap
# stub-merge-window-sample, and each Dispatch Deployment rendered again at 0 replicas naming the
# window, before dispatch_start, which its callers run next, starts any.
github_fake_start() {
  [ -n "$(state '.github_fake // empty | .latency')" ] || return 0
  local script repos heads=$RUN_DIR/tmp/seeded-heads.json r e window="" modes="" sizes=""
  note "github fake: writing the copy's pull request heads at its multiple (loadgen pr-heads)"
  # shellcheck disable=SC2016 # $f is the runner's sh variable
  script=$(printf '# pr-heads\n%s\n/work/loadgen pr-heads -pg-file "$f" -copy %s -out %s -seed-repos %s\n' "$COPY_DSN_ENV_PREFIX" "$COPY_DIR/copy.json" "$COPY_DIR/seeded-heads.json" "$(IFS=,; echo "${MERGE_WINDOW_REPOS_PRODUCTION[*]}")")
  copy_detached pr-heads 7200 "loadgen pr-heads" "$script"
  mkdir -p -- "$RUN_DIR/tmp"
  runner_exec cat "$COPY_DIR/seeded-heads.json" >"$heads" || die "github fake: could not read the runner's $COPY_DIR/seeded-heads.json"
  repos=$(jq -r '[.heads[].repo] | unique | join(",")' "$heads") ||
    die "github fake: the runner's $COPY_DIR/seeded-heads.json is not loadgen pr-heads' list"
  valid repos "$repos" || die "github fake: the copy's heads name no repository the fake can serve ('$repos')"
  # shellcheck disable=SC2016 # $r is jq's variable
  state_set '.github_fake.repos = $r' --arg r "$repos"
  apply_manifest github-fake.yaml
  kube_for 600 rollout status "deployment/${P}github-fake" --timeout=540s >/dev/null || die "the GitHub fake (deployment ${P}github-fake) was not ready within 9 min"
  note "github fake: serving the copy's $(tr ',' '\n' <<<"$repos" | wc -l | tr -d ' ') repositories at -latency $(state .github_fake.latency)"
  # The fake's repositories are the copy's heads' as the copy holds them, after its scrub renamed
  # each private project's, so the window names only a repository the copy's server holds by name.
  for r in "${MERGE_WINDOW_REPOS_PRODUCTION[@]}"; do
    if [[ ",${repos,,}," == *",${r,,},"* ]]; then
      window+="${window:+,}$r"
    else
      note "merge window: the copy holds no head of production's merge window repository $r under that name (none, or its project is private and the scrub renamed it), so the copy's window runs without it"
    fi
  done
  # Production's merge-group cancel for each of its entries whose repository the fake serves.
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
  for e in "${MERGE_BOT_MODES_PRODUCTION[@]}"; do [[ ",${window,,}," != *",${e%%=*},"* ]] || modes+="${modes:+,}$e"; done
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
  kube_for 600 rollout status "deployment/${P}stub-merge-window" --timeout=540s >/dev/null ||
    die "the merge window's stand-in worker (deployment ${P}stub-merge-window) was not ready within 9 min"
  apply_dispatch
  note "merge window: the copy's Dispatch runs production's merge window for $window (bot ${modes:-off}, sizes ${sizes:-none}, no queue cap), asking loadgen stub-merge-window, which answers each question clean, its answer time $(stand_in_says "$(state '.stub_merge_window | tojson')")"
}

# ci_revisions_seed_run: for a run of --ci-revisions-seed, once the copy's Dispatch serves, the copy
# of intake's CI record for every head of seeded-heads.json, through Dispatch's own reader (loadgen
# ci-revisions-seed, which declares ENVOY_CI_REVISIONS from production's row at the copy's three
# replicas and fails when Dispatch's durable takes no revision or a results read answers a head
# from no copy).
ci_revisions_seed_run() {
  [ "$(state '.github_fake.ci_revisions_seed // false')" = true ] || return 0
  local script
  note "intake's record: seeding the copy of intake's CI record for every head (loadgen ci-revisions-seed)"
  script=$(printf '# ci-revisions-seed\n/work/loadgen ci-revisions-seed -nats nats://nats.%s.svc:4222 -heads %s -dispatch http://dispatch.%s.svc:8766 -replicas 3 -out %s\n' \
    "$NS" "$COPY_DIR/seeded-heads.json" "$NS" "$COPY_DIR/ci-revisions-seed.json")
  copy_detached ci-revisions-seed 7200 "loadgen ci-revisions-seed" "$script"
}

# replay_stand_ins DIR: stand-ins.json, the answer time of each stand-in the run's copy calls in
# place of an outside service production calls, from state.json, for the report: under merge_window
# (the merge window's worker, under --github-fake once the fake serves a repository of it), chat
# (the answerer's model, every run), model_gateway (the model gateway Rewrite and Define call, every
# run), identity (Google's sign-in, its token endpoint, every run), secrets_broker (the secrets
# broker, every run), embed and embed_documents (the embedder's meaning searches and its document
# embedding calls, every replay-mix), legion (the Legion daemons, with --legion-sample) and
# file_store (the file store, every run), each a sample's {answer_time: "sample", day, source,
# answers, p50_seconds, p95_seconds} or the fallback's {answer_time: "fallback", latency, why}; a
# stand-in the run does not start is absent. Each carries served, what it served from the window's
# start to its end (DIR's stand-ins-served-start.json and -end.json, stand_in_served): the answers,
# refusals, abandoned calls and failed publishes between the two reads, or alive false with no
# count where either read found no stand-in, lacked a count, or found a count that went back, as a
# restarted one's does.
replay_stand_ins() {
  local start end
  start=$(cat -- "$1/stand-ins-served-start.json" 2>/dev/null) || start='{}'
  end=$(cat -- "$1/stand-ins-served-end.json" 2>/dev/null) || end='{}'
  jq --argjson start "$start" --argjson end "$end" '["answered", "refused", "abandoned", "failed_publishes"] as $counts
    | {merge_window: (if .github_fake.merge_window != null then .stub_merge_window else null end), chat: .stub_chat,
      model_gateway: .stub_model_gateway, identity: .stub_identity, secrets_broker: .stub_broker, embed: .stub_embed,
      embed_documents: .stub_embed_documents, legion: .stub_legion, file_store: .stub_file_store}
    | with_entries(select(.value != null))
    | with_entries(.key as $k | $start[$k] as $s | $end[$k] as $e
        | .value.served = (if $s.alive == true and $e.alive == true
              and all($counts[]; ($s[.] | type) == "number" and ($e[.] | type) == "number" and $e[.] >= $s[.])
            then {alive: true} + ([$counts[] | {(.): ($e[.] - $s[.])}] | add)
            else {alive: false} + ([$counts[] | {(.): 0}] | add) end))' "$STATE"
}

# stand_in_served_rows: each stand-in the run started, by its stand-ins.json key, and its address,
# where it answers what it served (STAND_IN_SERVED_ROUTE), as a Dispatch pod reaches it.
stand_in_served_rows() {
  printf '%s %s\n' chat "https://${P}stub-chat.$NS.svc:$STUB_CHAT_PORT" model_gateway "https://${P}stub-chat.$NS.svc:$STUB_CHAT_PORT" \
    identity "https://${P}stub-identity.$NS.svc:$STUB_IDENTITY_PORT" secrets_broker "http://${P}stub-broker.$NS.svc:$STUB_BROKER_PORT" \
    file_store "https://storage.$NS.svc.cluster.local"
  [ "$(state '.github_fake.merge_window != null')" != true ] || printf 'merge_window http://%sstub-merge-window.%s.svc:%s\n' "$P" "$NS" "$STUB_MERGE_WINDOW_PORT"
  [ -z "$(state '.stub_embed // empty | .answer_time')" ] ||
    printf 'embed https://%sstub-embed.%s.svc:%s\nembed_documents https://%sstub-embed.%s.svc:%s\n' "$P" "$NS" "$STUB_EMBED_PORT" "$P" "$NS" "$STUB_EMBED_PORT"
  [ -z "$(state '.stub_legion // empty | .answer_time')" ] || printf 'legion http://%sstub-legion.%s.svc:%s\n' "$P" "$NS" "$STUB_LEGION_PORT"
}

# stand_in_served NAME PHASE: what each stand-in of the run served so far (stand_in_served_rows),
# each address read once from one Dispatch pod, an https stand-in on its own certificate (curl -k),
# into steps/NAME/stand-ins-served-PHASE.json: {key: {alive, answered, refused, abandoned,
# failed_publishes}}, alive false where the read failed or its answer names no such key. Where the
# rows cannot be read it writes no file, which replay_stand_ins reads as no stand-in alive.
stand_in_served() {
  local name=$1 phase=$2 pod key url rows out='{}'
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
    # shellcheck disable=SC2016 # $k and $a are jq's variables
    out=$(jq -c --arg k "$key" --arg a "${answers[$url]}" '. + {($k): (($a | try fromjson catch null) as $s
        | if ($s | type) == "object" and ($s[$k] | type) == "object" then $s[$k] | {alive: (.alive == true), answered, refused, abandoned, failed_publishes}
          else {alive: false, answered: 0, refused: 0, abandoned: 0, failed_publishes: 0} end)}' <<<"$out")
  done <<<"$rows"
  printf '%s\n' "$out" >"$RUN_DIR/steps/$name/stand-ins-served-$phase.json"
}

# file_store_rewrite NAME: before replay-mix NAME's window, loadgen file-store-rewrite in the runner
# on the copy's DSN (runner_start -C) gives each version whose row holds no bytes, whose object is
# production's, the sum of generated bytes of its recorded size, and writes the sizes where the
# file store's stand-in reads them, so a read of such a version gets those bytes. A rewrite that
# fails stops the run: every such read would be refused.
file_store_rewrite() {
  local name=$1 job=file-store-rewrite-$1 rc
  endpoints "$job"
  note "replay-mix $name: giving each version whose row holds no bytes generated bytes of its size in the file store's stand-in (loadgen file-store-rewrite)"
  runner_start -C "$JOB_SECRETS" "$job" /work/loadgen file-store-rewrite -pg-file "$JOB_SECRETS/pg-url" -sizes-out "$STUB_FILE_STORE_DIR/sizes.json"
  rc=$(runner_wait "$job" "$BACKGROUND_SECONDS" "$RUN_DIR/steps/$name")
  [ "$rc" = 0 ] || die "replay-mix $name: loadgen file-store-rewrite ended with $rc, so a read of a version whose row holds no bytes would be refused; see $RUN_DIR/steps/$name/$job.log"
}

# stub_legion_start NAME RATE: the copy's Legion daemons for replay-mix NAME: loadgen stub-legion in
# the runner pod as the job stub-legion-NAME behind the Service stub-legion, on up's --legion-sample,
# the run's bearers reaching it on its start's standard input (runner_start -l), publishing each
# project's day on the copy's NATS RATE times (the run's --rate-multiple) until replay-mix stops it.
# Once a Dispatch pod reaches it, loadgen legion-settings in the runner gives each project of the
# sample the stand-in's URL as its Legion setting through Dispatch's own route, as the person
# STUB_LEGION_ACTOR, which has its intake read the project whole there; a project the copy lacks,
# as a seed does, is made first.
stub_legion_start() {
  local name=$1 rate=$2 job=stub-legion-$1 url secrets pod
  url=http://${P}stub-legion.$NS.svc:$STUB_LEGION_PORT
  copy_is_ours "the Service ${P}stub-legion and each project's Legion setting" ||
    die "replay-mix: refusing to start the Legion daemons' stand-in: the lock does not give this run the copy (above)"
  apply_manifest stub-legion.yaml
  runner_exec mkdir -p "$STUB_LEGION_DIR" || die "replay-mix: mkdir $STUB_LEGION_DIR in the runner failed"
  runner_put "$RUN_DIR/tmp/legion-sample.json" "$STUB_LEGION_DIR/sample.json"
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  runner_start -l "$secrets" "$job" /work/loadgen stub-legion -listen "0.0.0.0:$STUB_LEGION_PORT" -sample "$STUB_LEGION_DIR/sample.json" \
    -token-file "$secrets/stub-legion-tokens" -nats "nats://${P}nats.$NS.svc:4222" -multiple "$rate" -dispatch-url "http://${P}dispatch.$NS.svc:8766"
  pod=$(find_pod dispatch || true)
  [ -n "$pod" ] || die "replay-mix $name: no running Dispatch pod to name the Legion daemons' stand-in in each project's setting"
  stand_in_wait legion http "$STUB_LEGION_TRIES" "$job" "replay-mix $name: the Legion daemons' stand-in"
  runner_exec /work/loadgen legion-settings -dispatch-url "http://${P}dispatch.$NS.svc:8766" -state-url "$url" -person "$STUB_LEGION_ACTOR" \
    -projects "$(state '[.stub_legion_projects[].project] | join(",")')" ||
    die "replay-mix $name: loadgen legion-settings did not name the Legion daemons' stand-in in each project's Legion setting (above)"
  note "replay-mix $name: each project's Legion daemon is loadgen stub-legion, publishing $rate times each one's day ($(state '[.stub_legion_projects[] | "\(.project): \(.events_per_day) events and \(.whole_reads_per_day) whole reads"] | join("; ")')), its answer time $(stand_in_says "$(state '.stub_legion | tojson')")"
}

# stub_embed_check_opts CMD: the stub embedder's flags of replay-mix or tenfold (CMD), each refused
# by name before anything is made.
stub_embed_check_opts() {
  local cmd=$1
  # Every run embeds through the copy's stub embedder, from its start (stub_embed_start), at the
  # answer time of --embed-sample, or of --embed-no-record's fallback, --stub-embed-latency, and
  # answers each document embedding call after --stub-embed-documents-latency, which production's
  # record holds no line of.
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

# stub_embed_start NAME: the copy's stub embedder for replay-mix NAME, which every replay-mix starts
# from its own start: the run's throwaway key made once (state.json secrets.stub_embed_key) and the
# answer times loadgen stub-embed -describe gives: a meaning search's for --embed-sample, or for
# --embed-no-record and --stub-embed-latency (state.json stub_embed), which brings the # @stubembed
# blocks of dispatch.yaml, dispatch-migrate.yaml and secrets.yaml.tmpl into every render, and a
# document embedding call's, --stub-embed-documents-latency's fallback (stub_embed_documents); the
# Secret applied again with the key; loadgen stub-embed started in the runner pod as the job
# stub-embed-NAME behind the Service stub-embed, its key reaching it on its start's standard input
# (runner_start -k); its certificate, once the stub holds its port, into ConfigMap stub-embed-cert
# (stand_in_cert); then each Dispatch Deployment rolled to the render that names the embedder
# (dispatch_roll). With --embed-query-delays FILE the file goes into the runner and to loadgen
# stub-embed -query-delays.
stub_embed_start() {
  local name=$1 job=stub-embed-$1 dir=/work/stub-embed/$1 secrets answer=() described i delays=()
  copy_is_ours "the run's Secret and the Service ${P}stub-embed" ||
    die "replay-mix: refusing to start the stub embedder: the lock does not give this run the copy (above)"
  described=$(stand_in_describe replay-mix "$LOADGEN" embed '.embed, .embed_documents' embed-sample=-sample embed-no-record=-no-record \
    stub-embed-latency=-latency stub-embed-documents-latency=-documents-latency) || exit 1
  note "replay-mix $name: starting the copy's stub embedder (loadgen stub-embed) in the runner pod, behind the Service stub-embed"
  if [ -z "$(state '.secrets.stub_embed_key // empty')" ]; then
    # shellcheck disable=SC2016 # $k is jq's variable
    state_set '.secrets.stub_embed_key = $k' --rawfile k <(random_hex 32)
  fi
  # shellcheck disable=SC2016 # $e is jq's variable
  state_set '.stub_embed = $e.embed | .stub_embed_documents = $e.embed_documents' --argjson e "$described"
  apply_manifest secrets.yaml.tmpl
  apply_manifest stub-embed.yaml
  runner_exec mkdir -p "$dir" || die "replay-mix: mkdir $dir in the runner failed"
  stand_in_answer_args answer stub_embed "" "${OPT[embed-sample]:-}" "$dir/sample.json"
  if [ -n "${OPT[embed-query-delays]:-}" ]; then
    runner_put "${OPT[embed-query-delays]}" "$dir/query-delays"
    delays=(-query-delays "$dir/query-delays")
  fi
  secrets=$RUNNER_SECRETS/$job.$(random_hex 8)
  runner_start -k "$secrets" "$job" /work/loadgen stub-embed -listen "0.0.0.0:$STUB_EMBED_PORT" -host "${P}stub-embed.$NS.svc" \
    -cert-out "$dir/cert.pem" "${answer[@]}" ${delays[@]+"${delays[@]}"} -documents-latency "$(state .stub_embed_documents.latency)" -key-file "$secrets/stub-embed-key"
  stand_in_cert "${P}stub-embed-cert" "$dir" "$STUB_EMBED_CERT_TRIES" "$job" "replay-mix $name: the stub embedder"
  for i in $(dispatch_roll_order); do dispatch_roll "$i"; done
  note "replay-mix $name: the copy's Dispatch embeds through the stub embedder, a meaning search's answer time $(stand_in_says "$(jq -c .embed <<<"$described")"), a document embedding call's $(stand_in_says "$(jq -c .embed_documents <<<"$described")")"
}

# stub_legion_publishing NAME MODE: the Legion daemons' stand-in of replay-mix NAME told what it
# publishes from now on (POST /loadgen/publishing?mode=MODE at its Service, sent from a Dispatch pod,
# which reaches it): hold, nothing; phase&copies=M&for=T, the day at multiple 1 for T, each message
# M times with its own message id; window, the run's multiple. The stand-in's refusal stops the run,
# naming MODE: the Legion intake's count would follow neither the phase nor the run's multiple.
stub_legion_publishing() {
  local name=$1 mode=$2 pod
  pod=$(find_pod dispatch) || die "replay-mix $name: kubectl could not list the Dispatch pods to set the Legion daemons' stand-in's publishing to $mode"
  [ -n "$pod" ] || die "replay-mix $name: no running Dispatch pod to set the Legion daemons' stand-in's publishing to $mode"
  copy_exec "$pod" envoy-dispatch "the Legion daemons' stand-in" curl -fsS -X POST --max-time 10 \
    "http://${P}stub-legion.$NS.svc:$STUB_LEGION_PORT/loadgen/publishing?mode=$mode" </dev/null >/dev/null ||
    die "replay-mix $name: the Legion daemons' stand-in did not take publishing mode $mode (above); its log is /work/logs/stub-legion-$name.log in the runner pod"
}

# Mint only on the guarded finished copy, then restart the broker before it sees any replay token.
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

# delivery_settings_give NAME: for replay-mix NAME with --merges-per-day, once the copy's Dispatch
# and the GitHub fake serve and replay_credentials_prepare has made the replay's personal token,
# before the pre-window phase and the window, whose merges drivers read the copy's delivery
# settings: loadgen delivery-settings in the runner gives a copy that holds none those of
# theorem-labs/agent-infra through Dispatch's own route, as that token's bearer, and keeps its
# record beside the copy ($COPY_DIR/delivery-settings.json, which each driver reads,
# -merge-settings), where a later replay-mix on the copy finds it. A refusal stops the run, naming
# the command's message.
delivery_settings_give() {
  local name=$1 said
  [ -n "${OPT[merges-per-day]:-}" ] || return 0
  note "replay-mix $name: giving a copy that holds no delivery settings those the merges driver reads (loadgen delivery-settings)"
  said=$(runner_exec /work/loadgen delivery-settings -url "http://${P}dispatch.$NS.svc:8766" \
    -token-file "$REPLAY_CREDENTIAL_DIR/personal-token" -out "$COPY_DIR/delivery-settings.json" 2>&1) ||
    die "replay-mix $name: loadgen delivery-settings gave the copy no delivery settings: $said"
  note "replay-mix $name: $said"
}
