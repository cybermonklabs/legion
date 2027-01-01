# shellcheck shell=bash
# shellcheck disable=SC2154 # cluster.test.sh, which sources this file, sets here, tmp and real_path

# campaign_end_group GROUP: the cases of one group of campaign-end-test.py, each on a campaign, a Cloud SQL and a namespace of its own.
campaign_end_group() {
  local out
  out=$(PATH=$real_path python3 -I "$here/campaign-end-test.py" "$1") || fail "the clean-up of a campaign, group $1:"$'\n'"$out"
  pass "the clean-up of a campaign, group $1: $(tr '\n' ' ' <<<"$out")"
}
part_campaign_end_ends() { campaign_end_group ends; }
part_campaign_end_waits() { campaign_end_group waits; }
part_campaign_end_clock() { campaign_end_group clock; }
part_campaign_end_deletes() { campaign_end_group deletes; }
part_campaign_end_nodes() { campaign_end_group nodes; }
part_campaign_end_instances() { campaign_end_group instances; }
part_campaign_end_names() { campaign_end_group names; }
part_campaign_end_unknown() { campaign_end_group unknown; }
part_campaign_end_kept() { campaign_end_group kept; }

# end_job_case WHAT CODE MADE WORDS ARG...: end-job.sh with the options of a good call and then ARG... ends with CODE, says WORDS, and made the Job or not.
end_job_case() {
  local what=$1 code=$2 made=$3 words=$4 out got=0 dir=$tmp/end-job
  shift 4
  rm -f "$dir/made"
  out=$(PATH=$dir:$real_path bash "$here/end-job.sh" --campaign c9502 --at "$(date -u -d '+5 hours' +%Y-%m-%dT%H:%M:%SZ)" --namespace loadtest --image "x@sha256:$(printf '0%.0s' {1..64})" \
    --instance-prefix scratch- --tool-configmap scratch-tool --tool-key tool.py "$@" 2>&1) || got=$?
  [ "$got" = "$code" ] || fail "end-job.sh, $what: it ended with $got, not $code: ${out:0:300}"
  grep -qF -- "$words" <<<"$out" || fail "end-job.sh, $what: it did not say '$words': ${out:0:300}"
  [ "$([ -s "$dir/made" ] && echo made || echo none)" = "$made" ] || fail "end-job.sh, $what: the Job is not '$made'"
}

part_campaign_end_start() {
  local dir=$tmp/end-job reads="x campaign-end: READS the namespace loadtest"
  mkdir "$dir"
  cat >"$dir/kubectl" <<'IN'
#!/usr/bin/env bash
case "$*" in
  *" get "*) [ "$NAMES" != unread ] || exit 1; printf 'job.batch/%s\n' $NAMES ;;
  *" create "*) cat >"$(dirname "$0")/made" ;;
  *" wait "*) exit "$NOT_READY" ;;
  *" logs "*) echo "$SAYS" ;;
esac
IN
  printf '#!/bin/sh\n' >"$dir/sleep"
  chmod +x "$dir/kubectl" "$dir/sleep"
  export NAMES="other-x c9502-records" NOT_READY=0 SAYS=$reads
  end_job_case "a good call" 0 made "the leading Job may start now" --create
  [ "$(jq -r '[.metadata.name, .spec.template.spec.serviceAccountName, .spec.activeDeadlineSeconds >= 9 * 3600 - 60] | map(tostring) | join(" ")' "$dir/made")" = "clean-c9502 dispatch-scratch-runner true" ] ||
    fail "end-job.sh made another Job than clean-c9502, as another account, or with less than 4 hours after the end"
  NAMES=unread end_job_case "without --create" 0 none '"clean-c9502"'
  NOT_READY=1 end_job_case "a pod that does not run" 1 made "do not start the leading Job" --create
  SAYS="x campaign-end: cannot read the namespace; tries again" end_job_case "a pod that cannot read the namespace" 1 made "do not start the leading Job" --create
  NAMES="other-x c95021-d1-c1" end_job_case "an ID that begins another campaign's name" 2 none "is the beginning of another name: job.batch/c95021-d1-c1" --create
  NAMES="dispatch-copy-c9502b-x" end_job_case "the same behind a word" 2 none "is the beginning of another name" --create
  NAMES=unread end_job_case "a namespace that cannot be listed" 2 none "could not be listed" --create
  end_job_case "an ID of four characters" 2 none "is not c and 4 hex digits" --campaign c950 --create
  end_job_case "an option that is none" 2 none "is not an option" --lead c9502-lead --create
  end_job_case "a wait that is no number" 2 none "is no number of seconds" --after-wait 12h --create
  end_job_case "an end that has passed" 2 none "has passed" --at 2026-12-30T00:00:00Z --create
  end_job_case "an end that is no time" 2 none "is no time" --at tomorrow --create
  end_job_case "a kept copy that is no copy's key" 2 none "is not d<dump>-c<copy>" --keep-copy c9502-d1-c1 --create
  end_job_case "an image without a digest" 2 none "is no image by digest" --image x:latest --create
  end_job_case "no prefix of the instances" 2 none "--instance-prefix is required" --instance-prefix "" --create
  pass "end-job.sh makes the clean-up's Job, returns once its pod has read the namespace, and refuses an ID that begins another name and each option it cannot use"
}
