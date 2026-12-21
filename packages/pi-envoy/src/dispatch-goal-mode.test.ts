import { expect, test } from "bun:test";
import type { GoalModeRequest } from "@legion/pi-shared/pi-types";
import { DispatchGoalMode, type GoalHost } from "./dispatch-goal-mode";

const goal = { id: "dispatch-a", objective: "Matching objective" };

function rig(openGoal: () => Promise<typeof goal | undefined> = async () => goal) {
  const entries: unknown[] = [];
  const requests: GoalModeRequest[] = [];
  const reported: { id: string; session_id: string; host_goal_id: string; kind: string }[] = [];
  let serial = 0;
  let active = true;
  let busy = false;
  let native: string | undefined;
  let paused = false;
  let duringSet = (): void => {};
  let refusal: { error: Error; id?: string } | undefined;
  const recordMode = () => {
    entries.push({
      type: "mode_change",
      mode: native === undefined ? "none" : paused ? "goal_paused" : "goal",
      data: { goal: { id: native, objective: goal.objective } },
    });
  };
  const host: GoalHost = {
    sessionId: "session-a",
    current: () => active,
    modes: {
      getState: () => ({ goal: { status: native ? (paused ? "paused" : "active") : "inactive" } }),
      set: async (request) => {
        requests.push(request);
        if (busy) return { ok: false, code: "busy", message: "restoring" };
        switch (request.action) {
          case "enter":
            native = `native-${++serial}`;
            break;
          case "resume":
            paused = false;
            break;
          case "drop":
            duringSet();
            native = undefined;
            break;
        }
        recordMode();
        return { ok: true, changed: true };
      },
    },
    branch: () => entries,
    entries: () => entries,
    append: (customType, data) => entries.push({ type: "custom", customType, data }),
    retry: async () => {
      busy = false;
    },
  };
  const create = () =>
    new DispatchGoalMode({
      openGoal,
      report: async (_host, id, event) => {
        reported.push({ id, ...event });
        if (refusal !== undefined && (refusal.id === undefined || refusal.id === id))
          throw refusal.error;
      },
      warn: () => {},
    });
  return {
    host,
    create,
    requests,
    reported,
    busy: () => {
      busy = true;
    },
    pause: () => {
      paused = true;
      busy = true;
      recordMode();
    },
    manualGoal: () => {
      native = `native-${++serial}`;
      recordMode();
    },
    failReport: (error: Error | undefined, id?: string) => {
      refusal = error === undefined ? undefined : { error, id };
    },
    close: () => {
      active = false;
    },
    onDrop: (callback: () => void) => {
      duringSet = callback;
    },
  };
}

test("restores only its own paused native goal after the host stops refusing busy", async () => {
  const test = rig();
  expect(await test.create().start(test.host, goal.id)).toBe(true);
  test.pause();
  await test.create().restore(test.host);
  expect(test.requests.map(({ action }) => action)).toEqual(["enter", "resume", "resume"]);

  test.manualGoal();
  test.pause();
  await test.create().restore(test.host);
  expect(test.requests).toHaveLength(3);
});

test.each(["complete", "dropped"] as const)(
  "persists %s against the Dispatch goal, not its title",
  async (status) => {
    const test = rig();
    const mode = test.create();
    await mode.start(test.host, goal.id);
    await mode.updated(test.host, { id: "not-our-native-goal", status });
    expect(test.reported).toEqual([]);
    await mode.updated(test.host, { id: "native-1", status });
    await mode.updated(test.host, { id: "native-1", status });
    expect(test.reported).toEqual([
      {
        id: goal.id,
        host_goal_id: "native-1",
        kind: status === "complete" ? "complete" : "drop",
        session_id: "session-a",
      },
    ]);
    expect(await test.create().start(test.host, goal.id)).toBe(false);
    expect(test.requests).toHaveLength(1);
  }
);

test("a refused local end is replayed after restart without entering the goal again", async () => {
  const test = rig();
  const mode = test.create();
  await mode.start(test.host, goal.id);
  test.failReport(new Error("Dispatch did not answer the local end"));
  await expect(mode.updated(test.host, { id: "native-1", status: "complete" })).rejects.toThrow(
    "Dispatch did not answer the local end"
  );
  test.failReport(undefined);
  const restarted = test.create();
  await restarted.restore(test.host);
  await test.create().restore(test.host);
  expect(test.reported).toEqual([
    { id: goal.id, host_goal_id: "native-1", kind: "complete", session_id: "session-a" },
    { id: goal.id, host_goal_id: "native-1", kind: "complete", session_id: "session-a" },
  ]);
  expect(await restarted.start(test.host, goal.id)).toBe(false);
});

