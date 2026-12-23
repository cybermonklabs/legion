import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { dir, nextRun } from "./multi-repo-acceptance-harness";

const LEGION_BINARY = "/opt/legion/bin/legion";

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

export interface FakeProcTreeOptions {
  agentArgv?: string[];
}

export function fakeProcTree(
  roleEnviron: Record<string, string>,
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
  return root;
}
