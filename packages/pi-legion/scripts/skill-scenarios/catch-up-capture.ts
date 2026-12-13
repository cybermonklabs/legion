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
import { isDeepStrictEqual } from "node:util";
import { issueProject } from "@legion/contracts";
import { LEGION_PHASES, type LegionClaimState } from "@legion/contracts/legion-api";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import { z } from "zod";
import type { DispatchCapture, PresentAnswer } from "./dispatch-capture";
import { goTime } from "./dispatch-replay";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { capturedBody, cliRoute } from "./planning-capture";
import { parseInstant } from "./production-dispatch";
import type { CaseAct, CatchUpRecord } from "./rebuild-case";
import { WorldGate, type WorldIssue } from "./scored-runs-contracts";
import { contentText, entriesUpTo, TextContent } from "./transcript";

/** Why the catch-up of a case cannot be written from the record as of its moment: the stage
 * records the reason in `rebuild.jsonl` and refuses the case (rebuild.ts). */
export class CatchUpRefusal extends Error {}

/** A read of production Dispatch's present, at no cut, by its route (rebuild.ts
 * RebuildDependencies `present`). */
export type PresentRead = (route: string) => Promise<PresentAnswer>;

/** Reads at the cut `cut`, as the stage's capture makes them (rebuild.ts RebuildDependencies
 * `dispatch`). */
export type CutRead = (paths: readonly string[], cut: string) => Promise<DispatchCapture>;

/** The body of `answer`, Dispatch's answer of `route`, where it answered 200; any other answer
 * stops the stage, naming the read. */
