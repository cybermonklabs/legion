import { expect, test } from "bun:test";
import { isAbsolute, join } from "node:path";
import { hostGate, requireHostTools } from "@legion/test-fixtures/host-tools";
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
function run(body: string, vars: Record<string, string> = {}) {
  const prelude = `set -Eeuo pipefail
root=${JSON.stringify(root)} evidence=$SCRATCH timeout_hook=
note() { :; }
fail() { echo "fail: $*" >&2; exit 1; }
. ${JSON.stringify(rig)}
until_true_deadline=$((SECONDS + ${waits.secondsLeft()}))
${guards}
port_dispatch=1 port_listener=2 port_nats=3 nats_host=127.9.9.9 state=/rig github_route=key airlock_proxy=/rig/airlock-proxy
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
    env: { PATH: process.env.PATH ?? "", SCRATCH: dir, ...vars },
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
  // agent ENV… starts an agent stand-in, sleep under env -i with exactly ENV, and checks it once its
  // environment is the one it was given, failing the run when it never is.
  const agent = (env: string[]) => `
spawn env -i ${env.join(" ")} "$(command -v sleep)" 600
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
      // owned by root, so its own user can no longer read its environment. The stand-in writes its
      // ready file only once prctl succeeded and PR_GET_DUMPABLE reads 0, and keeps its stderr; the
      // run asserts it is still running, not a zombie, on both sides of the check.
      // It runs the interpreter python3 reports as sys.executable, resolved here with the caller's
      // environment and passed as data, not the first python3 on PATH: under `env -i` a version
      // manager's shim there (mise's, with no python selected) has no version and starts nothing.
      requireHostTools("python3");
      const resolved = Bun.spawnSync(["python3", "-I", "-c", "import sys; print(sys.executable)"]);
      const python = resolved.stdout.toString().trim();
      if (resolved.exitCode !== 0 || !isAbsolute(python)) {
        throw new Error(
          `could not resolve the python3 interpreter (exit ${resolved.exitCode}): ${resolved.stderr.toString() || "no absolute executable path"}`
        );
      }
      const r = run(
        `
ready=$scratch/ready err=$scratch/stderr
env -i ${rig.join(" ")} CLAUDE_CODE_OAUTH_TOKEN=dummy "$PYTHON" -c '
import ctypes, os, sys, time
libc = ctypes.CDLL(None, use_errno=True)
if libc.prctl(4, 0, 0, 0, 0) != 0:
    sys.exit("prctl(PR_SET_DUMPABLE, 0) failed: errno %d" % ctypes.get_errno())
if libc.prctl(3, 0, 0, 0, 0) != 0:
    sys.exit("PR_GET_DUMPABLE is not 0 after PR_SET_DUMPABLE 0")
with open(sys.argv[1] + ".tmp", "w") as f:
    f.write("not dumpable\\n")
os.rename(sys.argv[1] + ".tmp", sys.argv[1])
time.sleep(600)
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
printf 'stderr: [%s]\\n' "$(cat "$err")"`,
        { PYTHON: python }
      );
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

  test(
    "on the proxy route, holds the agent to the airlock proxy the run's file holds, never printing either value, and reports a file it cannot read as not checked",
    () => {
      const airlock = "http://agent-secrets:stand-in-proxy-password@airlock.internal.example:3128";
      const other = "http://agent-secrets:another-password@elsewhere.internal.example:3128";
      // The proxy route, with the run's airlock proxy file as start_daemon writes it.
      const proxyRoute = `github_route=proxy airlock_proxy=$scratch/airlock-proxy
printf '%s\\n' '${airlock}' >"$airlock_proxy"`;
      const cases: [string, string[], string][] = [
        ["the airlock's", [`HTTPS_PROXY=${airlock}`], "status 1:"],
        [
          "none",
          [],
          "status 0: HTTPS_PROXY unset, want the airlock proxy $SCRATCH_RUN/airlock-proxy holds",
        ],
        [
          "another",
          [`HTTPS_PROXY=${other}`],
          "status 0: HTTPS_PROXY names another proxy than the airlock proxy $SCRATCH_RUN/airlock-proxy holds",
        ],
      ];
      for (const [, extra, want] of cases) {
        const r = run(
          `${proxyRoute}\n${agent([...rig, ...extra])}\nprintf 'scratch %s\\n' "$scratch"`
        );
        const scratch = /^scratch (.*)$/m.exec(r.out)?.[1] ?? "";
        expect(scratch).not.toBe("");
        const out = r.out.replace(/^scratch .*\n?/m, "").trim();
        expect(out).toBe(want.replace("$SCRATCH_RUN", scratch));
        expect(`${r.out}${r.err}`).not.toContain("password");
      }
      // The same agent with the right proxy, but no file to compare it to, is not checked.
      const unread = run(
        `github_route=proxy airlock_proxy=$scratch/missing\n${agent([...rig, `HTTPS_PROXY=${airlock}`])}\nprintf 'scratch %s\\n' "$scratch"`
      );
      const scratch = /^scratch (.*)$/m.exec(unread.out)?.[1] ?? "";
      expect(unread.out.replace(/^scratch .*\n?/m, "").trim()).toBe(
        `status 2: the airlock proxy file ${scratch}/missing could not be read, so HTTPS_PROXY was not checked`
      );
      // The key route reads no file and holds no agent to a proxy.
      expect(run(agent(rig)).out.trim()).toBe("status 1:");
    },
    slow
  );
});
