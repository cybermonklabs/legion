set -euo pipefail
w=/work/src/legion/HeaderLanderB/w19.OaG5I0ld
runner="${W19_REMOTE_TEST:?}"
test "$PWD" = "$w"
label=$1; generation=$2; mode=$3
exported=$(sha256sum "$w/$label.tar")
sha=${exported%% *}
pin="${W19_BUILD_PREFIX:?}/$sha.tar#$generation@$sha"
case $mode in
 page) mem=10Gi; secs=790;;
 unit) mem=9Gi; secs=240;;
 *) exit 64;;
esac
body="set -euo pipefail; file=\$(mktemp); tar -xOf /work/in/w19 check.sh > \"\$file\"; bash \"\$file\" $mode"
args=(--ref 7e3d551c2762eddc58fb9c02969a77d41f10ca1e --input "w19=$pin" --browser --class "${W19_BUILD_CLASS:?}" --project "${W19_BUILD_PROJECT:?}" --owner "${W19_BUILD_OWNER:?}" --namespace "${W19_BUILD_NAMESPACE:?}" --kind "w19-$mode" --mem "$mem" --cpus 7 --work-disk 16Gi --deadline 1800 --expect-secs "$secs" --artifacts /work/compact-results --title "INFRA-9221 compact controls $mode" --tail 18 --sh "$body")
run() {
 env TMPDIR=/work/.tmp/session LEGION_REMOTE_TEST_MIRROR="$w/runner.git" bash "$runner" "${args[@]}" "$@"
}
run --dry-run --out "$w/$label-$mode-preflight.log"
admitted=$(env KUBECONFIG="$w/manager" kubectl create -n "${W19_BUILD_NAMESPACE:?}" --dry-run=server -f "$w/$label-$mode-preflight.job.json" -o 'jsonpath={.spec.managedBy}')
printf 'managedBy=%s\n' "$admitted"
test "$admitted" = kueue.x-k8s.io/multikueue
run --out "$w/$label-$mode.log"
