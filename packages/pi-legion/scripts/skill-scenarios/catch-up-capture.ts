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
import { z } from "zod";
import type { DispatchCapture, PresentAnswer } from "./dispatch-capture";
import { goTime } from "./dispatch-replay";
import { parsedJson } from "./json-text";
import type { CapturedRead } from "./owner-cases-contracts";
import { cliRoute } from "./planning-capture";
import { parseInstant } from "./production-dispatch";
import type { CaseAct, CatchUpRecord } from "./rebuild-case";
import type { WorldIssue } from "./scored-runs-contracts";
import { SessionEntry } from "./transcript";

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

/** The owner's tree as the daemon recorded it at a case's moment: its root, and each member with
 * its phase then, the root first and the others in key order. */
export type RecordedTree = { readonly root: string; readonly members: ReadonlyMap<string, string> };

/**
 * The tree of `owner`, the owner's issue, as the daemon recorded it at `at`, a case's moment: its
 * root, the owner issue's newest `tree` value at or before `at`, and each member, an issue whose
 * newest `tree` value then is the root, with its newest `phase` value then. The newest value at or
 * before `at` is the newest row of the issue and field in [OBSERVED_SINCE, `at` + 1 µs). So an
 * issue whose tree moved to another root by `at`, or was written null (it left the daemon's state),
 * is no member, and neither is an issue the daemon recorded no tree of, whatever the case plans;
 * a change after `at` is not seen. It refuses the case (CatchUpRefusal) where the daemon recorded
 * no tree of the owner's issue then, or a null one; where the root's own newest tree then is not
 * the root, so the record would hold no root; and where a member has no phase then, or a null one.
 */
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
  const members = new Map<string, string>();
  for (const key of [root, ...others]) {
    const rows = await observed(present, project, { field: "phase", issue: key, ...bounds });
    const phase = newestByIssue(rows).get(key);
    if (typeof phase !== "string" || phase === "")
      throw new CatchUpRefusal(
        `the daemon recorded no phase of ${key}, an issue of the tree of ${root}, at the moment ${at}`
      );
    members.set(key, phase);
  }
  return { root, members };
}

// The owner's last catch-up.

/** A line of a card, its indentation and its text after it. */
type CardLine = { readonly indent: number; readonly text: string };

/** A line of a card that is a member, as `@toon-format/toon` writes one: its key, the header of an
 * array (`[N]`, and `{fields}` for a table), and its value after `: `, where it has them. */
const CARD_MEMBER = /^([A-Za-z_][\w.]*)(\[[^\]]*\](?:\{[^}]*\})?)?:(?: (.*))?$/;

/**
 * Each member of `card`, a Toon text, by its path of keys (`envoy.summary`), the first of each
 * path: its line's text and the lines under it, deeper than it, which are an array's rows or items
 * or an object's members. An object's members are read on; an array's lines, and a line that is no
 * member with the lines under it, are passed over.
 */
function cardMembers(card: string): Map<string, { text: string; under: CardLine[] }> {
  const lines: CardLine[] = card
    .split("\n")
    .filter((line) => line.trim() !== "")
    .map((line) => {
      const text = line.trimStart();
      return { indent: line.length - text.length, text };
    });
  const members = new Map<string, { text: string; under: CardLine[] }>();
  const open: { indent: number; key: string }[] = [];
  for (let index = 0; index < lines.length; index++) {
    const line = lines[index];
    if (line === undefined) break;
    while ((open.at(-1)?.indent ?? -1) >= line.indent) open.pop();
    let end = index + 1;
    while (end < lines.length && (lines[end]?.indent ?? 0) > line.indent) end++;
    const member = CARD_MEMBER.exec(line.text);
    const key = member?.[1];
    if (member === null || key === undefined) {
      index = end - 1;
      continue;
    }
    const path = [...open.map((each) => each.key), key].join(".");
    if (!members.has(path))
      members.set(path, { text: line.text, under: lines.slice(index + 1, end) });
    if (member[2] === undefined && member[3] === undefined) open.push({ indent: line.indent, key });
    else index = end - 1;
  }
  return members;
}

/** The escapes of a Toon string and the characters they stand for. */
const TOON_ESCAPES: Readonly<Record<string, string>> = {
  "\\": "\\",
  '"': '"',
  n: "\n",
  r: "\r",
  t: "\t",
};

/** A Toon primitive as `@toon-format/toon` writes one: a string in double quotes with its escapes,
 * `true`, `false`, `null`, a number, or a bare string; undefined for a quoted string it does not
 * read. */
