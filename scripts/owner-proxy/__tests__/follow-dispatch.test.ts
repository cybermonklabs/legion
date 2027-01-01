import { expect, test } from "bun:test";
import { createDispatchInspector } from "../../../skills/owner-proxy/scripts/kinds/follow/dispatch.ts";
import type { FollowRecord } from "../../../skills/owner-proxy/scripts/kinds/follow/records.ts";
import { followReport } from "../../../skills/owner-proxy/scripts/kinds/follow/report.ts";
import {
  type FollowDue,
  type FollowInspection,
  type FollowWrite,
  followWriteCancelled,
} from "../../../skills/owner-proxy/scripts/kinds/follow/types.ts";
import { prepareFollowWork } from "../../../skills/owner-proxy/scripts/kinds/follow/wake.ts";
import {
  type FollowRuntime,
  followWorker,
} from "../../../skills/owner-proxy/scripts/kinds/follow/worker.ts";
import type { ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { stringField } from "../../../skills/owner-proxy/scripts/lib/json.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";
import { listWork } from "../../../skills/owner-proxy/scripts/lib/wake-work.ts";

const askId = "672a6884-ab89-4c56-8b92-190040000001";
const artifact = "672a6884-ab89-4c56-8b92-190040000002";
const commentId = "672a6884-ab89-4c56-8b92-190040000003";
const asker = { kind: "session", id: "agent-asker", proven: true };
const cover = { kind: "session", id: "agent-cover", proven: true };
const proxyAttribution = { judge_session: "agent-proxy", token_id: "" };
const proxyAuthor = {
  kind: "session",
  id: "agent-proxy",
  proven: true,
  act: {
    session: proxyAttribution.judge_session,
    session_proven: true,
  },
};
const before = "2026-12-20T10:00:00Z";
const decided = "2026-12-20T11:00:00Z";
const after = "2026-12-20T12:00:00Z";
const mark = "follow-ops-17-001";
const issueRef = "dispatch://OPS-17";
const askRef = "dispatch://OPS-17/ask/672a6884-ab89-4c56-8b92-190040000001";
const config = { owner: { email: "owner@example.org", github: "owner" } } as ProxyConfig;
const question: FollowDue = {
  decision: {
    kind: "questions",
    project: "OPS",
    item: askRef,
    revision: null,
    at: decided,
    outcome: "answered",
    receipt: "70",
  },
  step: "asker_action",
  since: decided,
  due: "2026-12-20T15:00:00Z",
  stalls: 0,
};
const approval: FollowDue = {
  ...question,
  decision: {
    ...question.decision,
    kind: "approvals",
    revision: { documents: [{ artifact_id: artifact, version: 5 }] },
    outcome: "approved",
  },
  step: "approval_progress",
};

const comment = {
  id: commentId,
  issue_key: "OPS-17",
  artifact_id: null,
  ask_id: askId,
  author: cover,
  body: "Please post your next action on this answer.",
  created_at: after,
  edited_at: null,
  deleted_at: null,
  anchor: null,
  reply_to: null,
  answers: null,
  turn: null,
  resolved: false,
  resolved_by: null,
  resolved_at: null,
  deleted_by: null,
  suggestion: null,
  reply_block: null,
  mentions: [{ target: "session:agent-asker", session_id: "agent-asker", delivery: "prompt" }],
  deliveries: [
    {
      comment_id: commentId,
      target: "session:agent-asker",
      session_id: "agent-asker",
      state: "sent",
      attempt: 1,
      delivery: "prompt",
      envelope_id: "sent-envelope",
      duplicate: false,
      error: null,
      resolve_error: null,
      reply_id: null,
      created_at: after,
    },
  ],
};

function issueEvent(
  id: number,
  seq: number,
  type: string,
  created_at: string,
  payload: unknown,
  actor = cover
) {
  return {
    id,
    seq,
    type,
    created_at,
    payload,
    actor,
    issue_key: "OPS-17",
    artifact_id: null,
    project: "OPS",
    notify: true,
  };
}

function fixture(
  options: {
    kind?: "question" | "approval";
    asker?: { kind: "user"; id: string };
    replies?: unknown[];
    events?: unknown[];
    issue?: Record<string, unknown>;
    unreadable?: boolean;
    projectDocument?: boolean;
    steps?: unknown[];
    stepsUnreadable?: boolean;
    resolution?: unknown;
    identityFailure?: boolean;
    message?: Record<string, unknown>;
    issueComment?: Record<string, unknown>;
    nextDeliveryAttempt?: number;
    session?: string;
    onPost?: (path: string, body: Record<string, unknown>, key: string) => unknown;
  } = {}
) {
  const operations: unknown[] = [];
  const keys: (string | undefined)[] = [];
  const posted: { path: string; body: Record<string, unknown>; key: string }[] = [];
  const reads: string[] = [];
  const session = options.session ?? "agent-proxy";
  const transport = {
    async read(_config: ProxyConfig, path: string): Promise<unknown> {
      reads.push(path);
      if (path === `/api/v1/asks/${askId}`)
        return {
          ask: {
            id: askId,
            kind: options.kind ?? "question",
            issue_key: options.projectDocument ? null : "OPS-17",
            artifact_id: options.projectDocument ? artifact : null,
            block_id: null,
            author: options.asker ?? asker,
            anchor: null,
            created_at: before,
            edited_at: null,
            state: "answered",
            question: "Can we publish?",
            options: [],
            multiple: false,
            urgency: "med",
            answer: { user: "owner@example.org", text: "Yes", selected: [], at: decided },
            resolution: options.resolution ?? null,
            asked_of: null,
            asked_of_by: null,
            asked_of_at: null,
          },
          claimant: null,
          route: null,
          route_status: null,
          route_holder: null,
          route_status_reason: null,
          replies: options.replies ?? [],
          edits: [],
          answers: [],
          followers: [],
        };
      if (path === "/api/v2/issues/OPS-17?exclude=artifacts&include=reach,plan_needs")
        return {
          key: "OPS-17",
          project: "OPS",
          status: "in_progress",
          assignee: "maintainer@example.org",
          claim: null,
          route: null,
          blocked_by: [],
          needs: [],
          plan_needs: [],
          reach: { route_status: null, holder_state: null },
          ...options.issue,
        };
      if (path === `/api/v1/artifacts/${artifact}`)
        return {
          id: artifact,
          issue_key: null,
          project: "OPS",
          session_id: null,
          slug: "proposal-md",
          name: "proposal.md",
          kind: "doc",
          primary: false,
          created_by: asker,
          created_at: before,
          versions: [],
        };
      if (path === "/api/v2/issues/OPS-17/steps?limit=200&offset=0") {
        if (options.stepsUnreadable) throw new Error("Dispatch steps read failed");
        return { items: options.steps ?? [], total: null, limit: 200, offset: 0 };
      }
      if (options.message && path === `/api/v1/issues/OPS-17/messages/${options.message.id}`) {
        return { message: options.message, replies: [] };
      }
      if (options.issueComment && path === `/api/v1/comments/${options.issueComment.id}`) {
        return { comment: options.issueComment, replies: [] };
      }
      if (
        path.startsWith("/api/v1/issues/OPS-17/events?") ||
        path.startsWith(`/api/v1/artifacts/${artifact}/events?`)
      ) {
        if (options.unreadable) return { error: "FORBIDDEN" };
        const filters = new URL(path, "https://dispatch.example").searchParams
          .get("exclude_types")
          ?.split(",");
        return (options.events ?? []).filter(
          (event) => !filters?.includes(stringField(event, "type"))
        );
      }
      throw new Error(`Unexpected Dispatch read ${path}`);
    },
  };
  const inspect = createDispatchInspector(transport.read, {
    session: () => session,
    checkIdentity: async (session) => {
      operations.push(["identity", session]);
      if (options.identityFailure)
        throw new Error("Dispatch says this credential belongs to the owner");
      return { judge_session: session, token_id: "" };
    },
    post: async (path, body, key, beforeWrite) => {
      if (beforeWrite && !(await beforeWrite())) return followWriteCancelled;
      operations.push(["post", path, body]);
      keys.push(key);
      posted.push({ path, body, key });
      if (options.onPost) return options.onPost(path, body, key);
      if (path === `/api/v1/comments/${commentId}/deliveries`)
        return {
          status: "created",
          receipt: {
            comment_id: commentId,
            target: "session:agent-asker",
            attempt: options.nextDeliveryAttempt ?? 2,
            state: "pending",
            requested_by: proxyAuthor,
            ...body,
          },
        };
      return { status: "created", receipt: { ...comment, ...body, author: proxyAuthor } };
    },
  });
  return { inspect, operations, keys, posted, read: transport.read, reads };
}

test("only a post-answer comment by the asker advances a question", async () => {
  const proxy = { kind: "session", id: "agent-proxy", proven: true };
  const issueComment = { ...comment, ask_id: askId, author: asker, body: "I filed the change." };
  const events = [
    issueEvent(13, 13, "comment.created", after, { ...issueComment, author: proxy }, proxy),
    issueEvent(11, 11, "comment.created", before, issueComment, asker),
  ];
  expect(await fixture({ events }).inspect(question, mark, config, true)).toEqual({});
  const withProgress = [
    ...events.slice(0, 1),
    issueEvent(12, 12, "comment.created", after, issueComment, asker),
    ...events.slice(1),
  ];
  expect(await fixture({ events: withProgress }).inspect(question, mark, config, true)).toEqual({
    progress: { at: after, ref: `${issueRef}/comment/${commentId}` },
  });
});

test.each([
  ["An update about unrelated work.", {}],
  [
    `I filed the work for ${askRef}.`,
    { progress: { at: after, ref: `${issueRef}/comment/${commentId}` } },
  ],
] as const)(
  "a top-level asker comment advances only its linked question (%s)",
  async (body, want) => {
    const event = issueEvent(
      12,
      12,
      "comment.created",
      after,
      { ...comment, ask_id: null, body },
      asker
    );
    expect(await fixture({ events: [event] }).inspect(question, mark, config, true)).toEqual(want);
  }
);

test.each([
  ["same asker and exact link", asker, askRef, true],
  ["same asker and another link", asker, `${askRef}/unrelated`, false],
  ["different writer and exact link", cover, askRef, false],
] as const)(
  "a truncated comment uses its exact Dispatch detail to confirm progress (%s)",
  async (_case, author, link, advances) => {
    const prefix = "I filed the change. ".repeat(300);
    const event = issueEvent(
      12,
      12,
      "comment.created",
      after,
      { ...comment, ask_id: null, body: prefix, body_truncated: true },
      asker
    );
    const source = fixture({
      events: [event],
      issueComment: { ...comment, ask_id: null, author, body: `${prefix}\n${link}.` },
    });
    expect(await source.inspect(question, mark, config, true)).toEqual(
      advances ? { progress: { at: after, ref: `${issueRef}/comment/${commentId}` } } : {}
    );
    expect(source.reads.filter((path) => path === `/api/v1/comments/${commentId}`)).toHaveLength(1);
  }
);

test("an accepted linked issue comment prevents a second copy outside the ask thread", async () => {
  const issueComment = {
    ...comment,
    ask_id: null,
    body: `Could you share your next step for ${askRef}?`,
  };
  const event = issueEvent(20, 20, "comment.created", after, {
    id: issueComment.id,
    body: issueComment.body,
    ask_id: null,
  });
  const { inspect, operations } = fixture({ issueComment, events: [event] });
  expect(await inspect(question, mark, config)).toEqual({
    delivered: `${issueRef}/comment/${commentId}`,
  });
  expect(operations).toEqual([]);
});

test("an approval follows the first forward issue status change after the decision", async () => {
  const { inspect } = fixture({
    kind: "approval",
    events: [
      issueEvent(72, 4, "issue.updated", after, {
        key: "OPS-17",
        status: "in_progress",
        changed: ["status"],
      }),
      issueEvent(68, 2, "issue.created", before, { key: "OPS-17", status: "todo" }),
    ],
  });
  expect(await inspect(approval, mark, config)).toEqual({
    progress: { at: after, ref: "/api/v2/events/72" },
  });
});

test("a project-document version after a changes request advances the original document", async () => {
  const { inspect } = fixture({
    kind: "approval",
    projectDocument: true,
    events: [
      {
        ...issueEvent(76, 7, "artifact.version", after, {
          artifact_id: artifact,
          name: "proposal.md",
          version: { number: 6, named: true, summary: null, authors: [asker], created_at: after },
        }),
        issue_key: null,
        artifact_id: artifact,
      },
    ],
  });
  const item =
    "dispatch://OPS/artifact/672a6884-ab89-4c56-8b92-190040000002/ask/672a6884-ab89-4c56-8b92-190040000001";
  const due: FollowDue = {
    ...approval,
    step: "document_revision",
    decision: { ...approval.decision, item, outcome: "changes_requested" },
  };
  expect(await inspect(due, mark, config)).toEqual({
    progress: { at: after, ref: "/api/v2/events/76" },
  });
});

test("an attributed asker reply takes precedence over a reminder", async () => {
  const { inspect } = fixture({
    replies: [{ ...comment, author: asker, body: "I filed the change." }],
  });
  expect(await inspect(question, mark, config)).toEqual({
    progress: { at: after, ref: "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003" },
  });
});

test("the cover's delivered request for the next action prevents another notification", async () => {
  const { inspect, operations } = fixture({ replies: [comment] });
  expect(await inspect(question, mark, config)).toEqual({
    delivered: "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003",
  });
  expect(operations).toEqual([]);
});

test.each([
  { threadLogins: ["requester@example.org"], delivered: true, hold: false },
  { threadLogins: undefined, delivered: false, hold: true },
  { threadLogins: ["someone-else@example.org"], delivered: false, hold: false },
] as const)(
  "a Dispatch Inbox reminder uses the comment event's recipient evidence ($threadLogins)",
  async ({ threadLogins, delivered, hold }) => {
    const reply = { ...comment, mentions: [], deliveries: [] };
    const ref = "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003";
    const { inspect, operations } = fixture({
      asker: { kind: "user", id: "requester@example.org" },
      replies: [reply],
      events: [
        issueEvent(72, 12, "comment.created", after, { ...reply, thread_logins: threadLogins }),
      ],
    });
    const result = await inspect(question, mark, config);
    if (delivered) {
      expect(result).toEqual({ delivered: ref });
    } else if (hold) {
      expect(result).toEqual({ cause: { reason: "message_not_delivered", evidence: ref } });
    } else {
      expect(result.action?.target).toBe("person:requester@example.org");
    }
    expect(operations).toEqual([]);
  }
);

test.each([true, false])(
  "a failed truncated-comment read preserves confirmed Inbox delivery, if present (%s)",
  async (delivered) => {
    const reply = { ...comment, mentions: [], deliveries: [] };
    const otherId = "672a6884-ab89-4c56-8b92-190040000010";
    const { inspect, operations } = fixture({
      asker: { kind: "user", id: "requester@example.org" },
      replies: [reply],
      events: [
        issueEvent(73, 13, "comment.created", after, {
          ...reply,
          id: otherId,
          ask_id: null,
          body: "Truncated preview",
          body_truncated: true,
        }),
        issueEvent(72, 12, "comment.created", after, {
          ...reply,
          thread_logins: delivered ? ["requester@example.org"] : undefined,
        }),
      ],
    });
    if (delivered) {
      expect(await inspect(question, mark, config)).toEqual({
        delivered: "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003",
        readFailure: {
          error: expect.objectContaining({
            message: expect.stringContaining(`/api/v1/comments/${otherId}`),
          }),
        },
      });
    } else {
      await expect(inspect(question, mark, config)).rejects.toThrow(`/api/v1/comments/${otherId}`);
    }
    expect(operations).toEqual([]);
  }
);

test.each([true, false])(
  "an approval keeps confirmed Inbox delivery when the workflow steps read fails (%s)",
  async (delivered) => {
    const reply = {
      ...comment,
      body: "Please start the next phase or update the approved document.",
      mentions: [],
      deliveries: [],
    };
    const { inspect, operations } = fixture({
      kind: "approval",
      stepsUnreadable: true,
      replies: [reply],
      events: [
        issueEvent(72, 12, "comment.created", after, {
          ...reply,
          thread_logins: delivered ? ["maintainer@example.org"] : undefined,
        }),
      ],
    });
    if (delivered) {
      expect(await inspect(approval, mark, config)).toEqual({
        delivered: "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003",
        readFailure: { error: new Error("Dispatch steps read failed") },
      });
      expect(await inspect(approval, mark, config, true)).toEqual({
        delivered: "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003",
        readFailure: { error: new Error("Dispatch steps read failed") },
      });
    } else {
      await expect(inspect(approval, mark, config)).rejects.toThrow("Dispatch steps read failed");
    }
    expect(operations).toEqual([]);
  }
);

test("round four B6 a wake reports unreadable approval steps even with a confirmed Inbox receipt", async () => {
  const reply = {
    ...comment,
    body: "Please start the next phase or update the approved document.",
    mentions: [],
    deliveries: [],
  };
  const source = fixture({
    kind: "approval",
    stepsUnreadable: true,
    replies: [reply],
    events: [
      issueEvent(72, 12, "comment.created", after, {
        ...reply,
        thread_logins: ["maintainer@example.org"],
      }),
    ],
  });
  const at = "2026-12-20T16:00:00.000Z";
  const record = { ...approval.decision, at, id: "approval" };
  let sequence = 0;
  const state = new WakeState({
    now: new Date(at),
    records: [
      { ...record, type: "decision_observed", decision: approval.decision },
      { ...record, id: "pending", type: "next_due", follow: approval },
    ],
    sources: [
      {
        kind: "approvals",
        mode: () => "shadow",
        waiting: async () => ({ ok: true, count: 0, items: [] }),
        full: async () => ({ ok: true, count: 0, items: [] }),
      },
    ],
    append: async (fields) => ({ ...fields, at, id: `wake-${++sequence}` }),
    report: async () => ({ ownerDelivered: false, locallyRecorded: true, pending: [], errors: [] }),
    alwaysAsk: [],
  });
  await prepareFollowWork(
    state,
    { ...config, due: { ...config.due, approval: 14_400_000 } },
    {
      inspect: source.inspect,
      async discoverGitHub() {
        throw new Error("Unexpected GitHub read");
      },
      async probeDeployment() {
        throw new Error("Unexpected deployment read");
      },
    }
  );
  expect(await source.inspect(approval, mark, config, true)).toMatchObject({
    delivered: `${issueRef}/comment/${commentId}`,
  });
  expect(state.reports).toEqual([
    expect.objectContaining({
      type: "source_unreadable",
      item: askRef,
      message: expect.stringContaining("Dispatch steps read failed"),
    }),
  ]);
  expect(state.records.find((entry) => entry.type === "followed")).toMatchObject({
    state: "delivery_found",
    delivery: `${issueRef}/comment/${commentId}`,
  });
  expect(source.posted).toEqual([]);
});

function workerFixture(stalls = 0) {
  const decision = question.decision;
  const at = "2026-12-20T16:00:00.000Z";
  const records: FollowRecord[] = [
    { ...decision, at, type: "decision_observed", id: "decision", decision },
    { ...decision, at, type: "next_due", id: "pending", follow: { ...question, stalls } },
  ];
  const reports: unknown[] = [];
  const make = (
    source: {
      inspect(due: FollowDue, mark: string, config: ProxyConfig): Promise<FollowInspection>;
    },
    now = at
  ) => {
    const runtime: FollowRuntime & {
      reportCommitted(fields: Record<string, unknown>): Promise<void>;
    } = {
      read: async () => ({
        records: [...records],
        mode: () => "shadow",
        now: new Date(now),
        due: { approval: 14_400_000, answer: 14_400_000, code_owner_review: 1, deployment: 1 },
      }),
      inspect: (pending, operationMark) => source.inspect(pending, operationMark, config),
      append: async (fields, ifLatest) => {
        if (
          ifLatest &&
          records.findLast((row) => row.kind === fields.kind && row.item === fields.item)?.id !==
            ifLatest
        )
          return;
        const entry = { ...fields, at: now, id: `worker-${records.length}` };
        records.push(entry);
        return entry;
      },
      async reportCommitted(fields) {
        reports.push(fields);
      },
    };
    return runtime;
  };
  return { records, reports, make };
}

test("round four B4 exhausted KEY_IN_FLIGHT keeps the exact operation across sessions", async () => {
  const { make, records } = workerFixture();
  const first = fixture({ onPost: () => ({ status: "in_flight" }) });
  await expect(followWorker(make(first), "pending")).resolves.toMatchObject({ state: "pending" });
  const checkpoint = records.at(-1);
  expect(checkpoint).toMatchObject({
    type: "follow_claim",
    state: "sending",
    action_key: first.posted[0]?.key,
  });
  expect(records.some((entry) => entry.type === "followed")).toBe(false);
  expect(first.posted).toHaveLength(1);
  const second = fixture({ session: "agent-restarted", onPost: () => ({ status: "in_flight" }) });
  if (!checkpoint) throw new Error("No pending checkpoint");
  const afterEdit = (at: string) => {
    const runtime = make(second, at);
    return {
      ...runtime,
      readDispatch: (path: string) => second.read(config, path),
      async read() {
        const snapshot = await runtime.read();
        return { ...snapshot, due: { ...snapshot.due, answer: 28_800_000 } };
      },
    };
  };
  await expect(
    followWorker(afterEdit("2026-12-20T17:00:00.000Z"), checkpoint.id)
  ).resolves.toMatchObject({ state: "pending", entry: checkpoint.id });
  expect(second.posted).toHaveLength(0);
  expect(records.at(-1)).toEqual(checkpoint);
  await expect(
    followWorker(afterEdit("2026-12-20T19:01:00.000Z"), checkpoint.id)
  ).resolves.toMatchObject({ state: "pending" });
  expect(second.posted).toEqual(first.posted);
  expect(records.at(-1)?.action_key).toBe(checkpoint.action_key);
});

test.each([
  ["changed target", false, false, proxyAuthor, "stalled"],
  ["changed target with a different writer", false, false, cover, "unknown"],
  ["stopped", true, false, proxyAuthor, "stalled"],
  ["off", false, true, proxyAuthor, "unknown"],
] as const)(
  "keyed recovery settles a sending claim from its original binding after %s",
  async (_scenario, stopped, off, author, state) => {
    const { make, records } = workerFixture(stopped || off ? 1 : 0);
    const first = fixture({ onPost: () => ({ status: "in_flight" }) });
    await followWorker(make(first), "pending");
    const checkpoint = records.at(-1);
    const original = first.posted[0];
    if (!checkpoint || !original) throw new Error("No original keyed send");
    if (stopped) {
      records.push({ kind: "proxy", type: "stop", id: "stop", at: checkpoint.at });
    }
    const source = fixture({
      ...(stopped ? {} : { asker: { kind: "user", id: "new-asker@example.org" } }),
      replies: [{ ...comment, ...original.body, author, deliveries: [] }],
    });
    const reported: FollowWrite[] = [];
    const runtime = {
      ...make(source, "2026-12-20T17:00:00.000Z"),
      readDispatch: (path: string) => source.read(config, path),
      async reportUnknown(write: FollowWrite) {
        reported.push(write);
      },
    };
    const resumed = off
      ? {
          ...runtime,
          read: async () => ({ ...(await runtime.read()), mode: () => "off" as const }),
        }
      : runtime;
    await expect(followWorker(resumed, checkpoint.id)).resolves.toMatchObject({ state });
    await expect(followWorker(resumed, checkpoint.id)).resolves.toMatchObject({
      state: "inactive",
    });
    const settled = records.find((entry) => entry.claim_id === checkpoint.id);
    if (!settled) throw new Error("The recovery did not settle the claim");
    if (stopped || off) {
      expect(settled.stalls).toBe(2);
      const report = followReport(
        records.map((entry) => ({ ...entry, session: "agent-proxy", actor: "agent:agent-proxy" })),
        "2026-12-20T00:00:00Z",
        "2026-12-21T00:00:00Z"
      );
      expect(report.stalled).toEqual([
        {
          item: askRef,
          kind: "questions",
          step: "asker_action",
          stalls: 2,
          cause: { reason: "unresolved", evidence: askRef },
        },
      ]);
    }
    expect(settled.action_receipt).toEqual(
      state === "stalled"
        ? { ref: `${issueRef}/comment/${commentId}`, ...proxyAttribution }
        : undefined
    );
    expect(reported).toEqual(
      state === "unknown" ? [{ key: original.key, item: askRef, operation: "follow_comment" }] : []
    );
    if (off) expect(source.reads).toEqual([]);
    else if (stopped) expect(source.reads).toEqual([`/api/v1/asks/${askId}`]);
    else expect(source.reads.at(-1)).toBe(`/api/v1/asks/${askId}`);
    expect(source.operations).toEqual([]);
    if (state === "unknown" && !off) {
      await runtime.append({ ...settled, type: "next_due", follow: settled.next });
      const next = records.at(-1);
      if (!next) throw new Error("No follow-up due entry");
      await followWorker(make(source, "2026-12-20T22:00:00.000Z"), next.id);
      expect(source.operations).toEqual([]);
    }
  }
);

test.each(["off", "shadow"] as const)(
  "keyed recovery in wake respects %s source scope",
  async (mode) => {
    const { make, records } = workerFixture();
    const first = fixture({ onPost: () => ({ status: "in_flight" }) });
    await followWorker(make(first), "pending");
    const claim = records.at(-1);
    const original = first.posted[0];
    if (!claim || !original) throw new Error("No original keyed send");
    const source = fixture();
    const now = new Date("2026-12-20T17:00:00.000Z");
    let sequence = 0;
    const state = new WakeState({
      now,
      records,
      sources: [
        {
          kind: mode === "off" ? "approvals" : "questions",
          mode: () => "shadow",
          waiting: async () => ({ ok: true, count: 0, items: [] }),
          full: async () => ({ ok: true, count: 0, items: [] }),
        },
      ],
      append: async (fields) => ({ ...fields, id: `wake-${++sequence}`, at: now.toISOString() }),
      report: async () => ({ ownerDelivered: true, pending: [], errors: [] }),
      alwaysAsk: [],
    });
    const { due } = await make(source).read();
    const eligible = await prepareFollowWork(
      state,
      { ...config, due },
      {
        inspect: source.inspect,
        async discoverGitHub() {
          throw new Error("Unexpected GitHub read");
        },
        async probeDeployment() {
          throw new Error("Unexpected deployment read");
        },
      }
    );
    const { work } = await listWork(state, eligible);
    if (mode === "off") {
      expect(eligible).toEqual(new Set());
      expect(work).toEqual([]);
      expect(state.records.find((entry) => entry.claim_id === claim.id)).toMatchObject({
        state: "unknown",
      });
      expect(state.reports).toEqual([
        expect.objectContaining({
          type: "unknown_write",
          key: `unknown_write:follow-through:${original.key}`,
        }),
      ]);
    } else {
      expect(work).toMatchObject([{ entry_id: claim.id, reason: "overdue" }]);
      expect(state.records.find((entry) => entry.claim_id === claim.id)).toBeUndefined();
      expect(state.reports).toEqual([]);
    }
    expect(source.reads).toEqual([]);
    expect(source.operations).toEqual([]);
  }
);

test.each([
  [2, false],
  [2, true],
  [3, false],
] as const)(
  "keyed recovery of a moved delivery reads the exact next attempt (%s, legacy body %s)",
  async (attempt, legacy) => {
    const { make, records } = workerFixture();
    const first = fixture();
    await followWorker(make(first), "pending");
    const due = records.at(-1);
    const original = first.posted[0];
    if (!due || !original) throw new Error("The initial comment was not written");
    const stopped = {
      ...comment.deliveries[0],
      delivery: "btw",
      state: "failed",
      stopped_at: after,
    };
    const reply = { ...comment, ...original.body, author: proxyAuthor, deliveries: [stopped] };
    const retry = fixture({ replies: [reply], onPost: () => ({ status: "in_flight" }) });
    await expect(
      followWorker(make(retry, "2026-12-20T21:00:00.000Z"), due.id)
    ).resolves.toMatchObject({ state: "pending" });
    expect(retry.posted).toMatchObject([
      {
        path: `/api/v1/comments/${commentId}/deliveries`,
        body: { target: "session:agent-asker", delivery: "btw" },
      },
    ]);
    const claim = records.at(-1);
    if (!claim) throw new Error("The retry did not leave a claim");
    if (legacy) delete claim.action_body;
    const moved = {
      ...reply,
      deliveries: [stopped, { ...stopped, attempt, state: "pending", requested_by: proxyAuthor }],
    };
    const source = fixture({ replies: [moved], issueComment: moved, session: "agent-restarted" });
    await expect(
      followWorker(
        {
          ...make(source, "2026-12-20T22:00:00.000Z"),
          readDispatch: (path) => source.read(config, path),
        },
        claim.id
      )
    ).resolves.toMatchObject({ state: attempt === 2 ? "stalled" : "unknown" });
    expect(source.reads.at(-1)).toBe(`/api/v1/comments/${commentId}`);
    expect(source.operations).toEqual([]);
    expect(records.find((entry) => entry.claim_id === claim.id)?.action_receipt).toEqual(
      attempt === 2
        ? { ref: `${issueRef}/comment/${commentId}#delivery-attempt-2`, ...proxyAttribution }
        : undefined
    );
  }
);

test("keyed recovery never replays a legacy claim with a matching key but no saved body", async () => {
  const { make, records } = workerFixture();
  const first = fixture({ onPost: () => ({ status: "in_flight" }) });
  await followWorker(make(first), "pending");
  const claim = records.at(-1);
  if (!claim || typeof claim.action_key !== "string" || typeof claim.mark !== "string")
    throw new Error("No original keyed send");
  delete claim.action_body;
  const source = fixture();
  const runtime = {
    ...make(source, "2026-12-20T17:00:00.000Z"),
    readDispatch: (path: string) => source.read(config, path),
  };
  expect((await runtime.inspect(question, claim.mark)).action?.write?.key).toBe(claim.action_key);
  await expect(followWorker(runtime, claim.id)).resolves.toMatchObject({ state: "unknown" });
  expect(source.reads.at(-1)).toBe(`/api/v1/asks/${askId}`);
  expect(source.operations).toEqual([]);
});

test("keyed recovery settles a definite refusal without an unknown notice", async () => {
  const { make, records } = workerFixture();
  const first = fixture({ onPost: () => ({ status: "in_flight" }) });
  await followWorker(make(first), "pending");
  const claim = records.at(-1);
  if (!claim) throw new Error("No original keyed send");
  const source = fixture({ onPost: () => ({ status: "refused", code: "INVALID_TARGET" }) });
  const reported: FollowWrite[] = [];
  const runtime = {
    ...make(source, "2026-12-20T17:00:00.000Z"),
    async reportUnknown(write: FollowWrite) {
      reported.push(write);
    },
  };
  await expect(followWorker(runtime, claim.id)).rejects.toThrow("Dispatch refused");
  expect(source.posted).toEqual(first.posted);
  expect(records.findLast((row) => row.type === "followed")).toMatchObject({
    state: "stalled",
    action_error: expect.stringContaining("INVALID_TARGET"),
  });
  expect(reported).toEqual([]);
});

test.each([
  ["missing response", undefined, true],
  ["unrecognized response", { status: "unexpected" }, true],
  ["explicit in-flight", { status: "in_flight" }, false],
] as const)(
  "a keyed Dispatch %s keeps its checkpoint and reports only an unknown write",
  async (_case, outcome, unknown) => {
    const { make, records } = workerFixture();
    const reports: FollowWrite[] = [];
    const reportUnknown = async (write: FollowWrite) => {
      reports.push(write);
    };
    const first = fixture({ onPost: () => outcome });
    await expect(followWorker({ ...make(first), reportUnknown }, "pending")).resolves.toMatchObject(
      { state: "pending" }
    );
    const claim = records.at(-1);
    expect(claim).toMatchObject({
      type: "follow_claim",
      state: "sending",
      action_key: first.posted[0]?.key,
    });
    if (!claim) throw new Error("No keyed checkpoint to retry");
    const second = fixture({ session: "agent-restarted", onPost: () => ({ status: "in_flight" }) });
    await expect(
      followWorker({ ...make(second, "2026-12-20T17:00:00.000Z"), reportUnknown }, claim.id)
    ).resolves.toMatchObject({ state: "pending" });
    expect(second.posted).toEqual(first.posted);
    expect(records.some((row) => row.type === "followed")).toBe(false);
    expect(reports).toEqual(
      unknown
        ? [
            {
              key: first.posted[0]?.key,
              item: askRef,
              operation: "follow_comment",
            },
          ]
        : []
    );
  }
);

test.each(["replayed", "created"] as const)(
  "a restarted Dispatch worker attributes a %s receipt under the original key",
  async (status) => {
    const { make, records } = workerFixture();
    const first = fixture({ onPost: () => ({ status: "in_flight" }) });
    await expect(followWorker(make(first), "pending")).resolves.toMatchObject({ state: "pending" });
    const checkpoint = records.at(-1);
    if (!checkpoint) throw new Error("No pending checkpoint");
    const session = "agent-restarted";
    const author =
      status === "replayed"
        ? proxyAuthor
        : {
            ...proxyAuthor,
            id: session,
            act: { ...proxyAuthor.act, session },
          };
    const second = fixture({
      session,
      onPost(_path, body) {
        return { status, receipt: { ...comment, ...body, author } };
      },
    });
    await followWorker(make(second, "2026-12-20T17:00:00.000Z"), checkpoint.id);
    expect(second.posted).toEqual(first.posted);
    expect(records.findLast((entry) => entry.type === "followed")?.action_receipt).toEqual({
      ref: `${issueRef}/comment/${commentId}`,
      judge_session: author.act.session,
      token_id: "",
    });
  }
);

test.each([
  ["owned broker session", proxyAuthor, askId, true],
  ["ownerless broker session", { kind: "session", id: "agent-proxy", proven: true }, askId, true],
  ["another session", cover, askId, false],
  ["detached session assertion", { ...proxyAuthor, proven: false }, askId, false],
  [
    "conflicting session proof",
    { ...proxyAuthor, act: { ...proxyAuthor.act, session: "agent-cover" } },
    askId,
    false,
  ],
  [
    "personal token",
    { ...proxyAuthor, act: { ...proxyAuthor.act, token_id: "personal-token" } },
    askId,
    false,
  ],
  ["another ask", proxyAuthor, artifact, false],
  ["different marker", proxyAuthor, askId, false],
  ["two matching comments", proxyAuthor, askId, false],
  ["no read-back", undefined, askId, false],
] as const)(
  "B3 own-name KEY_COMMITTED joins the exact source and proved broker session (%s)",
  async (scenario, author, sourceAsk, joined) => {
    const { make, records, reports } = workerFixture();
    const replies: unknown[] = [];
    let readsAtPost = 0;
    const source = fixture({
      replies,
      onPost(_path, body) {
        const { body: text, mentions } = body;
        if (author) {
          const recorded = {
            ...comment,
            ask_id: sourceAsk,
            author,
            body: scenario === "different marker" ? `${text}-different` : text,
            mentions,
            deliveries: [],
          };
          replies.push(recorded);
          if (scenario === "two matching comments") replies.push({ ...recorded, id: artifact });
        }
        readsAtPost = source.reads.length;
        return { status: "committed_no_receipt" };
      },
    });
    const runtime = make(source);
    await expect(followWorker(runtime, "pending")).resolves.toBeDefined();
    expect(readsAtPost).toBeGreaterThan(0);
    expect(source.reads.slice(readsAtPost)).toContain(`/api/v1/asks/${askId}`);
    const claim = records.findLast((entry) => entry.state === "sending");
    const settled = records.findLast((entry) => entry.type === "followed");
    if (joined) {
      expect(settled?.action_receipt).toEqual({
        ref: `${issueRef}/comment/${commentId}`,
        judge_session: "agent-proxy",
        token_id: "",
      });
      expect(reports).toEqual([]);
    } else {
      expect(settled?.state).toBe("committed_unattributed");
      expect(settled?.action_receipt).toBeUndefined();
      expect(settled?.delivery).toBeUndefined();
      expect(settled).toMatchObject({ stalls: 1, next: { due: "2026-12-20T15:00:00.000Z" } });
      const next = records.at(-1);
      expect(next).toMatchObject({ type: "next_due", due: "2026-12-20T15:00:00.000Z" });
      if (scenario === "no read-back" && next) {
        await expect(
          followWorker(make(source, "2026-12-20T19:59:00.000Z"), next.id)
        ).resolves.toEqual({ state: "inactive" });
        const resumed = await followWorker(make(source, "2026-12-20T21:00:00.000Z"), next.id);
        expect(resumed).toMatchObject({ state: "stalled" });
        expect(records.at(-1)).toMatchObject({ follow: { stalls: 2 } });
      }
      expect(reports).toEqual([
        expect.objectContaining({
          key: expect.stringMatching(/^follow-through:/),
          item: askRef,
          operation: "follow_comment",
        }),
      ]);
    }
    if (!claim) throw new Error("No sending claim");
    await followWorker(runtime, claim.id);
    expect(source.posted).toHaveLength(1);
    expect(reports).toHaveLength(joined ? 0 : 1);
  }
);

test("a delivered handoff preserves the supported cause without sending a second copy", async () => {
  const { inspect, operations } = fixture({
    replies: [comment],
    issue: { reach: { route_status: "no_holder", holder_state: "gone" } },
  });
  expect(await inspect({ ...question, stalls: 1 }, mark, config)).toEqual({
    delivered: "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003",
    cause: { reason: "no_running_owner", evidence: issueRef },
  });
  expect(operations).toEqual([]);
});

test("an unrelated comment and a delivery to somebody else leave the action due", async () => {
  const { inspect, operations } = fixture({
    replies: [
      { ...comment, id: "672a6884-ab89-4c56-8b92-190040000004", body: "The lunch room has moved." },
      {
        ...comment,
        deliveries: [
          {
            ...comment.deliveries[0],
            session_id: "another-session",
            target: "session:another-session",
          },
        ],
      },
    ],
  });
  const result = await inspect(question, mark, config);
  expect(result).toMatchObject({
    cause: { reason: "unresolved", evidence: askRef },
    action: { type: "notify", target: "session:agent-asker" },
  });
  expect(operations).toEqual([]);
  expect(await result.action?.send(mark)).toEqual({
    state: "confirmed",
    receipt: { ref: `${issueRef}/comment/${commentId}`, ...proxyAttribution },
  });
  expect(operations).toEqual([
    ["identity", "agent-proxy"],
    [
      "post",
      "/api/v1/issues/OPS-17/comments",
      expect.objectContaining({
        ask_id: askId,
        mentions: [{ target: "session:agent-asker" }],
        body: expect.stringContaining("follow-ops-17-001"),
      }),
    ],
  ]);
});

test("an unreadable timeline is surfaced before a notification can be offered", async () => {
  const { inspect, operations } = fixture({ unreadable: true });
  await expect(inspect(question, mark, config)).rejects.toThrow("Dispatch");
  expect(operations).toEqual([]);
});

test("a queued handoff does not count as received or permit a second send while in flight", async () => {
  const { inspect } = fixture({
    replies: [{ ...comment, deliveries: [{ ...comment.deliveries[0], state: "queued" }] }],
  });
  expect(await inspect(question, mark, config)).toEqual({
    cause: {
      reason: "message_not_delivered",
      evidence: "dispatch://OPS-17/comment/672a6884-ab89-4c56-8b92-190040000003",
    },
  });
});

test("an approval with no running issue owner addresses its assignee", async () => {
  const { inspect } = fixture({
    kind: "approval",
    issue: { claim: { actor: asker, at: before }, reach: { holder_state: "gone" } },
  });
  expect(await inspect(approval, mark, config)).toMatchObject({
    cause: { reason: "no_running_owner", evidence: issueRef },
    action: { type: "notify", target: "person:maintainer@example.org" },
  });
});

test("a workflow failure without a replacement is recorded as the cause", async () => {
  const { inspect } = fixture({
    steps: [
      {
        id: "672a6884-ab89-4c56-8b92-190040000005",
        issue: "OPS-17",
        generation: 1,
        task: "release",
        step: 2,
        kind: "step",
        role: "tester",
        started_at: before,
        ended_at: after,
        result: "failed",
        plan_document: null,
      },
    ],
  });
  expect(await inspect(question, mark, config)).toMatchObject({
    cause: {
      reason: "failed_job",
      evidence: "/api/v2/issues/OPS-17/steps?limit=200&offset=0#/items/0",
    },
    action: { type: "notify" },
  });
});

test("an asker status change in the same millisecond as the decision still counts", async () => {
  const statusAt = "2026-12-20T11:00:00.000782Z";
  const { inspect } = fixture({
    events: [
      issueEvent(
        73,
        5,
        "issue.updated",
        statusAt,
        { key: "OPS-17", status: "testing", changed: ["status"] },
        asker
      ),
    ],
  });
  const pending = { ...question, since: "2026-12-20T11:00:00.000781Z" };
  expect(await inspect(pending, mark, config)).toEqual({
    progress: { at: statusAt, ref: "/api/v2/events/73" },
  });
});

test("the exact changes request has a withdrawal after the decision", async () => {
  const { inspect } = fixture({
    kind: "approval",
    resolution: { kind: "withdrawn", actor: asker, at: after, reason: "Superseded." },
  });
  const due: FollowDue = {
    ...approval,
    step: "document_revision",
    decision: { ...approval.decision, outcome: "changes_requested" },
  };
  expect(await inspect(due, mark, config)).toEqual({ progress: { at: after, ref: askRef } });
});

test("an identity refusal stops a follow-through comment before any write", async () => {
  const { inspect, operations } = fixture({ identityFailure: true });
  const result = await inspect(question, mark, config);
  if (!result.action) throw new Error("Expected an action");
  await expect(result.action.send(mark)).rejects.toThrow("belongs to the owner");
  expect(operations).toEqual([["identity", "agent-proxy"]]);
});

test("a proven unsent proxy comment offers redelivery of the same mention", async () => {
  const failed = {
    ...comment.deliveries[0],
    delivery: "btw",
    state: "failed",
    stopped_at: after,
  };
  const reply = {
    ...comment,
    author: proxyAuthor,
    body: `Please post your next action on this answer.\n\n${askRef}\n\n[owner-proxy follow ${mark} for session:agent-asker]`,
    deliveries: [failed],
  };
  const { inspect, operations } = fixture({ replies: [reply] });
  const result = await inspect(question, mark, config);
  const receipt = `${issueRef}/comment/${commentId}`;
  expect(result.retries).toHaveLength(1);
  expect(result.retries?.[0]).toMatchObject({
    type: "notify",
    target: "session:agent-asker",
    retryOf: receipt,
    retrySource: { comment: receipt, attribution: proxyAttribution },
  });
  expect(await result.retries?.[0]?.send(mark)).toEqual({
    state: "confirmed",
    receipt: { ref: `${receipt}#delivery-attempt-2`, ...proxyAttribution },
  });
  expect(operations).toEqual([
    ["identity", "agent-proxy"],
    [
      "post",
      `/api/v1/comments/${commentId}/deliveries`,
      {
        target: "session:agent-asker",
        delivery: "btw",
      },
    ],
  ]);
  const ambiguous = fixture({
    replies: [{ ...reply, deliveries: [{ ...failed, first_tried_at: after }] }],
  });
  expect(await ambiguous.inspect(question, mark, config)).toEqual({
    cause: { reason: "message_not_delivered", evidence: receipt },
  });
  expect(ambiguous.operations).toEqual([]);
});

test.each([
  ["exact pending reply", "created", 2, proxyAuthor, undefined, true],
  ["committed read-back", "committed_no_receipt", 2, undefined, proxyAuthor, true],
  ["pending reply without requester", "created", 2, undefined, undefined, false],
  ["same actor on a sweep of another request", "committed_no_receipt", 2, undefined, cover, false],
  ["direct reply skips the next attempt", "created", 3, proxyAuthor, undefined, false],
  [
    "committed read-back skips the next attempt",
    "committed_no_receipt",
    3,
    undefined,
    proxyAuthor,
    false,
  ],
] as const)(
  "B3 own-name redelivery requires the stored requester on the exact attempt (%s)",
  async (scenario, status, attempt, replyRequester, readRequester, joined) => {
    const target = "session:agent-asker";
    const events: unknown[] = [];
    const stopped = {
      ...comment.deliveries[0],
      delivery: "btw",
      state: "failed",
      stopped_at: after,
    };
    const sourceComment = {
      ...comment,
      author: proxyAuthor,
      body: `Please post your next action on this answer.\n\n${askRef}\n\n[owner-proxy follow ${mark} for ${target}]`,
      deliveries: [stopped as Record<string, unknown>],
    };
    const source = fixture({
      replies: [sourceComment],
      issueComment: sourceComment,
      events,
      onPost(path) {
        expect(path).toBe(`/api/v1/comments/${commentId}/deliveries`);
        const reply = {
          comment_id: commentId,
          target,
          attempt,
          delivery: "btw",
          state: "pending",
          ...(replyRequester && { requested_by: replyRequester }),
        };
        if (status === "committed_no_receipt") {
          sourceComment.deliveries.push({
            ...reply,
            requested_by: readRequester,
          });
        }
        if (scenario === "same actor on a sweep of another request") {
          events.push(
            issueEvent(
              72,
              12,
              "comment.delivery",
              after,
              {
                ...reply,
                ask_id: askId,
                state: "failed",
                error: "comment delivery expired",
              },
              proxyAuthor
            )
          );
        }
        return status === "created" ? { status, receipt: reply } : { status };
      },
    });
    const result = await source.inspect(question, mark, config);
    expect(result.retries).toHaveLength(1);
    expect(await result.retries?.[0]?.send(mark)).toEqual(
      joined
        ? {
            state: "confirmed",
            receipt: {
              ref: `${issueRef}/comment/${commentId}#delivery-attempt-2`,
              ...proxyAttribution,
            },
          }
        : { state: "committed_unattributed" }
    );
    expect(source.posted).toHaveLength(1);
    if (status === "committed_no_receipt")
      expect(source.reads).toContain(`/api/v1/comments/${commentId}`);
  }
);

test("a Dispatch follow-through create reuses its own key and separates later delivery attempts", async () => {
  async function createKey(previousAttempt?: number) {
    const { inspect, keys } = fixture(
      previousAttempt === undefined
        ? {}
        : {
            replies: [
              {
                ...comment,
                author: { kind: "session", id: "agent-proxy", proven: true },
                body: `Please post your next action on this answer.\n\n${askRef}\n\n[owner-proxy follow ${mark} for session:agent-asker]`,
                deliveries: [
                  {
                    ...comment.deliveries[0],
                    attempt: previousAttempt,
                    delivery: "btw",
                    state: "failed",
                    stopped_at: after,
                  },
                ],
              },
            ],
            nextDeliveryAttempt: previousAttempt + 1,
          }
    );
    const result = await inspect(question, mark, config);
    const action = result.action ?? result.retries?.[0];
    if (!action) throw new Error("Expected a Dispatch create");
    await action.send(mark);
    expect(keys).toEqual([expect.stringMatching(/^[A-Za-z0-9._:-]{1,128}$/)]);
    return keys[0];
  }
  const commentKey = await createKey();
  const firstRetryKey = await createKey(1);
  const nextAttemptKey = await createKey(2);
  expect(await createKey()).toBe(commentKey);
  expect(await createKey(1)).toBe(firstRetryKey);
  expect(await createKey(2)).toBe(nextAttemptKey);
  expect(new Set([commentKey, firstRetryKey, nextAttemptKey]).size).toBe(3);
});

test.each([false, true])(
  "two marked reminders remain retry candidates only when both are conclusively unsent (%s)",
  async (coverTried) => {
    const coverId = "672a6884-ab89-4c56-8b92-190040000004";
    const attempt = {
      ...comment.deliveries[0],
      state: "failed",
      delivery: "btw",
      stopped_at: after,
    };
    const proxy = {
      ...comment,
      body: `Please post your next action on this answer.\n\n${askRef}\n\n[owner-proxy follow ${mark} for session:agent-asker]`,
      author: { kind: "session", id: "agent-proxy", proven: true },
      deliveries: [attempt],
    };
    const coverCopy = {
      ...proxy,
      id: coverId,
      author: cover,
      deliveries: [
        { ...attempt, comment_id: coverId, ...(coverTried && { first_tried_at: after }) },
      ],
    };
    const { inspect, operations } = fixture({ replies: [proxy, coverCopy] });
    const result = await inspect(question, mark, config);
    expect(result.action).toBeUndefined();
    expect(result.retries?.map(({ retryOf }) => retryOf)).toEqual(
      coverTried
        ? undefined
        : [`${issueRef}/comment/${commentId}`, `${issueRef}/comment/${coverId}`]
    );
    expect(operations).toEqual([]);
  }
);

test.each([false, true])(
  "an attempted manual-cover delivery holds the notification (later stopped attempt: %s)",
  async (laterStoppedAttempt) => {
    const first = {
      ...comment.deliveries[0],
      state: "failed",
      first_tried_at: after,
      stopped_at: after,
    };
    const deliveries = laterStoppedAttempt
      ? [first, { ...first, attempt: 2, first_tried_at: null }]
      : [first];
    const { inspect, operations } = fixture({ replies: [{ ...comment, deliveries }] });
    const result = await inspect(question, mark, config);
    await result.action?.send(mark);
    expect(operations).toEqual([]);
    expect(result).toEqual({
      cause: { reason: "message_not_delivered", evidence: `${issueRef}/comment/${commentId}` },
    });
  }
);

test("a linked issue message from the cover counts when the exact asker accepted it", async () => {
  const id = "672a6884-ab89-4c56-8b92-190040000006";
  const message = {
    id,
    issue_key: "OPS-17",
    target: "role:worker",
    author: cover,
    deleted_at: null,
    edited_at: null,
    created_at: after,
    body: `Please record your next step on ${askRef}.`,
    deliveries: [
      {
        message_id: id,
        session_id: "agent-asker",
        attempt: 1,
        state: "queued",
        created_at: after,
        accepted_at: "2026-12-20T12:01:00Z",
        accepted_as: "prompt",
      },
    ],
  };
  const { inspect } = fixture({
    message,
    events: [issueEvent(74, 5, "message.created", after, message)],
  });
  expect(await inspect(question, mark, config)).toEqual({
    delivered: "dispatch://OPS-17/message/672a6884-ab89-4c56-8b92-190040000006",
  });
});

test("an asker who links a commit on the very issue has acted on the answer", async () => {
  const commit =
    "https://github.com/example/project/commit/0123456789abcdef0123456789abcdef01234567";
  const { inspect } = fixture({
    events: [
      issueEvent(
        78,
        5,
        "issue.updated",
        after,
        {
          key: "OPS-17",
          status: "in_progress",
          changed: ["external_links"],
          external_links: [{ kind: "url", url: commit }],
        },
        asker
      ),
      issueEvent(68, 2, "issue.created", before, {
        key: "OPS-17",
        status: "todo",
        external_links: [],
      }),
    ],
  });
  expect(await inspect(question, mark, config)).toEqual({
    progress: {
      at: after,
      ref: "https://github.com/example/project/commit/0123456789abcdef0123456789abcdef01234567",
    },
  });
});
