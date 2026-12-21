import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readdir } from "node:fs/promises";
import { join } from "node:path";
import {
  type Cleanup,
  call,
  isSummarization,
  ompNatsGuard,
  toolResultsIn,
} from "@legion/pi-shared/test/omp-harness";
import { until } from "@legion/test-fixtures/wait";
import {
  contextIn,
  goalRig,
  holder,
  itemTitle,
  requestHasGoalTool,
  submit,
  title,
} from "../test/dispatch-goal-omp";

const guard = ompNatsGuard();
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const undo of cleanup.splice(0).reverse()) await undo();
});

for (const kind of ["complete", "drop"] as const) {
  test.skipIf(guard.skip)(
    `a box goal survives restart, then ${kind} reports once without re-entering`,
    async () => {
      const { binary, nats } = guard.setup();
      const rig = await goalRig(binary, cleanup, nats);
      const sid = randomUUID();
      rig.state({ owner: sid, assignedItem: sid });
      let terminal = rig.tui(["--session-id", sid]);
      await rig.registered(sid);
      await rig.deliver(sid, "goal.started", rig.started(sid));
      const started = await rig.request(0);
      expect(requestHasGoalTool(started)).toBe(true);
      expect(contextIn(started)).toContain(itemTitle);
      await until("the start turn to end", () => rig.trace().find(({ kind }) => kind === "end"));
      const native = await until(
        "the start's native goal ID",
        () => rig.trace().find(({ kind, status }) => kind === "native" && status === "active")?.id
      );
      await rig.stop(terminal);
      expect(rig.provider).toHaveLength(1);
      let index = 1;

      if (kind === "complete") {
        const before = rig.trace().length;
        terminal = rig.tui(["--resume", sid], "bare");
        await until("the pinned host restores its saved goal paused without Pi Envoy", () =>
          rig
            .trace()
            .slice(before)
            .find(({ kind, status }) => kind === "mode" && status === "paused")
        );
        expect(rig.provider).toHaveLength(1);
        await submit(terminal, "Read the goal with the context module off.");
        expect(contextIn(await rig.request(index++))).toBeUndefined();
        await until("the control turn to finish", () =>
          rig
            .trace()
            .slice(before)
            .find(({ kind }) => kind === "end")
        );
        await rig.stop(terminal);
      }

      const restart = rig.trace().length;
      const registeredBeforeRestart = rig.requests.length;
      terminal = rig.tui(["--resume", sid]);
      await rig.registered(sid, registeredBeforeRestart);
      await until("Pi Envoy restores the same native goal active", () =>
        rig
          .trace()
          .slice(restart)
          .find(({ kind, status, id }) => kind === "native" && status === "active" && id === native)
      );
      expect(rig.provider).toHaveLength(index);
      rig.reply([call("goal", { op: kind })]);
      await rig.deliver(sid, "goal.wake", rig.wake("finish-local"));
      expect(requestHasGoalTool(await rig.request(index++))).toBe(true);
      const secondStep = await rig.request(index++);
      expect(toolResultsIn(secondStep).at(-1)?.is_error).not.toBe(true);
      expect(toolResultsIn(secondStep).at(-1)?.text).toContain(
        kind === "complete" ? "Status: complete" : "Status: dropped"
      );
      await until("the local end to be reported", () => rig.localEnds[0]);
      expect(rig.localEnds).toEqual([{ session_id: sid, kind, host_goal_id: native }]);
      await until("the local goal to leave native mode", () =>
        rig
          .trace()
          .slice(restart)
          .find(({ kind, status }) => kind === "mode" && status === "inactive")
      );
      await rig.stop(terminal);
      const registeredBeforeLocalEndRestart = rig.requests.length;

      terminal = rig.tui(["--resume", sid]);
      await rig.registered(sid, registeredBeforeLocalEndRestart);
      await rig.deliver(sid, "goal.started", rig.started(sid));
      await rig.deliver(sid, "goal.wake", rig.wake("finish-local"));
      await rig.deliver(sid, "goal.wake", rig.wake("after-local-end"));
      const after = await rig.request(index++);
      expect(requestHasGoalTool(after)).toBe(false);
      expect(contextIn(after)).toContain(itemTitle);
      await until("the wake card was written with its Dispatch wake ID", () =>
        rig.trace().find(({ kind, id }) => kind === "card" && id === "after-local-end")
      );
      expect(
        rig.trace().filter(({ kind, id }) => kind === "card" && id === "finish-local")
      ).toHaveLength(1);
      await until(
        "the turn after the local end to settle",
        () => rig.trace().filter(({ kind }) => kind === "end").length >= index - 1
      );
      await rig.stop(terminal);
      expect(rig.provider).toHaveLength(index);
      expect(rig.localEnds).toHaveLength(1);
    }
  );
}

