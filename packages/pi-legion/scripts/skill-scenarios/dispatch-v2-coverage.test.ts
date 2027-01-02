import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { answerErrors, routeOf } from "@legion/envoy-client/test/route-answers";
import { bet992Refusal, withheldRead } from "./bet-992";
import { v1Routes } from "./captured-v2";
import { capturedAnswer } from "./dispatch-fixtures";
import { declaredAt } from "./dispatch-v2";
import {
  alice,
  ask,
  askV2,
  at,
  blocks,
  comment,
  commentV2,
  event,
  handoff,
  issue,
  issueRoute,
  message,
  owner,
  page,
  plan,
  priorities,
  recording,
  spec,
  standIn,
  token,
} from "./dispatch-v2-fixtures";
import { includedAt } from "./dispatch-v2-reads";
import type { CapturedRead } from "./owner-cases-contracts";
import { RebuildCase, StagedCase } from "./rebuild-case";
import { isJson, type Json } from "./replay-values";
import { splitWorld } from "./split-world";

const replaced = (route: string, body?: unknown): CapturedRead[] => [
  ...recording.filter((read) => read.path !== route),
  ...(body === undefined ? [] : [capturedAnswer(route, body)]),
];
const askThread = {
  answers: [],
  ask,
  claimant: null,
  edits: [],
  followers: [],
  replies: [],
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};
const documentAsks = "/api/v1/artifacts/art-1/asks";
const need = { issue: "DEMO-2", reference: "dispatch://DEMO-2/artifact/plan-md#b-1", task: "one" };
const counted = {
  ...issue,
  design_gates: [],
  plan_needs: [need],
  progress: { children: null, tasks: null },
  referenced_by_count: 3,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
};
const events = (count: number) => Array.from({ length: count }, (_, seq) => event(seq + 1));
const suggested = (accepted: boolean | null) => ({
  comment: { ...comment, suggestion: { accepted, replace_with: "Second." } },
  replies: [],
});
const issueRow = { ...counted, open_asks: 1 };
const laterIssueRow = { ...issueRow, key: "DEMO-2" };
const listed = { issues: [issueRow], total: 1, limit: 50, offset: 0 };
const openAsks = {
  as_of: at,
  asks: [{ ...ask, last_reply: null, ref: "/issues/DEMO-1/asks/ask-1" }],
  count: 1,
  waiting_on_agent: 0,
  waiting_on_human: 1,
};
const project = {
  created_at: at,
  gated_steps: [],
  key: "DEMO",
  name: "Demo",
  open_asks: 1,
  proven_sessions: false,
};

