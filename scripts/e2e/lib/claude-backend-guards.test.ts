import { expect, test } from "bun:test";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { ownGroup } from "./own-group";
import { rowWaits } from "./row-waits";
import { scriptFunctions } from "./script-functions";

// The Claude Code backend proof's credential guard, taken from claude-backend-tmux.sh and run
// against live processes this suite starts, with lib/rig.sh sourced as the script sources it.
const fn = scriptFunctions(join(import.meta.dir, "..", "claude-backend-tmux.sh"));
const rig = join(import.meta.dir, "rig.sh");
const root = join(import.meta.dir, "..", "..", "..");
const guards = ["read_environ", "endpoint_mismatch"].map(fn).join("\n");
const dir = temporaryDirectory("claude-backend-guards-test");
const host = hostGate({ programs: ["bash", "sleep", "perl"] });

// Every process spawn starts is stopped, with its descendants, when the row ends.
function run(body: string) {
  const prelude = `set -Eeuo pipefail
root=${JSON.stringify(root)} evidence=$SCRATCH timeout_hook=
note() { :; }
fail() { echo "fail: $*" >&2; exit 1; }
. ${JSON.stringify(rig)}
until_true_deadline=$((SECONDS + ${waits.secondsLeft()}))
${guards}
port_dispatch=1 port_listener=2 port_nats=3 nats_host=127.9.9.9 state=/rig
scratch=$(mktemp -d "$SCRATCH/run.XXXXXX")
started=()
# The shell's own notice of each job the trap stops goes nowhere: it is no output of a row.
trap '{ for p in \${started[@]+"\${started[@]}"}; do stop_tree "$p"; done; } 2>/dev/null' EXIT
spawn() {
  "$@" </dev/null >/dev/null 2>&1 &
  pid=$!
  started+=("$pid")
}
`;
  // The harness shell, and so every process it spawns, runs in a process group of its own
  // (ownGroup): its EXIT trap stops each tree, and a stopped member of the test runner's own group
  // hangs the runner up where that group is orphaned, as in a Legion pod.
  const result = Bun.spawnSync(ownGroup(["bash", "-c", `${prelude}\n${body}`]), {
    cwd: dir,
    env: { PATH: process.env.PATH ?? "", SCRATCH: dir, BUN: process.execPath },
  });
  return { code: result.exitCode, out: result.stdout.toString(), err: result.stderr.toString() };
}

const slow = 60_000;
const waits = rowWaits(slow);

