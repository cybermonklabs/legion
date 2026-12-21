import { expect, test } from "bun:test";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { goalContext } from "./goal-context";

const scratch = temporaryDirectories("goal-context");
const sessionId = "my-session";
const issue = "INFRA-10";
const goal = {
  goal_id: "goal-1",
  issue,
  holder: { kind: "session", session_id: "other-session" },
  started_by: "owner",
  started_at: "2026-11-10T10:00:00Z",
  ended_at: null,
  end_reason: null,
  objective: {
    title: "Track the project's output",
    spec: { link: "dispatch://INFRA-10/spec@v5", version: 5 },
    plan_link: "dispatch://INFRA-10/artifact/plan-md",
  },
};

function item(n: number, over: object = {}) {
  return {
    item_id: `item-${n}`,
    issue,
    block_id: `block-${n}`,
    kind: "owner",
    title: `Task ${n} ${"long words 🧭\n".repeat(100)}`,
    state: "open",
    revision: 1,
    ...over,
  };
}

function fixture() {
  const requests: string[] = [];
  const credential = bearerCredential(fixtureSecret("dsp"));
  let answer: (path: string) => Response | Promise<Response> = () =>
    Response.json({ code: "NO_ROUTE" }, { status: 404 });
  const client = () =>
    new DispatchClient(
      "http://dispatch.test",
      credential,
      Object.assign(
        async (request: string | URL | Request) => {
          const path = new URL(request instanceof Request ? request.url : request).pathname;
          requests.push(path);
          return answer(path);
        },
        { preconnect: fetch.preconnect }
      ),
      { retryNoRoute: false }
    );
  const sessionPath = `/api/v2/sessions/${sessionId}/goals`;
  const issuePath = `/api/v2/issues/${issue}/goal`;
  const itemsPath = `/api/v2/issues/${issue}/items`;
  return {
    client,
    requests,
    sessionPath,
    issuePath,
    itemsPath,
    setAnswer: (next: typeof answer) => {
      answer = next;
    },
    serve(items: readonly object[] | null, closed = { done: 0, dropped: 0 }) {
      answer = (path) => {
        if (path === sessionPath)
          return Response.json({
            goals: [{ goal, relation: "item_holder", item_ids: ["item-199"] }],
          });
        if (path === issuePath) return Response.json({ goal });
        if (path === itemsPath) return Response.json({ goal, items, closed });
        return Response.json({ code: "NO_ROUTE" }, { status: 404 });
      };
    },
  };
}

test("renders the holder's waiting and removed item before 199 longer items and counts the rest", async () => {
  const dispatch = fixture();
  dispatch.serve(
    [
      ...Array.from({ length: 199 }, (_, n) => item(n)),
      item(199, {
        state: "waiting",
        holder_session: sessionId,
        removed_at: "2026-11-10T12:00:00Z",
        waits_on: { kind: "issue", ref: "INFRA-11" },
        check_at: "2026-11-11T10:00:00Z",
      }),
    ],
    { done: 2, dropped: 1 }
  );
  const snapshot = await goalContext({
    client: dispatch.client(),
    sessionId,
    cacheDir: await scratch(),
  });
  expect(dispatch.requests).toEqual([dispatch.sessionPath, dispatch.itemsPath]);
  expect(snapshot?.stale).toBe(false);
  expect(snapshot?.text).toContain(goal.objective.title);
  expect(snapshot?.text).toContain(goal.objective.spec.link);
  expect(snapshot?.text).toContain(snapshot?.read_at as string);
  const rows = snapshot?.text.split("\n").filter((line) => line.startsWith("- block-")) ?? [];
  expect(rows.length).toBeGreaterThan(1);
  expect(rows[0]).toMatch(/block-199.*Task 199.*waiting.*removed.*my-session.*INFRA-11/);
  for (const line of rows) expect(line.length).toBeLessThanOrEqual(200);
  expect(snapshot?.text.length).toBeLessThanOrEqual(10_000);
  expect(snapshot?.text).toContain(`${200 - rows.length} more`);
  expect(snapshot?.text).toContain("2 done, 1 dropped");
  expect(snapshot?.text).toContain("`dispatch goal read --issue INFRA-10`");
});

