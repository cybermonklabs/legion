import assert from "node:assert/strict";
import { z } from "zod";
import { bearerCredential } from "../../packages/envoy-client/src/bearer";
import {
  DispatchClient,
  type DispatchClientOptions,
} from "../../packages/envoy-client/src/dispatch-http";
import { createLegionTool, type LegionClaimToolSession } from "../../packages/pi-legion/src/tools";
import { createLegionDaemonClient } from "../../packages/pi-shared/src/daemon-client";
import {
  type GoalContextInput,
  type OmittedPart,
  readGoalContext,
} from "../../packages/pi-shared/src/goal-context";
import type { PiApi, SessionContext } from "../../packages/pi-shared/src/pi-types";

interface Fixture {
  readonly daemon: string;
  readonly contract: number;
  readonly dispatch: string;
  readonly dispatchToken: string;
  readonly claim: LegionClaimToolSession;
  readonly child: string;
  readonly spec: string;
  readonly rootPlan: string;
  readonly childPlan: string;
  readonly approved: number;
  readonly latest: number;
  readonly now: number;
}

const fixture = (await Bun.stdin.json()) as Fixture;
const control = process.argv[2] === "--control" ? process.argv[3] : undefined;
const root = fixture.claim.tree;
const defaultRoot = fixture.rootPlan === "";
const routes: string[] = [];
const recordedFetch: typeof fetch = Object.assign(
  (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(input instanceof Request ? input.url : input);
    routes.push(url.pathname + url.search);
    return fetch(input, init);
  },
  { preconnect: fetch.preconnect }
);
const credential = bearerCredential(fixture.dispatchToken);
const dispatch = (options?: DispatchClientOptions) =>
  new DispatchClient(fixture.dispatch, credential, recordedFetch, options);
const board = dispatch();
const daemon = createLegionDaemonClient(fixture.daemon, {
  pluginContract: fixture.contract,
  fetch: recordedFetch,
});
const state = await daemon.goalState({
  claimToken: fixture.claim.claimToken,
  secret: fixture.claim.secret,
});
const rootIssue = state.issues[root];
const childIssue = state.issues[fixture.child];
const outcomeRoute = `/api/v2/issues/${root}/artifacts?slug=goal-check-md&include=text`;
const specReviews = `/api/v2/artifacts/${fixture.spec}/reviews?`;
const versionRoute = (id: string, version: number) =>
  `/api/v2/artifacts/${id}?version=${version}&include=text,blocks`;
const childPlanRoute = versionRoute(fixture.childPlan, 1);
const specRoute = versionRoute(fixture.spec, fixture.approved);
const doc = z.looseObject({
  slug: z.string().min(1),
  selected_version: z.looseObject({ number: z.number() }),
  markdown: z.string(),
  blocks: z.array(
    z.looseObject({
      id: z.string(),
      type: z.string(),
      attributes: z.array(z.looseObject({ name: z.string() })).optional(),
    })
  ),
});

async function readVersion(id: string, version: number) {
  const answer = await board.readRoute(
    `/api/v2/artifacts/${id}/versions/${version}?include=blocks`
  );
  if (!("payload" in answer)) throw new Error(`setup: ${id} v${version} did not answer JSON`);
  const versioned = doc.parse(answer.payload);
  const served = versioned.selected_version.number;
  assert.equal(served, version, `setup: Dispatch must serve ${id} v${version}`);
  return versioned;
}

async function readSlug(id: string): Promise<string> {
  const answer = await board.readRoute(`/api/v2/artifacts/${id}`);
  if (!("payload" in answer)) throw new Error(`setup: ${id} did not answer a document`);
  return z.object({ slug: z.string().min(1) }).parse(answer.payload).slug;
}

const [specSlug, childPlanSlug, rootPlanSlug] = await Promise.all([
  readSlug(fixture.spec),
  readSlug(fixture.childPlan),
  defaultRoot ? undefined : readSlug(fixture.rootPlan),
]);