test("a remote stop drops the native goal without reporting a local drop", async () => {
  const test = rig();
  const mode = test.create();
  await mode.start(test.host, goal.id);
  test.onDrop(() => {
    void mode.updated(test.host, { id: "native-1", status: "dropped" });
  });
  await mode.end(test.host, goal.id);
  expect(test.requests.map(({ action }) => action)).toEqual(["enter", "drop"]);
  expect(test.reported).toEqual([]);
});

test("a previous recipient cannot enter or drop the current session's mode", async () => {
  const test = rig();
  const mode = test.create();
  await mode.start(test.host, goal.id);
  const pending = mode.end(test.host, goal.id);
  test.close();
  await pending;
  expect(await mode.start(test.host, goal.id)).toBe(false);
  expect(test.requests.map(({ action }) => action)).toEqual(["enter"]);
});

test("a Dispatch read that ends after the host leaves cannot enter goal mode", async () => {
  const reading = Promise.withResolvers<void>();
  const answer = Promise.withResolvers<typeof goal>();
  const test = rig(() => {
    reading.resolve();
    return answer.promise;
  });
  const pending = test.create().start(test.host, goal.id);
  await reading.promise;
  test.close();
  answer.resolve(goal);
  expect(await pending).toBe(false);
  expect(test.requests).toEqual([]);
});

test("a busy lifecycle delivery yields so a stop can supersede the retry", async () => {
  let owned = true;
  const test = rig(async () => (owned ? goal : undefined));
  const mode = test.create();
  test.busy();
  expect(await mode.start(test.host, goal.id)).toBe("busy");
  owned = false;
  expect(await mode.start(test.host, goal.id)).toBe(false);
  expect(test.requests.map(({ action }) => action)).toEqual(["enter"]);
});

test("a late move-away does not drop a goal Dispatch moved back to this session", async () => {
  const test = rig();
  const mode = test.create();
  await mode.start(test.host, goal.id);
  await mode.end(test.host, goal.id, { movedAway: true });
  expect(test.requests.map(({ action }) => action)).toEqual(["enter"]);
});

test("a new Dispatch goal supersedes the old managed mode before its delayed stop arrives", async () => {
  const next = { id: "dispatch-b", objective: "Next Dispatch goal" };
  let current = goal;
  const test = rig(async () => current);
  const mode = test.create();
  await mode.start(test.host, goal.id);
  let localEnd: Promise<void> | undefined;
  test.onDrop(() => {
    localEnd = mode.updated(test.host, { id: "native-1", status: "dropped" });
  });
  current = next;
  expect(await mode.start(test.host, next.id)).toBe(true);
  await localEnd;
  expect(await mode.end(test.host, goal.id)).toBe(false);
  expect(test.reported).toEqual([]);
  expect(test.requests).toEqual([
    { mode: "goal", action: "enter", objective: goal.objective },
    { mode: "goal", action: "drop" },
    { mode: "goal", action: "enter", objective: next.objective },
  ]);
});

test("a wake restores the same paused goal when Dispatch answers after restart", async () => {
  let outage = false;
  const test = rig(async () => {
    if (outage) throw new Error("Dispatch unavailable");
    return goal;
  });
  await test.create().start(test.host, goal.id);
  test.pause();
  await test.host.retry();
  const restarted = test.create();
  outage = true;
  await expect(restarted.restore(test.host)).rejects.toThrow("Dispatch unavailable");
  expect(test.host.modes.getState().goal.status).toBe("paused");
  outage = false;
  await restarted.ready(test.host);
  expect(test.host.modes.getState().goal.status).toBe("active");
});

test("an outstanding local end cannot block restoring the next goal", async () => {
  const next = { id: "dispatch-b", objective: "Next goal" };
  let current = goal;
  const test = rig(async () => current);
  const mode = test.create();
  await mode.start(test.host, goal.id);
  test.failReport(new Error("Dispatch did not record the local end"));
  await expect(mode.updated(test.host, { id: "native-1", status: "complete" })).rejects.toThrow();
  await mode.end(test.host, goal.id);
  current = next;
  await mode.start(test.host, next.id);
  test.pause();
  await test.create().restore(test.host);
  expect(test.host.modes.getState().goal.status).toBe("active");
});

test("a refused local end stays owed without hiding the next successful report", async () => {
  const next = { id: "dispatch-b", objective: "Next goal" };
  let current = goal;
  const test = rig(async () => current);
  const mode = test.create();
  await mode.start(test.host, goal.id);
  test.failReport(new Error("Dispatch refused the first local end"), goal.id);
  await expect(mode.updated(test.host, { id: "native-1", status: "complete" })).rejects.toThrow();
  await mode.end(test.host, goal.id);
  current = next;
  await mode.start(test.host, next.id);
  await expect(mode.updated(test.host, { id: "native-2", status: "dropped" })).rejects.toThrow();
  await expect(mode.retryReports(test.host)).rejects.toThrow();
  expect(test.reported.map(({ id }) => id)).toEqual([goal.id, goal.id, next.id, goal.id]);
});
