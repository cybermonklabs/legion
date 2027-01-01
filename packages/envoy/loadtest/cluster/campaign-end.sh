#!/usr/bin/env bash
# campaign-end.sh: the one command of the Job clean-<ID>, which end-job.sh makes beside a campaign's leading Job. It waits for the campaign's end and
# then deletes everything in the namespace and in Cloud SQL that is named for the campaign. It needs nobody. It ends with 1 while something is
# left, and the Job starts it again. The time at which the deletion began stands on the Job itself, so a second pod goes on with it. end-job.sh reads its
# log for the line READS.
set -uo pipefail
: "${CAMPAIGN:?}" "${AT:?}" "${SELF:?}" "${TOOL_JOB:?}" "${NAMESPACE:?}"
AFTER_LEAD=${AFTER_LEAD:-7200} AFTER_WAIT=${AFTER_WAIT:-43200} LIMIT=${LIMIT:-3300} FORCE_AFTER=${FORCE_AFTER:-120} POLL=${POLL:-60} STEP=${STEP:-5}
mark=campaign-end/started ready_mark=dispatch-loadtest/ready-copy leads=dispatch-loadtest/role=campaign-lead
own="^(migrate-|dispatch-copy-|dispatch-copy-prepared-|word-|data-)?$CAMPAIGN-"
# The Secret with the login of the prepared copy that --keep-copy names. It stays where the instances' Job finds that copy marked as ready.
login=${KEEP:+dispatch-copy-prepared-$CAMPAIGN-$KEEP-}
works=jobs.batch,statefulsets.apps,deployments.apps,pods
all=$works,services,configmaps,secrets,volumesnapshots.snapshot.storage.k8s.io,persistentvolumeclaims
declare -A deleted=()
export TZ=UTC
now() { printf '%(%s)T' -1; }
utc() { printf '%(%Y-%m-%dT%H:%M:%SZ)T' "$1"; }
say() { printf '%(%Y-%m-%dT%H:%M:%SZ)T campaign-end: %s\n' -1 "$*"; }
nap() { sleep "$1" & wait "$!"; }
trap 'exit 143' TERM
# With --request-timeout, kubectl in a pod leaves the pod's own account aside and asks localhost:8080, so the bound stands around it.
kube() { timeout 90 kubectl --namespace "$NAMESPACE" "$@"; }
[[ $CAMPAIGN =~ ^c[0-9a-f]{4}$ ]] && at=$(date -u -d "$AT" +%s) || { say "refused: campaign '$CAMPAIGN', end '$AT'; nothing was deleted"; exit 2; }

# named KINDS [LABEL]: kind/name of each of the campaign's objects, in the order of KINDS.
# Names alone: with their content the namespace's objects are 18 MB, and its Secrets have no place here.
named() { kube get "$1" --selector "${2:-}" --output name | awk -F/ -v own="$own" -v login="$login" '$2 ~ own && (login == "" || $1 != "secret" || index($2, login) != 1)'; }

# strangers: each Secret, claim and snapshot whose name, label or campaign's annotation holds the ID as a whole part. Asked once all that own finds is
# gone, so each is of a form that this does not know, and it still costs or still holds what is private.
strangers() {
  kube get secrets,persistentvolumeclaims,volumesnapshots.snapshot.storage.k8s.io --no-headers \
    --output 'custom-columns=KIND:.kind,NAME:.metadata.name,CAMPAIGN:.metadata.annotations.dispatch-loadtest/campaign,LABELS:.metadata.labels' |
    awk -v id="$CAMPAIGN" -v login="$login" 'login != "" && $1 == "Secret" && index($2, login) == 1 {next} $0 ~ "(^|[^a-z0-9])" id "([^a-z0-9]|$)" {print $1 "/" $2}'
}

# lead: "running", or when and how the last leading Job ended, or nothing where there is none. Its end code stands in the Job's own condition, since its
# pod goes with the node: only a stop that waits fails the Job by its podFailurePolicy.
lead() {
  kube get jobs.batch --selector "$leads" --output json | jq -r --arg own "$own" '
    [.items[] | select(.metadata.name | test($own)) | [.status.conditions[]? | select(.status == "True" and (.type == "Complete" or .type == "Failed"))][0]]
    | if any(. == null) then "running" elif length == 0 then "" else max_by(.lastTransitionTime)
      | "\(.lastTransitionTime) \(if .type == "Complete" or (.reason | IN("BackoffLimitExceeded", "DeadlineExceeded")) then "ended" else "waits" end)" end'
}

