import { expect, test } from "bun:test";
import {
  createDispatchKindSources,
  readDispatchEventHead,
  readDispatchEventIndex,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { readWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { graphClaims } from "../../../skills/owner-proxy/scripts/lib/wake-graph-claims.ts";

const createdAt = "2026-12-29T09:58:00Z";
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const plan = "843b4aec-2804-42a5-9459-c60603000002";
const spec = "843b4aec-2804-42a5-9459-c60603000003";
const scope: SourceScope = {
  config: { owner: { email: "ada@example.org", github: "ada" } } as SourceScope["config"],
  projects: ["LIVE", "OTHER"],
  excludeProjects: ["OFF", "HIDDEN"],
};

const approval = {
  id: askId,
  kind: "approval",
  project: "LIVE",
  issue_key: "LIVE-3",
  artifact_id: spec,
  created_at: createdAt,
  edited_at: null,
  revision: 3,
  approval: {
    artifact_id: spec,
    version: 4,
    documents: [
      { artifact_id: spec, slug: "spec", name: "spec.md", version: 5, requested_version: 4 },
      { artifact_id: plan, slug: "plan-md", name: "plan.md", version: 3, requested_version: 2 },
    ],
  },
  last_reply: null,
};

const inbox =
  "/api/v2/asks?state=open&waiting_on=me&kind=approval&limit=200&project=LIVE&project=OTHER";

function inboxPage(items: readonly unknown[]) {
  return { items, total: items.length, limit: 200, offset: 0 };
}

test.each([
  ["approval", 0, approval],
  ["question", 1, { ...approval, kind: "question" }],
] as const)(
  "the %s wake reads only its kind and refuses a mismatched row",
  async (kind, index, row) => {
    const path = `/api/v2/asks?state=open&waiting_on=me&kind=${kind}&limit=200&project=LIVE&project=OTHER`;
    const calls: string[] = [];
    const sources = createDispatchKindSources(async (_, request) => {
      calls.push(request);
      const wrongKind = kind === "approval" ? { ...question, last_reply: null } : approval;
      return inboxPage([calls.length === 1 ? row : wrongKind]);
    });
    expect(await sources[index].readWaiting(scope)).toMatchObject({ ok: true, count: 1 });
    expect(await sources[index].readFull(scope)).toMatchObject({
      ok: false,
      error: expect.stringContaining("outside the requested kind"),
    });
    expect(calls).toEqual([path, path]);
  }
);

test.each(["approval", "question"] as const)(
  "a %s kind rejected by the current server never retries without the filter",
  async (kind) => {
    const calls: string[] = [];
    const [approvals, questions] = createDispatchKindSources(async (_, path) => {
      calls.push(path);
      throw new Error("HTTP 400 QUERY_KEY_UNKNOWN: kind");
    });
    const result = await (kind === "approval" ? approvals : questions).readWaiting({
      config: scope.config,
    });
    expect(result).toMatchObject({
      ok: false,
      error: expect.stringContaining("QUERY_KEY_UNKNOWN"),
    });
    expect(calls).toEqual([`/api/v2/asks?state=open&waiting_on=me&kind=${kind}&limit=200`]);
  }
);

test("the waiting and full approval reads scope the Inbox and agree on a sorted document revision", async () => {
  const requests: string[] = [];
  const [source] = createDispatchKindSources(async (_config, path) => {
    requests.push(path);
    if (path !== inbox) throw new Error(`Unscoped Inbox request ${path}`);
    return inboxPage([approval]);
  });
  expect(source.kind).toBe("approvals");
  const waiting = await source.readWaiting(scope);
  const full = await source.readFull(scope);
  for (const result of [waiting, full]) {
    expect(result).toMatchObject({
      ok: true,
      count: 1,
      items: [
        {
          item: `dispatch://LIVE-3/ask/${askId}`,
          project: "LIVE",
          arrived: createdAt,
          keys: expect.arrayContaining(["LIVE", "LIVE-3", "spec", "plan-md", "spec.md", "plan.md"]),
          last_reply_at: null,
          revision: {
            documents: [
              { artifact_id: plan, version: 2 },
              { artifact_id: spec, version: 4 },
            ],
          },
        },
      ],
    });
    if (!result.ok) throw new Error(result.error);
    expect(result.items[0]?.revision_arrived).toBeUndefined();
    expect(result.items[0]?.request_seq).toBeUndefined();
    const work = readWork({
      ...result.items[0],
      kind: "approvals",
      entry_id: "found-entry",
      free_at: null,
      mode: "shadow",
    });
    expect(work.revision).toEqual({
      documents: [
        { artifact_id: plan, version: 2 },
        { artifact_id: spec, version: 4 },
      ],
    });
  }
  expect(requests).toEqual([inbox, inbox]);
});

test("only a valid empty Inbox page confirms an empty read", async () => {
  const requests: string[] = [];
  const [source] = createDispatchKindSources(async (_config, path) => {
    requests.push(path);
    return requests.length === 1 ? inboxPage([]) : { ...inboxPage([]), total: 1 };
  });
  expect(await source.readWaiting(scope)).toEqual({
    ok: true,
    count: 0,
    items: [],
    emptyConfirmed: true,
  });
  expect(await source.readFull(scope)).toMatchObject({
    ok: false,
    error: expect.stringContaining("invalid waiting asks page"),
  });
  expect(requests).toEqual([inbox, inbox]);
});

const editedAt = "2026-12-29T09:59:00Z";
const eventAt = "2026-12-29T10:00:00Z";
const question = {
  id: askId,
  kind: "question",
  project: "LIVE",
  issue_key: null,
  artifact_id: spec,
  artifact_slug: "export-md",
  created_at: createdAt,
  edited_at: editedAt,
  revision: 2,
};
const questionScope =
  "assignee=me&kind=ask&project=LIVE&project=OTHER&exclude_project=OFF&exclude_project=HIDDEN";
const questionItem = {
  item: `dispatch://LIVE/artifact/${spec}/ask/${askId}`,
  project: "LIVE",
  arrived: createdAt,
  revision: editedAt,
  revision_arrived: editedAt,
  keys: ["LIVE", spec, "export-md"],
};

test("question reads preserve the document reference and replaced answer in event replay", async () => {
  const requests: string[] = [];
  const answer = { user: "ada@example.org", selected: ["Yes"], text: null, at: eventAt };
  const previousAnswer = {
    user: "ada@example.org",
    selected: ["No"],
    text: null,
    at: editedAt,
    act: { session: "session-1234", session_proven: true, token_id: "token-1" },
  };
  const { project, ...payload } = question;
  const [, source] = createDispatchKindSources(async (_config, path) => {
    requests.push(path);
    switch (path) {
      case "/api/v2/asks?state=open&waiting_on=me&kind=question&limit=200&project=LIVE&project=OTHER":
        return inboxPage([{ ...question, last_reply: null }]);
      case `/api/v2/events/42?${questionScope}`:
        return {
          id: 42,
          project,
          created_at: eventAt,
          type: "ask.answered",
          payload: { ...payload, state: "answered", answer, previous_answer: previousAnswer },
          actor: { kind: "user", id: "ada@example.org", proven: true },
        };
      case `/api/v2/events/43?${questionScope}`:
        return undefined;
      case `/api/v2/events/45?${questionScope}`:
        return null;
      default:
        throw new Error(`Unexpected source request ${path}`);
    }
  });
  expect(await source.readWaiting(scope)).toEqual({
    ok: true,
    count: 1,
    items: [{ ...questionItem, last_reply_at: null }],
  });
  expect(
    await source.fromEvents?.(
      { id: 42, project: "LIVE", kind: "question", type: "ask.answered" },
      scope
    )
  ).toEqual({
    id: 42,
    at: eventAt,
    item: questionItem,
    state: "closed",
    ownerAnswer: answer,
    previousAnswer,
    answer: { at: eventAt, receipt: "/api/v2/events/42", outcome: "answered" },
  });
  expect(
    await source.fromEvents?.(
      { id: 43, project: "LIVE", kind: "question", type: "ask.opened" },
      scope
    )
  ).toBeNull();
  expect(
    await source.fromEvents?.(
      { id: 44, project: "OFF", kind: "question", type: "ask.opened" },
      scope
    )
  ).toBeNull();
  await expect(
    source.fromEvents?.({ id: 45, project: "LIVE", kind: "question", type: "ask.opened" }, scope)
  ).rejects.toThrow("invalid detail");
  expect(requests).toHaveLength(4);
});

test("a graph marker never excludes an ordinary ask or an ask whose graph consumer is down", async () => {
  const graphId = "843b4aec-2804-42a5-9459-c60603000009";
  const marker = "Owner proxy graph item: notes/item.md";
  const ordinary = { ...question, question: `${marker}\n\nCan you check the next item?` };
  const graph = { ...question, id: graphId, question: marker };
  const config = {
    ...scope.config,
    projects: {},
    graph: { mode: "shadow", recordsProject: "LIVE", ownerEmail: "ada@example.org" },
  } as SourceScope["config"];
  const [, source] = createDispatchKindSources(async (_, path) => {
    expect(
      new URL(path, "https://dispatch.example").searchParams.has("exclude_question_prefix")
    ).toBe(false);
    return inboxPage([
      { ...ordinary, last_reply: null },
      { ...graph, last_reply: null },
    ]);
  });
  const claim = (unavailable: boolean) =>
    graphClaims(config, {
      async claimDispatchQuestions() {
        if (unavailable) throw new Error("The graph source is unavailable");
        return new Set([graphId]);
      },
    });
  const checked = await source.readWaiting({ ...scope, claimedGraphAsks: claim(false) });
  const down = await source.readWaiting({ ...scope, claimedGraphAsks: claim(true) });
  expect(checked).toMatchObject({ ok: true, items: [{ item: questionItem.item }] });
  expect(down).toMatchObject({
    ok: true,
    items: [{ item: questionItem.item }, { item: questionItem.item.replace(askId, graphId) }],
  });
});

test("an answer with an agent act closes the item without teaching from it", async () => {
  const [, source] = createDispatchKindSources(async () => ({
    id: 42,
    project: "LIVE",
    created_at: eventAt,
    type: "ask.answered",
    payload: {
      ...question,
      state: "answered",
      previous_answer: { user: "ada@example.org", selected: ["No"], at: editedAt },
      answer: {
        user: "ada@example.org",
        at: eventAt,
        act: { session: "session-1234", token_id: "token-1" },
      },
    },
    actor: { kind: "user", id: "ada@example.org", proven: true },
  }));
  const event = await source.fromEvents?.(
    { id: 42, project: "LIVE", kind: "question", type: "ask.answered" },
    scope
  );
  expect(event?.state).toBe("closed");
  expect(event?.answer).toEqual({ at: eventAt, receipt: "/api/v2/events/42", outcome: "answered" });
  expect(event?.ownerAnswer).toBeUndefined();
  expect(event?.previousAnswer).toBeUndefined();
});

test("only a real answer to an approval request is a final decision receipt", async () => {
  for (const [selected, restored, outcome] of [
    [["Approve"], false, "approved"],
    [["Request changes"], false, "changes_requested"],
    [["Approve"], true, undefined],
    [["Dismiss"], false, undefined],
  ] as const) {
    const [source] = createDispatchKindSources(async () => ({
      id: 45,
      project: "LIVE",
      created_at: eventAt,
      type: "ask.answered",
      payload: {
        ...approval,
        state: "answered",
        restored,
        answer: { user: "bob@example.org", at: eventAt, selected },
      },
      actor: { kind: "user", id: "bob@example.org" },
    }));
    const event = await source.fromEvents?.(
      { id: 45, project: "LIVE", kind: "approval", type: "ask.answered" },
      scope
    );
    expect(event?.answer).toEqual(
      outcome ? { at: eventAt, receipt: "/api/v2/events/45", outcome } : undefined
    );
    expect(event?.ownerAnswer).toBeUndefined();
  }
});

test("a malformed approval is unreadable instead of disappearing from the Inbox", async () => {
  const [source] = createDispatchKindSources(async () =>
    inboxPage([
      {
        ...approval,
        approval: {
          ...approval.approval,
          documents: [{ artifact_id: spec, version: 4, requested_version: 0 }],
        },
      },
    ])
  );
  expect(await source.readWaiting(scope)).toMatchObject({
    ok: false,
    error: expect.stringContaining("invalid requested document version"),
  });
});

test.each([
  { last_reply: undefined },
  { last_reply: { created_at: null } },
  { last_reply: { created_at: "2026-12-29" } },
  { last_reply: "2026-12-29T10:00:00.000042Z" },
  { approval: { documents: [] } },
  { approval: { documents: [{ artifact_id: spec, version: 4 }] } },
  {
    approval: {
      documents: [{ artifact_id: spec, requested_version: Number.MAX_SAFE_INTEGER + 1 }],
    },
  },
])("the Inbox rejects incomplete or invalid waiting ask metadata %j", async (invalid) => {
  const [source] = createDispatchKindSources(async () => inboxPage([{ ...approval, ...invalid }]));
  expect(await source.readWaiting(scope)).toMatchObject({ ok: false, error: expect.any(String) });
});

test("the cursor starts at the safe string head and reads one unfiltered metadata page", async () => {
  const head = await readDispatchEventHead(scope.config, async (_config, path) => {
    expect(path).toBe("/auth/whoami");
    return { kind: "user", login: "ada@example.org", event_head: "40" };
  });
  expect(head).toBe(40);
  const rows = await readDispatchEventIndex(scope.config, head, async (_config, path) => {
    expect(path).toBe("/api/v2/events?after=40&limit=1000");
    return {
      items: [
        { id: 42, type: "issue.created", project: "OFF", payload: { key: "OFF-3" } },
        { id: 44, type: "ask.edited", project: "OFF", payload: { kind: "question" } },
      ],
      next: null,
    };
  });
  expect(rows).toEqual([
    { id: 42, type: "issue.created" },
    { id: 44, type: "ask.edited", kind: "question", project: "OFF" },
  ]);
  await expect(
    readDispatchEventHead(scope.config, async () => ({
      kind: "user",
      login: "ada@example.org",
      event_head: "9007199254740993",
    }))
  ).rejects.toThrow("invalid event head");
});
