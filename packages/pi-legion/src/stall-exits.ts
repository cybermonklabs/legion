import { closeSync, fsyncSync, mkdirSync, openSync, readFileSync, writeSync } from "node:fs";
import path from "node:path";
import { sanitizeToken } from "@legion/contracts";
import { messageFor } from "@legion/envoy-client/errors";
import type { StallWatchdogExits, StallWatchdogLog } from "@legion/pi-shared/stall-watchdog";
import type { LegionSessionKind } from "./classify";

export interface StallExitsRecord {
  readonly exits: number;
  readonly at: string;
  readonly who: string;
}

type StallExitSession = Exclude<LegionSessionKind, { kind: "controller" }>;

export function stallExitsFile(stateDir: string, session: StallExitSession): string {
  return path.join(stateDir, `legion-stall-exits-${stallExitsOwner(session)}.json`);
}

function stallExitsOwner(session: StallExitSession): string {
  switch (session.kind) {
    case "root-architect":
      return `${sanitizeToken(session.tree)}-architect`;
    case "phase-worker":
      return `${sanitizeToken(session.issue)}-${sanitizeToken(session.role)}`;
    case "not-legion":
      return "session";
  }
}

export interface StallExitsDeps {
  readonly stateDir: string;
  readonly session: StallExitSession;
  readonly now: () => number;
  readonly log: StallWatchdogLog;
}

export function createStallExits(deps: StallExitsDeps): StallWatchdogExits {
  const who = stallExitsOwner(deps.session);
  const file = stallExitsFile(deps.stateDir, deps.session);

  return {
    read: (): number | undefined => {
      let text: string;
      try {
        text = readFileSync(file, "utf8");
      } catch (error) {
        if ((error as NodeJS.ErrnoException | undefined)?.code === "ENOENT") return 0;
        deps.log.warn("legion: the stall watch could not read its own exit count", {
          file,
          error: messageFor(error),
        });
        return undefined;
      }
      const exits = exitsOf(text);
      if (exits === undefined) {
        deps.log.warn("legion: the stall watch's exit count is not a count it wrote", { file });
      }
      return exits;
    },

    write: (count: number): boolean => {
      const record: StallExitsRecord = {
        exits: count,
        at: new Date(deps.now()).toISOString(),
        who,
      };
      try {
        mkdirSync(deps.stateDir, { recursive: true });
        const handle = openSync(file, "w");
        try {
          writeSync(handle, `${JSON.stringify(record)}\n`);
          fsyncSync(handle);
        } finally {
          closeSync(handle);
        }
        return true;
      } catch (error) {
        deps.log.warn("legion: the stall watch could not write its own exit count", {
          file,
          count,
          error: messageFor(error),
        });
        return false;
      }
    },
  };
}

function exitsOf(text: string): number | undefined {
  let record: unknown;
  try {
    record = JSON.parse(text);
  } catch {
    return undefined;
  }
  if (typeof record !== "object" || record === null) return undefined;
  const { exits } = record as { readonly exits?: unknown };
  return typeof exits === "number" && Number.isInteger(exits) && exits >= 0 ? exits : undefined;
}