test.skipIf(guard.skip)(
  "a recorded local completion clears native mode when the host stopped before its teardown",
  async () => {
    const { binary, nats } = guard.setup();
    const rig = await goalRig(binary, cleanup, nats);
    const sid = randomUUID();
    rig.state({ owner: sid, assignedItem: sid });
    let terminal = rig.tui(["--session-id", sid]);
    await rig.registered(sid);
    await rig.deliver(sid, "goal.started", rig.started(sid));
    expect(requestHasGoalTool(await rig.request(0))).toBe(true);
    await until("the native goal's first turn finishes", () =>
      rig.trace().some(({ kind }) => kind === "end")
    );
    rig.reply([call("goal", { op: "complete" })]);
    await rig.deliver(sid, "goal.wake", rig.wake("complete-before-host-exit"));
    const result = await rig.request(2);
    expect(toolResultsIn(result).at(-1)?.text).toContain("Status: complete");
    await until("the recorded local completion", () => rig.localEnds[0]);
    await until("the original host clears goal mode", () =>
      rig.trace().some(({ kind, status }) => kind === "mode" && status === "inactive")
    );
    await rig.stop(terminal);

    const name = (await readdir(rig.sessions)).find((file) => file.endsWith(`_${sid}.jsonl`));
    if (name === undefined) throw new Error("No persisted native goal session");
    const file = join(rig.sessions, name);
    const lines = (await Bun.file(file).text()).trimEnd().split("\n");
    const entries = lines.map((line) => JSON.parse(line));
    const recorded = entries.findIndex((entry) => entry.customType === "dispatch-native-goal-end");
    expect(recorded).toBeGreaterThan(0);
    const teardown = entries.findIndex(
      (entry, index) => index > recorded && entry.type === "mode_change" && entry.mode === "none"
    );
    expect(teardown).toBeGreaterThan(recorded);
    expect(
      entries.slice(0, teardown).findLast((entry) => entry.type === "mode_change")
    ).toMatchObject({ mode: "goal", data: { goal: { status: "complete" } } });
    // Keep the genuine prefix a process loss before the native teardown would have left.
    await Bun.write(file, `${lines.slice(0, teardown).join("\n")}\n`);

    const registrations = rig.requests.length;
    terminal = rig.tui(["--resume", sid]);
    await rig.registered(sid, registrations);
    await rig.deliver(
      sid,
      "goal.wake",
      rig.wake("after-interrupted-teardown"),
      "recovery",
      "written"
    );
    const wake = await rig.request(3);
    expect(requestHasGoalTool(wake)).toBe(false);
    expect(contextIn(wake)).toContain(itemTitle);
    await until(
      "the recovered wake turn finishes",
      () => rig.trace().filter(({ kind }) => kind === "end").length === 3
    );
    await rig.stop(terminal);
    expect(rig.provider).toHaveLength(4);
    expect(rig.localEnds.some((end) => end.kind === "drop")).toBe(false);
  }
);

test.skipIf(guard.skip)(
  "a wake recovers the same native goal after Dispatch fails the startup read",
  async () => {
    const { binary, nats } = guard.setup();
    const rig = await goalRig(binary, cleanup, nats);
    const sid = randomUUID();
    rig.state({ owner: sid, assignedItem: sid });
    let terminal = rig.tui(["--session-id", sid]);
    await rig.registered(sid);
    await rig.deliver(sid, "goal.started", rig.started(sid));
    expect(requestHasGoalTool(await rig.request(0))).toBe(true);
    await until("the start turn ends", () => rig.trace().some(({ kind }) => kind === "end"));
    const native = await until(
      "the original native goal ID",
      () => rig.trace().find(({ kind, status }) => kind === "native" && status === "active")?.id
    );
    await rig.stop(terminal);

    const reads = rig.plansRead.length;
    const events = rig.trace().length;
    const registrations = rig.requests.length;
    rig.state({ route: "unavailable" });
    terminal = rig.tui(["--resume", sid]);
    await rig.registered(sid, registrations);
    await until(
      "startup leaves the bound goal paused after a failed Dispatch read",
      () =>
        rig.plansRead.length > reads &&
        rig
          .trace()
          .slice(events)
          .some(({ kind, status }) => kind === "mode" && status === "paused")
    );
    expect(rig.provider).toHaveLength(1);
    rig.state({ route: undefined });
    await rig.deliver(
      sid,
      "goal.moved",
      { from: holder(sid), to: holder("former-holder") },
      "old-move"
    );
    await until("the late move-away card is written without dropping the native goal", () =>
      rig
        .trace()
        .slice(events)
        .some(({ kind, id }) => kind === "card" && id === "lifecycle:event-old-move")
    );
    await rig.deliver(sid, "goal.wake", rig.wake("restore-after-outage"));
    expect(requestHasGoalTool(await rig.request(1))).toBe(true);
    await until("the wake resumes the same native goal", () =>
      rig
        .trace()
        .slice(events)
        .some(({ kind, status, id }) => kind === "native" && status === "active" && id === native)
    );
    await until(
      "the recovered wake turn ends",
      () => rig.trace().filter(({ kind }) => kind === "end").length === 2
    );
    await rig.stop(terminal);
    expect(rig.localEnds).toEqual([]);
    expect(rig.provider).toHaveLength(2);
  }
);

