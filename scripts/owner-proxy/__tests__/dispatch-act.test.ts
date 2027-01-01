import { expect, test } from "bun:test";
import {
  prepareDispatchAct,
  verifyDispatchAct,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/acts.ts";
import { actText } from "../../../skills/owner-proxy/scripts/lib/act-state.ts";
import type { ActContext } from "../../../skills/owner-proxy/scripts/lib/act-types.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const askId = "13f26125-837a-41fd-842b-e547ae4f391c";
const item = `dispatch://DEMO-1/ask/${askId}`;
const judge = "3d66c368-31f4-4563-8d7e-8d45a24dd2b7";
const other = "0e5cb241-934f-4c68-ade7-aa9e58438801";
const at = "2026-11-26T00:58:11.450230Z";
const owner = "owner@example.com";
const token = "personal-token-7";
const words = "Proceed.\n\nThe owner's proxy wrote this.\n\nOwner proxy act distinct-intent.";
const readPath = `/api/v1/asks/${askId}`;

function fixture(overrides?: Record<string, unknown>): ActContext {
  return {
    config: { owner: { email: owner, github: "owner" }, always_ask: [] } as unknown as ProxyConfig,
    entry: newEntry({
      type: "intent",
      kind: "questions",
      project: "DEMO",
      item,
      mode: "decide",
      session: judge,
      actor: judge,
      judge_session: judge,
      token_id: token,
      action: "answer",
      selected: ["Proceed"],
      revision: null,
      ...overrides,
    }),
    records: [],
    text: words,
  };
}

const waiting = {
  id: askId,
  issue_key: "DEMO-1",
  state: "open",
  kind: "question",
  created_at: at,
  waiting_on_person: owner,
  edited_at: null,
  options: [{ label: "Proceed" }, { label: "Later" }],
};

test.each([
  ["complete history", { ask: { ...waiting, answer: null }, answers: [] }, "missing"],
  ["absent history", { ask: { ...waiting, answer: null } }, "unknown"],
  ["malformed history", { ask: { ...waiting, answer: null }, answers: {} }, "unknown"],
  ["malformed history row", { ask: { ...waiting, answer: null }, answers: [null] }, "unknown"],
  ["absent current answer", { ask: waiting, answers: [] }, "unknown"],
  [
    "mismatched issue",
    { ask: { ...waiting, issue_key: "DEMO-2", answer: null }, answers: [] },
    "unknown",
  ],
  [
    "mismatched ask kind",
    { ask: { ...waiting, kind: "approval", answer: null }, answers: [] },
    "unknown",
  ],
] as const)("Dispatch read-back classifies %s", async (_, envelope, status) => {
  const paths: string[] = [];
  const result = await verifyDispatchAct(fixture(), async (path) => {
    paths.push(path);
    return envelope;
  });
  expect(paths).toEqual([readPath]);
  expect(result.status).toBe(status);
});

test("the question write carries the exact ask revision and offered selection", async () => {
  const bound = fixture({
    act_text: "Proceed.\n\nThe owner's proxy wrote this.",
    intent_id: "distinct-intent",
  });
  bound.text = actText(bound.entry);
  const result = await prepareDispatchAct(bound, async (path) => {
    expect(path).toBe(readPath);
    return { ask: waiting };
  });
  expect(result).toEqual({
    status: "ready",
    write: {
      method: "POST",
      path: `${readPath}/answer`,
      body: {
        actor: { kind: "session", id: judge },
        selected: ["Proceed"],
        text: `Proceed.\n\nOwner proxy act distinct-intent (judge ${judge}).\n\nWritten by the owner's proxy, an agent that acts for the owner.`,
        expected_edited_at: null,
        expected_waiting_on_person: waiting.waiting_on_person,
      },
    },
  });
  expect(
    (await prepareDispatchAct(bound, async () => ({ ask: { ...waiting, edited_at: at } }))).status
  ).toBe("changed");
  expect(
    (
      await prepareDispatchAct(bound, async () => ({
        ask: { ...waiting, state: "answered", answer: { user: owner } },
      }))
    ).status
  ).toBe("answered");
  const freeform = await prepareDispatchAct(fixture({ selected: [] }), async () => ({
    ask: waiting,
  }));
  expect(freeform.status === "ready" && freeform.write.body.selected).toEqual([]);
});

test("a hold added for a sibling document blocks the queued Dispatch approval", async () => {
  const spec = "11111111-1111-4111-8111-111111111111";
  const checks = "22222222-2222-4222-8222-222222222222";
  const documents = [
    { artifact_id: spec, version: 5 },
    { artifact_id: checks, version: 2 },
  ];
  const source = {
    ...waiting,
    kind: "approval",
    approval: {
      documents: [documents[0], { ...documents[1], slug: "verification", name: "Verification.md" }],
    },
  };
  const bound = fixture({ kind: "approvals", action: "approve", revision: { documents } });
  const reads: string[] = [];
  const get = async (path: string) => {
    reads.push(path);
    if (path === readPath) return { ask: source };
    const doc = documents.find(({ artifact_id }) => path === `/api/v1/artifacts/${artifact_id}`);
    if (doc) return { id: doc.artifact_id, versions: [{ number: doc.version }] };
    throw new Error(`Unexpected source read ${path}`);
  };
  expect((await prepareDispatchAct(bound, get)).status).toBe("ready");
  expect(reads.slice(1)).toHaveLength(2);
  for (const key of [checks, "verification", "Verification.md"]) {
    reads.length = 0;
    const newer = { ...bound, config: { ...bound.config, always_ask: [key] } };
    expect((await prepareDispatchAct(newer, get)).status).toBe("wait");
    expect(reads).toEqual([readPath]);
  }
});

test("a hold on the question's document name blocks an otherwise valid answer", async () => {
  const ctx = fixture();
  const get = async () => ({ ask: { ...waiting, anchor_artifact: { name: "Release procedure" } } });
  expect((await prepareDispatchAct(ctx, get)).status).toBe("ready");
  const config = { ...ctx.config, always_ask: ["Release procedure"] };
  expect((await prepareDispatchAct({ ...ctx, config }, get)).status).toBe("wait");
});

test("a saved Dispatch receipt links to the event that carries the original decision", async () => {
  const origin = "https://dispatch.example";
  const priorOrigin = process.env.DISPATCH_PUBLIC_URL;
  process.env.DISPATCH_PUBLIC_URL = origin;
  const act = { session: judge, token_id: token };
  const text = `Ship with the rollback ready.\n\nThe owner's proxy wrote this.\n\nOwner proxy act distinct-intent (judge ${judge}).`;
  const answer = { user: owner, selected: ["Proceed"], text, at, act };
  const current = {
    user: owner,
    selected: ["Later"],
    text: "Wait for checks.",
    at: "2026-11-26T01:00:00Z",
  };
  const ctx = { ...fixture({ write_event_ids: [2711, 2712, 2713] }), text };
  try {
    const result = await verifyDispatchAct(ctx, async (path) => {
      if (path === readPath)
        return {
          ask: { ...waiting, state: "answered", answer: current },
          answers: [answer, current],
        };
      const url = new URL(path, origin);
      const candidate = Number(url.pathname.split("/").at(-1));
      if (![2711, 2712, 2713].includes(candidate)) throw new Error(`Unexpected path ${path}`);
      return {
        id: candidate,
        type: "ask.answered",
        project: "DEMO",
        actor: {
          kind: "user",
          id: owner,
          act: candidate === 2711 ? { ...act, session: other } : act,
        },
        payload: {
          id: askId,
          answer: candidate === 2713 ? { ...answer, selected: ["Later"] } : answer,
        },
      };
    });
    expect(result).toMatchObject({
      status: "confirmed",
      receipt: {
        source_event_id: 2712,
        link: "https://dispatch.example/api/v1/issues/DEMO-1/events?ids=2712",
        decision: "Proceed, Ship with the rollback ready.",
      },
    });
  } finally {
    if (priorOrigin === undefined) delete process.env.DISPATCH_PUBLIC_URL;
    else process.env.DISPATCH_PUBLIC_URL = priorOrigin;
  }
});

test("a source answer and event agreeing on a different option cannot confirm the verdict", async () => {
  const act = { session: judge, token_id: token };
  const answer = { user: owner, selected: ["Later"], text: words, at, act };
  const result = await verifyDispatchAct(fixture({ write_event_ids: [2712] }), async (path) => {
    if (path === readPath)
      return { ask: { ...waiting, state: "answered", answer }, answers: [answer] };
    if (!path.startsWith("/api/v2/events/2712?")) throw new Error(`Unexpected path ${path}`);
    return {
      id: 2712,
      type: "ask.answered",
      project: "DEMO",
      actor: { kind: "user", id: owner, act },
      payload: { id: askId, answer },
    };
  });
  expect(result.status).toBe("missing");
});

test("confirmation identifies the original answer after the source changes", async () => {
  const answer = {
    user: owner,
    selected: ["Proceed"],
    text: words,
    at,
    act: { session: judge, token_id: token },
  };
  const correction = { id: "changed", user: owner, text: "Wait", at: "2026-11-26T00:59:32Z" };
  const changed = { ...waiting, state: "answered", answer: correction };
  const match = await verifyDispatchAct(
    fixture({ write_event_ids: [2711, 2712] }),
    async (path) => {
      if (path === readPath) return { ask: changed, answers: [answer, correction] };
      const url = new URL(path, "https://dispatch.example");
      expect(url.searchParams.get("assignee")).toBe("me");
      expect(url.searchParams.get("kind")).toBe("ask");
      expect(url.searchParams.get("project")).toBe("DEMO");
      const id = Number(url.pathname.split("/").at(-1));
      const act = id === 2712 ? answer.act : { ...answer.act, session: other };
      return {
        id,
        type: "ask.answered",
        project: "DEMO",
        actor: { kind: "user", id: owner, act },
        payload: { id: askId, answer: { ...answer, act } },
      };
    }
  );
  expect(match).toMatchObject({
    status: "confirmed",
    receipt: {
      source_id: "2712",
      source_id_kind: "event",
      source_event_id: 2712,
      acted_at: at,
      read_back: { ask: { answer: correction } },
    },
  });
  const differentSender = { ...answer, act: { session: other, token_id: token } };
  const onlyOther = await verifyDispatchAct(fixture(), async () => ({
    ask: changed,
    answers: [differentSender, correction],
  }));
  expect(onlyOther.status).toBe("missing");
  const differentToken = { ...answer, act: { session: judge, token_id: "another-token" } };
  const onlyDifferentToken = await verifyDispatchAct(fixture(), async () => ({
    ask: changed,
    answers: [differentToken, correction],
  }));
  expect(onlyDifferentToken.status).toBe("missing");
  const missingEvent = await verifyDispatchAct(fixture(), async () => ({
    ask: changed,
    answers: [{ ...answer, id: "native-block-only" }],
  }));
  expect(missingEvent.status).toBe("unknown");
});

const indexAfterSend = "/api/v1/events/log?view=ids&after=2690&limit=1000";
const eventPath = (id: number) => `/api/v2/events/${id}?assignee=me&kind=ask&project=DEMO`;

test.each([
  ["lost response", {}, [indexAfterSend, eventPath(2693)], true],
  ["matching response ID", { write_event_ids: [2693] }, [eventPath(2693)], true],
  [
    "wrong response ID with a matching later event",
    { write_event_ids: [2694] },
    [eventPath(2694)],
    false,
  ],
  ["missing acting token", { token_id: undefined }, [], false],
] as const)("Dispatch answer attribution with %s", async (_, overrides, eventReads, confirmed) => {
  const act = { session: judge, token_id: token };
  const answer = { user: owner, selected: ["Proceed"], text: words, at, act };
  const currentAnswer = { ...answer, id: "answer-block" };
  const paths: string[] = [];
  const match = await verifyDispatchAct(
    fixture({ source_event_head: 2690, ...overrides }),
    async (path) => {
      paths.push(path);
      if (path === readPath) {
        return { ask: { ...waiting, state: "answered", answer: currentAnswer }, answers: [answer] };
      }
      if (path === indexAfterSend) {
        return [
          { id: 2691, type: "ask.answered", kind: "question", project: "OFF" },
          { id: 2692, type: "ask.opened", kind: "question", project: "DEMO" },
          { id: 2693, type: "ask.answered", kind: "question", project: "DEMO" },
        ];
      }
      const id = Number(new URL(path, "https://dispatch.example").pathname.split("/").at(-1));
      return {
        id,
        type: "ask.answered",
        project: "DEMO",
        actor: { kind: "user", id: owner, act: id === 2693 ? act : { ...act, token_id: "other" } },
        payload: { id: askId, answer },
      };
    }
  );
  expect(paths).toEqual([readPath, ...eventReads]);
  expect(match.status).toBe(confirmed ? "confirmed" : "unknown");
  if (confirmed) {
    expect(match).toMatchObject({
      receipt: { source_event_id: 2693, read_back: { answer: currentAnswer } },
    });
  }
});

test("a committed receipt lookup stops after four full index pages", async () => {
  const act = { session: judge, token_id: token };
  const answer = { user: owner, selected: ["Proceed"], text: words, at, act };
  const cursors: number[] = [];
  const match = await verifyDispatchAct(
    fixture({ source_event_head: 2690, dispatch_key_outcome: "committed_no_receipt" }),
    async (path) => {
      if (path === readPath)
        return { ask: { ...waiting, state: "answered", answer }, answers: [answer] };
      const url = new URL(path, "https://dispatch.example");
      expect(url.pathname).toBe("/api/v1/events/log");
      const cursor = Number(url.searchParams.get("after"));
      cursors.push(cursor);
      if (cursors.length === 5) return [];
      return Array.from({ length: 1_000 }, (_, index) => ({
        id: cursor + index + 1,
        type: "ask.opened",
        kind: "question",
        project: "DEMO",
      }));
    }
  );
  expect(match.status).toBe("unknown");
  expect(cursors).toEqual([2690, 3690, 4690, 5690]);
});

test("an exact answer event on a full page stays unconfirmed if a later page also matches", async () => {
  const act = { session: judge, token_id: token };
  const answer = { user: owner, selected: ["Proceed"], text: words, at, act };
  const paths: string[] = [];
  const match = await verifyDispatchAct(fixture({ source_event_head: 2690 }), async (path) => {
    paths.push(path);
    if (path === readPath)
      return { ask: { ...waiting, state: "answered", answer }, answers: [answer] };
    if (path === indexAfterSend) {
      return Array.from({ length: 1_000 }, (_, index) => ({
        id: 2691 + index,
        type: index === 0 ? "ask.answered" : "ask.opened",
        kind: "question",
        project: "DEMO",
      }));
    }
    if (path === "/api/v1/events/log?view=ids&after=3690&limit=1000")
      return [{ id: 3691, type: "ask.answered", kind: "question", project: "DEMO" }];
    const id = path === eventPath(2691) ? 2691 : 3691;
    expect(path).toBe(eventPath(id));
    return {
      id,
      type: "ask.answered",
      project: "DEMO",
      actor: { kind: "user", id: owner, act },
      payload: { id: askId, answer },
    };
  });
  expect(paths).toEqual([
    readPath,
    indexAfterSend,
    eventPath(2691),
    "/api/v1/events/log?view=ids&after=3690&limit=1000",
    eventPath(3691),
  ]);
  expect(match.status).toBe("unknown");
});
