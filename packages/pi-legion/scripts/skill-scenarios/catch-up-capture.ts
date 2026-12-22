/**
 * The start of a catch-up case (rebuild.ts `rebuild`, for a planning world whose `task` is
 * `catch-up`): its moment, the last microsecond before the earliest act the case scores
 * (`caseMoment`); the owner's tree as the daemon recorded it at that moment (`recordedTree`), read
 * from Dispatch's record of the daemon's observations; and the record of the catch-up the head's
 * daemon writes for an owner of that tree launched then (`catchUpRecord`), whose gate and
 * generation come from the owner's own newest catch-up before the moment in the case's session
 * (`readCatchUpCard`). Every read goes through the stage's dependencies. Where the catch-up cannot
 * be written from the record as of the moment, the step that finds it refuses the case with its
 * reason (`CatchUpRefusal`).
 */
import { issueProject } from "@legion/contracts";
import { LEGION_PHASES, type LegionClaimState } from "@legion/contracts/legion-api";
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
import { contentText, entriesUpTo, TextContent } from "./transcript";

/** A read of production Dispatch's present, at no cut, by its route (rebuild.ts
 * RebuildDependencies `present`). */
export type PresentRead = (route: string) => Promise<PresentAnswer>;

/** A read of production Dispatch's present that stops the stage: one that failed, that Dispatch
 * did not answer 200, or whose answer the stage does not read whole. rebuild.ts records its route
 * and its reason. */
export class PresentReadFailure extends Error {
  constructor(
    readonly route: string,
    readonly reason: string
  ) {
    super(`Dispatch GET ${route} ${reason}`);
  }
}

/** The body of Dispatch's answer of `route` in the present as `schema` reads it, or the
 * PresentReadFailure of a read that failed, that Dispatch did not answer 200, or whose body
 * `schema` does not read, with `unread` as its reason. */
async function presentBody<T>(
  present: PresentRead,
  route: string,
  schema: z.ZodType<T>,
  unread: string
): Promise<T> {
  const answer = await present(route).catch((error: unknown) => {
    throw new PresentReadFailure(
      route,
      `failed: ${error instanceof Error ? error.message : String(error)}`
    );
  });
  if (answer.status !== 200) throw new PresentReadFailure(route, `answered ${answer.status}`);
  const body = schema.safeParse(parsedJson(answer.body));
  if (!body.success) throw new PresentReadFailure(route, unread);
  return body.data;
}

/** The nanoseconds since the epoch of `text`, an RFC 3339 time that `what` names. */
function instantOf(text: string, what: string): bigint {
  const instant = parseInstant(text);
  if (instant === undefined)
    throw new Error(`${what}, ${JSON.stringify(text)}, is no RFC 3339 time`);
  return instant;
}

/** The project of the issue `key`. */
function projectOf(key: string): string {
  const project = issueProject(key);
  if (project === undefined) throw new Error(`${key} names no project`);
  return project;
}

// The moment.

/** An act of a case (rebuild-case.ts CaseAct) with the time Dispatch wrote its version. */
export type ActWrite = CaseAct & { writtenAt: string };

/** A document version's JSON answer as far as the moment reads it: when Dispatch created the
 * version (model.Version `created_at`), with that time in nanoseconds. The time is read here, so
 * an answer that holds none the stage can read is a read the stage does not take whole
 * (PresentReadFailure) rather than an error of its own. */
const VersionWritten = z.looseObject({ created_at: z.string() }).transform((version, context) => {
  const instant = parseInstant(version.created_at);
  if (instant !== undefined) return { ...version, instant };
  context.addIssue({ code: "custom", path: ["created_at"], message: "not an RFC 3339 time" });
  return z.NEVER;
});

/**
 * The moment of a catch-up case whose acts are `acts`: the last microsecond before the earliest of
 * them was written, as a cut (`goTime`, at most six fractional digits), with that act. An act's
 * time is its version's `created_at`, read in the present (`GET
 * /api/v1/issues/{key}/artifacts/{slug}/versions/{number}`, a route that keeps no history), and
 * Dispatch stores microseconds, so the moment is 1 µs before it. A version Dispatch does not
 * answer 200 with its time stops the stage, naming the read (PresentReadFailure): the case names an
 * act that is none.
 */
