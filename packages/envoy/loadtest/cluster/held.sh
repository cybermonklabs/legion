# shellcheck shell=bash

HOLD_IDLE_SECONDS=3600 HOLD_END_SLACK_SECONDS=1200 HOLD_POLL_SECONDS=5
HELD_ARGS=() HELD_CHILD="" HELD_KEEP="" HELD_NEXT="" HELD_FAILED=0

SNAPSHOT_KIND=volumesnapshots.snapshot.storage.k8s.io SNAPSHOT_COPY_LABEL=dispatch-loadtest/copy
SNAPSHOT_TAKE_SECONDS=1800 SNAPSHOT_READY_SECONDS=21600 SNAPSHOT_LOOK_SECONDS=60
SNAPSHOT_RECORDS=/var/lib/postgresql/copy/run-records.tar
SNAPSHOT_CLASS_DEFAULT=dispatch-scratch-copy SNAPSHOT_SWEEP_ROLE=dispatch-scratch-sql
SNAPSHOT_ANNOUNCEMENT_SQL="do \$\$ begin
  if to_regclass('public.server_build_announcements') is not null and to_regclass('public.schema_migrations') is not null then
    insert into public.server_build_announcements (seq, commit, announced_at, published_at) overriding system value
    select (select coalesce(min(a.seq), 1) - 1 from public.server_build_announcements a), repeat('0', 40), m.applied_at - interval '1 day', now()
    from public.schema_migrations m
    where m.version = 20261125163550
      and not exists (select from public.server_build_announcements a where a.announced_at < m.applied_at);
  end if;
end \$\$;"

held_outside() { state_is '.database == "cloudsql"'; }

snapshot_read() {
  kube get "$SNAPSHOT_KIND" "$1" --ignore-not-found -o json || die "$CMD: kubectl could not read the VolumeSnapshot $1 in $NS"
}

snapshot_right_check() {
  [ "$(kube auth can-i create "$SNAPSHOT_KIND" 2>/dev/null || true)" = yes ] ||
    note "tenfold: this identity may not create a VolumeSnapshot in $NS now; where that stands when step snapshot starts, the step fails and the copy is held"
}

snapshot_end_check() {
  local ends=${OPT[snapshot-ends]:-} reason=${OPT[snapshot-ends-reason]:-} role
  if [ -n "$ends$reason" ]; then
    valid rfc3339 "$ends" && (($(date -u -d "$ends" +%s) > EPOCHSECONDS)) || die "$CMD: --snapshot-ends '$ends' is not an RFC3339 UTC time that is still to come"
    [ -n "$reason" ] || die "$CMD: --snapshot-ends needs --snapshot-ends-reason: why this snapshot ends at that time and not when the sweep deletes one with no end of its own"
    note "$CMD: this snapshot has an end of its own: the namespace's sweep deletes it at $ends ($reason)"
    return 0
  fi
  role=$(kube get role "$SNAPSHOT_SWEEP_ROLE" -o json 2>/dev/null) &&
    jq -e 'any(.rules[]?; (.apiGroups // [] | index("snapshot.storage.k8s.io")) and (.resources // [] | index("volumesnapshots")) and ((["list", "delete"] - (.verbs // [])) == []))' <<<"$role" >/dev/null ||
    die "$CMD: the Role $SNAPSHOT_SWEEP_ROLE of $NS does not give its sweep list and delete on VolumeSnapshots, or could not be read, so nothing would end a snapshot of this copy; nothing was stopped or made. With --snapshot-ends TIME --snapshot-ends-reason TEXT the snapshot is taken all the same, and the sweep deletes it at TIME once the Role lets it"
}

snapshot_volume() {
  local said size have
  have=$(kube get pvc -o name) || die "up: --from-snapshot $1: kubectl could not list the claims of $NS; nothing was created"
  ! grep -qxF "persistentvolumeclaim/${P}data-${P}postgres-0" <<<"$have" ||
    die "up: --from-snapshot $1: $NS still holds the claim ${P}data-${P}postgres-0 of another copy, whose disk Postgres would take in place of the snapshot's; remove that run first with cluster.sh down. Nothing was created"
  said=$(snapshot_read "$1") || return 1
  [ -n "$said" ] || die "up: --from-snapshot $1: $NS holds no such VolumeSnapshot"
  [ "$(jq -r --arg l "$SNAPSHOT_COPY_LABEL" '.metadata.labels[$l] // ""' <<<"$said")" != "" ] ||
    die "up: --from-snapshot $1: it holds no label $SNAPSHOT_COPY_LABEL, so cluster.sh snapshot did not take it"
  [ "$(jq -r '.status.readyToUse // false' <<<"$said")" = true ] || die "up: --from-snapshot $1: it is not ready to use yet"
  size=$(jq -r '.status.restoreSize // ""' <<<"$said")
  valid volume "$size" || die "up: --from-snapshot $1: its restoreSize '$size' is no whole number of Gi"
  printf '%s\n' "$size"
}

postgres_up() {
  ! held_outside || return 0
  copy_is_ours "the StatefulSet ${P}postgres" || die "refusing to start Postgres in $NS: the lock does not give this run that StatefulSet (above)"
  kube scale statefulset "${P}postgres" --replicas 1 >/dev/null || die "kubectl could not scale the StatefulSet ${P}postgres to 1"
  kube_for 1260 rollout status "statefulset/${P}postgres" --timeout=1200s >/dev/null || die "Postgres was not ready within 20 min of its start"
}

postgres_down() {
  local log=$RUN_DIR/logs/postgres-stop.log follow deadline
  kubectl -n "$NS" logs -f "${P}postgres-0" -c postgres --since=10s >"$log" 2>&1 &
  follow=$!
  copy_is_ours "the StatefulSet ${P}postgres" || die "refusing to stop Postgres in $NS: the lock does not give this run that StatefulSet (above)"
  kube scale statefulset "${P}postgres" --replicas 0 >/dev/null || die "kubectl could not scale the StatefulSet ${P}postgres to 0"
  deadline=$((EPOCHSECONDS + 300))
  while [ -n "$(kube get pod "${P}postgres-0" --ignore-not-found -o name)" ]; do
    ((EPOCHSECONDS < deadline)) || die "$CMD: the pod ${P}postgres-0 is still there 300 s after its StatefulSet went to 0"
    sleep 2
  done
  wait "$follow" 2>/dev/null || true
  grep -qF 'database system is shut down' "$log" ||
    die "$CMD: the pod ${P}postgres-0 did not say that Postgres shut down cleanly (${log#"$RUN_DIR"/}), so its disk was left as it is"
}

# shellcheck disable=SC2016 # expanded by the runner's sh
SNAPSHOT_RECORDS_SCRIPT='cd /work || exit 1
set --
for f in copy/copy.json copy/copy-steps.json copy/census-*.md copy/rank-*.json copy/rank-clone.done stage-logs/postgres-*.json stage-logs/run-records.json; do
  [ ! -f "$f" ] || set -- "$@" "$f"
done
exec tar -cf run-records.tar "$@"'

