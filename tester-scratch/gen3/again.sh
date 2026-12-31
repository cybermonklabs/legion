G=$(cd "$(dirname "$0")" && pwd); H=eaad6933cf6e0f559ad1ea8d6157136c74d6f2e4 B=$(cut -d' ' -f2 $G/head) O=6b449e9317b6b7a4e9434a8d65bc24e9eafd5151
(bash $G/godrive.sh $H $O -h2-new-form batched-new-listener-new-form roll 20 1 on listener-new) & sleep 60
(bash $G/godrive.sh $B $O -h2-base-new-form base-new-listener-new-form roll 20 1 on listener-new) & sleep 60
(cd /legion/workspaces/cybermonklabs/legion/infra-9586; "$LEGION_REMOTE_TEST" --ref $H --class build-nosandbox-spot --cpus 8 --mem 20Gi --work-disk 64Gi --title "INFRA-9586 containment render" --out $G/logs/containment-h1.log --tail 60 --bazel //packages/envoy/infra/core:core_natslive_test > $G/logs/containment-h1.launch 2>&1; echo "containment-h1 exit $?") & wait; date -u +%T
for k in -h2-new-form -h2-base-new-form; do echo "== $k"; grep -hE 'OK |BAD|DONE|one commit on|longest|runs of' $G/logs/drive$k.log | cut -c1-300; done
echo "== containment"; grep -hE -- '--- (PASS|FAIL|SKIP)|PASSED|FAILED' $G/logs/containment-h1.log | tr -d '\026' | cut -c1-160 | sort -u | head -20
