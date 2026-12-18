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
import { LEGION_PHASES, type LegionClaimState } from "@legion/contracts/legion-api";
import { issueProject } from "@legion/contracts/subject-project";
import { readInboundCard } from "@legion/envoy-client/inbound-card";
import type * as TypeScript from "typescript";
import { z } from "zod";
import type { DispatchCapture, PresentAnswer } from "./dispatch-capture";
import { goTime } from "./dispatch-replay";
import { javascriptCell, pythonCell } from "./eval-cell";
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

/** The clause the head daemon's catch-up reason holds for each issue it lists whose approval
 * other roots rest on (workflow's restingClause). */
const RESTING_CLAUSE = "; resting on the approval of ";

/**
 * What the stage reads of `card`, the Envoy card of a catch-up as the session holds it, decoded by
 * the card's own reader (envoy-client's readInboundCard, beside renderInbound, which wrote it): its
 * summary, its catch-up's generation and the entries of its catch-up's gates (catchUpGates). A card
 * whose generation is no positive whole number, or whose gates the stage does not read, is refused
 * (CatchUpRefusal). So is one that states a hand-over (`handed_over` or `carried`), which the head
 * daemon reads from its record of the hand-over, or whose reason names roots resting on an issue
 * the owner owns (RESTING_CLAUSE): the world seeds neither.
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
      "the catch-up's reason names a root resting on the approval of an issue the owner owns (restingClause), and the world seeds no other root"
    );
  return { summary: read?.summary, generation, gates: catchUpGates(memberOf(catchUp, "gates")) };
}

/** The `legion` tool's arguments, as far as a `register_gate` call names its op
 * (packages/pi-legion/src/tools.ts). */
const RegisterGateCall = z.looseObject({ op: z.literal("register_gate") });

/** A `write` call's arguments, as far as a write to a tool's `xd://` device names them: the
 * device's path, and the tool's arguments as JSON text. */
const DeviceWrite = z.looseObject({ path: z.string(), content: z.string() });

/** An `eval` call's arguments, as far as the stage reads its cell: its code, and its language,
 * `py` for Python and JavaScript otherwise. */
const EvalCode = z.looseObject({ code: z.string(), language: z.string().optional() });

/** A place where an eval cell reaches the `legion` tool: its spelling in the cell, and the op its
 * call names as a literal there, or null where the cell names none there that the stage reads. */
type LegionReach = { spelling: string; op: string | null };

/**
 * Each place where `code`, a JavaScript eval cell, reaches the `legion` tool, read on its syntax
 * tree as controller-p0-envoy-intake.ts reads the Envoy tools. It reads a call of `tool.legion`,
 * `tool["legion"]` or `tool.legion?.()`, of a `legion` variable or of a member of `tool` that no
 * literal names, with the op of its one plain object argument; and a `write` call whose path is
 * `xd://legion`, with the op of its content where that is a string literal holding JSON. A
 * serializer or a dynamic property can change what reaches the tool, so any other argument or
 * content, and any other such member or variable and the string `xd://legion`, names no op. It
 * reads only these spellings and the literals in the cell's own code, not an alias, `Reflect.get`,
 * a helper or a prototype `toJSON` set in an earlier cell, or a call through built text.
 */
