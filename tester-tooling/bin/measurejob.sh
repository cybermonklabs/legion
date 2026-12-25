#!/usr/bin/env bash
# measurejob.sh TAG REF [LABEL...]: c-list's uncached measurement (bin/ci-measure.sh) in a builds Job at REF,
# --sh --class build-nosandbox --cpus 4 --mem 16Gi --request-limits; log at logs/TAG.log, exit to logs/exits.
set -u
d=$TMPDIR/tester9444
tag=$1 ref=$2; shift 2
cmd="echo $(base64 -w0 "$d/bin/ci-measure.sh") | base64 -d > /tmp/ci-measure.sh && MEASURE_NO_LINUX_SANDBOX=${MEASURE_NO_LINUX_SANDBOX:-} bash /tmp/ci-measure.sh $*"
start=$(date +%s)
"$d/bin/rt" --ref "$ref" --owner engineering --project infra --out "$d/logs/$tag.log" --title "t9444-$tag" \
  --class build-nosandbox --cpus 4 --mem 16Gi --request-limits --work-disk 96Gi --deadline 7200 --sh "$cmd" > "$d/logs/$tag.log.client" 2>&1
rc=$?
echo "$rc $(( $(date +%s) - start ))s $tag $ref sh:ci-measure $*" >> "$d/logs/exits"
exit $rc