snapshot_records_put() {
  local file=$RUN_DIR/tmp/run-records.tar json=$RUN_DIR/tmp/run-records.json sum
  state '{restore, copy, copy_stages, dispatch_commit, run} | del(.copy.migrate_jobs[]?.error)' >"$json" || die "snapshot: reading the run's records from state.json failed"
  runner_exec mkdir -p "$STAGE_LOG_DIR" || die "snapshot: mkdir $STAGE_LOG_DIR in the runner failed"
  runner_put "$json" "$STAGE_LOG_DIR/run-records.json"
  runner_exec sh -c "$SNAPSHOT_RECORDS_SCRIPT" snapshot-records || die "snapshot: packing the copy's records in the runner failed"
  sum=$(kube_read exec "$RUNNER_POD" -c runner -- sha256sum /work/run-records.tar | cut -d' ' -f1)
  kube_read exec "$RUNNER_POD" -c runner -- cat /work/run-records.tar >"$file" && [ "$(sha256_of "$file")" = "$sum" ] ||
    die "snapshot: the copy's records came back from the runner incomplete"
  postgres_exec -t 900 -i sh -c 'cat >"$1"' sh "$SNAPSHOT_RECORDS" <"$file" || die "snapshot: writing the copy's records beside the database failed"
  [ "$(kube_read exec "${P}postgres-0" -c postgres -- sha256sum "$SNAPSHOT_RECORDS" | cut -d' ' -f1)" = "$sum" ] ||
    die "snapshot: the copy's records beside the database are not the ones the runner holds"
}

# snapshot_rank_gone: the ranking copy holds the source unscrubbed, so no snapshot may hold it.
snapshot_rank_gone() {
  local left
  left=$(kube_read get deployment "${P}dispatch-rank" --ignore-not-found -o name) || die "snapshot: reading whether ${P}dispatch-rank is gone failed"
  [ -z "$left" ] || die "snapshot: the ranking's Deployment ${P}dispatch-rank still stands, so no snapshot is taken; copy --resume deletes it"
  left=$(psql_at postgres "select count(*) from pg_database where datname = '$COPY_RANK_DB'") || die "snapshot: reading whether $COPY_RANK_DB is gone failed"
  [ "$left" = 0 ] || die "snapshot: the unscrubbed ranking copy $COPY_RANK_DB still stands, so no snapshot is taken; copy --resume drops it"
}

snapshot_take() {
  local class=$1 name=$2 copy_id said at="" why deadline
  said=$(snapshot_read "$name") || exit 1
  if [ -z "$said" ]; then
    snapshot_end_check
    state_set 'del(.copy_up)'
    postgres_up
    copy_id=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq -er .copy_id) ||
      die "snapshot: reading the finished copy's id from $COPY_DIR/copy.json in the runner failed"
    reuse_check_complete "$copy_id" snapshot
    snapshot_rank_gone
    snapshot_records_put
    note "snapshot: stopping the copy's Dispatch, listeners and Postgres"
    stop_copy
    psql_maintenance dispatch checkpoint >/dev/null || die "snapshot: the checkpoint before the snapshot failed"
    postgres_down
    jq -n --arg n "$name" --arg c "$class" --arg p "${P}data-${P}postgres-0" --arg r "$RUN" --arg l "$SNAPSHOT_COPY_LABEL" --arg s "$(state '.restore.snapshot // ""')" --arg d "$(state .dispatch_commit)" --arg e "${OPT[snapshot-ends]:-}" \
      '{apiVersion: "snapshot.storage.k8s.io/v1", kind: "VolumeSnapshot",
        metadata: {name: $n, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r},
          annotations: ({"dispatch-loadtest/dump-snapshot": $s, "dispatch-loadtest/dispatch-commit": $d} + (if $e == "" then {} else {"dispatch-loadtest/ends": $e} end))},
        spec: {volumeSnapshotClassName: $c, source: {persistentVolumeClaimName: $p}}}' |
      kube create -f - >/dev/null || die "snapshot: kubectl could not create the VolumeSnapshot $name"
  fi
  deadline=$((EPOCHSECONDS + SNAPSHOT_TAKE_SECONDS))
  while :; do
    said=$(snapshot_read "$name") || exit 1
    at=$(jq -r '.status.creationTime // ""' <<<"${said:-null}") why=$(jq -r '.status.error.message // ""' <<<"${said:-null}")
    [ -z "$at" ] || break
    ((EPOCHSECONDS < deadline)) || die "snapshot: $name was not taken within $SNAPSHOT_TAKE_SECONDS s${why:+: $why}"
    sleep 5
  done
  # shellcheck disable=SC2016 # $n, $c and $t are jq's variables
  state_set '.snapshot = {name: $n, class: $c, taken_at: $t, ready: false}' --arg n "$name" --arg c "$class" --arg t "$at"
  note "snapshot: $name holds the copy's disk as of $at; its upload goes on, and the disk may be written meanwhile"
  postgres_up
}

snapshot_ready() {
  local name said
  [ "$(state '.snapshot.ready // false')" != true ] || return 0
  name=$(state '.snapshot.name // empty')
  [ -n "$name" ] || return 1
  said=$(snapshot_read "$name") || return 1
  [ "$(jq -r '.status.readyToUse // false' <<<"${said:-null}")" = true ] || return 1
  # shellcheck disable=SC2016 # $t is jq's variable
  state_set '.snapshot += {ready: true, ready_at: $t}' --arg t "$(utc_now)"
  note "snapshot: $name is ready, so a later run can start from it with tenfold --from-snapshot $name"
}

snapshot_wait_ready() {
  local since=$EPOCHSECONDS said=0
  [ -n "$(state '.snapshot.name // empty')" ] || return 0
  until snapshot_ready; do
    ((EPOCHSECONDS - since < SNAPSHOT_READY_SECONDS)) ||
      die "tenfold: the snapshot $(state .snapshot.name), taken at $(state .snapshot.taken_at), is not ready after $SNAPSHOT_READY_SECONDS s of waiting, and no window runs beside its upload"
    if ((EPOCHSECONDS - since >= said)); then
      note "tenfold: the window waits for the snapshot $(state .snapshot.name), taken at $(state .snapshot.taken_at), to be uploaded"
      said=$((said + 1800))
    fi
    sleep "$SNAPSHOT_LOOK_SECONDS"
  done
}

snapshot_record_state() {
  jq -ce 'if ([.copy_id, .finished_at, .source.kind, .source.snapshot_time, .source.build_started_at] | all(type == "string" and length > 0)) and (.multiple | type) == "number" then
      {restore: {kind: .source.kind, snapshot: .source.snapshot_time, build_started_at: .source.build_started_at, restored_at: .source.restored_at},
       copy: {snapshot: .source.snapshot_time, build_start: .source.build_started_at, multiple}, copy_stages: {}}
    else error("no record of a finished copy") end' "$1" 2>/dev/null
}

snapshot_fill_hold() {
  local record=$1 fill
  fill=$(postgres_exec -i "${PG_POD_PSQL[@]}" -At -d dispatch -v ON_ERROR_STOP=1 -q -f - \
    <<<"update public.meaning_vectors_fill set paused = true where not done and not paused; $PREPARE_FILL_SQL;") ||
    die "up: --hold-meaning-fill: holding the fill of meaning_vectors on the snapshot's database failed"
  case $fill in
    done) note "up: --hold-meaning-fill held nothing, since the fill of meaning_vectors is done on the snapshot's database" ;;
    paused)
      if state_is '.restore.dump_prefix != null' || jq -e '.image_migrated // false' "$record" >/dev/null; then
        die "up: --hold-meaning-fill: the copy's own image migrated it, and seed-finish waits for the fill of meaning_vectors on such a copy, so a held fill would stop the run; leave the flag out"
      fi
      state_set '.meaning_fill_held = true'
      note "up: --hold-meaning-fill: the fill of meaning_vectors is held, and each window's report says so"
      ;;
    *) die "up: --hold-meaning-fill: the fill of meaning_vectors reads '$fill' after the hold, not paused or done" ;;
  esac
}