# fits NAMES: a second check, apart from the pattern that found them: each name has to begin with one of six fixed words, compared letter by letter.
# Where one does not, the pod ends with 3 and none of NAMES is deleted.
fits() {
  local one name word
  [ -n "$1" ] || return 0
  while read -r one; do
    name=${one#*/}
    for word in "" migrate- dispatch-copy- dispatch-copy-prepared- word- data-; do
      [ "${name:0:$((${#word} + ${#CAMPAIGN} + 1))}" != "$word$CAMPAIGN-" ] || continue 2
    done
    say "REFUSED: $one does not begin with $CAMPAIGN-, alone or after migrate-, dispatch-copy-, dispatch-copy-prepared-, word- or data-; none of these is deleted, and this pod deleted ${#deleted[@]} before"
    exit 3
  done <<<"$1"
}

# clear WHAT KINDS [LABEL]: deletes until a listing finds nothing. Pods that are still there after FORCE_AFTER seconds, as on a lost node, go by force.
clear() {
  local began=$SECONDS left="not listed" one pods others grace
  while ((SECONDS < limit)); do
    if left=$(named "$2" "${3:-}"); then
      [ -n "$left" ] || return 0
      fits "$left"
      pods=() others=() grace=(--grace-period=30)
      ((SECONDS - began < FORCE_AFTER)) || grace=(--grace-period=0 --force)
      while read -r one; do
        [ -n "${deleted[$one]-}" ] || say "deleting $one"
        deleted[$one]=1
        case $one in pod/*) pods+=("$one") ;; *) others+=("$one") ;; esac
      done <<<"$left"
      ((${#others[@]} == 0)) || kube delete "${others[@]}" --ignore-not-found --wait=false >/dev/null || :
      ((${#pods[@]} == 0)) || kube delete "${pods[@]}" --ignore-not-found --wait=false "${grace[@]}" >/dev/null 2>&1 || :
    fi
    nap "$STEP"
  done
  say "STILL THERE after $LIMIT s, $1: $(tr '\n' ' ' <<<"$left")"
  return 1
}

say "waits for the end of campaign $CAMPAIGN: $AT, or $AFTER_LEAD s after its leading Job ended, or $AFTER_WAIT s after it stopped to wait or went away, with no new one running"
until named "$all" >/dev/null && kube get "job/$SELF" --output name >/dev/null; do
  ((SECONDS < LIMIT)) || exit 1
  say "cannot read the namespace; tries again"
  nap "$STEP"
done
say "READS the namespace $NAMESPACE"
seen="" ended="" how="" told="" why="its fixed end $AT"
while started=$(kube get "job/$SELF" --output json | jq -r --arg mark "$mark" '.metadata.annotations[$mark] // ""') || started=""; [ -z "$started" ] && (($(now) < at)); do
  if last=$(lead); then
    case $last in
      running) seen=1 ended="" how="" ;;
      "") [ -z "$seen" ] || { ended=${ended:-$(now)} how=${how:-"went away"}; } ;;
      *) seen=1 ended=$(date -u -d "${last% *}" +%s) how=${last#* } ;;
    esac
    [ "$how" = ended ] && bound=$AFTER_LEAD || bound=$AFTER_WAIT
    if [ -z "$ended" ] && [ -n "$told" ]; then say "a leading Job runs again; the clock starts anew at its end" && told=""; fi
    if [ -n "$ended" ] && [ "$told" != "$how $ended" ] && kept=$(named persistentvolumeclaims); then
      say "the leading Job: $how, $(utc "$ended"); KEEPS EVERYTHING until $(utc "$((ended + bound < at ? ended + bound : at))"), these claims too: $(tr '\n' ' ' <<<"$kept")"
      told="$how $ended"
    fi
    if [ -n "$ended" ] && (($(now) - ended >= bound)); then why="its leading Job: $how, $(utc "$ended"), over $bound s ago" && break; fi
  fi
  left=$((at - $(now)))
  nap "$((left < 1 ? 1 : left < POLL ? left : POLL))"
done
if [ -n "$started" ]; then
  date -u -d "$started" >/dev/null 2>&1 || started=$(utc "$(now)")
  say "goes on with the deletion that began at $started"
else
  started=$(utc "$(now)")
  kube annotate "job/$SELF" "$mark=$started" --overwrite >/dev/null || say "the start could not be written on the Job"
  say "BEGINS: $why"
fi

limit=$((SECONDS + LIMIT))
until found=$(named "$all"); do ((SECONDS < limit)) || exit 1; nap "$STEP"; done
say "$(grep -c . <<<"$found") objects are named for $CAMPAIGN: $(tr '\n' ' ' <<<"$found")"
fits "$found"
kube get persistentvolumeclaims --output json | jq -r --arg name "$own" '.items[] | select(.metadata.name | test($name)) | "claim \(.metadata.name) lies on disk \(.spec.volumeName // "(none)")"' | while read -r one; do say "$one"; done || say "the disks of the claims could not be listed"
clear "the leading Job" jobs.batch,pods "$leads" || exit 1
say "the leading Job and its pod are gone"
# The campaign marks the copy's own Job once it has read that the copy is ready. That Job goes next, so this Job takes the mark before, for a later pod.
ready=""
while [ -n "$KEEP" ]; do
  ready=$(kube get jobs.batch --output json | jq -r --arg mark "$ready_mark" --arg self "$SELF" --arg copy "$CAMPAIGN-$KEEP" \
    '[.items[] | select(.metadata.name | IN($self, $copy)) | .metadata.annotations[$mark] // empty][0] // ""') &&
    { [ -z "$ready" ] || kube annotate "job/$SELF" "$ready_mark=$ready" --overwrite >/dev/null; } && break
  ((SECONDS < limit)) || { say "STILL THERE after $LIMIT s: whether the copy $KEEP is ready could not be read or written here, so nothing else was deleted"; exit 1; }
  nap "$STEP"
done
TOOL_JOB=$(jq --arg ready "$ready" '.spec.template.spec.containers[0].env += [{name: "READY_COPY", value: $ready}]' <<<"$TOOL_JOB") || exit 1
clear "what makes objects" "$works" || exit 1
say "no Job and no pod is left"
tool="" state=""
while ((SECONDS < limit)); do
  [ -n "$tool" ] || tool=$(kube create --filename - --output name <<<"$TOOL_JOB") || tool=""
  clear "the rest" "$all" || exit 1
  [ -z "$tool" ] || state=$(kube get "$tool" --output json | jq -r '[.status.conditions[]? | select(.status == "True").type] | if any(. == "Complete") then "done" elif any(. == "Failed") then "failed" else "" end')
  case $state in
    done) break ;;
    failed) say "the instances' Job $tool failed; starts another"; kube logs "$tool" --tail 20 || :; tool="" state="" ;;
  esac
  nap "$STEP"
done
[ "$state" = done ] || { say "STILL THERE after $LIMIT s: the instances' Job ${tool:-(none)} has not ended"; exit 1; }
report=""
until [[ $report == *"clear-instances: ENDS $CAMPAIGN"* ]] && unknown=$(strangers); do
  ((SECONDS < limit)) || { say "what else carries $CAMPAIGN could not be read"; exit 1; }
  nap "$STEP"
  report=$(kube logs --selector "batch.kubernetes.io/job-name=${tool#*/}" --tail -1) || report=""
done
printf '%s\n' "$report"
stays=$(sed -n 's/^.*clear-instances: KEEPS //p' <<<"$report")
if [ -n "$login" ] && [ -z "$stays" ]; then
  login=""
  clear "the Secret of the copy $KEEP, which was not finished" secrets || exit 1
fi
unknown+=$(sed -n 's/^.*clear-instances: UNKNOWN FORM / Instance\//p' <<<"$report" | tr -d '\n')
large=$(sed -n 's/^.*clear-instances: \(LARGE MACHINE STAYS\)/\1/p' <<<"$report")
[ -z "$large" ] || say "$large"
[ -z "$unknown" ] || { say "NOT EVERYTHING IS GONE: $(tr '\n' ' ' <<<"$unknown") still there; each carries $CAMPAIGN in a form that this does not know, and none of them was deleted"; exit 1; }
[ -z "$large" ] || exit 1
end=$(now)
say "DONE $CAMPAIGN: nothing named for it is left in $NAMESPACE or in Cloud SQL${stays:+ but the kept copy and its Secret: $stays}; began $started, ended $(utc "$end"), $((end - $(date -u -d "$started" +%s))) s; this pod deleted ${#deleted[@]} objects"