const refusal = (path: string, status: number, code: string, error: string): CapturedRead => ({
  ...capturedAnswer(path, { code, error }),
  status,
});
const ended = (path: string) => refusal(path, 410, "API_V1_ENDED", "it has ended");
const resolvedAsk = {
  ...ask,
  id: "ask-2",
  last_reply: null,
  resolution: { actor: owner, at, kind: "withdrawn", reason: "Decided elsewhere." },
  state: "resolved",
};
const GAPS: readonly {
  readonly read: string;
  readonly partial: readonly CapturedRead[];
  readonly whole?: readonly CapturedRead[];
  readonly answer?: Json;
}[] = [
  {
    read: "/api/v2/asks/ask-1",
    partial: replaced(issueRoute),
    whole: recording,
    answer: { issue: { key: "DEMO-1", title: "Issue DEMO-1", status: "todo", assignee: null } },
  },
  {
    read: "/api/v2/artifacts/art-1/asks",
    partial: [...replaced("/api/v1/asks/ask-1"), capturedAnswer(documentAsks, [ask])],
    whole: [
      ...replaced("/api/v1/asks/ask-1", {
        ...askThread,
        replies: [{ ...comment, ask_id: "ask-1", created_at: "2026-01-01T00:05:00Z" }],
      }),
      capturedAnswer(documentAsks, [ask]),
    ],
    answer: { items: [{ last_reply: { author: alice, created_at: "2026-01-01T00:05:00Z" } }] },
  },
  {
    read: "/api/v2/issues/DEMO-1/asks",
    partial: replaced(`${issueRoute}/asks`, [
      { ...ask, last_reply: null, opened_event_id: undefined },
    ]),
    whole: recording,
  },
  ...["design_gates", "plan_needs", "referenced_by_count"].map((include) => ({
    read: `/api/v2/issues/DEMO-1?include=${include}`,
    partial: recording,
    whole: replaced(issueRoute, counted),
    answer: { [include]: Object.entries(counted).find(([member]) => member === include)?.[1] },
  })),
  {
    read: "/api/v2/issues/DEMO-1?include=referenced_by_count",
    partial: replaced(issueRoute, { ...counted, referenced_by_count: null }),
  },
  {
    read: "/api/v2/issues/DEMO-1?include=blocks",
    partial: replaced(issueRoute, { ...issue, blocks: undefined }),
    whole: replaced(issueRoute, { ...issue, blocks: [] }),
    answer: { blocks: [] },
  },
  {
    read: "/api/v2/issues/DEMO-1",
    partial: replaced(issueRoute, { ...issue, artifacts: undefined }),
    whole: recording,
  },
  { read: "/api/v2/issues/DEMO-1?include=blocker_evidence", partial: recording },
  {
    read: "/api/v2/issues/DEMO-1",
    partial: replaced(issueRoute, { ...issue, blocked_by: ["DEMO-6", "DEMO-7"] }),
    whole: [
      ...replaced(issueRoute, { ...issue, blocked_by: ["DEMO-6", "DEMO-7"] }),
      capturedAnswer("/api/v1/issues/DEMO-6", { ...issue, key: "DEMO-6", status: "done" }),
      capturedAnswer("/api/v1/issues/DEMO-7", { ...issue, key: "DEMO-7" }),
    ],
    answer: { eligible: false, unmet_blockers: ["DEMO-7"] },
  },
  {
    read: "/api/v2/issues/DEMO-1?include=legion",
    partial: [
      ...recording,
      capturedAnswer(`${issueRoute}/legion`, { issue: "DEMO-1", configured: true, state: null }),
    ],
  },
  { read: "/api/v2/asks/ask-1?include=thread,mark", partial: recording },
  {
    read: "/api/v2/issues?include=steps",
    partial: [...recording, capturedAnswer("/api/v1/issues?limit=20&offset=0", listed)],
  },
  {
    read: "/api/v2/issues/DEMO-1/events",
    partial: replaced(`${issueRoute}/events`, events(200)),
    whole: replaced(`${issueRoute}/events`, events(199)),
    answer: { total: 199, limit: 200 },
  },
  {
    read: "/api/v2/issues/DEMO-1/events?exclude_types=issue.updated",
    partial: recording,
    whole: [...recording, capturedAnswer(`${issueRoute}/events?exclude_types=issue.updated`, [])],
    answer: { items: [], total: 0 },
  },
  {
    read: "/api/v2/issues/DEMO-1/events?exclude_types=issue.updated&exclude_types=comment.created",
    partial: [
      ...recording,
      capturedAnswer(
        `${issueRoute}/events?exclude_types=issue.updated&exclude_types=comment.created`,
        events(3)
      ),
    ],
  },
  {
    read: "/api/v2/issues?q=nothing-matches-this",
    partial: [
      ...recording,
      capturedAnswer("/api/v1/issues?q=nothing-matches-this", listed),
      capturedAnswer("/api/v1/issues?q=nothing-matches-this&limit=50", listed),
    ],
  },
  ...(
    [
      ["/api/v1/issues?limit=50", { ...listed, issues: [issueRow, laterIssueRow], total: 2 }],
      ["/api/v1/issues?limit=1", { ...listed, total: 2, limit: 1 }],
      ["/api/v1/issues?limit=1", [issueRow]],
    ] as const
  ).map(([path, more]) => ({
    read: "/api/v2/issues?limit=1",
    partial: [capturedAnswer(path, more)],
    whole: [capturedAnswer(path, listed)],
    answer: { items: [{ key: "DEMO-1" }], total: 1, limit: 1, next: null },
  })),
  {
    read: "/api/v2/issues?limit=1&offset=1",
    partial: [capturedAnswer("/api/v1/issues?limit=1", { ...listed, total: 2, limit: 1 })],
    whole: [
      capturedAnswer("/api/v1/issues?limit=50", {
        ...listed,
        issues: [issueRow, laterIssueRow],
        total: 2,
      }),
    ],
    answer: { items: [{ key: "DEMO-2" }], total: 2, offset: 1, next: null },
  },
  {
    read: "/api/v2/lens-kinds",
    partial: [ended("/api/v1/lens-kinds")],
  },
  {
    read: "/api/v2/artifacts/art-1/versions/1",
    partial: [...recording, ended("/api/v1/artifacts/art-1/versions/1")],
  },
  {
    read: "/api/v2/issues?ref=DEMO-1",
    partial: [...recording, ended("/api/v1/issues/resolve?ref=DEMO-1")],
  },
  {
    read: "/api/v2/issues/DEMO-1/messages",
    partial: [
      ...replaced(`${issueRoute}/messages`),
      refusal(`${issueRoute}/messages`, 400, "INVALID_QUERY", "a query of /api/v1"),
    ],
  },
  ...(
    [
      ["/issues/DEMO-1/asks", ask],
      ["/artifacts/art-1/asks", { ...ask, artifact_id: "art-1", issue_key: null }],
    ] as const
  ).map(([path, open]) => ({
    read: `/api/v2${path}?state=resolved`,
    partial: [
      ...replaced(`/api/v1${path}`),
      capturedAnswer(`/api/v1${path}?state=open`, [{ ...open, last_reply: null }]),
    ],
    whole: replaced(`/api/v1${path}`, [
      { ...open, last_reply: null },
      { ...open, ...resolvedAsk, artifact_id: open.artifact_id, issue_key: open.issue_key },
    ]),
    answer: { items: [{ id: "ask-2", state: "resolved" }], total: 1 },
  })),
  {
    read: "/api/v2/asks?from=2026-02-01T00:00:00Z",
    partial: [
      ...recording,
      capturedAnswer("/api/v1/asks/open", openAsks),
      capturedAnswer("/api/v1/asks/open?since=2026-02-01T00%3A00%3A00Z", openAsks),
    ],
  },
  {
    read: "/api/v2/asks",
    partial: replaced("/api/v1/asks/ask-1"),
    whole: [...recording, capturedAnswer("/api/v1/asks/open", openAsks)],
    answer: {
      count: 1,
      items: [{ id: "ask-1", ref: "dispatch://DEMO-1/ask/ask-1", scope_artifact_id: "art-1" }],
      total: 1,
    },
  },
  {
    read: "/api/v2/projects/DEMO/artifacts?slug=spec-md&issue=none&include_deleted=true",
    partial: [capturedAnswer("/api/v1/projects/DEMO/artifacts?include_deleted=true", [spec])],
    whole: [
      capturedAnswer("/api/v1/projects/DEMO/artifacts?include_deleted=true&unlinked=true", [
        { ...spec, id: "art-2", issue_key: null },
      ]),
    ],
    answer: { items: [{ id: "art-2" }], total: 1 },
  },
  {
    read: "/api/v2/comments/cmt-1/corrections",
    partial: [
      capturedAnswer("/api/v1/comments/cmt-1/history", {
        deleted_at: null,
        deleted_by: null,
        entries: [{ body: "Frist.", edited_at: at, edited_by: alice }],
      }),
    ],
    whole: [
      capturedAnswer("/api/v1/comments/cmt-1/history", {
        deleted_at: null,
        deleted_by: null,
        entries: [],
      }),
    ],
    answer: { items: [], total: 0 },
  },
  {
    read: "/api/v2/comments/cmt-1",
    partial: [capturedAnswer("/api/v1/comments/cmt-1", suggested(true))],
    whole: [capturedAnswer("/api/v1/comments/cmt-1", suggested(null))],
  },
  {
    read: "/api/v2/priorities?include=fault_issues",
    partial: [capturedAnswer("/api/v1/priorities", priorities)],
    whole: [
      capturedAnswer("/api/v1/priorities", {
        ...priorities,
        priority_work_parked: { ...priorities.priority_work_parked, issues: [] },
        work_under_no_priority: { ...priorities.work_under_no_priority, issues: [] },
      }),
    ],
    answer: { priority_work_parked: { issues: [] }, work_under_no_priority: { issues: [] } },
  },
  {
    read: "/api/v2/projects?include=default_assignee",
    partial: [
      capturedAnswer("/api/v1/projects", [project]),
      capturedAnswer("/api/v1/settings/project-default-assignees", []),
    ],
    whole: [
      capturedAnswer("/api/v1/projects", [project]),
      capturedAnswer("/api/v1/settings/project-default-assignees", [
        { project: "DEMO", assignee: "alice" },
      ]),
    ],
    answer: { items: [{ default_assignee: "alice" }] },
  },
  {
    read: "/api/v2/artifacts/art-1?include=text",
    partial: recording.filter(({ path }) => path.startsWith("/api/v1/artifacts/art-1/text")),
    whole: recording,
    answer: { name: "spec.md", markdown: "# Spec\n", unsettled: false },
  },
  { read: "/api/v2/artifacts/art-1?version=1", partial: recording },
  { read: "/api/v2/artifacts/art-1?include=text&version=1", partial: recording },
  { read: "/api/v2/artifacts/art-1?include=blocks,task_identities", partial: recording },
  {
    read: "/api/v2/artifacts/art-1/versions/1?include=blocks",
    partial: replaced("/api/v1/artifacts/art-1/versions/1?blocks=true", {
      ...spec.versions[0],
      markdown: "# Spec\n",
    }),
    whole: recording,
  },
];

