import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dir, nextRun } from "./multi-repo-acceptance-harness";

// A fake /proc tree for second-owner's as_role mechanism.

// The one path the prober accepts as a worker shim's executable: the image's own legion binary.
const LEGION_BINARY = "/opt/legion/bin/legion";
const AGENT_SECRETS = "/opt/legion/bin/agent-secrets";

// writeProcEntry builds one /proc/<pid>-shaped directory: status (PPid: line), cmdline
// (NUL-separated argv, trailing NUL), environ (NUL-separated VAR=value pairs, trailing NUL when
// non-empty) and, with `exe`, the /proc/<pid>/exe symlink to that path — exactly what
// scripts/e2e/lib/as-role.py reads.
function writeProcEntry(
  root: string,
  pid: string,
  opts: {
    ppid: string;
    cmdline: string[];
    environ?: Record<string, string>;
    exe?: string;
  }
): void {
  const procDir = join(root, pid);
  mkdirSync(procDir, { recursive: true });
  writeFileSync(join(procDir, "status"), `Name:\tproc${pid}\nPPid:\t${opts.ppid}\n`);
  writeFileSync(join(procDir, "cmdline"), `${opts.cmdline.join("\0")}\0`);
  const pairs = Object.entries(opts.environ ?? {}).map(([k, v]) => `${k}=${v}`);
  writeFileSync(join(procDir, "environ"), pairs.length > 0 ? `${pairs.join("\0")}\0` : "");
  if (opts.exe !== undefined) {
    symlinkSync(opts.exe, join(procDir, "exe"));
  }
}

// fakeProcTree builds a minimal pod process tree under a fresh directory: pid 1 (the launcher, no
// role markers), one worker-shim at pid 7 with parent 1, and one agent at pid 9 with parent 7.
// The shim carries `--` then `agentArgv` (default ["omp", "--mode", "rpc"]); the agent's cmdline
// is exactly that argv. pid 10 (a bash child of the agent) and pid 15 (a zombie child with empty
// environ) are also present but must not be selected. `roleEnviron` is shared by the shim, agent
// and bash child. The shim's `exe` symlink points to the image's legion binary, as the prober requires.
export interface FakeProcTreeOptions {
  agentArgv?: string[];
  noRelay?: boolean;
  relayProfile?: string;
}

export function fakeProcTree(
  roleEnviron: Record<string, string>,
  relay: { pid: number; dir: string },
  opts: FakeProcTreeOptions = {}
): string {
  const root = join(dir, `proc-${nextRun()}`);
  mkdirSync(root, { recursive: true });
  writeProcEntry(root, "1", { ppid: "0", cmdline: ["launcher"], environ: { PATH: "/usr/bin" } });
  const agentArgv = opts.agentArgv ?? ["omp", "--mode", "rpc"];
  writeProcEntry(root, "7", {
    ppid: "1",
    cmdline: ["legion", "worker-shim", "--connect", "tcp://x:1", "--", ...agentArgv],
    environ: roleEnviron,
    exe: LEGION_BINARY,
  });
  writeProcEntry(root, "9", { ppid: "7", cmdline: agentArgv, environ: roleEnviron });
  writeProcEntry(root, "10", {
    ppid: "9",
    cmdline: ["bash", "-c", "sleep 1"],
    environ: roleEnviron,
  });
  writeProcEntry(root, "15", { ppid: "9", cmdline: ["zombie"], environ: {} });
  if (!opts.noRelay) {
    writeProcEntry(root, String(relay.pid), {
      ppid: "7",
      exe: AGENT_SECRETS,
      cmdline: [
        AGENT_SECRETS,
        "github-session",
        "--runtime-dir",
        relay.dir,
        "--profile",
        opts.relayProfile ?? "GITHUB_SESSION",
        "--ready-fd",
        "3",
      ],
    });
  }
  return root;
}