test.skipIf(guard.skip)(
  "move into a box starts one turn; move away, stop and end only remove its native mode",
  async () => {
    const { binary, nats } = guard.setup();
    const rig = await goalRig(binary, cleanup, nats);
    const sid = randomUUID();
    let activeCount = 0;
    const other = holder("other-goal-holder");
    const terminal = rig.tui(["--session-id", sid]);
    await rig.registered(sid);
    await rig.deliver(sid, "goal.started", rig.started(other.session_id), "wrong-holder");
    await until("an addressed card naming another holder to be written without a turn", () =>
      rig.trace().find(({ kind, id }) => kind === "card" && id === "lifecycle:event-wrong-holder")
    );
    expect(rig.provider).toHaveLength(0);
    for (const end of ["goal.moved", "goal.stopped", "goal.ended"] as const) {
      rig.state({ owner: sid, open: true });
      await rig.deliver(sid, "goal.moved", { from: other, to: holder(sid) });
      const request = await rig.request(activeCount);
      expect({
        hasGoal: requestHasGoalTool(request),
        trace: rig.trace(),
        reads: rig.plansRead,
        context: contextIn(request),
      }).toMatchObject({
        hasGoal: true,
      });
      activeCount++;
      await until(
        "the moved goal's turn to end",
        () => rig.trace().filter(({ kind }) => kind === "end").length >= activeCount
      );
      const before = rig.trace().length;
      rig.state({ owner: other.session_id, open: end === "goal.moved" });
      await rig.deliver(sid, end, {
        from: holder(sid),
        to: other,
        end_reason: "all_items_closed",
        stopped_by: { id: "publisher-owner" },
        open_item_ids: [],
      });
      await until("the terminal goal to leave native mode", () =>
        rig
          .trace()
          .slice(before)
          .find(({ kind, status }) => kind === "mode" && status === "inactive")
      );
      expect(rig.provider).toHaveLength(activeCount);
    }
    await rig.stop(terminal);
    expect(rig.provider).toHaveLength(3);
    expect(rig.localEnds).toEqual([]);
  }
);

test.skipIf(guard.skip)(
  "a Legion-managed non-architect gets item context but no native goal mode",
  async () => {
    const { binary, nats } = guard.setup();
    const rig = await goalRig(binary, cleanup, nats);
    const sid = randomUUID();
    rig.state({ owner: sid, assignedItem: sid });
    const terminal = rig.tui(["--session-id", sid], "managed");
    await rig.registered(sid);
    await rig.deliver(sid, "goal.started", rig.started(sid), "managed-start");
    await until("the managed start card is stored", () =>
      rig.trace().some(({ kind, id }) => kind === "card" && id === "lifecycle:event-managed-start")
    );
    expect(rig.provider).toHaveLength(0);
    await rig.deliver(sid, "goal.wake", rig.wake("managed-wake"));
    const request = await rig.request(0);
    expect(JSON.stringify(request.body.messages)).toContain("managed-wake");
    expect(requestHasGoalTool(request)).toBe(false);
    expect(contextIn(request)).toContain(itemTitle);
    await until("the managed session's wake to end", () =>
      rig.trace().find(({ kind }) => kind === "end")
    );
    await rig.stop(terminal);
    expect(rig.provider).toHaveLength(1);
  }
);

test.skipIf(guard.skip)(
  "RPC takes the Dispatch wake without entering its own goal mode",
  async () => {
    const { binary, nats } = guard.setup();
    const rig = await goalRig(binary, cleanup, nats);
    const sid = randomUUID();
    rig.state({ owner: sid, assignedItem: sid });
    const frames: object[] = [];
    const rpc = rig.rpc((frame) => frames.push(frame), ["--session-id", sid]);
    await rig.registered(sid);
    await rig.deliver(sid, "goal.started", rig.started(sid), "rpc-start");
    await until("the RPC start card is stored", () =>
      rig.trace().some(({ kind, id }) => kind === "card" && id === "lifecycle:event-rpc-start")
    );
    expect(rig.provider).toHaveLength(0);
    await rig.deliver(sid, "goal.wake", rig.wake("rpc-wake"));
    const request = await Promise.race([rig.request(0), rpc.closed]);
    expect(JSON.stringify(request.body.messages)).toContain("rpc-wake");
    expect(contextIn(request)).toContain(itemTitle);
    expect(requestHasGoalTool(request)).toBe(false);
    rpc.send({ type: "goal", id: "native-goal", op: "get" });
    const native = await until("the RPC goal state reply", () =>
      frames.find((frame) => "id" in frame && frame.id === "native-goal")
    );
    expect(native).toMatchObject({ success: true, data: { goal: null } });
    await until("the RPC wake card was written", () =>
      rig.trace().find(({ kind, id }) => kind === "card" && id === "rpc-wake")
    );
    await rpc.end();
    expect(rig.provider).toHaveLength(1);
  }
);

