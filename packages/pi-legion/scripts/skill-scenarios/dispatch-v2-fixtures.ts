import { readFileSync } from "node:fs";
import path from "node:path";
import { DISPATCH_AS_OF_HEADER } from "@legion/contracts/dispatch-api-limits";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { capturedAnswer } from "./dispatch-fixtures";
import { dispatchReplayStandIn } from "./dispatch-replay";
import type { CapturedRead } from "./owner-cases-contracts";
import { isJson, type Json } from "./replay-values";

const fresh = temporaryDirectories("skill-scenarios-dispatch-v2");
const at = "2026-01-01T00:00:00Z";
const owner = { kind: "session", id: "ses-owner" };
const alice = { kind: "user", id: "alice" };
const token = `sha256:${"a".repeat(64)}`;

const spec = {
  created_at: at,
  created_by: owner,
  id: "art-1",
  issue_key: "DEMO-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "DEMO",
  ref_key: "DEMO-1/spec-md",
  session_id: null,
  slug: "spec-md",
  versions: [
    { authors: [owner], created_at: at, named: false, number: 1, size: 30, summary: null },
  ],
};
const ask = {
  anchor: null,
  asked_of: null,
  asked_of_at: null,
  asked_of_by: null,
  answer: null,
  artifact_id: null,
  author: owner,
  block_id: null,
  created_at: at,
  edited_at: null,
  id: "ask-1",
  issue_key: "DEMO-1",
  kind: "decision",
  multiple: false,
  opened_event_id: 4,
  options: [{ id: "yes", label: "Yes" }],
  question: "Ship it?",
  state: "open",
  urgency: "blocking",
  waiting_on: "human",
};
const comment = {
  anchor: null,
  answers: null,
  artifact_id: null,
  ask_id: null,
  author: alice,
  body: "First.",
  created_at: at,
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "cmt-1",
  issue_key: "DEMO-1",
  mentions: [],
  reply_block: null,
  reply_to: null,
  resolved: false,
  resolved_at: null,
  resolved_by: null,
  suggestion: null,
  turn: null,
};
const commentV2 = { ...comment, broadcast_id: null, direct_session_id: null };
const message = {
  author: alice,
  body: "Hello.",
  broadcast_id: null,
  created_at: at,
  deleted_at: null,
  deleted_by: null,
  deliveries: [],
  edited_at: null,
  id: "msg-1",
  in_reply_to: null,
  issue_key: "DEMO-1",
  reply_block: null,
  target: null,
};
const issue = {
  advances: [],
  advances_revision: 0,
  artifacts: [spec],
  assignee: null,
  blocked_by: [],
  blocks: ["DEMO-2"],
  children: [],
  claim: null,
  closed_at: null,
  comment_count: 1,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: at,
  created_by: owner,
  decisions_artifact_id: "",
  due_date: null,
  external_links: [],
  key: "DEMO-1",
  labels: [],
  last_seq: 3,
  needs: [],
  number: 1,
  open_asks: [{ ...ask, last_reply: null }],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "art-1",
  priority: null,
  priority_from: null,
  project: "DEMO",
  rank: "a",
  repo: null,
  resolved_priority: 2,
  resolved_repo: "cybermonklabs/legion",
  route: null,
  status: "todo",
  title: "Issue DEMO-1",
  updated_at: at,
  verification_artifact_id: "",
};
const blocks = [
  { from: 0, id: "b-1", references: { asks: 0, comments: 0 }, to: 6, token, type: "heading" },
];
const event = (seq: number) => ({
  actor: owner,
  artifact_id: null,
  created_at: at,
  id: 100 + seq,
  issue_key: "DEMO-1",
  notify: false,
  payload: {},
  project: "DEMO",
  seq,
  type: "issue.updated",
});
const handoff = (version: number) => ({
  author: owner,
  created_at: `2026-01-0${version}T00:00:00Z`,
  id: `hnd-${version}`,
  issue_key: "DEMO-1",
  phase: "implement",
  version,
});
const plan = {
  closed_at: at,
  duration_seconds: null,
  ended_at: null,
  experiment: null,
  failed_steps: 0,
  fixes: 0,
  issue: "DEMO-1",
  plan: null,
  ratings: [],
  set_model_steps: { off: 0, on: 0, unknown: 0 },
  started_at: null,
  title: "Issue DEMO-1",
  variant: null,
};