assert.ok(rootIssue?.goal, `setup: daemon did not serve an open goal for ${root}`);
assert.equal(childIssue?.tree, root, `setup: daemon did not serve ${fixture.child} under ${root}`);
assert.equal(childIssue?.plan?.document, fixture.childPlan, "setup: child plan was not selected");
assert.equal(childIssue?.plan?.version, 1, "setup: child plan version was not selected");
assert.equal(rootIssue.plan?.version, defaultRoot ? 0 : 7, "setup: wrong daemon plan version");
assert.equal(rootIssue.plan?.document ?? "", fixture.rootPlan, "setup: wrong daemon plan document");
assert.equal(rootIssue.tasks?.length, defaultRoot ? 1 : 299, "setup: wrong daemon task count");
assert.equal(childIssue.tasks?.length, 1, "setup: wrong child task count");

const latest = await readVersion(fixture.spec, fixture.latest);
assert.match(
  latest.markdown,
  new RegExp(`Spec summary version ${fixture.latest}\\.`),
  "setup: wrong latest spec text"
);
assert.equal(
  latest.blocks.filter((block) => block.type === "requirement").length,
  60,
  "setup: wrong requirement count"
);
const draftPlan = defaultRoot ? undefined : await readVersion(fixture.rootPlan, 8);
const draftTasks = draftPlan?.blocks.filter(({ type }) => type === "plan_task").map(({ id }) => id);
if (!defaultRoot) {
  const stopped = rootIssue.tasks?.find(({ id }) => id === "selected-000");
  const working = rootIssue.tasks?.find(({ id }) => id === "selected-001");
  const reusedSession = rootIssue.tasks?.find(({ id }) => id === "selected-004");
  // The goal view carries a task's state, turn and last move. A task of a native plan has its
  // worker state and claim on the goal view of the root's record: the daemon's whole state holds
  // no task of a plan that Dispatch keeps.
  const rootRecord = await daemon.record(root, {
    reader: { claimToken: fixture.claim.claimToken, secret: fixture.claim.secret },
    view: "goal",
  });
  const stoppedTask = rootRecord?.tasks?.find(({ id }) => id === "selected-000");
  const workingTask = rootRecord?.tasks?.find(({ id }) => id === "selected-001");
  assert.equal(
    Date.parse(stopped?.lastMovedAt ?? ""),
    fixture.now - (72 * 60 + 30) * 60_000,
    "setup: paused reviewer's open attempt kept its own start"
  );
  assert.equal(stoppedTask?.workerState, "queued", "setup: stopped reviewer not projected");
  assert.equal(stopped?.workerInTurn, false, "setup: stopped reviewer shown in a turn");
  assert.ok(reusedSession, "setup: missing the task with the unbound reused session");
  assert.notEqual(reusedSession.workerInTurn, true, "a working session does not bind another task");
  assert.equal(workingTask?.workerState, "running", "setup: working reviewer not projected");
  assert.equal(working?.workerInTurn, true, "setup: working reviewer not shown in a turn");
  assert.ok(
    stoppedTask?.claim && workingTask?.claim && stoppedTask.claim !== workingTask.claim,
    "setup: reviewer tasks must name distinct claims"
  );
  assert.deepEqual(draftTasks, ["draft-eight"], "setup: plan v8 must have a distinct task");
}
console.log(
  `ok inputs: ${root}, Dispatch spec latest v${fixture.latest}, daemon plan v${rootIssue.plan?.version}`
);
routes.length = 0;