export async function caseMoment(
  acts: readonly CaseAct[],
  present: PresentRead
): Promise<{ moment: string; act: ActWrite }> {
  let earliest: { act: ActWrite; instant: bigint } | undefined;
  for (const act of acts) {
    const route = cliRoute([
      "api",
      "v1",
      "issues",
      act.issue,
      "artifacts",
      act.document,
      "versions",
      String(act.version),
    ]);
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
  // The act's time rounded up to a microsecond, less one: the last cut before it.
  const moment = ((earliest.instant + 999n) / 1000n) * 1000n - 1000n;
  return { moment: goTime(moment), act: earliest.act };
}

// The daemon's record.

/** The first day of Dispatch's record of the daemon's observations (legion_observations), which
 * every case's moment comes after. */
const OBSERVED_SINCE = "2026-11-03T00:00:00Z";

/** The most rows the observations route answers in one page. */
const OBSERVATIONS_PAGE = 1000;

/** One change of a field of the daemon's state as Dispatch recorded it (legionObservationItem):
 * its issue, its field, its JSON value, null where the field left the daemon's state, and when
 * Dispatch recorded it. */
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

/** The end of the window that holds every row Dispatch recorded by `at`, a case's moment: `at`
 * and 1 µs, since Dispatch records microseconds and the window's end is exclusive. */
function windowEnd(at: string): string {
  return goTime(instantOf(at, "the case's time") + 1000n);
}

/**
 * Each change of `field` that Dispatch recorded of the daemon of `project` in [`from`, `to`), of
 * `issue` alone where it is given, oldest first: the pages of `GET
 * /api/v2/projects/{key}/legion/observations` in the present, since the route keeps no history,
 * read until they hold the answer's `total`. A page that holds no row before then stops the stage,
 * naming the read (PresentReadFailure), rather than answer short.
 */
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

/** The newest value of each issue among `rows`, which the route answers oldest first. */
function newestByIssue(rows: readonly Observation[]): Map<string, unknown> {
  return new Map(rows.map((row): [string, unknown] => [row.issue, row.value]));
}

/** The owner's recorded tree and each member's observed phase, including an empty phase.
 * Phase requirements are checked after the issue reads identify the issues the owner owns. */
export type RecordedTree = {
  readonly root: string;
  readonly members: ReadonlyMap<string, string | undefined>;
};

/** The owner's tree at `at`: newest tree observations at the moment, root first, then keys in
 * order. A missing or null owner tree, or a root not recorded as its own tree, refuses the case.
 * Phase observations are retained without interpreting an empty string as admitted. */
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

// The owner's last catch-up.

function catchUpGates(gates: unknown): WorldGate[] {
  if (gates === undefined) throw new CatchUpRefusal("the catch-up's card holds no gates");
  const entries = WorldGate.array().safeParse(gates);
  if (!entries.success)
    throw new CatchUpRefusal(
      `the catch-up's gates have a form the stage does not read: ${JSON.stringify(gates)}`
    );
  return entries.data;
}

/** The clause the catch-up reason of a daemon before the obsolete-holds migration (store migration
 * 20261222193340) held for each issue it listed whose approval other roots rested on (that
 * release's restingClause). The head daemon holds no root resting on an issue and states none, so
 * a case whose owner was told of one stands in a world the head daemon cannot represent. */
const RESTING_CLAUSE = "; resting on the approval of ";

/**
 * What the stage reads of `card`, the Envoy card of a catch-up as the session holds it, decoded by
 * the card's own reader (envoy-client's readInboundCard, beside renderInbound, which wrote it): its
 * summary, its catch-up's generation and the entries of its catch-up's gates (catchUpGates). A card
 * whose generation is no positive whole number, or whose gates the stage does not read, is refused
 * (CatchUpRefusal). So is one that states a hand-over (`handed_over` or `carried`), which the head
 * daemon reads from its record of the hand-over and the world does not seed, or whose reason names
 * roots resting on an issue the owner owns (RESTING_CLAUSE), which the head daemon cannot represent.
 */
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

/** A time a session entry names: as it is written, and in nanoseconds. */
type EntryTime = { at: string; instant: bigint };

/** A tool call of the session's assistant: its time, the tool's name and its arguments. */
type ToolCall = EntryTime & { name: string | undefined; args: unknown };

/** The summary's start of the notice a daemon before the obsolete-holds migration sent when a root's
 * rest on the approval of an issue changed (its noticeSummary of a `resting-root` notice, keyed by
 * that issue). The head daemon's store refuses that notice kind. */
const RESTING_ROOT_NOTICE = "resting-root on ";

/** The sender a card names for the daemon's notices (envoy-client's senderLabel): its role
 * publish names no source session, so the card names the envelope's source, `agent`. Any session
 * can send a card whose summary names a notice (inbound-card.ts structured); one that sends under
 * its session id names that id, and the stage passes its card over. */
const DAEMON_SENDER = "agent";

/**
 * What `session`, the case's transcript one line at a time, shows of `owner` up to `at`, walked as
 * transcript.ts entriesUpTo walks it (each line parsed, each entry after `at` passed over), as
 * rebuild.ts readTask walks it too: the newest `envoy-message` entry the daemon sent
 * (DAEMON_SENDER) whose card's summary is `catch-up on <owner>`, with the entry's time and the
 * card, its content's text (transcript.ts contentText); each tool call the session's assistant made
 * after that catch-up, or before any, in the transcript's order, which its caller reads for
 * `register_gate` (registerGateForm), which parses eval code, so only those are kept; and each
 * resting-root notice the daemon sent the session (RESTING_ROOT_NOTICE) with its card's summary and
 * time, whenever it came, which its caller times against the catch-up: the transcript's order of
 * two entries of one time decides nothing, and a notice is kept by its own time alone.
 */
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
    }
  }
  return { catchUp, calls, resting };
}