const recording: CapturedRead[] = [
  capturedAnswer("/api/v1/issues/DEMO-1", issue),
  capturedAnswer("/api/v1/issues/DEMO-1/artifacts", [spec]),
  capturedAnswer("/api/v1/issues/DEMO-1/artifacts/spec-md", spec),
  capturedAnswer("/api/v1/issues/DEMO-1/asks", [{ ...ask, last_reply: null }]),
  capturedAnswer("/api/v1/asks/ask-1", {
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
  }),
  capturedAnswer("/api/v1/issues/DEMO-1/comments", [comment]),
  capturedAnswer("/api/v1/comments/cmt-1", { comment, replies: [] }),
  capturedAnswer("/api/v1/issues/DEMO-1/messages", [{ message, replies: [] }]),
  capturedAnswer("/api/v1/issues/DEMO-1/events", [event(1), event(2), event(3)]),
  capturedAnswer("/api/v1/issues/DEMO-1/handoffs", [handoff(2), handoff(1)]),
  ...[1, 2].map((version) =>
    capturedAnswer(`/api/v1/handoffs/hnd-${version}`, {
      ...handoff(version),
      body: `handoff ${version}`,
    })
  ),
  capturedAnswer("/api/v1/artifacts/art-1", spec),
  capturedAnswer("/api/v1/artifacts/art-1/text?blocks=true", {
    asks: [],
    blocks,
    markdown: "# Spec\n",
    token,
    unsettled: false,
    version: 1,
  }),
  capturedAnswer("/api/v1/artifacts/art-1/versions/1?blocks=true", {
    ...spec.versions[0],
    blocks,
    markdown: "# Spec\n",
    sha256: "b".repeat(64),
  }),
];

async function standIn(reads: readonly CapturedRead[], withheld: readonly string[] = []) {
  const directory = fresh();
  const server = await dispatchReplayStandIn(directory, {
    reads,
    withheld,
    at,
    session: "ses-run",
    issueReadCounts: true,
    onFault: ({ method, path: route, fault }) => {
      throw new Error(`the stand-in faulted on ${method} ${route}: ${fault}`);
    },
  });
  return {
    [Symbol.asyncDispose]: () => server.stop(true),
    get: async (route: string, init?: RequestInit) => {
      const answered = await fetch(new URL(route, server.url), init);
      const body: unknown = await answered.json();
      if (!isJson(body) && !Array.isArray(body)) throw new Error(`${route} answered no JSON`);
      return {
        status: answered.status,
        type: answered.headers.get("content-type"),
        cut: answered.headers.get(DISPATCH_AS_OF_HEADER),
        body,
      };
    },
    lines: () =>
      readFileSync(path.join(directory, "dispatch-reads.jsonl"), "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line): Json => JSON.parse(line)),
  };
}

const page = (items: readonly unknown[], limit = 50, total = items.length) => ({
  items,
  total,
  limit,
  offset: 0,
});
const { versions: _versions, ...specFacts } = spec;
const specV2 = {
  ...specFacts,
  latest_version: 1,
  latest_version_at: at,
  latest_version_size: 30,
  version_count: 1,
};
const askV2 = {
  ...ask,
  document: null,
  issue: { key: "DEMO-1", title: issue.title, status: "todo", assignee: null },
  last_reply: null,
  priority: null,
  ref: "dispatch://DEMO-1/ask/ask-1",
  scope_artifact_id: "art-1",
};
const {
  artifacts: _artifacts,
  blocks: _blocks,
  children: _children,
  comment_count: _count,
  open_asks: _asks,
  ...plain
} = issue;

const issueRoute = "/api/v1/issues/DEMO-1";
const priorities = {
  priorities: [],
  priority_work_parked: { count: 0, by_priority: {} },
  work_under_no_priority: { count: 0, by_project: {} },
};

export {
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
  plain,
  plan,
  priorities,
  recording,
  spec,
  specV2,
  standIn,
  token,
};