snapshot_probe_projects() {
  jq -e '(.probe.projects // []) == []' "$1" >/dev/null || return 0
  note "start --reuse-copy: the copy's record names no probe projects; writing them through the copy's Dispatch (loadgen copy -probe-projects)"
  copy_detached copy-probe "$COPY_PROBE_SECONDS" "loadgen copy -probe-projects" \
    "$(copy_script copy-probe dispatch -probe-projects "-server http://${P}dispatch.$NS.svc:8766 -out $COPY_DIR")"
}

snapshot_adopt() {
  local file=$RUN_DIR/tmp/run-records.tar record=${OPT[copy-record]:-} json sum held
  note "up: the copy's disk comes from the VolumeSnapshot $(state .from_snapshot); giving its database this run's password and reading the copy's records"
  printf "alter role dispatch password '%s';\n" "$(state .secrets.pg_password)" |
    postgres_exec -i "${PG_POD_PSQL[@]}" -d dispatch -v ON_ERROR_STOP=1 -q -f - >/dev/null || die "up: setting this run's password on the snapshot's database failed"
  if [ -n "$record" ]; then
    json=$(snapshot_record_state "$record") || die "up: --copy-record '$record' is no longer the copy.json that tenfold read"
    runner_exec mkdir -p "$COPY_DIR" || die "up: mkdir $COPY_DIR in the runner failed"
    runner_put "$record" "$COPY_DIR/copy.json"
  else
    held=$(kube_read exec "${P}postgres-0" -c postgres -- sh -c "if [ -e $SNAPSHOT_RECORDS ]; then echo kept; else echo missing; fi") ||
      die "up: looking for the copy's records $SNAPSHOT_RECORDS on the snapshot's disk failed"
    [ "$held" = kept ] ||
      die "up: the snapshot's disk holds no $SNAPSHOT_RECORDS, the copy's records that cluster.sh snapshot writes there; for a snapshot made without it, give the copy's copy.json as --copy-record FILE"
    sum=$(kube_read exec "${P}postgres-0" -c postgres -- sha256sum "$SNAPSHOT_RECORDS" | cut -d' ' -f1)
    kube_read exec "${P}postgres-0" -c postgres -- cat "$SNAPSHOT_RECORDS" >"$file" && [ "$(sha256_of "$file")" = "$sum" ] ||
      die "up: the copy's records on the snapshot's disk came back incomplete"
    record=$RUN_DIR/tmp/run-records-copy.json
    tar -xOf "$file" "${COPY_DIR#/work/}/copy.json" >"$record" || die "up: the copy's records hold no copy.json"
    [ -n "${OPT[tree-fill-wait]+set}" ] || copy_ready_named up "$record"
    runner_put "$file" /work/run-records.tar
    runner_exec tar -C /work -xf /work/run-records.tar || die "up: unpacking the copy's records in the runner failed"
    json=$(tar -xOf "$file" "${STAGE_LOG_DIR#/work/}/run-records.json") || die "up: the copy's records hold no run-records.json"
  fi
  # shellcheck disable=SC2016 # $r and $t are jq's variables
  state_set '.restore = $r.restore | .copy = $r.copy | .copy_stages = $r.copy_stages
      | .snapshot = {name: .from_snapshot, ready: true}
      | .steps = (["load", "copy", "snapshot"] | map({key: ., value: {ended_at: $t, from_snapshot: true}}) | from_entries)' \
    --argjson r "$json" --arg t "$(utc_now)"
  note "up: where the snapshot's database names no build before migration 20261125163550, adding one such row to server_build_announcements, since a server that finds none reads every event of the copy"
  postgres_exec -i "${PG_POD_PSQL[@]}" -d dispatch -v ON_ERROR_STOP=1 -q -f - >/dev/null <<<"$SNAPSHOT_ANNOUNCEMENT_SQL" ||
    die "up: writing the row of server_build_announcements on the snapshot's database failed"
  [ -z "${OPT[hold-meaning-fill]:-}" ] || snapshot_fill_hold "$record"
  note "up: reading graph_nodes into memory, since a disk made from a snapshot answers its first reads slowly and the migrate step's object read has 340 s"
  psql_maintenance dispatch "set max_parallel_workers_per_gather = 8; set enable_indexscan = off; set enable_indexonlyscan = off; set enable_bitmapscan = off; select count(state) from public.graph_nodes" >/dev/null ||
    die "up: reading graph_nodes of the snapshot's database failed"
}

cmd_snapshot() {
  parse "namespace run private-projects public-projects snapshot-class snapshot-ends snapshot-ends-reason name delete" "" "$@"
  positional 0 "no positional arguments"
  local name=${OPT[name]:-} said
  if [ -n "${OPT[delete]:-}" ]; then
    said=$(snapshot_read "${OPT[delete]}") || exit 1
    [ -n "$said" ] || die "snapshot: $NS holds no VolumeSnapshot ${OPT[delete]}"
    [ -n "$(jq -r --arg l "$SNAPSHOT_COPY_LABEL" '.metadata.labels[$l] // ""' <<<"$said")" ] ||
      die "snapshot: ${OPT[delete]} holds no label $SNAPSHOT_COPY_LABEL, so cluster.sh did not take it; nothing was deleted"
    kube delete "$SNAPSHOT_KIND" "${OPT[delete]}" >/dev/null || die "snapshot: kubectl could not delete ${OPT[delete]}"
    note "snapshot: deleted ${OPT[delete]}"
    return
  fi
  private_projects_check snapshot
  OPT[snapshot-class]=${OPT[snapshot-class]:-$SNAPSHOT_CLASS_DEFAULT}
  valid pod "${OPT[snapshot-class]}" || die "snapshot: --snapshot-class '${OPT[snapshot-class]}' is no name of a VolumeSnapshotClass"
  use_run
  ! held_outside ||
    die "snapshot: run $RUN's Postgres is a Cloud SQL instance, and this command takes a snapshot of the disk of the copy's Postgres pod alone; nothing was stopped or made"
  require_own_issuer
  ! state_is '.restore.kind != "seed" and .restore != null' || public_projects_check snapshot "${OPT[public-projects]:-}"
  name=${name:-copy-$RUN}
  valid pod "$name" || die "snapshot: --name '$name' is no name of a Kubernetes object"
  snapshot_take "${OPT[snapshot-class]}" "$name"
}

# Only --take-over reads the Secret, and a run on a Cloud SQL instance refuses it.
run_state_keep() {
  local manifest
  ! held_outside || return 0
  # shellcheck disable=SC2016 # $n, $l, $r and $s are jq's variables
  manifest=$(jq -n --arg n "$RUN_STATE_SECRET" --arg l "$RUN_LABEL" --arg r "$RUN" --rawfile s "$STATE" \
    '{apiVersion: "v1", kind: "Secret", type: "Opaque",
      metadata: {name: $n, labels: {"app.kubernetes.io/part-of": "dispatch-loadtest", ($l): $r}}, data: {"state.json": ($s | @base64)}}') ||
    die "tenfold: rendering the Secret $RUN_STATE_SECRET, which holds the run's state.json, failed"
  kube "${SSA[@]}" >/dev/null <<<"$manifest" ||
    die "tenfold: kubectl could not write the Secret $RUN_STATE_SECRET, which holds the run's state.json for a Job that takes the run over"
}

