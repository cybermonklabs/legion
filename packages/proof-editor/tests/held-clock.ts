import { turn } from "@legion/test-fixtures/fake-clock";

interface HeldTimer {
  readonly callback: () => void;
  readonly due: number;
  readonly id: number;
}

export interface HeldClock {
  readonly clearTimeout: (id: number | undefined) => void;
  readonly runNext: () => Promise<boolean>;
  readonly setTimeout: (
    callback: (...args: unknown[]) => void,
    delay?: number,
    ...args: unknown[]
  ) => number;
  readonly spend: (ms: number) => void;
}

export function createHeldClock(): HeldClock {
  let now = 0;
  let nextId = 1;
  const scheduled: HeldTimer[] = [];

  const setTimeoutStandIn = (
    callback: (...args: unknown[]) => void,
    delay = 0,
    ...args: unknown[]
  ): number => {
    const wait = Math.max(0, Number(delay) || 0);
    const id = nextId;
    nextId += 1;
    scheduled.push({ callback: () => callback(...args), due: now + wait, id });
    return id;
  };

  const clearTimeoutStandIn = (id: number | undefined): void => {
    const index = scheduled.findIndex((timer) => timer.id === id);
    if (index >= 0) scheduled.splice(index, 1);
  };

  const runNext = async (): Promise<boolean> => {
    if (scheduled.length === 0) return false;
    let earliest = 0;
    for (let index = 1; index < scheduled.length; index += 1) {
      if (scheduled[index].due < scheduled[earliest].due) earliest = index;
    }
    const [timer] = scheduled.splice(earliest, 1);
    if (timer.due > now) now = timer.due;
    timer.callback();
    await turn();
    return true;
  };

  return {
    clearTimeout: clearTimeoutStandIn,
    runNext,
    setTimeout: setTimeoutStandIn,
    spend: (ms: number): void => {
      now += ms;
    },
  };
}