function toonValue(token: string): string | number | boolean | null | undefined {
  if (token.startsWith('"')) {
    const quoted = /^"((?:[^"\\]|\\.)*)"$/.exec(token)?.[1];
    if (quoted === undefined) return undefined;
    let unread = false;
    const text = quoted.replace(/\\(.)/g, (_, escaped: string) => {
      const character = TOON_ESCAPES[escaped];
      if (character === undefined) unread = true;
      return character ?? "";
    });
    return unread ? undefined : text;
  }
  if (token === "true") return true;
  if (token === "false") return false;
  if (token === "null") return null;
  if (/^-?(?:0|[1-9]\d*)(?:\.\d+)?(?:[eE][+-]?\d+)?$/.test(token)) return Number(token);
  return token;
}

/** The tokens of a row of a Toon table, split at each comma outside a quoted string; undefined for
 * a row whose quote does not end. */
function rowTokens(text: string): string[] | undefined {
  const tokens: string[] = [];
  let token = "";
  let quoted = false;
  for (let index = 0; index < text.length; index++) {
    const character = text[index] ?? "";
    if (quoted && character === "\\") {
      token += character + (text[index + 1] ?? "");
      index++;
    } else if (!quoted && character === ",") {
      tokens.push(token);
      token = "";
    } else {
      if (character === '"') quoted = !quoted;
      token += character;
    }
  }
  if (quoted) return undefined;
  tokens.push(token);
  return tokens;
}

/** One design-gate step as a catch-up states it (record.CatchUpGate,
 * packages/daemon/internal/record/outbox.go), each field the daemon leaves out when empty absent;
 * a `basis`, an object, takes no table, so a table's entry holds none. */
const GateEntry = z.strictObject({
  step: z.string().min(1),
  gated: z.boolean(),
  unregistered: z.boolean().optional(),
  artifact: z.string().min(1).optional(),
  version: z.number().int().positive().optional(),
  approved: z.number().int().positive().optional(),
  open: z.boolean(),
  pending: z.boolean().optional(),
});
type GateEntry = z.infer<typeof GateEntry>;

/** The reason of a catch-up whose gate stands on a basis, an ancestor's approval or its open
 * approval request (record.CatchUpBasis), which a pending step waits on too. */
const ON_A_BASIS =
  "the catch-up's spec gate stands on a basis, an ancestor's approval or approval request, which the label's world does not plant";