run_samples_put() {
  local sample
  for sample in chat gateway broker merge-window identity file-store; do
    [ -z "${OPT[$sample-sample]:-}" ] || install -m 600 -- "${OPT[$sample-sample]}" "$RUN_DIR/tmp/$sample-sample.json" ||
      die "$CMD: copying --$sample-sample into $RUN_DIR/tmp failed"
  done
}

# down removes no copy that a Cloud SQL instance holds, so such a run needs no snapshot to go down.
held_copy_stays() {
  local discard=$1 kept name said
  [ -z "$discard" ] || return 0
  if [ -f "$STATE" ]; then
    kept=$(<"$STATE")
  else
    kept=$(kube get secret "$RUN_STATE_SECRET" --ignore-not-found -o json) || die "$CMD: kubectl could not read the Secret $RUN_STATE_SECRET, which says whether run $RUN holds a finished copy; nothing was removed"
    # shellcheck disable=SC2016 # $l and $r are jq's variables
    kept=$(jq -r --arg l "$RUN_LABEL" --arg r "$RUN" 'select(.metadata.labels[$l] == $r) | .data["state.json"] | @base64d' <<<"${kept:-null}") || return 1
  fi
  [ -n "$kept" ] && [ -n "$(jq -r 'select(.database != "cloudsql") | .steps.copy.ended_at // empty' <<<"$kept")" ] || return 0
  name=$(jq -r '.snapshot.name // empty' <<<"$kept")
  if [ -n "$name" ]; then
    said=$(snapshot_read "$name") || return 1
    [ "$(jq -r '.status.readyToUse // false' <<<"${said:-null}")" != true ] || return 0
    printf 'the snapshot %s of the finished copy of run %s is not ready to use' "$name" "$RUN"
  else
    printf 'no snapshot holds the finished copy of run %s' "$RUN"
  fi
  printf ', and its load and multiply would be lost with it; down --discard-copy removes it all the same\n'
}

held_step_at() { state ".steps[\"$1\"].ended_at // empty"; }

held_child() {
  local rc=0
  LOADTEST_JOB_STARTED=$JOB_STARTED bash "$SELF" "$@" </dev/null &
  HELD_CHILD=$!
  wait "$HELD_CHILD" || rc=$?
  HELD_CHILD=""
  return "$rc"
}

held_step() {
  local step=$1 rc
  if [ -n "$(held_step_at "$step")" ]; then
    note "tenfold: step $step ended at $(held_step_at "$step"), so it is not run again"
    [ "$step" != load ] || HELD_KEEP=1
    return 0
  fi
  while :; do
    # shellcheck disable=SC2016 # $s and $t are jq's variables
    state_set '.steps[$s] = {tries: ((.steps[$s].tries // 0) + 1), started_at: $t}' --arg s "$step" --arg t "$(utc_now)"
    note "tenfold: step $step starts, try $(state ".steps[\"$step\"].tries")"
    isolated run_state_keep
    ((ISOLATED_RC == 0)) || note "tenfold: step $step goes on; a Job that takes the run over would count its tries from the state kept last"
    rc=0
    LOADTEST_TENFOLD_STEP=$step held_child tenfold "${HELD_ARGS[@]}" || rc=$?
    if ((rc == 0)); then
      HELD_FAILED=0
      held_step_end "$step" '{}'
      return 0
    fi
    HELD_FAILED=$rc
    [ "$step" != load ] || die "tenfold: the dump was not loaded (above), so there is no copy to hold"
    [ "$step" != copy ] || ! held_outside || die "tenfold: the finished copy did not pass its check (above), so there is none to hold"
    held_wait "step $step failed with status $rc, its reason above" repeat
    if [ "$HELD_NEXT" = go-on ]; then
      HELD_FAILED=0
      held_step_end "$step" '{"passed_over": true}'
      return 0
    fi
  done
}

held_step_end() {
  # shellcheck disable=SC2016 # $s, $t and $m are jq's variables
  state_set '.steps[$s] += {ended_at: $t} + $m' --arg s "$1" --arg t "$(utc_now)" --argjson m "$2"
  [ "$1" != load ] || HELD_KEEP=1
  run_state_keep
  note "tenfold: step $1 ended"
}

held_wait() {
  local why=$1 repeat=${2:-} end="" since=$EPOCHSECONDS look=0 word request=() outside=""
  local commands="copy ... | snapshot ... | release | down [--discard-copy]" idle="once a snapshot that this run took of the copy is ready, the hold ends" kept="has a snapshot"
  HELD_NEXT=""
  if held_outside; then
    outside=1 commands="start ... | replay-mix ... | release | down" kept="stays in the instance $(state .cloudsql.instance)"
    idle="the run goes down, and the copy $kept,"
  fi
  [ -z "$JOB_DEADLINE_SECONDS" ] || end=$((JOB_STARTED + JOB_DEADLINE_SECONDS - HOLD_END_SLACK_SECONDS))
  run_state_keep
  rm -f -- "$RUN_DIR/next.json"
  : >"$RUN_DIR/held"
  note "HOLD: $why. Run $RUN's copy, its pods and the lock stay."
  note "HOLD: the next command, given in this pod: cluster.sh next --namespace $NS -- ${repeat:+repeat | }go-on | window NAME [replay-mix flags] | $commands"
  [ -z "$end" ] || note "HOLD: it ends at $(hold_at "$end"), $HOLD_END_SLACK_SECONDS s before this Job's deadline, and takes the run down then"
  note "HOLD: $idle after $HOLD_IDLE_SECONDS s without a command"
  while :; do
    if [ -f "$RUN_DIR/next.json" ]; then
      request=()
      while IFS= read -r word; do request+=("$(base64 -d <<<"$word")"); done < <(jq -r '.[] | @base64' "$RUN_DIR/next.json")
      rm -f -- "$RUN_DIR/next.json"
      held_command "$repeat" "${request[@]}"
      if [ -n "$HELD_NEXT" ]; then
        rm -f -- "$RUN_DIR/held"
        return 0
      fi
      since=$EPOCHSECONDS
      note "HOLD: run $RUN waits for the next command"
    fi
    if ((EPOCHSECONDS >= look)); then
      snapshot_ready || true
      look=$((EPOCHSECONDS + SNAPSHOT_LOOK_SECONDS))
    fi
    if ((EPOCHSECONDS - since >= HOLD_IDLE_SECONDS)) && { [ -n "$outside" ] || [ "$(state '.snapshot | .ready == true and .taken_at != null')" = true ]; }; then
      HELD_KEEP=""
      die "tenfold: no command came in $HOLD_IDLE_SECONDS s, and the copy $kept, so the hold ends and run $RUN goes down"
    fi
    if [ -n "$end" ] && ((EPOCHSECONDS >= end)); then
      [ -z "$(state '.snapshot.name // empty')" ] || snapshot_ready ||
        die "tenfold: this Job's deadline is $HOLD_END_SLACK_SECONDS s away and the snapshot $(state .snapshot.name) is not ready to use, so run $RUN stays for the next Job"
      HELD_KEEP=""
      die "tenfold: this Job's deadline is $HOLD_END_SLACK_SECONDS s away and no command came, so the hold ends and run $RUN goes down"
    fi
    sleep "$HOLD_POLL_SECONDS"
  done
}