test.skipIf(guard.skip)(
  "the first request after each lifecycle change and wake carries the item holder's newest context",
  async () => {
    const { binary, nats } = guard.setup();
    const rig = await goalRig(binary, cleanup, nats);
    const sid = randomUUID();
    rig.state({ assignedItem: sid });
    let terminal = rig.tui(["--session-id", sid]);
    await rig.registered(sid);
    let index = 0;
    let ends = 0;
    const prompt = async (text: string) => {
      await submit(terminal, text);
      return next();
    };
    const next = async () => {
      const request = await rig.request(index++);
      expect(isSummarization(request)).toBe(false);
      expect(requestHasGoalTool(request)).toBe(false);
      ends++;
      await until(
        "the provider request's turn to end",
        () => rig.trace().filter(({ kind }) => kind === "end").length >= ends
      );
      const context = contextIn(request);
      expect(context).toContain(title);
      expect(context).toContain(itemTitle);
      return context ?? "";
    };
    expect(await prompt("Read my Dispatch item.")).toContain(`| open | ${sid}`);
    await prompt("Give me a second note to summarize.");
    await prompt("Give me a third note to summarize.");
    rig.state({ status: "waiting" });
    await submit(terminal, "/compact");
    await until("the pinned host to commit a compaction", () =>
      rig.trace().some(({ kind }) => kind === "compact")
    );
    expect(rig.provider.slice(index).some(isSummarization)).toBe(true);
    index = rig.provider.length;
    const compacted = await prompt("Read it after compaction.");
    expect(compacted).toContain(`| waiting | ${sid}`);
    expect(compacted).toContain("WAIT-12");

    await rig.stop(terminal);
    rig.state({ status: "open", removed: true });
    terminal = rig.tui(["--resume", sid, "Read it after restart."]);
    expect(await next()).toContain(`| open, removed | ${sid}`);
    await submit(terminal, "/new");
    const newSession = await until(
      "a new session to register",
      () =>
        rig.requests.findLast(
          ({ path, body }) =>
            path === "/v1/interests/subscribe" &&
            typeof body.session_id === "string" &&
            body.session_id !== sid &&
            body.session_id !== ""
        )?.body.session_id as string | undefined
    );
    rig.state({ assignedItem: newSession, removed: false });
    expect(await prompt("Read it in this new session.")).toContain(newSession);

    const wake = async (name: string) => {
      await rig.deliver(newSession, "goal.wake", rig.wake(name));
      return next();
    };
    rig.state({ status: "waiting" });
    expect(await wake("after-check-in")).toContain("WAIT-12");
    rig.state({ owner: newSession, assignedItem: "replacement-item-holder" });
    expect(await wake("after-handoff")).toContain("replacement-item-holder");
    rig.state({ removed: true });
    const removed = await wake("after-removal");
    expect(removed).toContain("waiting, removed");
    const fresh = await wake("no-change");
    expect(fresh.replace(/^Read at .*$/m, "")).toBe(removed.replace(/^Read at .*$/m, ""));
    await rig.deliver(newSession, "goal.wake", rig.wake("no-change"));
    rig.state({ assignedItem: newSession, extraItems: 199 });
    const large = await wake("large-plan");
    expect(
      rig.trace().filter(({ kind, id }) => kind === "card" && id === "no-change")
    ).toHaveLength(1);
    expect(large.length).toBeLessThanOrEqual(10_000);
    expect(large).toMatch(/\n[1-9]\d* more;/);
    expect(large.indexOf("b-publisher:")).toBeLessThan(large.indexOf("block-extra-0:"));
    rig.state({ route: "hang" });
    const stale = await wake("dispatch-unavailable");
    expect(stale).toContain("(stale)");
    expect(stale).toContain("Dispatch goal read failed");
    expect(stale).toContain(large.match(/^Read at .*$/m)?.[0] ?? "missing read time");
    expect(stale).toContain("waiting, removed");
    expect(rig.plansRead).toContain(sid);
    expect(rig.plansRead).toContain(newSession);
    await rig.stop(terminal);
  }
);
