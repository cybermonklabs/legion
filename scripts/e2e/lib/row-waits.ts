import { beforeEach, setDefaultTimeout } from "bun:test";
import { readFileSync } from "node:fs";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { untilTrue } from "./until-true";

export const rowWaitMarginMs = 20_000;

export const libRowBoundMs = 200_000;

export interface RowWaits {
  end(): number;
  secondsLeft(): number;
}

export function rowWaits(rowBoundMs: number): RowWaits {
  setDefaultTimeout(rowBoundMs);
  let start: number | undefined;
  beforeEach(() => {
    start = performance.now();
    useRowGuard(rowBoundMs);
  });
  const end = () => {
    if (start === undefined) {
      throw new Error("rowWaits: no row has started, so its beforeEach has not run");
    }
    return start + rowBoundMs - rowWaitMarginMs;
  };
  return {
    end,
    secondsLeft: () => Math.max(0, Math.floor((end() - performance.now()) / 1000)),
  };
}

function stateOf(pid: number): string {
  try {
    return readFileSync(`/proc/${pid}/stat`, "utf8")
      .replace(/^[\s\S]*\) /, "")
      .slice(0, 1);
  } catch {
    return "gone";
  }
}

export async function untilGone(pid: number, what: string, end: number): Promise<void> {
  if (!Number.isSafeInteger(pid) || pid <= 0) throw new Error(`${what}: ${pid} is no pid`);
  await untilTrue(`pid ${pid}, ${what}, to end`, end, () => {
    const state = stateOf(pid);
    return state === "gone" || state === "Z" || state === "X" ? true : `its state is ${state}`;
  });
}