held_words() {
  local word last="" words=()
  for word; do
    [ "$last" != --private-projects ] || word="(not printed)"
    words+=("$word")
    last=$word
  done
  printf '%s\n' "${words[*]}"
}

held_command() {
  local repeat=$1 rc=0 why
  shift
  note "HOLD: the command is: $(held_words "$@")"
  case $1 in
    repeat)
      if [ -n "$repeat" ]; then HELD_NEXT=repeat; else note "HOLD: no step failed, so there is none to repeat"; fi
      ;;
    go-on) HELD_NEXT=go-on ;;
    release)
      if held_outside; then
        note "tenfold: this Job ends and run $RUN goes down, since no later Job can take it over; the copy stays in the instance $(state .cloudsql.instance)"
      else
        note "tenfold: this Job ends and leaves run $RUN to the next one"
      fi
      exit 0
      ;;
    down)
      why=$(held_copy_stays "${2:-}") || return 0
      if [ -n "$why" ]; then
        note "HOLD: run $RUN stays: $why"
        return 0
      fi
      HELD_KEEP=""
      exit "$HELD_FAILED"
      ;;
    window)
      LOADTEST_TENFOLD_STEP=window LOADTEST_TENFOLD_WINDOW=$(jq -nc '$ARGS.positional' --args -- "${@:2}") \
        held_child tenfold "${HELD_ARGS[@]}" || rc=$?
      note "HOLD: window $2 ended with status $rc"
      ;;
    *)
      held_child "$1" --namespace "$NS" "${@:2}" || rc=$?
      note "HOLD: $1 ended with status $rc"
      ;;
  esac
}

held_window_options() {
  local words=() i flag word mix_changed="" given=" "
  while IFS= read -r word; do words+=("$(base64 -d <<<"$word")"); done < <(jq -r '.[] | @base64' <<<"$LOADTEST_TENFOLD_WINDOW")
  OPT[name]=${words[0]}
  for ((i = 1; i < ${#words[@]}; i += 2)); do
    flag=${words[i]#--}
    [[ ${words[i]} == --* && " $REPLAY_MIX_VALUE_FLAGS api-replicas worker-replicas " == *" $flag "* && $flag != db-reading ]] ||
      die "tenfold: window ${words[0]} takes no ${words[i]}: it takes replay-mix's flags, --api-replicas and --worker-replicas, each with its value"
    ((i + 1 < ${#words[@]})) || die "tenfold: window ${words[0]}: ${words[i]} needs a value"
    [[ $flag != search-header || $given != *" $flag "* ]] || die "tenfold: window ${words[0]}: ${words[i]} is given twice"
    given+="$flag "
    case $flag in
      report-note) REPORT_NOTES+=("${words[i + 1]}") ;;
      mix-change)
        [ -n "$mix_changed" ] || MIX_CHANGES=()
        MIX_CHANGES+=("${words[i + 1]}") mix_changed=1
        ;;
      api-replicas | worker-replicas)
        [[ $flag = worker-replicas && ${words[i + 1]} = 0 || ${words[i + 1]} =~ ^[1-9][0-9]?$ ]] ||
          die "tenfold: window ${words[0]}: ${words[i]} '${words[i + 1]}' is not a whole number from 1 to 99 (--worker-replicas: from 0)"
        [ "${OPT[layout]:-all}" = split ] || die "tenfold: window ${words[0]}: ${words[i]} is only for a run of --layout split"
        if [ "${words[i + 1]}" = 0 ]; then REPLAY_NO_WORKER=1; else OPT[$flag]=${words[i + 1]}; fi
        ;;
      *) OPT[$flag]=${words[i + 1]} ;;
    esac
  done
  if [ -n "$REPLAY_NO_WORKER" ]; then
    for flag in background-multiple phase-duration embed-pending phase-pending background-base phase-mix; do
      [[ $given == *" $flag "* ]] || unset "OPT[$flag]"
    done
    for flag in background-multiple kill-at rollout-at; do
      [ -z "${OPT[$flag]:-}" ] || die "tenfold: window ${words[0]}: --worker-replicas 0 goes with no --$flag, which needs the worker"
    done
    REPORT_NOTES+=("no worker ran in this window (--worker-replicas 0): the outbox was not read, no event left Dispatch for the bus, and what the report counts of background work is what the window left owed")
  fi
  mix_after_judged_hour "${OPT[mix]:-}" || return 0
  for flag in schedule schedule-start-minute plan mix-items background-multiple phase-duration embed-pending phase-pending background-base phase-mix; do
    [[ $given == *" $flag "* ]] || unset "OPT[$flag]"
  done
  for flag in "webhook-rates webhook-no-record" "webhook-no-record webhook-rates" "webhook-no-record webhook-hour" "webhook-no-record webhook-rate-multiple"; do
    [[ $given != *" ${flag% *} "* || $given == *" ${flag#* } "* ]] || unset "OPT[${flag#* }]"
  done
}

held_step_run() {
  local tries earlier=""
  use_run
  require_own_issuer
  trap 'replay_writers_cancel; replay_pod_clocks_cancel; outbox_watch_end; replay_deleted_watch_cancel; dispatch_rank_cancel' EXIT
  exit_on_signal
  tries=$(state ".steps[\"$LOADTEST_TENFOLD_STEP\"].tries // 1")
  case $LOADTEST_TENFOLD_STEP in
    load) restore_run "$DUMP_BUCKET" "$DUMP_PREFIX" "$DUMP_SA" "$DUMP_JOBS" "$DUMP_CLAIM" ;;
    copy)
      if held_outside; then
        runner_exec mkdir -p "$COPY_DIR" || die "tenfold: mkdir $COPY_DIR in the runner failed"
        runner_put "$reuse" "$COPY_DIR/copy.json"
        held_copy_check
        return
      fi
      snapshot=$(copy_snapshot tenfold)
      build_start=$(copy_build_start tenfold)
      copy_migrate_image
      copy_migrate_first
      copy_run "$COPY_MULTIPLE" "$COPY_BASELINES" "$private" "$( ((tries > 1)) && echo true || echo false)" "$snapshot" "$build_start" \
        "$write_from" "$write_to" "$(replay_reserve_seconds "$duration")"
      held_priorities_vacuum
      state_set '.copy_up = true'
      ;;
    snapshot) snapshot_take "${OPT[snapshot-class]}" "copy-$RUN" ;;
    bus) held_bus_up ;;
    start)
      copy_migrate_image
      held_copy_up
      [ -z "$(state '.from_snapshot // empty')$(held_step_at bus)" ] || check_dispatch_identity
      ;;
    window)
      held_replicas
      held_copy_up
      snapshot_wait_ready
      while [ -e "$RUN_DIR/steps/$name" ]; do name+=-again; done
      [ ! -f "$RUN_DIR/phases/replay-mix" ] || earlier=$(paste -sd ' ' -- "$RUN_DIR/phases/replay-mix")
      if [ -n "$earlier" ] && held_outside; then
        earlier="window $name runs on the copy as this run's earlier windows left it, with what they wrote: ${earlier// /, }"
        REPORT_NOTES+=("$earlier")
        note "tenfold: $earlier"
      fi
      # shellcheck disable=SC2016 # $n is jq's variable
      state_set '.window_open = $n' --arg n "$name"
      tenfold_visibility "$probe"
      replay_mix_run "$name" "$mix" "$rate" "$sess" "$hour" "$duration" "$probe"
      state_set 'del(.window_open)'
      ;;
    *) die "tenfold: '$LOADTEST_TENFOLD_STEP' is no step of a run on a dump" ;;
  esac
}