/**
 * The claim states (supervise.ClaimState, which Dispatch records as an issue's `claim.<role>`,
 * packages/envoy/internal/dispatch/legion/state.go) that a launch of the claim alone enters: a
 * launch a crashed daemon left unreconciled (`launch_uncertain`), a started process (`launching`),
 * its shim's hello (`shim_connected`), its agent's registration (`registered`) and its agent's
 * ready (`ready`), at which the daemon queues an architect's catch-up (record.CatchUp). Nothing but
 * a launch moves a claim into one of them: `ready` is entered from `registered` alone, and an agent
 * that says ready again keeps the state it is in (supervise's table.go, `ready` and `reready`).
 * `queued` launches nothing yet, and `working`, `idle`, `suspended`, `failed` and `retired` are
 * each entered without a launch.
 */
const LAUNCH_STATES: ReadonlySet<string> = new Set<LegionClaimState>([
  "launch_uncertain",
  "launching",
  "shim_connected",
  "registered",
  "ready",
]);

/**
 * The first row of `rows`, the changes of an owner's `claim.architect` Dispatch recorded after its
 * last catch-up, oldest first, that starts a new launch, or undefined. The launch that delivered
 * that catch-up had reached `ready` before it, since the daemon queues an architect's catch-up at
 * the claim's ready (workflow.QueueCatchUp, from claimReady), but Dispatch records the daemon's
 * state as it samples it, so its `ready` can be recorded after the catch-up. So a launch state
 * starts a new launch where it is one before `ready`, which that launch had passed, or where it is
 * `ready` after a state outside the launch states among `rows`, a claim that settled after the
 * catch-up and became ready again.
 */
function newLaunch(rows: readonly Observation[]): Observation | undefined {
  let settled = false;
  for (const row of rows) {
    const state = typeof row.value === "string" ? row.value : undefined;
    if (state === undefined || !LAUNCH_STATES.has(state)) settled = true;
    else if (state !== "ready" || settled) return row;
  }
  return undefined;
}

