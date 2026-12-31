import { expect, test } from "bun:test";
import {
  createDispatchKindSources,
  readDispatchEventHead,
  readDispatchEventIndex,
} from "../../../skills/owner-proxy/scripts/kinds/dispatch/source.ts";
import type { SourceScope } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { readWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import { graphClaims } from "../../../skills/owner-proxy/scripts/lib/wake-graph-claims.ts";
import type { GraphEntry } from "../graph/entry.ts";
import { readGraphAsks } from "../graph/source.ts";

const createdAt = "2026-12-29T09:58:00.000121Z";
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
      { artifact_id: spec, slug: "spec", version: 4 },
      { artifact_id: plan, slug: "plan-md", version: 2 },
    ],
  },
};

const keyedApproval =
  "/api/v1/inbox?assignee=me&kind=approval&waiting_on=human&project=LIVE&project=OTHER&exclude_project=OFF&exclude_project=HIDDEN&view=keys&confirm_empty=true";
const fullApproval =
  "/api/v1/inbox?assignee=me&kind=approval&waiting_on=human&project=LIVE&project=OTHER&exclude_project=OFF&exclude_project=HIDDEN&confirm_empty=true";

function fixtureResponse(path: string, responses: Record<string, unknown>) {
  if (!Object.hasOwn(responses, path)) throw new Error(`Unexpected source request ${path}`);
  return responses[path];
}

