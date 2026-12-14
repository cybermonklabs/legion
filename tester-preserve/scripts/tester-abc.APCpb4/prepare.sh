#!/usr/bin/env bash
# prepare.sh HEAD: bind the three tasks-driver Jobs (tasks-1, joined-a, joined-b) to HEAD, the pushed
# head of legion/INFRA-4113, fetch the remote-test runner from agent-infra main, dry-run each Job on
# the manager and read managedBy from the server's own answer. Submits nothing.
set -uo pipefail
H=${1:?head}
S=/legion/scratch/tmp/tester-abc.APCpb4
R=/legion/scratch/tmp/tester-newsctl.t7Frlo/repo
[[ $H =~ ^[0-9a-f]{40}$ ]] || { echo "head must be 40 hex"; exit 2; }
git -C "$R" fetch --no-tags origin "refs/heads/legion/INFRA-4113:refs/remotes/origin/legion/INFRA-4113" >/dev/null 2>&1 || { echo "fetch failed"; exit 3; }
pushed=$(git -C "$R" rev-parse origin/legion/INFRA-4113)
[[ $pushed == "$H" ]] || { echo "legion/INFRA-4113 is $pushed, not $H"; exit 3; }
TREE=$(git -C "$R" rev-parse "$H^{tree}")
echo "HEAD $H TREE $TREE"
c=$(GH_CONFIG_DIR="$LEGION_GH_OWNERS_DIR/theorem-labs" gh api repos/theorem-labs/agent-infra/commits/main --jq .sha) || { echo "main read failed"; exit 4; }
mkdir -p "$S/runner"
for f in legion-remote-test.sh legion-remote-test.md; do
  GH_CONFIG_DIR="$LEGION_GH_OWNERS_DIR/theorem-labs" gh api "repos/theorem-labs/agent-infra/contents/legion/remote-test/$f?ref=$c" -H "Accept: application/vnd.github.raw" >"$S/runner/$f" || { echo "runner fetch failed: $f"; exit 4; }
done
echo "RUNNER main $c script $(sha256sum <"$S/runner/legion-remote-test.sh" | cut -c1-64) guide $(sha256sum <"$S/runner/legion-remote-test.md" | cut -c1-64)" | tee "$S/runner/identity.txt"
short=${H:0:8}
for lab in tasks-1 joined-a joined-b; do
  H="$H" TREE="$TREE" LAB="$lab" S="$S" python3 - <<'PY' || exit 5
import os, re, base64, zlib
S, H, TREE, lab = os.environ["S"], os.environ["H"], os.environ["TREE"], os.environ["LAB"]
code = open(f"{S}/{lab}.code.py").read()
new, n1 = re.subn(r"(?m)^HEAD = '[0-9a-f]{40}'$", f"HEAD = '{H}'", code)
new, n2 = re.subn(r"(?m)^TREE = '[0-9a-f]{40}'$", f"TREE = '{TREE}'", new)
new, n3 = re.subn(r"(?m)^LABEL = 'h9-", "LABEL = 'h13-", new)
assert (n1, n2, n3) == (1, 1, 1), (n1, n2, n3)
open(f"{S}/{lab}.{H[:8]}.py", "w").write(new)
blob = base64.b64encode(zlib.compress(new.encode(), 9)).decode()
open(f"{S}/{lab}.{H[:8]}.cmd", "w").write(f"python3 -c 'import base64,zlib;exec(zlib.decompress(base64.b64decode(\"{blob}\")))'")
PY
  cmd=$(<"$S/$lab.$short.cmd")
  (cd "$R" && bash "$S/runner/legion-remote-test.sh" --ref "$H" --cpus 2 --mem 7Gi --work-disk 12Gi --deadline 7200 \
    --title "INFRA-4113 tester $lab at $short" --artifacts /work/artifacts \
    --out "$S/$lab.$short.log" --dry-run --sh "$cmd") >"$S/$lab.$short.dry.out" 2>&1
  rc=$?
  echo "$lab runner dry-run exit $rc"
  ((rc == 0)) || { tail -5 "$S/$lab.$short.dry.out"; exit 6; }
done
K=$S/mk-kubeconfig
KUBECONFIG=$K gcloud container clusters get-credentials theorem-multikueue --region us-central1 --project theorem-agent-infra >/dev/null 2>&1 || { echo "manager credentials failed"; exit 7; }
for lab in tasks-1 joined-a joined-b; do
  KUBECONFIG=$K kubectl --context gke_theorem-agent-infra_us-central1_theorem-multikueue -n builds create --dry-run=server \
    -f "$S/$lab.$short.job.json" -o json 2>/dev/null >"$S/$lab.$short.server.json" || { echo "$lab server dry run refused"; rm -f "$K"; exit 8; }
  LAB=$lab F="$S/$lab.$short.server.json" python3 -c '
import json, os
j = json.load(open(os.environ["F"])); s = j["spec"]; t = s["template"]["spec"]
c = [x for x in t["containers"] if x["name"] == "test"][0]
env = {e["name"]: e.get("value", "") for e in c.get("env", [])}
tok = [e for e in env if "TOKEN" in e]
print(os.environ["LAB"], "managedBy", s.get("managedBy"), "ns", j["metadata"]["namespace"], "ref", env.get("RT_REF"), "limits", c["resources"]["limits"], "deadline", s.get("activeDeadlineSeconds"), "secrets", [v["name"] for v in t.get("volumes", []) if "secret" in v], "token-env", tok)
assert s.get("managedBy") == "kueue.x-k8s.io/multikueue" and not tok
' || { rm -f "$K"; exit 9; }
done
rm -f "$K" "$S/gke_gcloud_auth_plugin_cache"
echo PREPARED "$H"