/** Keep every gate row the card states, each one a stored row can hold (rebuild-case.ts
 * gateFault); a child's catch-up states none. The world's deployment steps follow the card's gated
 * list. */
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

/** An issue read's members the record takes (the as-of issue read, `GET /api/v1/issues/{key}`). */
const AsOfIssue = z.looseObject({
  title: z.string().min(1),
  status: z.string().min(1),
  parent: z.string().min(1).nullish(),
});

/** The route of the capture's read of the issue `key`, a member of the owner's tree: rebuild.ts
 * adds it to the capture, and memberIssue finds the read by it. */
export function issueRead(key: string): string {
  return cliRoute(["api", "v1", "issues", key]);
}

/** The member `key` of the tree of `root`, at `phase`, as the capture's read of it at `at` gives
 * its title, status and parent; a read that holds no issue refuses it. */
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

/** A child of an issue as that issue's read at a cut lists it (model.IssueChild): its key, its
 * Dispatch status, and the count of the issues of its subtree, itself among them. */
const IssueChild = z.looseObject({
  key: z.string().min(1),
  status: z.string().min(1),
  subtree_total: z.number().int().nonnegative(),
});

/** An issue read at a cut as the walk reads it: its Dispatch status and its children. */
const WalkedIssue = z.looseObject({ status: z.string().min(1), children: z.array(IssueChild) });

/** The Dispatch statuses that take an issue out of the workflow (record.OutOfWorkflowStatuses).
 * Under a daemon before the obsolete-holds migration, a root held the ancestor's sign-off and
 * close, and its architect's catch-up named it, only while it was in the workflow (that release's
 * record.RestingRoots, through record.InWorkflow), so a root at one of these statuses rested on
 * nothing the catch-up at the moment would state. */
const OUT_OF_WORKFLOW: ReadonlySet<string> = new Set(["triage", "icebox", "backlog", "done"]);

/** The newest tree the daemon of the project of `key`, an issue of any project, recorded of it by
 * `at`, the moment (observed), or undefined where it recorded none. */
async function treeAt(key: string, at: string, present: PresentRead): Promise<unknown> {
  const rows = await observed(present, projectOf(key), {
    field: "tree",
    issue: key,
    from: OBSERVED_SINCE,
    to: windowEnd(at),
  });
  return newestByIssue(rows).get(key);
}

/** The most events one page of an issue's event log holds (Dispatch's maxEventPage). */
const EVENT_PAGE = 200;

/** The route of the page of `key`'s event log that holds its events after the event `after`,
 * oldest first. */
function eventsRead(key: string, after: number): string {
  return cliRoute(["api", "v1", "issues", key, "events"], { after, limit: EVENT_PAGE });
}

/** An event of an issue's log at a cut, as far as the walk reads it (model.Event): its place in
 * the log, its type, when Dispatch wrote it and its payload. */
const LoggedEvent = z.looseObject({
  seq: z.number().int().nonnegative(),
  type: z.string(),
  created_at: z.string(),
  payload: z.unknown(),
});

/** A child.removed event's payload: the issue that moved away from under the log's issue. */
const ChildRemoved = z.looseObject({ child_key: z.string().min(1) });

/** An issue that left another, as the other's log shows it: the child.removed event's child, the
 * issue it left and the event's time. */
type Departure = { child: string; from: string; at: string };

/** A page of an issue's event log the walk reads: the issue's key and the event it follows. */
type LogPage = { key: string; after: number };

/**
 * The issues that left the issue of `page`, as `read`, the capture's read of that page of its
 * event log at `at`, the moment, shows them: each child.removed event's child, the issue it left
 * and the event's time; and, where the page is full (EVENT_PAGE), the event its next page follows.
 * Dispatch writes that event on the old parent's log at each move of an issue (Dispatch's
 * api/issue_patch.go), and only that write and an issue's creation set a parent
 * (api/issue_route_writer_guard_test.go). A page that the capture lacks, that Dispatch does not
 * answer 200 or that holds no list of events, a child.removed event that names no child, and a
 * full page whose last event is no later than the one it follows, so that its next page would not
 * advance, refuse the case, since the issues that left are then unknown.
 */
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