function javascriptReaches(code: string): LegionReach[] {
  const { ts, source, literal } = javascriptCell(code);
  const named = (node: TypeScript.Node) =>
    ts.isPropertyAccessExpression(node)
      ? node.name.text
      : ts.isElementAccessExpression(node)
        ? literal(node.argumentExpression)
        : ts.isIdentifier(node)
          ? node.text
          : undefined;
  const reachesTool = (node: TypeScript.Node) =>
    named(node) === "legion" ||
    (ts.isElementAccessExpression(node) &&
      ts.isIdentifier(node.expression) &&
      node.expression.text === "tool" &&
      literal(node.argumentExpression) === undefined);
  const device = (node: TypeScript.Node) => literal(node)?.trim() === "xd://legion";
  // An object literal's fields by their literal keys. A spread, a computed key, an accessor, a
  // method, or a toJSON or __proto__ key can change what the tool receives, even a literal field
  // written after it, so such an object has no field read.
  const fields = (node: TypeScript.Node | undefined) => {
    const result = new Map<string, TypeScript.Expression>();
    if (node === undefined || !ts.isObjectLiteralExpression(node)) return result;
    for (const property of node.properties) {
      if (!ts.isPropertyAssignment(property) && !ts.isShorthandPropertyAssignment(property))
        return new Map<string, TypeScript.Expression>();
      const name = literal(property.name) ?? named(property.name);
      if (name === undefined || name === "toJSON" || name === "__proto__")
        return new Map<string, TypeScript.Expression>();
      result.set(name, ts.isPropertyAssignment(property) ? property.initializer : property.name);
    }
    return result;
  };
  const opOf = (args: readonly TypeScript.Expression[]) =>
    (args.length === 1 ? literal(fields(args[0]).get("op")) : undefined) ?? null;
  const contentOp = (content: TypeScript.Expression | undefined) => {
    const text = literal(content);
    if (text === undefined) return null;
    const op = memberOf(parsedJson(text), "op");
    return typeof op === "string" ? op : null;
  };
  const reaches: LegionReach[] = [];
  const read = new Set<TypeScript.Node>();
  const visit = (node: TypeScript.Node): void => {
    if (read.has(node)) return;
    if (ts.isCallExpression(node) && reachesTool(node.expression)) {
      reaches.push({ spelling: node.expression.getText(source), op: opOf(node.arguments) });
      read.add(node.expression);
    } else if (ts.isCallExpression(node) && named(node.expression) === "write") {
      const args = fields(node.arguments.length === 1 ? node.arguments[0] : undefined);
      const path = args.get("path");
      if (path !== undefined && device(path)) {
        reaches.push({
          spelling: `${node.expression.getText(source)} to xd://legion`,
          op: contentOp(args.get("content")),
        });
        read.add(path);
      }
    } else if (reachesTool(node) || device(node)) {
      reaches.push({ spelling: node.getText(source), op: null });
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return reaches;
}

// The script of pythonReaches, which runs after eval-cell.ts's Python helpers.
const PYTHON_LEGION_REACHES = `
def reaches_tool(node):
    if named(node) == 'legion':
        return True
    if isinstance(node, ast.Subscript):
        target, key = node.value, node.slice
    elif getattr_arguments(node):
        target, key = node.args[0], node.args[1]
    else:
        return False
    return isinstance(target, ast.Name) and target.id == 'tool' and literal(key) is None

def device(node):
    return (literal(node) or '').strip() == 'xd://legion'

# An unpacking or a key no literal names can replace any field, so it leaves none read.
def fields(pairs):
    result = {}
    for key, value in pairs:
        if key is None:
            return {}
        result[key] = value
    return result

def content_op(content):
    text = literal(content)
    if text is None:
        return None
    try:
        value = json.loads(text)
    except ValueError:
        return None
    op = value.get('op') if isinstance(value, dict) else None
    return op if isinstance(op, str) else None

code = sys.stdin.buffer.read().decode('utf-8')
try:
    tree = ast.parse(code)
except SyntaxError:
    print(json.dumps([{'spelling': 'a cell that does not parse and names legion', 'op': None}] if 'legion' in code else []))
    sys.exit()
reaches = []
read = set()
for node in ast.walk(tree):
    if not isinstance(node, ast.Call):
        continue
    if reaches_tool(node.func):
        reaches.append({'spelling': ast.unparse(node.func), 'op': literal(arguments(node).get('op'))})
        read.update(ast.walk(node.func))
    elif named(node.func) == 'write':
        args = arguments(node)
        path = args.get('path')
        if path is not None and device(path):
            reaches.append({'spelling': ast.unparse(node.func) + ' to xd://legion', 'op': content_op(args.get('content'))})
            read.add(path)
for node in ast.walk(tree):
    if node not in read and (reaches_tool(node) or device(node)):
        reaches.append({'spelling': ast.unparse(node), 'op': None})
        read.update(ast.walk(node))
print(json.dumps(reaches))
`;

/** The places a Python cell reaches the `legion` tool, as PYTHON_LEGION_REACHES prints them. */
const PythonReaches = z.array(z.strictObject({ spelling: z.string(), op: z.string().nullable() }));

/**
 * Each place where `code`, a Python eval cell, reaches the `legion` tool, read on Python's own
 * syntax tree as javascriptReaches reads a JavaScript cell, `getattr(tool, "legion")` and keyword
 * arguments among the spellings. A cell that does not parse reaches it, with no op, where its code
 * names `legion` at all, since what it calls is unknown.
 */
function pythonReaches(code: string): LegionReach[] {
  return PythonReaches.parse(pythonCell(PYTHON_LEGION_REACHES, code, "the legion tool's calls"));
}

/**
 * How the session's call of the tool `name` with `args` calls the `legion` tool's
 * `register_gate`, in words, or undefined where it does not. A session calls a tool by its name,
 * by a `write` to its device or from eval code: here the `legion` tool naming the op; a write whose
 * path, trimmed, is `xd://legion` and whose content is JSON naming the op; or an eval cell, in
 * JavaScript or in Python (`language: "py"`), that reaches the tool at a place whose op is
 * `register_gate` or no literal the stage reads. A cell's state carries to the next cell, so a
 * call whose arguments an earlier cell built names no op here, and counts.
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
      const cell = EvalCode.safeParse(args);
      if (!cell.success) return undefined;
      const python = cell.data.language === "py";
      const reach = (
        python ? pythonReaches(cell.data.code) : javascriptReaches(cell.data.code)
      ).find(({ op }) => op === null || op === "register_gate");
      if (reach === undefined) return undefined;
      const op = reach.op === null ? "no literal op" : "the op register_gate";
      return `in ${python ? "Python" : "JavaScript"} eval code, by ${reach.spelling}, naming ${op}`;
    }
    default:
      return undefined;
  }
}

/** A time a session entry names: as it is written, and in nanoseconds. */
type EntryTime = { at: string; instant: bigint };

/** A tool call of the session's assistant: its time, the tool's name and its arguments. */
type ToolCall = EntryTime & { name: string | undefined; args: unknown };

/** The summary's start of the daemon's notice that a root's rest on the approval of an issue
 * changed (the daemon's noticeSummary of a `resting-root` notice, keyed by that issue). */
const RESTING_ROOT_NOTICE = "resting-root on ";

/**
 * What `session`, the case's transcript one line at a time, shows of `owner` up to `at`, walked as
 * transcript.ts entriesUpTo walks it (each line parsed, each entry after `at` passed over), as
 * rebuild.ts readTask walks it too: the newest `envoy-message` entry whose card's summary is
 * `catch-up on <owner>`, with the entry's time and the card, its content's text (transcript.ts
 * contentText); each tool call the session's assistant made after that catch-up, or before any, in
 * the transcript's order, which its caller reads for `register_gate` (registerGateForm), which
 * parses eval code, so only those are kept; and each resting-root notice the session received
 * (RESTING_ROOT_NOTICE) with its card's summary and time, whenever it came, which its caller times
 * against the catch-up: the transcript's order of two entries of one time decides nothing, and a
 * notice is kept by its own time alone.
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
      if (
        card !== undefined &&
        read?.summary === summary &&
        (catchUp === undefined || time.instant >= catchUp.instant)
      ) {
        catchUp = { ...time, card };
        calls = calls.filter((call) => call.instant > time.instant);
      } else if (read?.summary?.startsWith(RESTING_ROOT_NOTICE))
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

/** A documents list at a cut (`GET /api/v1/issues/{key}/artifacts`) as far as the gate check
 * reads it: each document's id, whether it is its issue's spec (`primary`), and its approval at
 * the cut (model.Artifact and model.ArtifactApproval): its state, its latest version and the
 * version its latest review is of, an approval or a changes request. */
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
type DocumentApproval = { state: string; reviewed: number | null; latest: number } | null;

/** The documents lists at a cut as the gate check reads them: each document's approval by its
 * id, and the id of the root's spec. */
type DocumentsAt = { approvals: ReadonlyMap<string, DocumentApproval>; spec: string | undefined };

/**
 * The documents the lists of `root` and of each issue of `bases`, the issues the card's bases
 * rest on, hold at `cut`, read in one capture at that cut, and the root's spec then, its `primary`
 * document. register_gate takes only the issue's own documents (workflow/gate.go
 * dispatchArtifact), so the root's list holds the document of each entry the root registered,
 * and the lists of the tree's other issues hold none; a copy a hand-over carried names its old
 * root's document, which these lists do not hold. A root's list Dispatch does not answer 200
 * refuses the case, since its spec then is unknown. A basis issue's list that answers none holds
 * no document here, and a gated document that no list holds refuses the case
 * (unchangedDocuments).
 */
async function documentsAt(
  root: string,
  bases: readonly string[],
  cut: string,
  atCut: CutRead
): Promise<DocumentsAt> {
  const lists = [...new Set([root, ...bases])].map((key) => ({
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
              reviewed: approval.version ?? null,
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
  const reviewed =
    approval.reviewed === null ? "no review" : `latest review of version ${approval.reviewed}`;
  return `${approval.state}, ${reviewed}, latest version ${approval.latest}`;
}

/**
 * The version of a document a person approved, as `approval`, its approval at a cut, shows it:
 * its latest review's version where that review is an approval (`approved`, or `stale` once a
 * later version or the document's retirement followed it), none where it is a changes request or
 * no review stands, and undefined where the list does not say: under an open approval request
 * (`awaiting`) Dispatch keeps the latest review's version but not its verdict (applyApprovals in
 * packages/envoy/internal/dispatch/api/reviews.go), and a state the stage does not know gives no
 * verdict either.
 */
function approvedVersion(approval: DocumentApproval): number | null | undefined {
  if (approval === null) return null;
  if (approval.state === "approved" || approval.state === "stale") return approval.reviewed;
  if (approval.state === "changes_requested" || approval.reviewed === null) return null;
  return undefined;
}

/** `version`, the version a person approved (approvedVersion), in words. */
function approvedText(version: number | null | undefined): string {
  if (version === undefined) return "no verdict kept on its latest review";
  return version === null ? "no version approved" : `version ${version} approved`;
}

/**
 * The refusal where a registered gate entry of the card states the approval of the document `id`
 * otherwise than `is`, Dispatch's approval of it at the moment `at`, or undefined
 * where it states the same. The rig seeds the gate rows from the card, which is the daemon's record
 * at T and can lag a change Dispatch dated just before T, which both cuts then show alike. An entry
 * with no basis states the version a person approved of `id`, its own document (`approved`, none
 * where absent); one with a basis states whether `id`, the ancestor's document, stands approved at
 * the basis's version (`approved_at`), which a later version of that document leaves standing
 * (approvedVersion), as the daemon keeps a step open on it (workflow/gate_basis.go
 * basisArtifact).
 */
function cardDiffers(
  { step, approved, basis }: WorldGate,
  id: string,
  is: DocumentApproval,
  at: string
): string | undefined {
  const shown = approvedVersion(is);
  const moment = `Dispatch at the moment ${at} shows it with ${approvedText(shown)} (${approvalText(is)})`;
  if (basis === undefined) {
    if (shown === (approved ?? null)) return undefined;
    return `the catch-up's ${step} gate states ${id} with ${approvedText(approved ?? null)}; ${moment}`;
  }
  const stated = basis.approved_at !== undefined;
  if (shown !== undefined && stated === (shown === basis.version)) return undefined;
  return `the catch-up's ${step} gate states its basis document ${id} on ${basis.issue} ${stated ? "approved" : "not approved"} at version ${basis.version}; ${moment}`;
}

/**
 * Refuses the case where a document the root's gate rows follow changed between `last`, the time
 * of the owner's last catch-up, and `at`, the moment (DocumentApproval), or where `gates`, the
 * card's entries, state its approval otherwise than Dispatch shows it at `at` (cardDiffers): the
 * root's spec at either time; the document of each registered entry, criteria and spec alike; and
 * the ancestor's document each entry's basis rests on. Each is looked up on the documents lists of
 * the root and of each basis's issue (documentsAt); one that no list holds at either time refuses
 * the case too, since its change is unknown. No time before `last` is read: how long the daemon
 * took to apply a change is unknown, and the card shows each change it applied.
 */
async function unchangedDocuments(
  root: string,
  gates: readonly WorldGate[],
  { last, at }: { last: string; at: string },
  atCut: CutRead
): Promise<void> {
  const bases = gates.flatMap(({ basis }) => (basis === undefined ? [] : [basis.issue]));
  const then = await documentsAt(root, bases, last, atCut);
  const now = await documentsAt(root, bases, at, atCut);
  // Each document by its id: the first name it is given, which its refusal says, and each
  // registered entry that states its approval (cardDiffers).
  const gated = new Map<string, { what: string; stating: WorldGate[] }>();
  const name = (id: string, what: string, stating: WorldGate | undefined) => {
    const document = gated.get(id) ?? { what, stating: [] };
    if (stating !== undefined) document.stating.push(stating);
    gated.set(id, document);
  };
  for (const spec of [then.spec, now.spec])
    if (spec !== undefined) name(spec, `the root's spec ${spec}`, undefined);
  // A registered entry states the approval of its basis's document where it has a basis, and of
  // its own document otherwise. An ungated step's own row the daemon approves at its registration
  // (workflow/gate.go), whatever a person did, so it states no person's approval.
  for (const entry of gates) {
    const { step, gated: personGated, unregistered, artifact, basis } = entry;
    if (!unregistered && artifact !== undefined)
      name(
        artifact,
        `the ${step} step's document ${artifact}`,
        basis === undefined && personGated ? entry : undefined
      );
    if (basis !== undefined)
      name(
        basis.artifact,
        `the ${step} step's basis document ${basis.artifact} on ${basis.issue}`,
        unregistered ? undefined : entry
      );
  }
  for (const [id, { what, stating }] of gated) {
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
    for (const entry of stating) {
      const differs = cardDiffers(entry, id, is, at);
      if (differs !== undefined) throw new CatchUpRefusal(differs);
    }
  }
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
 * A root holds the ancestor's sign-off and close, and its architect's catch-up names it, only
 * while it is in the workflow (record.RestingRoots, through record.InWorkflow), so a root at one
 * of these statuses rests on nothing the catch-up at the moment would state. */
const OUT_OF_WORKFLOW: ReadonlySet<string> = new Set(["triage", "icebox", "backlog", "done"]);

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

/**
 * The issues that left each of `keys`, as the log of each at `at`, the moment, shows them: each
 * child.removed event's child, the issue it left and the event's time. Dispatch writes that event
 * on the old parent's log at each move of an issue (Dispatch's api/issue_patch.go), and only that
 * write and an issue's creation set a parent (api/issue_route_writer_guard_test.go). A page of a
 * log that the capture lacks, that Dispatch does not answer 200 or that holds no list of events,
 * and a child.removed event that names no child, refuse the case, since the issues that left are
 * then unknown.
 */
async function childrenThatLeft(
  keys: readonly string[],
  at: string,
  atCut: CutRead
): Promise<Departure[]> {
  const unknownRest =
    "so whether an issue that left it rests on the approval of an issue the owner owns is unknown";
  const left: Departure[] = [];
  let paging = keys.map((key) => ({ key, route: eventsRead(key, 0) }));
  while (paging.length > 0) {
    const { answers } = await atCut(
      paging.map(({ route }) => route),
      at
    );
    const next: typeof paging = [];
    for (const { key, route } of paging) {
      const read = answers.find((each) => each.path === route);
      const page = LoggedEvent.array().safeParse(capturedBody(read));
      if (!page.success)
        throw new CatchUpRefusal(
          `Dispatch's event log of ${key} at the moment ${at} ${read === undefined ? "is not captured" : read.status === 200 ? "holds no list of events" : `answered ${read.status}`}, ${unknownRest}`
        );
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
      if (page.data.length >= EVENT_PAGE && last !== undefined)
        next.push({ key, route: eventsRead(key, last.seq) });
    }
    paging = next;
  }
  return left;
}

/**
 * Refuses the case where a root other than the owner's own can rest at `at`, the moment, on the
 * approval of an issue the owner owns (`owned`), since the world seeds no root but the owner's
 * tree. A root's design gate registers its basis on an issue of the root's own Dispatch `child_of`
 * chain (the daemon's BASIS_NOT_ON_CHAIN), so such a root was under the issue it rests on when it
 * came to rest, and it rests there for its generation wherever it moves after
 * (record/store_design_gates.go rests_on).
 *
 * The walk reaches every issue that was under an owned issue at any time Dispatch's logs hold. It
 * starts at the owned issues and reads, at the moment, each issue it reaches: its children then,
 * and each issue its event log shows left it (childrenThatLeft). An issue that was under an owned
 * issue at some time and is under none at the moment left, itself or with an issue above it then,
 * an issue the walk reaches, so the walk reaches it too. It reads issues of any project and
 * Dispatch status. `members`, the issues of the owner's recorded tree, are no root of another
 * tree, but one the owner does not own, a member under an issue outside the tree, can hold such a
 * root under it.
 *
 * Each issue the walk reaches outside that tree refuses the case unless Dispatch's status of it at
 * the moment takes it out of the workflow (OUT_OF_WORKFLOW): nothing else the record holds says
 * whether its gates rest on an owned issue, since Dispatch's observations of the daemon hold no
 * gate row (state.go Observations) and the daemon of a root in another project than the
 * ancestor's tells that ancestor's architect nothing of the rest (workflow/gate_basis.go
 * ancestorInLiveTree). The walk reads no time a rest began, so an issue that left at any time
 * counts. A read of an issue the walk needs that the capture lacks, that Dispatch does not answer
 * 200 or that holds no issue with its status and children refuses the case too, since the roots
 * under it are unknown.
 */
async function noRestingRoot(
  { owned, members }: { owned: ReadonlySet<string>; members: ReadonlySet<string> },
  at: string,
  captured: readonly CapturedRead[],
  atCut: CutRead
): Promise<void> {
  const issueAt = (key: string, read: CapturedRead | undefined) => {
    const issue = WalkedIssue.safeParse(capturedBody(read));
    if (issue.success) return issue.data;
    throw new CatchUpRefusal(
      `Dispatch's read of ${key} at the moment ${at} ${read === undefined ? "is not captured" : read.status === 200 ? "holds no issue with its status and children" : `answered ${read.status}`}, so whether a root rests on the approval of an issue the owner owns is unknown`
    );
  };
  const canRest = (key: string, status: string) =>
    !members.has(key) && !OUT_OF_WORKFLOW.has(status);
  // The issues the walk reads next: whether each has children to read, and the departure an issue
  // was reached by, whose status only its own read gives.
  const reached = new Set(owned);
  let walking: { key: string; children: boolean; left?: Departure }[] = [...owned].map((key) => ({
    key,
    children: true,
  }));
  while (walking.length > 0) {
    const fresh = walking
      .filter(({ key, children }) => children && !owned.has(key))
      .map(({ key }) => issueRead(key));
    const { answers } = fresh.length === 0 ? { answers: [] } : await atCut(fresh, at);
    const left = await childrenThatLeft(
      walking.map(({ key }) => key),
      at,
      atCut
    );
    const next: typeof walking = [];
    for (const { key, children, left: by } of walking) {
      if (!children) continue;
      const issue = issueAt(
        key,
        (owned.has(key) ? captured : answers).find((each) => each.path === issueRead(key))
      );
      if (by !== undefined && canRest(key, issue.status))
        throw new CatchUpRefusal(
          `${key}, which left ${by.from} in Dispatch at ${by.at}, is no member of the owner's recorded tree and stands ${issue.status} at the moment ${at}, so it can be a root resting on the approval of an issue the owner owns: a root that came to rest while under that issue rests there for its generation wherever it moves (the daemon's rests_on), and the world does not seed it`
        );
      for (const child of issue.children) {
        if (reached.has(child.key)) continue;
        reached.add(child.key);
        if (canRest(child.key, child.status))
          throw new CatchUpRefusal(
            `${child.key}, under ${key} in Dispatch, is no member of the owner's recorded tree and stands ${child.status} at the moment ${at}, so it can be a root resting on the approval of an issue the owner owns, which the world does not seed`
          );
        next.push({ key: child.key, children: child.subtree_total > 1 });
      }
    }
    for (const departure of left) {
      if (reached.has(departure.child)) continue;
      reached.add(departure.child);
      next.push({ key: departure.child, children: true, left: departure });
    }
    walking = next;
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
 *   the owner owns changed; a root that can rest at `at` on an issue the owner owns, which no
 *   notice after T need show (noRestingRoot); and, where the owner is the root, a change of a
 *   document the root's gate rows follow between T and `at`, or an approval the card states of one
 *   that Dispatch does not show at `at` (unchangedDocuments);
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
  await noRestingRoot({ owned, members: new Set(tree.members.keys()) }, at, captured, atCut);
  const gates = recordedGates(card.gates, owner, root);
  // A child's catch-up states no gates (recordedGates), so no document change alters its record.
  if (owner === root) await unchangedDocuments(root, gates, { last: last.at, at }, atCut);
  return { issues, gates, generation: card.generation };
}