host.describe("endpoint_mismatch", () => {
  const rig = [
    "DISPATCH_URL=http://127.0.0.1:1",
    "DISPATCH_TOKEN_FILE=/rig/secrets/dispatch-token",
    "ENVOY_URL=http://127.0.0.1:2",
    "ENVOY_NATS_URL=nats://127.9.9.9:3",
  ];
  // agent ENV… starts an agent stand-in, the Bun running this file under env -i with exactly ENV,
  // alive until the run kills it, and checks it once its environment is the one it was given,
  // failing the run when it never is.
  const agent = (env: string[]) => `
spawn env -i ${env.join(" ")} "$BUN" -e 'setTimeout(() => {}, 600_000)'
ready=
while :; do grep -qz '^ENVOY_NATS_URL=' "/proc/$pid/environ" 2>/dev/null && { ready=1; break; }; [ "$SECONDS" -lt "$until_true_deadline" ] || break; sleep 0.05; done
[ -n "$ready" ] || { echo "the agent stand-in $pid never carried its environment" >&2; exit 1; }
${check}`;
  const check = `status=0
found=$(endpoint_mismatch "$pid") || status=$?
printf 'status %s: %s\\n' "$status" "$found"`;

  test(
    "is clean for an agent with the rig's endpoints and no credential variable",
    () => {
      expect(run(agent(rig)).out.trim()).toBe("status 1:");
    },
    slow
  );

  test(
    "reports a credential variable as a mismatch",
    () => {
      expect(run(agent([...rig, "CLAUDE_CODE_OAUTH_TOKEN=dummy"])).out.trim()).toBe(
        "status 0: CLAUDE_CODE_OAUTH_TOKEN set, want unset"
      );
    },
    slow
  );

  test(
    "reports an environment it cannot read as not checked, never clean, while the agent still runs with a credential variable in it",
    () => {
      // A process that makes itself non-dumpable (prctl PR_SET_DUMPABLE 0) has its /proc entries
      // owned by root, so its own user can no longer read its environment. The stand-in is the Bun
      // running this file, as every agent stand-in here is, and calls prctl through bun:ffi in the
      // C library it opens by the name libc.so.6, glibc's name for it: where that name opens no
      // library, the stand-in exits before its ready file, and the row fails with its stderr. It
      // writes its ready file only once prctl succeeded and PR_GET_DUMPABLE reads 0, and keeps its
      // stderr; the run asserts it is still running, not a zombie, on both sides of the check.
      const r = run(`
ready=$scratch/ready err=$scratch/stderr
env -i ${rig.join(" ")} CLAUDE_CODE_OAUTH_TOKEN=dummy "$BUN" -e '
import { dlopen } from "bun:ffi";
import { renameSync, writeFileSync } from "node:fs";
const { prctl } = dlopen("libc.so.6", {
  prctl: { args: ["i32", "u64", "u64", "u64", "u64"], returns: "i32" },
}).symbols;
const fail = (why) => {
  console.error(why);
  process.exit(1);
};
const set = prctl(4, 0, 0, 0, 0);
if (set !== 0) fail("prctl(PR_SET_DUMPABLE, 0) returned " + set);
if (prctl(3, 0, 0, 0, 0) !== 0) fail("PR_GET_DUMPABLE is not 0 after PR_SET_DUMPABLE 0");
const ready = process.argv.at(-1);
writeFileSync(ready + ".tmp", "not dumpable\\n");
renameSync(ready + ".tmp", ready);
// Only keeps the stand-in alive, as the agent it stands for is; the run kills it when BODY ends.
setTimeout(() => {}, 600_000);
' "$ready" </dev/null >/dev/null 2>"$err" &
pid=$!
started+=("$pid")
state() { local s; s=$(cat "/proc/$1/stat" 2>/dev/null) || { echo gone; return; }; s=\${s##*) }; echo "\${s%% *}"; }
while :; do
  [ ! -s "$ready" ] || break
  case $(state "$pid") in Z | X | gone) break ;; esac
  [ "$SECONDS" -lt "$until_true_deadline" ] || break
  sleep 0.05
done
[ -s "$ready" ] || { echo "the stand-in $pid did not start (state $(state "$pid")): $(cat "$err")" >&2; exit 1; }
echo "fixture: $(cat "$ready")"
echo "before: $(state "$pid")"
if { : <"/proc/$pid/environ"; } 2>/dev/null; then echo "environ: readable"; else echo "environ: unreadable"; fi
${check}
echo "after: $(state "$pid")"
printf 'stderr: [%s]\\n' "$(cat "$err")"`);
      expect(r.err).toBe("");
      const lines = r.out.trim().split("\n");
      expect(lines[0]).toBe("fixture: not dumpable");
      expect(lines[1]).toMatch(/^before: [RSD]$/);
      expect(lines[2]).toBe("environ: unreadable");
      expect(lines[3]).toMatch(
        /^status 2: its environment could not be read \(\/proc\/\d+\/environ\)$/
      );
      expect(lines[4]).toMatch(/^after: [RSD]$/);
      expect(lines[5]).toBe("stderr: []");
    },
    slow
  );

  test(
    "reports an agent that has exited as not checked",
    () => {
      const r = run(`true &\npid=$!\nwait "$pid"\n${check}`);
      expect(r.out.trim()).toMatch(
        /^status 2: its environment could not be read \(\/proc\/\d+\/environ\)$/
      );
    },
    slow
  );
});
