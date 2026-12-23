import { readFileSync, readlinkSync, realpathSync } from "node:fs";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { untilTrue } from "./row-waits";

let perl = "";

const setpgrpExec =
  'setpgrp(0, 0) or die "setpgrp: $!\\n"; exec { $ARGV[0] } @ARGV or die "exec $ARGV[0]: $!\\n"';

export function ownGroup(argv: readonly string[]): string[] {
  if (perl === "") {
    const found = hostTool("perl");
    if (found === null) {
      throw new Error("ownGroup needs perl on PATH to start a row's process in a group of its own");
    }
    perl = found;
  }
  return [perl, "-e", setpgrpExec, "--", ...argv];
}

export async function untilRunning(pid: number, program: string, end: number): Promise<void> {
  const want = realpathSync(hostTool(program) ?? program);
  await untilTrue(`pid ${pid} to run ${want}`, end, () => {
    let seen = "";
    try {
      seen = readlinkSync(`/proc/${pid}/exe`);
    } catch {}
    return seen === want || `it runs ${seen || "nothing"}`;
  });
}

export async function untilExecDone(pid: number, program: string, end: number): Promise<void> {
  const want = realpathSync(hostTool(program) ?? program);
  await untilTrue(`pid ${pid} to finish its exec of ${want}`, end, () => {
    let exe = "";
    let environ = 0;
    try {
      exe = readlinkSync(`/proc/${pid}/exe`);
      environ = exe === want ? readFileSync(`/proc/${pid}/environ`).length : 0;
    } catch {}
    return (
      (exe === want && environ > 0) ||
      `its exe link read ${exe || "nothing"} and its environ ${environ} bytes`
    );
  });
}
