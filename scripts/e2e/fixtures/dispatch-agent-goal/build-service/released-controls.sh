set -euo pipefail
cp "$RT_INPUTS/goal-harness" "$RT_SECOND_ROOT/scripts/e2e/envoy-session-delivery.sh"
(
  p=$(mktemp -d "${TMPDIR:?}/goal52-worker.XXXXXXXX")
  cd "$p"
  tag=v18.18.6-sami.20261226-171551
  curl -qfsSL --max-time 120 "https://github.com/cybermonklabs/oh-my-pi/releases/download/$tag/omp-$tag-linux-x64.tar.gz" -o "$p/official.tar.gz"
  printf '%s  %s\n' 3789e6172d0a9002c8bfe6f43cfe2f714d79f2555ed1c08276da991a61376738 "$p/official.tar.gz" | sha256sum --check --strict
  tar -xzf "$p/official.tar.gz" --no-same-owner --strip-components=1 -C "$p"
  printf '%s  %s\n' 932ee072a5c3fe0b6700bb4f08212ab308d80b8d8f17bed0dc07381981a33120 "$p/bin/omp" | sha256sum --check --strict
  printf 'worker %s\n' "$tag"
  sha256sum "$p/official.tar.gz" "$p/bin/omp"
  cp "$RT_INPUTS/goal-driver" goal-driver
  cat >/work/goal-proof/worker.patch <<'CONTROL'
--- a/goal-driver
+++ b/goal-driver
@@ -19,8 +19,8 @@
   waitFor,
 } from "./lib/live-conversation-runtime";
 
-const oldPin = "18.18.6-sami.20261221-233719";
-const oldExecutableSHA256 = "be942160f50865cbacd1672a38f31f900f9e63e3e22e710f6c4d94cbe809fa70";
+const oldPin = "18.18.6-sami.20261226-171551";
+const oldExecutableSHA256 = "932ee072a5c3fe0b6700bb4f08212ab308d80b8d8f17bed0dc07381981a33120";
 const terminalRefusal = /\b(?:only\b[^.\n]*\bterminal|terminal[- ]only)\b/i;
 const startupPrompt = "Reply CONVERSATION-CLAUDE-READY and call no tools.";
 const initialObjective = "Count the three blue paper kites in this fixture.";
CONTROL
  git apply --no-index /work/goal-proof/worker.patch
  rc=0
  env LEGION_TEST_OMP="$p/bin/omp" RT_INPUTS="$p" bash "$RT_INPUTS/red-runner" || rc=$?
  printf 'worker: browser control status %s\n' "$rc"
  test "$rc" = 1
  jq -se --arg tag "${tag#v}" --arg digest 932ee072a5c3fe0b6700bb4f08212ab308d80b8d8f17bed0dc07381981a33120 '[.[]|select(.baseline==true and .pin==$tag and .executableSHA256==$digest and .status==1 and (.cases|length)==3 and .cases[-1].details.goal==null and (.cases[-1].details.refusal.body|contains("terminal")))]|length == 1' /work/goal-proof/dispatch-agent-goal.*/report.json
)
(
  p=$(mktemp -d "${TMPDIR:?}/goal52-session.XXXXXXXX")
  cd "$p"
  tag=v18.18.6-sami.20261225-131641
  curl -qfsSL --max-time 120 "https://github.com/cybermonklabs/oh-my-pi/releases/download/$tag/omp-$tag-linux-x64.tar.gz" -o "$p/official.tar.gz"
  printf '%s  %s\n' 9a52cedc08e3ef7107e688e6f9c46e678f30d9de0e3bac233346f1eb1f2516bb "$p/official.tar.gz" | sha256sum --check --strict
  tar -xzf "$p/official.tar.gz" --no-same-owner --strip-components=1 -C "$p"
  printf '%s  %s\n' f0d7a6f52a4801deeaed79c378bf4aaefa96c5705411b713806c6525373813c5 "$p/bin/omp" | sha256sum --check --strict
  printf 'session %s\n' "$tag"
  sha256sum "$p/official.tar.gz" "$p/bin/omp"
  cp "$RT_INPUTS/goal-driver" goal-driver
  cat >/work/goal-proof/session.patch <<'CONTROL'
--- a/goal-driver
+++ b/goal-driver
@@ -19,8 +19,8 @@
   waitFor,
 } from "./lib/live-conversation-runtime";
 
-const oldPin = "18.18.6-sami.20261221-233719";
-const oldExecutableSHA256 = "be942160f50865cbacd1672a38f31f900f9e63e3e22e710f6c4d94cbe809fa70";
+const oldPin = "18.18.6-sami.20261225-131641";
+const oldExecutableSHA256 = "f0d7a6f52a4801deeaed79c378bf4aaefa96c5705411b713806c6525373813c5";
 const terminalRefusal = /\b(?:only\b[^.\n]*\bterminal|terminal[- ]only)\b/i;
 const startupPrompt = "Reply CONVERSATION-CLAUDE-READY and call no tools.";
 const initialObjective = "Count the three blue paper kites in this fixture.";
CONTROL
  git apply --no-index /work/goal-proof/session.patch
  rc=0
  env LEGION_TEST_OMP="$p/bin/omp" RT_INPUTS="$p" bash "$RT_INPUTS/red-runner" || rc=$?
  printf 'session: browser control status %s\n' "$rc"
  test "$rc" = 1
  jq -se --arg tag "${tag#v}" --arg digest f0d7a6f52a4801deeaed79c378bf4aaefa96c5705411b713806c6525373813c5 '[.[]|select(.baseline==true and .pin==$tag and .executableSHA256==$digest and .status==1 and (.cases|length)==3 and .cases[-1].details.goal==null and (.cases[-1].details.refusal.body|contains("terminal")))]|length == 1' /work/goal-proof/dispatch-agent-goal.*/report.json
)