let stateToRead = state;
let readerDispatch: GoalContextInput["dispatch"] = board;
if (control === "newest-spec" || control === "default-unlinks") {
  readerDispatch = {
    async readRoute(path) {
      const answer = await board.readRoute(path);
      if (!("payload" in answer)) return answer;
      if (control === "newest-spec" && path.startsWith(specReviews)) {
        const page = z
          .looseObject({ items: z.array(z.unknown()), total: z.number() })
          .parse(answer.payload);
        const approval = {
          id: "control-review",
          version: fixture.latest,
          state: "approved",
          kind: "person",
          actor: { kind: "user", id: "control-reviewer" },
        };
        return {
          status: answer.status,
          payload: { ...page, items: [approval, ...page.items], total: page.total + 1 },
        };
      }
      if (control === "default-unlinks" && path === childPlanRoute) {
        const version = doc.parse(answer.payload);
        return {
          status: answer.status,
          payload: {
            ...version,
            blocks: version.blocks.map((block) => ({
              ...block,
              attributes: block.attributes?.filter(({ name }) => name !== "serves"),
            })),
          },
        };
      }
      return answer;
    },
  };
} else if (control === "newest-plan") {
  const template = rootIssue.tasks?.[0];
  assert.ok(template && draftTasks, "setup: newest-plan needs both plans");
  const changed = {
    ...rootIssue,
    plan: { document: fixture.rootPlan, version: 8, source: "owner" as const },
    tasks: draftTasks.map((id) => ({ ...template, id, state: "waiting" as const })),
  };
  stateToRead = { ...state, issues: { ...state.issues, [root]: changed } };
} else if (control === "open-launch-worker" || control === "open-step-worker") {
  const changed = {
    ...rootIssue,
    tasks: rootIssue.tasks?.map((task) =>
      task.state === "running" ? { ...task, workerInTurn: true } : task
    ),
  };
  stateToRead = { ...state, issues: { ...state.issues, [root]: changed } };
} else if (control === "ignore-run-end" || control === "ignore-merge") {
  const merge = control === "ignore-merge";
  const selected = merge ? "selected-003" : "selected-002";
  const hours = merge ? 9 : 11;
  const changed = {
    ...rootIssue,
    tasks: rootIssue.tasks?.map((task) =>
      task.id === selected
        ? { ...task, lastMovedAt: new Date(fixture.now - hours * 3_600_000).toISOString() }
        : task
    ),
  };
  stateToRead = { ...state, issues: { ...state.issues, [root]: changed } };
}

const count = (text: string) => [...text].length;
const read = await readGoalContext({
  root,
  state: stateToRead,
  dispatch: readerDispatch,
  now: () => fixture.now,
});
if (read.kind !== "read") {
  throw new Error(
    `goal context did not render: ${read.kind === "failed" ? read.reason : read.kind}`
  );
}
console.log(read.text);
const blocks = read.text.split("\n\n");
const head = blocks[0] ?? "";
function section(heading: string): string {
  const block = blocks.find(
    (entry) => entry === `## ${heading}` || entry.startsWith(`## ${heading}\n`)
  );
  assert.ok(block !== undefined, `missing ${heading} section`);
  return block;
}
function lines(part: string): string[] {
  return part.split("\n").filter((line) => line.startsWith("- "));
}
function checkVersionedReads(label: string) {
  const expected = [specRoute, childPlanRoute];
  if (!defaultRoot) expected.push(versionRoute(fixture.rootPlan, 7));
  assert.deepEqual(
    routes.filter((path) => path.includes("include=text,blocks")).sort(),
    expected.sort(),
    `${label}: must read the approved spec and the selected plans as immutable versions`
  );
  assert.ok(
    routes.some((path) => path.startsWith(specReviews)),
    `${label}: must read the actual spec approvals`
  );
  assert.ok(routes.includes(outcomeRoute), `${label}: must read the actual goal-check outcome`);
  console.log(`ok ${label}: Dispatch reads ${routes.join(", ")}`);
}

