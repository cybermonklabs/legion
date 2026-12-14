#!/usr/bin/env bash
# prepare_h.sh HEAD: dry-run each of my 15 build-Job families at HEAD (the pushed head of
# legion/INFRA-4113) through the remote-test runner fetched from agent-infra main, and read managedBy
# and the absence of token variables from the server's own dry-run answer. Submits nothing.
# Sizes: the cea10dbb/C10 measured peak memory and disk plus at least 25%.
set -uo pipefail
H=${1:?head}
S=/legion/scratch/tmp/tester-abc.APCpb4
R=/legion/scratch/tmp/tester-newsctl.t7Frlo/repo
short=${H:0:8}
git -C "$R" fetch --no-tags origin "refs/heads/legion/INFRA-4113:refs/remotes/origin/legion/INFRA-4113" >/dev/null 2>&1 || { echo "fetch failed"; exit 3; }
[[ $(git -C "$R" rev-parse origin/legion/INFRA-4113) == "$H" ]] || { echo "legion/INFRA-4113 is not $H"; exit 3; }
c=$(GH_CONFIG_DIR="$LEGION_GH_OWNERS_DIR/theorem-labs" gh api repos/theorem-labs/agent-infra/commits/main --jq .sha) || { echo "main read failed"; exit 4; }
mkdir -p "$S/runner"
for f in legion-remote-test.sh legion-remote-test.md; do
  GH_CONFIG_DIR="$LEGION_GH_OWNERS_DIR/theorem-labs" gh api "repos/theorem-labs/agent-infra/contents/legion/remote-test/$f?ref=$c" -H "Accept: application/vnd.github.raw" >"$S/runner/$f" || { echo "runner fetch failed: $f"; exit 4; }
done
echo "RUNNER main $c script $(sha256sum <"$S/runner/legion-remote-test.sh" | cut -c1-64) guide $(sha256sum <"$S/runner/legion-remote-test.md" | cut -c1-64)" | tee "$S/runner/identity-$short.txt"
# label mem disk deadline
while read -r lab mem disk deadline; do
  [[ -s $S/$lab.$short.cmd ]] || { echo "no driver for $lab"; exit 5; }
  echo "$lab $mem $disk $deadline" >"$S/$lab.$short.size"
  cmd=$(<"$S/$lab.$short.cmd")
  (cd "$R" && bash "$S/runner/legion-remote-test.sh" --ref "$H" --cpus 2 --mem "$mem" --work-disk "$disk" --deadline "$deadline" \
    --title "INFRA-4113 tester $lab at $short" --artifacts /work/artifacts \
    --out "$S/$lab.$short.log" --dry-run --sh "$cmd") >"$S/$lab.$short.dry.out" 2>&1
  rc=$?
  echo "$lab runner dry-run exit $rc"
  ((rc == 0)) || { tail -5 "$S/$lab.$short.dry.out"; exit 6; }
done <<'EOF'
tasks-1 7Gi 12Gi 7200
joined-a 8Gi 12Gi 7200
joined-b 8Gi 12Gi 7200
core 6Gi 12Gi 7200
claims-a 6Gi 12Gi 7200
claims-b 6Gi 12Gi 7200
static 2Gi 8Gi 3600
upgrade 2Gi 4Gi 3600
news 6Gi 10Gi 3600
release 6Gi 12Gi 3600
parallel 6Gi 12Gi 3600
role 7Gi 10Gi 3600
p5 6Gi 12Gi 3600
vkm 6Gi 12Gi 3600
designnews 6Gi 10Gi 3600
EOF
K=$S/mk-kubeconfig
KUBECONFIG=$K gcloud container clusters get-credentials theorem-multikueue --region us-central1 --project theorem-agent-infra >/dev/null 2>&1 || { echo "manager credentials failed"; exit 7; }
for f in "$S"/*."$short".job.json; do
  lab=$(basename "$f" ."$short".job.json)
  KUBECONFIG=$K kubectl --context gke_theorem-agent-infra_us-central1_theorem-multikueue -n builds create --dry-run=server \
    -f "$f" -o json 2>/dev/null >"$S/$lab.$short.server.json" || { echo "$lab server dry run refused"; rm -f "$K"; exit 8; }
  LAB=$lab F="$S/$lab.$short.server.json" python3 -c '
import json, os
j = json.load(open(os.environ["F"])); s = j["spec"]; t = s["template"]["spec"]
c = [x for x in t["containers"] if x["name"] == "test"][0]
env = {e["name"]: e.get("value", "") for e in c.get("env", [])}
tok = [e for e in env if "TOKEN" in e]
print(os.environ["LAB"], "managedBy", s.get("managedBy"), "ref", env.get("RT_REF", "")[:8], "limits", c["resources"]["limits"], "deadline", s.get("activeDeadlineSeconds"), "secrets", [v["name"] for v in t.get("volumes", []) if "secret" in v], "token-env", tok)
assert s.get("managedBy") == "kueue.x-k8s.io/multikueue" and not tok
' || { rm -f "$K"; exit 9; }
done
rm -f "$K" "$S/gke_gcloud_auth_plugin_cache"
echo PREPARED "$H"
