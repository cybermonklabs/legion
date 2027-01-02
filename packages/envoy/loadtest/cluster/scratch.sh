# shellcheck shell=bash

cmd_instance() {
  local outer=()
  while [ $# -gt 0 ] && [[ $1 == --* ]]; do
    case $1 in
      --namespace | --instance-prefix | --tool-configmap | --tool-key | --scratch-sql-image)
        [ $# -ge 2 ] || die "instance: $1 needs a value"
        outer+=("$1" "$2")
        shift 2
        ;;
      *) die "instance takes no $1 before VERB (see cluster.sh --help)" ;;
    esac
  done
  parse "namespace instance-prefix tool-configmap tool-key scratch-sql-image" "" ${outer[@]+"${outer[@]}"}
  scratch_tool_opts instance
  [ $# -ge 1 ] || die "instance: VERB is required, one of$SCRATCH_SQL_VERBS"
  RUN=""
  scratch_sql_run "$@"
}

cmd_catalog() {
  parse "namespace image out restore-service-account" "" "$@"
  positional 0 "no positional arguments"
  local image=${OPT[image]:-} out=${OPT[out]:-} sa=${OPT[restore-service-account]:-$RESTORE_SERVICE_ACCOUNT_DEFAULT} dir=$CLUSTER_ROOT/catalog
  local job manifest log cond="" deadline frame tmp bytes sum chunks
  [ -n "$image" ] || die "catalog: --image <ref@sha256> is required: the loadtest image, whose loadgen reads the Catalog in the Job"
  valid image "$image" || die "catalog: --image '$image' is not registry/repository@sha256:<digest>"
  [ -n "$out" ] || die "catalog: --out FILE is required: where Cloud SQL's SKU list is written"
  [ -d "$(dirname -- "$out")" ] || die "catalog: --out '$out' is in no directory that exists"
  valid pod "$sa" || die "catalog: --restore-service-account '$sa' is not a ServiceAccount name"
  (umask 077 && mkdir -p -- "$dir") || die "catalog: cannot create $dir"
  job=${P}catalog-$(random_hex 4)
  log=$dir/$job.log
  manifest=$(render_manifest "$MANIFESTS/catalog.yaml" "NAMESPACE=$NS" "CATALOG_JOB=$job" "CATALOG_IMAGE=$image" "CATALOG_DEADLINE=$CATALOG_SECONDS" \
    "RESTORE_SERVICE_ACCOUNT=$sa" "OMP_SESSION=") ||
    die "catalog: rendering manifests/catalog.yaml failed (above), so the Catalog was not read"
  note "catalog: reading Cloud SQL's SKU list from the Cloud Billing Catalog API in the Job $job (loadgen catalog-fetch, as $sa); log $log"
  kube create -f - <<<"$manifest" >/dev/null || die "catalog: kubectl create of the Job $job failed, so the Catalog was not read"
  deadline=$(($(now) + CATALOG_SECONDS + 60))
  while :; do
    cond=$(kube_read get job "$job" -o json 2>/dev/null |
      jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | .type][0] // empty' 2>/dev/null) || cond=""
    [ -z "$cond" ] || break
    (($(now) < deadline)) || break
    sleep "$CATALOG_POLL_SECONDS"
  done
  kube_read logs "job/$job" -c catalog >"$log" 2>&1 || note "catalog: reading the log of the Job $job failed; $log holds what kubectl said"
  kube delete job "$job" --ignore-not-found --wait=false >/dev/null 2>&1 || note "catalog: deleting the Job $job failed; kubectl -n $NS delete job $job removes it"
  [ "$cond" = Complete ] ||
    die "catalog: the Job $job $([ -n "$cond" ] && echo "ended $cond" || echo "did not end within $CATALOG_SECONDS s"), so no SKU list was written; the last lines of $log: $(grep -v '^loadtest-file ' "$log" | tail -n 5 | tr '\n' ' ')"
  frame=$(awk -v r="$job" '$1 == "loadtest-file" && $2 == r && $3 == "catalog.json" && $4 == "begin" { print $5, $6, $7; exit }' "$log")
  read -r bytes sum chunks <<<"$frame"
  [[ ${bytes:-} =~ ^[0-9]+$ && ${sum:-} =~ ^[0-9a-f]{64}$ && ${chunks:-} =~ ^[0-9]+$ ]] &&
    [ "$(awk -v r="$job" '$1 == "loadtest-file" && $2 == r && $3 == "catalog.json" && $4 == "end"' "$log" | wc -l)" = 1 ] ||
    die "catalog: the Job $job's log frames no whole catalog.json (loadtest-file $job catalog.json begin ... end); $log holds it"
  tmp=$(mktemp "$out.XXXXXX") || die "catalog: cannot write beside $out"
  if ! awk -v r="$job" -v n="$chunks" '$1 == "loadtest-file" && $2 == r && $3 == "catalog.json" && $4 ~ /^[0-9]+\/[0-9]+$/ {
      if ($4 != (++i "/" n)) exit 1; print $5 } END { if (i != n) exit 1 }' "$log" | base64 -d >"$tmp" ||
    [ "$(wc -c <"$tmp")" != "$bytes" ] || [ "$(sha256sum "$tmp" | cut -d' ' -f1)" != "$sum" ]; then
    rm -f -- "$tmp"
    die "catalog: the catalog.json the Job $job framed does not reassemble to its header's $bytes bytes and sha256 $sum (a chunk missing, out of order or changed), so --out was not written; $log holds it"
  fi
  mv -- "$tmp" "$out" || die "catalog: writing $out failed"
  note "catalog: wrote Cloud SQL's SKU list into $out ($bytes bytes, sha256 $sum)"
}

# shellcheck disable=SC2016
read -r -d '' RECALL_READY_SH <<'SH' || true
slept=0 start=$(date +%s)
sql=$(
  cat <<'SQL'
select 'fill', case when to_regclass('public.search_items_fill') is null then 'true'
  else coalesce((xpath('/row/done/text()', query_to_xml('select bool_and(done) as done from public.search_items_fill', false, true, '')))[1]::text, 'false') end, null, null, null
union all
select 'key', r.relname::text, x.relname::text, k.n, pg_get_indexdef(i.indexrelid, k.n, true)
from pg_index i
join pg_class r on r.oid = i.indrelid
join pg_namespace s on s.oid = r.relnamespace
join pg_class x on x.oid = i.indexrelid
join pg_am a on a.oid = x.relam
cross join lateral generate_series(1, i.indnkeyatts) k(n)
where s.nspname = 'public' and r.relname in ('search_items', 'issues') and a.amname = 'btree'
  and i.indisvalid and i.indisready and i.indislive
order by 1, 3, 4
SQL
)
prog=$(
  cat <<'AWK'
BEGIN {
  FS = "|"
  t[1] = "search_items"; c[1] = "project_key,kind,(author->>'id')"; k[1] = "project_key\034kind\034(author ->> 'id'::text)"
  t[2] = "search_items"; c[2] = "project_key,kind,written_at"; k[2] = "project_key\034kind\034written_at"
  t[3] = "search_items"; c[3] = "project_key,kind,issue_key"; k[3] = "project_key\034kind\034issue_key"
  t[4] = "issues"; c[4] = "project_key,status"; k[4] = "project_key\034status"
}
$1 == "fill" { fill = $2 }
$1 == "key" {
  d = $5
  for (f = 6; f <= NF; f++) d = d "|" $f
  i = $2 SUBSEP $3
  if (i in cols) cols[i] = cols[i] "\034" d
  else cols[i] = d
  table[i] = $2
}
END {
  if (fill != "true") { print "search_items_fill"; exit }
  for (j = 1; j <= 4; j++) {
    found = 0
    for (i in cols) if (table[i] == t[j] && cols[i] == k[j]) found = 1
    if (!found) { print "pass_index:" t[j] "(" c[j] ")"; exit }
  }
}
AWK
)
while :; do
  if out=$(psql -X -At -v ON_ERROR_STOP=1 -c "$sql" 2>&1); then
    missing=$(printf '%s\n' "$out" | awk "$prog")
  else
    missing=readiness_query
  fi
  waited=$(($(date +%s) - start))
  [ "$waited" -ge "$slept" ] || waited=$slept
  if [ -z "$missing" ]; then
    echo "WAIT|ready|$(date -u +%Y-%m-%dT%H:%M:%SZ)|$waited"
    exit 0
  fi
  if [ "$waited" -ge "$max" ]; then
    [ "$missing" != readiness_query ] || printf '%s\n' "$out"
    echo "WAIT|not_ready|$missing|$waited"
    exit 124
  fi
  sleep 30
  slept=$((slept + 30))
done
SH

