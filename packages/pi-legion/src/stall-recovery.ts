import { messageFor } from "@legion/envoy-client/errors";
import type {
  StallCall,
  StallProcessTree,
  StallWatchdogLog,
  StallWatchdogProcesses,
} from "@legion/pi-shared/stall-watchdog";
import {
  readStallProcesses,
  type StallProcessScan,
  type StallScannedProcess,
  stallProcessTree,
} from "./stall-evidence";

export const STALL_TOOL_RUNNERS: Readonly<Record<string, RegExp>> = {
  eval: /omp-python-runner-[^\s]*\.py/,
};

export type StallCallProcesses =
  | {
      readonly rule: "named-call" | "started-after" | "tool-runner";
      readonly pids: readonly number[];
    }
  | { readonly rule: "none"; readonly why: string };

export interface StallCallProcessesInput {
  readonly call: StallCall;
  readonly scan: StallProcessScan;
  readonly agentPid: number;
  readonly sessionFile: string | undefined;
  readonly openCalls: readonly StallCall[];
  readonly backgroundJobs: readonly { readonly type: string }[];
}

export function stallCallProcesses(input: StallCallProcessesInput): StallCallProcesses {
  const { call, scan, agentPid } = input;
  if (!scan.read)
    return { rule: "none", why: `the process tree could not be read: ${scan.reason}` };
  const byPid = new Map(scan.processes.map((process) => [process.pid, process]));

  const agentCmdline = byPid.get(agentPid)?.cmdline;

  const sparing = (process: StallScannedProcess): string | undefined => {
    if (process.pid === agentPid) return "it is the agent's own process";
    if (process.state === "Z") return "it has already ended";
    const named = process.environment.PI_TOOL_CALL_ID;
    if (
      process.ppid === agentPid &&
      named === undefined &&
      agentCmdline !== undefined &&
      agentCmdline !== "" &&
      process.cmdline === agentCmdline
    ) {
      return "it is a copy of the agent that has not yet exec'd its program";
    }
    if (named !== undefined && named !== call.toolCallId) return `its environment names ${named}`;
    return undefined;
  };

  const withDescendants = (pids: readonly number[]): number[] => {
    const taken = new Set<number>(pids);
    for (const process of scan.processes) {
      for (let at = byPid.get(process.ppid); at !== undefined; at = byPid.get(at.ppid)) {
        if (!taken.has(at.pid)) continue;
        taken.add(process.pid);
        break;
      }
    }
    return [...taken].filter((pid) => {
      const process = byPid.get(pid);
      return process !== undefined && sparing(process) === undefined;
    });
  };

  const named = scan.processes.filter(
    (process) => process.environment.PI_TOOL_CALL_ID === call.toolCallId && process.pid !== agentPid
  );
  if (named.length > 0) {
    return { rule: "named-call", pids: withDescendants(named.map((process) => process.pid)) };
  }

  const startedAt = call.startedAt;
  if (startedAt !== undefined) {
    const after = scan.processes.filter(
      (process) => process.pid !== agentPid && process.startedAt >= startedAt
    );
    const pids = withDescendants(after.map((process) => process.pid));
    if (pids.length > 0) return { rule: "started-after", pids };
  }

  const runner = STALL_TOOL_RUNNERS[call.toolName];
  if (runner === undefined) {
    return {
      rule: "none",
      why: `no process names this call and \`${call.toolName}\` keeps no runner`,
    };
  }
  const openOfTool = input.openCalls.filter((open) => open.toolName === call.toolName);
  if (openOfTool.length !== 1) {
    return {
      rule: "none",
      why: `${openOfTool.length} calls of \`${call.toolName}\` are open, so no runner is this call's`,
    };
  }
  if (input.backgroundJobs.some((job) => job.type === call.toolName)) {
    return {
      rule: "none",
      why: `the host still holds a background \`${call.toolName}\` job, which the runner is serving`,
    };
  }
  if (input.sessionFile === undefined) {
    return {
      rule: "none",
      why: "this session's own file is unknown, so no runner is known to be its",
    };
  }
  const runners = scan.processes.filter(
    (process) =>
      process.pid !== agentPid &&
      runner.test(process.command) &&
      process.environment.PI_SESSION_FILE === input.sessionFile
  );
  const [only] = runners;
  if (runners.length !== 1 || only === undefined) {
    return {
      rule: "none",
      why: `${runners.length} \`${call.toolName}\` runners of this session were found, not one`,
    };
  }
  return { rule: "tool-runner", pids: withDescendants([only.pid]) };
}

export interface StallProcessesDeps {
  readonly agentPid?: number;
  readonly procRoot?: string;
  readonly sessionFile: () => string | undefined;
  readonly openCalls: () => readonly StallCall[];
  readonly backgroundJobs: () => readonly { readonly type: string }[];
  readonly log: StallWatchdogLog;
}

export function createStallProcesses(deps: StallProcessesDeps): StallWatchdogProcesses {
  const scan = async (): Promise<StallProcessScan> =>
    readStallProcesses({
      ...(deps.agentPid === undefined ? {} : { agentPid: deps.agentPid }),
      ...(deps.procRoot === undefined ? {} : { procRoot: deps.procRoot }),
    });

  return {
    tree: async (): Promise<StallProcessTree> => stallProcessTree(await scan()),

    endCall: async (call: StallCall): Promise<number> => {
      const found = stallCallProcesses({
        call,
        scan: await scan(),
        agentPid: deps.agentPid ?? process.pid,
        sessionFile: deps.sessionFile(),
        openCalls: deps.openCalls(),
        backgroundJobs: deps.backgroundJobs(),
      });
      if (found.rule === "none") {
        deps.log.debug("legion: the stall watch found no process of this stuck call", {
          toolCallId: call.toolCallId,
          tool: call.toolName,
          why: found.why,
        });
        return 0;
      }
      let ended = 0;
      for (const pid of [...found.pids].reverse()) {
        try {
          process.kill(pid, "SIGKILL");
          ended += 1;
        } catch (error) {
          deps.log.debug("legion: the stall watch did not end a process of a stuck call", {
            toolCallId: call.toolCallId,
            pid,
            error: messageFor(error),
          });
        }
      }
      deps.log.warn("legion: the stall watch ended the processes of a stuck tool call", {
        toolCallId: call.toolCallId,
        tool: call.toolName,
        rule: found.rule,
        pids: found.pids,
        ended,
      });
      return ended;
    },
  };
}
