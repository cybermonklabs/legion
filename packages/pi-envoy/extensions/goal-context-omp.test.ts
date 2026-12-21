import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { type Cleanup, isSelfCheck, ownMessages } from "@legion/pi-shared/test/omp-harness";
import { settled, until } from "@legion/test-fixtures/wait";
import { contextIn, goalRig, issue, itemTitle } from "../test/dispatch-goal-omp";

const binary = process.env.LEGION_TEST_OMP;
const skip = binary === undefined && process.env.GITHUB_ACTIONS !== "true";
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const undo of cleanup.splice(0).reverse()) await undo();
});

test.skipIf(skip).each(["missing-session", "missing-items"] as const)(
  "an older Dispatch with %s gives the model neither goal context nor a failure line",
  async (route) => {
    if (binary === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const rig = await goalRig(binary, cleanup);
    const sid = randomUUID();
    rig.state({ assignedItem: sid });
    let ends = 0;
    const observeTurnEnd = (frame: object) => {
      if ("type" in frame && frame.type === "agent_end") ends++;
    };
    let rpc = rig.rpc(observeTurnEnd, ["--session-id", sid]);
    rpc.send({ type: "prompt", message: "The control: Dispatch serves my item." });
    const positive = await settled(
      "working goal route on a real provider request",
      Promise.race([rig.request(0), rpc.closed])
    );
    expect(contextIn(positive)).toContain(itemTitle);
    await settled(
      "the original session to finish its turn before restarting",
      Promise.race([until("the original agent_end", () => ends === 1), rpc.closed])
    );
    await rpc.end();
    rig.state({ route });
    rpc = rig.rpc(observeTurnEnd, ["--resume", sid]);
    rpc.send({ type: "prompt", message: "Do not report an absent goal route as a failure." });
    const preDeploy = await settled(
      "provider request without the goal route",
      Promise.race([rig.request(1), rpc.closed])
    );
    expect(contextIn(preDeploy)).toBeUndefined();
    expect(JSON.stringify(preDeploy.body.messages)).not.toContain("Dispatch goal read failed");
    expect(rig.plansRead.filter((id) => id === sid)).toHaveLength(2);
    expect(
      rig.requests.filter(({ path }) => path === `/api/v2/issues/${issue}/items`)
    ).toHaveLength(route === "missing-items" ? 2 : 1);
    await settled(
      "the resumed session to finish its turn",
      Promise.race([until("the resumed agent_end", () => ends === 2), rpc.closed])
    );
    await rpc.end();
  }
);

for (const change of ["visit", "fork"] as const) {
  test.skipIf(skip)(`goal context on the first request after an RPC ${change}`, async () => {
    if (binary === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const rig = await goalRig(binary, cleanup);
    const sid = randomUUID();
    rig.state({ assignedItem: sid });
    const frames: Record<string, unknown>[] = [];
    const rpc = rig.rpc(
      (frame) => frames.push(frame as Record<string, unknown>),
      ["--session-id", sid],
      change === "fork"
    );
    const command = async (type: string, params: Record<string, unknown> = {}) => {
      const id = randomUUID();
      rpc.send({ ...params, id, type });
      const reply = await Promise.race([
        until(`${type} returns`, () =>
          frames.find((frame) => frame.type === "response" && frame.id === id)
        ),
        rpc.closed,
      ]);
      expect(reply.success).toBe(true);
      return reply.data as Record<string, unknown> | undefined;
    };
    const prompt = async (index: number) => {
      const message = `Read my item, request ${index}.`;
      const before = rig.provider.length;
      rpc.send({ type: "prompt", message });
      const sent = await Promise.race([
        until(`the main model request for ${message}`, () => {
          const at = rig.provider.findIndex(
            (request, position) =>
              position >= before &&
              !isSelfCheck(request) &&
              JSON.stringify(ownMessages(request.body)).includes(message)
          );
          const request = rig.provider[at];
          return request === undefined
            ? undefined
            : { context: contextIn(request), reads: rig.goalReadsAtRequest[at] };
        }),
        rpc.closed,
      ]);
      await until(
        `request ${index} finishes`,
        () => rig.trace().filter(({ kind }) => kind === "end").length > index
      );
      return sent;
    };
    if (change === "visit") {
      rpc.send({ type: "btw", question: "A side question before the first main request." });
      const side = await Promise.race([rig.request(0), rpc.closed]);
      expect(isSelfCheck(side)).toBe(true);
      expect(contextIn(side)).toBeUndefined();
    }
    const first = await prompt(0);
    const before = await command("get_state");
    expect(before?.sessionId).toBe(sid);
    if (change === "fork") {
      expect(first.context).toBeUndefined();
      expect(rig.plansRead).toEqual([]);
      expect(await command("fork")).toMatchObject({ cancelled: false });
      const newId = (await command("get_state"))?.sessionId;
      if (typeof newId !== "string") throw new Error("fork did not produce a session ID");
      expect(newId).not.toBe(sid);
      rig.state({ assignedItem: newId, status: "waiting" });
      const returned = await prompt(1);
      expect(returned.context, JSON.stringify(returned.reads)).toContain("WAIT-12");
      expect(rig.plansRead).toEqual([newId]);
    } else {
      expect(first.context, JSON.stringify(first.reads)).toContain(" | open");
      expect(typeof before?.sessionFile).toBe("string");
      await command("new_session");
      expect((await command("get_state"))?.sessionId).not.toBe(sid);
      rig.state({ status: "waiting" });
      await command("switch_session", { sessionPath: before?.sessionFile });
      const returned = await prompt(1);
      expect(returned.context, JSON.stringify(returned.reads)).toContain("WAIT-12");
      expect(rig.plansRead).toEqual([sid, sid]);
    }
    await rpc.end();
  });
}

test.skipIf(skip)(
  "the first RPC goal read can miss its items reply without skipping goal discovery",
  async () => {
    if (binary === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const rig = await goalRig(binary, cleanup);
    const sid = randomUUID();
    const rpc = rig.rpc(() => {}, ["--session-id", sid]);
    const goals = `/api/v2/sessions/${sid}/goals`;
    const items = `/api/v2/issues/${issue}/items`;
    rig.state({ assignedItem: sid, route: "hang-items" });
    rpc.send({ type: "prompt", message: "Read the goal with no items answer." });
    const request = await Promise.race([rig.request(0), rpc.closed]);
    expect(rig.goalReadsAtRequest[0]).toEqual([
      { path: goals, status: 200, found: true },
      { path: items },
    ]);
    expect(contextIn(request)).toBeUndefined();
    await until("the no-answer turn finishes", () =>
      rig.trace().some(({ kind }) => kind === "end")
    );
    await rpc.end();

    rig.state({ route: undefined });
    const resumed = rig.rpc(() => {}, ["--resume", sid]);
    resumed.send({ type: "prompt", message: "Read the goal after Dispatch answers." });
    const available = await Promise.race([rig.request(1), resumed.closed]);
    expect(rig.goalReadsAtRequest[1]?.slice(-2)).toEqual([
      { path: goals, status: 200, found: true },
      { path: items, status: 200 },
    ]);
    expect(contextIn(available)).toContain(itemTitle);
    await until(
      "the resumed turn finishes",
      () => rig.trace().filter(({ kind }) => kind === "end").length === 2
    );
    await resumed.end();
  }
);