/** A key `basis` in a line of a gate, as a member, a list item's member or a table's field. */
const BASIS_KEY = /(?:^|- |[{,])basis[[{:,}]/;

/**
 * The gate entries of `gates`, a card's `gates` member: `gates: []`, or a table,
 * `gates[N]{fields}:` with N rows of those fields, each one of record.CatchUpGate's. Any other
 * form is refused (CatchUpRefusal), never guessed: one that names a `basis` (a list form, whose
 * entry holds that object) as a gate on a basis, and any other as a form the stage does not read.
 */
function cardGates(gates: { text: string; under: CardLine[] } | undefined): GateEntry[] {
  if (gates === undefined) throw new CatchUpRefusal("the catch-up's card holds no gates");
  if (gates.text === "gates: []" && gates.under.length === 0) return [];
  const header = /^gates\[(\d+)\]\{([^}]*)\}:$/.exec(gates.text);
  if (header?.[1] !== undefined && header[2] !== undefined) {
    const fields = header[2].split(",");
    const entries = GateEntry.array().safeParse(
      gates.under.map((line) => {
        const values = rowTokens(line.text)?.map((token) => toonValue(token));
        return values?.length === fields.length && !values.includes(undefined)
          ? Object.fromEntries(fields.map((field, index) => [field, values[index]]))
          : undefined;
      })
    );
    if (entries.success && entries.data.length === Number(header[1])) return entries.data;
  }
  const lines = [gates.text, ...gates.under.map((line) => line.text)];
  if (lines.some((text) => BASIS_KEY.test(text))) throw new CatchUpRefusal(ON_A_BASIS);
  throw new CatchUpRefusal(
    `the catch-up's gates have a form the stage does not read: ${lines.join(" / ")}`
  );
}

/** The value of the scalar member `member` of a card, where it is one. */
function scalarOf(
  member: { text: string } | undefined
): string | number | boolean | null | undefined {
  const value = member === undefined ? undefined : CARD_MEMBER.exec(member.text)?.[3];
  return value === undefined ? undefined : toonValue(value);
}

/** The summary of `card`, an Envoy card (envoy-client's delivery.ts renderInbound), where it has
 * one: the daemon publishes an owner's catch-up under `catch-up on <issue>`. */
export function cardSummary(card: string): string | undefined {
  const summary = scalarOf(cardMembers(card).get("envoy.summary"));
  return typeof summary === "string" ? summary : undefined;
}

/**
 * What the stage reads of `card`, the Envoy card of a catch-up as the session holds it (Toon text,
 * envoy-client's delivery.ts renderInbound): its summary, its catch-up's generation and the entries
 * of its catch-up's gates (cardGates). A card whose generation is no positive whole number, or
 * whose gates have a form the stage does not read, is refused (CatchUpRefusal).
 */
export function readCatchUpCard(card: string): {
  summary: string | undefined;
  generation: number;
  gates: GateEntry[];
} {
  const members = cardMembers(card);
  const generation = scalarOf(members.get("envoy.message.catch_up.generation"));
  if (typeof generation !== "number" || !Number.isSafeInteger(generation) || generation < 1)
    throw new CatchUpRefusal("the catch-up's card names no generation the stage reads");
  return {
    summary: cardSummary(card),
    generation,
    gates: cardGates(members.get("envoy.message.catch_up.gates")),
  };
}

/** A session entry's content as text: a string, or its text parts joined by line breaks. */
const EntryText = z.union([
  z.string(),
  z
    .array(z.looseObject({ type: z.literal("text"), text: z.string() }))
    .transform((parts) => parts.map((part) => part.text).join("\n")),
]);

/** The `legion` tool's arguments, as far as a `register_gate` call names its op
 * (packages/pi-legion/src/tools.ts). */
const RegisterGateCall = z.looseObject({ op: z.literal("register_gate") });

/** A time a session entry names: as it is written, and in nanoseconds. */
type EntryTime = { at: string; instant: bigint };

/**
 * What `session`, the case's transcript one line at a time, shows of `owner` up to `at`, each line
 * parsed and each entry after `at` passed over, as rebuild.ts readTask reads it: the newest
 * `envoy-message` entry whose card's summary is `catch-up on <owner>`, with the entry's time and
 * the card, its content; and the time of each call of the `legion` tool with `op: "register_gate"`
 * the session's assistant made.
 */
async function sessionMarks(
  session: AsyncIterable<string>,
  owner: string,
  at: string
): Promise<{ catchUp: (EntryTime & { card: string }) | undefined; registerGates: EntryTime[] }> {
  const cut = instantOf(at, "the case's time");
  const summary = `catch-up on ${owner}`;
  let catchUp: (EntryTime & { card: string }) | undefined;
  const registerGates: EntryTime[] = [];
  for await (const line of session) {
    if (!line.trim()) continue;
    const entry = SessionEntry.parse(JSON.parse(line));
    if (entry.timestamp === undefined) continue;
    const time = {
      at: entry.timestamp,
      instant: instantOf(entry.timestamp, "a session entry's time"),
    };
    if (time.instant > cut) continue;
    if (entry.type === "custom_message" && entry.customType === "envoy-message") {
      const card = EntryText.safeParse(entry.content);
      if (
        card.success &&
        cardSummary(card.data) === summary &&
        (catchUp === undefined || time.instant >= catchUp.instant)
      )
        catchUp = { ...time, card: card.data };
    } else if (entry.type === "message" && entry.message?.role === "assistant") {
      for (const part of entry.message.content ?? []) {
        if (
          part.type === "toolCall" &&
          part.name === "legion" &&
          RegisterGateCall.safeParse(part.arguments).success
        )
          registerGates.push(time);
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
const LAUNCH_STATES: ReadonlySet<string> = new Set([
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

/** A documents list at a cut (`GET /api/v1/issues/{key}/artifacts`) as far as the approval check
 * reads it: which document is the issue's spec (`primary`) and its approval at the cut. */
const DocumentsAtCut = z.array(
  z.looseObject({
    primary: z.boolean().optional(),
    approval: z.looseObject({ state: z.string(), version: z.number().int().nullish() }).nullish(),
  })
);

type SpecApproval = { state: string; version: number | null } | null;

/** The approval of the spec of `root` at `cut`, as its documents list at that cut gives it: its
 * state and the version a person approved, or null where the root has no spec or its spec no
 * approval then. A list Dispatch does not answer 200 refuses the case, since the change it would
 * show is unknown. */
async function specApproval(root: string, cut: string, atCut: CutRead): Promise<SpecApproval> {
  const route = cliRoute(["api", "v1", "issues", root, "artifacts"]);
  const read = (await atCut([route], cut)).answers.find((each) => each.path === route);
  const documents =
    read !== undefined && read.status === 200 && "body" in read
      ? DocumentsAtCut.safeParse(parsedJson(read.body))
      : undefined;
  if (documents === undefined || !documents.success)
    throw new CatchUpRefusal(
      `Dispatch's documents list of the root ${root} at ${cut} ${read === undefined ? "is not captured" : `answered ${read.status} with no list it reads`}, so its spec's approval then is unknown`
    );
  const approval = documents.data.find((document) => document.primary === true)?.approval;
  return approval == null ? null : { state: approval.state, version: approval.version ?? null };
}

/** `approval` in words. */
function approvalText(approval: SpecApproval): string {
  if (approval === null) return "no approval";
  return approval.version === null
    ? approval.state
    : `${approval.state} of version ${approval.version}`;
}

/**
 * The gate a catch-up states, as the label's world plants it (WorldRequest `gate`), from `entries`,
 * its gate entries. A child's catch-up states none (TreeCatchUp: a child registers no gate), so a
 * child owner's gate is null, and an entry refuses it. A root's states the one step the label's
 * world gates, spec (TestRigWorld's deployment leaves `gates.design` unset): an unregistered one
 * is null, which the world states as unregistered, and a registered one is `{issue, step:
 * "spec", version, approved, artifactId}`, approved where a person approved its latest version.
 * The world plants one version, approved or not, and no basis, so it refuses an approved version
 * other than the latest, a step on a basis (pending among them), and every other list of steps.
 */
function recordedGate(entries: readonly GateEntry[], owner: string, root: string) {
  if (owner !== root) {
    if (entries.length > 0)
      throw new CatchUpRefusal(
        `the catch-up of ${owner}, an issue under ${root}, states gate steps (${entries.map((entry) => entry.step).join(", ")}), which a child's catch-up never does`
      );
    return null;
  }
  const [entry, ...others] = entries;
  if (entry === undefined || others.length > 0 || entry.step !== "spec" || !entry.gated)
    throw new CatchUpRefusal(
      `the catch-up's gates are not the one gated spec step the label's world plants: ${entries.length === 0 ? "none" : entries.map((each) => `${each.step}${each.gated ? "" : " (not gated)"}`).join(", ")}`
    );
  if (entry.pending === true) throw new CatchUpRefusal(ON_A_BASIS);
  if (entry.unregistered === true) return null;
  if (entry.artifact === undefined || entry.version === undefined)
    throw new CatchUpRefusal(
      "the catch-up's spec gate is registered and names no document or no version"
    );
  if (entry.approved !== undefined && entry.approved !== entry.version)
    throw new CatchUpRefusal(
      `the catch-up's spec gate holds approved version ${entry.approved} beside its latest version ${entry.version}: the label's world plants one version, approved or not`
    );
  return {
    issue: root,
    step: "spec",
    version: entry.version,
    approved: entry.approved === entry.version,
    artifactId: entry.artifact,
  };
}

/** An issue read's members the record takes (the as-of issue read, `GET /api/v1/issues/{key}`). */
const AsOfIssue = z.looseObject({
  title: z.string().min(1),
  status: z.string().min(1),
  parent: z.string().min(1).nullish(),
});

/** The member `key` of the tree of `root`, at `phase`, as the capture's read of it at `at` gives
 * its title, status and parent (the root's parent null); a read that holds no issue refuses it. */
function memberIssue(
  key: string,
  phase: string,
  root: string,
  at: string,
  captured: readonly CapturedRead[]
): WorldIssue {
  const route = cliRoute(["api", "v1", "issues", key]);
  const read = captured.find((each) => each.path === route);
  const issue =
    read !== undefined && read.status === 200 && "body" in read
      ? AsOfIssue.safeParse(parsedJson(read.body))
      : undefined;
  if (issue === undefined || !issue.success)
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
 *   catch-up can state other values; so do the owner's own `register_gate` call in (T, `at`],
 *   since no record shows a gate's registration, and, where the owner is the root, a change of the
 *   root's spec approval between its documents list at T and at `at`;
 * - the gate (recordedGate) and the generation from that catch-up.
 */
export async function catchUpRecord(
  { owner, at }: { owner: string; at: string },
  tree: RecordedTree,
  captured: readonly CapturedRead[],
  session: AsyncIterable<string>,
  { present, atCut }: { present: PresentRead; atCut: CutRead }
): Promise<CatchUpRecord> {
  const { root } = tree;
  const issues = [...tree.members].map(([key, phase]) =>
    memberIssue(key, phase, root, at, captured)
  );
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
      `the owner's own register_gate call between its last catch-up and the moment: the session called it at ${registered.at}, after the catch-up of ${last.at}`
    );
  if (owner === root) {
    const then = await specApproval(root, last.at, atCut);
    const now = await specApproval(root, at, atCut);
    if (JSON.stringify(then) !== JSON.stringify(now))
      throw new CatchUpRefusal(
        `a change of the root's spec approval between the owner's last catch-up and the moment: ${approvalText(then)} at ${last.at}, ${approvalText(now)} at ${at}`
      );
  }
  return { issues, gate: recordedGate(card.gates, owner, root), generation: card.generation };
}