test("the waiting and full approval reads scope the Inbox and agree on a sorted document revision", async () => {
  const requests: string[] = [];
  const [source] = createDispatchKindSources(async (_config, path) => {
    requests.push(path);
    if (path === keyedApproval) return [approval];
    if (path === fullApproval) {
      const { project, ...ask } = approval;
      return [
        {
          ...ask,
          issue: { key: `${project}-3`, title: "Release the export", assignee: "ada@example.org" },
          approval: {
            artifact_id: spec,
            name: "spec.md",
            version: 4,
            requested_version: 4,
            documents: [
              { artifact_id: plan, name: "plan.md", version: 2, requested_version: 2 },
              { artifact_id: spec, name: "spec.md", version: 4, requested_version: 4 },
            ],
          },
          waiting_on: "human",
          question: "Approve the specification and the plan?",
          thread: { replies: [], edits: [], answers: [], followers: [] },
        },
      ];
    }
    throw new Error(`Unscoped Inbox request ${path}`);
  });
  expect(source.kind).toBe("approvals");
  const waiting = await source.readWaiting(scope);
  const full = await source.readFull(scope);
  for (const [result, documentKeys] of [
    [waiting, ["spec", "plan-md"]],
    [full, ["spec.md", "plan.md"]],
  ] as const) {
    expect(result).toMatchObject({
      ok: true,
      count: 1,
      items: [
        {
          item: `dispatch://LIVE-3/ask/${askId}`,
          project: "LIVE",
          arrived: createdAt,
          keys: expect.arrayContaining(["LIVE", "LIVE-3", ...documentKeys]),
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
  expect(requests).toEqual([keyedApproval, fullApproval]);
});

test("only the Inbox's explicit none-waiting response confirms an empty read", async () => {
  const requests: string[] = [];
  const [source] = createDispatchKindSources(async (_config, path) => {
    requests.push(path);
    return fixtureResponse(path, {
      [keyedApproval]: { status: "none_waiting" },
      [fullApproval]: [],
    });
  });
  expect(await source.readWaiting(scope)).toEqual({
    ok: true,
    count: 0,
    items: [],
    emptyConfirmed: true,
  });
  expect(await source.readFull(scope)).toEqual({ ok: true, count: 0, items: [] });
  expect(
    requests.map((path) =>
      new URL(path, "https://dispatch.example").searchParams.get("confirm_empty")
    )
  ).toEqual(["true", "true"]);
});

const editedAt = "2026-12-29T09:59:00.000242Z";
const eventAt = "2026-12-29T10:00:00.000363Z";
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
const keyedQuestion =
  "/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&project=LIVE&project=OTHER&exclude_project=OFF&exclude_project=HIDDEN&view=keys&confirm_empty=true";
const approvalScope =
  "assignee=me&kind=approval&project=LIVE&project=OTHER&exclude_project=OFF&exclude_project=HIDDEN";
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
      case keyedQuestion:
        return [question];
      case `/api/v2/events/42?${questionScope}`:
        return {
          id: 42,
          project,
          issue_key: null,
          artifact_id: spec,
          seq: 3,
          notify: false,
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
  expect(await source.readWaiting(scope)).toEqual({ ok: true, count: 1, items: [questionItem] });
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
    return fixtureResponse(path, { [keyedQuestion]: [ordinary, graph] });
  });
  const receipt: GraphEntry = {
    id: "graph-final",
    kind: "graph_items",
    at: eventAt,
    session: "graph-worker",
    item: "notes/item.md",
    revision: "a".repeat(64),
    roles: ["waiting_on"],
    mode: "decide",
    state: "final",
    verdict: "ask",
    act: {
      type: "ask",
      ask_id: graphId,
      project: "LIVE",
      reused: false,
      tracked_by: null,
      question: marker,
      options: [],
      drafts: [],
    },
    evidence: [],
    reason: "Only the owner can decide",
    sha_after: null,
    sha_expected: null,
    reverse: null,
  };
  const claim = (unavailable: boolean) =>
    graphClaims(config, {
      async claimDispatchQuestions() {
        const read = await readGraphAsks(config.graph, [receipt], async (path) => {
          switch (path) {
            case "/api/v1/settings/project-default-assignees":
              return { status: 200, body: [{ project: "LIVE", assignee: "ada@example.org" }] };
            case "/api/v1/asks/open?project=LIVE":
              return unavailable
                ? { status: 503, body: { code: "UNAVAILABLE", message: "Fixture unavailable" } }
                : {
                    status: 200,
                    body: {
                      session_id: "",
                      as_of: eventAt,
                      opened_since: false,
                      count: 2,
                      waiting_on_human: 2,
                      waiting_on_agent: 0,
                      asks: [ordinary, graph].map((row) => ({
                        id: row.id,
                        ref: `dispatch://LIVE/artifact/${spec}/ask/${row.id}`,
                        question: row.question,
                        kind: row.kind,
                        urgency: "normal",
                        created_at: row.created_at,
                        age_seconds: 120,
                        priority: null,
                        resolved_priority: null,
                        priority_from: null,
                        owner: { document: { project: "LIVE", slug: "export-md", name: "Export" } },
                        human_replied: false,
                        last_reply: null,
                        waiting_on: "human",
                        waiting_on_person: "ada@example.org",
                      })),
                    },
                  };
            default:
              throw new Error(`Unexpected graph request ${path}`);
          }
        });
        if (!read.ok) throw new Error(read.reason);
        return new Set(read.asks.keys());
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
  const [, source] = createDispatchKindSources(async (_config, path) =>
    fixtureResponse(path, {
      [`/api/v2/events/42?${questionScope}`]: {
        id: 42,
        project: "LIVE",
        issue_key: null,
        artifact_id: spec,
        seq: 3,
        notify: false,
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
      },
    })
  );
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
    const [source] = createDispatchKindSources(async (_config, path) =>
      fixtureResponse(path, {
        [`/api/v2/events/45?${approvalScope}`]: {
          id: 45,
          project: "LIVE",
          issue_key: "LIVE-3",
          artifact_id: spec,
          seq: 3,
          notify: false,
          created_at: eventAt,
          type: "ask.answered",
          payload: {
            ...approval,
            state: "answered",
            restored,
            answer: { user: "bob@example.org", at: eventAt, selected },
          },
          actor: { kind: "user", id: "bob@example.org" },
        },
      })
    );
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
  const [source] = createDispatchKindSources(async (_config, path) =>
    fixtureResponse(path, {
      [keyedApproval]: [
        {
          ...approval,
          approval: { ...approval.approval, documents: [{ artifact_id: spec, version: 0 }] },
        },
      ],
    })
  );
  expect(await source.readWaiting(scope)).toEqual({
    ok: false,
    error: "Dispatch approval has an invalid document version",
  });
});

test.each([
  { approval_requested_at: "2026-12-29T10:00:00.000042Z" },
  { approval_request_seq: 42 },
  { approval_requested_at: null, approval_request_seq: null },
  { approval_requested_at: "2026-12-29", approval_request_seq: 42 },
  { approval_requested_at: "2026-12-29T09:00:00Z", approval_request_seq: 42 },
  { approval_requested_at: "2026-12-29T10:00:00.000042Z", approval_request_seq: 0 },
  {
    approval_requested_at: "2026-12-29T10:00:00.000042Z",
    approval_request_seq: Number.MAX_SAFE_INTEGER + 1,
  },
])("the Inbox rejects an incomplete or invalid projected request %j", async (invalid) => {
  const [source] = createDispatchKindSources(async () => [{ ...approval, ...invalid }]);
  expect(await source.readWaiting(scope)).toMatchObject({ ok: false, error: expect.any(String) });
});

test("the cursor starts at the safe string head and reads one unfiltered metadata page", async () => {
  const head = await readDispatchEventHead(scope.config, async (_config, path) => {
    expect(path).toBe("/auth/whoami");
    return { kind: "user", login: "ada@example.org", event_head: "40" };
  });
  expect(head).toBe(40);
  const rows = await readDispatchEventIndex(scope.config, head, async (_config, path) => {
    expect(path).toBe("/api/v1/events/log?view=ids&after=40&limit=1000");
    return [
      { id: 42, type: "issue.created" },
      { id: 44, type: "ask.edited", kind: "question", project: "OFF" },
    ];
  });
  expect(rows).toEqual([
    { id: 42, type: "issue.created" },
    { id: 44, type: "ask.edited", kind: "question", project: "OFF" },
  ]);
  await expect(
    readDispatchEventHead(scope.config, async (_config, path) =>
      fixtureResponse(path, {
        "/auth/whoami": {
          kind: "user",
          login: "ada@example.org",
          event_head: "9007199254740993",
        },
      })
    )
  ).rejects.toThrow("invalid event head");
});