test("shows removed items with their last state even when it was terminal", async () => {
  const dispatch = fixture();
  const removed = "2026-11-10T12:00:00Z";
  dispatch.serve(
    [
      item(1, { state: "done", removed_at: removed, holder_session: sessionId }),
      item(2, { state: "dropped", removed_at: removed }),
      item(3, { state: "done" }),
      item(4, { state: "dropped" }),
    ],
    { done: 2, dropped: 2 }
  );
  const snapshot = await goalContext({
    client: dispatch.client(),
    sessionId,
    cacheDir: await scratch(),
  });
  expect(snapshot?.text).toMatch(/block-1.*done, removed.*my-session/);
  expect(snapshot?.text).toMatch(/block-2.*dropped, removed/);
  expect(snapshot?.text).not.toMatch(/block-[34]/);
  expect(snapshot?.text).toContain("2 done, 2 dropped");
});

test("retains only the last successful content for the same session after a server failure", async () => {
  const dispatch = fixture();
  const cacheDir = await scratch();
  const read = (id = sessionId) =>
    goalContext({ client: dispatch.client(), sessionId: id, issue, cacheDir });
  dispatch.serve([item(10)]);
  const original = await read();
  expect(original?.text).toContain("block-10");
  dispatch.serve([item(20, { holder_session: "next-holder" })]);
  const updated = await read();
  expect(updated?.text).toContain("next-holder");
  expect(updated?.text).not.toContain("block-10");
  dispatch.setAnswer(() =>
    Response.json({ code: "INTERNAL", error: "not available" }, { status: 500 })
  );
  const stale = await read();
  expect(stale?.stale).toBe(true);
  expect(stale?.read_at).toBe(updated?.read_at);
  expect(stale?.text).toContain("block-20");
  expect(stale?.text).toMatch(/read failed/i);
  expect(stale?.text).toContain("not available");
  expect(await read("different-session")).toBeUndefined();
});

test.each([404, 501])(
  "does not send current or cached context for missing C4 or C5 routes (%i)",
  async (status) => {
    const dispatch = fixture();
    const cacheDir = await scratch();
    const read = (key?: string) =>
      goalContext({
        client: dispatch.client(),
        sessionId,
        ...(key === undefined ? {} : { issue: key }),
        cacheDir,
      });
    for (const route of [dispatch.sessionPath, dispatch.issuePath, dispatch.itemsPath]) {
      const key = route === dispatch.sessionPath ? undefined : issue;
      dispatch.serve([item(20)]);
      expect((await read(key))?.text).toContain("block-20");
      dispatch.setAnswer((path) => {
        if (path === route)
          return Response.json(
            { code: status === 404 ? "NOT_FOUND" : "NO_ROUTE", error: "not installed" },
            { status }
          );
        if (path === dispatch.issuePath) return Response.json({ goal });
        if (path === dispatch.sessionPath) return Response.json({ goals: [] });
        throw new Error(`Unexpected read: ${path}`);
      });
      expect(await read(key)).toBeUndefined();
    }
  }
);

test("renders the objective of a live goal whose items list is null", async () => {
  const dispatch = fixture();
  dispatch.serve(null);
  const view = await goalContext({
    client: dispatch.client(),
    sessionId,
    issue,
    cacheDir: await scratch(),
  });
  expect(view?.stale).toBe(false);
  expect(view?.text).toContain(goal.objective.title);
});