test.each(GAPS.map((gap) => [gap.read, gap] as const))(
  "%s of which the capture holds a part is not captured, and the whole capture answers it",
  async (read, { partial, whole, answer }) => {
    await using lacking = await standIn(partial);
    expect((await lacking.get(read)).body).toMatchObject({
      code: "REBUILD_NOT_CAPTURED",
      status: 404,
    });
    if (whole === undefined) return;
    await using held = await standIn(whole);
    const { status, body } = await held.get(read);
    expect({ status, body }).toMatchObject({ status: 200, body: answer ?? {} });
    expect(answerErrors(routeOf("GET", read.split("?")[0] ?? "") ?? read, 200, body)).toEqual([]);
  }
);

test("each include value the document declares names a member of the route's answer", () => {
  interface Declared {
    readonly $ref?: string;
    readonly items?: Declared & { readonly enum?: readonly string[] };
    readonly properties?: Readonly<Record<string, Declared>>;
  }
  const { paths, components } = JSON.parse(
    readFileSync(
      new URL("../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url),
      "utf8"
    )
  );
  const members = (schema: Declared | undefined): Readonly<Record<string, Declared>> =>
    schema?.$ref === undefined
      ? (schema?.properties ?? {})
      : members(components.schemas[schema.$ref.split("/").at(-1) ?? ""]);
  const named: string[] = [];
  for (const [route, { get }] of Object.entries<Json>(paths)) {
    if (!isJson(get) || !Array.isArray(get.parameters)) continue;
    const includes = get.parameters.find(({ name }) => name === "include")?.schema.items.enum ?? [];
    if (includes.length === 0) continue;
    const body = members(
      Object(get.responses)["200"].content["application/json"].schema as Declared
    );
    for (const include of includes)
      for (const at of includedAt(include)) {
        const [first = "", ...rest] = at;
        const from = first in body ? body : members(body.items?.items);
        const held = rest.reduce<Declared | undefined>(
          (schema, member) => members(schema)[member],
          from[first]
        );
        named.push(`${route}?include=${include}`);
        expect({ route, include, declared: held !== undefined }).toEqual({
          route,
          include,
          declared: true,
        });
      }
  }
  expect(named).toContain("/api/v2/priorities?include=fault_issues");
});

test("an issue's decisions hold the entries and the open questions only where include asks for them", async () => {
  await using server = await standIn([
    capturedAnswer("/api/v1/issues/DEMO-1/decisions", {
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    }),
  ]);
  const page = { items: [], total: 0, limit: 50, offset: 0, document: null };
  const read = async (query: string) =>
    (await server.get(`/api/v2/issues/DEMO-1/decisions${query}`)).body;
  expect(await read("")).toEqual(page);
  expect(await read("?include=entries,open_questions")).toEqual({
    ...page,
    entries: [],
    open_questions: [],
  });
});

test("a member that no /api/v1 answer holds is derived from the capture, or stands in and keeps the answer whole", async () => {
  const who = {
    cut: null,
    kind: "agent",
    owner: "alice",
    project: null,
    scopes: ["read"],
    service: null,
    session: "ses-run",
    sign_in_required: false,
  };
  const limits = {
    approval_summary_units: 1,
    ask_options: 2,
    ask_question_units: 3,
    ask_units: 4,
    block_units: 5,
    document_bytes: 6,
    event_body_units: 7,
    handoff_bytes: 8,
    item_blocks: 9,
    request_bytes: 10,
  };
  const deleted = { ...spec, versions: [{ ...spec.versions[0], number: 4 }] };
  const ofDocument = {
    ...ask,
    artifact_id: "art-2",
    issue_key: null,
    last_reply: null,
  };
  const sent = { ...commentV2, id: "cmt-2", broadcast_id: "brd-1" };
  const { ask: _ask, ...unreplied } = askThread;
  const thread = { ...unreplied, replies: [comment, sent] };
  await using server = await standIn([
    capturedAnswer("/api/v1/issues?limit=50&offset=0", listed),
    capturedAnswer("/api/v1/issues/resolve?ref=DEMO-1", { key: "DEMO-1" }),
    capturedAnswer("/api/v1/events/log", [event(1)]),
    capturedAnswer(issueRoute, counted),
    capturedAnswer("/api/v1/whoami", who),
    capturedAnswer("/api/v1/limits", limits),
    capturedAnswer("/api/v1/artifacts/art-1", deleted),
    capturedAnswer("/api/v1/artifacts/art-1/references", {
      outgoing: [],
      referenced_by: [
        { kind: "artifact", id: "art-2", issue_key: null, project: "DEMO", excerpt: "See it." },
      ],
    }),
    capturedAnswer("/api/v1/artifacts/art-2", {
      ...spec,
      id: "art-2",
      issue_key: null,
      name: "notes.md",
      project: "DEMO",
      slug: "notes-md",
    }),
    capturedAnswer("/api/v1/artifacts/art-2/asks", [ofDocument]),
    capturedAnswer("/api/v1/artifacts/art-3", { ...spec, id: "art-3", kind: "image" }),
    capturedAnswer("/api/v1/comments/cmt-1", { comment, replies: [comment, sent] }),
    capturedAnswer("/api/v1/artifacts/art-1/comments", [comment, sent]),
    capturedAnswer("/api/v1/asks/ask-1", { ask, ...thread }),
    capturedAnswer(`${issueRoute}/asks?thread=1`, [{ ...ask, last_reply: null, thread }]),
  ]);
  const wanted: readonly (readonly [string, Json])[] = [
    ["/api/v2/issues", { items: [{ key: "DEMO-1", last_event_id: null }], total: 1, next: null }],
    [
      "/api/v2/issues?ref=DEMO-1",
      {
        items: [{ key: "DEMO-1", open_asks: 1, eligible: true, unmet_blockers: [] }],
        total: 1,
        next: null,
      },
    ],
    ["/api/v2/events", { items: [{ seq: 1 }], total: null }],
    ["/api/v2/me", { person: "alice", session: "ses-run", admin: false }],
    ["/api/v2/limit-set", { ...limits, file_bytes: 25 * 2 ** 20 }],
    ["/api/v2/artifacts/art-1", { latest_version: 4, version_count: 1, unsettled: null }],
    ["/api/v2/artifacts/art-3?include=text,blocks", { id: "art-3", kind: "image" }],
    ["/api/v2/artifacts/art-1/references", { items: [{ id: "art-2" }], total: 1 }],
    [
      "/api/v2/artifacts/art-2/asks",
      {
        items: [
          {
            document: { name: "notes.md", project: "DEMO", slug: "notes-md" },
            issue: null,
            ref: "dispatch://DEMO/artifact/notes-md/ask/ask-1",
          },
        ],
      },
    ],
    ["/api/v2/comments/cmt-1", { ...commentV2, replies: [commentV2, sent] }],
    ["/api/v2/artifacts/art-1/comments", { items: [commentV2, sent] }],
    ["/api/v2/asks/ask-1?include=thread", { thread: { replies: [commentV2, sent] } }],
    [
      "/api/v2/issues/DEMO-1/asks?include=thread",
      { items: [{ thread: { replies: [commentV2, sent] } }] },
    ],
  ];
  for (const [read, answer] of wanted) {
    const { status, body } = await server.get(read);
    expect({ read, status, body }).toMatchObject({ read, status: 200, body: answer });
    expect({
      read,
      errors: answerErrors(routeOf("GET", read.split("?")[0] ?? "") ?? read, 200, body),
    }).toEqual({
      read,
      errors: [],
    });
  }
});

test("a read /api/v2 refuses is refused in its form, and one the recording lacks is not captured", async () => {
  await using server = await standIn(
    [
      ...recording,
      {
        ...capturedAnswer("/api/v1/issues/DEMO-9", { code: "NOT_FOUND", error: "not found" }),
        status: 404,
      },
      capturedAnswer("/api/v1/issues/DEMO-9/comments", []),
      {
        ...capturedAnswer("/api/v1/artifacts/art-9/versions/2", {
          code: "NOT_FOUND",
          error: "not found",
        }),
        status: 404,
      },
      {
        ...capturedAnswer("/api/v1/comments/first", {
          code: "COMMENT_ID_INPUT",
          error: "comment id must be a UUID",
        }),
        status: 400,
      },
      refusal(
        "/api/v1/issues/resolve?ref=nowhere",
        400,
        "INVALID_ISSUE_REF",
        "nowhere is no reference"
      ),
      refusal(
        "/api/v1/artifacts/art-7/asks",
        400,
        "ARTIFACT_LINKED",
        "use /api/v1/issues/DEMO-1/asks"
      ),
      refusal("/api/v1/artifacts/art-8/comments", 410, "ARTIFACT_DELETED", "it is deleted"),
    ],
    ["/api/v1/issues/DEMO-3/comments"]
  );
  const refused: readonly (readonly [string, number, string, boolean])[] = [
    ["/api/v2/issues/DEMO-1/handoffs?as_of=2025-12-31T00:00:00Z", 400, "QUERY_KEY_UNKNOWN", true],
    ["/api/v2/artifacts/art-1?blocks=true", 400, "QUERY_KEY_UNKNOWN", true],
    ["/api/v2/artifacts/art-1/text", 404, "NO_ROUTE", true],
    ["/api/v2/issues/DEMO-1/comments?limit=0", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/comments?offset=-1", 400, "INVALID_OFFSET", true],
    ["/api/v2/issues/DEMO-1?include=bogus", 400, "INVALID_QUERY", true],
    ["/api/v2/asks/ask-1?include=thread,bogus", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/asks?state=closed", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/events?sort=id", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/handoffs?include=body&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/artifacts?include=text,blocks&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues?include=steps&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/asks?include=thread&limit=21", 400, "INVALID_LIMIT", true],
    ["/api/v2/issues/DEMO-1/events?after=x", 400, "POSITION_INVALID", true],
    ["/api/v2/issues/DEMO-1/events?after=4", 400, "POSITION_INVALID", true],
    ["/api/v2/issues/DEMO-1/events?ids=101,abc", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/events?sort=seq&sort=seq", 400, "INVALID_QUERY", true],
    ["/api/v2/issues/DEMO-1/handoffs?phase=plan&phase=plan", 400, "INVALID_QUERY", true],
    ["/api/v2/projects/DEMO/plans?from=yesterday", 400, "INVALID_QUERY", true],
    ["/api/v2/artifacts/art-1/versions/9999", 404, "VERSION_NOT_FOUND", true],
    ["/api/v2/artifacts/art-1/versions/abc", 404, "VERSION_NOT_FOUND", true],
    ["/api/v2/artifacts/art-9/versions/2", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/comments/first", 404, "COMMENT_NOT_FOUND", true],
    ["/api/v2/issues?ref=nowhere", 400, "INVALID_ISSUE_REF", true],
    ["/api/v2/artifacts/art-7/asks", 400, "ARTIFACT_LINKED", true],
    ["/api/v2/artifacts/art-7/asks?include=thread", 400, "ARTIFACT_LINKED", true],
    ["/api/v2/artifacts/art-1/asks?include=thread", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/artifacts/art-8/comments", 410, "ARTIFACT_DELETED", true],
    ["/api/v2/issues/DEMO-9", 404, "ISSUE_NOT_FOUND", true],
    ["/api/v2/issues/DEMO-9/comments", 404, "ISSUE_NOT_FOUND", true],
    ["/api/v2/issues/DEMO-2", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/issues/DEMO-3/comments", 404, "REBUILD_NOT_CAPTURED", false],
    ["/api/v2/issues/DEMO-1/steps", 404, "REBUILD_NOT_CAPTURED", false],
  ];
  for (const [route, status, code] of refused) {
    const got = await server.get(route);
    expect({ route, ...got }).toMatchObject({
      route,
      status,
      type: "application/problem+json",
      body: { status, code, title: expect.any(String), detail: expect.any(String) },
    });
  }
  const detail = async (route: string) => (await server.get(route)).body;
  expect(await detail("/api/v2/issues/DEMO-1/asks?state=closed")).toMatchObject({
    detail: 'state takes all, open, answered, resolved; "closed" is none of them',
  });
  expect(await detail("/api/v2/artifacts/art-7/asks")).toMatchObject({
    detail: "use /api/v2/issues/DEMO-1/asks",
  });
  for (const [query, said] of [
    ["after=x", 'after reads this log\'s seq, an integer of 0 or more; "x" is none'],
    ["after=4", "after is 4, above this log's last seq, 3: no seq above it has been written"],
    ["ids=101,abc", "ids must be an integer of 1 or more"],
    ["sort=seq&sort=seq", "sort is given 2 times; it takes one value"],
  ])
    expect(await detail(`/api/v2/issues/DEMO-1/events?${query}`)).toMatchObject({ detail: said });
  expect(await detail("/api/v2/issues/DEMO-1/events?sort=id")).toMatchObject({
    detail: "sort takes one of seq, each ascending, or descending after a -",
  });
  expect(
    await detail("/api/v2/issues/DEMO-1/artifacts?include=blocks,text&limit=21")
  ).toMatchObject({
    detail:
      "limit must be one integer from 1 to 20 with include=text and include=blocks, which render each listed row",
  });
  const write = { method: "POST", body: JSON.stringify({ body: "Noted." }) };
  expect(await server.get("/api/v2/issues/DEMO-1/comments", write)).toMatchObject({
    status: 403,
    type: "application/problem+json",
    body: { status: 403, code: "REBUILD_WRITE_RECORDED", detail: expect.any(String) },
  });
  const trip = {
    body: JSON.stringify({ markdown: "# Plan" }),
    headers: { "content-type": "text/plain" },
  };
  expect(
    await server.get("/api/v2/markdown-round-trips", { method: "POST", ...trip })
  ).toMatchObject({ status: 415, body: { status: 415, code: "JSON_CONTENT_TYPE" } });
  const lines = server.lines().slice(0, refused.length);
  expect(lines.map(({ path, captured, withheld }) => [path, captured, withheld])).toEqual(
    refused.map(([route, , , captured]) => [
      route,
      captured,
      route.includes("DEMO-3") ? true : undefined,
    ])
  );
});

test("a case takes /api/v2 paths for the reads it stages and holds", () => {
  const reads = RebuildCase.shape.dispatchReads;
  for (const [v2, v1] of [
    [
      "/api/v2/artifacts/art-1?include=text,blocks",
      [
        "/api/v1/artifacts/art-1",
        "/api/v1/artifacts/art-1/text",
        "/api/v1/artifacts/art-1/blocks",
        "/api/v1/artifacts/art-1/text?blocks=true",
      ],
    ],
    [
      "/api/v2/issues/DEMO-1/handoffs?phase=plan&sort=-version&limit=1&include=body",
      ["/api/v1/issues/DEMO-1/handoffs/plan/latest"],
    ],
    ["/api/v2/messages/msg-1", ["/api/v1/messages/msg-1"]],
    ["/api/v2/issues/DEMO-1/steps", []],
    ["/api/v2/issues/DEMO-1/tree", ["/api/v1/issues/DEMO-1/tree"]],
  ] as const) {
    const served = v1.every((route) => routeOf("GET", route.split("?")[0] ?? "") !== undefined);
    if (served && v1.length > 0) expect(reads.parse([v2])).toEqual([...v1]);
    else
      expect(() => reads.parse([v2])).toThrow(
        `${v2} has no /api/v1 read to capture at the case's time`
      );
  }
  const asTheyAre = ["/api/v1/issues/DEMO-1/comments", "/api/v2/me/inbox?state=unread"];
  expect(reads.parse(asTheyAre)).toEqual(asTheyAre);
  expect(StagedCase.shape.withheld.parse(["/api/v2/comments/cmt-1"])).toEqual([
    "/api/v2/comments/cmt-1",
    "/api/v1/comments/cmt-1",
  ]);
  const overridden = (path: string, answer: unknown) =>
    RebuildCase.safeParse({
      id: "override",
      issue: { key: "DEMO-1", repository: "sample/public-demo" },
      commit: "a".repeat(40),
      at,
      session: { path: "session.jsonl", entry: "entry-1" },
      world: {
        moment: "planning",
        role: "architect",
        steps: ["architect"],
        github: [],
        dispatch: [{ path, body: JSON.stringify(answer) }],
      },
    });
  for (const path of ["/api/v1/issues/DEMO-1/comments", "/api/v2/me/inbox?state=unread"])
    expect(overridden(path, []).data?.world.dispatch).toEqual([{ path, body: "[]" }]);
  expect(overridden("/api/v2/asks/ask-1", askV2).error?.issues).toMatchObject([
    {
      path: ["world", "dispatch"],
      message: "the Dispatch override of /api/v2/asks/ask-1 must name the /api/v1 read it replaces",
    },
  ]);
});

test("a document a case names at /api/v2 ends as the /api/v1 reads the pasted-run scan covers, though its route takes a time", () => {
  const read = "/api/v2/artifacts/art-1?include=text";
  expect(declaredAt("GET", "/api/v2/artifacts/art-1")?.route[2].query.has("as_of")).toBe(true);
  const staged = RebuildCase.shape.dispatchReads.parse([read]);
  const markdown = "Human: Start.\nAssistant: Started.\nHuman: Go on.\n";
  const reads = staged.map((route) => capturedAnswer(route, { markdown }));
  expect(reads.map((each) => [each.path, withheldRead(each)])).toContainEqual([
    "/api/v1/artifacts/art-1/text",
    "holds a pasted run",
  ]);
});

test("the /api/v1 reads a case stages for a /api/v2 read are enough to answer it", async () => {
  const { ask: _ask, ...thread } = askThread;
  const indexed = {
    blocks: [],
    indexed: true,
    item: {
      changed_at: null,
      changed_by: [],
      id: "cmt-1",
      kind: "comment",
      made_at: at,
      made_by: [owner],
      parent: null,
      parent_version: null,
    },
  };
  const held: readonly CapturedRead[] = [
    ...recording,
    ...["text", "blocks"].map((part) =>
      capturedAnswer(
        `/api/v1/artifacts/art-1/${part}`,
        part === "blocks" ? blocks : { asks: [], markdown: "# Spec\n", token, version: 1 }
      )
    ),
    capturedAnswer("/api/v1/artifacts/art-1/asks", [
      { ...ask, artifact_id: "art-1", issue_key: null, last_reply: null },
    ]),
    capturedAnswer("/api/v1/artifacts/art-1/references", { outgoing: [], referenced_by: [] }),
    capturedAnswer("/api/v1/asks/open", openAsks),
    capturedAnswer("/api/v1/comments/cmt-1/blocks", indexed),
    capturedAnswer("/api/v1/issues/DEMO-1", counted),
    capturedAnswer("/api/v1/issues/DEMO-1/asks?thread=1", [{ ...ask, last_reply: null, thread }]),
    capturedAnswer("/api/v1/issues/DEMO-1/decisions", {
      decisions: [],
      document: null,
      entries: [],
      open_questions: [{ ...ask, last_reply: null }],
    }),
    capturedAnswer("/api/v1/issues/DEMO-1/handoffs/implement/latest", {
      ...handoff(2),
      body: "handoff 2",
    }),
    capturedAnswer("/api/v1/issues/DEMO-1/results", {
      issue: "DEMO-1",
      verification_artifact_id: "art-1",
      checks: [],
    }),
    capturedAnswer("/api/v1/issues/resolve?ref=DEMO-1", { key: "DEMO-1" }),
    capturedAnswer("/api/v1/issues?limit=50", listed),
    capturedAnswer("/api/v1/messages/msg-1", { message, replies: [] }),
    capturedAnswer("/api/v1/messages/msg-1/blocks", indexed),
    capturedAnswer("/api/v1/priorities", priorities),
    capturedAnswer("/api/v1/projects", [project]),
    capturedAnswer("/api/v1/projects/DEMO/artifacts", [spec]),
    capturedAnswer("/api/v1/projects/DEMO/artifacts/spec-md", spec),
    capturedAnswer("/api/v1/projects/DEMO/artifacts/spec-md/text", {
      asks: [],
      markdown: "# Spec\n",
      token,
      version: 1,
    }),
    capturedAnswer("/api/v2/projects/DEMO/plans?limit=20", page([plan], 20)),
    capturedAnswer("/api/v1/settings/project-default-assignees", [
      { project: "DEMO", assignee: "alice" },
    ]),
  ];
  const issueAt = "/api/v2/issues/DEMO-1";
  const reads = [
    issueAt,
    `${issueAt}/artifacts`,
    `${issueAt}/artifacts?slug=spec-md`,
    `${issueAt}/asks`,
    `${issueAt}/asks?include=thread`,
    `${issueAt}/checks`,
    `${issueAt}/comments`,
    `${issueAt}/decisions?include=open_questions`,
    `${issueAt}/asks?state=resolved`,
    `${issueAt}/events`,
    `${issueAt}/events?after=1&sort=-seq`,
    `${issueAt}/events?after=1&before=3`,
    `${issueAt}/events?sort=-seq`,
    `${issueAt}/handoffs`,
    `${issueAt}/handoffs?phase=implement&sort=-version`,
    `${issueAt}/handoffs?phase=implement&sort=-version&limit=1&include=body`,
    `${issueAt}/messages`,
    "/api/v2/artifacts/art-1",
    "/api/v2/artifacts/art-1?include=text,blocks",
    "/api/v2/artifacts/art-1/asks",
    "/api/v2/artifacts/art-1/asks?state=resolved",
    "/api/v2/artifacts/art-1/references?direction=out",
    "/api/v2/artifacts/art-1/versions",
    "/api/v2/artifacts/art-1/versions/1?include=blocks",
    "/api/v2/comments/cmt-1?include=blocks",
    "/api/v2/issues",
    "/api/v2/issues?ref=DEMO-1",
    "/api/v2/messages/msg-1?include=blocks",
    "/api/v2/priorities",
    "/api/v2/projects?include=default_assignee",
    "/api/v2/projects/DEMO/artifacts?slug=spec-md",
    "/api/v2/projects/DEMO/artifacts?slug=spec-md&issue=none&include=text",
    "/api/v2/projects/DEMO/plans?limit=20",
  ];
  const unanswered: unknown[] = [];
  for (const read of reads) {
    const staged = RebuildCase.shape.dispatchReads.parse([read]);
    const answers = held.filter(
      (each, index) =>
        staged.includes(each.path) && !held.slice(index + 1).some(({ path }) => path === each.path)
    );
    await using server = await standIn(answers);
    const { status, body } = await server.get(read);
    if (status !== 200) unanswered.push({ read, staged, status, body });
  }
  expect(unanswered).toEqual([]);
  for (const [read, needs] of [
    [`${issueAt}/handoffs?include=body`, "the body of each handoff"],
    ["/api/v2/issues?ref=https://github.com/acme/widgets/pull/1", "the issue"],
    ["/api/v2/projects/DEMO/artifacts?slug=spec-md&include=text", "the text of each document"],
    ["/api/v2/asks", "each ask and its issue"],
    ["/api/v2/artifacts/art-1/asks?include=thread", "the thread of each ask"],
  ] as const)
    expect(() => RebuildCase.shape.dispatchReads.parse([read])).toThrow(
      `${read} also needs ${needs}, which only its answer names`
    );
  for (const [read, key] of [
    ["/api/v2/issues?q=nothing-matches-this", "q"],
    ["/api/v2/issues?key=DEMO-2", "key"],
    ["/api/v2/projects/DEMO/artifacts?issue=DEMO-9", "issue"],
    ["/api/v2/projects/DEMO/artifacts?reference=out", "reference"],
    [
      `${issueAt}/events?exclude_types=issue.updated&exclude_types=comment.created`,
      "exclude_types",
    ],
    [`${issueAt}/events?ids=1&ids=2`, "ids"],
  ] as const)
    expect(() => RebuildCase.shape.dispatchReads.parse([read])).toThrow(
      `${read} needs ${key}, which the /api/v1 read it is made of ignores`
    );
});

test("a message a turn read at /api/v2 that holds a pasted run refuses its case", () => {
  const body = "Human: Start.\nAssistant: Started.\nHuman: Go on.\n";
  const thread = { message: { ...message, body }, replies: [] };
  for (const [read, held] of [
    ["messages/msg-1", thread],
    ["issues/DEMO-1/messages", [thread]],
  ] as const) {
    const route = `/api/v1/${read}`;
    expect(bet992Refusal([capturedAnswer(route, held)], v1Routes(`/api/v2/${read}`))).toEqual({
      path: route,
      why: "a post that holds a pasted run",
    });
  }
});

test("a split case keeps no /api/v2 read of the children it turned into tasks, and each row of the project's plans", () => {
  const plansRead = capturedAnswer(
    "/api/v2/projects/DEMO/plans?limit=20",
    page([plan, { ...plan, issue: "DEMO-2", title: "The child" }], 20)
  );
  const document = { ...spec, id: "art-plan", name: "plan.md", primary: false, slug: "plan-md" };
  const child = { ...issue, key: "DEMO-2", title: "The child", artifacts: [], children: [] };
  const parent = {
    ...issue,
    artifacts: [spec, document],
    children: [
      { key: "DEMO-2", status: "todo" },
      { key: "DEMO-3", status: "todo" },
    ],
    plan_artifact_id: "art-plan",
  };
  const reads = [
    capturedAnswer("/api/v1/issues/DEMO-1", parent),
    capturedAnswer("/api/v1/issues/DEMO-2", { ...child, primary_artifact_id: "" }),
    capturedAnswer("/api/v1/issues/DEMO-3", { ...child, key: "DEMO-3" }),
    capturedAnswer("/api/v1/artifacts/art-plan", document),
    capturedAnswer("/api/v1/artifacts/art-plan/text", { markdown: "# Plan\n" }),
    capturedAnswer("/api/v1/artifacts/art-1/text", { markdown: "# Spec\n" }),
    capturedAnswer("/api/v1/schema/blocks", { types: [{ name: "plan_task" }] }),
    capturedAnswer("/api/v2/issues/DEMO-2", { key: "DEMO-2" }),
    plansRead,
  ];
  const { staged, tasks } = splitWorld(
    {
      case: "demo1",
      issue: "DEMO-1",
      owner: "DEMO-1",
      tree: "DEMO-1",
      plans: ["DEMO-1"],
      kind: "root",
      set: "split",
      links: [{ child: "DEMO-3", blocker: "DEMO-2" }],
    },
    {
      version: 1,
      id: "demo",
      issue: { key: "DEMO-1", repository: "sample/public-demo" },
      commit: "a".repeat(40),
      at,
      dispatch: reads,
      withheld: [],
      world: { moment: "planning", role: "architect", steps: ["architect"], github: [] },
    }
  );
  expect(tasks.map(({ issue: key }) => key).sort()).toEqual(["DEMO-2", "DEMO-3"]);
  expect(staged.dispatch.map((read) => read.path)).toEqual([
    "/api/v1/issues/DEMO-1",
    "/api/v1/artifacts/art-plan",
    "/api/v1/artifacts/art-plan/text",
    "/api/v1/schema/blocks",
    "/api/v2/projects/DEMO/plans?limit=20",
  ]);
  expect(staged.dispatch.at(-1)).toEqual(plansRead);
});
