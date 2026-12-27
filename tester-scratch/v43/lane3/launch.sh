#!/usr/bin/env bash
# launch.sh: uploads the timing case and runs it on main, aced53b6 and the head in one Job.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); AT=$(curl -sSf -m 10 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token)
I=(); put() { local o=infra/INFRA-9586/tester-lane3/$2 g; g=$(curl -sSf -m 60 -X POST -H @<(printf 'Authorization: Bearer %s' "$AT") -H 'Content-Type: application/octet-stream' --data-binary @$1 "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&name=$(jq -rn --arg n "in/$o" '$n|@uri')" | jq -r .generation); [[ $g =~ ^[0-9]+$ ]]; I+=(--input "$2=$o#$g@$(sha256sum $1 | cut -d' ' -f1)"); }
put $N/lane3/lane3-remote.sh lane3-remote.sh; put $N/lane3/zz_tester_lane_test.go zz_tester_lane_test.go.txt; put $N/lane3/head_test.go head_test.go.txt; put $N/lane3/main_test.go main_test.go.txt
L=$N/logs/lane3.log O=$N/logs/launch-lane3.out
for t in 1 2 3; do rm -f $L; "$LEGION_REMOTE_TEST" --ref 0f3a777d0b5a63a5704f93331335b2ebb5d123ac --second-ref d0b51664260f90f991726b06f2531f6212b1daa9 "${I[@]}" --class build-nosandbox-spot --cpus 8 --mem 24Gi --work-disk 64Gi --artifacts /work/tester-proof --out $L --tail 90 --sh 'bash "$RT_INPUTS/lane3-remote.sh"' > $O 2>&1 && break; grep -q 'cannot get credentials' $O $L 2>/dev/null || break; done
tail -2 $O | cut -c1-250; grep -E 'MEDIAN|LANE3|built|cpus|failed|not in' $L | cut -c1-300