const taskLines = lines(section("Open plan tasks and their state"));
assert.ok(
  head.includes(`Approved spec version: ${fixture.approved}\n`),
  fixture.latest === 4
    ? "approved spec v3 stays in force while v4 is draft"
    : `approved spec v${fixture.approved} is in force`
);
if (!defaultRoot && fixture.approved === 3) {
  assert.ok(
    taskLines.some((line) => line.startsWith(`- ${root}/selected-000:`)) &&
      taskLines.every((line) => !line.startsWith(`- ${root}/draft-eight:`)),
    "open tasks come from selected plan v7, not draft v8"
  );
  assert.ok(
    taskLines.includes(`- ${root}/selected-000: running; worker not working; moved 3 days ago`),
    "suspended reviewer on an open launch is not working"
  );
  assert.ok(
    taskLines.includes(`- ${root}/selected-001: running; worker working; moved 10 hours ago`),
    "the task's own working claim is working"
  );
  assert.ok(
    taskLines.includes(`- ${root}/selected-002: passed; worker not working; moved 8 hours ago`),
    "an open native task's run end is its newest movement"
  );
  assert.ok(
    taskLines.includes(`- ${root}/selected-003: passed; worker not working; moved 7 hours ago`),
    "an open native task's own merge is its newest movement"
  );
}
if (defaultRoot) {
  assert.ok(
    head.includes("60 requirements; 58 unlinked; 2 open tasks"),
    "default root preserves the child's requirement links"
  );
  assert.ok(head.includes("The root runs the default task: no plan document, no links."));
} else {
  assert.ok(head.includes("60 requirements; 25 unlinked; 300 open tasks"));
  assert.ok(head.includes(`dispatch://${root}/artifact/${rootPlanSlug}@v7`));
}
assert.ok(head.startsWith("Legion runtime: goal context\n"));
assert.ok(
  head.includes("Deliver the approved spec as fast as possible without compromising its goals.")
);
assert.ok(head.includes(`dispatch://${root}/artifact/${specSlug}@v${fixture.approved}`));
assert.ok(head.includes(`dispatch://${root}/artifact/goal-check-md`));
assert.ok(head.includes(`dispatch://${fixture.child}/artifact/${childPlanSlug}@v1`));
assert.ok(!read.text.includes("PRIVATE-PLAN-BODY"), "goal context contains plan text");
assert.doesNotMatch(read.text, /[\uD800-\uDFFF\uFFFD]/u, "goal context split a Unicode code point");
assert.ok(count(read.text) <= 8000, `context is ${count(read.text)} characters, cap is 8000`);
for (const [label, text, cap] of [
  ["head", head, 600],
  ["summary", section("Summary"), 1500],
  ["outcome", section("Last goal-check outcome"), 800],
  ["unlinked requirements", section("Unlinked requirements"), 1000],
] as const) {
  assert.ok(count(text) <= cap, `${label} is ${count(text)} characters, cap is ${cap}`);
}
const summary = section("Summary");
assert.ok(summary.startsWith(`## Summary\nSpec summary version ${fixture.approved}. 🧭`));
assert.ok(
  summary.endsWith(`\n… rest: dispatch://${root}/artifact/${specSlug}@v${fixture.approved}`)
);
assert.ok(!summary.includes("SUMMARY-TAIL"));
const outcome = section("Last goal-check outcome");
if (defaultRoot) {
  assert.equal(outcome, "## Last goal-check outcome\nNo goal check yet.");
} else {
  assert.ok(outcome.startsWith("## Last goal-check outcome\nKeep the selected plan. 🧭"));
  assert.ok(outcome.endsWith(`\n… rest: dispatch://${root}/artifact/goal-check-md`));
  assert.doesNotMatch(outcome, /OUTCOME-TAIL|NOT-THE-OUTCOME|Superseded outcome/);
}

const requirements = Array.from({ length: 60 }, (_, i) => {
  const n = i + 1;
  const tag = String(n).padStart(2, "0");
  const extra = " Check each current record.".repeat(fixture.approved === 5 ? 5 : n > 35 ? 2 : 0);
  return `- r${tag}: R${tag}. Keep the board accurate.${extra}`;
});
const allTasks = defaultRoot
  ? [
      `- ${root}/default: waiting; worker not working; never moved`,
      `- ${fixture.child}/child-work: running; worker not working; moved 2 hours ago`,
    ]
  : [
      `- ${root}/selected-000: running; worker not working; moved 3 days ago`,
      `- ${root}/selected-001: running; worker working; moved 10 hours ago`,
      `- ${root}/selected-002: passed; worker not working; moved 8 hours ago`,
      `- ${root}/selected-003: passed; worker not working; moved 7 hours ago`,
      ...Array.from(
        { length: 295 },
        (_, i) =>
          `- ${root}/selected-${String(i + 4).padStart(3, "0")}: running; worker not working; moved 4 hours ago`
      ),
      `- ${fixture.child}/child-work: running; worker not working; moved 2 hours ago`,
    ];
const unlinked = defaultRoot
  ? requirements.filter((_, i) => i !== 1 && i !== 2)
  : requirements.slice(35);
const readings: Record<OmittedPart, { shown: string[]; all: string[] }> = {
  tasks: { shown: taskLines, all: allTasks },
  headlines: { shown: lines(section("Requirement headlines")), all: requirements },
  unlinked: { shown: lines(section("Unlinked requirements")), all: unlinked },
};
const cutPattern =
  /^(?:… rest: )?(\d+) (task lines|requirement headlines|unlinked requirements) left out: run the legion tool's read_goal_context with part "(tasks|headlines|unlinked)"(?: and after "([^"]+)")?$/gm;