cmd_recall() {
  local -a argv=("$@") rest=() check_args=() check_envs=() inputs=()
  local i
  for ((i = 0; i < ${#argv[@]}; i++)); do
    case ${argv[i]} in
      --check-arg | --check-env | --check-input)
        ((i + 1 < ${#argv[@]})) || die "recall: ${argv[i]} needs a value"
        case ${argv[i]} in
          --check-arg) check_args+=("${argv[i + 1]}") ;;
          --check-env) check_envs+=("${argv[i + 1]}") ;;
          *) inputs+=("${argv[i + 1]}") ;;
        esac
        i=$((i + 1))
        ;;
      *) rest+=("${argv[i]}") ;;
    esac
  done
  parse "namespace instance instance-file check-binary command-file check-commit check-dsn-env name image deadline ready-max" "dry-run" ${rest[@]+"${rest[@]}"}
  positional 0 "no positional arguments"
  local inst=${OPT[instance]:-} file=${OPT[instance-file]:-} binary=${OPT[check-binary]:-} command=${OPT[command-file]:-}
  local commit=${OPT[check-commit]:-} dsn_env=${OPT[check-dsn-env]:-DATABASE_URL} run=${OPT[name]:-$RUN_NAME}
  local image=${OPT[image]:-${LOADTEST_IMAGE:-}} deadline=${OPT[deadline]:-} loadgen=${LOADTEST_CLUSTER_LOADGEN:-}
  local dry=${OPT[dry-run]:-} ready_max="" ready_s=0 ready_text=""
  local address secret seconds job cm dir manifest cond="" end code started ended wait_end logs=ok
  local kind exec copy_wait=0 sha pod="" f name kv data inputs_json='[]' args_text="" env_text="" total=0
  local names=" recall.args recall.env recall.ready " env_names=" "
  [ -n "$inst" ] || die "recall: --instance NAME is required: the scratch instance the check runs on"
  valid gcpname "$inst" || die "recall: --instance '$inst' is not a Cloud SQL instance name"
  [ -n "$file" ] ||
    die "recall: --instance-file FILE is required: the tool's instance line of --instance (the instance.json of the run that kept it), whose address and login Secret the check's DSN is composed from"
  [ -f "$file" ] || die "recall: --instance-file '$file' is not a file"
  jq -e --arg n "$inst" '.name == $n' "$file" >/dev/null 2>&1 ||
    die "recall: --instance-file '$file' is not the tool's instance line of $inst (it names '$(jq -r '.name // ""' "$file" 2>/dev/null)'), so the check would run on another instance's DSN"
  address=$(jq -er '.address | strings' "$file") && secret=$(jq -er '.secret | strings' "$file") ||
    die "recall: --instance-file '$file' names no address or login Secret of $inst"
  valid ip "$address" || die "recall: --instance-file names $inst's address '$address', which is no IP address"
  valid pod "$secret" || die "recall: --instance-file names $inst's login Secret '$secret', which is no Secret name"
  if [ -n "$binary" ]; then
    [ -z "$command" ] || die "recall: --check-binary and --command-file are two checks; give one, the test binary or the script run with bash"
    [ -f "$binary" ] || die "recall: --check-binary '$binary' is not a file"
    ((${#inputs[@]} == 0)) || die "recall: --check-input goes with --command-file, beside the script that reads it; a --check-binary reads no file beside it"
    kind=binary exec=/work/check/recall.test copy_wait=$RECALL_COPY_WAIT_SECONDS
    sha=$(sha256sum <"$binary" | cut -d' ' -f1)
  else
    [ -n "$command" ] || die "recall: --check-binary FILE or --command-file FILE is required: the recall check, a test binary or a script the Job runs with bash"
    [ -f "$command" ] || die "recall: --command-file '$command' is not a file"
    kind=psql exec="bash /etc/recall/${command##*/}"
    sha=$(sha256sum <"$command" | cut -d' ' -f1)
  fi
  for f in ${command:+"$command"} ${inputs[@]+"${inputs[@]}"}; do
    [ -f "$f" ] || die "recall: --check-input '$f' is not a file"
    name=${f##*/}
    valid secret_key "$name" || die "recall: the file '$f' is named '$name', which no ConfigMap key can be (letters, digits, '-', '_' and '.' alone)"
    [[ $names != *" $name "* ]] || die "recall: two files of --command-file and --check-input, or one and the ConfigMap's recall.args, recall.env or recall.ready, are named $name; the script finds each beside it by its name"
    names+="$name "
    total=$((total + $(wc -c <"$f")))
  done
  [ -n "$commit" ] ||
    die "recall: --check-commit SHA is required: the commit the check's binary was built at, or its script came from, which recall.json names"
  valid commit "$commit" || die "recall: --check-commit '$commit' is not a commit (40 hex characters)"
  valid env_name "$dsn_env" || die "recall: --check-dsn-env '$dsn_env' is not an environment variable's name"
  for kv in ${check_envs[@]+"${check_envs[@]}"}; do
    name=${kv%%=*}
    [[ $kv == *=* ]] && valid env_name "$name" || die "recall: --check-env '$kv' is not NAME=VALUE, NAME an environment variable's name"
    [ "$name" != "$dsn_env" ] || die "recall: --check-env $name is the DSN's name (--check-dsn-env), which holds the instance's DSN alone"
    [[ $env_names != *" $name "* ]] || die "recall: --check-env gives $name twice"
    [[ $kv != *$'\n'* ]] || die "recall: --check-env $name's value holds a line break; the pod reads the check's env a line each"
    env_names+="$name " env_text+=$kv$'\n'
  done
  for kv in ${check_args[@]+"${check_args[@]}"}; do
    [[ $kv != *$'\n'* ]] || die "recall: --check-arg '$kv' holds a line break; the pod reads the check's args a line each"
    args_text+=$kv$'\n'
  done
  if [ -n "$dry" ]; then
    [ -z "${OPT[ready-max]:-}" ] ||
      die "recall: --ready-max bounds a counted check's wait for its copy to be ready, which a --dry-run skips: its setup stop is the reading"
  else
    ready_max=${OPT[ready-max]:-$RECALL_READY_MAX_DEFAULT}
    valid duration "$ready_max" ||
      die "recall: --ready-max '$ready_max' is not a whole number of s, m or h: how long the pod waits for the copy to be ready before the check"
    ready_s=$(duration_seconds "$ready_max")
    ready_text="max=$ready_s"$'\n'"$RECALL_READY_SH"$'\n'
  fi
  total=$((total + ${#args_text} + ${#env_text} + ${#ready_text}))
  ((total <= 1048576)) ||
    die "recall: the check's files, args and env are $total bytes, over the 1 MiB (1048576 bytes) Kubernetes holds a ConfigMap's data to, so no ConfigMap carries them"
  [ -n "$run" ] ||
    die "recall: --name RUN is required outside a Job of run-job --own-names (LOADTEST_RUN_NAME): the run id the framed lines of recall.json and recall.log carry, the name of the Job recall runs in"
  valid pod "$run" || die "recall: --name '$run' is not a Job's name"
  [ -n "$image" ] || die "recall: --image REF@sha256:DIGEST is required outside a Job of run-job (LOADTEST_IMAGE): the image that runs the check"
  valid image "$image" || die "recall: --image '$image' is not registry/repository@sha256:<digest>"
  [ -n "$deadline" ] || die "recall: --deadline D is required: the bound on the check's Job, the check's given time and a margin (a whole number of s, m or h)"
  valid duration "$deadline" || die "recall: --deadline '$deadline' is not a whole number of s, m or h: the bound on the check's Job"
  seconds=$(($(duration_seconds "$deadline") + ready_s))
  [ -z "$IN_CLUSTER" ] || loadgen=${loadgen:-$INCLUSTER_LOADGEN}
  [ -n "$loadgen" ] || die "recall: loadgen job-files frames recall.json and recall.log: outside in-cluster mode, give a prebuilt loadgen as LOADTEST_CLUSTER_LOADGEN"
  [ -x "$loadgen" ] || die "recall: the loadgen '$loadgen' (LOADTEST_CLUSTER_LOADGEN, or in-cluster the image's) is no executable file"
  # shellcheck disable=SC2016
  data=$(jq -n --arg a "$args_text" --arg e "$env_text" --arg r "$ready_text" '{"recall.args": $a, "recall.env": $e}
    + (if $r == "" then {} else {"recall.ready": $r} end)') || die "recall: rendering the check's args, env and readiness wait failed"
  for f in ${command:+"$command"} ${inputs[@]+"${inputs[@]}"}; do
    # shellcheck disable=SC2016
    data=$(jq --arg k "${f##*/}" --rawfile v "$f" '. + {($k): $v}' <<<"$data") || die "recall: reading $f for the check's ConfigMap failed"
    # shellcheck disable=SC2016
    [ "$f" = "$command" ] || inputs_json=$(jq -c --arg k "${f##*/}" --arg s "$(sha256sum <"$f" | cut -d' ' -f1)" '. + [{name: $k, sha256: $s}]' <<<"$inputs_json")
  done
  job=${P}recall-$(random_hex 4)
  cm=$job-command dir=$CLUSTER_ROOT/recall/$job
  (umask 077 && mkdir -p -- "$dir") || die "recall: cannot create $dir"
  manifest=$(render_manifest "$MANIFESTS/recall.yaml" "NAMESPACE=$NS" "RECALL_JOB=$job" "RECALL_IMAGE=$image" "RECALL_DEADLINE=$seconds" \
    "RECALL_CONFIGMAP=$cm" "RECALL_DSN_ENV=$dsn_env" "RECALL_COPY_WAIT=$copy_wait" "RECALL_EXEC=$exec" \
    "DSN_HOST=$address" "DSN_PORT=5432" "DSN_LOGIN_SECRET=$secret" "OMP_SESSION=") ||
    die "recall: rendering manifests/recall.yaml failed (above), so the check did not run"
  jq --arg name "$cm" --arg ns "$NS" '{apiVersion: "v1", kind: "ConfigMap", metadata: {name: $name, namespace: $ns,
    labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", "dispatch-loadtest/role": "recall"}}, data: .}' <<<"$data" |
    kube create -f - >/dev/null || die "recall: kubectl create of the ConfigMap $cm of the check failed, so the check did not run"
  note "recall: running the recall check ($kind, sha256 $sha, commit $commit) on $inst in the Job $job (deadline $seconds s); its files are kept in $dir"
  if ! kube create -f - <<<"$manifest" >/dev/null; then
    kube delete configmap "$cm" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the ConfigMap $cm failed; kubectl -n $NS delete configmap $cm removes it"
    die "recall: kubectl create of the Job $job failed, so the check did not run"
  fi
  wait_end=$(($(now) + seconds + 60))
  while :; do
    cond=$(kube_read get job "$job" -o json 2>/dev/null |
      jq -r '[.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed")) | "\(.type) \(.reason // "")"][0] // empty' 2>/dev/null) || cond=""
    [ -z "$cond" ] || break
    if [ "$kind" = binary ] && [ -z "$pod" ]; then
      pod=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null |
        jq -r '[.items[] | select(.status.phase == "Running") | .metadata.name][0] // empty' 2>/dev/null) || pod=""
      if [ -n "$pod" ] && { ! kube cp "$binary" "$pod:/work/check/recall.test" -c recall >/dev/null ||
        ! kube exec "$pod" -c recall -- /bin/sh -c "echo '$sha  /work/check/recall.test' | sha256sum -c --status && chmod 0755 /work/check/recall.test && touch /work/check/ready" >/dev/null; }; then
        recall_delete "$job" "$cm"
        die "recall: copying the check's binary $binary into the Job $job's pod $pod failed (above), so the check did not run"
      fi
      [ -z "$pod" ] || note "recall: copied the check's binary $binary into the Job $job's pod $pod and marked it ready"
    fi
    (($(now) < wait_end)) || break
    sleep "$RECALL_POLL_SECONDS"
  done
  end=$(kube_read get pods -l "job-name=$job" -o json 2>/dev/null |
    jq -c '[.items[].status.containerStatuses[]? | select(.name == "recall") | .state.terminated | select(. != null)] | last // empty' 2>/dev/null) || end=""
  kube_read logs "job/$job" -c recall >"$dir/recall.log" 2>"$dir/logs.err" || logs=failed
  recall_delete "$job" "$cm"
  [ -n "$cond" ] || die "recall: the Job $job did not end within $((seconds + 60)) s, so no check is recorded; the log so far is $dir/recall.log"
  code=$(jq -r '.exitCode // empty' <<<"${end:-null}") started=$(jq -r '.startedAt // empty' <<<"${end:-null}") ended=$(jq -r '.finishedAt // empty' <<<"${end:-null}")
  if [ "$cond" = "Failed DeadlineExceeded" ]; then
    code=null
    [ "$logs" = ok ] || { note "recall: reading the log of the Job $job, cut at its deadline, failed ($(tr '\n' ' ' <"$dir/logs.err"))"; : >"$dir/recall.log"; }
  else
    [[ $code =~ ^[0-9]+$ && $started =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ && $ended =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] ||
      die "recall: the Job $job ended ${cond% }, and its container holds no exit status, start and end (${end:-no container ended}), so no check is recorded; its log is $dir/recall.log"
    [ "$logs" = ok ] || die "recall: reading the log of the Job $job failed ($(tr '\n' ' ' <"$dir/logs.err")), so no check is recorded"
  fi
  # shellcheck disable=SC2016
  recall_outcome "$dir/recall.log" "$code" "$args_text" "$env_text" "$dry" "$ready_max" |
    jq --arg i "$inst" --arg kind "$kind" --arg sha "$sha" --arg c "$commit" --argjson in "$inputs_json" --arg s "$started" --arg e "$ended" \
      --argjson x "$code" --argjson n "$RECALL_TAIL_LINES" --rawfile log "$dir/recall.log" \
      '{instance: $i, check: {kind: $kind, sha256: $sha, server_commit: $c, inputs: $in}, command_sha256: (if $kind == "psql" then $sha else null end),
        started_at: (if $s == "" then null else $s end), ended_at: (if $e == "" then null else $e end),
        took_s: (if $s == "" or $e == "" then null else ($e | fromdateiso8601) - ($s | fromdateiso8601) end), exit_status: $x}
      + . + {output_tail: ($log | rtrimstr("\n") | if . == "" then [] else split("\n") | .[-$n:] end)}' >"$dir/recall.json" ||
    die "recall: writing $dir/recall.json failed"
  note "recall: the check on $inst ended ${cond% } with exit $code, outcome $(jq -r '.outcome + (if .reason == null then "" else " (" + .reason + ")" end)' "$dir/recall.json"); writing recall.json and recall.log to the Job's log under $run (loadgen job-files)"
  "$loadgen" job-files -step "$dir" -run "$run" recall.json recall.log ||
    die "recall: loadgen job-files of recall.json and recall.log failed; they did not reach the Job's log"
}

recall_delete() {
  kube delete job "$1" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the Job $1 failed; kubectl -n $NS delete job $1 removes it"
  kube delete configmap "$2" --ignore-not-found --wait=false >/dev/null 2>&1 || note "recall: deleting the ConfigMap $2 failed; kubectl -n $NS delete configmap $2 removes it"
}

recall_outcome() {
  # shellcheck disable=SC2016
  jq -Rn --argjson x "$2" --arg args "$3" --arg env "$4" --arg dry "$5" --arg ready_max "$6" --arg version "${7:-}" '
    def num: if test("^-?[0-9]+(\\.[0-9]+)?([eE][-+]?[0-9]+)?$") then tonumber elif . == "" then null else . end;
    def lines: rtrimstr("\n") | if . == "" then [] else split("\n") end;
    def named($names): . as $f | [range($names | length) | {($names[.]): (if $names[.] | IN("kind", "case", "form", "control", "verdict") then $f[.] | select(. != "") // null else $f[.] | num end)}] | add;
    def error_line: test("ERROR:|FATAL:|^psql: error:");
    def line:
      . as $l | (split("|") | .[1:]) as $f
      | if startswith("M|") then
          if (($f | length) == 6 or (($f | length) == 8 and $f[6] == "version")) and $f[0] == "head" and $f[2] == "main" and $f[4] == "multiple" then {m: ({head: $f[1], main: $f[3], multiple: ($f[5] | num)} + (if ($f | length) == 8 then {version:$f[7]} else {} end))} else {unparsed: $l} end
        elif startswith("K|") then
          if ($f | length | IN(24, 28, 30)) then {readings: ($f | named(["kind", "case", "form", "l", "d", "ef_search", "crossover", "slices_walked", "slices_exact",
            "walked_without_graph", "graphs_not_as_specified", "slices_reading_graph", "default_rows", "queries", "queries_walked", "mean", "lowest",
            "control", "ctl_l", "ctl_d", "ctl_ef_search", "ctl_mean", "ctl_lowest", "verdict", "t", "cap", "t_class", "reason",
            "mean_walked", "queries_marked"][:($f | length)]))} else {unparsed: $l} end
        elif startswith("D|") then
          if ($f | length) == 11 then {controls: ($f | named(["kind", "case", "form", "control", "l", "d", "ef_search", "queries", "mean", "lowest", "floor"]))} else {unparsed: $l} end
        elif startswith("V|") then
          if ($f | length) == 1 then {verdict: $f[0]} else {unparsed: $l} end
        elif startswith("E|") then
          if (($f | length) == 4 or (($f | length) == 6 and $f[4] == "version")) and $f[0] == "wall_seconds" and $f[2] == "exit" then
            {wrapper: ({wall_seconds: ($f[1] | num), exit: ($f[3] | num)} + (if ($f | length) == 6 then {version: $f[5]} else {} end))}
          else {unparsed: $l} end
        # A hand-run check names no version, and its own P| lines have another form.
        elif startswith("P|") and $version != "" then
          if ($f | length) == 7 and ($f[:3] | all(. != "")) and ($f[3] | test("^[0-9]+$"))
            and (if $f[4:6] == ["", ""] then $f[6] | IN("0", "")
              else ($f[4:6] | all(test("^[0-9]+(\\.[0-9]+)?([eE][-+]?[0-9]+)?$"))) and ($f[6] | IN("0", "1", "")) end) then
            {read_form: {kind: $f[0], case: $f[1], form: $f[2], queries: ($f[3] | tonumber), mean: ($f[4] | num), lowest: ($f[5] | num),
              below_floor: {"0": false, "1": true}[$f[6]]}}
          else {unparsed: $l} end
        elif startswith("REFUSED|") then
          if ($f | length) == 2 and $f[0] == "input" and $f[1] != "" then empty else {unparsed: $l} end
        elif startswith("STOPPED|") then
          if ($f | length) == 2 and $f[0] == "not_ready" and $f[1] != "" then empty else {unparsed: $l} end
        elif startswith("LIMIT|") then
          if ($f | length) == 12 and [$f[0, 2, 4, 6, 8, 10]] == ["seconds", "elapsed", "stop_seconds", "stop_elapsed", "stopped", "units"]
            and ([$f[1, 3, 5, 7, 11]] | all(test("^[0-9]+$"))) and ($f[9] | IN("0", "1")) then
            {limit: {seconds: ($f[1] | tonumber), elapsed: ($f[3] | tonumber), stop_seconds: ($f[5] | tonumber), stop_elapsed: ($f[7] | tonumber),
              stopped: ($f[9] == "1"), units: ($f[11] | tonumber)}}
          else {unparsed: $l} end
        elif error_line then {errors: $l}
        else empty end;
    def read_form_text: "\(.kind) \(.case) \(.form) (" + (if .mean == null then "every answer marked" else "mean \(.mean), lowest \(.lowest) of \(.queries) queries" end) + ")";
    # A reading whose depths are not those the args passed for its kind (ask_part reads ask_).
    def differs($d): . as $r | ((.kind // "") | split("_")[0]) as $k
      | if .form == "every" then ($d[$k + "_l"]) as $l | ($d[$k + "_d"]) as $dd | ($l != null and $l != $r.l) or ($dd != null and $dd != $r.d)
        elif .form == "one" then ($d[$k + "_one"]) as $o | $o != null and ($r.l != $o or $r.d != $o)
        else false end;
    ($args | lines) as $a
    | ([range($a | length) as $i | if $a[$i] == "-v" then $a[$i + 1] // empty elif ($a[$i] | startswith("-v")) then $a[$i][2:] else empty end
        | capture("^(?<k>(issue|ask|message|document|comment)_(l|d|one|x))=(?<v>.*)$") | {(.k): (.v | num)}] | add // {}) as $depths
    | ([$env | lines[] | capture("^(?<k>[^=]*)=(?<v>.*)$") | {(.k): .v}] | add // {}) as $e
    | ($depths + ([$e | to_entries[]
        | select(.key | test("^CB_RECALL_(ISSUE|ASK|MESSAGE|DOCUMENT|COMMENT)_(L|D|ONE|X)$"))
        | {(.key | ltrimstr("CB_RECALL_") | ascii_downcase): (.value | num)}
      ] | add // {})) as $depths
    | [inputs] as $raw | [$raw[] | select(startswith("WAIT|") | not)] as $all
    | ([$raw[] | select(test("^WAIT\\|ready\\|[^|]+\\|[0-9]+$")) | split("|")] | first) as $ready
    | ([$raw[] | select(test("^WAIT\\|not_ready\\|[^|]+\\|[0-9]+$")) | split("|")] | first) as $unready
    | [$all[] | line] as $lines | [$lines[] | .verdict // empty] as $v
    | ([$all[] | select(test("^REFUSED\\|input\\|[^|]+$")) | split("|")[2]] | first) as $refused
    | [$all[] | select(test("^STOPPED\\|not_ready\\|[^|]+$")) | split("|")[2]] as $stops
    | ([$lines[] | .m // empty] | last) as $m | [$lines[] | .readings // empty] as $readings | ([$lines[] | .limit // empty] | first) as $limit
    | [$lines[] | .wrapper // empty] as $ends | [$lines[] | .unparsed // empty] as $unparsed
    | [$lines[] | .read_form // empty] as $read_forms | [$read_forms[] | select(.below_floor)] as $below
    | [$read_forms[] | select(.below_floor == null)] as $undecided
    | ({head: ($e.CB_RECALL_HEAD_SHA // $e.HEAD_SHA), main: ($e.CB_RECALL_MAIN_SHA // $e.MAIN_SHA), multiple: (($e.CB_RECALL_COPY_MULTIPLE // $e.COPY_MULTIPLE) | if . == null then null else num end)} | with_entries(select(.value != null))) as $want
    | (if ($want | length) == 0 then null
       elif $m == null then "no M line names the head, main and multiple the check ran with"
       else [$want | to_entries[] | select(.value != $m[.key]) | "\(.key) \($m[.key]) where \(.value) was given"]
         | if length == 0 then null else "its M line is not the run the check was given: " + join(", ") end end) as $m_off
    | [$readings[] | select(differs($depths)) | "\(.kind) \(.case) \(.form) at L \(.l), D \(.d)"] as $d_off
    | (if $version != "" and $m.version != $version then "its M line names a different source version"
       elif $version != "" and ($ends | any(.version != $version)) then "its E line names a different source version"
       elif $e.CB_RECALL_FILES != null and ($ends | any(.exit != $x)) then "its E completion exit differs from the actual container exit"
       else null end) as $source_off
    # A dry run takes the limit whatever the record holds: it proves no version either way.
    | (if $limit == null or $dry != "" then null
       elif $source_off != null then $source_off
       elif $m_off != null then $m_off
       elif ($below | length) > 0 then null
       elif $x != 5 then "the check exited \($x), where its own stop exits 5, so what it had read to the end is not known"
       elif ($ends | length) != 1 then "\($ends | length) E lines, where its own stop ends with one, so what it had read to the end is not known"
       elif ($unparsed | length) != 0 then "malformed lines, so what it had read to the end is not known"
       else null end) as $limit_off
    | (if $limit != null then "the check reached its limit of \($limit.seconds) s and was sent SIGTERM: "
         + (if $limit.stopped then "it stopped \($limit.stop_elapsed) s later"
            else "it had not stopped \($limit.stop_elapsed) s later, past its \($limit.stop_seconds) s bound, and was sent SIGKILL" end)
         + ", \($limit.elapsed) s from its start, with \($limit.units) completed units"
         + (if ($below | length) > 0 then "; read to the end below its floor: " + ([$below[] | read_form_text] | join(", ")) else "" end)
         + (if ($undecided | length) > 0 then "; read to the end and undecided, since a complete run would call it invalid: " + ([$undecided[] | read_form_text] | join(", ")) else "" end)
         + (if $limit_off != null then "; no result: \($limit_off)" else "" end)
       elif $unready != null then "not ready after \($ready_max)"
       elif $x == null then "the Job was cut at its deadline"
       elif $x == 4 and ($stops | length) != 1 then "the check exited 4 with \($stops | length) STOPPED|not_ready lines, where its setup stop prints one"
       elif $x == 4 then (if $dry == "" then "the check stopped at setup on a copy the readiness wait found ready: STOPPED|not_ready|\($stops[0])" else null end)
       elif $source_off != null then $source_off
       elif $x != 0 then "the check exited \($x)"
       elif $m_off != null then $m_off
       elif ($d_off | length) > 0 then "readings at depths other than those passed: " + ($d_off | join(", "))
       elif ($v | length) != 1 then "\($v | length) verdict lines, where the check prints one"
       elif ($v[0] | IN("pass", "miss", "no_proof", "invalid") | not) then "the verdict \($v[0] | tojson) is none of pass, miss, no_proof and invalid"
       elif $e.CB_RECALL_FILES != null and ([$lines[] | .m // empty] | length) != 1 then "prepared recall needs one identity M line"
       elif $e.CB_RECALL_FILES != null and ($ends | length) != 1 then "prepared recall needs one completion E line"
       elif $e.CB_RECALL_FILES != null and ($unparsed | length) != 0 then "prepared recall has malformed identity, verdict or reading lines"
       else null end) as $reason
    | {depths_passed: $depths,
      outcome: (if $limit != null and $limit_off == null then (if ($below | length) > 0 then "miss" else "incomplete_at_limit" end)
        elif $reason != null then "no_result" elif $x == 4 then "setup_stop"
        else {pass: "pass", miss: "miss", no_proof: "control_never_falls", invalid: "invalid"}[$v[0]] end),
      reason: $reason, verdict: (if ($v | length) == 1 then $v[0] else null end), m: $m, readings: $readings,
      controls: [$lines[] | .controls // empty], read_forms: $read_forms, wrapper: ($ends | last),
      errors: [$lines[] | .errors // empty], unparsed: $unparsed,
      refused_input: $refused,
      not_ready: (if $unready != null then $unready[2] elif $x == 4 and ($stops | length) == 1 then $stops[0] else null end),
      ready_at: (if $ready == null then null else $ready[2] end),
      ready_waited_s: (if $ready != null then ($ready[3] | tonumber) elif $unready != null then ($unready[3] | tonumber) else null end),
      post: (if $x == 0 then $all else [$all[] | select(startswith("E|") or (startswith("P|") and $version != "") or startswith("LIMIT|") or error_line)] end)}
    + (if $limit == null then {} else {limit: $limit} end)' <"$1"
}

scratch_target_opts() {
  local cmd=$1 f
  for f in database db-host db-port db-instance db-login-secret db-empty; do
    [ -z "${OPT[$f]:-}" ] || die "$cmd takes no --$f: the tool's answer names the instance, its address and its login Secret, which $cmd brings the copy up on"
  done
  [ -n "${OPT[prod-address]:-}" ] || die "$cmd: --prod-address <ip> is required: production's Cloud SQL address, which the target guard refuses (no private address is a default)"
  valid ip "${OPT[prod-address]}" || die "$cmd: --prod-address '${OPT[prod-address]}' is not an IP address"
}

scratch_free() {
  local lock
  lock=$(kube_lock_get)
  [ -z "$lock" ] ||
    die "$1: namespace $NS holds the lock of run $(jq -r '.data.run // "?"' <<<"$lock"), so no scratch instance was made; cluster.sh status --namespace $NS reads it"
}

SQL_PROXY_FLAGS="sql-proxy-image sql-proxy-service-account sql-proxy-admin-address sql-proxy-cpu sql-proxy-memory driver-sql-proxy-cpu driver-sql-proxy-memory"

sql_proxy_opts() {
  local cmd=$1 f given=() missing=() image=${OPT[sql-proxy-image]:-} account=${OPT[sql-proxy-service-account]:-} admin=${OPT[sql-proxy-admin-address]:-}
  local cpu=${OPT[sql-proxy-cpu]:-$SQL_PROXY_CPU_DEFAULT} memory=${OPT[sql-proxy-memory]:-$SQL_PROXY_MEMORY_DEFAULT}
  local driver_cpu=${OPT[driver-sql-proxy-cpu]:-$SQL_PROXY_DRIVER_CPU_DEFAULT} driver_memory=${OPT[driver-sql-proxy-memory]:-$SQL_PROXY_MEMORY_DEFAULT}
  SQL_PROXY=null
  for f in sql-proxy-image sql-proxy-service-account sql-proxy-admin-address; do
    if [ -n "${OPT[$f]:-}" ]; then given+=("$f"); else missing+=("$f"); fi
  done
  if ((${#given[@]} == 0)); then
    for f in sql-proxy-cpu sql-proxy-memory driver-sql-proxy-cpu driver-sql-proxy-memory; do
      [ -z "${OPT[$f]+set}" ] || die "$cmd: --$f belongs to --sql-proxy-image: the Auth Proxy that Dispatch's servers and the neighbour load connect through"
    done
    return 0
  fi
  if ((${#missing[@]} > 0)); then
    f=$(printf ' and --%s' "${missing[@]}")
    die "$cmd: --sql-proxy-image, --sql-proxy-service-account and --sql-proxy-admin-address come together, and ${f# and } $( ((${#missing[@]} == 1)) && echo is || echo are) not given"
  fi
  valid version_image "$image" || die "$cmd: --sql-proxy-image '$image' is not registry/repository:<version>@sha256:<digest>: the tag names the version that the campaign's report holds to production's"
  valid pod "$account" || die "$cmd: --sql-proxy-service-account '$account' is not a ServiceAccount name: the one whose Google account may connect to the scratch instances"
  valid ip "$admin" || die "$cmd: --sql-proxy-admin-address '$admin' is not an IP address: where the pods with a proxy resolve sqladmin.googleapis.com, from which the proxy reads its instance"
  valid cpu "$cpu" || die "$cmd: --sql-proxy-cpu '$cpu' is not a whole number of CPUs from 1 to 99 (default $SQL_PROXY_CPU_DEFAULT): the proxy beside each server"
  valid memory "$memory" || die "$cmd: --sql-proxy-memory '$memory' is not a whole number of Gi (default $SQL_PROXY_MEMORY_DEFAULT): the proxy beside each server"
  valid cpu "$driver_cpu" || die "$cmd: --driver-sql-proxy-cpu '$driver_cpu' is not a whole number of CPUs from 1 to 99 (default $SQL_PROXY_DRIVER_CPU_DEFAULT): the proxy beside the driver"
  valid memory "$driver_memory" || die "$cmd: --driver-sql-proxy-memory '$driver_memory' is not a whole number of Gi (default $SQL_PROXY_MEMORY_DEFAULT): the proxy beside the driver"
  [ "${OPT[runner-compute-class]:-none}" != none ] ||
    die "$cmd: --sql-proxy-image needs --runner-compute-class NAME: the driving pod asks for its own CPUs and its proxy's, and Autopilot's default class takes at most 30 a pod"
  # shellcheck disable=SC2016 # jq's variables
  SQL_PROXY=$(jq -cn --arg i "$image" --arg a "$account" --arg ip "$admin" --argjson c "$cpu" --arg m "$memory" --argjson dc "$driver_cpu" --arg dm "$driver_memory" \
    '{image: $i, service_account: $a, admin_address: $ip, connection_name: null, servers: {cpu: $c, memory: $m}, driver: {cpu: $dc, memory: $dm}}') ||
    die "$cmd: recording the Auth Proxy failed"
}

# The connection name comes from the tool's own line of the instance the run made, never from a flag,
# so no proxy of the run can name another instance.
sql_proxy_connection() {
  local name=$1 file=$2 project zone connection
  project=$(jq -er '.privateNetwork | capture("(^|/)projects/(?<project>[^/]+)/").project' "$file") && zone=$(jq -er '.zone | strings' "$file") ||
    die "$CMD: the tool's instance line of $name ($file) names no project (in its privateNetwork) or no zone, of which the Auth Proxy's connection name is made"
  connection=$project:${zone%-*}:$name
  valid sql_connection "$connection" || die "$CMD: the tool's instance line of $name ($file) gives the connection name '$connection', which is not PROJECT:REGION:INSTANCE"
  # shellcheck disable=SC2016 # $c is jq's variable
  SQL_PROXY=$(jq -c --arg c "$connection" '.connection_name = $c' <<<"$SQL_PROXY") || die "$CMD: recording the Auth Proxy's connection name failed"
  note "$CMD: Dispatch's servers and the neighbour load connect through the Auth Proxy $(jq -r '"\(.image) to \(.connection_name), \(.servers.cpu) CPUs beside each server and \(.driver.cpu) beside the driver"' <<<"$SQL_PROXY")"
}

# What a run's record says of its proxy: nothing of the account and the address, which are the deployment's.
sql_proxy_record() {
  jq -c '.sql_proxy // null | if . == null then null else {image, connection_name, servers, driver} end' "$STATE"
}

PRODUCTION_FLAGS="production-flags production-flags-no-record" PRODUCTION_FLAGS_MAX_AGE_SECONDS=86400
PRODUCTION_FLAGS_FILE="" PRODUCTION_FLAGS_WHY="" FLAG_DIFFERS='{}'

flag_differs_split() {
  local name
  REST_ARGS=() FLAG_DIFFERS='{}'
  while [ $# -gt 0 ]; do
    if [ "$1" != --flag-differs ]; then
      REST_ARGS+=("$1")
      shift
      continue
    fi
    [ $# -ge 2 ] || die "$CMD: --flag-differs needs a value: NAME=REASON"
    name=${2%%=*}
    [[ $2 == *=*[![:space:]]* && $name =~ ^[a-z][a-z0-9_.]*$ && $2 != *$'\n'* ]] ||
      die "$CMD: --flag-differs '$2' is not NAME=REASON: a database flag in which the instance may differ from production, and why, on one line"
    # shellcheck disable=SC2016
    jq -e --arg n "$name" 'has($n) | not' <<<"$FLAG_DIFFERS" >/dev/null || die "$CMD: --flag-differs names $name twice; give each flag once"
    # shellcheck disable=SC2016
    FLAG_DIFFERS=$(jq -c --arg n "$name" --arg why "${2#*=}" '. + {($n): $why}' <<<"$FLAG_DIFFERS") || die "$CMD: recording --flag-differs $name failed"
    shift 2
  done
}

production_flags_opts() {
  local cmd=$1 need=${2:-required} file=${OPT[production-flags]:-} why=${OPT[production-flags-no-record]:-} read_at at
  PRODUCTION_FLAGS_FILE=$file PRODUCTION_FLAGS_WHY=$why
  if [ -z "$file" ]; then
    [ "$FLAG_DIFFERS" = '{}' ] || die "$cmd: --flag-differs belongs to --production-flags: it admits a difference from the flags that file holds"
    [ -n "$why" ] || [ "$need" = optional ] ||
      die "$cmd: --production-flags FILE is required: production's database flags as loadgen production-flags read them, which the instance is held to before any load (a dry run that compares none says why with --production-flags-no-record WHY)"
    return 0
  fi
  [ -z "$why" ] || die "$cmd: --production-flags and --production-flags-no-record were both given"
  [ -f "$file" ] || die "$cmd: --production-flags '$file' is not a file"
  read_at=$(jq -er 'select((.instance | type == "string" and . != "") and (.flags | type == "object" and length > 0 and all(.[]; type == "string"))) | .read_at | strings' "$file" 2>/dev/null) &&
    valid rfc3339 "$read_at" && at=$(date -u -d "$read_at" +%s) ||
    die "$cmd: --production-flags '$file' is no reading of loadgen production-flags: it needs the instance, read_at and at least one of its flags"
  (($(now) - at <= PRODUCTION_FLAGS_MAX_AGE_SECONDS)) ||
    die "$cmd: --production-flags '$file' was read at $read_at, over $((PRODUCTION_FLAGS_MAX_AGE_SECONDS / 3600)) hours ago, so production may run with others now: read them again with loadgen production-flags"
}

scratch_up_check() {
  [ -n "$IN_CLUSTER" ] || return 0
  (
    trap checker_tmp_remove EXIT
    UP_CHECK_ONLY=1
    OPT[database]=cloudsql OPT[db-host]=$SCRATCH_CHECK_ADDRESS OPT[db-instance]=${SCRATCH_PREFIX}check OPT[db-login-secret]=check
    up_run
  ) || die "$CMD: up does not take this run's flags (above), so no scratch instance was made"
}

scratch_up() {
  local file=$CLUSTER_ROOT/instances/instance-$1.json address secret
  address=$(jq -er .address "$file") && secret=$(jq -er .secret "$file") || die "$CMD: $file names no address or login Secret of $1"
  valid ip "$address" || die "$CMD: the tool names $1's address '$address', which is no IP address"
  valid pod "$secret" || die "$CMD: the tool names $1's login Secret '$secret', which is no Secret name"
  OPT[database]=cloudsql OPT[db-host]=$address OPT[db-instance]=$1 OPT[db-login-secret]=$secret
  [ "$SQL_PROXY" = null ] || sql_proxy_connection "$1" "$file"
  up_run
  install -m 600 -- "$file" "$RUN_DIR/instance.json" || die "$CMD: copying $file into $RUN_DIR failed"
}

step_job_files() {
  local name=$1
  shift
  # shellcheck disable=SC2016
  runner_exec -t "$STEP_FILES_SECONDS" sh -c 'cd "/work/steps/$1" || exit 1; run=$2; shift 2; exec /work/loadgen job-files -step . -run "$run" "$@"' sh "$name" "${RUN_NAME:-$RUN}" "$@" | job_log_keep ||
    die "$CMD: loadgen job-files of $* in the step $name failed; they did not reach the Job's log"
}

cmd_seed_fetch() {
  parse "namespace manifest issue dir" "" "$@"
  positional 0 "no positional arguments"
  local manifest=${OPT[manifest]:-} issue=${OPT[issue]:-} dir=${OPT[dir]:-} why
  [ -n "$manifest" ] || die "seed-fetch: --manifest FILE is required: the replay manifest whose seed's parts are fetched"
  replay_manifest_valid "$manifest"
  why=$(replay_seed_refusal "$manifest") || die "seed-fetch: reading the seed of --manifest '$manifest' failed"
  [ -z "$why" ] || die "seed-fetch: $why"
  valid issue "$issue" || die "seed-fetch: --issue '$issue' is not an issue key: the issue whose file artifacts the seed's parts are"
  [ -n "$dir" ] || die "seed-fetch: --dir DIR is required: the directory the parts are fetched into"
  mkdir -p -- "$dir" || die "seed-fetch: cannot create --dir '$dir'"
  LOADTEST_REPLAY_ISSUE=$issue replay_fetch_parts "$manifest" seed "$dir" ""
  note "seed-fetch: the seed's ${#REPLAY_PARTS[@]} parts in $dir join to the manifest's seed.dump_sha256 $(jq -r .seed.dump_sha256 "$manifest")"
}

SEED_DIR=/work/seed SEED_CARRY_POLL_SECONDS=10

cmd_seed_carry() {
  parse "namespace job manifest dir wait" "" "$@"
  positional 0 "no positional arguments"
  local job=${OPT[job]:-} manifest=${OPT[manifest]:-} dir=${OPT[dir]:-} wait=${OPT[wait]:-3h} deadline out pod n=0 carried=0 entry file sha have
  [[ $job =~ ^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$ ]] || die "seed-carry: --job '$job' is not a Job name: the run-job Job of the prepare whose restore takes the seed"
  [ -n "$manifest" ] || die "seed-carry: --manifest FILE is required: the replay manifest whose seed's parts are carried"
  replay_manifest_valid "$manifest"
  [ -d "$dir" ] || die "seed-carry: --dir '$dir' is not a directory: the seed's parts, as seed-fetch fetched them"
  valid duration "$wait" || die "seed-carry: --wait '$wait' is not a whole number of s, m or h"
  deadline=$((EPOCHSECONDS + $(duration_seconds "$wait")))
  note "seed-carry: waiting at most $wait for the Job $job's restore pod to wait for the seed's parts in $SEED_DIR"
  while :; do
    out=$(kube get pods -l "job-name=$job-restore,$ROLE_LABEL=restore" -o json 2>&1) ||
      die "seed-carry: kubectl -n $NS get pods -l job-name=$job-restore,$ROLE_LABEL=restore answered: $out"
    pod=$(jq -r '[.items[] | select(.status.phase == "Running" and .metadata.deletionTimestamp == null) | .metadata.name] | join(" ")' <<<"$out") ||
      die "seed-carry: kubectl -n $NS get pods -l job-name=$job-restore,$ROLE_LABEL=restore answered no pod list: $out"
    [[ $pod != *" "* ]] || die "seed-carry: the Job $job runs several restore pods ($pod), so which takes the seed is unknown"
    if [ -n "$pod" ]; then
      out=$(kube exec "$pod" -c restore -- sh -c 'if [ -e "$1/waiting" ]; then echo waiting; fi' sh "$SEED_DIR" 2>&1) ||
        die "seed-carry: kubectl -n $NS exec $pod -c restore (the read of $SEED_DIR/waiting) answered: $out"
      [ "$out" != waiting ] || break
    fi
    ((EPOCHSECONDS < deadline)) ||
      die "seed-carry: ${pod:-no restore pod of the Job $job} did not wait for the seed's parts ($SEED_DIR/waiting) within --wait $wait"
    sleep "$SEED_CARRY_POLL_SECONDS"
  done
  while IFS= read -r entry; do
    file=$(jq -r .file <<<"$entry") sha=$(jq -r .sha256 <<<"$entry") n=$((n + 1))
    [ -f "$dir/$file" ] || die "seed-carry: $dir holds no part $file: run seed-fetch first"
    have=$(kube exec "$pod" -c restore -- sh -c 'if [ -f "$1" ]; then sha256sum "$1"; fi' sh "$SEED_DIR/$file" 2>&1) ||
      die "seed-carry: kubectl -n $NS exec $pod -c restore (the SHA-256 of $SEED_DIR/$file) answered: $have"
    [ "${have%% *}" != "$sha" ] || continue
    out=$(kube cp "$dir/$file" "$pod:$SEED_DIR/$file.part" -c restore 2>&1) ||
      die "seed-carry: kubectl -n $NS cp $dir/$file $pod:$SEED_DIR/$file.part -c restore answered: $out"
    out=$(kube exec "$pod" -c restore -- mv "$SEED_DIR/$file.part" "$SEED_DIR/$file" 2>&1) ||
      die "seed-carry: kubectl -n $NS exec $pod -c restore -- mv $SEED_DIR/$file.part $SEED_DIR/$file answered: $out"
    carried=$((carried + 1))
  done < <(jq -c '.seed.parts[]' "$manifest")
  out=$(kube exec "$pod" -c restore -- touch "$SEED_DIR/ready" 2>&1) ||
    die "seed-carry: kubectl -n $NS exec $pod -c restore -- touch $SEED_DIR/ready answered: $out"
  note "seed-carry: carried $carried of the seed's $n parts into $pod:$SEED_DIR (the rest were there) and wrote $SEED_DIR/ready"
}

seed_check_opts() {
  local cmd=$1 why unindexed
  SEED_MANIFEST=${OPT[seed-manifest]} SEED_ISSUE=${OPT[seed-issue]:-} SEED_WAIT=${OPT[seed-wait]:-60m}
  DUMP_SA=${OPT[restore-service-account]:-$RESTORE_SERVICE_ACCOUNT_DEFAULT} DUMP_JOBS=${OPT[jobs]:-4}
  [ -z "${OPT[dump-bucket]:-}${OPT[dump-claim]:-}${OPT[dump-prefix]:-}" ] ||
    die "$cmd: --seed-manifest restores the seed in place of a dump, so --dump-claim, --dump-bucket and --dump-prefix are refused beside it"
  [ -z "${OPT[accept-dump]:-}${OPT[accept-dump-reason]:-}${OPT[scrub-first]:-}" ] ||
    die "$cmd: --accept-dump and --scrub-first are a dump's, so they are refused beside --seed-manifest"
  [ -z "${OPT[dump-key-secret]:-}${OPT[dump-manifest-sha256]:-}" ] ||
    die "$cmd: --dump-key-secret and --dump-manifest-sha256 are a sealed dump's, so they are refused beside --seed-manifest"
  [ -n "$SEED_ISSUE" ] ||
    die "$cmd: --seed-issue <key> is required with --seed-manifest: the issue whose file artifacts the seed's parts are, which its restore records"
  valid issue "$SEED_ISSUE" || die "$cmd: --seed-issue '$SEED_ISSUE' is not an issue key"
  valid duration "$SEED_WAIT" && (($(duration_seconds "$SEED_WAIT") < RESTORE_SECONDS)) ||
    die "$cmd: --seed-wait '$SEED_WAIT' is not a whole number of s, m or h below the restore's own $RESTORE_SECONDS s: how long the restore waits for its carrier"
  [[ ${SEED_MANIFEST##*/} =~ ^[A-Za-z0-9._-]+$ ]] ||
    die "$cmd: --seed-manifest '$SEED_MANIFEST' has no plain file name, which the seed's restore records"
  replay_manifest_valid "$SEED_MANIFEST"
  why=$(replay_seed_refusal "$SEED_MANIFEST") || die "$cmd: reading the seed of --seed-manifest '$SEED_MANIFEST' failed"
  [ -z "$why" ] || die "$cmd: $why"
  jq -e '.seed.bytes | type == "number" and . > 0' "$SEED_MANIFEST" >/dev/null 2>&1 ||
    die "$cmd: --seed-manifest '$SEED_MANIFEST' names no seed.bytes, the size of the dump the restore's pod holds"
  jq -e '.seed.migration != null' "$SEED_MANIFEST" >/dev/null 2>&1 ||
    die "$cmd: --seed-manifest '$SEED_MANIFEST' names no seed.migration, which the restored seed's is held to"
  SEED_PREPARED=$(jq -r '.seed.creator_event_prepared == true' "$SEED_MANIFEST") && unindexed=$(jq -r '.seed.unindexed_documents // empty' "$SEED_MANIFEST") ||
    die "$cmd: reading the seed of --seed-manifest '$SEED_MANIFEST' failed"
  SEED_UNINDEXED_DOCUMENTS=${unindexed:-$SEED_UNINDEXED_DOCUMENTS}
  valid pod "$DUMP_SA" || die "$cmd: --restore-service-account '$DUMP_SA' is not a ServiceAccount name"
  [[ $DUMP_JOBS =~ ^[1-9][0-9]?$ ]] || die "$cmd: --jobs '$DUMP_JOBS' is not a whole number from 1 to 99: pg_restore's parallel jobs"
  [ "${OPT[multiple]:-1}" = 1 ] || die "$cmd: --multiple ${OPT[multiple]} with --seed-manifest: the seed is copied at multiple 1"
  OPT[multiple]=1
}

prepare_seed_known() {
  local src=${LOADTEST_CLUSTER_LOADGEN:-} sha
  prebuilt_valid LOADTEST_CLUSTER_LOADGEN prepare
  sha=$(jq -r .seed.dump_sha256 "$SEED_MANIFEST") || die "prepare: reading the seed of --seed-manifest '$SEED_MANIFEST' failed"
  [ -z "$IN_CLUSTER" ] || src=${src:-$INCLUSTER_LOADGEN}
  SEED_CREATOR_SQL=$(
    trap checker_tmp_remove EXIT
    if [ -z "$src" ]; then
      (umask 077 && mkdir -p -- "$CLUSTER_ROOT") && CHECKER_TMP=$(mktemp -d "$CLUSTER_ROOT/.checker.XXXXXX") ||
        die "prepare: cannot create a scratch directory in $CLUSTER_ROOT"
      src=$CHECKER_TMP/loadgen
      (cd -- "$ENVOY_DIR" && CGO_ENABLED=0 go build -o "$src" ./loadtest) >&2 || die "prepare: go build of loadgen failed, so nothing was created"
    fi
    if jq -e '.seed | has("creator_event_prepared") or has("unindexed_documents")' "$SEED_MANIFEST" >/dev/null; then
      "$src" replay-seed-named -manifest "$SEED_MANIFEST" >&2 ||
        die "prepare: the seed $sha of ${SEED_MANIFEST##*/} is not one that loadgen knows (loadgen replay-seed-named refuses it, above), so nothing was created"
    fi
    [ "$SEED_PREPARED" = true ] || "$src" replay-creator-sql -seed-dump-sha256 "$sha" ||
      die "prepare: the seed $sha of ${SEED_MANIFEST##*/} is not the immutable fixture loadgen prepares (loadgen replay-creator-sql refuses it, above), so nothing was created"
  ) || exit 1
}

cmd_prepare() {
  scratch_shape_split "$@"
  dispatch_env_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  flag_differs_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  local rest=() i
  PREPARE_BEFORE=()
  for ((i = 0; i < ${#REST_ARGS[@]}; i++)); do
    if [ "${REST_ARGS[i]}" = --before-multiply-sql ]; then
      ((i + 1 < ${#REST_ARGS[@]})) || die "prepare: --before-multiply-sql needs a value"
      i=$((i + 1))
      [ -f "${REST_ARGS[i]}" ] || die "prepare: --before-multiply-sql '${REST_ARGS[i]}' is not a file"
      PREPARE_BEFORE+=("${REST_ARGS[i]}")
    else
      rest+=("${REST_ARGS[i]}")
    fi
  done
  parse "$UP_VALUE_FLAGS instance-part delete-after m1-life ready-tier money-stop money-rate money-hours first-runs-by copy-check-sql copy-check-sha256 copy-check-percent graph-reads graph-reads-sha256 tool-configmap tool-key scratch-sql-image dump-bucket dump-claim dump-prefix dump-key-secret dump-manifest-sha256 accept-dump accept-dump-reason seed-manifest seed-issue seed-wait restore-service-account jobs multiple baseline-documents baseline-comments baseline-asks private-projects public-projects title-check-accept neighbour-profile neighbour-schema graph-build-timeout multiply-end-by index-allowance index-builds sets-at-once fill-workers scope-questions-sql mark-sql guard-sql neighbour-prefix $PRODUCTION_FLAGS" "$UP_BOOLEAN_FLAGS scrub-first fill-graphs expect-keyword-option" ${rest[@]+"${rest[@]}"}
  positional 0 "no positional arguments"
  local part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-}
  neighbour_seed_files
  scratch_target_opts prepare
  scratch_tool_opts prepare
  production_flags_opts prepare
  [ -n "${OPT[mark-sql]:-}" ] ||
    die "prepare: --mark-sql FILE is required: the SQL that marks the restored copy (copy_scratch.marker) before anything else connects, the recall check's own, so an input and no copy in the harness"
  [ -f "${OPT[mark-sql]}" ] || die "prepare: --mark-sql '${OPT[mark-sql]}' is not a file"
  [ -n "${OPT[guard-sql]:-}" ] ||
    die "prepare: --guard-sql FILE is required: the copy's guard, which refuses the restored copy before the mark and passes it after"
  [ -f "${OPT[guard-sql]}" ] || die "prepare: --guard-sql '${OPT[guard-sql]}' is not a file"
  [ -z "${OPT[scope-questions-sql]+set}" ] || [ -f "${OPT[scope-questions-sql]}" ] ||
    die "prepare: --scope-questions-sql '${OPT[scope-questions-sql]}' is not a file"
  PREPARE_NEIGHBOUR_PREFIX=${OPT[neighbour-prefix]:-}
  [ -n "$PREPARE_NEIGHBOUR_PREFIX" ] ||
    die "prepare: --neighbour-prefix P is required: the name prefix of the neighbour databases, which the guard admits beside dispatch on a copy of an instance under --instance-prefix"
  [[ $PREPARE_NEIGHBOUR_PREFIX =~ ^[a-z_][a-z0-9_]*$ ]] ||
    die "prepare: --neighbour-prefix '$PREPARE_NEIGHBOUR_PREFIX' is not a database-name prefix (lower-case letters, digits and '_')"
  [ -n "$part" ] ||
    die "prepare: --instance-part PART is required: the part of the new scratch instance's name, which the tool completes as $SCRATCH_PREFIX<PART>-<6 random characters>"
  [ -n "$delete_after" ] ||
    die "prepare: --delete-after <time> is required: when the deployment's sweeper deletes the instance (UTC YYYY-MM-DDTHH:MM:SSZ, at most $(scratch_max_hours "$part") hours ahead); every shape run clones it before then"
  scratch_sql_check prepare create "$part" "$delete_after" ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"}
  scratch_part "${part#"$SCRATCH_PREPARED_PART"}-m1" ||
    die "prepare: PART '$part' leaves no room for the 1x clone's part ${part#"$SCRATCH_PREPARED_PART"}-m1, at most $SCRATCH_PART_MAX characters"
  [[ ${OPT[m1-life]:-$PREPARE_M1_LIFE_DEFAULT} =~ ^[1-9][0-9]*[mh]$ ]] &&
    (($(duration_seconds "${OPT[m1-life]:-$PREPARE_M1_LIFE_DEFAULT}") >= 1800)) ||
    die "prepare: --m1-life '${OPT[m1-life]:-$PREPARE_M1_LIFE_DEFAULT}' must be whole minutes or hours, at least 30m"
  [ -z "${OPT[copy-check-sql]+given}${OPT[copy-check-sha256]+given}${OPT[copy-check-percent]+given}" ] || prepare_copy_check_opts
  [ -z "${OPT[graph-reads]+given}${OPT[graph-reads-sha256]+given}" ] || prepare_given_file graph-reads graph-reads-sha256
  if [ -n "${OPT[ready-tier]+given}" ]; then
    [ -n "${OPT[ready-tier]}" ] || die "prepare: --ready-tier '' names no tier"
    scratch_shape_check prepare set --tier "${OPT[ready-tier]}"
  fi
  PREPARE_GRAPH_BUILD_TIMEOUT=${OPT[graph-build-timeout]:-$PREPARE_GRAPH_BUILD_TIMEOUT_DEFAULT}
  valid duration "$PREPARE_GRAPH_BUILD_TIMEOUT" ||
    die "prepare: --graph-build-timeout '$PREPARE_GRAPH_BUILD_TIMEOUT' is not a whole number of s, m or h: the most the fill and each meaning-graph build may take"
  if [ -n "${OPT[multiply-end-by]+given}" ]; then
    [[ ${OPT[multiply-end-by]} =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && date -u -d "${OPT[multiply-end-by]}" >/dev/null 2>&1 ||
      die "prepare: --multiply-end-by '${OPT[multiply-end-by]}' is not a UTC time YYYY-MM-DDTHH:MM:SSZ"
    [[ ${OPT[multiply-end-by]} < $delete_after ]] ||
      die "prepare: --multiply-end-by ${OPT[multiply-end-by]} is not before --delete-after $delete_after"
    COPY_MULTIPLY_FLAGS=" -end-by ${OPT[multiply-end-by]}"
  fi
  if [ -n "${OPT[index-allowance]+given}" ]; then
    valid duration "${OPT[index-allowance]}" ||
      die "prepare: --index-allowance '${OPT[index-allowance]}' is not a whole number of s, m or h: what the multiply's steps after its last replica may take"
    COPY_MULTIPLY_FLAGS+=" -index-allowance ${OPT[index-allowance]}"
  fi
  if [ -n "${OPT[sets-at-once]+given}" ]; then
    [[ ${OPT[sets-at-once]} =~ ^([1-9]|1[0-9]|2[0-4])$ ]] ||
      die "prepare: --sets-at-once '${OPT[sets-at-once]}' is not a whole number from 1 to 24: how many replicas the multiply writes at once"
    COPY_MULTIPLY_FLAGS+=" -sets-at-once ${OPT[sets-at-once]}"
  fi
  prepare_money_opts
  PREPARE_INDEX_BUILDS=${OPT[index-builds]-1}
  [[ $PREPARE_INDEX_BUILDS =~ ^([1-9]|1[0-9]|2[0-4])$ ]] ||
    die "prepare: --index-builds '$PREPARE_INDEX_BUILDS' is not a whole number from 1 to 24: how many indexes the multiply builds at once"
  if [ -n "${OPT[fill-workers]+given}" ]; then
    [[ ${OPT[fill-workers]} =~ ^([1-9]|1[0-9]|2[0-4])$ ]] ||
      die "prepare: --fill-workers '${OPT[fill-workers]}' is not a whole number from 1 to 24: how many sessions write the rows of search_items at once"
    COPY_FILL_FLAGS=" -fill-workers ${OPT[fill-workers]}"
  fi
  [ -z "${OPT[fill-graphs]:-}" ] || COPY_FILL_FLAGS+=" -build-graphs"
  PREPARE_FILL_SECONDS=$(duration_seconds "$PREPARE_GRAPH_BUILD_TIMEOUT")
  SEED_FINISH_TIMEOUT=$PREPARE_GRAPH_BUILD_TIMEOUT SEED_FINISH_JOB_SECONDS=$((PREPARE_FILL_SECONDS + PREPARE_GRAPH_BUILD_MARGIN_SECONDS))
  DUMP_CLAIM="" SEED_MANIFEST="" SEED_ISSUE="" SEED_WAIT="" SEED_PREPARED=false SEED_CREATOR_SQL="" PREPARE_SEED_FIXTURE=null
  if [ -n "${OPT[seed-manifest]:-}" ]; then
    seed_check_opts prepare
  else
    [ -z "${OPT[seed-issue]:-}${OPT[seed-wait]:-}" ] || die "prepare: --seed-issue and --seed-wait go with --seed-manifest"
    dump_check_opts prepare
    [ -z "$DUMP_CLAIM" ] || [ -z "${OPT[scrub-first]:-}" ] ||
      die "prepare: --scrub-first is for production's dump: the copy whose dump --dump-claim holds is scrubbed"
  fi
  PREPARE_SCRUBBED_ORDER=${OPT[scrub-first]:-${OPT[dump-claim]:+1}}
  copy_check_opts prepare true
  [ -n "$SEED_MANIFEST" ] || public_projects_check prepare "${OPT[public-projects]:-}"
  file_search_fits prepare "$(given_settings)"
  scratch_free prepare
  OPT[db-empty]=1
  HUB_CLAIM_GI=$HUB_CLAIM_FLOOR_GI HUB_CLAIM_WHY="; prepare replays no load, so each hub claim is the floor"
  scratch_up_check
  [ -z "$SEED_MANIFEST" ] || prepare_seed_known
  RUN="" RUN_TAKEN="" SCRATCH_KEPT="" SCRATCH_KEPT_UNTIL=$delete_after SCRATCH_KEPT_WHAT="the prepared copy at ten times" PREPARE_SHIPPED=""
  PREPARE_UNTIL=$(($(now) + PREPARE_MAX_SECONDS))
  trap scratch_kept_exit EXIT
  exit_on_signal
  prepare_run "$part" "$delete_after" "${OPT[private-projects]}"
}

# prepare_try_seconds END: how long a preparation goes on asking Google for what it refused, on an instance that is
# deleted at END. The steps after it need most of that life.
prepare_try_seconds() {
  local end quarter
  end=$(date -u -d "$1" +%s) || return 1
  quarter=$(((end - $(now)) / 4))
  printf '%s' $((quarter < PREPARE_TRY_SECONDS ? quarter : PREPARE_TRY_SECONDS))
}

prepare_run() {
  local part=$1 delete_after=$2 private=$3 name started snapshot multiple i tier left
  SCRATCH_STEPS='[]' PREPARE_GRAPH_DROP=null PREPARE_BEFORE_WRITES='[]' PREPARE_FILL_RULES="" PREPARE_MIGRATED=null PREPARE_MIGRATED_AGAIN=""
  started=$(utc_ms)
  scratch_sql_run create "$part" "$delete_after" ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"} "${SCRATCH_LOG_CREATE[@]}"
  name=$SCRATCH_SQL_NAME SCRATCH_KEPT=$SCRATCH_SQL_NAME
  SCRATCH_CLONE_TRIES=$PREPARE_TRIES SCRATCH_SET_TRIES=$PREPARE_TRIES
  SCRATCH_TRY_SECONDS=$(prepare_try_seconds "$delete_after") || die "prepare: reading the delete time '$delete_after' failed"
  scratch_track_io "$name"
  scratch_log_flags "$name"
  scratch_insights "$name" off
  scratch_step create "$started"
  started=$(utc_ms)
  scratch_up "$name"
  scratch_step up "$started"
  started=$(utc_ms)
  if [ -n "$SEED_MANIFEST" ]; then
    restore_seed_run "$SEED_MANIFEST" "$SEED_ISSUE" "$SEED_WAIT" "$DUMP_SA" "$DUMP_JOBS"
  else
    restore_run "$DUMP_BUCKET" "$DUMP_PREFIX" "$DUMP_SA" "$DUMP_JOBS" "$DUMP_CLAIM"
  fi
  scratch_step restore "$started"
  prepare_dump_kind
  prepare_disk_check
  prepare_mark "$name"
  [ -z "$SEED_MANIFEST" ] || prepare_seed_fixture
  prepare_dump_migrate
  [[ $PREPARE_FILL_RULES != done* ]] || prepare_fill_rules_kept
  for i in ${PREPARE_BEFORE[@]+"${!PREPARE_BEFORE[@]}"}; do
    prepare_before_multiply "${PREPARE_BEFORE[i]}" "$((i + 1))"
  done
  if state_is '.keyword_list_in_build // false'; then
    keyword_list_one ||
      die "prepare: the copy's servers must run with DISPATCH_SEARCH_KEYWORD_LIST at one: at another value their worker leaves up to 5,000 rows in search_items_unwritten, and a copy is ready only without any"
    start_tables_before
  fi
  started=$(utc_ms)
  scratch_settings
  scratch_step settings "$started"
  if [ -n "$PREPARE_SCRUBBED_ORDER" ]; then
    copy_id_set
    prepare_scrub "$private"
    COPY_SOURCE_RANKING=prepare_source_ranking
  else
    prepare_fill
    prepare_search_items
  fi
  prepare_drop_meaning_graphs
  prepare_m1_clone "$name" "$part"
  prepare_limits_start
  trap prepare_m1_failed USR1
  (
    LOADTEST_DIE_FILE=$RUN_DIR/prepare-m1.failed
    trap prepare_m1_exit EXIT
    trap 'trap - EXIT; exit 143' HUP INT TERM
    prepare_m1_build "$private"
  ) &
  PREPARE_M1_PID=$!
  snapshot=$(copy_snapshot prepare)
  started=$(utc_ms)
  COPY_DEFER_READY=1 COPY_DEADLOCK_INSTANCE=$name
  if ((PREPARE_INDEX_BUILDS > 1)); then
    tier=$(jq -er .tier "$RUN_DIR/instance.json") ||
      die "prepare: the tool's instance line ($RUN_DIR/instance.json) names no tier, from which -index-builds takes the instance's memory"
    COPY_MULTIPLY_FLAGS+=" -index-builds $PREPARE_INDEX_BUILDS -instance-tier $tier"
  fi
  COPY_SCOPE_QUESTIONS_SQL=${OPT[scope-questions-sql]:-}
  copy_run "$COPY_MULTIPLE" "$COPY_BASELINES" "$private" false "$snapshot" ""
  scratch_step copy "$started"
  # shellcheck disable=SC2016
  SCRATCH_STEPS=$(jq -c --argjson c "$COPY_STEPS" '. + $c' <<<"$SCRATCH_STEPS") || die "prepare: recording the copy's step times failed"
  scratch_step fills-after-multiply "$COPY_SEED_FINISH_STARTED" "$COPY_SEED_FINISH_ENDED"
  prepare_calls_again
  prepare_seed_finish_steps
  prepare_first_count
  [ -z "$PREPARE_M1_PID" ] || prepare_m1_join
  multiple=$(call_again kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq -er .multiple) && [[ $multiple =~ ^[1-9][0-9]*$ ]] ||
    die "prepare: reading the copy's multiple from $COPY_DIR/copy.json in the runner failed"
  prepare_derived_rows_start
  started=$(utc_ms)
  prepare_hnsw_count "database dispatch" "$multiple" "$COPY_DIR/hnsw-m10.json" "$COPY_DIR/hnsw-m1.json"
  scratch_step hnsw-m10 "$started"
  prepare_largest_graph
  [ -z "$COPY_SCOPE_QUESTIONS_SQL" ] || prepare_scope_count
  prepare_databases
  [ -z "${OPT[neighbour-profile]:-}" ] || neighbour_seed "$name" dispatch "$COPY_DIR"
  copy_visibility_check prepare public "nothing was frozen"
  left=$(copy_step_bound) || exit 1
  repair_wait "$(($(now) + left))" "the finished copy" prepare_prerequisites
  prepare_derived_rows_wait
  prepare_unwritten_wait
  prepare_keyword_option_wait
  PREPARE_COPY_CHECK=null PREPARE_GRAPH_READS=null
  [ -z "${OPT[copy-check-sql]:-}" ] || prepare_copy_check "${OPT[copy-check-sql]}"
  scratch_freeze
  prepare_workers_back "$name"
  if [ -n "${OPT[graph-reads]:-}" ]; then
    prepare_graph_reads walks "$GRAPH_WALKS_SECONDS"
    # shellcheck disable=SC2016 # $s and the others are jq's variables
    PREPARE_GRAPH_READS=$(jq -nc --arg s "${OPT[graph-reads-sha256]}" --slurpfile d "$RUN_DIR/graph-depth.json" --slurpfile m "$RUN_DIR/graph-walks-m1.json" \
      --slurpfile w "$RUN_DIR/graph-walks.json" '{sha256: $s, depth: $d[0], walks_m1: $m[0], walks: $w[0]}') ||
      die "prepare: recording the numbers of --graph-reads failed"
  fi
  prepare_ready
  prepare_ship
  PREPARE_SHIPPED=1
  prepare_limits_stop
  [ -z "${OPT[ready-tier]:-}" ] || prepare_ready_tier "$name"
  down_run
  RUN_TAKEN=""
}

# From the end of its fills a preparation holds a copy of many hours, which a failure deletes. So its
# calls to the cluster and to the database are tried for some minutes before they end it.
prepare_calls_again() {
  exec {CALL_NOTES}>&2
  CALL_TRIES=11 EXEC_REFUSALS=60 LOCK_READ_TRIES=60
}

prepare_dump_kind() {
  if state_is '.restore.scrubbed_dump != null'; then
    [ -n "$DUMP_CLAIM" ] || die "prepare: the restored dump is one of a scrubbed copy, which only --dump-claim takes, so nothing was made of it"
  else
    [ -z "$DUMP_CLAIM" ] || die "prepare: --dump-claim holds no dump of a scrubbed copy (its record names no scrubbed_dump), so nothing was made of it"
  fi
}

prepare_dump_migrate() {
  local log=$RUN_DIR/logs/prepare-migrations.log before after what="prepare: the scrubbed copy's migrations"
  [ -n "$DUMP_CLAIM" ] || {
    prepare_migrate
    return 0
  }
  sql_pod_up "$what"
  before=$(prepare_migrations "$log") || {
    restore_delete
    die "$what could not be read before the migrate step; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  }
  prepare_migrate
  after=$(prepare_migrations "$log") || {
    restore_delete
    die "$what could not be read after the migrate step; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  }
  restore_delete
  # shellcheck disable=SC2016 # $a and $b are jq variables
  PREPARE_MIGRATED=$(jq -nc --slurpfile b <(printf '%s\n' "$before") --slurpfile a <(printf '%s\n' "$after") '$a[0] - $b[0]') ||
    die "$what could not be compared"
  if [ "$PREPARE_MIGRATED" = '[]' ]; then
    note "prepare: the migrate step applied nothing to the scrubbed copy"
  else
    note "prepare: the migrate step applied to the copy after its scrub: $(jq -r 'map("\(.version) \(.name)") | join(", ")' <<<"$PREPARE_MIGRATED"); loadgen copy refuses it where no list of its names each of them"
  fi
}

prepare_migrations() {
  sql_pod_psql 600 dispatch -c "select coalesce(json_agg(json_build_object('version', version, 'name', name) order by version), '[]'::json) from schema_migrations" 2>>"$1"
}

# prepare_scrub PRIVATE: the scrub of production's dump on the main copy; the dump of a scrubbed copy has had its own.
prepare_scrub() {
  local started tail words
  PREPARE_SEARCH_BUILD='{"outcome": "none", "line": null, "failures": []}' PREPARE_SEARCH_ITEMS=null
  [ -z "$DUMP_CLAIM" ] || return 0
  prepare_search_items
  copy_guard "prepare: the scrub" ", so nothing was scrubbed; its message is above"
  copy_image_migration_require dispatch
  words=$(copy_delete_words) || exit 1
  public_projects_put
  tail="-private-projects $1 -out $COPY_DIR -copy-id $COPY_ID ${PUBLIC_PROJECTS_FLAG% }"
  [ -z "$COPY_TITLE_CHECK_ACCEPT" ] || tail="${tail% } -title-check-accept $COPY_TITLE_CHECK_ACCEPT"
  started=$(utc_ms)
  note "prepare: scrubbing the copy $COPY_ID before its clone is made (loadgen copy -scrub-only)"
  copy_detached prepare-scrub 86400 "the scrub (loadgen copy -scrub-only)" "$(copy_script prepare-scrub dispatch -scrub-only "${tail% }")" "$words"
  scratch_step scrub "$started"
}

prepare_disk_check() {
  local bytes disk fits need m=$COPY_MULTIPLE or=" or a smaller --multiple"
  [ "$m" != 0 ] || m=1 or=""
  bytes=$(state '.restore.size_bytes // empty') && [[ $bytes =~ ^[1-9][0-9]*$ ]] ||
    die "prepare: state.json holds no restored size of database dispatch ('$bytes'), so it cannot be held to the instance's disk"
  disk=$(jq -er '.dataDiskSizeGb | tostring | select(test("^[1-9][0-9]*$"))' "$RUN_DIR/instance.json") ||
    die "prepare: the tool's instance line ($RUN_DIR/instance.json) names no dataDiskSizeGb, so the restored size cannot be held to the instance's disk"
  fits=$(awk -v b="$bytes" -v d="$disk" -v f="$PG_CLAIM_FILL" 'BEGIN { printf "%d", d * 1073741824 * f / b }')
  need=$(awk -v b="$bytes" -v m="$m" -v f="$PG_CLAIM_FILL" 'BEGIN { printf "%.1f", b * m / f / 1073741824 }')
  ((fits >= m)) ||
    die "prepare: the restored database dispatch, $(pg_disk_gib "$bytes"), times multiple $m with 30% free needs $need GiB, above the instance's disk of $disk GiB (dataDiskSizeGb), which holds at most multiple $fits; give a larger --storage-gb$or"
  COPY_MAX_MULTIPLE=$fits
  # shellcheck disable=SC2016
  PREPARE_DISK=$(jq -cn --argjson b "$bytes" --argjson d "$disk" --argjson f "$fits" '{restored_bytes: $b, data_disk_size_gb: $d, holds_multiple: $f}')
  note "prepare: the instance's disk of $disk GiB holds the restored $(pg_disk_gib "$bytes") with 30% free up to multiple $fits, which the multiply takes as -max-multiple"
}

prepare_mark() {
  local name=$1 what="prepare: the mark" log=$RUN_DIR/logs/sql-mark.log started at rc=0
  copy_guard "$what" ", so the copy was not marked; its message is above"
  sql_pod_up "$what"
  if ! copy_is_ours "the SQL pod $RESTORE_POD" || ! kube cp "${OPT[mark-sql]}" "$RESTORE_POD:/work/mark.sql" -c restore >/dev/null ||
    ! kube cp "${OPT[guard-sql]}" "$RESTORE_POD:/work/guard.sql" -c restore >/dev/null; then
    restore_delete
    die "$what: copying --mark-sql and --guard-sql into the SQL pod $RESTORE_POD failed"
  fi
  started=$(utc_ms)
  if prepare_guard_run "$log"; then PREPARE_GUARD_BEFORE=passed; else PREPARE_GUARD_BEFORE=refused; fi
  note "$what: psql -f --mark-sql on database dispatch in the SQL pod $RESTORE_POD, the guard before it $PREPARE_GUARD_BEFORE; log $log"
  sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -v "copy_host=$(state .cloudsql.host)" -v "prod_address=$(state .cloudsql.prod_address)" \
    -v "copy_instance=$name" -f /work/mark.sql >>"$log" 2>&1 || rc=$?
  ((rc == 0)) || {
    restore_delete
    die "$what: psql -f --mark-sql on database dispatch ended with $rc, so the copy is not marked and nothing ran on it: $(grep -E 'ERROR|FATAL|error:' "$log" | tail -n 1)"
  }
  at=$(utc_ms)
  prepare_guard_run "$log" || {
    rc=$?
    restore_delete
    die "$what: the guard (--guard-sql) ended with $rc on the marked copy, so every check of it would refuse it: $(grep -E 'ERROR|FATAL|error:' "$log" | tail -n 1)"
  }
  PREPARE_GUARD_AFTER=passed
  # A seed holds no vector, so its fill ends after the migrate step, by this commit's functions.
  [ -n "$SEED_MANIFEST" ] || prepare_fill_rules "$log"
  restore_delete
  note "$what: marked instance $name; the guard $PREPARE_GUARD_BEFORE before the mark and $PREPARE_GUARD_AFTER after it"
  scratch_step mark "$started"
  # shellcheck disable=SC2016
  PREPARE_MARK=$(jq -cn --arg s "$(sha256sum <"${OPT[mark-sql]}" | cut -d' ' -f1)" --arg a "$at" --arg i "$name" '{sha256: $s, at: $a, instance: $i}') ||
    die "$what: recording the mark failed"
}

prepare_given_file() {
  local file=${OPT[$1]:-} want=${OPT[$2]:-} sum
  [ -f "$file" ] || die "prepare: --$1 '$file' is not a file"
  [[ $want =~ ^[0-9a-f]{64}$ ]] || die "prepare: --$2 '$want' is not a SHA-256"
  sum=$(sha256sum <"$file") && sum=${sum%% *}
  [ "$sum" = "$want" ] || die "prepare: --$1 '$file' has the SHA-256 $sum, not $want, so it is another text"
}

prepare_copy_check_opts() {
  prepare_given_file copy-check-sql copy-check-sha256
  [[ ${OPT[copy-check-percent]:-} =~ ^([1-9][0-9]?|100)$ ]] ||
    die "prepare: --copy-check-percent '${OPT[copy-check-percent]:-}' is not a whole number from 1 to 100"
}

# Nothing here stops prepare but a copy that is no longer this run's: the file tells of the copy's rows, and its reader decides.
prepare_copy_check() {
  local file=$1 what="prepare --copy-check-sql" log=$RUN_DIR/logs/sql-copy-check.log out=$RUN_DIR/copy-check.txt percent=${OPT[copy-check-percent]} started ended line rc=0
  copy_guard "$what" ", so the SQL did not run; its message is above"
  sql_pod_up "$what"
  note "$what: psql -f copy-check.sql on database dispatch in the SQL pod $RESTORE_POD; log $log"
  started=$(utc_ms)
  : >"$out"
  {
    kube cp "$file" "$RESTORE_POD:/work/copy-check.sql" -c restore >/dev/null 2>"$log" &&
      CALL_TRIES=1 sql_pod_psql 15000 dispatch -q -v VERBOSITY=sqlstate -v "percent=$percent" -c "$PREPARE_COPY_CHECK_SQL" -f /work/copy-check.sql >"$out" 2>>"$log"
  } || rc=$?
  ended=$(utc_ms)
  restore_delete
  scratch_step copy-check "$started" "$ended"
  # shellcheck disable=SC2016 # $s and the others are jq's variables
  PREPARE_COPY_CHECK=$(jq -cRn --arg s "${OPT[copy-check-sha256]}" --argjson p "$percent" --argjson rc "$rc" '[inputs | select(. != "")] as $all
    | [$all[] | capture("^(?<item>[^|]+)\\|(?<what>[^|]+)\\|(?<of>[0-9]+)\\|(?<differ>[0-9]+)$") | .of |= tonumber | .differ |= tonumber] as $lines
    | {result: (if any($lines[]; .differ > 0) then "not_zero" elif $rc != 0 or $lines == [] then "unchecked" else "all_zero" end), sha256: $s, percent: $p, exit: $rc, lines: $lines, other_lines: (($all | length) - ($lines | length))}' "$out") ||
    die "$what: recording the check's lines failed"
  while IFS= read -r line; do note "$what: $line"; done < <(
    # shellcheck disable=SC2016 # $why and the others are jq's variables
    jq -r --arg why "$(tail -n 1 -- "$log")" '[.lines[] | select(.differ > 0)] as $bad | (.lines | length) as $n
      | (.lines[] | "\(.item): \(.what): \(.differ) of \(.of)"),
        (if .other_lines > 0 then "\(.other_lines) of its lines \(if .other_lines == 1 then "is" else "are" end) not ITEM|WHAT|OF|DIFFER and \(if .other_lines == 1 then "is" else "are" end) not repeated here" else empty end),
        (if .exit != 0 then "psql ended with \(.exit) (\($why)), so the copy is NOT CHECKED TO THE END; prepare goes on"
         elif $n == 0 then "the file printed no such line, so the copy is NOT CHECKED; prepare goes on" else empty end),
        (if $bad != [] then "\($bad | length) of \($n) lines are NOT 0: \($bad | map("\(.item): \(.what) (\(.differ) of \(.of))") | join("; ")); prepare goes on"
         elif .exit == 0 and $n > 0 then "each of the \($n) lines is 0" else empty end)' <<<"$PREPARE_COPY_CHECK"
  )
}

# The numbers and settings that the script of --graph-reads printed as $raw, which ended with $rc; nothing else of it is kept.
# shellcheck disable=SC2016 # $raw and the others are jq's variables
GRAPH_READS_JQ='def count: type == "number" and . >= 0 and floor == .;
  def time: type == "number" and . >= 0;
  def settings: type == "object" and all(to_entries[]; (.key | test("\\A[A-Z][A-Z0-9_]*\\z")) and (.value | test("\\A[A-Za-z0-9._:/-]{0,64}\\z")));
  def whole: if $call == "walks" then [.walks[].walk] == [range(1; 11)] and all(.walks[]; (.pages | count) and (.milliseconds | time))
    else ([.searches, .rows, .graph_bytes] | all(count)) and (.seconds | time) and [.depths[].name] == ["today", "chosen", "deeper"]
      and all(.depths[]; ([.depth, .found, .of] | all(count)) and .of > 0 and .found <= .of and (.seconds | time) and (.env | settings)) end;
  (try ($raw | fromjson | if whole then . else null end) catch null) as $r
  | if $call == "walks" then {walks: (if $rc == 0 and $r != null then [$r.walks[] | {walk, pages, milliseconds}] else null end), exit: $rc}
    elif $rc != 0 or $r == null then {result: "no_reading", exit: $rc}
    else $r.depths[0] as $today
      | def holds: 100 * .found >= 97 * .of and 100 * ($today.found * .of - .found * $today.of) <= $today.of * .of;
        ([$r.depths[1:][] | select(holds)][0]) as $d
      | {result: ($d.name // "missed"), exit: $rc} + (if $d then {dispatch_env: $d.env} else {} end)
        + ($r | {searches, rows, graph_bytes, seconds, depths: [.depths[] | {name, depth, found, of, seconds, env}]}) end'

# prepare_graph_reads walks-m1|depth|walks SECONDS [MANIFEST VALUE]...: one call of --graph-reads' script, its numbers
# in graph-NAME.json. Its pod stands beside the SQL pod, which the multiple's steps make and delete while the clone is read.
prepare_graph_reads() {
  local name=$1 call=${1%-m1} seconds=$2 what="prepare --graph-reads ${1%-m1}" log=$RUN_DIR/logs/sql-graph-$1.log raw=$RUN_DIR/graph-$1.out on="database dispatch" started rc=0
  shift 2
  (($# == 0)) || on="the clone $PREPARE_M1"
  note "$what: sh graph-reads.sh $call on $on, at most $seconds s; log $log"
  started=$(utc_ms)
  (
    LOADTEST_DIE_FILE="" SQL_POD_ROLE=graph-reads SQL_POD_VALUES=("$@")
    ((seconds > 0)) || die "$what: --m1-life leaves no time for it"
    sql_pod_up "$what"
    # shellcheck disable=SC2016 # the pod's sh expands them
    kube cp "${OPT[graph-reads]}" "$RESTORE_POD:/work/graph-reads.sh" -c restore >&2 &&
      copy_exec "$RESTORE_POD" restore "the pod $RESTORE_POD" -t "$seconds" sh -c 'PGHOST=$DSN_HOST PGPORT=$DSN_PORT PGUSER=$DSN_USER PGPASSWORD=$DSN_PASSWORD PGSSLMODE=$DSN_SSLMODE PGDATABASE=dispatch PGOPTIONS="-c statement_timeout=0" sh /work/graph-reads.sh "$1"' sh "$call"
  ) >"$raw" 2>"$log" || rc=$?
  SQL_POD_ROLE=graph-reads restore_delete
  scratch_step "graph-$name" "$started"
  jq -nc --rawfile raw "$raw" --arg call "$call" --argjson rc "$rc" "$GRAPH_READS_JQ" >"$RUN_DIR/graph-$name.json" ||
    die "$what: recording its numbers failed"
  # shellcheck disable=SC2016 # $why is jq's variable
  note "$what: $(jq -r --arg why "$(tail -n 1 -- "$log")" 'def missing: "no numbers (its exit \(.exit)\(if .exit != 0 then ", " + $why else "" end)); prepare goes on";
    if has("walks") then (if .walks == null then missing else "ten walks: " + ([.walks[] | "\(.pages) pages in \(.milliseconds) ms"] | join(", ")) end)
    elif .result == "no_reading" then missing
    else "\(.result): " + ([.depths[] | "\(.name) (\(.depth)) found \(.found) of \(.of)"] | join(", ")) end' "$RUN_DIR/graph-$name.json")"
}

prepare_m1_graph_reads() {
  local left
  left=$(($(date -u -d "$PREPARE_M1_DELETE_AFTER" +%s) - $(now) - PREPARE_M1_MARGIN_SECONDS))
  prepare_graph_reads "$1" "$((left < $2 ? left : $2))" "DSN_INSTANCE=$PREPARE_M1" "DSN_HOST=$PREPARE_M1_ADDRESS" "DSN_LOGIN_SECRET=$PREPARE_M1_SECRET"
}

prepare_guard_run() {
  sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -v "copy_host=$(state .cloudsql.host)" -v "prod_address=$(state .cloudsql.prod_address)" \
    -v "neighbour_prefix=$PREPARE_NEIGHBOUR_PREFIX" -v "instance_prefix=$SCRATCH_PREFIX" -f /work/guard.sql >>"$1" 2>&1
}

prepare_seed_fixture() {
  local what="prepare: the seed's fixture preparation" log=$RUN_DIR/logs/sql-seed-fixture.log started before want sha
  sha=$(state .restore.seed_dump_sha256) want=$(jq -r .seed.migration "$SEED_MANIFEST")
  copy_guard "$what" ", so the seed was not prepared; its message is above"
  started=$(utc_ms)
  sql_pod_up "$what"
  before=$(prepare_seed_sql 'select max(version) from schema_migrations') || {
    restore_delete
    die "$what: reading the restored seed's migration failed; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  }
  [ "$before" = "$want" ] || {
    restore_delete
    die "$what: the restored seed is at migration $before, the manifest says $want"
  }
  if [ "$SEED_PREPARED" = true ]; then
    note "$what: the manifest ${SEED_MANIFEST##*/} says that the seed's creator event is prepared, so loadgen replay-creator-sql's statement does not run"
    # shellcheck disable=SC2016
    PREPARE_SEED_FIXTURE=$(jq -cn --arg sha "$sha" '{ran: false, seed_dump_sha256: $sha, creator_event_prepared: true}')
  else
    PREPARE_SEED_FIXTURE=$(prepare_seed_sql "$SEED_CREATOR_SQL") || {
      restore_delete
      die "$what: loadgen replay-creator-sql's statement failed on the restored seed; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
    }
    jq -e --arg sha "$sha" '.ran == true and .seed_dump_sha256 == $sha and .project == "LINUX" and .person == "person-seed" and .events_changed == 1' \
      <<<"$PREPARE_SEED_FIXTURE" >/dev/null 2>&1 || {
      restore_delete
      die "$what: the fixture preparation returned no verified changed-event record for the seed $sha: $PREPARE_SEED_FIXTURE"
    }
  fi
  note "$what: $PREPARE_SEED_FIXTURE"
  replay_move_ids prepare prepare_seed_sql prepare_seed_sql
  restore_delete
  scratch_step seed-fixture "$started"
}

prepare_seed_sql() {
  sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -q -c "$1" 2>>"$RUN_DIR/logs/sql-seed-fixture.log"
}

prepare_migrate() {
  local started
  if ! state_is '.migrate_step // false' || ! state_is '.migrate_job != false'; then
    note "$CMD: the build runs no migrate Job here"
    return 0
  fi
  copy_guard "$CMD: the migrate step" ", so no migrate Job ran; its message is above"
  started=$(utc_ms)
  migrate_job_run "${P}dispatch" || die "$CMD: $MIGRATE_ERROR"
  if [ "$CMD" = prepare ]; then scratch_step migrate "$started"; fi
}

# prepare_m1_migrate: the migrate step on the 1x clone, whose second run has emptied release_pass_receipts, as the
# multiply does on the main copy: without them no server is ready. It works on a state.json of its own, since the main
# copy's holds the step of the main copy, whose shell writes that file at the same time.
prepare_m1_migrate() {
  local main=$STATE STATE=$RUN_DIR/prepare-m1-state.json
  cp -- "$main" "$STATE" || die "prepare: copying state.json for the migrate step on the 1x clone $PREPARE_M1 failed"
  state_is '.migrate_step == true and .migrate_job != false' || return 0
  migrate_job_run "${P}dispatch-m1" "DSN_HOST=$PREPARE_M1_ADDRESS" "DSN_LOGIN_SECRET=$PREPARE_M1_SECRET" ||
    die "prepare: on the 1x clone $PREPARE_M1, $MIGRATE_ERROR"
}

read -r -d '' PREPARE_MIGRATE_WAIT <<'SCRIPT' || true
esc() { printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e "s/'/\\\\'/g"; }
export DATABASE_URL="host='$(esc "$DSN_HOST")' port='$(esc "$DSN_PORT")' user='$(esc "$DSN_USER")' password='$(esc "$DSN_PASSWORD")' dbname=dispatch sslmode=require"
exec /usr/local/bin/envoy-dispatch migrate wait --timeout 30s
SCRIPT

# prepare_missing DEPLOYMENT: what the image misses in the copy's database, by its own rule, or nothing. It names the
# database itself where it could not read it, which is no answer.
prepare_missing() {
  local said rc=0
  said=$(kube_for 90 exec "deployment/$1" -c envoy-dispatch -- sh -ec "$PREPARE_MIGRATE_WAIT" 2>&1 </dev/null) || rc=$?
  if ((rc != 0)) && { ! grep -q '^migrate wait: missing ' <<<"$said" || grep -qx 'migrate wait: missing database' <<<"$said"; }; then
    printf '%s\n' "$said" >&2
    return "$rc"
  fi
  sed -n 's/^migrate wait: missing //p' <<<"$said" | paste -sd, | sed 's/,/, /g'
}

# prepare_prerequisites: asks the image, and not /readyz, which a server answers from its first yes on. What is missing
# the migrate step writes again, so it runs once more here; after that only a person can know why.
prepare_prerequisites() {
  local d missing log=$RUN_DIR/logs/prepare-prerequisites.log
  state_is '.migrate_step == true and .migrate_job != false' || return 0
  d=$(dispatch_replicas) || die "prepare: reading the run's Dispatch Deployments from state.json failed"
  d=${d%% *} REPAIR_WHY="envoy-dispatch migrate wait in a pod of $d gave no answer, see $log"
  missing=$(call_again prepare_missing "$d" 2>>"$log") || return "$COPY_REPAIR_STATUS"
  if [ -n "$missing" ] && [ -z "$PREPARE_MIGRATED_AGAIN" ]; then
    PREPARE_MIGRATED_AGAIN=1
    note "prepare: the finished copy misses $missing, without which no server of its image is ready, so the migrate step runs once more"
    migrate_job_run "${P}dispatch" || note "prepare: $MIGRATE_ERROR"
    missing=$(call_again prepare_missing "$d" 2>>"$log") || return "$COPY_REPAIR_STATUS"
  fi
  REPAIR_WHY="it misses $missing after one more migrate step, so no clone of it may be made"
  [ -z "$missing" ] || return "$COPY_REPAIR_STATUS"
  note "prepare: the finished copy misses nothing that the servers of its image wait for (envoy-dispatch migrate wait in a pod of $d)"
}

prepare_fill_rules() {
  local rc=0
  PREPARE_FILL_RULES=$(sql_pod_psql 600 dispatch -c "$PREPARE_FILL_RULES_SQL" 2>>"$1") || rc=$?
  [[ $rc == 0 && $PREPARE_FILL_RULES =~ ^(open|done)(\;[^\;=]+=[0-9a-f]{32})*$ ]] || {
    restore_delete
    die "prepare: reading the functions of the meaning_vectors fill on dispatch ended with $rc ('$PREPARE_FILL_RULES'); $1 says why"
  }
}

# No server runs an ended fill again, so after a migrate step that changes its functions the copy would keep the rows of the older ones.
prepare_fill_rules_kept() {
  local before=$PREPARE_FILL_RULES changed
  sql_pod_up "prepare: the functions of the meaning_vectors fill"
  prepare_fill_rules "$RUN_DIR/logs/sql-fill-rules.log"
  restore_delete
  [[ $PREPARE_FILL_RULES == done* ]] || {
    note "prepare: the migrate step opened the fill of meaning_vectors again, so this commit's functions write its rows"
    return 0
  }
  changed=$(tr ';' '\n' <<<"$before;$PREPARE_FILL_RULES" | sort | uniq -u | sed 's/=[0-9a-f]*$//' | sort -u | paste -sd' ' -)
  [ -z "$changed" ] ||
    die "prepare: the migrate step changed $changed, which the dump's ended fill of meaning_vectors ran, so the copy's vectors stand by the older rule; take a dump whose fill ran with this commit's functions"
  note "prepare: the migrate step left the $(tr -cd ';' <<<"$before" | wc -c) functions of the dump's ended fill as they were"
}

prepare_fill_resume() {
  local log=$1 stage=${2:-source} backup quoted rc=0
  backup=$(jq -er '.restore | if .kind == "seed" then "seed:" + .seed_dump_sha256
    elif .bucket != null and .dump_prefix != null then "gs://" + .bucket + "/" + .dump_prefix
    elif .claim != null and .dump_prefix != null then "claim:" + .claim + "/" + .dump_prefix
    else empty end' "$STATE") || {
    restore_delete
    die "prepare: resuming public.meaning_vectors_fill requires the restored dump or seed's recorded backup reference"
  }
  quoted=${backup//\'/\'\'}
  PREPARE_FILL_STATE=$(sql_pod_psql 600 dispatch -c "update public.meaning_vectors_fill set backup_ref = '$quoted', paused = false where singleton and paused returning case when done then 'done' else 'filling' end" 2>>"$log") || rc=$?
  [[ $rc == 0 && $PREPARE_FILL_STATE =~ ^(done|filling)$ ]] || {
    restore_delete
    die "prepare: resuming public.meaning_vectors_fill ended with $rc ('$PREPARE_FILL_STATE'); $log says why; no fill server was started"
  }
  state_set '.fill_resumes[$stage] = {backup_ref: $backup, at: $at}' \
    --arg stage "$stage" --arg backup "$backup" --arg at "$(utc_ms)"
  note "prepare: resumed public.meaning_vectors_fill with the restored backup reference"
}

copy_resume_fill() {
  local log=$RUN_DIR/logs/copy-fill-resume.log
  sql_pod_up "copy: the meaning_vectors fill"
  prepare_fill_read "$log"
  if [ "$PREPARE_FILL_STATE" = paused ]; then prepare_fill_resume "$log" multiplied; fi
  restore_delete
}

copy_ready_wait() {
  local stage=$1 sql=$2 seconds=$3 context=$4 read=${5:-$(($3 < 60 ? $3 + 1 : 60))} deadline reading rc nap log=$RUN_DIR/logs/copy-readiness.log
  deadline=$(($(now) + seconds))
  while :; do
    rc=0
    reading=$(sql_pod_psql "$read" dispatch -c "$sql" 2>&1) || rc=$?
    printf '%s: %s\n' "$stage" "$reading" >>"$log"
    ((rc == 0)) && [ -n "$reading" ] || {
      restore_delete
      die "$context: reading $stage readiness failed (exit $rc): $reading; $log holds the reading"
    }
    case $reading in
      ready) return 0 ;;
      absent:*) note "$context: $stage ${reading#absent:}; no wait is available"; return 0 ;;
      pending:*) ;;
      *)
        restore_delete
        die "$context: $stage readiness returned an unknown answer: $reading"
        ;;
    esac
    (($(now) < deadline)) || {
      restore_delete
      die "$context: $stage was not ready within $seconds s: ${reading#pending:}; $log holds each reading"
    }
    nap=$((deadline - $(now)))
    ((nap <= PREPARE_FILL_POLL_SECONDS)) || nap=$PREPARE_FILL_POLL_SECONDS
    sleep "$nap"
  done
}

copy_ready_optional() {
  local stage=$1 tables=$2 sql=$3 seconds=$4 context=$5 table present
  for table in $tables; do
    present=$(sql_pod_psql 60 dispatch -c "select to_regclass('public.$table') is not null" 2>&1) || {
      restore_delete
      die "$context: reading whether $stage has public.$table failed: $present"
    }
    case $present in
      t) ;;
      f) note "$context: $stage is absent: no public.$table; no wait is available"; return 0 ;;
      *) restore_delete; die "$context: reading whether $stage has public.$table returned '$present'" ;;
    esac
  done
  copy_ready_wait "$stage" "$sql" "$seconds" "$context" "${@:6}"
}

COPY_READY_GRAPHS_SQL=$(<"$here/readiness-graphs.sql")
COPY_READY_OWED_SQL=$(<"$here/readiness-owed-indexes.sql")
COPY_READY_RESIDENCY_SQL=$(<"$here/readiness-residency.sql")
COPY_READY_SEARCH_SQL=$(<"$here/readiness-search.sql")

copy_ready_owed() {
  copy_ready_optional owed-indexes index_build_declarations "$COPY_READY_OWED_SQL" "$1" "$2"
}

# What a seed's copy waits for too. A seed goes on without the search index whose build failed, which its prepare.json
# records, so only an image-migrated copy waits for the search work as well.
copy_ready_meaning() {
  local seconds=$1 context=$2
  copy_ready_optional fill meaning_vectors_fill "select case when coalesce(bool_and(done and not paused), false) then 'ready' else 'pending:public.meaning_vectors_fill is unfinished or paused' end from public.meaning_vectors_fill where singleton" "$seconds" "$context"
  copy_ready_owed "$seconds" "$context"
  copy_ready_optional graphs meaning_vectors "$COPY_READY_GRAPHS_SQL" "$seconds" "$context"
  copy_ready_optional residency "meaning_vectors_residency meaning_vectors_residency_epochs" "$COPY_READY_RESIDENCY_SQL" "$seconds" "$context"
}

copy_ready_all() {
  local seconds=$1 context=$2
  copy_ready_meaning "$seconds" "$context"
  copy_ready_optional search search_items "$COPY_READY_SEARCH_SQL" "$seconds" "$context"
  copy_ready_optional search-items search_items_fill "select case when coalesce(bool_and(done), false) then 'ready' else 'pending:public.search_items_fill is unfinished; this server may have no search items fill loop' end from public.search_items_fill" "$seconds" "$context"
  copy_ready_optional word-counts search_word_projects "select case when exists (select from public.search_word_projects where listed) then 'pending:search word counts are listed; waiting for dispatch: the search word counts walk finished' else 'ready' end" "$seconds" "$context"
  copy_ready_optional bm25-counts search_items_bm25_terms_fill "select case when coalesce(bool_and(done), false) then 'ready' else 'pending:BM25 counts are unfinished; waiting for dispatch: BM25 count fill finished' end from public.search_items_bm25_terms_fill" "$seconds" "$context"
}

prepare_natsfree_apply() {
  local name=$1 values=() text manifest
  text=$(manifest_values) || die "prepare: reading state.json's values for $name failed"
  mapfile -t values <<<"$text"
  manifest=$(RENDER_WITHOUT_GITHUB_FAKE=1 render_manifest "$MANIFESTS/dispatch.yaml" "DISPATCH_NAME=$name" "DISPATCH_SERVICE=$name" \
    "DISPATCH_ROLE=$name" "DSN_HOST=$2" "DSN_LOGIN_SECRET=$3" "DSN_INSTANCE=$4" "${values[@]}") ||
    die "prepare: rendering $name, a Dispatch with no NATS, from manifests/dispatch.yaml failed (above), so it was not applied"
  copy_server_change dispatch "" 0 kube "${SSA[@]}" <<<"$manifest" >/dev/null ||
    die "prepare: applying $name, a Dispatch with no NATS, failed"
  dispatch_env_set "$name"
  kube set env "deployment/$name" DISPATCH_NATS_DISABLED=1 ENVOY_ACCOUNT_TOKEN_FILE- >/dev/null ||
    die "prepare: kubectl could not set DISPATCH_NATS_DISABLED=1 and take ENVOY_ACCOUNT_TOKEN_FILE off deployment $name, so it was not started"
}

prepare_natsfree_delete() {
  scale_to "$1" 0
  copy_is_ours "the Dispatch $1" || die "prepare: refusing to delete $1 in $NS: the lock does not give this run that Deployment (above)"
  kube delete "deployment/$1" "service/$1" "service/$1-pprof" --ignore-not-found >/dev/null || die "prepare: deleting $1 (its Deployment and Services) failed"
}

prepare_fill() {
  local started deadline log=$RUN_DIR/logs/prepare-fill.log
  copy_guard "prepare: the meaning_vectors fill" ", so no Dispatch was started; its message is above"
  started=$(utc_ms)
  sql_pod_up "prepare: the meaning_vectors fill"
  prepare_fill_read "$log"
  if [ "$PREPARE_FILL_STATE" = paused ]; then
    if copy_image_migrated dispatch; then
      prepare_fill_resume "$log"
    else
      restore_delete
      die "prepare: dispatch's meaning_vectors fill is paused (public.meaning_vectors_fill), as a migration leaves it until a backup, and only an operator resumes it; a paused fill fills nothing and its graphs build nothing, so no server was started"
    fi
  fi
  [ -z "$SEED_MANIFEST" ] || prepare_seed_embedder
  note "prepare: filling meaning_vectors on dispatch through dispatch-fill, a Dispatch with no NATS, until public.meaning_vectors_fill is done"
  prepare_natsfree_apply "${P}dispatch-fill" "$(state .cloudsql.host)" "$(state .cloudsql.login_secret)" "$(state .cloudsql.instance)"
  # The queue paces itself by production's quota, which would hold a stand-in's fill for an hour.
  [ -z "$SEED_MANIFEST" ] ||
    kube set env "deployment/${P}dispatch-fill" DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000000 >/dev/null ||
    die "prepare: kubectl could not lift dispatch-fill's embedding quota, so it was not started"
  scale_to "${P}dispatch-fill" 1
  deadline=$(($(now) + PREPARE_FILL_SECONDS))
  until [ "$PREPARE_FILL_STATE" = done ]; do
    (($(now) < deadline)) || {
      restore_delete
      die "prepare: dispatch's meaning_vectors fill was not done within $PREPARE_FILL_SECONDS s of dispatch-fill's start; its log says how far it got"
    }
    sleep "$PREPARE_FILL_POLL_SECONDS"
    prepare_fill_read "$log"
    [ "$PREPARE_FILL_STATE" != paused ] || {
      restore_delete
      die "prepare: dispatch's meaning_vectors fill was paused while dispatch-fill filled it (public.meaning_vectors_fill), so it would never be done"
    }
  done
  [ -z "$SEED_MANIFEST" ] || prepare_seed_vectors
  prepare_search_build_wait "$log"
  if copy_image_migrated dispatch; then
    copy_ready_all "$PREPARE_FILL_SECONDS" prepare
  else
    copy_ready_owed "$PREPARE_FILL_SECONDS" prepare
  fi
  restore_delete
  prepare_natsfree_delete "${P}dispatch-fill"
  scratch_step fill "$started"
}

# prepare_seed_embedder also renders the copy's Dispatch again: up rendered it before the stand-in, and a
# server without an embedder never reads the meaning graphs, which copy_run waits for.
prepare_seed_embedder() {
  OPT[embed-no-record]="the seed holds no vector, so its windows take the stand-in's before the graphs are built"
  OPT[stub-embed-latency]=1ms OPT[stub-embed-documents-latency]=1ms
  stub_embed_up seed prepare "$COPY_DIR"
  apply_dispatch
}

prepare_seed_vectors() {
  local started
  started=$(utc_ms)
  copy_load_state
  note "prepare: waiting until every search window of the seed has its vector (loadgen seed-finish -only vectors)"
  # shellcheck disable=SC2016
  copy_detached prepare-seed-vectors $((PREPARE_FILL_SECONDS + 600)) "loadgen seed-finish -only vectors" \
    "$(printf '# prepare-seed-vectors\n%s\n/work/loadgen seed-finish -pg-file "$f" -only vectors -unindexed-documents %s -timeout %ss\n' "$COPY_DSN_ENV_PREFIX" "$SEED_UNINDEXED_DOCUMENTS" "$PREPARE_FILL_SECONDS")" \
    "$(seed_finish_bound)"
  scratch_step seed-vectors "$started"
}

prepare_fill_read() {
  local rc=0
  PREPARE_FILL_STATE=$(sql_pod_psql 600 dispatch -c "$PREPARE_FILL_SQL" 2>>"$1") || rc=$?
  case $rc:$PREPARE_FILL_STATE in
    0:done | 0:paused | 0:filling) ;;
    *)
      restore_delete
      die "prepare: reading public.meaning_vectors_fill on dispatch ended with $rc ('$PREPARE_FILL_STATE'); $1 says why"
      ;;
  esac
}

prepare_search_build_wait() {
  local sql_log=$1 log=$RUN_DIR/logs/dispatch-fill.log deadline reading held building start end failed failures posted=0 at text why waited="" rc outcome=none line=""
  deadline=$(($(now) + PREPARE_FILL_SECONDS))
  while :; do
    rc=0
    reading=$(sql_pod_psql 600 dispatch -c "$PREPARE_SEARCH_BUILD_SQL" 2>>"$sql_log") || rc=$?
    IFS='|' read -r held building <<<"$reading"
    [[ $rc == 0 && $held =~ ^[0-9]+$ && $building =~ ^[0-9]+$ ]] || {
      restore_delete
      die "prepare: reading whether a search index build runs on dispatch (pg_locks and pg_stat_progress_create_index) ended with $rc ('$reading'); $sql_log says why"
    }
    kube_read exec "deployment/${P}dispatch-fill" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" >"$log" 2>&1 || {
      restore_delete
      die "prepare: reading dispatch-fill's log for its search index build failed; $log holds what kubectl said"
    }
    read -r start end failed failures < <(awk -v s="$PREPARE_SEARCH_BUILD_START_RE" -v e="$PREPARE_SEARCH_BUILD_END_RE" -v f="$PREPARE_SEARCH_BUILD_FAILED_RE" \
      '$0 ~ s { a = NR } $0 ~ e { b = NR } $0 ~ f { c = NR; n++ } END { print a + 0, b + 0, c + 0, n + 0 }' "$log")
    while ((posted < failures)); do
      posted=$((posted + 1))
      read -r at text < <(awk -v f="$PREPARE_SEARCH_BUILD_FAILED_RE" -v k="$posted" '$0 ~ f && ++n == k { print NR, $0; exit }' "$log")
      note "prepare: dispatch-fill's search index build failed, failure $posted of $PREPARE_SEARCH_BUILD_FAILURES (line $at of $log in the pod $HOSTNAME): $(server_log_typed <<<"$text")"
    done
    ((failures < PREPARE_SEARCH_BUILD_FAILURES || failed <= end || held > 0 || building > 0)) || break
    why=""
    ((held == 0)) || why+="sessions holding the search index build's advisory lock on dispatch: $held; "
    ((building == 0)) || why+="index builds of search_items running on dispatch: $building; "
    ((start <= end)) || why+="dispatch-fill's log starts the background build at line $start of $log and holds no end line after it; "
    [ -n "$why" ] || break
    (($(now) < deadline)) || {
      restore_delete
      die "prepare: dispatch-fill's search index build was not done within $PREPARE_FILL_SECONDS s (--graph-build-timeout) of the fill's end: ${why%; }; nothing past the fill was made"
    }
    [ -n "$waited" ] || note "prepare: waiting for dispatch-fill's search index build to end before dispatch-fill stops: ${why%; }"
    waited=1
    sleep "$PREPARE_FILL_POLL_SECONDS"
  done
  if ((failures >= PREPARE_SEARCH_BUILD_FAILURES && failed > end)); then
    outcome=failed line=$(sed -n "${failed}p" "$log" | server_log_typed)
    if copy_image_migrated dispatch; then
      restore_delete
      die "prepare: dispatch-fill's search index build failed for the third time (line $failed of $log in the pod $HOSTNAME): $line; the image-migrated dump is not ready and nothing was frozen"
    fi
    note "prepare: dispatch-fill's search index build failed for the third time (line $failed of $log in the pod $HOSTNAME: $line) and none runs on dispatch, so dispatch-fill stops; prepare.json records the build failed, and derive and shape refuse to clone the copy without INFRA-7302's fix"
  elif ((end > 0)); then
    outcome=built line=$(sed -n "${end}p" "$log" | server_log_typed)
    note "prepare: dispatch-fill's search index build has ended (line $end of $log in the pod $HOSTNAME) and none runs on dispatch, so dispatch-fill stops"
  else
    note "prepare: dispatch-fill logs no search index build and none runs on dispatch, so dispatch-fill stops"
  fi
  # shellcheck disable=SC2016
  PREPARE_SEARCH_BUILD=$(awk -v f="$PREPARE_SEARCH_BUILD_FAILED_RE" '$0 ~ f' "$log" | server_log_typed |
    jq -cRs --arg o "$outcome" --arg l "$line" '{outcome: $o, line: (if $l == "" then null else $l end), failures: (split("\n") | map(select(. != "")))}') ||
    die "prepare: writing the record of dispatch-fill's search index build failed"
}

prepare_m1_clone() {
  local started line end copy_end try_seconds
  started=$(utc_ms) end=$(($(now) + $(duration_seconds "${OPT[m1-life]:-$PREPARE_M1_LIFE_DEFAULT}")))
  copy_end=$(date -u -d "${OPT[delete-after]}" +%s) || die "prepare: reading --delete-after '${OPT[delete-after]}' failed"
  PREPARE_M1_DELETE_AFTER=$(hold_at $((end < copy_end ? end : copy_end)))
  note "prepare: the 1x clone's --m1-life ${OPT[m1-life]:-$PREPARE_M1_LIFE_DEFAULT} ends at $PREPARE_M1_DELETE_AFTER, no later than the copy's --delete-after"
  try_seconds=$(prepare_try_seconds "$PREPARE_M1_DELETE_AFTER") || die "prepare: reading the delete time '$PREPARE_M1_DELETE_AFTER' failed"
  SCRATCH_TRY_SECONDS=$try_seconds scratch_clone "$1" "${2#"$SCRATCH_PREPARED_PART"}-m1" "$PREPARE_M1_DELETE_AFTER"
  PREPARE_M1=$SCRATCH_SQL_NAME line=$RUN_DIR/instance-$SCRATCH_SQL_NAME.json
  scratch_log_flags "$PREPARE_M1"
  scratch_insights "$PREPARE_M1" off
  PREPARE_M1_ADDRESS=$(jq -er '.address | strings' "$line") && PREPARE_M1_SECRET=$(jq -er '.secret | strings' "$line") ||
    die "prepare: reading the 1x clone $PREPARE_M1's address and login Secret from $line failed"
  prepare_m1_settings "$line"
  scratch_step clone-m1 "$started"
}

# prepare_m1_settings FILE: the clone's server runs with the flags that the tool answers for it in FILE, before the
# clone's first index build.
prepare_m1_settings() {
  local log=$RUN_DIR/logs/prepare-m1-settings.log raw rc=0
  local SQL_POD_VALUES=("DSN_INSTANCE=$PREPARE_M1" "DSN_HOST=$PREPARE_M1_ADDRESS" "DSN_LOGIN_SECRET=$PREPARE_M1_SECRET")
  sql_pod_up "prepare: the 1x clone's settings"
  raw=$(sql_pod_psql 600 dispatch -c "$SCRATCH_RAW_SETTINGS_SQL" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [ -n "$raw" ] || die "prepare: reading the settings of the 1x clone $PREPARE_M1 ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  scratch_flags "$raw" "$1"
}

# prepare_m1_job NAME SECONDS WHAT WHILE SCRIPT: a runner job on the 1x clone, for at most SECONDS and until five
# minutes before the clone's delete time.
prepare_m1_job() {
  local name=$1 what=$3 while=$4 end left bound rc
  end=$(date -u -d "$PREPARE_M1_DELETE_AFTER" +%s)
  left=$((end - $(now) - PREPARE_M1_MARGIN_SECONDS))
  ((left > 0)) ||
    die "prepare: --m1-life leaves less than five minutes before the 1x clone $PREPARE_M1's delete time $PREPARE_M1_DELETE_AFTER while $while"
  bound=$((left < $2 ? left : $2))
  runner_start "$name" sh -c "$5" sh
  rc=$(runner_wait "$name" "$bound") || rc=no-exit-status
  [ "$rc" != 0 ] || return 0
  ! repair_asked "$name" "$rc" || return "$rc"
  if { [ "$rc" = timeout ] && ((bound == left)); } || (($(now) >= end - PREPARE_M1_MARGIN_SECONDS)); then
    die "prepare: --m1-life reached five minutes before the 1x clone $PREPARE_M1's delete time $PREPARE_M1_DELETE_AFTER while $while"
  fi
  die "prepare: the 1x clone $PREPARE_M1's $what ended with $rc; see $RUN_DIR/logs/$name.log"
}

# prepare_row_reach ROLE [VALUES...]: row-reach.sql, which is INFRA-7302's as it stands at 6bf78e5c (sha256
# d5f04b974c4a4335a43261ce27a33ad2d8b3ce8b3791e51010899c78120c23bc), over every keyword index of a database. An
# index that is not "right", or no answer, asks for a repair. In the same pod INFRA-7302's keyword-index-start.sql, version
# 2 (sha256 4c049c551b3f7147883acfe59780b3379f18a14e8ff14b184f089c5078161ae1), says whether the builds took the rows in the
# table's order, which only an index before its first join can show. That ends nothing.
prepare_row_reach() {
  local role=$1 log=$RUN_DIR/logs/sql-$1.log order=$RUN_DIR/logs/sql-$1-order.log said rc=0
  shift
  said=$(
    LOADTEST_DIE_FILE="" SQL_POD_ROLE=$role SQL_POD_VALUES=("$@")
    sql_pod_up "prepare: row-reach.sql"
    {
      kube cp "$here/row-reach.sql" "$RESTORE_POD:/work/row-reach.sql" -c restore >&2 &&
        sql_pod_psql 7200 dispatch -f /work/row-reach.sql 2>&1
    } || rc=$?
    # Its second part is row-reach.sql again, so that part is asked for an index that is not there.
    {
      kube cp "$here/keyword-index-start.sql" "$RESTORE_POD:/work/keyword-index-start.sql" -c restore &&
        sql_pod_psql 900 dispatch -v ON_ERROR_STOP=0 -v indexes=none -f /work/keyword-index-start.sql
    } >"$order" 2>&1 || true
    exit "$rc"
  ) 2>>"$log" || rc=$?
  SQL_POD_ROLE=$role restore_delete
  printf '%s\n' "$said" >>"$log"
  said=$(sed -n 's/^.*NOTICE: *//p' <<<"$said")
  REPAIR_WHY=$(grep -v '  right, [0-9]* ms$' <<<"$said" |
    sed -E 's/^([^ ]+) +[0-9]+ +[0-9]+ +[0-9]+ +(-?[0-9]+)  (.*), [0-9]+ ms$/\1 \3 \2/; s/  +/ /g' | paste -sd';' | sed 's/;/; /g')
  [ "$rc" = 0 ] && [ -n "$said" ] || REPAIR_WHY="no answer (exit $rc), see $log"
  [ -z "$REPAIR_WHY" ] || return "$COPY_REPAIR_STATUS"
  note "prepare: row-reach.sql ($role): each of the $(wc -l <<<"$said") keyword indexes returns every row of its table"
  said=$(sed -nE 's/^search_items: /&/p; s/^.*NOTICE: +([^ ]+)( +[0-9]+){6}  (.*), [0-9.]+% out of order, [0-9]+ ms$/\1 \3/p; s/^.*ERROR: +/ERROR: /p' "$order" | paste -sd';' | sed 's/;/; /g')
  note "prepare: keyword-index-start.sql ($role), the order of the rows in the new indexes: ${said:-no answer, see $order}"
}

PREPARE_M1_COPY_DIR=/work/copy-m1

# prepare_m1_multiply PRIVATE DSN: the scrubbed copy's second run on the clone, at multiple 1, and its search fill. Its
# list of the public projects lies in a directory of its own, since copy_run puts the main copy's anew at the same time.
prepare_m1_multiply() {
  local started end PUBLIC_PROJECTS_RUNNER=$PREPARE_M1_COPY_DIR/public-projects.json ACCEPT_PRIVATE_POD=$PREPARE_M1_COPY_DIR/accept-private-projects
  runner_exec mkdir -p "$PREPARE_M1_COPY_DIR" || die "prepare: mkdir $PREPARE_M1_COPY_DIR in the runner failed"
  public_projects_put
  scratch_deadlock "$PREPARE_M1" 10s "$2"
  started=$(utc_ms)
  note "prepare: going on with the scrubbed copy $COPY_ID at multiple 1 on the clone $PREPARE_M1 (loadgen copy, then loadgen copy-fills)"
  prepare_m1_job prepare-m1-multiply 86400 "second run at multiple 1 (loadgen copy)" "its second run still ran" \
    "$2"$'\n'"$(copy_multiply_script prepare-m1-multiply "-multiple 1" "$1" "$PREPARE_M1_COPY_DIR")"
  scratch_step multiply-1x "$started"
  scratch_deadlock "$PREPARE_M1" 1s "$2"
  started=$(utc_ms)
  end=$(($(date -u -d "$PREPARE_M1_DELETE_AFTER" +%s) - PREPARE_M1_MARGIN_SECONDS))
  repair_wait "$end" "rows updated in place, on the 1x clone" \
    prepare_m1_job prepare-m1-fills 86400 "search_items fill (loadgen copy-fills)" "its search_items were still filled" \
    "$2"$'\n'"$(copy_fills_script prepare-m1-fills "$PREPARE_M1_COPY_DIR")"
  runner_exec cat "$PREPARE_M1_COPY_DIR/copy-fills.json" >"$RUN_DIR/copy-fills-m1.json" ||
    die "prepare: the search_items fill on the 1x clone $PREPARE_M1 left no readable copy-fills.json"
  note "prepare: search_items on the 1x clone is filled: $(jq -c "$COPY_FILL_COUNTS" "$RUN_DIR/copy-fills-m1.json")"
  repair_wait "$end" "row-reach.sql, on the 1x clone" \
    prepare_row_reach row-reach-m1 "DSN_INSTANCE=$PREPARE_M1" "DSN_HOST=$PREPARE_M1_ADDRESS" "DSN_LOGIN_SECRET=$PREPARE_M1_SECRET"
  prepare_m1_job prepare-m1-word-scores 86400 "check of the keyword indexes' words (loadgen copy-fills -check-word-scores)" "the words of its keyword indexes were still checked" \
    "$2"$'\n'"$(copy_fills_script prepare-m1-word-scores "$PREPARE_M1_COPY_DIR" " -check-word-scores")"
  scratch_step search-items-1x "$started"
  prepare_m1_migrate
}

prepare_m1_build() {
  local started at image=""
  at="DSN_HOST=$PREPARE_M1_ADDRESS"$'\n'"DSN_INSTANCE=$PREPARE_M1"
  SCRATCH_STEPS='[]'
  copy_load_state
  if copy_image_migrated dispatch; then image=" -image-migrated"; fi
  runner_check "prepare: checking the copy target guard on the 1x clone $PREPARE_M1 in the runner (loadgen copy -check-target)" \
    "prepare: the copy target guard refused the 1x clone $PREPARE_M1" ", so no Dispatch was started on it; its message is above" \
    "$at"$'\n'"$(copy_script "" dispatch -check-target "")"
  [ -z "$PREPARE_SCRUBBED_ORDER" ] || prepare_m1_multiply "$1" "$at"
  started=$(utc_ms)
  prepare_natsfree_apply "${P}dispatch-m1" "$PREPARE_M1_ADDRESS" "$PREPARE_M1_SECRET" "$PREPARE_M1"
  scale_to "${P}dispatch-m1" 1 "$POD_WAIT_SECONDS" "$DEPLOYMENT_LABEL=${P}dispatch-m1" dispatch "$at"
  note "prepare: building the meaning graphs at multiple 1 on the clone $PREPARE_M1 (dispatch-m1, then loadgen seed-finish -only meaning_vectors)"
  # shellcheck disable=SC2016
  prepare_m1_job prepare-m1-seed-finish "$SEED_FINISH_JOB_SECONDS" "meaning graph build" "its meaning graphs were still building" \
    "$(printf '# prepare-m1-seed-finish\n%s\n%s\n/work/loadgen seed-finish -pg-file "$f" -only meaning_vectors%s -timeout %s\n' "$at" "$COPY_DSN_ENV_PREFIX" "$image" "$SEED_FINISH_TIMEOUT")"
  if [ -n "$PREPARE_SCRUBBED_ORDER" ]; then
    scratch_step graph-build-1x "$started"
    started=$(utc_ms)
    note "prepare: ranking the source on the clone $PREPARE_M1 through dispatch-m1 (loadgen copy -rank -rank-side clone)"
    prepare_m1_job prepare-m1-rank 7200 "ranking of the source (loadgen copy -rank)" "it still ranked the source" \
      "$at"$'\n'"$(copy_script prepare-m1-rank dispatch "-rank -rank-side clone" "-server http://${P}dispatch-m1.$NS.svc:8766 -out $PREPARE_M1_COPY_DIR")"
    prepare_natsfree_delete "${P}dispatch-m1"
    scratch_step ranking-1x "$started"
  else
    prepare_natsfree_delete "${P}dispatch-m1"
    scratch_step graph-build-1x "$started"
  fi
  runner_exec mkdir -p "$COPY_DIR" || die "prepare: mkdir $COPY_DIR in the runner failed"
  started=$(utc_ms)
  prepare_hnsw_count "dispatch on the clone $PREPARE_M1" 1 "$COPY_DIR/hnsw-m1.json" "" "$at"
  scratch_step hnsw-m1 "$started"
  note "prepare: counting the source rows that lack their derived row on the clone $PREPARE_M1 (loadgen copy-derived-rows -count-only)"
  prepare_m1_job prepare-m1-derived-rows 7200 "count of the derived rows (loadgen copy-derived-rows)" "its derived rows were still counted" \
    "$(prepare_derived_rows_script " -count-only" "$at")"
  if [ -n "${OPT[graph-reads]:-}" ]; then
    prepare_m1_graph_reads walks-m1 "$GRAPH_WALKS_SECONDS"
    prepare_m1_graph_reads depth "$GRAPH_DEPTH_SECONDS"
  fi
  started=$(utc_ms)
  scratch_sql_run delete "$PREPARE_M1"
  : >"$RUN_DIR/prepare-m1.deleted" || die "prepare: recording the 1x clone's delete failed"
  scratch_step delete-m1 "$started"
  printf '%s\n' "$SCRATCH_STEPS" >"$RUN_DIR/prepare-m1-steps.json" || die "prepare: writing the 1x reading's step times failed"
}

prepare_m1_exit() {
  local rc=$?
  ((rc == 0)) || kill -USR1 "$$" 2>/dev/null || true
}

prepare_m1_failed() {
  trap '' USR1
  die "prepare: the 1x reading on the clone $PREPARE_M1 failed: $(cat -- "$RUN_DIR/prepare-m1.failed" 2>/dev/null || echo 'its message is above'); prepare stops here"
}

prepare_m1_join() {
  local rc=0
  note "prepare: waiting for the 1x reading on the clone $PREPARE_M1 before the count at the multiple"
  wait "$PREPARE_M1_PID" || rc=$?
  trap '' USR1
  PREPARE_M1_PID=""
  ((rc == 0)) || die "prepare: the 1x reading on the clone $PREPARE_M1 failed (exit $rc): $(cat -- "$RUN_DIR/prepare-m1.failed" 2>/dev/null || echo 'its message is above')"
  # shellcheck disable=SC2016
  SCRATCH_STEPS=$(jq -c --slurpfile m "$RUN_DIR/prepare-m1-steps.json" '. + $m[0]' <<<"$SCRATCH_STEPS") ||
    die "prepare: reading the 1x reading's step times failed"
  PREPARE_M1=""
}

# prepare_source_ranking: the clone's ranking of the source, in the main copy's copy.json, where the copy's own is
# checked against it. No server may rank the main copy's source, since none may start on it before its multiply.
prepare_source_ranking() {
  local ranked=$RUN_DIR/copy-m1.json merged=$RUN_DIR/copy-ranked.json
  prepare_m1_join
  # shellcheck disable=SC2016 # $m is jq's variable
  { kube_read exec "$RUNNER_POD" -c runner -- cat "$PREPARE_M1_COPY_DIR/copy.json" >"$ranked" &&
    kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq --slurpfile m "$ranked" '.largest = $m[0].largest' >"$merged"; } ||
    die "prepare: taking the source's ranking from the clone's $PREPARE_M1_COPY_DIR/copy.json into $COPY_DIR/copy.json failed"
  runner_put "$merged" "$COPY_DIR/copy.json"
}

PREPARE_GRAPHS_SQL="select ic.relname from pg_inherits inh join pg_class pc on pc.oid = inh.inhrelid join pg_index ix on ix.indrelid = pc.oid join pg_class ic on ic.oid = ix.indexrelid join pg_am am on am.oid = ic.relam where inh.inhparent = 'public.meaning_vectors'::regclass and am.amname = 'hnsw' order by 1"

prepare_search_items() {
  local script
  copy_load_state
  note "prepare: counting search_items and the live items of dispatch by kind, before the multiply (loadgen copy-fills -before-multiply)"
  script=$(printf 'DSN_DBNAME=dispatch\n%s\n/work/loadgen copy-fills -before-multiply %s\n' "$COPY_DSN_ENV_PREFIX" "$COPY_TARGET")
  PREPARE_SEARCH_ITEMS=$(runner_exec -t 1800 sh -c "$script" sh) ||
    die "prepare: search_items on dispatch could not be counted, or holds a kind that the copy does not fill (above; its counts: ${PREPARE_SEARCH_ITEMS:-none}), so nothing was multiplied"
}

prepare_drop_meaning_graphs() {
  local started log=$RUN_DIR/logs/prepare-drop-meaning-graphs.log names idx rc=0
  copy_guard "prepare: the drop of the meaning graphs" ", so nothing was dropped; its message is above"
  sql_pod_up "prepare: the drop of the meaning graphs"
  started=$(utc_ms)
  names=$(sql_pod_psql 600 dispatch -c "$PREPARE_GRAPHS_SQL" 2>>"$log") || rc=$?
  ((rc == 0)) || {
    restore_delete
    die "prepare: listing the meaning graphs on dispatch ended with $rc; $log says why"
  }
  for idx in $names; do
    [[ $idx =~ ^[a-z0-9_]+$ ]] || {
      restore_delete
      die "prepare: '$idx' is no meaning graph's index name; nothing after it was dropped"
    }
    note "prepare: dropping the meaning graph $idx before the multiply"
    sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -c "drop index public.\"$idx\"" >>"$log" 2>&1 || rc=$?
    ((rc == 0)) || {
      restore_delete
      die "prepare: dropping the meaning graph $idx ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
    }
  done
  restore_delete
  [ -n "$names" ] || note "prepare: dispatch holds no meaning graph to drop after the graph build"
  # shellcheck disable=SC2016
  PREPARE_GRAPH_DROP=$(jq -cRs --arg q "$PREPARE_GRAPHS_SQL" '[splits("[ \t\n]+") | select(. != "")] |
    {listed_by: $q, indexes: ., sql: [.[] | "drop index public.\"" + . + "\""]}' <<<"$names") ||
    die "prepare: recording the drop of the meaning graphs failed"
  scratch_step drop-meaning-graphs "$started"
}

scratch_step() {
  # shellcheck disable=SC2016
  SCRATCH_STEPS=$(jq -c --arg n "$1" --arg a "$2" --arg b "${3:-$(utc_ms)}" '. + [{step: $n, started_at: $a, ended_at: $b}]' <<<"$SCRATCH_STEPS") ||
    die "$CMD: recording the times of the step $1 failed"
}

# shellcheck disable=SC2016
read -r -d '' PREPARE_BEFORE_SCRIPT <<'SCRIPT' || true
f=$1 app=$2 table="" blocks="" err=""
PGAPPNAME=$app pq -d dispatch -f "$f" >"$f.out" 2>&1 &
pid=$!
while kill -0 "$pid" 2>/dev/null; do
  table=$(pq -d dispatch -c "select l.relation::regclass from pg_locks l join pg_stat_activity a on a.pid = l.pid join pg_class c on c.oid = l.relation where a.application_name = '$app' and l.granted and c.relkind in ('r', 'p') and c.relnamespace not in ('pg_catalog'::regnamespace, 'information_schema'::regnamespace) order by l.relation limit 1" 2>/dev/null) || table=""
  if [ -n "$table" ]; then
    if err=$(pq -d dispatch -c "begin; set local lock_timeout = '1s'; lock table $table in row exclusive mode; rollback" 2>&1 >/dev/null); then
      blocks=false
    else
      case $err in *"lock timeout"*) blocks=true ;; *) blocks=unknown ;; esac
    fi
    break
  fi
  sleep 1
done
rc=0
wait "$pid" || rc=$?
cat "$f.out"
printf 'before-multiply-probe|%s|%s|%s\n' "$table" "$blocks" "$(printf %s "$err" | tr '\n' ' ')"
exit "$rc"
SCRIPT

prepare_before_multiply() {
  local file=$1 step=before-multiply-$2 what="prepare --before-multiply-sql" log out started ended probe="" table="" blocks="" err="" rc=0
  log=$RUN_DIR/logs/sql-$step.log
  copy_guard "$what" ", so the SQL did not run; its message is above"
  sql_pod_up "$what"
  if ! copy_is_ours "the SQL pod $RESTORE_POD" || ! kube cp "$file" "$RESTORE_POD:/work/$step.sql" -c restore >/dev/null; then
    restore_delete
    die "$what: copying $file into the SQL pod $RESTORE_POD failed"
  fi
  note "$what: psql -f $step.sql on database dispatch in the SQL pod $RESTORE_POD, beside a second session's write on a table it locks; log $log"
  started=$(utc_ms)
  copy_exec "$RESTORE_POD" restore "the SQL pod $RESTORE_POD" -t "$SQL_POD_PSQL_SECONDS" sh -c "$RESTORE_PSQL"$'\n'"$PREPARE_BEFORE_SCRIPT" sh \
    "/work/$step.sql" "loadtest-$step" </dev/null >"$log" 2>&1 || rc=$?
  ended=$(utc_ms)
  restore_delete
  probe=$(grep '^before-multiply-probe|' "$log" | tail -n1) || probe=""
  IFS='|' read -r _ table blocks err <<<"$probe"
  out=$(grep -v '^before-multiply-probe|' "$log") || out=""
  [ -z "$out" ] || note "$what: psql said: $(tr '\n' ' ' <<<"$out")"
  ((rc == 0)) || die "$what: psql -f $step.sql on database dispatch ended with $rc; $log says why: $(tail -n 3 <<<"$out" | tr '\n' ' ')"
  scratch_step "$step" "$started" "$ended"
  # shellcheck disable=SC2016
  PREPARE_BEFORE_WRITES=$(jq -c --arg s "$step" --arg f "${file##*/}" --arg t "$table" --arg b "$blocks" --arg e "$err" --arg h "$(sha256sum <"$file" | cut -d' ' -f1)" '. + [{step: $s, file: $f, sha256: $h,
    table: (if $t == "" then null else $t end), blocks_writes: (if $b == "true" then true elif $b == "unknown" then null else false end),
    lock_error: (if $b == "unknown" then $e else null end)}]' <<<"$PREPARE_BEFORE_WRITES") ||
    die "$what: recording whether $step blocks writes failed"
  case $blocks in
    true) note "$what: $step blocks writes: a write's lock on $table waited past lock_timeout 1 s" ;;
    false) note "$what: $step does not block writes: a write's lock on $table was taken at once" ;;
    unknown) note "$what: a write's lock on $table during $step failed otherwise, so whether it blocks writes is not known: $err" ;;
    *) note "$what: $step held no lock on a table while the second session looked, so it blocked no write" ;;
  esac
}

prepare_scope_fill() {
  local file=$1 what="prepare --scope-questions-sql" log=$RUN_DIR/logs/sql-scope-questions.log started ended out results rc=0
  copy_guard "$what" ", so the SQL did not run; its message is above"
  sql_pod_up "$what"
  if ! copy_is_ours "the SQL pod $RESTORE_POD" || ! kube cp "$file" "$RESTORE_POD:/work/scope-questions.sql" -c restore >/dev/null; then
    restore_delete
    die "$what: copying $file into the SQL pod $RESTORE_POD failed"
  fi
  note "$what: psql -f scope-questions.sql on database dispatch in the SQL pod $RESTORE_POD; log $log"
  started=$(utc_ms)
  out=$(sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -v VERBOSITY=sqlstate -q -f /work/scope-questions.sql 2>"$log") || rc=$?
  ended=$(utc_ms)
  restore_delete
  ((rc == 0)) || die "$what: psql -f scope-questions.sql on database dispatch ended with $rc, so the copy is not ready: $(tail -n 1 -- "$log"); log $log"
  copy_step scope-questions "$started"
  results=$(jq -cRn '[inputs | capture("^(?<k>(written|left out): [a-z\\x27 ]+)[|](?<n>[0-9]+)$") | {(.k): (.n | tonumber)}] | add // {}' <<<"$out") ||
    die "$what: reading the fill's counts failed"
  # shellcheck disable=SC2016 # $s and the others are jq's variables
  PREPARE_SCOPE_QUESTIONS=$(jq -cn --arg s "$(sha256sum <"$file" | cut -d' ' -f1)" --arg a "$started" --arg b "$ended" --argjson r "$results" \
    '{sha256: $s, started_at: $a, ended_at: $b, results: $r}') || die "$what: recording the fill failed"
  note "$what: from $started to $ended; its counts of documents: $results"
}

prepare_scope_count() {
  local what="prepare --scope-questions-sql" log=$RUN_DIR/logs/sql-scope-questions.log counts rows documents with_row rc=0
  sql_pod_up "$what"
  counts=$(sql_pod_psql 3600 dispatch -c "$PREPARE_SCOPE_COUNTS_SQL" 2>>"$log") || rc=$?
  restore_delete
  [[ $rc == 0 && $counts =~ ^([0-9]+)\ ([0-9]+)\ ([0-9]+)$ ]] ||
    die "$what: counting the rows of document_scope_questions ended with $rc ('$counts'), so the copy is not ready; $log says why"
  rows=${BASH_REMATCH[1]} documents=${BASH_REMATCH[2]} with_row=${BASH_REMATCH[3]}
  # shellcheck disable=SC2016 # $r and the others are jq's variables
  PREPARE_SCOPE_QUESTIONS=$(jq -c --argjson r "$rows" --argjson d "$documents" --argjson w "$with_row" '. + {rows: $r, documents: $d, with_row: $w}' <<<"$PREPARE_SCOPE_QUESTIONS") ||
    die "$what: recording the counts failed"
  note "$what: document_scope_questions holds $rows rows, and $with_row of $documents documents have one$( ((with_row == documents)) || echo ", so the fill is NOT COMPLETE: each run's server settles the others")"
}

prepare_unwritten_wait() {
  local what="prepare: the finished copy"
  sql_pod_up "$what"
  copy_ready_optional stored-words search_items_bm25_terms "$PREPARE_STORED_WORDS_SQL" 1 "$what" "$PREPARE_STORED_WORDS_SECONDS"
  copy_ready_optional unwritten-rows search_items_unwritten "$PREPARE_UNWRITTEN_SQL" "$PREPARE_UNWRITTEN_SECONDS" "$what"
  restore_delete
}

# A running pod keeps the environment that it was started with, and its Deployment can hold another by now.
dispatch_pod_joins() {
  kube_read get pods -l "$RUN_LABEL=$RUN,$ROLE_LABEL=dispatch" -o json | jq -er --arg p "$1" '.items[] | select(.metadata.name == $p)
    | .spec.containers[] | select(.name == "envoy-dispatch") | ([.env[]? | select(.name == "DISPATCH_SEARCH_INDEX_JOINS")] | last) as $set
    | if $set.valueFrom then error("the pod names another object that holds it") elif ($set.value // "") == "" then "writes" else $set.value end'
}

prepare_keyword_option_wait() {
  local what="prepare: the finished copy" log=$RUN_DIR/logs/keyword-option.log expected=false sql pods pod started runs joins servers=0 with_job=0 in_steps=0 indexes began waited=null reading=ready
  [ -z "${OPT[expect-keyword-option]:-}" ] || expected=true
  sql=$(<"$here/readiness-keyword-option.sql")
  pods=$(call_again dispatch_pods_started) || pods=""
  [ -n "$pods" ] || prepare_keyword_option_unknown "$expected" "$what: its Dispatch pods could not be listed"
  while IFS='|' read -r pod _ started; do
    [ -n "$pod" ] || continue
    servers=$((servers + 1))
    runs=$(call_again kube_read exec "$pod" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" -since-time="$started" -timestamps 2>>"$log" </dev/null |
      awk -v job="$KEYWORD_OPTION_JOB" 'index($0, " msg=\"dispatch: jobs\" ") { runs = index($0, job) ? "true" : "false" } END { print runs }') || runs=""
    [ -n "$runs" ] || prepare_keyword_option_unknown "$expected" "$what: the log of $pod holds no line 'dispatch: jobs' ($log holds what kubectl said)"
    [ "$runs" = true ] || continue
    with_job=$((with_job + 1))
    # The job sets the option only in a server that joins in steps, and with the default, writes, it never will.
    joins=$(call_again dispatch_pod_joins "$pod" 2>>"$log") ||
      prepare_keyword_option_unknown "$expected" "$what: DISPATCH_SEARCH_INDEX_JOINS of $pod could not be read ($log holds what kubectl said)"
    [[ $joins != steps && $joins != steps_apart ]] || in_steps=$((in_steps + 1))
  done <<<"$pods"
  sql_pod_up "$what"
  indexes=$(sql_pod_psql 60 dispatch -c "$KEYWORD_OPTION_COUNT_SQL" 2>>"$log") && [[ $indexes =~ ^[0-9]+$ ]] || {
    restore_delete
    die "$what: counting the keyword indexes of search_items failed; $log says why"
  }
  if "$expected" && ((indexes == 0)); then
    restore_delete
    die "$what: search_items has no keyword index, so none carries the option that --expect-keyword-option expects, and nothing was frozen"
  fi
  note "$what: $with_job of its $servers Dispatch servers name the job $KEYWORD_OPTION_JOB in their line 'dispatch: jobs', and $in_steps of these join in steps (DISPATCH_SEARCH_INDEX_JOINS)$(! "$expected" || echo ", and --expect-keyword-option holds whatever they name")"
  if "$expected" || ((in_steps > 0)); then
    note "$what: prepare waits at most $KEYWORD_OPTION_SECONDS s until compaction is manual on each of the $indexes keyword indexes of search_items"
    began=$(now)
    copy_ready_wait keyword-option "$sql" "$KEYWORD_OPTION_SECONDS" "$what"
    waited=$(($(now) - began))
  else
    reading=$(sql_pod_psql 60 dispatch -c "$sql" 2>>"$log") || {
      restore_delete
      die "$what: reading the option compaction of the keyword indexes failed; $log says why"
    }
    note "$what: prepare waits for no option of a keyword index"
  fi
  restore_delete
  PREPARE_KEYWORD_OPTION=$(jq -cn --argjson e "$expected" --arg j "$KEYWORD_OPTION_JOB" --argjson s "$servers" --argjson w "$with_job" --argjson p "$in_steps" --argjson i "$indexes" --argjson t "$waited" --arg r "$reading" \
    '{expected: $e, job: $j, servers: $s, servers_with_job: $w, servers_in_steps: $p, indexes: $i, waited_s: $t, lacking: (if $r == "ready" then null else ($r | ltrimstr("pending:")) end)}') ||
    die "$what: recording the option of the keyword indexes failed"
}

prepare_keyword_option_unknown() {
  "$1" || die "$2, so whether one sets compaction on the keyword indexes is unknown and nothing was frozen"
  note "$2; --expect-keyword-option holds all the same"
}

SCRATCH_ONE_PROCESS_SQL="alter database dispatch set max_parallel_maintenance_workers = 0"
SCRATCH_ONE_PROCESS_READ_SQL="select count(*) from pg_db_role_setting s join pg_database d on d.oid = s.setdatabase where d.datname = 'dispatch' and s.setrole = 0 and 'max_parallel_maintenance_workers=0' = any (s.setconfig)"
SCRATCH_SETTINGS_SQL="select name || '=' || current_setting(name) from pg_settings"
SCRATCH_RAW_SETTINGS_SQL="select json_object_agg(name, json_build_array(setting, current_setting(name))) from pg_settings"
SCRATCH_EXTENSIONS_SQL="select extname || '=' || extversion from pg_extension order by 1"

# Cloud SQL keeps an instance's log outside the instance, where it outlives the copy. So an instance that
# holds a copy's rows logs no statement, no parameter and no value of a row, and nobody signs in to it with
# a Google account. prepare makes its instance with these flags, and a clone has its source's.
SCRATCH_LOG_FLAGS=(cloudsql.iam_authentication=off log_duration=off log_error_verbosity=terse log_min_duration_statement=-1
  log_min_error_statement=panic log_min_messages=log log_parameter_max_length=0 log_parameter_max_length_on_error=0 log_statement=none)
SCRATCH_LOG_WHY="no statement, parameter or row of the copy may be in Cloud SQL's log"
# Cloud SQL has no flag for these two, and each can log a statement.
SCRATCH_LOG_SAMPLES=(log_min_duration_sample=-1 log_transaction_sample_rate=0)
mapfile -t SCRATCH_LOG_CREATE < <(printf -- '--flag\n%s\n' "${SCRATCH_LOG_FLAGS[@]}")

# scratch_workers_named: the max_worker_processes that a run or a move names with --flag for its own clone, or a
# failover for its instance. No other command may name one, since each clone of a copy would have the copy's.
scratch_workers_named() {
  local arg
  [ "$CMD" = shape ] || [ "$CMD" = derive ] || [ "$CMD" = failover ] || return 0
  for arg in ${SHAPE_ARGS[@]+"${SHAPE_ARGS[@]}"}; do
    [[ $arg != max_worker_processes=* ]] || printf '%s\n' "${arg#*=}"
  done
}

# scratch_log_flags NAME: the tool's answer for an instance, before anything connects to it.
scratch_log_flags() {
  local name=$1 file=$SCRATCH_SQL_DIR/instance-$1.json open
  # shellcheck disable=SC2016
  open=$(jq -r '(.databaseFlags // {}) as $held
    | [$ARGS.positional[] | capture("^(?<name>[^=]*)=(?<want>.*)$") | select($held[.name] != .want) | "\(.name) \($held[.name] // "not set"), not \(.want)"]
      + [$held | to_entries[] | select((.key == "cloudsql.enable_auto_explain" or .key == "cloudsql.enable_pgaudit") and .value == "on") | "\(.key) on, not off"]
    | join("; ")' --args "${SCRATCH_LOG_FLAGS[@]}" <"$file") || die "$CMD: reading $name's log flags from the tool's answer $file failed"
  [ -z "$open" ] || die "$CMD: nothing connects to $name, since $SCRATCH_LOG_WHY: $open"
  # shellcheck disable=SC2016
  open=$(jq -r --arg workers "$(scratch_workers_named)" '[.databaseFlags | to_entries[] | select(.key == "deadlock_timeout" or .key == "max_worker_processes" and .value != $workers) | "\(.key) is \(.value)"] | join(" and ")' "$file") ||
    die "$CMD: reading the flags of $name's multiply from the tool's answer $file failed"
  [ -z "$open" ] || die "$CMD: nothing connects to $name: its flag $open, which a prepared copy has only while it is built"
}

# scratch_deadlock NAME 10s|1s [AT]: a multiply's sessions wait for each other's locks, and each wait past
# deadlock_timeout has the server search for a deadlock, so it is 10 s while a copy multiplies. A clone has its
# source's flags, so the copy goes on only once the server is back at Cloud SQL's default, 1 s. AT holds the DSN lines of
# an instance that is not the run's own. The copy itself also gets 32 worker processes before its multiply, which
# prepare_workers_back takes back.
scratch_deadlock() {
  local change=(--no-flag deadlock_timeout) also=""
  [ "$2" = 1s ] || change=(--flag deadlock_timeout=10000)
  if [ "$1 $2" = "$COPY_DEADLOCK_INSTANCE 10s" ]; then
    change+=(--flag max_worker_processes=32) also=" -max-worker-processes 32"
  fi
  scratch_set "$1" "${change[@]}"
  runner_check "$CMD: checking that $1 runs with deadlock_timeout $2 (loadgen copy -check-target -deadlock-timeout $2$also)" \
    "$CMD: the target guard of $1 with deadlock_timeout $2 refused it" "; its message is above" \
    "${3:+$3$'\n'}$(copy_script "" dispatch -check-target "-deadlock-timeout $2$also")"
}

# scratch_workers_check NAME: NAME's server runs with as many worker processes as production's, or as the run names.
scratch_workers_check() {
  local want
  want=$(scratch_workers_named)
  want=${want:-8}
  runner_check "$CMD: checking that $1 runs with max_worker_processes $want (loadgen copy -check-target -max-worker-processes $want)" \
    "$CMD: the target guard of $1 with max_worker_processes $want refused it" "; its message is above" \
    "$(copy_script "" dispatch -check-target "-max-worker-processes $want")"
}

# prepare_workers_back NAME: after the last index build and before a clone, which has its source's flags. The
# change restarts the server.
prepare_workers_back() {
  local started
  started=$(utc_ms)
  scratch_set "$1" --no-flag max_worker_processes
  scratch_workers_check "$1"
  scratch_step workers-back "$started"
}

# scratch_insights NAME on|off: Query Insights in the tool's answer for an instance, before anything
# connects to it. It keeps plans and client addresses outside the instance, and a plan holds a statement's
# constants. So it is on only where a run is measured, whose load neighbour-cpu reads from it, and keeps neither.
scratch_insights() {
  local name=$1 want=$2 file=$SCRATCH_SQL_DIR/instance-$1.json got
  got=$(jq -r '(.insights // {}) | [.queryInsightsEnabled, .queryPlansPerMinute, .recordClientAddress] | map(if . == null then "not given" else tostring end)
    | "enabled \(.[0]), plans \(.[1]), addresses \(.[2])"' "$file") || die "$CMD: reading $name's Query Insights from the tool's answer $file failed"
  case $want:$got in
    "off:enabled false,"* | "on:enabled true, plans 0, addresses false") ;;
    *) die "$CMD: nothing connects to $name: its Query Insights has to be $want$([ "$want" = off ] || echo ' with 0 plans a minute and no client address'), and the tool answers $got" ;;
  esac
}

# The settings that a session runs with, a role's or a database's own among them, where one differs.
SCRATCH_LOG_SQL="select string_agg(split_part(w, '=', 1) || ' ' || coalesce(s.setting, 'not in force') || ', not ' || split_part(w, '=', 2), '; ' order by w)
  from string_to_table('${SCRATCH_LOG_FLAGS[*]} ${SCRATCH_LOG_SAMPLES[*]}', ' ') w left join pg_settings s on s.name = split_part(w, '=', 1)
  where s.setting is distinct from split_part(w, '=', 2)"

scratch_track_io() {
  local name=$1 file=$CLUSTER_ROOT/instances/instance-$1.json first after set=false
  first=$(jq -r '.databaseFlags.track_io_timing // "unset"' "$file") || die "$CMD: reading $name's flags from the tool's answer $file failed"
  after=$first
  if [ "$first" != on ]; then
    note "$CMD: the tool answers $name's track_io_timing flag $first, so the tool sets it on"
    scratch_sql_run set "$name" --flag track_io_timing=on
    set=true
    after=$(jq -r '.databaseFlags.track_io_timing // "unset"' "$file") || die "$CMD: reading $name's flags from the tool's answer $file failed"
  fi
  [ "$after" = on ] ||
    die "$CMD: the tool answers $name's track_io_timing flag $after$([ "$set" = false ] || echo " after its set of --flag track_io_timing=on"), not on: the statements' and pg_stat_io's read times the judge reads are zero without it"
  # shellcheck disable=SC2016
  SCRATCH_TRACK_IO=$(jq -cn --arg r "$first" --argjson s "$set" --arg a "$after" '{read: $r, set: $s, after: $a}') ||
    die "$CMD: recording $name's track_io_timing flag failed"
}

# A value may be in the parameter's own unit, as pg_settings.setting and the Admin API give it, or as SHOW writes it: 16384 or 16GB.
SCRATCH_FLAG_FORM_JQ='def form: {"true": "on", "yes": "on", "on": "on", "false": "off", "no": "off", "off": "off"}[ascii_downcase] // (. as $v | try tonumber catch $v);'

# scratch_flags RAW [FILE]: RAW, the settings of a database, holds the instance's flags as the tool answers them in FILE.
# An extension's flag that the database does not know is no setting of it; Cloud SQL's own are in no pg_settings.
scratch_flags() {
  local raw=$1 file=${2:-$RUN_DIR/instance.json} name apart
  name=$(jq -er .name "$file") || die "$CMD: the tool's answer $file names no instance"
  # shellcheck disable=SC2016
  SCRATCH_FLAGS=$(jq -c --slurpfile i "$file" '. as $held
    | ($i[0].databaseFlags // {}) | to_entries | map({name: .key, flag: (.value | tostring), setting: $held[.key][0]})' <<<"$raw") ||
    die "$CMD: reading $name's flags from the tool's answer $file beside the database's settings failed"
  apart=$(jq -r "$SCRATCH_FLAG_FORM_JQ"'
    [.[] | select(if .setting == null then (.name | contains(".") and (startswith("cloudsql.") | not)) else (.setting | form) != (.flag | form) end)
      | "\(.name) (the flag \(.flag), the database \(.setting // "none"))"] | join(", ")' <<<"$SCRATCH_FLAGS") ||
    die "$CMD: comparing $name's flags with the database's settings failed"
  [ -z "$apart" ] || die "$CMD: the database of $name does not run with the flags that the tool answers for it: $apart"
  scratch_production_flags "$raw" "$file" "$name"
}

scratch_production_flags() {
  local raw=$1 file=$2 name=$3 apart
  if [ -z "$PRODUCTION_FLAGS_FILE" ]; then
    # shellcheck disable=SC2016
    SCRATCH_PRODUCTION_FLAGS=$(jq -cn --arg why "$PRODUCTION_FLAGS_WHY" '{reading: null, not_compared: $why, differences: []}') || die "$CMD: recording why no flag of production is compared failed"
    note "$CMD: $name is not held to production's flags: $PRODUCTION_FLAGS_WHY"
    return 0
  fi
  # shellcheck disable=SC2016
  SCRATCH_PRODUCTION_FLAGS=$(jq -c --slurpfile i "$file" --slurpfile production "$PRODUCTION_FLAGS_FILE" --argjson why "$FLAG_DIFFERS" --arg closed "$SCRATCH_LOG_WHY" "$SCRATCH_FLAG_FORM_JQ"'
    . as $held | $production[0].flags as $want | ($ARGS.positional | map({key: ., value: $closed}) | from_entries) as $log
    | {reading: $production[0], not_compared: null, differences: [$want + ($i[0].databaseFlags // {}) | keys[] | . as $n
        | select(($want | has($n) | not) or ($held[$n] // [] | any(.[]; form == ($want[$n] | form)) | not))
        | {name: $n, production: $want[$n], instance: $held[$n][0], reason: ($why[$n] // $log[$n])}]}' --args "${SCRATCH_LOG_FLAGS[@]%%=*}" <<<"$raw") ||
    die "$CMD: comparing the settings of $name's database with production's flags ($PRODUCTION_FLAGS_FILE) failed"
  # shellcheck disable=SC2016
  apart=$(jq -r --argjson why "$FLAG_DIFFERS" '[.differences[].name] as $differ
    | [.differences[] | select(.reason == null) | "\(.name) (production \(.production // "none"), the instance \(.instance // "not in force"))"]
      + [$why | keys[] | select(. as $n | $differ | index($n) | not) | "--flag-differs admits \(.), which does not differ"] | join("; ")' <<<"$SCRATCH_PRODUCTION_FLAGS") ||
    die "$CMD: reading the differences of $name's flags from production's failed"
  [ -z "$apart" ] || die "$CMD: $name does not run with production's flags, so no load runs on it: $apart"
  note "$CMD: $name runs with production's flags as read at $(jq -r '.reading.read_at + if .differences == [] then "" else ", but for " + ([.differences[] | "\(.name) (production \(.production // "none"), the instance \(.instance // "not in force")): \(.reason)"] | join("; ")) end' <<<"$SCRATCH_PRODUCTION_FLAGS")"
}

scratch_settings() {
  local log=$RUN_DIR/logs/$CMD-settings.log lines raw exts open track rc=0
  sql_pod_up "$CMD: the database's settings"
  lines=$(sql_pod_psql 600 dispatch -c "$SCRATCH_SETTINGS_SQL" 2>>"$log") && raw=$(sql_pod_psql 600 dispatch -c "$SCRATCH_RAW_SETTINGS_SQL" 2>>"$log") &&
    exts=$(sql_pod_psql 600 dispatch -c "$SCRATCH_EXTENSIONS_SQL" 2>>"$log") && open=$(sql_pod_psql 600 dispatch -c "$SCRATCH_LOG_SQL" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [ -n "$lines" ] || die "$CMD: reading database dispatch's settings (SHOW ALL) and extensions ended with $rc; $log says why"
  lines=$(LC_ALL=C sort <<<"$lines")
  track=$(sed -n 's/^track_io_timing=//p' <<<"$lines")
  [ "$track" = on ] ||
    die "$CMD: database dispatch runs with track_io_timing ${track:-unset}, not on, though the tool answers the instance's flag on: the statements' and pg_stat_io's read times the judge reads are zero without it"
  [ -z "$open" ] || die "$CMD: database dispatch does not run with the log settings it must have, since $SCRATCH_LOG_WHY: $open"
  scratch_flags "$raw"
  # shellcheck disable=SC2016
  SCRATCH_SETTINGS=$(jq -cn --argjson f "$SCRATCH_FLAGS" --argjson pf "$SCRATCH_PRODUCTION_FLAGS" --arg s "$(printf '%s\n' "$lines" | sha256sum | cut -d' ' -f1)" --argjson n "$(wc -l <<<"$lines")" --arg t "$track" --arg e "$exts" \
    '{show_all_sha256: $s, show_all_settings: $n, track_io_timing: $t, flags: $f, production_flags: $pf,
      extensions: [$e | split("\n")[] | select(. != "") | {name: sub("=.*$"; ""), version: sub("^[^=]*="; "")}]}') ||
    die "$CMD: recording database dispatch's settings failed"
  note "$CMD: database dispatch's SHOW ALL has sha256 $(jq -r .show_all_sha256 <<<"$SCRATCH_SETTINGS"), track_io_timing on, the instance's flags $(jq -r 'map("\(.name)=\(.setting // "not read")") | join(" ")' <<<"$SCRATCH_FLAGS"), and the extensions $(jq -r '[.extensions[] | "\(.name) \(.version)"] | join(", ")' <<<"$SCRATCH_SETTINGS")"
}

prepare_seed_finish_steps() {
  local log=$RUN_DIR/logs/copy-seed-finish.log kv step at
  local waits=("graph-build-sized|waiting for Dispatch's meaning_vectors:" "search-items-rebuild|waiting for Dispatch's search_items_fill:" \
    "word-counts|waiting for Dispatch's term statistics refresh" "search-upkeep|waiting for a server with the job search upkeep")
  if copy_image_migrated dispatch; then
    waits=("graph-build-sized|waiting for Dispatch's meaning_vectors:" "word-counts|waiting for Dispatch's term statistics refresh"
      "search-upkeep|waiting for a server with the job search upkeep")
  fi
  for kv in "${waits[@]}"; do
    step=${kv%%|*}
    at=$(awk -v l="${kv#*|}" 'found && $1 ~ /^[0-9][0-9][0-9][0-9]\/[0-9][0-9]\/[0-9][0-9]$/ {
      print substr($1, 1, 4) "-" substr($1, 6, 2) "-" substr($1, 9, 2) "T" substr($2, 1, 12) "Z"; exit }
      index($0, l) { found = 1 }' "$log" 2>/dev/null) || at=""
    if [ -n "$at" ]; then
      scratch_step "$step" "$COPY_DISPATCH_STARTED" "$at"
    else
      note "prepare: $log holds no settled read of the copy's $step, so prepare.json has no step of it"
    fi
  done
}

prepare_first_count() {
  local log=$RUN_DIR/logs/copy-seed-finish.log
  PREPARE_FIRST_COUNT=$(sed -n 's/^.*search_upkeep count: //p' "$log" 2>/dev/null | tail -n 1 | jq -ce 'select(type == "object")' 2>/dev/null) || {
    PREPARE_FIRST_COUNT=null
    note "prepare: $log holds no record of the search upkeep's first count, so prepare.json has none"
  }
}

go_duration_seconds() {
  LC_ALL=C awk -v d="$1" 'BEGIN {
    if (d == "") exit 1
    while (d != "") {
      if (!match(d, /^[0-9]+(\.[0-9]+)?/)) exit 1
      n = substr(d, 1, RLENGTH) + 0
      d = substr(d, RLENGTH + 1)
      if (sub(/^h/, "", d)) s += n * 3600
      else if (sub(/^ms/, "", d)) s += n / 1000
      else if (sub(/^(us|µs|μs)/, "", d)) s += n / 1000000
      else if (sub(/^ns/, "", d)) s += n / 1000000000
      else if (sub(/^m/, "", d)) s += n * 60
      else if (sub(/^s/, "", d)) s += n
      else exit 1
    }
    printf "%.3f\n", s
  }'
}

PREPARE_GRAPH_BUILT_LINE='msg="dispatch: built a meaning vector index"'
PREPARE_GRAPH_BUILT_LINE_PER_KIND='msg="dispatch: built a meaning graph"'

prepare_largest_graph() {
  local counts index="" bytes="" pods pod log took="" unread="" s
  PREPARE_LARGEST_GRAPH=null PREPARE_LARGEST_GRAPH_NOTE=""
  counts=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/hnsw-m10.json") ||
    PREPARE_LARGEST_GRAPH_NOTE="reading $COPY_DIR/hnsw-m10.json in the runner failed"
  read -r index bytes < <(jq -r '[.indexes[]? | select(.meaning)] | max_by(.bytes) // empty | "\(.name | sub("^.*[.]"; "")) \(.bytes)"' <<<"$counts") || :
  if [ -z "$index" ]; then
    PREPARE_LARGEST_GRAPH_NOTE=${PREPARE_LARGEST_GRAPH_NOTE:-hnsw-m10.json counts no meaning graph at the multiple}
  elif ! pods=$(replay_dispatch_pods); then
    PREPARE_LARGEST_GRAPH_NOTE="listing the copy's Dispatch pods to read their meaning graphs' build lines failed"
  else
    for pod in $pods; do
      log=$RUN_DIR/logs/graph-builds-$pod.log
      kube_read exec "$pod" -c envoy-dispatch -- "${SERVER_LOG_READ[@]}" >"$log.all" 2>&1 || {
        unread+="; the log of $pod could not be read: $(tail -n 1 -- "$log.all")"
        continue
      }
      grep -F -e "$PREPARE_GRAPH_BUILT_LINE" -e "$PREPARE_GRAPH_BUILT_LINE_PER_KIND" "$log.all" >"$log" || :
      rm -f -- "$log.all"
      took=$(awk -v i="index=$index" '{ hit = 0; t = ""; for (f = 1; f <= NF; f++) { if ($f == i) hit = 1; if ($f ~ /^took=/) t = substr($f, 6) } }
        hit && t != "" { print t; exit }' "$log")
      [ -z "$took" ] || break
    done
    if [ -z "$took" ]; then
      PREPARE_LARGEST_GRAPH_NOTE="no line '$PREPARE_GRAPH_BUILT_LINE' of the copy's Dispatch pods ($(tr '\n' ' ' <<<"$pods" | sed 's/ $//')) names index=$index, the largest meaning graph at the multiple: a build that logs no such line, or a pod that restarted after the build$unread"
    elif ! s=$(go_duration_seconds "$took"); then
      PREPARE_LARGEST_GRAPH_NOTE="the line that names index=$index gives took=$took, which is no Go duration"
    else
      # shellcheck disable=SC2016
      PREPARE_LARGEST_GRAPH=$(jq -cn --arg i "$index" --argjson b "$bytes" --argjson s "$s" '{index: $i, bytes: $b, build_took_s: $s}') ||
        die "prepare: recording the largest meaning graph's build time failed"
      note "prepare: the largest meaning graph at the multiple, $index of $bytes bytes, took $took to build"
    fi
  fi
  [ -z "$PREPARE_LARGEST_GRAPH_NOTE" ] || note "prepare: the largest meaning graph's build time is not recorded: $PREPARE_LARGEST_GRAPH_NOTE"
}

prepare_databases() {
  local log=$RUN_DIR/logs/prepare-databases.log names left started rc=0
  local -A left_word=([t]=left [f]=none)
  started=$(utc_ms)
  sql_pod_up "prepare: the instance's databases"
  names=$(sql_pod_psql 600 dispatch -c "select datname from pg_database order by 1" 2>>"$log") &&
    PREPARE_SEARCH_INDEX=$(sql_pod_psql 600 dispatch -c "$PREPARE_SEARCH_INDEX_SQL" 2>>"$log") &&
    left=$(sql_pod_psql 600 dispatch -c "$PREPARE_SEARCH_LEFT_SQL" 2>>"$log") || rc=$?
  restore_delete
  IFS='|' read -r PREPARE_SEARCH_NEXT PREPARE_SEARCH_OLD <<<"${left:-}"
  ((rc == 0)) && [ -n "$names" ] && [[ $PREPARE_SEARCH_NEXT$PREPARE_SEARCH_OLD =~ ^[tf][tf]$ ]] ||
    die "prepare: listing the instance's databases (pg_database) and reading dispatch's search_items_search (pg_get_indexdef) and whether search_items_search_next and search_items_search_old are left (to_regclass, '${left:-}') ended with $rc; $log says why"
  if [ -n "$PREPARE_SEARCH_INDEX" ]; then
    note "prepare: database dispatch's search_items_search before the freeze: $PREPARE_SEARCH_INDEX"
  else
    note "prepare: database dispatch holds no index search_items_search before the freeze"
  fi
  note "prepare: database dispatch before the freeze: search_items_search_next ${left_word[$PREPARE_SEARCH_NEXT]}, search_items_search_old ${left_word[$PREPARE_SEARCH_OLD]}"
  PREPARE_DATABASES=$(jq -cRs '[splits("[ \t\n]+") | select(. != "")]' <<<"$names") ||
    die "prepare: recording the instance's databases failed"
  scratch_step databases "$started"
}

prepare_hnsw_count() {
  local where=$1 multiple=$2 out=$3 compare=${4:-} at=${5:-} script output rc=0
  [ -z "$at" ] || at+=$'\n'
  # shellcheck disable=SC2016
  script=$(printf '# hnsw-count\nDSN_DBNAME=dispatch\n%s%s\n/work/loadgen hnsw-count -pg-file "$f" -multiple %s -out %s%s\n' \
    "$at" "$COPY_DSN_ENV_PREFIX" "$multiple" "$out" "${compare:+ -compare $compare}")
  note "prepare: counting each HNSW index of embeddings and of meaning_vectors' partitions on $where at multiple $multiple (loadgen hnsw-count${compare:+ -compare})"
  output=$(call_again runner_exec -t 7200 sh -c "$script" sh 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  ((rc == 0)) && return 0
  [ -z "$compare" ] ||
    die "prepare: the copy at multiple $multiple is no copy at ten times: loadgen hnsw-count -compare refused it (exit $rc), naming each index above; nothing was frozen"
  die "prepare: loadgen hnsw-count on $where at multiple $multiple ended with $rc (above)"
}

prepare_derived_rows_script() {
  printf '# copy-derived-rows\nDSN_DBNAME=dispatch\n%s%s\n/work/loadgen copy-derived-rows%s %s\n' "${2:+$2$'\n'}" "$COPY_DSN_ENV_PREFIX" "$1" "$COPY_TARGET"
}

prepare_derived_rows_start() {
  copy_load_state
  note "prepare: counting the source rows that lack their derived row on the finished copy, beside the steps up to the freeze (loadgen copy-derived-rows)"
  PREPARE_DERIVED_ROWS_STARTED=$(utc_ms)
  runner_start prepare-derived-rows sh -c "$(prepare_derived_rows_script "")" sh
}

prepare_derived_rows_wait() {
  local started rc log=$RUN_DIR/logs/prepare-derived-rows.log
  started=$(utc_ms)
  rc=$(runner_wait prepare-derived-rows 7200) || rc=no-exit-status
  [ ! -s "$log" ] || note "$(cat -- "$log")"
  note "prepare: the count of the derived rows ran from $PREPARE_DERIVED_ROWS_STARTED, and its wait from $started to $(utc_ms)"
  [ "$rc" = 0 ] || die "prepare: loadgen copy-derived-rows on the finished copy ended with $rc (above), and nothing was frozen; see $log"
  scratch_step derived-rows-wait "$started"
}

neighbour_seed_files() {
  if [ -n "${OPT[neighbour-profile]:-}" ]; then
    [ -f "${OPT[neighbour-profile]}" ] ||
      die "$CMD: --neighbour-profile '${OPT[neighbour-profile]}' is not a file: the profile loadgen neighbour-profile wrote, which loadgen neighbour-seed makes the neighbour databases from"
    [ -n "${OPT[neighbour-schema]:-}" ] ||
      die "$CMD: --neighbour-profile needs --neighbour-schema FILE: the schemas loadgen neighbour-schema wrote, which loadgen neighbour-seed makes the neighbour databases' tables from"
    [ -f "${OPT[neighbour-schema]}" ] || die "$CMD: --neighbour-schema '${OPT[neighbour-schema]}' is not a file: the schemas loadgen neighbour-schema wrote"
  elif [ -n "${OPT[neighbour-schema]:-}" ]; then
    die "$CMD: --neighbour-schema belongs to --neighbour-profile: loadgen neighbour-seed reads both"
  fi
}

neighbour_seed() {
  local name=$1 db=$2 dir=$3 started script output rc=0
  runner_put "${OPT[neighbour-profile]}" "$dir/neighbour-profile.json"
  runner_put "${OPT[neighbour-schema]}" "$dir/neighbour-schema.json"
  # shellcheck disable=SC2016
  script=$(printf '# neighbour-seed\nDSN_DBNAME=%s\n%s\n/work/loadgen neighbour-seed -dsn-file "$f" -profile %s -schema %s -instance %s -prod-address %s -instance-prefix %s -out %s\n' \
    "$db" "$COPY_DSN_ENV_PREFIX" "$dir/neighbour-profile.json" "$dir/neighbour-schema.json" "$name" "$(state .cloudsql.prod_address)" "$SCRATCH_PREFIX" "$dir/neighbour-seed.json")
  note "$CMD: making the neighbour load's test-owned databases on instance $name (loadgen neighbour-seed)"
  started=$(utc_ms)
  output=$(runner_exec -t 7200 sh -c "$script" sh 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  # The databases that a failed try left are the harness's own, and only -replace makes them again.
  if ((rc != 0 && CALL_TRIES > 1)); then
    rc=0
    sleep "$CALL_PAUSE_SECONDS"
    output=$(call_again runner_exec -t 7200 sh -c "${script/neighbour-seed -dsn-file/neighbour-seed -replace -dsn-file}" sh 2>&1) || rc=$?
    [ -z "$output" ] || note "$output"
  fi
  ((rc == 0)) || die "$CMD: loadgen neighbour-seed on instance $name ended with $rc (above)"
  scratch_step neighbour-seed "$started"
}

sql_pod_read() { sql_pod_psql 600 "$1" -c "$2"; }

# scratch_written LOG: the bytes of tables and indexes and of log that the copy's server has written so far.
scratch_written() {
  sql_pod_psql 600 dispatch -c "select (select coalesce(sum(write_bytes), 0)::bigint from pg_stat_io where object = 'relation') || ' ' || (pg_current_wal_insert_lsn() - '0/0')::bigint" 2>>"$1"
}

# The indexes of a database outside PostgreSQL's own schemas, with the names of those that no query may use.
SCRATCH_INDEXES_SQL="select json_build_object('count', count(*), 'valid', count(*) filter (where usable), 'bytes', coalesce(sum(bytes), 0),
  'names', coalesce(json_agg(name order by name), '[]'), 'invalid', coalesce(json_agg(name order by name) filter (where not usable), '[]'))
  from (select n.nspname || '.' || c.relname as name, i.indisvalid and i.indisready and i.indislive as usable, pg_relation_size(c.oid) as bytes
    from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace where n.nspname !~ '^pg_') x"

scratch_freeze() {
  local started log=$RUN_DIR/logs/$CMD-freeze.log rc=0 sql began before after
  sql_pod_up "$CMD: the freeze"
  (upkeep_counted_check sql_pod_read dispatch "") || {
    restore_delete
    die "$CMD: database dispatch is not ready to be cloned (above), so nothing was frozen"
  }
  for sql in 'VACUUM (FREEZE, ANALYZE)' CHECKPOINT; do
    note "$CMD: $sql on database dispatch in the SQL pod $RESTORE_POD; log $log"
    before=$(scratch_written "$log") || before=""
    started=$(utc_ms) began=$(now)
    sql_pod_psql "$SQL_POD_PSQL_SECONDS" dispatch -c "$sql" >>"$log" 2>&1 || rc=$?
    ((rc == 0)) || {
      restore_delete
      die "$CMD: $sql on database dispatch ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
    }
    if [ "$sql" = CHECKPOINT ]; then scratch_step checkpoint "$started"; else scratch_step vacuum "$started"; fi
    began=$(($(now) - began))
    after=$(scratch_written "$log") || after=""
    if [ -n "$before" ] && [ -n "$after" ]; then
      note "$CMD: $sql took $began s, in which the server wrote $(awk -v a="$before" -v b="$after" 'BEGIN { split(a, x); split(b, y); printf "%.1f GiB of tables and indexes and %.1f GiB of log", (y[1] - x[1]) / 2 ^ 30, (y[2] - x[2]) / 2 ^ 30 }')"
    else
      note "$CMD: $sql took $began s; what the server wrote could not be read"
    fi
  done
  note "$CMD: $SCRATCH_ONE_PROCESS_SQL, which a restore keeps nothing of, after the last index build and vacuum"
  sql_pod_psql 600 dispatch -c "$SCRATCH_ONE_PROCESS_SQL" >>"$log" 2>&1 && [ "$(sql_pod_psql 600 dispatch -c "$SCRATCH_ONE_PROCESS_READ_SQL" 2>>"$log")" = 1 ] || {
    restore_delete
    die "$CMD: database dispatch keeps no max_parallel_maintenance_workers = 0, which production's has, so no clone of it may serve; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  }
  SCRATCH_FROZEN_AT=$(sql_pod_psql 600 dispatch -c "select to_char(now() at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.MS\"Z\"')" 2>>"$log") || rc=$?
  ((rc == 0)) && [[ $SCRATCH_FROZEN_AT =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z$ ]] || {
    restore_delete
    die "$CMD: reading the copy server's now() after the freeze failed ('$SCRATCH_FROZEN_AT'); $log says why"
  }
  SCRATCH_SIZE=$(sql_pod_psql 600 dispatch -c "select pg_database_size('dispatch')" 2>>"$log") || rc=$?
  ((rc != 0)) || SCRATCH_INDEXES=$(sql_pod_psql 600 dispatch -c "$SCRATCH_INDEXES_SQL" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [[ $SCRATCH_SIZE =~ ^[0-9]+$ ]] || die "$CMD: reading database dispatch's size ('$SCRATCH_SIZE') or its indexes failed; $log says why"
}

prepare_ready() {
  local output rc=0
  note "prepare: the copy is ready at its freeze, $SCRATCH_FROZEN_AT (loadgen copy -mark-ready)"
  output=$(runner_exec -t 600 sh -c "$(copy_script mark-ready dispatch "-mark-ready $SCRATCH_FROZEN_AT" "-out $COPY_DIR")" sh 2>&1) || rc=$?
  [ -z "$output" ] || note "$output"
  ((rc == 0)) || die "prepare: loadgen copy -mark-ready $SCRATCH_FROZEN_AT ended with $rc (above), so copy.json names no ready time"
}

# prepare_ready_tier NAME: the copy is whole and its records are in the log, so a size that cannot be set costs
# money and not the copy.
prepare_ready_tier() {
  if (scratch_sql_run set "$1" --tier "${OPT[ready-tier]}") && jq -e --arg t "${OPT[ready-tier]}" '.tier == $t' "$RUN_DIR/instance-$1.json" >/dev/null; then
    note "prepare: the copy $1 waits for its clones at ${OPT[ready-tier]}"
  else
    note "prepare: the finished copy $1 was not brought to ${OPT[ready-tier]} (above), so it may stand at the price of its build until its end; its clones are made from it all the same"
  fi
}

PREPARE_MONEY_PARTS=(before-sets sets/LIMIT after-sets/LIMIT fill/LIMIT indexes/LIMIT after-indexes/LIMIT clone runs)

# prepare_money_opts: what the copy may cost (--money-stop in dollars) and what its forecasts need: the price of an hour
# of the copy, each part's hours, and when the first runs have to end. prepare_limits_watch watches the parts with a LIMIT.
prepare_money_opts() {
  local part limit form="" shown="" n='[0-9]+(\.[0-9]+)?'
  PREPARE_MONEY_HOURS=""
  case "${OPT[money-stop]+1}${OPT[money-rate]+1}${OPT[money-hours]+1}${OPT[first-runs-by]+1}" in
  "") return 0 ;;
  1111) ;;
  *) die "prepare: --money-stop, --money-rate, --money-hours and --first-runs-by go together" ;;
  esac
  [[ ${OPT[money-stop]} =~ ^$n$ ]] || die "prepare: --money-stop '${OPT[money-stop]}' is not an amount in dollars"
  [[ ${OPT[money-rate]} =~ ^$n$ && ${OPT[money-rate]} =~ [1-9] ]] || die "prepare: --money-rate '${OPT[money-rate]}' is not the dollars that the copy costs an hour"
  for part in "${PREPARE_MONEY_PARTS[@]}"; do
    limit=""
    [[ $part != */LIMIT ]] || limit=1
    part=${part%/LIMIT}
    form+="${form:+,}$part=$n/$n${limit:+/$n}" shown+="${shown:+,}$part=EXPECTED/SLOW${limit:+/LIMIT}"
  done
  [[ ${OPT[money-hours]} =~ ^$form$ ]] || die "prepare: --money-hours '${OPT[money-hours]}' is not $shown, in hours"
  [[ ${OPT[first-runs-by]} =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] && date -u -d "${OPT[first-runs-by]}" >/dev/null 2>&1 ||
    die "prepare: --first-runs-by '${OPT[first-runs-by]}' is not a UTC time YYYY-MM-DDTHH:MM:SSZ"
  PREPARE_MONEY_HOURS=${OPT[money-hours]}
}

# prepare_money_sets LINE: the forecast after the first replica, from LINE, the multiply's own of when its sets end, which
# holds --index-allowance as well.
prepare_money_sets() {
  local left end allowed=0
  [ -n "$PREPARE_MONEY_HOURS" ] || return 0
  [[ $1 =~ \;\ ([0-9]+)\ replicas\ left,\ so\ the\ multiply\ ends\ at\ about\ ([0-9-]+T[0-9:]+Z)\; ]] ||
    die "prepare: the multiply's line names no end, so what the copy costs can't be forecast: $1"
  left=${BASH_REMATCH[1]} end=$(date -u -d "${BASH_REMATCH[2]}" +%s)
  [ -z "${OPT[index-allowance]:-}" ] || allowed=$(duration_seconds "${OPT[index-allowance]}")
  prepare_money first "$left" $((end - allowed))
}

# prepare_money_forecast first LEFT SETS_END|PART: after the first replica, or as if PART ended now: whether the whole passes
# --money-stop, the hours and dollars so far, the forecast of the whole and of what is left, both again with each part
# left slow, and when the copy is ready and the first runs end, each also slow. A part that is left takes its expected
# hours times the pace so far, and no more than its slow ones. The indexes take no pace: no part before them is a build,
# so it says nothing of them. The clone runs beside the copy, so it adds dollars and no hours.
prepare_money_forecast() {
  local began cloned gone=""
  began=$(jq -er 'map(select(.step == "create"))[0].started_at' <<<"$SCRATCH_STEPS") && began=$(date -u -d "$began" +%s) &&
    cloned=$(jq -er 'map(select(.step == "clone-m1"))[0].started_at' <<<"$SCRATCH_STEPS") && cloned=$(date -u -d "$cloned" +%s) || return 1
  [ ! -e "$RUN_DIR/prepare-m1.deleted" ] || gone=$(date -u -r "$RUN_DIR/prepare-m1.deleted" +%s)
  awk -v place="$1" -v hours="$PREPARE_MONEY_HOURS" -v rate="${OPT[money-rate]}" -v stop="${OPT[money-stop]}" -v left="${2:-0}" -v sets_end="${3:-0}" \
    -v now="$(now)" -v began="$began" -v cloned="$cloned" -v gone="$gone" '
    function least(a, b) { return a < b ? a : b }
    function most(a, b) { return a > b ? a : b }
    BEGIN {
      n = split(hours, parts, ",")
      for (i = 1; i <= n; i++) { split(parts[i], one, /[=\/]/); name[i] = one[1]; fast[one[1]] = one[2]; slow[one[1]] = one[3] }
      part = place == "first" ? "sets" : place
      for (i = 1; name[i] != part; i++) done += fast[name[i]]
      done += fast[part] / (left + 1)
      ran = (now - began) / 3600
      pace = most(1, done > 0 ? ran / done : 1)
      if (place == "first") {
        todo = most(0, (sets_end - now) / 3600)
        slowest = most(todo, slow["sets"] * left / (left + 1))
      }
      while (name[++i] != "clone") {
        todo += name[i] == "indexes" ? fast[name[i]] : least(pace * fast[name[i]], slow[name[i]])
        slowest += slow[name[i]]
      }
      clone = ((gone == "" ? now : gone) - cloned) / 3600
      clone_todo = gone == "" ? most(0, least(pace * fast["clone"], slow["clone"]) - clone) : 0
      clone_slowest = gone == "" ? most(0, slow["clone"] - clone) : 0
      spent = rate * (ran + clone); rest = rate * (todo + clone_todo); slow_rest = rate * (slowest + clone_slowest)
      ready = now + 3600 * todo; slow_ready = now + 3600 * slowest
      printf "%d %.1f %.0f %.0f %.0f %.0f %.0f %d %d %d %d\n", (spent + rest > stop), ran, spent, spent + rest, rest,
        spent + slow_rest, slow_rest, ready, slow_ready, ready + 3600 * fast["runs"], slow_ready + 3600 * slow["runs"]
    }'
}

# prepare_money first LEFT SETS_END|after-sets: says what the preparation has cost and will cost. After the first replica,
# while little is spent, it ends prepare where the forecast of the whole passes --money-stop. Before the fill of
# search_items it only says so, since a stop there buys a whole new copy. The days stop nothing.
prepare_money() {
  local where="after the first replica" bound over ran spent whole rest slow_whole slow_rest ready slow_ready ends slow_ends late of=before
  [ -n "$PREPARE_MONEY_HOURS" ] || return 0
  bound="here \$${OPT[money-stop]} bounds the whole preparation"
  [ "$1" = first ] || where="before the fill of search_items" bound="nothing stops here"
  read -r over ran spent whole rest slow_whole slow_rest ready slow_ready ends slow_ends < <(prepare_money_forecast "$@") || true
  [ -n "$slow_ends" ] || die "prepare: the forecast of what the copy costs failed"
  late=$((ends - $(date -u -d "${OPT[first-runs-by]}" +%s)))
  ((late <= 0)) || of=AFTER
  late=${late#-}
  note "prepare: MONEY $where: $ran hours and \$$spent so far; forecast \$$whole for the whole preparation and \$$rest for what is left (\$$slow_whole and \$$slow_rest if each part left is slow); $bound"
  note "prepare: DAYS $where: the copy is ready at about $(hold_at "$ready") (slow: $(hold_at "$slow_ready")) and the first runs end at about $(hold_at "$ends") (slow: $(hold_at "$slow_ends")), $((late / 3600)).$((late % 3600 / 360)) hours $of --first-runs-by ${OPT[first-runs-by]}"
  [ "$1" != first ] || ((over == 0)) ||
    die "prepare: STOPS FOR MONEY $where: $ran hours and \$$spent so far, forecast \$$whole for the whole preparation, limit \$${OPT[money-stop]}; now the copy $SCRATCH_KEPT$([ -e "$RUN_DIR/prepare-m1.deleted" ] || echo ", its 1x clone $PREPARE_M1") and the run's pods go"
}

# prepare_part PART: PART begins, for prepare_limits_watch, which is another process.
prepare_part() {
  [ -n "$PREPARE_MONEY_HOURS" ] || return 0
  printf '%s %s\n' "$1" "$(now)" >"$RUN_DIR/prepare-part.new" && mv -- "$RUN_DIR/prepare-part.new" "$RUN_DIR/prepare-part" ||
    note "prepare: writing down that the part $1 begins failed, so its limit is not watched"
}

PREPARE_LIMIT_POLL_SECONDS=50 PREPARE_LIMIT_SAMPLE_SECONDS=25 PREPARE_LIMIT_AGAIN_SECONDS=1800
# What the database does, in numbers that move while a step works. The last part of a word index's build moves none of its
# own, so the sizes of the database, its temporary files and its log are beside them.
PREPARE_LIMIT_SQL="select json_build_object('waits', (select coalesce(string_agg(distinct coalesce(wait_event_type || ':' || wait_event, 'CPU'), ', '), '') from pg_stat_activity where datname = current_database() and state = 'active' and pid <> pg_backend_pid() and backend_type in ('client backend', 'parallel worker')), 'index_phase', (select string_agg(distinct phase, ', ') from pg_stat_progress_create_index), 'index_blocks', (select sum(blocks_done) from pg_stat_progress_create_index), 'index_rows', (select sum(tuples_done) from pg_stat_progress_create_index), 'vacuum_blocks', (select sum(heap_blks_scanned) from pg_stat_progress_vacuum), 'copied_rows', (select sum(tuples_processed) from pg_stat_progress_copy), 'filled_rows', (xpath('//n/text()', query_to_xml(case when to_regclass('loadtest_fills.search_items_kinds') is null then 'select null as n' else 'select sum(rows) as n from loadtest_fills.search_items_kinds' end, false, true, '')))[1]::text::bigint, 'database_bytes', pg_database_size(current_database()), 'temp_bytes', (xpath('//n/text()', query_to_xml(case when has_function_privilege('pg_ls_tmpdir()', 'execute') then 'select coalesce(sum(size), 0) as n from pg_ls_tmpdir()' else 'select null as n' end, false, true, '')))[1]::text::bigint, 'wal_bytes', (pg_current_wal_insert_lsn() - '0/0')::bigint)"
# An idle server's log grows by some bytes too, so a megabyte is the least that shows a writer.
# shellcheck disable=SC2016 # $a and the others are jq's variables
PREPARE_LIMIT_JQ='.[0] as $a | .[1] as $b | def plus: if . >= 0 then "+\(.)" else "\(.)" end; def moved($k): ($b[$k] // 0) - ($a[$k] // 0);
  [$a.waits, $b.waits | split(", ")[]] as $waits | "waits for \($waits | unique | join(" and ") | if . == "" then "nothing, since no backend is active" else . end), done "
    + ([$b.index_phase | select(. != null) | "index phase \(.)"] + [("index_blocks", "index_rows", "vacuum_blocks", "copied_rows", "filled_rows", "database_bytes", "temp_bytes", "wal_bytes") as $k
      | select($b[$k] != null) | "\($k | gsub("_"; " ")) \($b[$k]) (\(moved($k) | plus) in \($s) s\(if $seen[$k]? != null then ", \($b[$k] - $seen[$k] | plus) since the last such line" else "" end))"] | join("; "))
    + ", CPU or writes seen: \(if ($waits | any(. == "CPU" or startswith("IO:"))) or ([moved("database_bytes", "temp_bytes", "wal_bytes") | fabs] | any(. >= 1048576)) then "yes" else "no" end)"'
# shellcheck disable=SC2016 # expanded by the runner's sh
PREPARE_LIMIT_LOG_SCRIPT='cd /work/logs && f=$(ls -t copy-*.log | head -n 1) && echo "${f%.log}" && grep -hoE "(building|built) the index [^ :]+( of [^ ]+ from [^ ]+)?" "$f"'

# prepare_limits_start, prepare_limits_stop: the watch runs beside the steps, so a reading that fails or hangs holds none of them.
prepare_limits_start() {
  [ -n "$PREPARE_MONEY_HOURS" ] || return 0
  LOADTEST_DIE_FILE="" prepare_limits_watch &
  PREPARE_LIMITS_PID=$!
}

prepare_limits_stop() {
  [ -n "$PREPARE_LIMITS_PID" ] || return 0
  stop_sampler_tree "$PREPARE_LIMITS_PID" "$BASHPID"
  wait "$PREPARE_LIMITS_PID" 2>/dev/null || true
  PREPARE_LIMITS_PID=""
}

# prepare_limits_watch: says that a part is over its limit, again half an hour later, and then after each further half of
# the limit. It stops nothing: whether a late step goes on is a person's decision.
prepare_limits_watch() {
  local part="" began=0 limit=0 hours="" due=0 said="" seen=null
  while sleep "$PREPARE_LIMIT_POLL_SECONDS"; do
    prepare_limits_look || note "prepare: a look at the limits of the steps failed; the next one comes in $PREPARE_LIMIT_POLL_SECONDS s"
  done
}

prepare_limits_look() {
  local at began_at job=- first=- names=-
  { read -r at began_at <"$RUN_DIR/prepare-part"; } 2>/dev/null || return 0
  if [ "$at" = fill ] && [ "$part" = indexes ]; then
    at=indexes began_at=$began
  elif [ "$at" = fill ]; then
    read -r job first names < <(prepare_limit_log) || true
    if [ "$job" = copy-fills ] && [ "$first" != - ]; then at=indexes began_at=$(date -u -d "$first" +%s) || return 1; fi
  fi
  if [ "$at $began_at" != "$part $began" ]; then
    [[ ,$PREPARE_MONEY_HOURS, =~ ,$at=[0-9.]+/[0-9.]+/([0-9.]+), ]] || return 1
    hours=${BASH_REMATCH[1]} part=$at began=$began_at said="" seen=null
    limit=$(awk -v h="$hours" 'BEGIN { printf "%d", h * 3600 }') || return 1
    due=$((began + limit))
  fi
  (($(now) >= due)) || return 0
  [ "$job" != - ] || read -r job first names < <(prepare_limit_log) || true
  prepare_limit_say "$job" "$names"
  due=$PREPARE_LIMIT_AGAIN_SECONDS
  [ -z "$said" ] || ((limit / 2 < due)) || due=$((limit / 2))
  due=$(($(now) + due)) said=1
}

# prepare_limit_log: the newest log of the copy's jobs in the runner, when its first index build began, and the indexes
# still in build. The database itself gives other sessions no name for an index whose transaction is open.
prepare_limit_log() {
  kube_for 60 exec "$RUNNER_POD" -c runner -- sh -c "$PREPARE_LIMIT_LOG_SCRIPT" 2>/dev/null | awk '
    NR == 1 { job = $1; next }
    $1 == "building" { order[++n] = $4; open[$4] = 1; if (first == "") first = $8 }
    $1 == "built" { delete open[$4] }
    END { for (i = 1; i <= n; i++) if (order[i] in open) { names = names (names == "" ? "" : "+") order[i]; delete open[order[i]] }
      print (job == "" ? "-" : job), (first == "" ? "-" : first), (names == "" ? "-" : names) }'
}

prepare_limit_read() (
  SQL_POD_ROLE=limit-reads SQL_POD_VALUES=() POD_WAIT_SECONDS=300
  sql_pod_up "prepare: the reading of a step at its limit" >&2
  sql_pod_psql 60 dispatch -c "$PREPARE_LIMIT_SQL" && sleep "$PREPARE_LIMIT_SAMPLE_SECONDS" && sql_pod_psql 60 dispatch -c "$PREPARE_LIMIT_SQL"
)

prepare_limit_say() {
  local what="$part" raw=$RUN_DIR/limit-read.json log=$RUN_DIR/logs/limit-read.log ran text why whole="" rc=0
  [ "$1" = - ] || what+=", job $1"
  [ "$2" = - ] || what+=", index $2"
  ran=$(awk -v s="$(($(now) - began))" 'BEGIN { printf "%.1f", s / 3600 }')
  prepare_limit_read >"$raw" 2>"$log" || rc=$?
  SQL_POD_ROLE=limit-reads restore_delete
  if ((rc == 0)) && text=$(jq -ser --argjson seen "$seen" --arg s "$PREPARE_LIMIT_SAMPLE_SECONDS" "$PREPARE_LIMIT_JQ" "$raw" 2>>"$log"); then
    seen=$(jq -sc last "$raw")
  else
    why=$(grep -hoE '(ERROR|FATAL|error|refus|the SQL pod).*' "$log" | head -n 1 | cut -c1-200) || why=""
    text="waits for an unknown event, done unknown, CPU or writes seen: unknown, since the reading of the database failed (exit $rc${why:+, $why})"
  fi
  read -r _ _ _ whole _ < <(prepare_money_forecast "$part") || true
  note "prepare: STEP AT ITS LIMIT: $what, $ran h of $hours h, $text, forecast of the whole \$${whole:-unknown} if it ended now"
}

prepare_ship() {
  local files=(instance.json copy.json hnsw-m1.json hnsw-m10.json prepare.json)
  if copy_image_migrated dispatch; then files+=(copy-fills.json); fi
  [ -z "${OPT[neighbour-profile]:-}" ] || files+=(neighbour-seed.json)
  # shellcheck disable=SC2016
  jq -n --slurpfile i "$RUN_DIR/instance.json" --slurpfile state "$STATE" \
    --slurpfile steps <(printf '%s\n' "$SCRATCH_STEPS") --argjson z "$SCRATCH_SIZE" --slurpfile ix <(printf '%s\n' "$SCRATCH_INDEXES") \
    --slurpfile fx <(printf '%s\n' "$PREPARE_SEED_FIXTURE") \
    --slurpfile g <(printf '%s\n' "$PREPARE_GRAPH_DROP") --arg t "$PREPARE_GRAPH_BUILD_TIMEOUT" \
    --slurpfile disk <(printf '%s\n' "$PREPARE_DISK") --slurpfile before <(printf '%s\n' "$PREPARE_BEFORE_WRITES") \
    --slurpfile settings <(printf '%s\n' "$SCRATCH_SETTINGS") --slurpfile tio <(printf '%s\n' "$SCRATCH_TRACK_IO") \
    --slurpfile lg <(printf '%s\n' "$PREPARE_LARGEST_GRAPH") --rawfile lgn <(printf '%s' "$PREPARE_LARGEST_GRAPH_NOTE") \
    --slurpfile dbs <(printf '%s\n' "$PREPARE_DATABASES") --rawfile si <(printf '%s' "$PREPARE_SEARCH_INDEX") --arg fz "$SCRATCH_FROZEN_AT" \
    --slurpfile mark <(printf '%s\n' "$PREPARE_MARK") --arg gs "$(sha256sum <"${OPT[guard-sql]}" | cut -d' ' -f1)" \
    --arg gb "$PREPARE_GUARD_BEFORE" --arg ga "$PREPARE_GUARD_AFTER" --arg sn "$PREPARE_SEARCH_NEXT" --arg so "$PREPARE_SEARCH_OLD" \
    --arg m1 "$PREPARE_M1_DELETE_AFTER" --slurpfile sb <(printf '%s\n' "$PREPARE_SEARCH_BUILD") \
    --slurpfile filled <(cat -- "$RUN_DIR/copy-fills.json" 2>/dev/null) --slurpfile filled1 <(cat -- "$RUN_DIR/copy-fills-m1.json" 2>/dev/null) \
    --slurpfile sib <(printf '%s\n' "$PREPARE_SEARCH_ITEMS") --argjson fc "$PREPARE_FIRST_COUNT" --argjson cc "$PREPARE_COPY_CHECK" --argjson gr "$PREPARE_GRAPH_READS" --argjson mig "$PREPARE_MIGRATED" --argjson sq "$PREPARE_SCOPE_QUESTIONS" --argjson ko "$PREPARE_KEYWORD_OPTION" '
    def one($name): if length == 1 then .[0] else error($name + " must contain one JSON document") end;
    def counts: if length == 0 then null else .[0] | '"$COPY_FILL_COUNTS"' end;
    ($i | one("instance.json")) as $i | ($state | one("state.json")) as $state
    | ($steps | one("SCRATCH_STEPS")) as $steps | ($ix | one("SCRATCH_INDEXES")) as $ix | ($fx | one("PREPARE_SEED_FIXTURE")) as $fx
    | ($g | one("PREPARE_GRAPH_DROP")) as $g | ($disk | one("PREPARE_DISK")) as $disk
    | ($before | one("PREPARE_BEFORE_WRITES")) as $before | ($settings | one("SCRATCH_SETTINGS")) as $settings
    | ($tio | one("SCRATCH_TRACK_IO")) as $tio | ($lg | one("PREPARE_LARGEST_GRAPH")) as $lg
    | ($dbs | one("PREPARE_DATABASES")) as $dbs | ($mark | one("PREPARE_MARK")) as $mark
    | ($sb | one("PREPARE_SEARCH_BUILD")) as $sb | ($sib | one("PREPARE_SEARCH_ITEMS")) as $sib
    | ($state.restore | if .kind == "seed" then {manifest: .seed_manifest, dump_sha256: .seed_dump_sha256, issue: .seed_issue} else null end) as $seed
    | {instance: $i, snapshot: ($state.restore.snapshot | tostring),
      seed: (if $seed == null then null else $seed + {fixture_preparation: $fx} end),
      steps: $steps, frozen_at: $fz, fill_resumes: ($state.fill_resumes // {}), mark: $mark, guard_sha256: $gs, guard_before: $gb, guard_after: $ga,
      database_size_bytes: $z, indexes: $ix, meaning_graphs_dropped: $g, dispatch_env: ($state.dispatch_env // {}),
      build_started_at: ($state.restore.build_started_at | tostring), graph_build_timeout: $t, m1_delete_after: $m1,
      disk: $disk, before_multiply: $before, settings: $settings, track_io_flag: $tio, largest_graph: $lg, largest_graph_note: (if $lgn == "" then null else $lgn end),
      databases_before_neighbours: $dbs, search_items_search: (if $si == "" then null else $si end),
      search_items_search_next: ($sn == "t"), search_items_search_old: ($so == "t"), search_index_build: $sb, search_items_before_multiply: $sib, search_items_filled: {copy: ($filled | counts), clone: ($filled1 | counts)}, search_upkeep_count: $fc, copy_check: $cc, graph_reads: $gr, migrations_after_scrub: $mig, scope_questions: $sq, keyword_index_option: $ko}' >"$RUN_DIR/prepare.json" ||
    die "prepare: writing $RUN_DIR/prepare.json failed"
  runner_put "$RUN_DIR/instance.json" "$COPY_DIR/instance.json"
  runner_put "$RUN_DIR/prepare.json" "$COPY_DIR/prepare.json"
  note "prepare: writing ${files[*]}, the census and the rankings to the Job's log (loadgen job-files)"
  # shellcheck disable=SC2016
  runner_exec -t "$STEP_FILES_SECONDS" sh -c "cd $COPY_DIR || exit 1; "'run=$1; shift; exec /work/loadgen job-files -step . -run "$run" "$@" $(ls census-*.md rank-*.json 2>/dev/null)' sh \
    "${RUN_NAME:-$RUN}" "${files[@]}" ||
    die "prepare: loadgen job-files failed; the prepared copy's records did not reach the Job's log"
}

# prepare_undo RC: a preparation that ends before its records are in the log leaves nothing that costs money. The deletes of
# the copy and its clone are both asked for before either is waited for and before the run goes down, since a stopped
# Job's pod is killed 10 minutes after its signal.
prepare_undo() {
  local rc=$1 log name i names=() pids=()
  note "prepare: exiting with status $rc; the steps that ended: $(jq -c --argjson c "${COPY_STEPS:-[]}" 'if any(.step == "copy") then . else . + $c end' <<<"$SCRATCH_STEPS")"
  for log in "${RUN_DIR:-}"/logs/{copy-*,prepare-m1-*,prepare-scrub,prepare-seed-vectors}.log; do
    [ ! -s "$log" ] || note "prepare: the end of ${log##*/}, which goes with this pod: $(tail -n 5 -- "$log")"
  done
  [ -z "$PREPARE_M1" ] || [ -e "$RUN_DIR/prepare-m1.deleted" ] || names+=("$PREPARE_M1")
  names+=("$SCRATCH_KEPT")
  for name in "${names[@]}"; do
    note "prepare: no run can use the instance $name, since the copy never became ready, so it is deleted now, as this would: $(scratch_delete_command "$name")"
    scratch_sql_run delete "$name" &
    pids+=("$!")
  done
  for i in "${!names[@]}"; do
    wait "${pids[i]}" ||
      note "!!!!! prepare: THE INSTANCE ${names[i]} STILL COSTS MONEY: its delete failed, and the sweeper deletes it at its DELETE_AFTER; delete it with a Job (cluster.sh run-job) of the command above"
  done
}

scratch_kept_exit() {
  local rc=$?
  trap - EXIT
  trap '' USR1 HUP INT TERM
  [ -z "${LOADTEST_PREPARE_STOPPABLE:-}" ] || rm -f -- "$LOADTEST_PREPARE_STOPPABLE"
  checker_tmp_remove
  prepare_limits_stop
  if [ -n "$PREPARE_M1_PID" ]; then
    stop_sampler_tree "$PREPARE_M1_PID" "$BASHPID"
    wait "$PREPARE_M1_PID" 2>/dev/null || true
  fi
  if [ "$CMD" = prepare ] && [ -n "$SCRATCH_KEPT" ] && [ -z "$PREPARE_SHIPPED" ]; then
    isolated prepare_undo "$rc"
    SCRATCH_KEPT=""
  fi
  if [ -n "${RUN_TAKEN:-}" ]; then
    note "$CMD: exiting with status $rc; tearing run $RUN down"
    isolated down_run
    ((ISOLATED_RC == 0)) || note "$CMD: down failed; run: cluster.sh down --namespace $NS --run $RUN"
  fi
  if [ -n "$SCRATCH_KEPT" ]; then
    if ((rc == 0)); then
      note "$CMD: the instance $SCRATCH_KEPT holds $SCRATCH_KEPT_WHAT until $SCRATCH_KEPT_UNTIL, when the deployment's sweeper deletes it; shape and derive clone it (--prepared $SCRATCH_KEPT) before then"
    else
      note "$CMD: exiting with status $rc; the instance $SCRATCH_KEPT is left for a person to read; delete it with a Job (cluster.sh run-job) of: $(scratch_delete_command "$SCRATCH_KEPT")"
    fi
  fi
  exit "$rc"
}

scratch_clone_opts() {
  local cmd=$1 prepared=$2 part=$3 delete_after=$4
  [ -n "$prepared" ] || die "$cmd: --prepared NAME is required: the full name of the prepared (or derived) copy's instance the run clones"
  [ -n "$part" ] ||
    die "$cmd: --instance-part PART is required: the part of the clone's name, which the tool completes as $SCRATCH_PREFIX<PART>-<6 random characters>"
  [ -n "$delete_after" ] ||
    die "$cmd: --delete-after <time> is required: when the deployment's sweeper deletes the clone (UTC YYYY-MM-DDTHH:MM:SSZ, at most $SCRATCH_DELETE_AFTER_MAX_HOURS hours ahead)"
  scratch_sql_check "$cmd" clone "$prepared" "$part" "$delete_after"
  ((${#SHAPE_ARGS[@]} == 0)) || scratch_shape_check "$cmd" set "${SHAPE_ARGS[@]}"
}

search_index_rule() {
  local cmd=$1 record=${OPT[prepare-record]:-} fix=${OPT[search-index-fix]:-} name why
  if [ -z "$record" ]; then
    [ -z "$fix" ] || die "$cmd: --search-index-fix belongs to --prepare-record: INFRA-7302's fix of the search index build that the copy's prepare.json records"
    return 0
  fi
  [ -f "$record" ] || die "$cmd: --prepare-record '$record' is not a file: the prepare.json of the copy the clone is made from"
  # shellcheck disable=SC2016
  name=$(jq -r '.instance.name // "unnamed"' "$record") && why=$(jq -r --arg d "$SEARCH_INDEX_HEAD_DEFINITION" '[
      if .search_index_build.outcome == "failed" then "the search index build failed: \(.search_index_build.line)" else empty end,
      if (.search_items_search // "") | endswith($d) then empty else "search_items_search is \(.search_items_search // "missing"), which does not end with \($d)" end,
      if .search_items_search_next == true then "search_items_search_next is left" else empty end,
      if .search_items_search_old == true then "search_items_search_old is left" else empty end] | join("; ")' "$record") ||
    die "$cmd: --prepare-record '$record' is no prepare.json"
  if [ -z "$why" ]; then
    note "$cmd: the copy $name's prepare.json ($record) keeps the search index rule"
  elif [ -n "$fix" ]; then
    note "$cmd: the copy $name's prepare.json ($record) breaks the search index rule: $why; it is cloned for INFRA-7302's fix $fix"
  else
    die "$cmd: the copy $name's prepare.json ($record) breaks the search index rule: $why; it makes no clone of the copy until INFRA-7302's fix (--search-index-fix REFERENCE)"
  fi
}

REQUESTS_UP=(nats oidc-issuer listener dispatch-listener dispatch runner stub-chat stub-identity stub-broker stub-file-store)
REQUESTS_REPLAY=(dispatch-pods stub-legion stub-embed)
REQUESTS_GITHUB_FAKE=(github-fake stub-merge-window)
REQUESTS_PASSING=(migrate-probe restore scratch-sql)

# One JSON object for each Service and each workload of a rendered manifest: its replicas, and what one of
# its pods and the claims it makes ask for. A container that ends before the others start adds nothing, since
# Kubernetes counts the larger of it and them. A request that is no quantity is an error.
REQUESTS_AWK='
function plain(v) { gsub(/"/, "", v); return v }
function number(v, m, f) {
  v = plain(v); f = 1
  if (match(v, /(Ki|Mi|Gi|m)$/)) { m = substr(v, RSTART); v = substr(v, 1, RSTART - 1); f = m == "Ki" ? 1024 : m == "Mi" ? 1048576 : m == "Gi" ? 1073741824 : 0.001 }
  if (v !~ /^[0-9]+(\.[0-9]+)?$/) { print "no quantity: " $0 >"/dev/stderr"; bad = 1 }
  return v * f
}
function flush() {
  if (kind == "Service") printf "{\"kind\":\"%s\",\"name\":\"%s\"}\n", kind, name
  else if (kind == "Deployment" || kind == "StatefulSet" || kind == "Job")
    printf "{\"kind\":\"%s\",\"name\":\"%s\",\"replicas\":%d,\"cpu\":%.3f,\"memory\":%.0f,\"ephemeral\":%.0f,\"storage\":%.0f,\"claims\":%d}\n", kind, name, replicas, cpu, memory, ephemeral, storage, claims
  kind = name = ""; replicas = 1; cpu = memory = ephemeral = storage = claims = asks = init = ends = 0
}
BEGIN { flush() }
/^---$/ { flush(); next }
/^[[:space:]]*(#.*)?$/ { next }
{ indent = match($0, /[^ ]/) - 1 }
asks && indent <= asks { asks = 0 }
init && indent <= init { init = ends = 0 }
$1 == "initContainers:" { init = indent }
init && $1 == "-" && indent == init + 2 { ends = 1 }
init && $1 == "restartPolicy:" && $2 == "Always" { ends = 0 }
/^kind: / { kind = $2 }
name == "" && /^  name: / { name = plain($2) }
/^  replicas: / { replicas = number($2) }
$1 == "requests:" { if (NF > 1) { print "no block of requests: " $0 >"/dev/stderr"; bad = 1 } asks = ends ? 0 : indent; next }
asks && $1 == "cpu:" { cpu += number($2) }
asks && $1 == "memory:" { memory += number($2) }
asks && $1 == "ephemeral-storage:" { ephemeral += number($2) }
asks && $1 == "storage:" { storage += number($2); claims++ }
END { flush(); exit bad }'

# What a run asks at its most of each line of the namespace's ResourceQuota, as one JSON object by the
# line's name: the standing pods, the Job that runs cluster.sh, the end-run Job that the campaign makes
# with it, one more Dispatch pod, which a roll
# (dispatch.yaml's maxSurge) or a killed pod's replacement starts, and one pod of each Job that comes and
# goes. Those overlap: the index swap's SQL pod is up while its replay kills a server.
run_requests() {
  local servers=$1 dir fake=${OPT[github-fake]:-} n i m values=() text
  layout_opts "${OPT[dispatch-memory]:-$DISPATCH_MEMORY_DEFAULT}"
  dir=$(mktemp -d "${TMPDIR:-/tmp}/run-requests.XXXXXX") || die "$CMD: making a directory for the run's requests failed"
  # shellcheck disable=SC2064 # the directory is named now
  trap "rm -rf -- '$dir'" EXIT
  STATE=$dir/state.json P=""
  # The connection name sizes nothing, and the instance it would name is not made yet.
  # shellcheck disable=SC2016 # jq's variables
  jq -n --argjson d "$LAYOUT_DEPLOYMENTS" --argjson sp "$SQL_PROXY" --arg fake "$fake" \
    '{database: "cloudsql", deployments: $d, github_fake: (if $fake == "" then null else {latency: $fake} end), stub_embed: {},
      sql_proxy: (if $sp == null then null else $sp + {connection_name: "example-project:any-region1:any"} end)}' >"$STATE" ||
    die "$CMD: writing the run's sizes failed"
  local standing=("${REQUESTS_UP[@]}")
  [ "$servers" != servers ] || standing+=("${REQUESTS_REPLAY[@]}")
  [ "$servers" != servers ] || [ -z "$fake" ] || standing+=("${REQUESTS_GITHUB_FAKE[@]}")
  n=$(dispatch_count)
  for m in "${standing[@]}" "${REQUESTS_PASSING[@]}"; do
    values=("NATS_CLAIM=${HUB_CLAIM_GI}Gi" "RUNNER_CPU=${OPT[runner-cpu]:-$RUNNER_CPU_DEFAULT}" "RUNNER_MEMORY=${OPT[runner-memory]:-$RUNNER_MEMORY_DEFAULT}"
      "LISTENER_CPU=${OPT[listener-cpu]:-$LISTENER_CPU_DEFAULT}" "LISTENER_MEMORY=${OPT[listener-memory]:-$LISTENER_MEMORY_DEFAULT}"
      "RESTORE_EPHEMERAL=$RESTORE_EPHEMERAL" DISPATCH_LISTENER_REPLICAS=0)
    case $m in
      dispatch)
        for ((i = 0; i < n; i++)); do
          # shellcheck disable=SC2016 # $i is jq's variable
          text=$(sql_proxy_values servers && deployments_jq 'deployments[$i] | "DISPATCH_REPLICAS=\(.replicas)", dispatch_values' --argjson i "$i") || die "$CMD: reading the run's Dispatch Deployment $i failed"
          mapfile -t values <<<"$text"
          run_requests_of "$m" "${values[@]}" || exit 1
        done
        ;;
      runner)
        text=$(sql_proxy_values driver) || die "$CMD: reading the run's Auth Proxy failed"
        [ -z "$text" ] || mapfile -t -O "${#values[@]}" values <<<"$text"
        run_requests_of "$m" "${values[@]}" || exit 1
        ;;
      *) run_requests_of "$m" "${values[@]}" || exit 1 ;;
    esac
  done >"$dir/docs.jsonl" || die "$CMD: reading the requests of the run's manifests failed (above)"
  # shellcheck disable=SC2016 # jq's variables
  jq -cs --arg servers "$servers" --arg jc "$RUNJOB_CPU_REQUEST" --arg jm "$RUNJOB_MEM_REQUEST" --arg je "$RUNJOB_EPHEMERAL" '
    def raised: .cpu = ([.cpu, 0.5] | max) | .memory = ([.memory, 536870912] | max);
    def sum(f): map(f) | add // 0;
    ($servers == "servers") as $up
    | 2 as $jobs
    | {cpu: ($jobs * ($jc | rtrimstr("m") | tonumber / 1000)), memory: ($jobs * ($jm | rtrimstr("Mi") | tonumber * 1048576)), ephemeral: ($jobs * ($je | rtrimstr("Gi") | tonumber * 1073741824))} as $job
    | [.[] | select(.kind != "Service") | raised
        | if .manifest == "listener" or .manifest == "dispatch-listener" then .replicas = (if $up then 1 else 0 end) elif .manifest == "dispatch" and ($up | not) then .replicas = 0 else . end] as $work
    | [$work[] | select($up and .manifest == "dispatch")] as $rolled
    | {"requests.cpu": ($job.cpu + ($work | sum(.cpu * .replicas)) + ($rolled | map(.cpu) | max // 0)),
       "requests.memory": ($job.memory + ($work | sum(.memory * .replicas)) + ($rolled | map(.memory) | max // 0)),
       "requests.ephemeral-storage": ($job.ephemeral + ($work | sum(.ephemeral * .replicas)) + ($rolled | map(.ephemeral) | max // 0)),
       "requests.storage": ($work | sum(.storage * .replicas)), persistentvolumeclaims: ($work | sum(.claims * .replicas)),
       pods: ($jobs + ($work | sum(.replicas)) + (if $up then 1 else 0 end)), services: ([.[] | select(.kind == "Service") | .name] | unique | length)}
    | .["requests.cpu"] |= (. * 1000 | round / 1000)' "$dir/docs.jsonl" || die "$CMD: adding up the run's requests failed"
}

run_requests_of() {
  local name=$1 doc
  shift
  doc=$(RENDER_REQUESTS=1 render_manifest "$MANIFESTS/$name.yaml" "$@") && doc=$(awk "$REQUESTS_AWK" <<<"$doc") ||
    die "$CMD: manifests/$name.yaml gives no requests that can be read (above)"
  jq -c --arg m "$name" '. + {manifest: $m}' <<<"$doc"
}

cmd_derive() {
  scratch_shape_split "$@"
  flag_differs_split ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  local up_flags=" $UP_VALUE_FLAGS "
  parse "${up_flags/ mix / } prepared instance-part delete-after tool-configmap tool-key scratch-sql-image shapes prepare-record search-index-fix public-projects production-flags" "$UP_BOOLEAN_FLAGS print-requests" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  if [ -n "${OPT[print-requests]:-}" ]; then
    HUB_CLAIM_GI=$HUB_CLAIM_FLOOR_GI SQL_PROXY=null
    run_requests no-servers
    return 0
  fi
  local prepared=${OPT[prepared]:-} part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-}
  scratch_target_opts derive
  scratch_tool_opts derive
  production_flags_opts derive optional
  scratch_clone_opts derive "$prepared" "$part" "$delete_after"
  [[ ${OPT[shapes]:-} =~ ^[a-z0-9][-a-z0-9]*(,[a-z0-9][-a-z0-9]*)*$ ]] ||
    die "derive: --shapes NAME[,NAME...] is required: the shapes the derived copy serves, each of lower-case letters, digits and '-', which derive.json records for the campaign's move route"
  [ -z "$(tr , '\n' <<<"${OPT[shapes]}" | sort | uniq -d)" ] || die "derive: --shapes '${OPT[shapes]}' names a shape twice"
  search_index_rule derive
  jq -e '.seed != null' "${OPT[prepare-record]:-/dev/null}" >/dev/null 2>&1 || public_projects_check derive "${OPT[public-projects]:-}"
  scratch_free derive
  HUB_CLAIM_GI=$HUB_CLAIM_FLOOR_GI HUB_CLAIM_WHY="; derive replays no load, so each hub claim is the floor"
  scratch_up_check
  RUN="" RUN_TAKEN="" SCRATCH_KEPT="" SCRATCH_KEPT_UNTIL=$delete_after SCRATCH_KEPT_WHAT="the copy derived from $prepared"
  trap scratch_kept_exit EXIT
  exit_on_signal
  derive_run "$prepared" "$part" "$delete_after"
}

derive_run() {
  local prepared=$1 part=$2 delete_after=$3 name started
  SCRATCH_STEPS='[]'
  started=$(utc_ms)
  scratch_clone "$prepared" "$part" "$delete_after"
  name=$SCRATCH_SQL_NAME SCRATCH_KEPT=$SCRATCH_SQL_NAME
  scratch_step clone "$started"
  if ((${#SHAPE_ARGS[@]} > 0)); then
    started=$(utc_ms)
    # A move that fails costs the clone and the hours of the runs that wait for it.
    SCRATCH_SET_TRIES=12 SCRATCH_TRY_SECONDS=3600 scratch_set "$name" "${SHAPE_ARGS[@]}"
    scratch_step set "$started"
  fi
  scratch_log_flags "$name"
  scratch_insights "$name" off
  started=$(utc_ms)
  scratch_up "$name"
  scratch_step up "$started"
  derive_snapshot "$prepared"
  reuse_check_complete "$DERIVE_COPY_ID" derive
  [ -z "$PRODUCTION_FLAGS_FILE" ] || scratch_settings
  scratch_freeze
  derive_indexes_check "$prepared"
  derive_ship "$prepared"
  down_run
  RUN_TAKEN=""
}

derive_snapshot() {
  local log=$RUN_DIR/logs/derive-snapshot.log rc=0
  sql_pod_up "derive: the dump's snapshot"
  DERIVE_SNAPSHOT=$(sql_pod_psql 600 dispatch -c "select record->>'snapshot_time' from loadtest_restore.source" 2>>"$log") || rc=$?
  ((rc != 0)) || DERIVE_COPY_ID=$(sql_pod_psql 600 dispatch -c "select copy_id from public.loadtest_copy_progress where step = 'census'" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [[ $DERIVE_SNAPSHOT =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T ]] ||
    die "derive: reading the dump's snapshot from the clone's loadtest_restore.source ended with $rc ('$DERIVE_SNAPSHOT'); $log says why"
  [ -n "$DERIVE_COPY_ID" ] || die "derive: the clone's public.loadtest_copy_progress holds no census, so $1 is no copy that a shape run could start"
}

# derive_indexes_check PREPARED: derive.json lets the runs clone the copy, so a move that lost an index ends before it is
# written. An index can shrink between the two readings by itself, so the sizes are only shown.
derive_indexes_check() {
  local before said=()
  before=$(jq -c '.indexes // empty' "${OPT[prepare-record]:-/dev/null}") || die "derive: reading the indexes of $1 from its prepare.json failed"
  [ -n "$before" ] || {
    note "derive: no prepare.json gives the indexes of $1, so the clone's are compared with nothing"
    return 0
  }
  # shellcheck disable=SC2016
  mapfile -t said < <(jq -rn --slurpfile b <(printf '%s\n' "$before") --slurpfile a <(printf '%s\n' "$SCRATCH_INDEXES") '
    def named($what): if . == [] then empty else "\($what) \(join(", "))" end;
    $b[0] as $b | $a[0] as $a
    | "the clone has \($a.count) indexes, \($a.valid) of them valid, in \($a.bytes) bytes; its source had \($b.count), \($b.valid) valid, in \($b.bytes) bytes",
      (select($a.count != $b.count or $a.valid < $b.valid)
        | [($b.names - $a.names | named("missing:")), ($a.names - $b.names | named("only in the clone:")), ($a.invalid - $b.invalid | named("not valid:"))] | join("; "))')
  ((${#said[@]} > 0)) || die "derive: comparing the clone's indexes with those of $1 failed"
  note "derive: ${said[0]}"
  ((${#said[@]} == 1)) || die "derive: the clone's indexes are not those of $1, so derive.json is not written and no run clones it: ${said[1]}"
}

derive_ship() {
  # shellcheck disable=SC2016
  jq -n --arg p "$1" --slurpfile i "$RUN_DIR/instance.json" --argjson steps "$SCRATCH_STEPS" --argjson z "$SCRATCH_SIZE" \
    --slurpfile ix <(printf '%s\n' "$SCRATCH_INDEXES") \
    --arg d "$DERIVE_SNAPSHOT" --arg fz "$SCRATCH_FROZEN_AT" --arg sh "${OPT[shapes]}" --argjson set "$SCRATCH_SETTINGS" \
    '{prepared: $p, instance: $i[0], steps: $steps, database_size_bytes: $z, indexes: $ix[0], dump_snapshot: $d,
      finished_at: ([$steps[] | select(.step == "checkpoint")] | last | .ended_at), frozen_at: $fz, disk_type: $i[0].dataDiskType,
      shapes: ($sh | split(",")), settings: $set}' \
    >"$RUN_DIR/derive.json" || die "derive: writing $RUN_DIR/derive.json failed"
  runner_exec mkdir -p /work/steps/derive || die "derive: mkdir /work/steps/derive in the runner failed"
  runner_put "$RUN_DIR/instance.json" /work/steps/derive/instance.json
  runner_put "$RUN_DIR/derive.json" /work/steps/derive/derive.json
  note "derive: writing instance.json and derive.json to the Job's log (loadgen job-files)"
  step_job_files derive instance.json derive.json
}

neighbour_conns_opt() {
  REPLAY_NEIGHBOUR_CONNS=${OPT[neighbour-conns]:-$NEIGHBOUR_CONNS_DEFAULT}
  [[ $REPLAY_NEIGHBOUR_CONNS =~ ^[1-9][0-9]{0,3}$ ]] ||
    die "$CMD: --neighbour-conns '$REPLAY_NEIGHBOUR_CONNS' is not a whole number above 0: the neighbour load's connections to each test-owned database"
}

cmd_calibrate() {
  local up_flags=" $UP_VALUE_FLAGS " part delete_after tier warmup args=() flags=()
  while [ $# -gt 0 ]; do
    case $1 in
      --flag)
        [ $# -ge 2 ] || die "calibrate: --flag needs a value"
        [[ $2 != track_io_timing=* ]] || die "calibrate: --flag $2: calibrate sets track_io_timing on by itself"
        flags+=("$1" "$2")
        shift 2
        ;;
      *)
        args+=("$1")
        shift
        ;;
    esac
  done
  flag_differs_split ${args[@]+"${args[@]}"}
  parse "${up_flags/ mix / } instance-part delete-after tier tool-configmap tool-key scratch-sql-image neighbour-profile neighbour-schema profile-wait warmup neighbour-conns $SQL_PROXY_FLAGS $PRODUCTION_FLAGS" \
    "$UP_BOOLEAN_FLAGS keep-instance no-trial" ${REST_ARGS[@]+"${REST_ARGS[@]}"}
  positional 0 "no positional arguments"
  part=${OPT[instance-part]:-} delete_after=${OPT[delete-after]:-} tier=${OPT[tier]:-}
  scratch_target_opts calibrate
  scratch_tool_opts calibrate
  production_flags_opts calibrate
  sql_proxy_opts calibrate
  [ -n "${OPT[neighbour-profile]:-}" ] ||
    die "calibrate: --neighbour-profile FILE is required: the profile loadgen neighbour-profile wrote, which loadgen neighbour-seed makes the neighbour databases from and the first trial runs"
  neighbour_seed_files
  [ -n "$tier" ] || die "calibrate: --tier TIER is required: the tier of production's series the load is measured on,$CALIBRATE_TIERS"
  [[ $CALIBRATE_TIERS == *" $tier "* ]] ||
    die "calibrate: --tier '$tier' is not one of production's series (32, 48, 64 or 96 vCPUs at 6,656 MiB each):$CALIBRATE_TIERS"
  [ -n "$part" ] ||
    die "calibrate: --instance-part PART is required: the part of the new scratch instance's name, which the tool completes as $SCRATCH_PREFIX<PART>-<6 random characters>"
  [ -n "$delete_after" ] ||
    die "calibrate: --delete-after <time> is required: when the deployment's sweeper deletes the instance (UTC YYYY-MM-DDTHH:MM:SSZ, at most $SCRATCH_DELETE_AFTER_MAX_HOURS hours ahead)"
  if [ -n "${OPT[no-trial]:-}" ]; then
    [ -z "${OPT[profile-wait]:-}" ] || die "calibrate: --no-trial runs the hour at once, so no pause waits for a profile: give no --profile-wait"
  else
    [ -n "${OPT[profile-wait]:-}" ] ||
      die "calibrate: --profile-wait D is required: the longest each pause after a trial waits for the profile, or the stop, that the issue pod hands in"
    valid duration "${OPT[profile-wait]}" || die "calibrate: --profile-wait '${OPT[profile-wait]}' is not a whole number of s, m or h"
    CALIBRATE_PROFILE_WAIT_S=$(duration_seconds "${OPT[profile-wait]}")
  fi
  warmup=${OPT[warmup]:-${SHAPE_WARMUP_MIN_SECONDS}s}
  valid duration "$warmup" || die "calibrate: --warmup '$warmup' is not a whole number of s, m or h: each drive's warm-up before its measured minutes"
  CALIBRATE_WARMUP_S=$(duration_seconds "$warmup")
  [ -n "${OPT[no-trial]:-}" ] || calibrate_trial_window "--neighbour-profile '${OPT[neighbour-profile]}'" "${OPT[neighbour-profile]}"
  CALIBRATE_DURATION_S=$((CALIBRATE_WARMUP_S + FULL_MINUTE_SECONDS + 3600 + NEIGHBOUR_AFTER_SECONDS))
  CALIBRATE_PROFILE=$CALIBRATE_DIR/neighbour-profile.json CALIBRATE_TRIAL_PROFILES=() CALIBRATE_WHOLE_SHA256="" CALIBRATE_STOP=/dev/null
  neighbour_conns_opt
  calibrate_disk
  CALIBRATE_SHAPE=(--tier "$tier" --edition ENTERPRISE --zonal --storage-type PD_SSD --storage-gb "$CALIBRATE_STORAGE_GB" --flag track_io_timing=on ${flags[@]+"${flags[@]}"})
  scratch_sql_check calibrate create "$part" "$delete_after" "${CALIBRATE_SHAPE[@]}"
  scratch_free calibrate
  OPT[db-empty]=1
  HUB_CLAIM_GI=$HUB_CLAIM_FLOOR_GI HUB_CLAIM_WHY="; calibrate replays no load, so each hub claim is the floor"
  scratch_up_check
  RUN="" RUN_TAKEN="" SCRATCH_DELETE="" SCRATCH_DELETE_WHAT="the instance" SCRATCH_DELETE_AFTER=$delete_after
  trap scratch_delete_exit EXIT
  exit_on_signal
  calibrate_run "$part" "$delete_after" "$tier"
}

calibrate_profile_text() {
  case $1 in
    *.gz) gzip -dc -- "$1" ;;
    *) cat -- "$1" ;;
  esac
}

calibrate_window_of() {
  local window
  window=$(calibrate_profile_text "$1" 2>/dev/null | jq -r '.trial_window | "\(.start_minute) \(.minutes)"' 2>/dev/null) && [[ $window =~ ^([0-9]|[1-5][0-9])\ ([1-9]|[1-5][0-9]|60)$ ]] ||
    return 1
  printf '%s\n' "$window"
}

calibrate_trial_window() {
  local what=$1 file=$2 window
  window=$(calibrate_window_of "$file") ||
    die "calibrate: $what names no trial_window, the minutes of the hour that the trial runs: make it again with loadgen neighbour-profile"
  read -r CALIBRATE_TRIAL_START CALIBRATE_TRIAL_MINUTES <<<"$window"
  CALIBRATE_TRIAL_DURATION_S=$((CALIBRATE_WARMUP_S + FULL_MINUTE_SECONDS + 60 * CALIBRATE_TRIAL_MINUTES + NEIGHBOUR_AFTER_SECONDS))
}

calibrate_disk() {
  CALIBRATE_RELATIONS_BYTES=$(calibrate_profile_text "${OPT[neighbour-profile]}" | jq -r '[.databases[]?.relations[]?.bytes // 0] | add // 0') &&
    [[ $CALIBRATE_RELATIONS_BYTES =~ ^[0-9]+$ ]] ||
    die "calibrate: --neighbour-profile '${OPT[neighbour-profile]}' is no profile loadgen neighbour-profile wrote: its relations' bytes do not read as a whole number"
  ((CALIBRATE_RELATIONS_BYTES > 0)) ||
    die "calibrate: --neighbour-profile '${OPT[neighbour-profile]}' holds no relation's size, so no disk can be sized for the neighbour databases"
  CALIBRATE_STORAGE_GB=$(awk -v b="$CALIBRATE_RELATIONS_BYTES" -v f="$PG_CLAIM_FILL" 'BEGIN { v = b / f / 1073741824; c = int(v); if (c < v) c++; printf "%d", c }')
}

calibrate_run() {
  local part=$1 delete_after=$2 tier=$3 name started files=()
  SCRATCH_STEPS='[]'
  started=$(utc_ms)
  scratch_sql_run create "$part" "$delete_after" "${CALIBRATE_SHAPE[@]}"
  name=$SCRATCH_SQL_NAME SCRATCH_DELETE=$SCRATCH_SQL_NAME
  scratch_sql_run set "$name" --insights
  scratch_track_io "$name"
  scratch_insights "$name" on
  scratch_step create "$started"
  started=$(utc_ms)
  scratch_up "$name"
  scratch_step up "$started"
  started=$(utc_ms)
  copy_guard calibrate ", so nothing opened the instance; its message is above" postgres "-check-target -restore-create"
  scratch_step guard "$started"
  calibrate_statements
  runner_exec mkdir -p "$CALIBRATE_DIR" || die "calibrate: mkdir $CALIBRATE_DIR in the runner failed"
  neighbour_seed "$name" postgres "$CALIBRATE_DIR"
  runner_put "$RUN_DIR/instance.json" "$CALIBRATE_DIR/instance.json"
  if [ -n "${OPT[no-trial]:-}" ]; then
    CALIBRATE_WHOLE_SHA256=$(calibrate_profile_text "${OPT[neighbour-profile]}" | sha256sum | cut -d' ' -f1)
    files=(instance.json neighbour-seed.json)
  else
    calibrate_trials "$name" "$tier"
  fi
  calibrate_drive whole "$CALIBRATE_PROFILE" neighbour.json "$CALIBRATE_DURATION_S"
  calibrate_ship "$name" "$tier" ${files[@]+"${files[@]}"} neighbour.json
  down_run
  RUN_TAKEN=""
  [ -z "${OPT[keep-instance]:-}" ] || return 0
  scratch_sql_run delete "$name"
  SCRATCH_DELETE=""
}

calibrate_statements() {
  local log=$RUN_DIR/logs/calibrate-statements.log started raw="" rc=0
  started=$(utc_ms)
  sql_pod_up "calibrate: pg_stat_statements"
  sql_pod_psql 600 postgres -c 'create extension if not exists pg_stat_statements' >>"$log" 2>&1 && raw=$(sql_pod_psql 600 postgres -c "$SCRATCH_RAW_SETTINGS_SQL" 2>>"$log") || rc=$?
  restore_delete
  ((rc == 0)) && [ -n "$raw" ] ||
    die "calibrate: create extension pg_stat_statements on postgres, or the read of its settings, ended with $rc; $log says why: $(tail -n 3 -- "$log" | tr '\n' ' ')"
  scratch_flags "$raw"
  scratch_step pg-stat-statements "$started"
}

calibrate_trials() {
  local name=$1 tier=$2 n=1 kind=trial file=${OPT[neighbour-profile]} ran files=(instance.json neighbour-seed.json)
  while [ -z "$CALIBRATE_WHOLE_SHA256" ]; do
    ran=$(calibrate_profile_text "$file" | sha256sum | cut -d' ' -f1)
    CALIBRATE_TRIAL_PROFILES+=("$ran")
    calibrate_drive "$kind" "$CALIBRATE_PROFILE" "neighbour-$kind.json" "$CALIBRATE_TRIAL_DURATION_S" "-start-minute $CALIBRATE_TRIAL_START -minutes $CALIBRATE_TRIAL_MINUTES"
    files+=("neighbour-$kind.json")
    note "calibrate: writing ${files[*]} to the Job's log (loadgen job-files)"
    step_job_files calibrate "${files[@]}"
    n=$((n + 1)) kind=trial-$n files=()
    file=$RUN_DIR/neighbour-profile-$n.json CALIBRATE_PROFILE=$CALIBRATE_DIR/neighbour-profile-$n.json
    calibrate_profile_wait "$name" "$tier" "$file" "$ran"
  done
}

calibrate_drive() {
  local kind=$1 profile=$2 out=$3 duration=$4 minutes=${5:-} job=calibrate-$1 login="" started rc proxy=""
  [ "$SQL_PROXY" = null ] || { login=${SQL_PROXY_DSN[*]}$'\n'; proxy=" -sql-proxy"; }
  note "calibrate: driving the neighbour load ($kind) alone on the instance (loadgen neighbour-drive${minutes:+ $minutes} -full-minute -warmup ${CALIBRATE_WARMUP_S}s -duration ${duration}s -conns $REPLAY_NEIGHBOUR_CONNS) into $out"
  started=$(utc_ms)
  # shellcheck disable=SC2016
  runner_start "$job" sh -c "$(printf '# %s\nDSN_DBNAME=postgres\n%s%s\n/work/loadgen neighbour-drive -dsn-file "$f" -profile %s%s -full-minute -warmup %ss -duration %ss -conns %s%s -out %s\n' \
    "$job" "$login" "$COPY_DSN_ENV_PREFIX" "$profile" "${minutes:+ $minutes}" "$CALIBRATE_WARMUP_S" "$duration" "$REPLAY_NEIGHBOUR_CONNS" "$proxy" "$CALIBRATE_DIR/$out")" sh
  rc=$(runner_wait "$job" $((duration + RUNNER_RUN_SLACK_SECONDS)))
  [ "$rc" = 0 ] || die "calibrate: loadgen neighbour-drive ($kind) ended with $rc; see $RUN_DIR/logs/$job.log"
  if [ "$SQL_PROXY" != null ]; then
    local samples=${out%.json}-cgroup.jsonl
    : >"$RUN_DIR/$samples"
    if [ -f "$RUN_DIR/cgroup.jsonl" ]; then
      jq -c 'select(.role == "runner-sql-proxy")' "$RUN_DIR/cgroup.jsonl" >"$RUN_DIR/$samples" ||
        die "calibrate: reading the Auth Proxy samples failed"
    fi
    runner_put "$RUN_DIR/$samples" "$CALIBRATE_DIR/$samples"
    step_job_files calibrate "$samples"
  fi
  scratch_step "drive-$kind" "$started"
}

# calibrate_refused FILE RAN_SHA256: prints why the run cannot take the handed-in FILE, and fails where it can.
calibrate_refused() {
  local file=$1 ran=$2 from
  jq -e 'type == "object"' "$file" >/dev/null 2>&1 || { echo "it does not read as a JSON object"; return; }
  [ -z "$(jq -r '.stop // ""' "$file")" ] || return 1
  [ "$(sha256_of "$file")" != "$ran" ] || return 1
  from=$(jq -r '(.setting.trials[-1].profile_sha256)? // ""' "$file")
  [ "$from" = "$ran" ] ||
    { echo "it is not made from this run's last trial: the last trial of its setting ran the profile ${from:-none}, not $ran, which this run's last trial ran"; return; }
  jq -e '(.databases | length) > 0' "$file" >/dev/null || { echo "it is no profile: it holds no database"; return; }
  calibrate_window_of "$file" >/dev/null || { echo "it names no trial_window, the minutes of the hour that the trial runs: make it again with loadgen neighbour-profile"; return; }
  return 1
}

calibrate_profile_wait() {
  local name=$1 tier=$2 file=$3 ran=$4 handed=$CALIBRATE_DIR/profile.json started start left=$CALIBRATE_PROFILE_WAIT_S nap sha why ended stop
  started=$(utc_ms) start=$(hold_at "$(now)")
  runner_exec rm -f -- "$handed" || die "calibrate: removing an earlier $handed from the runner failed"
  printf 'calibrate %s\n' "$start" >"$RUN_DIR/calibrate-paused" || die "calibrate: writing $RUN_DIR/calibrate-paused failed"
  runner_put "$RUN_DIR/calibrate-paused" "$CALIBRATE_DIR/paused"
  note "calibrate: paused after the trial at $start, for at most ${OPT[profile-wait]}, until a profile, which holds the reads set for each minute, or a stop is in the runner: the profile that the trial ran (sha256 $ran), handed in again, starts the hour, and another one made from that trial runs the trial again: kubectl -n $NS cp <file> $RUNNER_POD:$handed.part -c runner, then kubectl -n $NS exec $RUNNER_POD -c runner -- mv $handed.part $handed"
  while :; do
    until kube_read exec "$RUNNER_POD" -c runner -- test -e "$handed" 2>/dev/null; do
      ((left > 0)) || die "calibrate: no profile and no stop that the run can take reached $handed within ${OPT[profile-wait]}, so the hour did not run"
      if ended=$(runner_ended); then die "calibrate: the runner pod $RUNNER_POD ended ($ended) while it waited for the profile, so the hour did not run"; fi
      nap=$((left < SHAPE_PAUSE_POLL_SECONDS ? left : SHAPE_PAUSE_POLL_SECONDS))
      sleep "$nap"
      left=$((left - nap))
    done
    runner_exec mv -- "$handed" "$CALIBRATE_PROFILE" || die "calibrate: moving $handed to $CALIBRATE_PROFILE in the runner failed"
    kube_read exec "$RUNNER_POD" -c runner -- cat "$CALIBRATE_PROFILE" >"$file" || die "calibrate: reading $CALIBRATE_PROFILE from the runner failed"
    why=$(calibrate_refused "$file" "$ran") || break
    note "calibrate: $handed is not taken, and the run waits for another: $why"
  done
  stop=$(jq -r '.stop // ""' "$file")
  if [ -n "$stop" ]; then
    scratch_step profile-wait "$started"
    calibrate_stop "$name" "$tier" "$file" "$stop"
  fi
  sha=$(sha256_of "$file")
  if [ "$sha" = "$ran" ]; then
    CALIBRATE_WHOLE_SHA256=$sha
    note "calibrate: the profile that the trial ran is handed in again (sha256 $sha), so the hour runs on it"
  else
    calibrate_trial_window "$handed" "$file"
    note "calibrate: another profile made from the trial is handed in (sha256 $sha), so the trial runs again on it"
  fi
  runner_exec rm -f -- "$CALIBRATE_DIR/paused" || die "calibrate: removing $CALIBRATE_DIR/paused from the runner failed"
  scratch_step profile-wait "$started"
}

calibrate_stop() {
  local line
  # shellcheck disable=SC2016
  jq -r 'def r: (. // 0) * 1000 | round / 1000; .setting.databases[]? | "\(.name): its reads cost \(.reads_cost | r) times the multiple of production'"'"'s, their number is \(.reads_calls | r) times it, and its CPU is \(.cpu_of_target | r) of its target"' "$3" |
    while IFS= read -r line; do note "calibrate: $line"; done
  CALIBRATE_STOP=$3
  calibrate_ship "$1" "$2"
  die "calibrate: the calibration stops before its hour: $4"
}

calibrate_ship() {
  local name=$1 tier=$2
  shift 2
  # shellcheck disable=SC2016
  jq -n --arg i "$name" --arg t "$tier" --argjson b "$CALIBRATE_RELATIONS_BYTES" --argjson g "$CALIBRATE_STORAGE_GB" --argjson tio "$SCRATCH_TRACK_IO" --argjson fl "$SCRATCH_FLAGS" --argjson pf "$SCRATCH_PRODUCTION_FLAGS" \
    --argjson w "$CALIBRATE_WARMUP_S" --argjson ts "${CALIBRATE_TRIAL_START:-null}" --argjson tm "${CALIBRATE_TRIAL_MINUTES:-null}" --argjson td "${CALIBRATE_TRIAL_DURATION_S:-null}" --argjson d "$CALIBRATE_DURATION_S" \
    --argjson c "$REPLAY_NEIGHBOUR_CONNS" --argjson pw "${CALIBRATE_PROFILE_WAIT_S:-null}" --slurpfile stop "$CALIBRATE_STOP" \
    --arg ws "$CALIBRATE_WHOLE_SHA256" --argjson steps "$SCRATCH_STEPS" --argjson sp "$(sql_proxy_record)" \
    '{instance: $i, tier: $t, relations_bytes: $b, storage_gb: $g, track_io_flag: $tio, flags: $fl, production_flags: $pf, warmup_s: $w, trial_start_minute: $ts, trial_minutes: $tm, trial_duration_s: $td, duration_s: $d, conns: $c,
      profile_wait_s: $pw, trial_profiles_sha256: $ARGS.positional, whole_profile_sha256: (if $ws == "" then null else $ws end),
      stop: (if $stop == [] then null else {reason: $stop[0].stop, setting: $stop[0].setting} end), steps: $steps, sql_proxy: $sp}' \
    --args ${CALIBRATE_TRIAL_PROFILES[@]+"${CALIBRATE_TRIAL_PROFILES[@]}"} >"$RUN_DIR/calibrate.json" ||
    die "calibrate: writing $RUN_DIR/calibrate.json failed"
  runner_put "$RUN_DIR/calibrate.json" "$CALIBRATE_DIR/calibrate.json"
  note "calibrate: writing ${*:+$* and }calibrate.json to the Job's log (loadgen job-files)"
  step_job_files calibrate "$@" calibrate.json
}