test("an architect sees its launch goal and goals where it holds someone else's item", async () => {
  const dispatch = fixture();
  const peer = {
    ...goal,
    issue: "INFRA-12",
    goal_id: "goal-2",
    objective: { ...goal.objective, title: "Ensure the peer launch" },
  };
  const closed = { done: 0, dropped: 0 };
  dispatch.setAnswer((path) => {
    if (path === dispatch.issuePath) return Response.json({ goal });
    if (path === dispatch.sessionPath)
      return Response.json({
        goals: [{ goal: peer, relation: "item_holder", item_ids: ["item-12"] }],
      });
    if (path === dispatch.itemsPath) return Response.json({ goal, items: [item(10)], closed });
    if (path === "/api/v2/issues/INFRA-12/items")
      return Response.json({
        goal: peer,
        items: [item(12, { holder_session: sessionId })],
        closed,
      });
    throw new Error(`Unexpected read: ${path}`);
  });
  const view = await goalContext({
    client: dispatch.client(),
    sessionId,
    issue,
    cacheDir: await scratch(),
  });
  expect(view?.text).toContain(goal.objective.title);
  expect(view?.text).toContain(peer.objective.title);
  expect(view?.text.split("\n").find((line) => line.startsWith("- "))).toContain("block-12");
});

test.each([false, true])(
  "an older read cannot replace newer data or denial (denied: %p)",
  async (denied) => {
    const dispatch = fixture();
    const cacheDir = await scratch();
    const started = Promise.withResolvers<void>();
    const pending = Promise.withResolvers<Response>();
    const closed = { done: 0, dropped: 0 };
    const read = () => goalContext({ client: dispatch.client(), sessionId, cacheDir });
    dispatch.setAnswer((path) => {
      if (path === dispatch.sessionPath)
        return Response.json({ goals: [{ goal, relation: "holder", item_ids: [] }] });
      started.resolve();
      return pending.promise;
    });
    const earlier = read();
    await started.promise;
    if (denied)
      dispatch.setAnswer(() =>
        Response.json({ code: "FORBIDDEN", error: "Access revoked" }, { status: 403 })
      );
    else dispatch.serve([item(2)]);
    const later = await read();
    pending.resolve(Response.json({ goal, items: [item(1)], closed }));
    expect((await earlier)?.text).toContain("block-1");
    dispatch.setAnswer(() => {
      throw new Error("Dispatch unavailable");
    });
    const stale = await read();
    if (denied) {
      expect(later).toBeUndefined();
      expect(stale).toBeUndefined();
    } else {
      expect(later?.text).toContain("block-2");
      expect(stale?.text).toContain("block-2");
      expect(stale?.stale).toBe(true);
    }
  }
);

test("an ingress 404 is an unanswered read, not a confirmed absence of a goal", async () => {
  const dispatch = fixture();
  const cacheDir = await scratch();
  const read = () => goalContext({ client: dispatch.client(), sessionId, cacheDir });
  dispatch.serve([item(3)]);
  expect((await read())?.text).toContain("block-3");
  dispatch.setAnswer(() => new Response("<html>No backend</html>", { status: 404 }));
  const stale = await read();
  expect(stale?.stale).toBe(true);
  expect(stale?.text).toContain("block-3");
});

test.each([null, { ...goal, goal_id: "replacement" }])(
  "does not attach items to a goal that changed between discovery and the items read (%p)",
  async (current) => {
    const dispatch = fixture();
    const cacheDir = await scratch();
    const read = () => goalContext({ client: dispatch.client(), issue, sessionId, cacheDir });
    dispatch.serve([item(5)]);
    expect((await read())?.text).toContain("block-5");
    dispatch.setAnswer((path) => {
      if (path === dispatch.issuePath) return Response.json({ goal });
      if (path === dispatch.sessionPath) return Response.json({ goals: [] });
      if (path === dispatch.itemsPath)
        return Response.json({ goal: current, items: [item(9)], closed: { done: 0, dropped: 0 } });
      throw new Error(`Unexpected read: ${path}`);
    });
    expect(await read()).toBeUndefined();
    dispatch.setAnswer(() => {
      throw new Error("Dispatch is unavailable");
    });
    expect(await read()).toBeUndefined();
  }
);

test("does not call a Legion task open when Dispatch has not reported its state", async () => {
  const dispatch = fixture();
  dispatch.serve([item(1, { kind: "legion", state: null })]);
  const snapshot = await goalContext({
    client: dispatch.client(),
    issue,
    sessionId,
    cacheDir: await scratch(),
  });
  expect(snapshot?.text).toMatch(/block-1.*state not reported/);
});
