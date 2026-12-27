#!/usr/bin/env bash
# make-manifest.sh: the frozen set's parts, one JSON line each, on stdout (submitter.sh's header
# names the fields). Nothing in it names a head or a base: each render line reads HEAD, BASE and
# the other parameters of the run's run.conf when the submitter renders it. est_secs is each Job's
# length from its last measured runs (fastchecks-proposal.md section 3), jobs the Jobs its chain may
# run within v29's re-run caps and the freeze's one run more after an eviction, and chain_secs
# their product, the order of submission: the longest chain first.
set -euo pipefail
# The machine type and CPU platform every c-shaped Job runs on, named here, before any Job starts.
: "${CSHAPED_MACHINE_TYPE:?name the machine type of the c-shaped Jobs}" "${CSHAPED_CPU_PLATFORM:?name their CPU platform}"
F='$FROZEN'
part() { # part <id> <check> <part> <est_secs> <jobs> <timed> <render> <log> <end_re> [extra JSON]
  jq -nc --arg id "$1" --arg check "$2" --arg part "$3" --argjson est "$4" --argjson jobs "$5" --argjson timed "$6" \
    --arg render "$7" --arg log "$8" --arg end_re "$9" --argjson extra "${10:-{\}}" \
    '{id: $id, check: $check, part: $part, est_secs: $est, jobs: $jobs, chain_secs: ($est * $jobs), timed: $timed,
      render: $render, log: $log, end_re: $end_re} + $extra'
}
rt_end='^LEGION_REMOTE_TEST_EXIT='

# c-limits, c-boot-read and c-v1-same: the four Jobs of the limits harness's split (parts.sh), each
# restoring the base's copy LIMITS_COPY. est_secs from fastchecks-proposal.md's table: setup (pod,
# builds, restore with its gates) about 1,000 s, then H9's phases. Each Job's evidence is its phases'
# uploads, 02-template's copy-restored.json (the copy's sha256 and lineage) among them.
part climits-lv c-limits "L-V: readback, c-v1-same's captures and comparison, c-boot-read's cases, on the copy" 3447 2 true \
  "bash $F/render/climits.sh lv" cloudlog '^IR-(DONE|FAILED) ' '{"evidence_re": "^IR-UPLOADED "}'
part climits-lb c-limits "L-B: readback, the base's dry pass and window, on the copy" 5873 2 true \
  "bash $F/render/climits.sh lb" cloudlog '^IR-(DONE|FAILED) ' '{"evidence_re": "^IR-UPLOADED "}'
part climits-lh c-limits "L-H: head-boot, the head's dry pass, the fill window and 30 minutes (c-limits, c-boot-read's windows), on the copy" 8391 2 true \
  "bash $F/render/climits.sh lh" cloudlog '^IR-(DONE|FAILED) ' '{"evidence_re": "^IR-UPLOADED "}'
part climits-lc c-limits "L-C: the head's dry pass and the delayed control's window, on the copy" 8190 2 true \
  "bash $F/render/climits.sh lc" cloudlog '^IR-(DONE|FAILED) ' '{"evidence_re": "^IR-UPLOADED "}'
# c-v1-same's #6916 sentence: the limits harness's part L-6916 on the copy built at #6916's parent
# 5ac82ddc (the architect's option B). est_secs: setup about 1,000 s, readback 610 s, both servers'
# captures about 700 s and 570 s (infra-7290-freeze-v1same6916h-n9qlh), rounded to 2,900. Untimed: it
# compares bodies.
part v1same6916 c-v1-same "L-6916: #6916's merge 2fce6370 against its parent 5ac82ddc over the frozen head's route list, on the 5ac82ddc copy" 2900 2 false \
  "bash $F/render/v1same6916.sh" cloudlog '^IR-(DONE|FAILED) ' '{"evidence_re": "^IR-UPLOADED "}'