/**
 * Refuses the case where a root other than the owner's own can rest at `at`, the moment, on the
 * approval of an issue the owner owns that the daemon holds in the workflow (`live`). A daemon
 * before the obsolete-holds migration (store migration 20261222193340) named the roots resting on
 * such an issue alone in its catch-up and held that issue's sign-off and close on them; the head
 * daemon has no such rule, and the world seeds no root but the owner's tree, so a case whose owner
 * may have worked under that rule is refused. A root's design gate registers its basis on an issue
 * of the root's own Dispatch `child_of` chain (the daemon's BASIS_NOT_ON_CHAIN), so such a root
 * was under the issue it rests on when it came to rest, and it rests there for its generation
 * wherever it moves after
 * (record/store_design_gates.go rests_on). A hand-over carries the rest to a member of that root's
 * tree (Store.GatesRestingOn reads the row a hand-over carried), and an issue joins a tree under
 * its Dispatch parent, an issue of that tree (admit's record under its parent's tree), so that
 * member was once under an issue that was once under the root.
 *
 * The walk reaches every issue that was under an issue it reaches at any time Dispatch's logs
 * hold: so every issue that was ever under a live owned issue, and every member of such a root's
 * tree, the one a hand-over carried the rest to among them. It starts at the live owned issues and
 * reads, at the moment, each issue it reaches: its children then, and each issue its event log
 * shows left it (childrenThatLeft). An issue that was under a reached issue at some time and is
 * not at the moment left, itself or with an issue above it then, an issue the walk reaches, whose
 * log holds that move, so the walk reaches it too. It reads issues of any project and Dispatch
 * status. `members`, the issues of the owner's recorded tree, are no root of another tree, but one
 * the owner does not own, a member under an issue outside the tree, can hold such a root under it.
 * Each round of the walk is one read at the cut of many paths (`atCut`, dispatch-capture.ts
 * captureDispatch, which trades one broker token for each call): the read of each issue the round
 * before reached whose children or status the walk needs, but a member's, which the capture holds
 * (`captured`); the first page of the event log of each issue the round before reached; and the
 * next page of each log whose page that round read was full.
 *
 * Each issue the walk reaches outside that tree refuses the case unless Dispatch's status of it at
 * the moment takes it out of the workflow (OUT_OF_WORKFLOW), or the daemon's newest tree of it
 * then names another issue (treeAt): an issue in another root's tree holds no gate row, since a
 * root's architect registers its gates on the root, a hand-over carries them to an issue that
 * becomes a root of its own (admit's carriedGate), and an issue that joins another tree leaves the
 * gates of its generation (workflow's moveIntoTree, through ClearGeneration), so no root of it
 * rests on an issue (rests_on names the issues a step's gate rests on). The walk still reads what
 * is under such an issue. Nothing else the record holds says whether an issue's gates rest on an
 * owned issue, since Dispatch's observations of the daemon
 * hold no gate row (state.go Observations) and the daemon of a root in another project than the
 * ancestor's tells that ancestor's architect nothing of the rest (workflow/gate_basis.go
 * ancestorInLiveTree), so a root of its own tree and an issue the daemon records no tree of refuse
 * it. The walk reads no time a rest began, so an issue that left at any time counts. A read of an
 * issue the walk needs that the capture lacks, that Dispatch does not answer 200 or that holds no
 * issue with its status and children refuses the case too, since the roots under it are unknown.
 */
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
  // Refuses the case for `key`, which the walk reached `how` and which stands `status` at the
  // moment, where it can be a root resting on an owned issue; `seeds` ends the refusal.
  const canRest = async (key: string, status: string, how: string, seeds: string) => {
    if (members.has(key) || OUT_OF_WORKFLOW.has(status)) return;
    const tree = await treeAt(key, at, present);
    if (typeof tree === "string" && tree !== key) return;
    throw new CatchUpRefusal(
      `${key}, ${how}, is no member of the owner's recorded tree, stands ${status} at the moment ${at} and ${tree === key ? "is the root of its own tree in the daemon's record then" : "the daemon records no tree of it then"}, so it can be a root resting on the approval of an issue the owner owns${seeds}`
    );
  };
  // The issues whose children or status the next round reads, each with the departure it was
  // reached by, whose status only its own read gives, and the pages of the logs that round reads.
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