held_bus_wants() {
  BUS_SIZES=$(listener_sizes tenfold) || exit 1
  [ -n "${OPT[listener-compute-class]:-}" ] || BUS_SIZES=$(jq -c 'del(.listener_compute_class)' <<<"$BUS_SIZES") || exit 1
  BUS_IMAGE=${OPT[nats-image]:-$(state .images.nats)}
  BUS_GI=${OPT[nats-volume]:-$(state ".hub_claim_gi // $HUB_CLAIM_DEFAULT_GI")}
  BUS_GI=${BUS_GI%Gi} BUS_LISTENER=$(state .images.listener) BUS_NEW=false
  [ -z "${OPT[listener-image]:-}" ] || BUS_LISTENER=$(resolve_image "${OPT[listener-image]}") ||
    die "tenfold: the listener image does not resolve"
  [ "$BUS_IMAGE $BUS_GI false" = "$(state "\"\(.images.nats) \(.hub_claim_gi // $HUB_CLAIM_DEFAULT_GI) \(.bus_open // false)\"")" ] || BUS_NEW=true
}

held_bus_differs() {
  held_bus_wants
  # shellcheck disable=SC2016 # $sizes is jq's variable
  [ "$BUS_NEW $BUS_LISTENER $LISTENERS_JSON" != "false $(state .images.listener) $(state '.listeners | tojson')" ] ||
    ! jq -e --argjson sizes "$BUS_SIZES" '. + {listener_compute_class} | . + $sizes == .' "$STATE" >/dev/null
}

held_bus_up() {
  local claims=() pod held held_log words="the run's NATS stays"
  held_bus_wants
  if "$BUS_NEW"; then
    HUB_CLAIM_GI=$BUS_GI
    for pod in "${HUB_PODS[@]}"; do claims+=("${P}nats-js-$P$pod $BUS_GI"); done
    held=$(kube_read get pvc -o json) &&
      held=$(jq '[.items[] | select(.metadata.name | IN($ARGS.positional[])) | .spec.resources.requests.storage
        | capture("^(?<n>[0-9]+)Gi$").n | tonumber] | add // 0' --args "${claims[@]% *}" <<<"$held") ||
      die "tenfold: reading the size of the hub's claims in $NS failed; nothing was removed"
    CLAIMS_REPLACED_GI=$held claims_fit tenfold "$(state .storage_class)" "" "${claims[@]}"
  fi
  state_set 'del(.copy_up)'
  stop_copy
  held_window_clear
  if "$BUS_NEW"; then
    held_window_gone
    state_set '.bus_open = true'
    run_state_keep
    bus_remove
    words="the run's NATS is $BUS_IMAGE with ${#HUB_PODS[@]} claims of ${BUS_GI}Gi"
  fi
  # shellcheck disable=SC2016 # $n, $g, $i, $r, $l and $sizes are jq's variables
  state_set '.images.nats = $n | .hub_claim_gi = $g | .images.listener = $i | .listeners = $l | . + $sizes | if $r == "" then . else .image_sources.listener = $r end' \
    --arg n "$BUS_IMAGE" --argjson g "$BUS_GI" --arg i "$BUS_LISTENER" --argjson l "$LISTENERS_JSON" --arg r "${OPT[listener-image]:-}" --argjson sizes "$BUS_SIZES"
  if "$BUS_NEW"; then
    bus_apply
    held=$(state .postgres.volume)
    held_log=$(state ".postgres.log_volume // \"$PG_LOG_VOLUME_DEFAULT\"")
    hub_claims_wait "${held%Gi}" "${held_log%Gi}" tenfold
    bus_ready
  else
    listeners_apply
  fi
  apply_dispatch
  state_set 'del(.bus_open)'
  note "tenfold: $words, and Dispatch calls dispatch-listener"
}

held_replicas() {
  local want
  [ "$(state '.layout // "all"')" = split ] || return 0
  # shellcheck disable=SC2016 # $w, $a and $n are jq's variables
  want=$(jq -c --arg w "$DISPATCH_WORKER" --argjson a "${OPT[api-replicas]:-1}" --argjson n "${OPT[worker-replicas]:-1}" \
    '.deployments | map(.replicas = (if .name == $w then $n else $a end))' "$STATE") || die "tenfold: reading the run's Deployments from $STATE failed"
  [ "$want" != "$(state '.deployments | tojson')" ] || return 0
  state_set 'del(.copy_up)'
  dispatch_stop
  # shellcheck disable=SC2016 # $d is jq's variable
  state_set '.deployments = $d' --argjson d "$want"
  note "tenfold: the copy's Dispatch runs in this window as $(dispatch_replicas | tr '\n' ' ')"
}

# The rows it cleans are those the first migrate step of a build writes, so a window on the same
# build does without it. A Cloud SQL instance gets no vacuum, since a run without the hold gives none.
held_priorities_vacuum() {
  ! held_outside || return 0
  [ "$(state '.dispatch_commit != null and .copy.priorities_vacuumed == .dispatch_commit')" != true ] || return 0
  [ "$(psql_at dispatch "select to_regclass('public.priority_members') is not null")" != t ] ||
    psql_maintenance dispatch 'vacuum (analyze) public.priority_members' >/dev/null || die "tenfold: vacuuming priority_members after the migrate step failed"
  state_set '.copy.priorities_vacuumed = .dispatch_commit'
}