const cuts = new Map<OmittedPart, { amount: number; after?: string }>();
const cutNames = {
  tasks: "task lines",
  headlines: "requirement headlines",
  unlinked: "unlinked requirements",
};
for (const match of read.text.matchAll(cutPattern)) {
  const [, amount, name, part, after] = match;
  if (part !== "tasks" && part !== "headlines" && part !== "unlinked") {
    throw new Error("invalid cut part");
  }
  assert.equal(name, cutNames[part], `${part}: cut names the wrong kind of records`);
  assert.ok(!cuts.has(part), `duplicate ${part} cut`);
  cuts.set(part, { amount: Number(amount), after });
}
assert.ok(cuts.has("unlinked"), "fixture must force an unlinked requirement cut");
if (!defaultRoot) assert.ok(cuts.has("tasks"), "fixture must force a task cut");
if (fixture.approved === 5) {
  assert.equal(taskLines.length, 0, "task lines must give way before requirement headlines");
  assert.ok(cuts.has("headlines"), "longer approved headlines must force a headline cut");
}

function unused(): never {
  throw new Error("read_goal_context used an unrelated tool dependency");
}
const tool = createLegionTool({
  pi: { zod: z } as unknown as PiApi,
  daemon: () => daemon,
  session: () => fixture.claim,
  dispatch: async (_sessionID, options) => dispatch(options),
  controllerGrant: unused,
  onUpdateAnswered: unused,
  handoffReport: unused,
  branchHead: unused,
});
const context: SessionContext = {
  cwd: process.cwd(),
  hasUI: false,
  agent: { kind: "main" },
  sessionManager: {
    getSessionId: () => fixture.claim.sessionID,
    getSessionFile: () => undefined,
    ensureOnDisk: unused,
    getEntries: () => [],
  },
  setInterval: unused,
  setTimeout: unused,
  ui: { notify: unused },
};

checkVersionedReads("reader");
for (const part of ["tasks", "headlines", "unlinked"] as const) {
  const { shown, all } = readings[part];
  assert.deepEqual(
    shown,
    all.slice(0, shown.length),
    `${part}: kept records must be the fixture's ordered prefix`
  );
  const omitted = all.slice(shown.length);
  const cut = cuts.get(part);
  if (omitted.length === 0) {
    assert.equal(cut, undefined, `${part}: no cut when every record was kept`);
    continue;
  }
  assert.ok(cut, `${part}: missing command for ${omitted.length} omitted records`);
  assert.equal(cut.amount, omitted.length, `${part}: wrong omission count`);
  const last = shown.at(-1)?.split(": ")[0]?.slice(2);
  if (part === "tasks" && last !== undefined) {
    const [issue, id] = last.split("/");
    assert.ok(issue, "kept task line names no issue");
    const instant = state.issues[issue]?.tasks?.find((task) => task.id === id)?.lastMovedAt;
    assert.ok(instant, "kept fixture task has no recorded last movement");
    assert.equal(
      cut.after,
      `${instant},${last}`,
      "task cut must name the newest retained movement and task"
    );
  } else {
    assert.equal(cut.after, last, `${part}: wrong cursor`);
  }
  routes.length = 0;
  const args = {
    op: "read_goal_context",
    part,
    ...(cut.after === undefined ? {} : { after: cut.after }),
  };
  const result = await tool.execute(
    `goal-context-reader-${part}`,
    args,
    undefined,
    undefined,
    context
  );
  const content = result.content[0];
  const text = content?.type === "text" ? content.text : undefined;
  assert.notEqual(result.isError, true, `read_goal_context ${JSON.stringify(args)}: ${text}`);
  assert.deepEqual(
    result.details.lines,
    omitted,
    `${part}: tool must return exactly the omitted records, in order`
  );
  assert.equal(text, omitted.join("\n"), `${part}: tool text must contain the same records`);
  assert.ok(routes.includes("/legion/v1/state?view=goal"), `${part}: tool must read goal state`);
  checkVersionedReads(part);
  console.log(
    `ok read_goal_context ${JSON.stringify(args)} returned exactly ${omitted.length} lines`
  );
}