/**
 * The record of the catch-up the head's daemon writes for `owner` launched at `at`, a case's
 * moment (rebuild-case.ts CatchUpRecord), or its refusal (CatchUpRefusal), naming the reason:
 *
 * - each issue `owner` owns: every member of `tree` (recordedTree) where the owner is its root,
 *   and else the owner and each member whose Dispatch parent chain reaches it (ownedKeys); each at
 *   its phase, with its title, status and parent from `captured`, the stage's capture, which holds
 *   each member's issue read at `at`. A member whose read is absent or holds no issue refuses the
 *   case, and so does an owned issue with no recorded phase, at a phase the head daemon cannot
 *   represent (UNREPRESENTED_PHASES, or none of its phases), or at a phase where its catch-up rests
 *   on a fact the world does not seed (UNSEEDED_PHASES);
 * - the owner's last catch-up: the newest catch-up on `owner` in `session`, the case's transcript,
 *   at or before `at` (sessionMarks), whose entry's time is T; none refuses the case, and so does a
 *   card the stage does not read or that states what the world does not seed (readCatchUpCard);
 * - a new launch of the owner, a change of the owner issue's `claim.architect` that Dispatch
 *   recorded in (T, `at`] and that starts a launch (newLaunch), refuses the case, since that launch's
 *   catch-up can state other values. So does the owner's own `register_gate` call in (T, `at`],
 *   since no record shows a gate's registration, in the forms registerGateForm reads: the `legion`
 *   tool called by its name; a `write` to `xd://legion`; and an eval cell that reaches the tool
 *   through `tool.legion`, `tool["legion"]`, `tool.legion?.()`, Python's `getattr(tool, "legion")`,
 *   a `legion` variable, a `tool` member no literal names or a `write` to `xd://legion`, and not
 *   through an alias, `Reflect.get`, a helper or built text (javascriptReaches, pythonReaches). So
 *   does a resting-root notice the session received after T, since the roots resting on an issue
 *   the owner owns changed; a root that can rest at `at` on an issue the owner owns that the daemon
 *   holds in the workflow, which no notice after T need show (noRestingRoot); and, where the owner
 *   is the root, a change of a document the root's gate rows follow between T and `at`, or an
 *   approval the card states of one that Dispatch does not show at `at` (unchangedDocuments);
 * - the gates (recordedGates) and the generation from that catch-up.
 */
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
  // The owned issues the daemon holds in the workflow (record.InWorkflow: at a status
  // OUT_OF_WORKFLOW does not hold and a phase other than done), on whose approval alone a daemon
  // before the obsolete-holds migration named the roots that rest (its TreeCatchUp asked
  // record.RestingRootsOn of its live issues). The head daemon names none; a case of such a
  // release whose owner may have worked under that rule is refused all the same.
  const live = issues
    .filter(({ status, phase }) => !OUT_OF_WORKFLOW.has(status) && phase !== "done")
    .map(({ key }) => key);
  await noRestingRoot({ live, members: new Set(tree.members.keys()) }, at, captured, {
    present,
    atCut,
  });
  const gates = recordedGates(card.gates, owner, root);
  // A child's catch-up states no gates (recordedGates), so no document change alters its record.
  if (owner === root) await unchangedDocuments(root, gates, { last: last.at, at }, atCut);
  return { issues, gates, generation: card.generation };
}
