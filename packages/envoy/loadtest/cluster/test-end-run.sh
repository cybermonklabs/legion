# shellcheck shell=bash disable=SC2154 # sourced by cluster.test.sh, whose helpers and variables it uses

# end_run_store FILE: a namespace's objects as one JSON List, and the kube of cluster.sh over it:
# get and delete by TYPE/NAME, by kind and label selector (k=v, k!=v, !k), a StatefulSet's or
# Deployment's pods apart; one object asked for by its name is answered bare, more as a List, as
# kubectl answers them. Each delete is a line of FILE.deletes: the fake's clock, then its names.
# FAKE_JOB_LINGERS=N: a Job deleted by name is still there for N more reads of it; FILE.early holds
# each object deleted while it is.
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
readonly end_run_store='now() { printf %s "$(<"$FAKE_DIR/clock")"; }
kube() {
  local verb=$1 sel="" names=() kinds="" out="" a gone lingers=${FAKE_JOB_LINGERS:-0}
  shift
  while (($# > 0)); do
    case $1 in
      -l) sel=$2; shift ;;
      -o) out=$2; shift ;;
      --*) ;;
      */*) names+=("$1") ;;
      *) kinds=$1 ;;
    esac
    shift
  done
  if [ "$verb" = get ] && [ -e "$STORE.ending" ] && [[ " ${names[*]} " == *" $(cat "$STORE.ending") "* ]]; then
    echo x >>"$STORE.reads"
    if (($(wc -l <"$STORE.reads") > lingers)); then
      jq --arg n "$(cat "$STORE.ending")" ".items |= map(select(\"job/\" + .metadata.name != \$n or .kind != \"Job\"))" "$STORE" >"$STORE.new" && mv "$STORE.new" "$STORE"
      rm -f "$STORE.ending"
    fi
  fi
  got=$(jq -c --arg sel "$sel" --arg kinds "$kinds" "def one: ascii_downcase | rtrimstr(\"s\");
    def held(\$l; \$s): if (\$s | startswith(\"!\")) then (\$l | has(\$s[1:]) | not)
      elif (\$s | contains(\"!=\")) then (\$s | split(\"!=\")) as \$p | \$l[\$p[0]] != \$p[1]
      else (\$s | split(\"=\")) as \$p | \$l[\$p[0]] == \$p[1] end;
    (\$kinds | split(\",\") | map(one)) as \$k | [.items[] | (.metadata.labels // {}) as \$l
      | select(if \$kinds == \"\" then (((.kind | one) + \"/\" + .metadata.name) as \$n | \$ARGS.positional | index(\$n) != null)
        else ((.kind | one) as \$o | \$k | index(\$o) != null) and (\$sel == \"\" or all(\$sel | split(\",\")[]; . as \$s | held(\$l; \$s))) end)]" \
    "$STORE" --args ${names[@]+"${names[@]}"}) || return 1
  if [ "$verb" = delete ]; then
    gone=$(jq -r "map((.kind | ascii_downcase) + \"/\" + .metadata.name) | join(\" \")" <<<"$got")
    [ -z "$gone" ] || printf "%s %s\n" "$(now)" "$gone" >>"$STORE.deletes"
    [ -z "$gone" ] || [ ! -e "$STORE.ending" ] || printf "%s\n" "$gone" >>"$STORE.early"
    if [[ $gone == job/* ]] && ((lingers > 0)) && ((${#names[@]} == 1)); then printf %s "$gone" >"$STORE.ending"; return 0; fi
    jq --argjson g "$got" ".items |= map(select(. as \$i | \$g | index(\$i) == null)
      | select(.metadata.ownerReferences // [] | all(.[]; . as \$o | \$g | any(.[]; .kind == \$o.kind and .metadata.name == \$o.name) | not)))" "$STORE" >"$STORE.new" && mv "$STORE.new" "$STORE"
    return
  fi
  case $out in
    name) jq -r ".[] | (.kind | ascii_downcase) + \"/\" + .metadata.name" <<<"$got" ;;
    json) [ "$got" = "[]" ] || if ((${#names[@]} == 1)); then jq ".[0]" <<<"$got"; else jq "{kind: \"List\", items: .}" <<<"$got"; fi ;;
    *) jq -r ".[].metadata.name" <<<"$got" ;;
  esac
}
kube_read() { kube "$@"; }'

part_end_run() {

local run other_id=lt-20261229t010203-abcd root=$tmp/root-end-run store=$tmp/end-run.json objects others left at doc bad image stopped stop_at incluster keeps taken
reset_fake
export LOADTEST_CLUSTER_ROOT=$root
export "${dsn_sentinel_env[@]}"
LOADTEST_RUN_NAME=own7 run_cluster up "${up_args[@]}" --dispatch-commit "$commit_ok" "${cloudsql_args[@]}"
((RC == 0)) || fail "up of own7 exited $RC: $(cat "$tmp/out")"
run=$(jq -r .data.run "$fake/own7-lock.json")

# The run's objects as up rendered them, the claims that the cluster makes from the hub's template,
# and the runner Job and its pod; beside them another run whose name begins with this one's, the
# run's recall evidence, the campaign's record and the run-job Job itself.
objects=$(PATH=$real_path python3 - "$fake/named.yaml" "$run" <<'PY'
import json, sys, yaml
run = sys.argv[2]
made, seen = [], set()
for d in yaml.safe_load_all(open(sys.argv[1])):
    for o in (d["items"] if d and d.get("kind") == "List" else [d] if d else []):
        key = (o["kind"], o["metadata"]["name"])
        if key in seen:
            continue
        seen.add(key)
        made.append({"kind": o["kind"], "metadata": {"name": key[1], "labels": o["metadata"].get("labels", {})}})
        spec = o.get("spec") or {}
        for c in spec.get("volumeClaimTemplates") or []:
            for n in range(spec.get("replicas", 1)):
                made.append({"kind": "PersistentVolumeClaim", "metadata": {"name": "%s-%s-%d" % (c["metadata"]["name"], key[1], n),
                    "labels": c["metadata"].get("labels", {})}})
        for v in (spec.get("template", {}).get("spec") or {}).get("volumes") or []:
            for n in range(spec.get("replicas", 1) if "ephemeral" in v else 0):
                made.append({"kind": "PersistentVolumeClaim", "metadata": {"name": "%s-%d-%s" % (key[1], n, v["name"]),
                    "labels": v["ephemeral"]["volumeClaimTemplate"]["metadata"].get("labels", {})}})
        if o["kind"] in ("Deployment", "StatefulSet", "Job"):
            made.append({"kind": "Pod", "metadata": {"name": key[1] + "-x7k2p", "labels": spec["template"]["metadata"].get("labels", {})}})
print(json.dumps(made))
PY
) || fail "the run's rendered objects do not parse"
for want in Deployment/own7-dispatch StatefulSet/own7-nats PersistentVolumeClaim/own7-nats-js-own7-nats-2 ConfigMap/own7-dispatch-loadtest-lock Secret/own7-dispatch-credentials; do
  jq -e --arg w "$want" 'any(.[]; .kind + "/" + .metadata.name == $w)' <<<"$objects" >/dev/null || fail "the run's objects hold no $want: $(jq -c '[.[] | .kind + "/" + .metadata.name]' <<<"$objects")"
done
others=$(jq -c --arg run "$run" --arg other "$other_id" '[.[] | .metadata.name |= sub("^own7-"; "own7-b-") | .metadata.name |= sub("-own7-nats"; "-own7-b-nats") | .metadata.labels |= with_entries(if .value == $run then .value = $other else . end)]
  + [{kind: "PersistentVolumeClaim", metadata: {name: "own7-rc1-evidence", labels: {"dispatch-loadtest/run": $run, "dispatch-loadtest/role": "recall-evidence"}}},
     {kind: "PersistentVolumeClaim", metadata: {name: "campaign-records", labels: {"dispatch-loadtest/campaign": "c1"}}},
     {kind: "Secret", metadata: {name: "own7-files", labels: {"dispatch-loadtest/run": "own7"}}}]' <<<"$objects")
names() { jq -r '.items[] | .kind + "/" + .metadata.name' "$store" | sort; }
others_names=$(jq -r '.[] | .kind + "/" + .metadata.name' <<<"$others" | sort)
end_run() {
  local code=$1
  shift
  printf '%s\n' "$clock_start" >"$fake/clock"
  rm -f -- "$fake/sleep.log" "$store".*
  STORE=$store LOADTEST_CLUSTER_ROOT=$tmp/root-end-run-pod FAKE_FAST_SLEEP="60 10" run_cluster_override "$code" end-run --namespace "$ns" --job own7 "$@"
}
fill() { jq -n --argjson a "$1" --argjson b "$others" '{items: ($a + $b)}' >"$store"; }
at=$(date -u -d "@$((clock_start + 180))" +%Y-%m-%dT%H:%M:%SZ)

for bad in "--at 180|--at <time> is required, as RFC 3339" "|--at <time> is required, as RFC 3339"; do
  read -r -a args <<<"${bad%%|*}"
  fill "$objects"
  end_run "$end_run_store" ${args[@]+"${args[@]}"}
  { ((RC != 0)) && grep -qF -- "${bad#*|}" "$tmp/out" && [ ! -e "$store.deletes" ]; } || fail "end-run took '${bad%%|*}': exit $RC: $(cat "$tmp/out")"
done

fill "$objects"
end_run "$end_run_store" --at "$at"
((RC == 0)) || fail "end-run of a run whose Job is lost exited $RC: $(cat "$tmp/out")"
left=$(names)
[ "$left" = "$others_names" ] ||
  fail "end-run did not leave exactly what is not own7's: left of it $(comm -23 <(printf '%s\n' "$left") <(printf '%s\n' "$others_names") | tr '\n' ' '), deleted of others $(comm -13 <(printf '%s\n' "$left") <(printf '%s\n' "$others_names") | tr '\n' ' ')"
[ "$(awk '{ print $1 }' "$store.deletes" | sort -un | head -1)" = "$((clock_start + 180))" ] || fail "end-run deleted before its time: $(cut -c1-120 "$store.deletes")"
grep -qF "own7's run $run is still up at $at, its Job gone" "$tmp/out" || fail "end-run does not say what it found: $(cat "$tmp/out")"
pass "end-run deletes a lost run's Dispatch, listener, hub, claims, stand-ins, Secrets and lock at its fixed time and not before, and leaves another run whose name begins with this one's, the recall evidence and the campaign's records"

fill "$(jq -c '[.[] | select(.kind == "PersistentVolumeClaim" or .kind == "ConfigMap" or .kind == "Secret")]' <<<"$objects")"
end_run "$end_run_store" --at "$at"
{ ((RC == 0)) && [ "$(names)" = "$others_names" ]; } || fail "end-run left what a cut-off delete leaves (exit $RC): $(comm -23 <(names) <(printf '%s\n' "$others_names") | tr '\n' ' '): $(cat "$tmp/out")"
pass "end-run finishes a delete that was cut off before the claims, the ConfigMaps and the Secrets"

fill "$(jq -c '. + [{kind: "Job", metadata: {name: "own7", labels: {"dispatch-loadtest/run": "own7"}}, status: {}}]' <<<"$objects")"
FAKE_JOB_LINGERS=3 end_run "$end_run_store" --at "$at"
{ ((RC == 0)) && [ "$(names)" = "$others_names" ]; } || fail "end-run of a run whose Job still runs exited $RC: $(cat "$tmp/out")"
{ [ "$(sed -n 1p "$store.deletes")" = "$((clock_start + 180)) job/own7" ] && [ "$(wc -l <"$store.deletes")" -gt 1 ] && [ ! -e "$store.early" ]; } ||
  fail "end-run did not delete the Job first and wait for its end before the parts: deleted while it ended $(cat "$store.early" 2>/dev/null): $(cut -c1-120 "$store.deletes")"
pass "end-run deletes a Job that still runs at its time first, and the run's parts only once that Job is gone"

fill '[{"kind": "Job", "metadata": {"name": "own7", "labels": {"dispatch-loadtest/run": "own7"}}, "status": {"conditions": [{"type": "Complete", "status": "True"}]}}]'
end_run "$end_run_store" --at "$at"
{ ((RC == 0)) && [ ! -e "$store.deletes" ] && [ ! -e "$fake/sleep.log" ] && grep -qF 'own7 has ended (Complete) and nothing of its run is left' "$tmp/out"; } ||
  fail "end-run did not end at once, deleting nothing, after a run that cleared itself: exit $RC: $(cat "$tmp/out")"
pass "end-run ends before its time, deleting nothing, once the Job has ended and nothing of its run is left"

fill '[]'
end_run "$end_run_store" --at "$at"
{ ((RC == 0)) && [ ! -e "$store.deletes" ] && [ "$(grep -cx 60 "$fake/sleep.log")" = 3 ]; } ||
  fail "end-run did not wait until its time for a Job that it never saw: exit $RC, sleeps $(tr '\n' ' ' <"$fake/sleep.log"): $(cat "$tmp/out")"
pass "end-run started before its Job waits for it until its time"

fill "$(jq -c '. + [{kind: "Job", metadata: {name: "own7-scratch-sql-0a1b2c3d", labels: {"dispatch-loadtest/run": "own7", "dispatch-loadtest/role": "scratch-sql"}}},
  {kind: "Job", metadata: {name: "own7", labels: {"dispatch-loadtest/run": "own7"}}, status: {conditions: [{type: "Failed", status: "True"}]}}]' <<<'[]')"
end_run "$end_run_store" --at "$at"
{ ((RC == 0)) && [ "$(cat "$store.deletes")" = "$((clock_start + 180)) job/own7-scratch-sql-0a1b2c3d" ] && [ "$(names)" = "$(printf '%s\nJob/own7\n' "$others_names" | sort)" ]; } ||
  fail "end-run of a run lost while its instance was made did not wait and delete its tool Job at its time: exit $RC, deleted $(cat "$store.deletes" 2>/dev/null): $(cat "$tmp/out")"
pass "end-run of a run that is lost while its instance is made waits for its time and deletes the scratch tool's Job then"

STORE=$store LOADTEST_CLUSTER_ROOT=$tmp/root-end-run-pod CLUSTER_TEST_OVERRIDE='sleep() { touch "$STORE.napping"; command sleep 30; }' \
  bash "$tmp/cluster-override.sh" end-run --namespace "$ns" --job own7 --at "$(date -u -d "+1 hour" +%Y-%m-%dT%H:%M:%SZ)" >"$tmp/out" 2>&1 &
stopped=$!
until [ -e "$store.napping" ] || ! kill -0 "$stopped" 2>/dev/null; do "$real_sleep" 0.1; done
stop_at=$EPOCHSECONDS
kill -TERM "$stopped"
wait "$stopped" && RC=0 || RC=$?
{ ((RC == 143)) && ((EPOCHSECONDS - stop_at < 10)); } || fail "a stopped end-run pod ended $((EPOCHSECONDS - stop_at)) s after its stop with status $RC: $(cat "$tmp/out")"
pass "an end-run pod that is stopped, as an eviction does, ends at once, so its successor alone ends the run"

fill "$(jq -c '. + [{kind: "Service", metadata: {name: "own7-stray", labels: {}}}]' <<<"$objects")"
end_run "$end_run_store" --at "$at"
{ ((RC != 0)) && grep -qF 'carry no run label, so nothing deleted them: service/own7-stray' "$tmp/out"; } || fail "end-run passed over a part of the run without its label: exit $RC: $(cat "$tmp/out")"
pass "end-run fails, naming it, where a part named as the run's carries no run label"

incluster=$(jq -c --arg run "$run" '[.[] | .metadata.name |= (sub("^own7-"; "") | sub("-own7-nats"; "-nats"))]
  + [{kind: "StatefulSet", metadata: {name: "postgres", labels: {"dispatch-loadtest/run": $run}}},
     {kind: "PersistentVolumeClaim", metadata: {name: "data-postgres-0", labels: {"dispatch-loadtest/run": $run}}},
     {kind: "PersistentVolumeClaim", metadata: {name: "postgres-0-private-log", labels: {"dispatch-loadtest/run": $run}}}]' <<<"$objects")
fill "$incluster"
end_run "$end_run_store" --run "$run" --at "$at"
{ ((RC == 0)) && [ "$(names)" = "$others_names" ]; } ||
  fail "end-run --run of a run with its Postgres in the namespace exited $RC and left $(comm -23 <(names) <(printf '%s\n' "$others_names") | tr '\n' ' '): $(cat "$tmp/out")"
[ "$(awk '{ print $1 }' "$store.deletes" | sort -un | head -1)" = "$((clock_start + 180))" ] || fail "end-run --run deleted before its time: $(cut -c1-120 "$store.deletes")"
# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
keeps='
held_copy_stays() { [ -n "$1" ] || echo "no snapshot holds the finished copy of $RUN_STATE_SECRET"; }' taken='
kube_lock_get() { jq -n --arg r "$TAKEN_RUN" "{data: {run: \$r, \"holder-pod\": \"other-abcde\"}}"; }'
fill "$incluster"
end_run "$end_run_store$keeps" --run "$run" --at "$at"
{ ((RC != 0)) && [ ! -e "$store.deletes" ] && grep -qF 'end-run: nothing was deleted: no snapshot holds the finished copy of loadtest-run-state' "$tmp/out"; } ||
  fail "end-run --run deleted a finished copy that down keeps: exit $RC: $(cat "$tmp/out")"
end_run "$end_run_store$keeps" --run "$run" --discard-copy --at "$at"
{ ((RC == 0)) && [ "$(names)" = "$others_names" ]; } || fail "end-run --run --discard-copy left the copy: exit $RC: $(cat "$tmp/out")"
fill "$incluster"
TAKEN_RUN=$run end_run "$end_run_store$taken" --run "$run" --discard-copy --at "$at"
{ ((RC != 0)) && [ ! -e "$store.deletes" ] && grep -qF "the lock names other-abcde as the holder of run $run, and that is no pod of the Job own7" "$tmp/out"; } ||
  fail "end-run --run deleted a run that another Job took over: exit $RC: $(cat "$tmp/out")"
pass "end-run --run deletes a run with its Postgres in the namespace at its time, and deletes nothing where down would keep the finished copy and no --discard-copy is given, or where another Job holds the run"

fill "$objects"
end_run "$end_run_store$keeps" --at "$at"
{ ((RC != 0)) && [ ! -e "$store.deletes" ] && grep -qF 'end-run: nothing was deleted: no snapshot holds the finished copy of own7-loadtest-run-state' "$tmp/out"; } ||
  fail "end-run of a named run deleted a finished copy that down keeps, or looked for its state under another run's name: exit $RC: $(cat "$tmp/out")"
TAKEN_RUN=$run end_run "$end_run_store$taken" --discard-copy --at "$at"
{ ((RC != 0)) && [ ! -e "$store.deletes" ] && grep -qF "the lock names other-abcde as the holder of run $run, and that is no pod of the Job own7" "$tmp/out"; } ||
  fail "end-run of a named run deleted it though another Job took it over: exit $RC: $(cat "$tmp/out")"
end_run "$end_run_store$keeps" --discard-copy --at "$at"
{ ((RC == 0)) && [ "$(names)" = "$others_names" ]; } || fail "end-run --discard-copy of a named run left the copy: exit $RC: $(cat "$tmp/out")"
pass "end-run of a named run finds its lock and kept state under its name, and deletes nothing where down would keep the finished copy and no --discard-copy is given, or where another Job holds the run"

# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
STORE=$store LONE_RUN=$run run_cluster_override "$end_run_store"'
main() {
  local o
  for o; do
    jq -n --arg kind "${o%%/*}" --arg name "${o#*/}" --arg r "$LONE_RUN" "{items: [{kind: \$kind, metadata: {name: \$name, labels: {\"dispatch-loadtest/run\": \$r}}}]}" >"$STORE"
    printf "%s %s\n" "$o" "$(end_run_ids own7 "")"
  done
}' StatefulSet/own7-postgres Service/own7-postgres PersistentVolumeClaim/own7-data-own7-postgres-0 PersistentVolumeClaim/own7-postgres-0-private-log Secret/own7-postgres-credentials Secret/own7-loadtest-run-state
{ ((RC == 0)) && [ "$(grep -c " $run\$" "$tmp/out")" = 6 ]; } || fail "end-run does not find a named run by each part of its own Postgres or its kept state alone: exit $RC: $(cat "$tmp/out")"
pass "end-run finds a named run of which one part of its Postgres or its kept state alone is left"

# shellcheck disable=SC2016 # expanded by cluster.sh's shell when the override runs
bad='now() { printf 1800000000; }; scratch_clone() { printf "clone ends %s\n" "$3"; exit 0; }
main() { declare -gA OPT=([delete-after]=$1); prepare_m1_clone copy1 p1; }'
for want in "2027-01-15T14:00:00Z 2027-01-15T14:00:00Z" "2027-01-16T19:00:00Z 2027-01-15T20:00:00Z"; do
  run_cluster_override "$bad" "${want% *}"
  grep -qxF "clone ends ${want#* }" "$tmp/out" || fail "the 1x clone of a copy that ends at ${want% *} does not end at ${want#* }: $(cat "$tmp/out")"
done
pass "prepare's 1x clone ends after 12 hours or with its copy, whichever comes first"

image=ghcr.io/cybermonklabs/legion/loadtest@sha256:$(printf 'a%.0s' {1..64})
at=$(date -u -d "+5 hours" +%Y-%m-%dT%H:%M:%SZ)
run_cluster run-job --name own7-end --namespace "$ns" --image "$image" --active-deadline-seconds 21600 --retries 5 -- end-run --namespace "$ns" --job own7 --at "$at"
((RC == 0)) || fail "run-job -- end-run exited $RC: $(cat "$tmp/out")"
doc=$(PATH=$real_path python3 -c 'import sys,yaml,json; print(json.dumps(yaml.safe_load(open(sys.argv[1]))))' "$tmp/out") || fail "run-job did not print YAML: $(cat "$tmp/out")"
jq -e --arg at "$at" '.items[] | select(.kind == "Job") | .spec.backoffLimit == 5 and .spec.activeDeadlineSeconds == 21600 and (.spec.template.spec.containers[0].args | index("--at") as $i | .[$i + 1] == $at)' <<<"$doc" >/dev/null ||
  fail "run-job --retries 5 does not give the end-run Job its further pods and its fixed time: $(jq -c '.items[].spec' <<<"$doc")"
run_cluster run-job --name own7-end --namespace "$ns" --image "$image" --active-deadline-seconds 18060 --retries 5 -- end-run --namespace "$ns" --job own7 --at "$at"
{ ((RC != 0)) && grep -qF 'ends the end-run Job before its --at' "$tmp/out"; } || fail "run-job took an end-run Job that ends before it can delete the run: exit $RC: $(cat "$tmp/out")"
run_cluster run-job --name own7 --namespace "$ns" --image "$image" --active-deadline-seconds 21600 --retries 1 -- status --namespace "$ns"
{ ((RC != 0)) && grep -qF -- '--retries is for end-run alone' "$tmp/out"; } || fail "run-job took --retries for another command: exit $RC: $(cat "$tmp/out")"
pass "run-job gives an end-run Job its further pods, refuses one that its deadline ends too soon, and refuses further pods to every other command"
}

end_run_created() {
  local what=$1 objects store=$tmp/end-run-created.json run other=lt-20261229t010203-abcd at expected left
  objects=$(PATH=$real_path python3 - "$fake/named.yaml" <<'PY'
import json, sys, yaml
made = {}
for doc in yaml.safe_load_all(open(sys.argv[1])):
    for obj in (doc.get("items", []) if doc and doc.get("kind") == "List" else [doc] if doc else []):
        kind, meta = obj["kind"], obj["metadata"]
        made[kind, meta["name"]] = {"kind": kind, "metadata": meta}
        spec = obj.get("spec", {})
        if kind in ("Deployment", "StatefulSet", "Job"):
            name = meta["name"] + "-x7k2p"
            made["Pod", name] = {"kind": "Pod", "metadata": {"name": name, "labels": spec["template"]["metadata"].get("labels", {}),
                "ownerReferences": [{"kind": kind, "name": meta["name"]}]}}
        for claim in spec.get("volumeClaimTemplates", []):
            for n in range(spec.get("replicas", 1)):
                name = "%s-%s-%d" % (claim["metadata"]["name"], meta["name"], n)
                made["PersistentVolumeClaim", name] = {"kind": "PersistentVolumeClaim",
                    "metadata": {"name": name, "labels": claim["metadata"].get("labels", {})}}
        for volume in (spec.get("template", {}).get("spec") or {}).get("volumes") or []:
            for n in range(spec.get("replicas", 1) if "ephemeral" in volume else 0):
                name = "%s-%d-%s" % (meta["name"], n, volume["name"])
                made["PersistentVolumeClaim", name] = {"kind": "PersistentVolumeClaim",
                    "metadata": {"name": name, "labels": volume["ephemeral"]["volumeClaimTemplate"]["metadata"].get("labels", {})}}
print(json.dumps(list(made.values())))
PY
  ) || fail "$what's created objects do not parse"
  run=$(jq -r '[.[] | .metadata.labels["dispatch-loadtest/run"] | select(. != null and startswith("lt-"))][0]' <<<"$objects")
  [[ $run == lt-* ]] || fail "$what made no object with the copy's run id"
  jq -e 'all(.[]; .metadata.labels["dispatch-loadtest/run"] != null)' <<<"$objects" >/dev/null ||
    fail "$what made objects without a run label: $(jq -r '.[] | select(.metadata.labels["dispatch-loadtest/run"] == null) | .kind + "/" + .metadata.name' <<<"$objects" | tr '\n' ' ')"
  expected=$(jq -c --arg other "$other" --arg run "$run" '
    [.[] | .metadata.name |= gsub("own7"; "own7-b")
      | .metadata.labels |= with_entries(if .value == $run or .value == "own7" then .value = $other else . end)
      | if .metadata.ownerReferences then .metadata.ownerReferences[].name |= gsub("own7"; "own7-b") else . end]
    + [{kind: "PersistentVolumeClaim", metadata: {name: "own7-rc1-evidence", labels: {"dispatch-loadtest/run": $run, "dispatch-loadtest/role": "recall-evidence"}}},
       {kind: "PersistentVolumeClaim", metadata: {name: "campaign-records", labels: {"dispatch-loadtest/campaign": "c1"}}}]' <<<"$objects")
  jq -n --argjson mine "$objects" --argjson other "$expected" '{items: ($mine + $other)}' >"$store"
  at=$(date -u -d "@$clock_start" +%Y-%m-%dT%H:%M:%SZ)
  printf '%s\n' "$clock_start" >"$fake/clock"
  STORE=$store LOADTEST_CLUSTER_ROOT=$tmp/root-end-run-created FAKE_FAST_SLEEP="60 10" \
    run_cluster_override "$end_run_store" end-run --namespace "$ns" --job own7 --at "$at"
  ((RC == 0)) || fail "end-run of $what's real creates exited $RC: $(cat "$tmp/out")"
  left=$(jq -c '[.items[] | .kind + "/" + .metadata.name] | sort' "$store")
  [ "$left" = "$(jq -c '[.[] | .kind + "/" + .metadata.name] | sort' <<<"$expected")" ] ||
    fail "end-run left $what's objects or removed another run or retained evidence: $left"
  pass "end-run deletes every object $what created, leaves its name-prefix neighbour whole, and preserves recall evidence and campaign records"
  local reduced
  reduced=$(jq -c '[.[] | select(.metadata.name | test("^own7-(dispatch-loadtest-lock|runner|nats|listener|dispatch)(-|$)") | not)]' <<<"$objects")
  jq -n --argjson mine "$reduced" --argjson other "$expected" '{items: ($mine + $other)}' >"$store"
  STORE=$store LOADTEST_CLUSTER_ROOT=$tmp/root-end-run-created FAKE_FAST_SLEEP="60 10" \
    run_cluster_override "$end_run_store" end-run --namespace "$ns" --job own7 --at "$at"
  ((RC == 0)) || fail "end-run after $what's fixed anchors disappeared exited $RC: $(cat "$tmp/out")"
  left=$(jq -c '[.items[] | .kind + "/" + .metadata.name] | sort' "$store")
  [ "$left" = "$(jq -c '[.[] | .kind + "/" + .metadata.name] | sort' <<<"$expected")" ] ||
    fail "end-run lost $what's run after its fixed anchors disappeared: $(jq -r '.items[] | select(.metadata.name | startswith("own7-") and (startswith("own7-b-") | not)) | .kind + "/" + .metadata.name' "$store" | tr '\n' ' ')"
}

part_prepare_m1_life() {
  local code out
  prepare_setup
  local -a args
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-prepare-m1-life
  LOADTEST_RUN_NAME=own7 run_cluster prepare "${up_args[@]}" --dispatch-commit "$commit_ok" "${prep_args[@]}" --m1-life 1h
  ((RC == 0)) || fail "prepare with --m1-life 1h exited $RC: $(cat "$tmp/out")"
  local m1_end clone_end
  m1_end=$(jq -r .m1_delete_after "$fake/runner/work/copy/prepare.json")
  clone_end=$(scratch_verbs | cut -d' ' -f4 | grep -E '^[0-9]{4}-' | tr -d '\n')
  { [ "$m1_end" = "$clone_end" ] && grep -qF -- "$m1_end" "$tmp/out" && [ -n "$m1_end" ]; } ||
    fail "prepare's notes and prepare.json do not name the 1x clone's delete time $clone_end: $m1_end"
  code='now() { printf 1800000000; }
scratch_clone() { printf "clone ends %s\n" "$3"; exit 0; }
main() { declare -gA OPT=([delete-after]=$1 [m1-life]=$2); prepare_m1_clone copy1 p1; }'
  for out in "2027-01-16T19:00:00Z 1h 2027-01-15T09:00:00Z" "2027-01-15T08:45:00Z 1h 2027-01-15T08:45:00Z"; do
    read -r -a args <<<"$out"
    run_cluster_override "$code" "${args[0]}" "${args[1]}"
    grep -qxF "clone ends ${args[2]}" "$tmp/out" ||
      fail "--m1-life ${args[1]} with copy ending ${args[0]} did not end its clone at ${args[2]}: $(cat "$tmp/out")"
  done
  code='now() { printf 1800000000; }
copy_load_state() { :; }; copy_image_migrated() { return 1; }; copy_script() { :; }; runner_check() { :; }
prepare_natsfree_apply() { :; }; scale_to() { :; }; runner_start() { :; }
runner_wait() { printf "wait bound %s\n" "$2" >&2; echo timeout; }
main() { PREPARE_M1=test-m1 PREPARE_M1_DELETE_AFTER=2027-01-15T08:30:00Z SEED_FINISH_JOB_SECONDS=7200; prepare_m1_build; }'
  run_cluster_override "$code"
  { ((RC != 0)) && grep -qF -- '--m1-life' "$tmp/out" && grep -qF '2027-01-15T08:30:00Z' "$tmp/out" &&
    grep -qF 'meaning' "$tmp/out" && grep -qxF 'wait bound 1500' "$tmp/out"; } ||
    fail "the 1x graph build did not stop five minutes before its delete time, naming --m1-life, its time and build: $(cat "$tmp/out")"
  code='now() { cat "$FAKE_DIR/clock"; }
copy_load_state() { :; }; copy_image_migrated() { return 1; }; copy_script() { :; }; runner_check() { :; }
prepare_natsfree_apply() { :; }; scale_to() { :; }; runner_start() { :; }
runner_wait() { echo 1800001500 >"$FAKE_DIR/clock"; return 1; }
main() { echo 1800000000 >"$FAKE_DIR/clock"; PREPARE_M1=test-m1 PREPARE_M1_DELETE_AFTER=2027-01-15T08:30:00Z SEED_FINISH_JOB_SECONDS=7200; prepare_m1_build; }'
  run_cluster_override "$code"
  { ((RC != 0)) && grep -qF -- '--m1-life' "$tmp/out" && grep -qF '2027-01-15T08:30:00Z' "$tmp/out" &&
    grep -qF 'meaning' "$tmp/out"; } ||
    fail "the 1x graph build lost its runner at its life bound without naming --m1-life, its time and unfinished build: $(cat "$tmp/out")"
  pass "the 1x clone takes --m1-life capped by its copy and stops a graph build five minutes before its delete time"
}

part_named_derive() {
  local prep=${cloudsql_prefix}prep1-a1b2c3
  reset_fake
  export LOADTEST_CLUSTER_ROOT=$tmp/root-named-derive FAKE_FAST_SLEEP='300 70 30 10'
  scratch_env "$(scratch_full hyper1)"
  LOADTEST_RUN_NAME=own7 run_cluster derive "${up_args[@]}" --dispatch-commit "$commit_ok" --prepared "$prep" --public-projects "$public_projects" --instance-part hyper1 \
    --delete-after "$(delete_after 30)" "${tool_args[@]}" --shapes n4-48 --prod-address "$cloudsql_prod_addr"
  ((RC == 0)) || fail "derive under a name of its own exited $RC: $(cat "$tmp/out")"
  named_calls_hold derive
  end_run_created derive
}