held_copy_check() {
  local copy_id
  postgres_up
  put_loadgen
  copy_id=$(kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" | jq -er .copy_id) ||
    die "tenfold: reading the finished copy's id from $COPY_DIR/copy.json in the runner failed, so no server was started"
  reuse_check_complete "$copy_id" tenfold
}

held_copy_up() {
  local file=$RUN_DIR/tmp/held-copy.json
  held_copy_check
  if [ "$(state '.copy_up == true and .window_open == null')" = true ] && [ -n "$(find_pod dispatch 2>/dev/null)" ]; then return 0; fi
  state_set 'del(.copy_up)'
  stop_copy
  held_window_clear
  postgres_up
  kube_read exec "$RUNNER_POD" -c runner -- cat "$COPY_DIR/copy.json" >"$file" ||
    die "tenfold: reading the finished copy's record $COPY_DIR/copy.json from the runner failed, so Dispatch was not started"
  copy_file_search_set
  reuse_copy_run "$file"
  held_priorities_vacuum
  state_set '.copy_up = true'
}

held_window_clear() {
  local open
  open=$(state '.window_open // empty')
  [ -n "$open" ] || return 0
  note "tenfold: window $open did not end, so each of its runner jobs stops first"
  # shellcheck disable=SC2016 # expanded by the runner's sh
  runner_exec sh -c 'cd /work/logs || exit 0
for f in *-"$1".pid; do [ -f "$f" ] && [ ! -e "${f%.pid}.rc" ] && read -r pid <"$f" && kill -TERM "$pid" 2>/dev/null; done
exit 0' sh "$open" || die "tenfold: stopping the runner jobs of window $open failed"
}

held_window_gone() {
  local open left due=$((EPOCHSECONDS + RUNNER_STOP_GRACE_SECONDS))
  open=$(state '.window_open // empty')
  [ -n "$open" ] || return 0
  while :; do
    # shellcheck disable=SC2016 # expanded by the runner's sh
    left=$(runner_exec sh -c 'cd /work/logs || exit 0
for f in *-"$1".pid; do [ -f "$f" ] && [ ! -e "${f%.pid}.rc" ] && read -r pid <"$f" && kill -0 "$pid" 2>/dev/null && echo "${f%.pid}"; done
exit 0' sh "$open") || die "tenfold: reading the runner jobs of window $open failed, so the run's NATS stays"
    [ -n "$left" ] || return 0
    ((EPOCHSECONDS < due)) ||
      die "tenfold: $RUNNER_STOP_GRACE_SECONDS s after their SIGTERM the runner jobs $(tr '\n' ' ' <<<"$left")of window $open still run, so the run's NATS stays"
    sleep 2
  done
}

held_run() {
  local step steps=(load copy)
  [ "${OPT[database]}" != cloudsql ] || steps=(copy)
  HELD_ARGS=("$@") HELD_KEEP="" RUN_TAKEN=""
  trap held_exit EXIT
  exit_on_signal
  [ -z "${OPT[snapshot-class]:-}" ] || snapshot_right_check
  if [ -n "${OPT[take-over]:-}" ]; then
    nats_image_check tenfold
    listener_sizes tenfold >/dev/null
    held_take_over "${OPT[take-over]}"
    if held_bus_differs; then
      state_set 'del(.steps.bus, .steps.start)'
      steps+=(bus)
    elif [ "$(state '.steps.bus != null and .steps.bus.ended_at == null')" = true ]; then
      state_set 'del(.steps.start)'
      steps+=(bus)
    fi
  else
    up_run
    replay_mix_hooks_check
    run_state_keep
  fi
  # A child process restores the dump, so state.json did not name it when this process read the run.
  # shellcheck disable=SC2034 # cluster.sh's source_private reads it
  SOURCE_DATA=1
  [ -z "${OPT[snapshot-class]:-}" ] || steps+=(snapshot)
  steps+=(start)
  for step in "${steps[@]}"; do held_step "$step"; done
  if [ -n "${OPT[hold-before-window]:-}" ] && [ -z "$(held_step_at hold)" ]; then
    held_wait "the copy is ready, and --hold-before-window holds it before its window"
    held_step_end hold '{}'
  fi
  held_step window
  HELD_KEEP=""
  down_run
  RUN_TAKEN=""
}

held_exit() {
  local rc=$? name
  trap - EXIT
  if [ -n "$HELD_CHILD" ]; then
    kill -TERM "$HELD_CHILD" 2>/dev/null || true
    wait "$HELD_CHILD" 2>/dev/null || true
  fi
  checker_tmp_remove
  if [ -n "${RUN_TAKEN:-}" ] && [ -n "$HELD_KEEP" ]; then
    isolated run_state_keep
    rm -f -- "$RUN_DIR/held"
    for name in sampler heartbeat; do stop_daemon "$name"; done
    note "tenfold: exiting with status $rc; run $RUN's copy, its pods and the lock stay. Go on from a new Job${RUN_NAME:+ of the same name (run-job --own-names --name $RUN_NAME)} with tenfold --take-over $RUN and this run's flags, or remove it with cluster.sh down --namespace $NS --run $RUN (--discard-copy where no snapshot of it is ready to use)"
  elif [ -n "${RUN_TAKEN:-}" ]; then
    note "tenfold: exiting with status $rc; tearing run $RUN down"
    isolated down_run
    ((ISOLATED_RC == 0)) || note "tenfold: down failed; run: cluster.sh down --namespace $NS --run $RUN"
  fi
  exit "$rc"
}

# The proof of the clean stop is kept before the new Postgres is applied, so a take-over that ends in
# between is gone on with by the next one.
held_postgres_private() {
  # shellcheck disable=SC2034 # cluster.sh's source_private reads it
  local sessions SOURCE_DATA=1
  if [ -z "$(state '.postgres_log.stopped_at // empty')" ]; then
    postgres_up
    ! pg_logs_privately || return 0
    if [ "$(state '.steps.load.ended_at != null and .steps.copy.ended_at == null and (.copy_stages // {}) == {}')" != true ]; then
      note "tenfold: the run's Postgres writes its log to its container's output, and it stays, since the restore has not ended or the copy has begun to write"
      return 0
    fi
    stop_copy
    sessions=$(psql_at postgres "select count(*) from pg_stat_activity where backend_type = 'client backend' and pid <> pg_backend_pid()") ||
      die "tenfold: reading the sessions of the copy's Postgres failed, so it was not stopped"
    [ "$sessions" = 0 ] || die "tenfold: $sessions other sessions are connected to the copy's Postgres, so it was not stopped"
    psql_maintenance postgres checkpoint >/dev/null || die "tenfold: the checkpoint before Postgres's stop failed, so it was not stopped"
    postgres_down
    # shellcheck disable=SC2016 # $t is jq's variable
    state_set '.postgres_log = {stopped_at: $t}' --arg t "$(utc_now)"
    run_state_keep
  fi
  [ -z "$(state '.postgres_log.started_at // empty')" ] || return 0
  apply_manifest postgres.yaml
  postgres_up
  pg_logs_privately || die "tenfold: the copy's Postgres does not write its log to $PG_LOG_FILE after its new start"
  # shellcheck disable=SC2016 # $t is jq's variable
  state_set '.postgres_log.started_at = $t' --arg t "$(utc_now)"
  run_state_keep
  note "tenfold: the copy's Postgres shut down cleanly by $(state .postgres_log.stopped_at) and runs on the same claim since $(state .postgres_log.started_at), its log on its pod's private volume"
}

held_take_over() {
  local run=$1 lock lock_run holder uid pod kept log patch began runner_seconds loadgen_src=${LOADTEST_CLUSTER_LOADGEN:-$INCLUSTER_LOADGEN}
  valid run "$run" || die "tenfold: --take-over '$run' is not a run id cluster.sh makes"
  [ -n "${POD_UID:-}" ] || die "tenfold: --take-over needs POD_UID, this pod's uid, which the lock names its holder by"
  lock=$(kube_lock_get)
  lock_run=$(jq -r '.data.run // ""' <<<"${lock:-null}")
  [ "$lock_run" = "$run" ] ||
    die "tenfold: --take-over $run: the lock $LOCK in $NS names ${lock_run:-no run}, so run $run holds no copy there; nothing was changed"
  holder=$(jq -r '.data."holder-pod" // ""' <<<"$lock")
  uid=$(jq -r '.data."holder-uid" // ""' <<<"$lock")
  pod=$(kube get pod "$holder" --ignore-not-found -o json) ||
    die "tenfold: --take-over $run: kubectl could not read the holder's pod $holder, so whether it still runs is not known; nothing was changed"
  [ -z "$pod" ] || [ "$(jq -r .metadata.uid <<<"$pod")" != "$uid" ] || [[ $(jq -r .status.phase <<<"$pod") =~ ^(Succeeded|Failed)$ ]] ||
    die "tenfold: --take-over $run: its holder, pod $holder, still runs; end it first with cluster.sh next --namespace $NS -- release in that pod. Nothing was changed"
  kept=$(kube get secret "$RUN_STATE_SECRET" --ignore-not-found -o json) ||
    die "tenfold: --take-over $run: kubectl could not read the Secret $RUN_STATE_SECRET; nothing was changed"
  # shellcheck disable=SC2016 # $l is jq's variable
  [ "$(jq -r --arg l "$RUN_LABEL" '.metadata.labels[$l] // ""' <<<"${kept:-null}")" = "$run" ] ||
    die "tenfold: --take-over $run: the Secret $RUN_STATE_SECRET holds no state of it, so only cluster.sh down --run $run can act on it; nothing was changed"
  set_run "$run"
  (umask 077 && mkdir -p -- "$RUN_DIR/logs" "$RUN_DIR/tmp" "$RUN_DIR/steps" "$RUN_DIR/stage-logs" &&
    jq -r '.data["state.json"] | @base64d' <<<"$kept" >"$STATE") || die "tenfold: --take-over $run: writing $STATE failed; nothing was changed"
  [ "$(state .run)" = "$run" ] || die "tenfold: --take-over $run: the kept state.json is of run $(state .run); nothing was changed"
  [ -z "${OPT[dispatch-commit]:-}" ] || [ "$(state .dispatch_commit)" = "${OPT[dispatch-commit]}" ] ||
    die "tenfold: --take-over $run: the copy runs Dispatch at $(state .dispatch_commit), not --dispatch-commit ${OPT[dispatch-commit]}; nothing was changed"
  began=$(kube get job "${P}runner" -o 'jsonpath={.status.startTime}') && began=$(date -u -d "$began" +%s) ||
    die "tenfold: --take-over $run: reading when the runner Job started failed; nothing was changed"
  runner_seconds=$((EPOCHSECONDS - began + ${JOB_DEADLINE_SECONDS:-$RUNNER_DEADLINE_SECONDS}))
  HOLDER_POD=$(hostname)
  # shellcheck disable=SC2016 # $r, $u, $p, $me and $t are jq's variables
  patch=$(jq -nc --arg r "$run" --arg u "$uid" --arg p "$HOLDER_POD" --arg me "$POD_UID" --arg t "$(utc_now)" \
    '[{op: "test", path: "/data/run", value: $r}, {op: "test", path: "/data/holder-uid", value: $u}, {op: "replace", path: "/data/holder-pod", value: $p},
      {op: "replace", path: "/data/holder-uid", value: $me}, {op: "replace", path: "/data/heartbeat", value: $t}]')
  kube patch configmap "$LOCK" --type json -p "$patch" >/dev/null ||
    die "tenfold: --take-over $run: the lock $LOCK changed while this Job took it, so nothing else was changed"
  RUN_TAKEN=1 HELD_KEEP=1
  set_run "$run"
  kube patch job "${P}runner" --type merge -p "{\"spec\":{\"activeDeadlineSeconds\":$runner_seconds}}" >/dev/null ||
    die "tenfold: --take-over $run: the runner Job would end with the first Job's deadline, and kubectl could not move it to this Job's"
  # shellcheck disable=SC2016 # $p, $n, $s and $i are jq's variables
  state_set '.holder_pod = $p | .pid_ns = $n | .runner_deadline_seconds = $s | if $i == "" then . else .github_fake.image = $i end
      | .migrate_jobs[]?.log_lost = true' \
    --arg p "$HOLDER_POD" --arg n "$(pid_ns)" --argjson s "$runner_seconds" --arg i "${OPT[github-fake-image]:-}"
  register_command
  unindexed_documents_keep
  install -m 755 -- "$loadgen_src" "$LOADGEN" || die "tenfold: --take-over $run: copying this image's loadgen $loadgen_src failed"
  install -m 755 -- "${LOADTEST_CLUSTER_FIXTUREBUCKETS:-$INCLUSTER_FIXTUREBUCKETS}" "$FIXTUREBUCKETS" ||
    die "tenfold: --take-over $run: copying this image's fixturebuckets failed"
  run_samples_put
  [ -z "${OPT[legion-sample]:-}" ] || install -m 600 -- "${OPT[legion-sample]}" "$RUN_DIR/tmp/legion-sample.json" ||
    die "tenfold: --take-over $run: copying --legion-sample into $RUN_DIR/tmp failed"
  [ -z "${OPT[github-fake-graphql-costs]:-}" ] || install -m 600 -- "${OPT[github-fake-graphql-costs]}" "$RUN_DIR/tmp/github-fake-graphql-costs.json" ||
    die "tenfold: --take-over $run: copying --github-fake-graphql-costs into $RUN_DIR/tmp failed"
  ensure_daemons
  [ "$(state '.listeners == null')" != true ] || apply_manifest dispatch-listener.yaml
  held_postgres_private
  put_loadgen
  [ "$(state '.steps.copy.ended_at != null and .steps.copy.passed_over != true')" != true ] || held_copy_check
  for log in $(state 'select(.from_snapshot == null) | (.copy.migrate_jobs // {})[] | select(.log_lost | not) | .log'); do
    kube_read exec "$RUNNER_POD" -c runner -- cat "$STAGE_LOG_DIR/$log" >"$RUN_DIR/stage-logs/$log" ||
      die "tenfold: --take-over $run: reading the copy's migrate Job log $log from the runner failed"
  done
  run_state_keep
  note "tenfold: this pod, $HOLDER_POD, took run $run over from pod $holder; steps ended: $(state '[(.steps // {}) | to_entries[] | select(.value.ended_at) | .key] | join(", ")')"
}

cmd_next() {
  local a seen=0 outer=() inner=() tmp
  for a in "$@"; do
    if ((seen == 0)) && [ "$a" = -- ]; then seen=1; continue; fi
    if ((seen == 0)); then outer+=("$a"); else inner+=("$a"); fi
  done
  parse "namespace run" "" "${outer[@]}"
  positional 0 "no positional arguments before --"
  case ${inner[0]:-} in
    repeat | go-on | release) ((${#inner[@]} == 1)) || die "next: ${inner[0]} takes no arguments" ;;
    down) [[ "${inner[*]}" =~ ^down(\ --discard-copy)?$ ]] || die "next: down takes no argument but --discard-copy" ;;
    window) valid step "${inner[1]:-}" || die "next: window needs a NAME of letters, digits, '.', '_' and '-'" ;;
    copy | snapshot | start | replay-mix) ;;
    *) die "next: '${inner[0]:-}' is no command of a held tenfold: give repeat, go-on, window, copy, snapshot, start, replay-mix, release or down after --" ;;
  esac
  use_run
  [[ ${inner[0]} != copy && ${inner[0]} != snapshot ]] || ! held_outside ||
    die "next: run $RUN's Postgres is a Cloud SQL instance, which a held run does not stop, copy or snapshot, so it takes no ${inner[0]}; nothing was given to it"
  [ -f "$RUN_DIR/held" ] || die "next: tenfold holds run $RUN only where its log says HOLD, and it does not now; nothing was given to it"
  tmp=$(mktemp "$RUN_DIR/.next.XXXXXX") || die "next: making a temporary file in $RUN_DIR failed"
  jq -nc '$ARGS.positional' --args -- "${inner[@]}" >"$tmp" || die "next: writing the command failed"
  if ! ln -- "$tmp" "$RUN_DIR/next.json" 2>/dev/null; then
    rm -f -- "$tmp"
    die "next: another command waits already; nothing was given to the held tenfold"
  fi
  rm -f -- "$tmp"
  note "next: the held tenfold of run $RUN takes it within $HOLD_POLL_SECONDS s; its output is in the Job's log"
}