# c-shaped: the record, the second control and the calibration, each split as split.json splits it.
for role in record control calibration; do
  for p in a b c; do
    case $role/$p in
      */a) est=8327 kinds="first (and until)" ;;
      */b) est=8477 kinds=minute ;;
      record/c) est=6212 kinds="comment, warm; the stored sets, the new page's sets with no stored count, the fill, the sweep and controls 1, 3, 4, 6" ;;
      */c) est=3408 kinds="comment, warm" ;;
    esac
    part "cshaped-$role-$p" c-shaped "$role part $p: $kinds" "$est" 3 true "bash $F/render/cshaped.sh $role $p" cloudlog \
      '-EVIDENCE (gs://|FAILED)' "$(jq -nc --arg role "$role" --arg p "$p" --arg a "bash $F/analyze/cshaped.sh" --arg type "$CSHAPED_MACHINE_TYPE" --arg cpu "$CSHAPED_CPU_PLATFORM" \
        '{role: $role, split_part: $p, evidence_re: "-EVIDENCE gs://", analyze: $a, place: {type: $type, cpu: $cpu, container: "run"}}')"
  done
done

# c-page: the 27 timed queue lines, the four trace lines, the larger sample's Jobs, whose number is
# fixed before the first of them starts, and the two Bazel lines. A trace Job decides
# no time, but it is marked timed so that it is placed on no node that runs a timed Job.
for line in v25ct v25cn v25it v25in; do part "cpage-$line" c-page "status move at 100 turns ($line)" 5500 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
for line in v25fct v25fcn v25fit v25fin; do part "cpage-$line" c-page "the status move's first saves ($line)" 5500 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
for line in v25w10c v25w10i; do part "cpage-$line" c-page "control 10, on the first saves ($line)" 5200 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
for line in k3c k3i k8c k8i k9c k9i; do part "cpage-$line" c-page "control ${line:1:1}'s status move ($line)" 4800 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
for line in c1 c2 i1 i2; do part "cpage-$line" c-page "today's page ($line)" 5100 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
for line in c3 i3 c4 i4; do part "cpage-$line" c-page "the new page's acts ($line)" 1900 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
for line in c5 i5; do part "cpage-$line" c-page "request changes, controls 2 and 4 ($line)" 1600 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
for line in trc1 trc2 tri1 tri2; do part "cpage-$line" c-page "the comment edit's requests, 300 runs a side ($line)" 5200 3 true "bash $F/render/cpage.sh $line" gcs "$rt_end"; done
sample_jobs=2
for n in $(seq "$sample_jobs"); do part "cpage-trm$n" c-page "the larger sample of Reject's requests at 1440 px and Request changes' at 390 px, Job $n of $sample_jobs" 5200 3 true "CPAGE_SAMPLE_JOBS=$sample_jobs bash $F/render/cpage.sh trm$n" gcs "$rt_end"; done
part cpage-p c-page "the pages case, controls 1 and 6" 989 3 true "bash $F/render/cpage.sh p" gcs "$rt_end"
part cpage-shard c-page "the first-drawing row in the full-lane shard whose declared specs hold it" 1031 1 false "bash $F/render/cpage.sh shard" gcs "$rt_end"
part cpage-ctl7 c-page "control 7's query" 300 1 false "bash $F/render/cpage.sh ctl7" gcs "$rt_end"

# c-write and c-lag.
part cwrite c-write "c-write" 3553 2 true "bash $F/render/cwrite.sh cwrite" cloudlog '^CWRITE-(DONE|FAILED)'
part cwrite-fn c-write "c-write fn" 1289 2 true "bash $F/render/cwrite.sh cwrite-fn" cloudlog '^CWRITE-(DONE|FAILED)'
part cwrite-links c-write "c-write links" 2324 2 true "bash $F/render/cwrite.sh cwrite-links" cloudlog '^CWRITE-(DONE|FAILED)'
part cwrite-sixth c-write "c-write links at 100 with the sixth control" 2042 2 true "bash $F/render/cwrite.sh cwrite-sixth" cloudlog '^CWRITE-(DONE|FAILED)'
part clag c-lag "c-lag, the multiprocess suite and its controls" 2789 2 true "bash $F/render/clag.sh" gcs "$rt_end"

# Step 1 beside the timed checks.
for name in csame gate kept-nv cdb cdb-base csame-1 csame-2 csame-3 csame-4b ckept-1 ckept-2 ckept-3 ckept-4 ckept-5 ckept-6a ckept-6b cdbcalls-2; do
  part "step1-$name" step1 "$name" 700 1 false "bash $F/render/step1.sh $name" gcs "$rt_end"
done