function answeredBody(route: string, answer: PresentAnswer): string {
  if (answer.status !== 200) throw new Error(`Dispatch GET ${route} answered ${answer.status}`);
  return answer.body;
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
 * version (model.Version `created_at`). */
const VersionWritten = z.looseObject({ created_at: z.string() });

/**
 * The moment of a catch-up case whose acts are `acts`: the last microsecond before the earliest of
 * them was written, as a cut (`goTime`, at most six fractional digits), with that act. An act's
 * time is its version's `created_at`, read in the present (`GET
 * /api/v1/issues/{key}/artifacts/{slug}/versions/{number}`, a route that keeps no history), and
 * Dispatch stores microseconds, so the moment is 1 µs before it. A version Dispatch does not
 * answer 200 with its time stops the stage, naming the read: the case names an act that is none.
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
    const written = VersionWritten.safeParse(parsedJson(answeredBody(route, await present(route))));
    if (!written.success)
      throw new Error(`Dispatch GET ${route} answered no created_at, so the act's time is unknown`);
    const writtenAt = written.data.created_at;
    const instant = instantOf(writtenAt, `the created_at of ${route}`);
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
 * read until they hold the answer's `total`.
 */
async function observed(
  present: PresentRead,
  project: string,
  { field, issue, from, to }: { field: string; issue?: string; from: string; to: string }
): Promise<Observation[]> {
  const rows: Observation[] = [];
  for (;;) {
    const route = cliRoute(["api", "v2", "projects", project, "legion", "observations"], {
      from,
      to,
      ...(issue === undefined ? {} : { issue }),
      field,
      limit: OBSERVATIONS_PAGE,
      offset: rows.length,
    });
    const page = ObservationsPage.safeParse(parsedJson(answeredBody(route, await present(route))));
    if (!page.success) throw new Error(`Dispatch GET ${route} answered no page of observations`);
    rows.push(...page.data.items);
    if (page.data.items.length === 0 || rows.length >= page.data.total) return rows;
  }
}

/** The newest value of each issue among `rows`, which the route answers oldest first. */
function newestByIssue(rows: readonly Observation[]): Map<string, unknown> {
  return new Map(rows.map((row): [string, unknown] => [row.issue, row.value]));
}

/** The owner's recorded tree and each member's observed phase, including an empty phase.
 * Phase requirements are checked after the issue reads identify the owner's descendants. */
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

/** The member `key` of `value`, where `value` is an object. */
function memberOf(value: unknown, key: string): unknown {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? Reflect.get(value, key)
    : undefined;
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

/**
 * What the stage reads of `card`, the Envoy card of a catch-up as the session holds it, decoded by
 * the card's own reader (envoy-client's readInboundCard, beside renderInbound, which wrote it): its
 * summary, its catch-up's generation and the entries of its catch-up's gates (catchUpGates). A card
 * whose generation is no positive whole number, or whose gates the stage does not read, is refused
 * (CatchUpRefusal).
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
  return { summary: read?.summary, generation, gates: catchUpGates(memberOf(catchUp, "gates")) };
}

/** The `legion` tool's arguments, as far as a `register_gate` call names its op
 * (packages/pi-legion/src/tools.ts). */
const RegisterGateCall = z.looseObject({ op: z.literal("register_gate") });

/** A `write` call's arguments, as far as a write to a tool's `xd://` device names them: the
 * device's path, and the tool's arguments as JSON text. */
const DeviceWrite = z.looseObject({ path: z.string(), content: z.string() });

/** An `eval` call's arguments, as far as the stage reads its code. */
const EvalCode = z.looseObject({ code: z.string() });

/**
 * How the session's call of the tool `name` with `args` calls the `legion` tool's
 * `register_gate`, in words, or undefined where it does not: the tool by its name; a write to its
 * device, whose path, trimmed, is `xd://legion` and whose content is JSON naming the op; or eval
 * code that calls `tool.legion(` and names the op. A session calls a tool in each of these forms,
 * and the daemon's reader of a session's transcript reads each as a call of the tool
 * (internal/daemon's approved_version_news_transcript_test.go sessionsToolCall).
 */
function registerGateForm(name: string | undefined, args: unknown): string | undefined {
  switch (name) {
    case "legion":
      return RegisterGateCall.safeParse(args).success ? "through the legion tool" : undefined;
    case "write": {
      const write = DeviceWrite.safeParse(args);
      if (!write.success || write.data.path.trim() !== "xd://legion") return undefined;
      return RegisterGateCall.safeParse(parsedJson(write.data.content)).success
        ? "through a write to xd://legion"
        : undefined;
    }
    case "eval": {
      const code = EvalCode.safeParse(args);
      if (!code.success || !code.data.code.includes("tool.legion(")) return undefined;
      return code.data.code.includes("register_gate")
        ? "in eval code that calls tool.legion"
        : undefined;
    }
    default:
      return undefined;
  }
}

/** A time a session entry names: as it is written, and in nanoseconds. */
type EntryTime = { at: string; instant: bigint };

/**
 * What `session`, the case's transcript one line at a time, shows of `owner` up to `at`, walked as
 * transcript.ts entriesUpTo walks it (each line parsed, each entry after `at` passed over), as
 * rebuild.ts readTask walks it too: the newest `envoy-message` entry whose card's summary is
 * `catch-up on <owner>`, with the entry's time and the card, its content's text (transcript.ts
 * contentText); and the time and form (registerGateForm) of each `register_gate` call the
 * session's assistant made.
 */
async function sessionMarks(
  session: AsyncIterable<string>,
  owner: string,
  at: string
): Promise<{
  catchUp: (EntryTime & { card: string }) | undefined;
  registerGates: (EntryTime & { form: string })[];
}> {
  const cut = instantOf(at, "the case's time");
  const summary = `catch-up on ${owner}`;
  let catchUp: (EntryTime & { card: string }) | undefined;
  const registerGates: (EntryTime & { form: string })[] = [];
  for await (const { entry, ...time } of entriesUpTo(session, cut, (entryTime) =>
    instantOf(entryTime, "a session entry's time")
  )) {
    if (entry.type === "custom_message" && entry.customType === "envoy-message") {
      const content = TextContent.safeParse(entry.content);
      const card = content.success ? contentText(content.data) : undefined;
      if (
        card !== undefined &&
        readInboundCard(card)?.summary === summary &&
        (catchUp === undefined || time.instant >= catchUp.instant)
      )
        catchUp = { ...time, card };
    } else if (entry.type === "message" && entry.message?.role === "assistant") {
      for (const part of entry.message.content ?? []) {
        if (part.type !== "toolCall") continue;
        const form = registerGateForm(part.name, part.arguments);
        if (form !== undefined) registerGates.push({ ...time, form });
      }
    }
  }
  return { catchUp, registerGates };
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

/** A documents list at a cut (`GET /api/v1/issues/{key}/artifacts`) as far as the gate check
 * reads it: each document's id, whether it is its issue's spec (`primary`), and its approval at
 * the cut (model.Artifact and model.ArtifactApproval): its state, its latest version and the
 * version a person approved. */
const DocumentsAtCut = z.array(
  z.looseObject({
    id: z.string(),
    primary: z.boolean().optional(),
    approval: z
      .looseObject({
        state: z.string(),
        latest_version: z.number().int(),
        version: z.number().int().nullish(),
      })
      .nullish(),
  })
);

/** A document's approval at a cut as the gate check compares it, or null where its list gives
 * none. Each version and review of a gated document moves the root's gate rows (workflow/gate.go
 * dispatchArtifact, classify.ApplyGateFact), and those of the ancestor's document a step's basis
 * rests on can open or end that step (workflow/gate_basis.go basisArtifact), so a change of any
 * of the three is one the catch-up at T does not show. */
type DocumentApproval = { state: string; approved: number | null; latest: number } | null;

/** The documents lists at a cut as the gate check reads them: each document's approval by its
 * id, and the id of the root's spec. */
type DocumentsAt = { approvals: ReadonlyMap<string, DocumentApproval>; spec: string | undefined };

/**
 * The documents the lists of `root` and of each issue of `keys` hold at `cut`, read in one capture
 * at that cut, and the root's spec then, its `primary` document. A root's list Dispatch does not
 * answer 200 refuses the case, since its spec then is unknown. Any other list that answers none
 * holds no document here, and a gated document that no list holds refuses the case
 * (unchangedDocuments).
 */
async function documentsAt(
  root: string,
  keys: readonly string[],
  cut: string,
  atCut: CutRead
): Promise<DocumentsAt> {
  const lists = [...new Set([root, ...keys])].map((key) => ({
    key,
    route: cliRoute(["api", "v1", "issues", key, "artifacts"]),
  }));
  const { answers } = await atCut(
    lists.map(({ route }) => route),
    cut
  );
  const approvals = new Map<string, DocumentApproval>();
  let spec: string | undefined;
  for (const { key, route } of lists) {
    const read = answers.find((each) => each.path === route);
    const documents = DocumentsAtCut.safeParse(capturedBody(read));
    if (!documents.success) {
      if (key !== root) continue;
      throw new CatchUpRefusal(
        `Dispatch's documents list of the root ${root} at ${cut} ${read === undefined ? "is not captured" : `answered ${read.status} with no list it reads`}, so its spec then is unknown`
      );
    }
    for (const { id, primary, approval } of documents.data) {
      approvals.set(
        id,
        approval == null
          ? null
          : {
              state: approval.state,
              approved: approval.version ?? null,
              latest: approval.latest_version,
            }
      );
      if (key === root && primary === true) spec = id;
    }
  }
  return { approvals, spec };
}

/** `approval` in words. */
function approvalText(approval: DocumentApproval): string {
  if (approval === null) return "no approval";
  const approved =
    approval.approved === null ? "no version approved" : `version ${approval.approved} approved`;
  return `${approval.state}, ${approved}, latest version ${approval.latest}`;
}

/**
 * Refuses the case where a document the root's gate rows follow changed between `last`, the time
 * of the owner's last catch-up, and `at`, the moment (DocumentApproval): the root's spec at
 * either time; the document of each registered entry of `gates`, criteria and spec alike; and the
 * ancestor's document each entry's basis rests on. Each is looked up on the documents lists of
 * the root, of `members`, the issues of the recorded tree, and of each basis's issue
 * (documentsAt); one that no list holds at either time refuses the case too, since its change is
 * unknown.
 */
async function unchangedDocuments(
  root: string,
  members: readonly string[],
  gates: readonly WorldGate[],
  { last, at }: { last: string; at: string },
  atCut: CutRead
): Promise<void> {
  const bases = gates.flatMap(({ basis }) => (basis === undefined ? [] : [basis.issue]));
  const then = await documentsAt(root, [...members, ...bases], last, atCut);
  const now = await documentsAt(root, [...members, ...bases], at, atCut);
  // Each document by its id, under the first name it is given, which its refusal says.
  const gated = new Map<string, string>();
  const name = (id: string, what: string) => {
    if (!gated.has(id)) gated.set(id, what);
  };
  for (const spec of [then.spec, now.spec])
    if (spec !== undefined) name(spec, `the root's spec ${spec}`);
  for (const { step, unregistered, artifact, basis } of gates) {
    if (!unregistered && artifact !== undefined)
      name(artifact, `the ${step} step's document ${artifact}`);
    if (basis !== undefined)
      name(
        basis.artifact,
        `${basis.issue}'s document ${basis.artifact}, the basis of the ${step} step`
      );
  }
  for (const [id, what] of gated) {
    const was = then.approvals.get(id);
    const is = now.approvals.get(id);
    if (was === undefined || is === undefined)
      throw new CatchUpRefusal(
        `${what} is in none of the documents lists the stage read at ${was === undefined ? last : at}, so whether it changed between the owner's last catch-up at ${last} and the moment ${at} is unknown`
      );
    if (!isDeepStrictEqual(was, is))
      throw new CatchUpRefusal(
        `a change of ${what} between the owner's last catch-up and the moment: ${approvalText(was)} at ${last}; ${approvalText(is)} at ${at}`
      );
  }
}

/** Keep every gate row the card states. Unregistered steps have no stored row; a registered
 * step needs its document and version, and a pending basis needs the request it waits on,
 * as record.Store.PutGate requires. The world's deployment steps follow the card's gated list. */
function recordedGates(entries: readonly WorldGate[], owner: string, root: string): WorldGate[] {
  if (owner !== root && entries.length > 0)
    throw new CatchUpRefusal(
      `the catch-up of ${owner}, an issue under ${root}, states gates, which a child's catch-up never does`
    );
  for (const entry of entries) {
    if (!entry.unregistered && (entry.artifact === undefined || entry.version === undefined))
      throw new CatchUpRefusal(
        `the catch-up's ${entry.step} gate is registered and names no document or no version`
      );
    if (entry.pending && entry.basis?.ask === undefined)
      throw new CatchUpRefusal(
        `the catch-up's ${entry.step} gate is pending but names no basis approval request`
      );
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
 * its title, status and parent (the root's parent null); a read that holds no issue refuses it. */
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
  return { key, title, parent: key === root ? null : (parent ?? null), tree: root, status, phase };
}

/**
 * The record of the catch-up the head's daemon writes for `owner` launched at `at`, a case's
 * moment (rebuild-case.ts CatchUpRecord), or its refusal (CatchUpRefusal), naming the reason:
 *
 * - each member of `tree` (recordedTree) at its phase, with its title, status and parent from
 *   `captured`, the stage's capture, which holds each member's issue read at `at`; a member whose
 *   read is absent or holds no issue refuses the case;
 * - the owner's last catch-up: the newest catch-up on `owner` in `session`, the case's transcript,
 *   at or before `at` (sessionMarks), whose entry's time is T; none refuses the case, and so does a
 *   card whose generation or gates the stage does not read (readCatchUpCard);
 * - a new launch of the owner, a change of the owner issue's `claim.architect` that Dispatch
 *   recorded in (T, `at`] and that starts a launch (newLaunch), refuses the case, since that launch's
 *   catch-up can state other values; so do the owner's own `register_gate` call in (T, `at`], in
 *   any form a session calls the tool by (registerGateForm), since no record shows a gate's
 *   registration, and, where the owner is the root, a change of a document the root's gate rows
 *   follow between T and `at` (unchangedDocuments);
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
  // TreeCatchUp lists the owner and record.Beneath(owner), not its root or siblings.
  const owned = new Set([owner]);
  for (;;) {
    const before = owned.size;
    for (const issue of members)
      if (issue.parent !== null && owned.has(issue.parent)) owned.add(issue.key);
    if (owned.size === before) break;
  }
  const issues: WorldIssue[] = [];
  for (const issue of members) {
    if (!owned.has(issue.key)) continue;
    if (issue.phase === undefined)
      throw new CatchUpRefusal(
        `case ${id}: the daemon recorded no phase of ${issue.key} at the moment ${at}`
      );
    // The API also names virtual states that issues_phase_check cannot store.
    if (
      issue.phase === "unrecorded" ||
      issue.phase === "integrating" ||
      !LEGION_PHASES.some((phase) => phase === issue.phase)
    )
      throw new CatchUpRefusal(
        `case ${id}: issue ${issue.key} has observed phase ${JSON.stringify(issue.phase)}: the head daemon cannot represent that phase`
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
  const registered = marks.registerGates.find((call) => call.instant > last.instant);
  if (registered !== undefined)
    throw new CatchUpRefusal(
      `the owner's own register_gate call between its last catch-up and the moment: the session called it at ${registered.at} ${registered.form}, after the catch-up of ${last.at} and by the moment ${at}`
    );
  const gates = recordedGates(card.gates, owner, root);
  // A child's catch-up states no gates (recordedGates), so no document change alters its record.
  if (owner === root)
    await unchangedDocuments(root, [...tree.members.keys()], gates, { last: last.at, at }, atCut);
  return { issues, gates, generation: card.generation };
}
