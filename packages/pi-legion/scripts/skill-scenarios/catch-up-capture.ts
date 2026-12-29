import { issueProject } from "@legion/contracts";
import { LEGION_PHASES, type LegionClaimState } from "@legion/contracts/legion-api";
import { resolveIssueDocument } from "@legion/envoy-client/dispatch-execute";
import { artifactVersionPath, DispatchClient } from "@legion/envoy-client/dispatch-http";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import { z } from "zod";
import { CatchUpRefusal } from "./catch-up-refusal";
import type { CutRead, PresentAnswer } from "./dispatch-capture";
import { goTime } from "./dispatch-replay";
import { unchangedDocuments } from "./gated-documents";
import { memberOf, parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { capturedBody, cliRoute } from "./planning-capture";
import { parseInstant } from "./production-dispatch";
import {
  type CaseAct,
  type CatchUpRecord,
  gateFault,
  ownedKeys,
  UNREPRESENTED_PHASES,
  UNSEEDED_PHASES,
} from "./rebuild-case";
import { registerGateForm } from "./register-gate-forms";
import { WorldGate, type WorldIssue } from "./scored-runs-contracts";
import { contentText, entriesUpTo, TextContent, toolCommands } from "./transcript";

export type PresentRead = (route: string) => Promise<PresentAnswer>;

export class PresentReadFailure extends Error {
  constructor(
    readonly route: string,
    readonly reason: string
  ) {
    super(`Dispatch GET ${route} ${reason}`);
  }
}

async function readPresent(present: PresentRead, route: string): Promise<PresentAnswer> {
  return present(route).catch((error: unknown) => {
    throw new PresentReadFailure(
      route,
      `failed: ${error instanceof Error ? error.message : String(error)}`
    );
  });
}

async function presentBody<T>(
  present: PresentRead,
  route: string,
  schema: z.ZodType<T>,
  unread: string
): Promise<T> {
  const answer = await readPresent(present, route);
  if (answer.status !== 200) throw new PresentReadFailure(route, `answered ${answer.status}`);
  const body = schema.safeParse(parsedJson(answer.body));
  if (!body.success) throw new PresentReadFailure(route, unread);
  return body.data;
}

function instantOf(text: string, what: string): bigint {
  const instant = parseInstant(text);
  if (instant === undefined)
    throw new Error(`${what}, ${JSON.stringify(text)}, is no RFC 3339 time`);
  return instant;
}

function projectOf(key: string): string {
  const project = issueProject(key);
  if (project === undefined) throw new Error(`${key} names no project`);
  return project;
}

export type ActWrite = CaseAct & { writtenAt: string };

const VersionWritten = z.looseObject({ created_at: z.string() }).transform((version, context) => {
  const instant = parseInstant(version.created_at);
  if (instant !== undefined) return { ...version, instant };
  context.addIssue({ code: "custom", path: ["created_at"], message: "not an RFC 3339 time" });
  return z.NEVER;
});

function presentDocumentClient(present: PresentRead): DispatchClient {
  const fetchPresent = async (input: string, init?: RequestInit) => {
    if (init?.method !== "GET") throw new Error("Dispatch capture permits only GET");
    const { pathname, search } = new URL(input);
    const { body, status, headers } = await readPresent(present, `${pathname}${search}`);
    return new Response(body || null, { status, headers });
  };
  return new DispatchClient(
    "http://dispatch.invalid",
    { scheme: "Bearer", headers: () => ({}), secret: () => "" },
    fetchPresent as typeof fetch,
    { retryNoRoute: false }
  );
}

export async function caseMoment(
  acts: readonly CaseAct[],
  present: PresentRead
): Promise<{ moment: string; act: ActWrite }> {
  let identityRead: string | undefined;
  const client = presentDocumentClient((route) => {
    identityRead = route;
    return present(route);
  });
  let earliest: { act: ActWrite; instant: bigint } | undefined;
  for (const act of acts) {
    identityRead = undefined;
    const { artifact } = await resolveIssueDocument(
      client,
      act.issue,
      { kind: "artifact", id: act.document, owner: { kind: "issue", issue: act.issue } },
      { retired: true }
    ).catch((error: unknown) => {
      if (error instanceof PresentReadFailure || identityRead === undefined) throw error;
      const reason = error instanceof Error ? error.message : String(error);
      throw new PresentReadFailure(
        identityRead,
        `could not resolve ${JSON.stringify(act.document)} on ${act.issue}: ${reason}`
      );
    });
    const route = cliRoute(artifactVersionPath(artifact.id, act.version));
    const { created_at: writtenAt, instant } = await presentBody(
      present,
      route,
      VersionWritten,
      "answered no created_at that is an RFC 3339 time, so the act's time is unknown"
    );
    if (earliest === undefined || instant < earliest.instant)
      earliest = { act: { ...act, writtenAt }, instant };
  }
  if (earliest === undefined) throw new Error("a catch-up case names no act");
  const moment = ((earliest.instant + 999n) / 1000n) * 1000n - 1000n;
  return { moment: goTime(moment), act: earliest.act };
}

const OBSERVED_SINCE = "2026-11-03T00:00:00Z";

const OBSERVATIONS_PAGE = 1000;

const Observation = z.looseObject({
  issue: z.string(),
  field: z.string(),
  value: z.unknown(),
  observed_at: z.string(),
});
type Observation = z.infer<typeof Observation>;

const ObservationsPage = z.looseObject({
  items: z.array(Observation),
  total: z.number().int().nonnegative(),
});

function windowEnd(at: string): string {
  return goTime(instantOf(at, "the case's time") + 1000n);
}

async function observed(
  present: PresentRead,
  project: string,
  { field, issue, from, to }: { field: string; issue?: string; from: string; to: string }
): Promise<Observation[]> {
  const rows: Observation[] = [];
  for (;;) {
    const offset = rows.length;
    const route = cliRoute(["api", "v2", "projects", project, "legion", "observations"], {
      from,
      to,
      ...(issue === undefined ? {} : { issue }),
      field,
      limit: OBSERVATIONS_PAGE,
      offset,
    });
    const page = await presentBody(
      present,
      route,
      ObservationsPage,
      "answered no page of observations"
    );
    rows.push(...page.items);
    if (rows.length >= page.total) return rows;
    if (page.items.length === 0)
      throw new PresentReadFailure(
        route,
        `answered no rows at offset ${offset}, short of its total of ${page.total}`
      );
  }
}

function newestByIssue(rows: readonly Observation[]): Map<string, unknown> {
  return new Map(rows.map((row): [string, unknown] => [row.issue, row.value]));
}

export type RecordedTree = {
  readonly root: string;
  readonly members: ReadonlyMap<string, string | undefined>;
};

export async function recordedTree(
  owner: string,
  at: string,
  present: PresentRead
): Promise<RecordedTree> {
  const project = projectOf(owner);
  const bounds = { from: OBSERVED_SINCE, to: windowEnd(at) };
  const trees = newestByIssue(await observed(present, project, { field: "tree", ...bounds }));
  const root = trees.get(owner);
  if (typeof root !== "string")
    throw new CatchUpRefusal(
      `the daemon recorded no tree of the owner's issue ${owner} at the moment ${at}${root === null ? ": its newest tree then is null, so the issue had left the daemon's state" : ""}`
    );
  if (trees.get(root) !== root)
    throw new CatchUpRefusal(
      `the daemon recorded no tree of ${root}, the root of ${owner}'s tree, as itself at the moment ${at}, so the record would hold no root`
    );
  const others = [...trees]
    .filter(([key, tree]) => tree === root && key !== root)
    .map(([key]) => key)
    .sort((a, b) => a.localeCompare(b, "en", { numeric: true }));
  const members = new Map<string, string | undefined>();
  for (const key of [root, ...others]) {
    const rows = await observed(present, project, { field: "phase", issue: key, ...bounds });
    const phase = newestByIssue(rows).get(key);
    members.set(key, typeof phase === "string" ? phase : undefined);
  }
  return { root, members };
}

function catchUpGates(gates: unknown): WorldGate[] {
  if (gates === undefined) throw new CatchUpRefusal("the catch-up's card holds no gates");
  const entries = WorldGate.array().safeParse(gates);
  if (!entries.success)
    throw new CatchUpRefusal(
      `the catch-up's gates have a form the stage does not read: ${JSON.stringify(gates)}`
    );
  return entries.data;
}

const RESTING_CLAUSE = "; resting on the approval of ";

export function readCatchUpCard(card: string): {
  summary: string | undefined;
  generation: number;
  gates: WorldGate[];
} {
  const read = readInboundCard(card);
  const catchUp = memberOf(read?.structured, "catch_up");
  const generation = memberOf(catchUp, "generation");
  if (typeof generation !== "number" || !Number.isSafeInteger(generation) || generation < 1)
    throw new CatchUpRefusal("the catch-up's card names no generation the stage reads");
  for (const member of ["handed_over", "carried"]) {
    const stated = memberOf(catchUp, member);
    if (stated !== undefined && stated !== false)
      throw new CatchUpRefusal(
        `the catch-up's card states ${member} ${JSON.stringify(stated)}: a hand-over, which the head daemon states from its record of the hand-over (ArchitectCarried) and the world does not seed`
      );
  }
  const reason = memberOf(read?.structured, "reason");
  if (typeof reason === "string" && reason.includes(RESTING_CLAUSE))
    throw new CatchUpRefusal(
      "the catch-up's reason names a root resting on the approval of an issue the owner owns, a rule of the daemon before the obsolete-holds migration that the head daemon does not have, and the world seeds no other root"
    );
  return { summary: read?.summary, generation, gates: catchUpGates(memberOf(catchUp, "gates")) };
}

type EntryTime = { at: string; instant: bigint };

type ToolCall = EntryTime & { name: string | undefined; args: unknown };

const RESTING_ROOT_NOTICE = "resting-root on ";

const DAEMON_SENDER = "agent";

async function sessionMarks(
  session: AsyncIterable<string>,
  owner: string,
  at: string
): Promise<{
  catchUp: (EntryTime & { card: string }) | undefined;
  calls: ToolCall[];
  resting: (EntryTime & { summary: string })[];
}> {
  const cut = instantOf(at, "the case's time");
  const summary = `catch-up on ${owner}`;
  let catchUp: (EntryTime & { card: string }) | undefined;
  let calls: ToolCall[] = [];
  const resting: (EntryTime & { summary: string })[] = [];
  for await (const { entry, ...time } of entriesUpTo(session, cut, (entryTime) =>
    instantOf(entryTime, "a session entry's time")
  )) {
    if (entry.type === "custom_message" && entry.customType === "envoy-message") {
      const content = TextContent.safeParse(entry.content);
      const card = content.success ? contentText(content.data) : undefined;
      const read = card === undefined ? undefined : readInboundCard(card);
      if (card === undefined || read?.from !== DAEMON_SENDER) continue;
      if (read.summary === summary && (catchUp === undefined || time.instant >= catchUp.instant)) {
        catchUp = { ...time, card };
        calls = calls.filter((call) => call.instant > time.instant);
      } else if (read.summary?.startsWith(RESTING_ROOT_NOTICE))
        resting.push({ ...time, summary: read.summary });
    } else if (entry.type === "message" && entry.message?.role === "assistant") {
      for (const part of entry.message.content ?? []) {
        if (part.type !== "toolCall") continue;
        calls.push({ ...time, name: part.name, args: part.arguments });
      }
    } else if (entry.type === "message")
      for (const command of toolCommands(entry.message)) calls.push({ ...time, ...command });
  }
  return { catchUp, calls, resting };
}

const LAUNCH_STATES: ReadonlySet<string> = new Set<LegionClaimState>([
  "launch_uncertain",
  "launching",
  "shim_connected",
  "registered",
  "ready",
]);

function newLaunch(rows: readonly Observation[]): Observation | undefined {
  let settled = false;
  for (const row of rows) {
    const state = typeof row.value === "string" ? row.value : undefined;
    if (state === undefined || !LAUNCH_STATES.has(state)) settled = true;
    else if (state !== "ready" || settled) return row;
  }
  return undefined;
}

function recordedGates(entries: readonly WorldGate[], owner: string, root: string): WorldGate[] {
  if (owner !== root && entries.length > 0)
    throw new CatchUpRefusal(
      `the catch-up of ${owner}, an issue under ${root}, states gates, which a child's catch-up never does`
    );
  for (const entry of entries) {
    const fault = gateFault(entry);
    if (fault !== undefined) throw new CatchUpRefusal(fault);
  }
  return [...entries];
}

const AsOfIssue = z.looseObject({
  title: z.string().min(1),
  status: z.string().min(1),
  parent: z.string().min(1).nullish(),
});

export function issueRead(key: string): string {
  return cliRoute(["api", "v1", "issues", key]);
}

function memberIssue(
  key: string,
  phase: string | undefined,
  root: string,
  at: string,
  captured: readonly CapturedRead[]
): Omit<WorldIssue, "phase"> & { phase: string | undefined } {
  const route = issueRead(key);
  const read = captured.find((each) => each.path === route);
  const issue = AsOfIssue.safeParse(capturedBody(read));
  if (!issue.success)
    throw new CatchUpRefusal(
      `Dispatch's read of ${key}, an issue of the tree of ${root}, at the moment ${at} ${read === undefined ? "is not captured" : read.status === 200 ? "holds no issue" : `answered ${read.status}`}`
    );
  const { title, status, parent } = issue.data;
  return { key, title, parent: parent ?? null, tree: root, status, phase };
}

const IssueChild = z.looseObject({
  key: z.string().min(1),
  status: z.string().min(1),
  subtree_total: z.number().int().nonnegative(),
});

const WalkedIssue = z.looseObject({ status: z.string().min(1), children: z.array(IssueChild) });

const OUT_OF_WORKFLOW: ReadonlySet<string> = new Set(["triage", "icebox", "backlog", "done"]);

async function treeAt(key: string, at: string, present: PresentRead): Promise<unknown> {
  const rows = await observed(present, projectOf(key), {
    field: "tree",
    issue: key,
    from: OBSERVED_SINCE,
    to: windowEnd(at),
  });
  return newestByIssue(rows).get(key);
}

const EVENT_PAGE = 200;

function eventsRead(key: string, after: number): string {
  return cliRoute(["api", "v1", "issues", key, "events"], { after, limit: EVENT_PAGE });
}

const LoggedEvent = z.looseObject({
  seq: z.number().int().nonnegative(),
  type: z.string(),
  created_at: z.string(),
  payload: z.unknown(),
});

const ChildRemoved = z.looseObject({ child_key: z.string().min(1) });

type Departure = { child: string; from: string; at: string };

type LogPage = { key: string; after: number };

function childrenThatLeft(
  { key, after }: LogPage,
  read: CapturedRead | undefined,
  at: string
): { left: Departure[]; next?: number } {
  const unknownRest =
    "so whether an issue that left it rests on the approval of an issue the owner owns is unknown";
  const page = LoggedEvent.array().safeParse(capturedBody(read));
  if (!page.success)
    throw new CatchUpRefusal(
      `Dispatch's event log of ${key} at the moment ${at} ${read === undefined ? "is not captured" : read.status === 200 ? "holds no list of events" : `answered ${read.status}`}, ${unknownRest}`
    );
  const left: Departure[] = [];
  for (const event of page.data) {
    if (event.type !== "child.removed") continue;
    const removed = ChildRemoved.safeParse(event.payload);
    if (!removed.success)
      throw new CatchUpRefusal(
        `event ${event.seq} of ${key}'s log at the moment ${at}, a child.removed, names no child, ${unknownRest}`
      );
    left.push({ child: removed.data.child_key, from: key, at: event.created_at });
  }
  const last = page.data.at(-1);
  if (page.data.length < EVENT_PAGE || last === undefined) return { left };
  if (last.seq <= after)
    throw new CatchUpRefusal(
      `Dispatch's event log of ${key} at the moment ${at} answered a full page after event ${after} whose last event is ${last.seq}, which does not advance the log, ${unknownRest}`
    );
  return { left, next: last.seq };
}

async function noRestingRoot(
  { live, members }: { live: readonly string[]; members: ReadonlySet<string> },
  at: string,
  captured: readonly CapturedRead[],
  { present, atCut }: { present: PresentRead; atCut: CutRead }
): Promise<void> {
  const issueAt = (key: string, read: CapturedRead | undefined) => {
    const issue = WalkedIssue.safeParse(capturedBody(read));
    if (issue.success) return issue.data;
    throw new CatchUpRefusal(
      `Dispatch's read of ${key} at the moment ${at} ${read === undefined ? "is not captured" : read.status === 200 ? "holds no issue with its status and children" : `answered ${read.status}`}, so whether a root rests on the approval of an issue the owner owns is unknown`
    );
  };
  const canRest = async (key: string, status: string, how: string, seeds: string) => {
    if (members.has(key) || OUT_OF_WORKFLOW.has(status)) return;
    const tree = await treeAt(key, at, present);
    if (typeof tree === "string" && tree !== key) return;
    throw new CatchUpRefusal(
      `${key}, ${how}, is no member of the owner's recorded tree, stands ${status} at the moment ${at} and ${tree === key ? "is the root of its own tree in the daemon's record then" : "the daemon records no tree of it then"}, so it can be a root resting on the approval of an issue the owner owns${seeds}`
    );
  };
  const reached = new Set(live);
  let issues: { key: string; left?: Departure }[] = live.map((key) => ({ key }));
  let logs: LogPage[] = live.map((key) => ({ key, after: 0 }));
  while (logs.length > 0) {
    const { answers } = await atCut(
      [
        ...issues.filter(({ key }) => !members.has(key)).map(({ key }) => issueRead(key)),
        ...logs.map((page) => eventsRead(page.key, page.after)),
      ],
      at
    );
    const next: { issues: typeof issues; logs: LogPage[] } = { issues: [], logs: [] };
    const reach = (key: string, read: boolean, left?: Departure) => {
      reached.add(key);
      if (read) next.issues.push(left === undefined ? { key } : { key, left });
      next.logs.push({ key, after: 0 });
    };
    for (const { key, left } of issues) {
      const route = issueRead(key);
      const issue = issueAt(
        key,
        (members.has(key) ? captured : answers).find((each) => each.path === route)
      );
      if (left !== undefined)
        await canRest(
          key,
          issue.status,
          `which left ${left.from} in Dispatch at ${left.at}`,
          ": a root that came to rest while under that issue rests there for its generation wherever it moves (the daemon's rests_on), and the world does not seed it"
        );
      for (const child of issue.children) {
        if (reached.has(child.key)) continue;
        await canRest(
          child.key,
          child.status,
          `under ${key} in Dispatch`,
          ", which the world does not seed"
        );
        reach(child.key, child.subtree_total > 1);
      }
    }
    for (const page of logs) {
      const route = eventsRead(page.key, page.after);
      const { left, next: after } = childrenThatLeft(
        page,
        answers.find((each) => each.path === route),
        at
      );
      for (const departure of left)
        if (!reached.has(departure.child)) reach(departure.child, true, departure);
      if (after !== undefined) next.logs.push({ key: page.key, after });
    }
    issues = next.issues;
    logs = next.logs;
  }
}

export async function catchUpRecord(
  { id, owner, at }: { id: string; owner: string; at: string },
  tree: RecordedTree,
  captured: readonly CapturedRead[],
  session: AsyncIterable<string>,
  { present, atCut }: { present: PresentRead; atCut: CutRead }
): Promise<CatchUpRecord> {
  const { root } = tree;
  const members = [...tree.members].map(([key, phase]) =>
    memberIssue(key, phase, root, at, captured)
  );
  const owned = ownedKeys(owner, root, members);
  const issues: CatchUpRecord["issues"] = [];
  for (const issue of members) {
    if (!owned.has(issue.key)) continue;
    if (issue.phase === undefined)
      throw new CatchUpRefusal(
        `case ${id}: the daemon recorded no phase of ${issue.key} at the moment ${at}`
      );
    if (
      UNREPRESENTED_PHASES.has(issue.phase) ||
      !LEGION_PHASES.some((phase) => phase === issue.phase)
    )
      throw new CatchUpRefusal(
        `case ${id}: issue ${issue.key} has observed phase ${JSON.stringify(issue.phase)}: the head daemon cannot represent that phase`
      );
    const unseeded = UNSEEDED_PHASES.get(issue.phase);
    if (unseeded !== undefined)
      throw new CatchUpRefusal(
        `case ${id}: issue ${issue.key} has observed phase ${JSON.stringify(issue.phase)}: ${unseeded}`
      );
    issues.push({ ...issue, phase: issue.phase });
  }
  const marks = await sessionMarks(session, owner, at);
  const last = marks.catchUp;
  if (last === undefined)
    throw new CatchUpRefusal(
      `the session holds no catch-up before the moment: no envoy-message entry at or before ${at} is a catch-up on ${owner}`
    );
  const card = readCatchUpCard(last.card);
  const claims = await observed(present, projectOf(owner), {
    field: "claim.architect",
    issue: owner,
    from: last.at,
    to: windowEnd(at),
  });
  const launch = newLaunch(
    claims.filter((row) => instantOf(row.observed_at, "an observation's time") > last.instant)
  );
  if (launch !== undefined)
    throw new CatchUpRefusal(
      `a new launch of the owner between its last catch-up and the moment: the daemon recorded ${owner}'s claim.architect ${String(launch.value)} at ${launch.observed_at}, after the catch-up of ${last.at}`
    );
  for (const call of marks.calls) {
    if (call.instant <= last.instant) continue;
    const form = registerGateForm(call.name, call.args);
    if (form !== undefined)
      throw new CatchUpRefusal(
        `the owner's own register_gate call between its last catch-up and the moment: the session called it at ${call.at} ${form}, after the catch-up of ${last.at} and by the moment ${at}`
      );
  }
  const resting = marks.resting.find((notice) => notice.instant > last.instant);
  if (resting !== undefined)
    throw new CatchUpRefusal(
      `a resting-root notice to the owner between its last catch-up and the moment: the session received ${resting.summary} at ${resting.at}, after the catch-up of ${last.at}, and the world seeds no root resting on an issue the owner owns`
    );
  const live = issues
    .filter(({ status, phase }) => !OUT_OF_WORKFLOW.has(status) && phase !== "done")
    .map(({ key }) => key);
  await noRestingRoot({ live, members: new Set(tree.members.keys()) }, at, captured, {
    present,
    atCut,
  });
  const gates = recordedGates(card.gates, owner, root);
  if (owner === root) await unchangedDocuments(root, gates, { last: last.at, at }, atCut);
  return { issues, gates, generation: card.generation };
}
