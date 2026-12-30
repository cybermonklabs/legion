#!/usr/bin/env bun
/**
 * Compares one experiment read served by Dispatch with the same read served by the prototype:
 * the same path, window and `include`, read from both at once, with one verdict per source.
 *
 * Usage:
 *   bun scripts/e2e/experiment-parity.ts \
 *     --dispatch http://127.0.0.1:18080 [--prototype http://127.0.0.1:8787] \
 *     --project SBX --label experiment:exp-xb \
 *     --from 2026-12-26T19:00:00Z --to 2026-12-27T01:00:00Z \
 *     --expect grades=unavailable --expect record=known \
 *     [--include sessions] [--cutoff <RFC3339 time>] \
 *     [--dispatch-header 'Cookie: …'] [--prototype-header 'Cookie: …']
 *
 * Exits 1 when a verdict is DIFFERENT, else 2 when a verdict is UNKNOWN, else 0; a usage error
 * exits 2. Without --prototype it reads Dispatch alone, prints every member of the answer, and
 * exits 2: one answer is no comparison.
 */

export {};

type RawJSONNumber = { readonly rawJSON: string };

const numberJSON = JSON as typeof JSON & {
  rawJSON(text: string): RawJSONNumber;
  isRawJSON(value: unknown): value is RawJSONNumber;
};

/** The state a run expects of a source that it always compares. */
type Expected = "known" | "unavailable";

/** The sources that the run always compares, each with the state that `--expect` names. */
const expectable = ["grades", "record"] as const;
type ExpectedSource = (typeof expectable)[number];

const gated = ["sessions", "calls", "merges"] as const;
type GatedSource = (typeof gated)[number];

/**
 * The parts that Dispatch sends as null, each named once in `parts_unknown` beside
 * `modelNetReason`, until the session hours give model time net of failed requests. Any other
 * value on Dispatch's side makes the `sessions` verdict DIFFERENT, whatever the cutoff. The
 * prototype sends each as a number, which is not compared with Dispatch's null; a null of its own
 * beside its reason makes the verdict UNKNOWN, and a null beside no reason makes it DIFFERENT.
 */
const expectedNullParts = ["model_work", "failed_request_in_model"];

/** The one reason beside each part of `expectedNullParts` on Dispatch's side, word for word. */
const modelNetReason = "session hours give no model time net of failed requests";

/**
 * The one `tools_work_unknown` that Dispatch sends beside each tool class's null `work_ms`, word
 * for word, in each object that holds a `tools` list. `work_ms` follows the rule of
 * `expectedNullParts`; `ms` and `starts` compare exactly.
 */
const toolWorkReason = "session hours give no tool work by class";

/** The counts of a grade run, of `before` and of each `runs` item: each is null only beside the run's `reason`. */
const gradeCounts = ["build_functions", "build_proofs", "build_links", "points"];

/** The fields of a measure's `added`: each is null only beside a measure `reason` that names it. */
const addedFields = ["build_functions", "points", "from", "through", "covers_window"];

/** The two answers' sides, by the names the verdicts give them. */
type Side = "Dispatch" | "the prototype";

/** The verdict lines, in the order the run prints them. */
const verdicts = ["item", "sessions", "calls", "merges", "per_proof", "grades", "record"] as const;
type Verdicted = (typeof verdicts)[number];

type Owner = Verdicted | "cutoff" | "observed" | "skip";

type Word = "EQUAL" | "DIFFERENT" | "UNKNOWN";

interface Cutoff {
  text: string;
  at: bigint;
}

interface Options {
  dispatch: string;
  prototype: string | null;
  project: string;
  label: string;
  from: string;
  to: string;
  cutoff: Cutoff | null;
  include: string[];
  expect: Record<ExpectedSource, Expected>;
  dispatchHeaders: Record<string, string>;
  prototypeHeaders: Record<string, string>;
}

/** One leaf of an answer: a scalar, an empty list or object, or the count of a `notes` list. */
interface Leaf {
  tokens: string[];
  value: unknown;
  notes: number | null;
}

type Answer = readonly [Side, unknown, ReadonlyMap<string, Leaf>];

interface Difference {
  pointer: string;
  dispatch: string;
  prototype: string;
}

interface Verdict {
  name: Verdicted | "refusal";
  word: Word;
  detail: string;
  differences: Difference[];
}

/** One server's answer to the read. */
interface Reply {
  status: number;
  body: unknown;
  parsed: boolean;
  code: string | null;
}

/** Each member that only Dispatch sends at the top of the item. */
const dispatchOnly: Record<string, true> = { issues: true, pages: true, telemetry: true };

/** Each member of a session row, in `sessions` and in `roles[].top`, that only Dispatch sends. */
const dispatchOnlyInRows: Record<string, true> = { found_by: true, tie_version: true };

/** The members, wherever they are, that belong to `calls` and not to `sessions`. */
const callMembers: Record<string, true> = {
  usd: true,
  usd_unknown: true,
  model_calls: true,
  unpriced: true,
  uncosted: true,
  calls_unknown: true,
};

const rfc3339 = /^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(?:\.(\d+))?(Z|[+-]\d{2}:\d{2})$/;

function usage(message: string): never {
  console.error(`experiment-parity: ${message}`);
  console.error(
    "usage: bun scripts/e2e/experiment-parity.ts --dispatch <base> [--prototype <base>] " +
      "--project <key> --label <label> --from <RFC3339 time> --to <RFC3339 time> " +
      "--expect grades=<known|unavailable> --expect record=<known|unavailable> " +
      "[--cutoff <RFC3339 time>] [--include sessions] [--dispatch-header <h>] [--prototype-header <h>]"
  );
  process.exit(2);
}

/** The instant of an RFC 3339 time in nanoseconds since the epoch, or null for any other text. */
function instant(text: unknown): bigint | null {
  if (typeof text !== "string") return null;
  const parts = rfc3339.exec(text.toUpperCase());
  if (parts === null) return null;
  const [, seconds, fraction = "", zone] = parts;
  if (/[1-9]/.test(fraction.slice(9))) return null;
  const wallClock = Date.parse(`${seconds}Z`);
  if (Number.isNaN(wallClock) || new Date(wallClock).toISOString().slice(0, 19) !== seconds)
    return null;
  const ms = zone === "Z" ? wallClock : Date.parse(`${seconds}${zone}`);
  if (Number.isNaN(ms)) return null;
  return BigInt(ms) * 1_000_000n + BigInt(fraction.padEnd(9, "0").slice(0, 9));
}

function header(into: Record<string, string>, raw: string) {
  const at = raw.indexOf(":");
  if (at < 1) usage(`a header is "<name>: <value>", not ${JSON.stringify(raw)}`);
  into[raw.slice(0, at).trim()] = raw.slice(at + 1).trim();
}

function isExpectable(name: string): name is ExpectedSource {
  return (expectable as readonly string[]).includes(name);
}

/** Reads one `--expect <source>=<state>`. */
function expectation(into: Partial<Record<ExpectedSource, Expected>>, raw: string) {
  const [source = "", state, ...rest] = raw.split("=");
  if (rest.length > 0 || !isExpectable(source) || (state !== "known" && state !== "unavailable")) {
    usage(
      `--expect takes grades=<state> or record=<state>, the state known or unavailable, not ${JSON.stringify(raw)}`
    );
  }
  if (into[source] !== undefined && into[source] !== state)
    usage(`--expect names two states for ${source}`);
  into[source] = state;
}

function options(argv: readonly string[]): Options {
  const read: Record<string, string> = {};
  const include: string[] = [];
  const expect: Partial<Record<ExpectedSource, Expected>> = {};
  const dispatchHeaders: Record<string, string> = {};
  const prototypeHeaders: Record<string, string> = {};
  for (let i = 0; i < argv.length; i += 2) {
    const flag = argv[i];
    const value = argv[i + 1];
    if (!flag?.startsWith("--") || value === undefined)
      usage(`cannot read ${argv.slice(i).join(" ")}`);
    const name = flag.slice(2);
    if (name === "include") include.push(...value.split(",").filter((member) => member !== ""));
    else if (name === "expect") expectation(expect, value);
    else if (name === "dispatch-header") header(dispatchHeaders, value);
    else if (name === "prototype-header") header(prototypeHeaders, value);
    else if (["dispatch", "prototype", "project", "label", "from", "to", "cutoff"].includes(name))
      read[name] = value;
    else usage(`--${name} is no option`);
  }
  for (const required of ["dispatch", "project", "label", "from", "to"]) {
    if (!read[required]) usage(`--${required} is required`);
  }
  const bounds: bigint[] = [];
  for (const stamp of ["from", "to"]) {
    const at = instant(read[stamp]);
    if (at === null) usage(`--${stamp} ${JSON.stringify(read[stamp])} is no RFC 3339 time`);
    bounds.push(at);
  }
  if ((bounds[1] ?? 0n) <= (bounds[0] ?? 0n)) usage("--from must be before --to");
  let cutoff: Cutoff | null = null;
  if (read.cutoff !== undefined) {
    const at = instant(read.cutoff);
    if (at === null) usage(`--cutoff ${JSON.stringify(read.cutoff)} is no RFC 3339 time`);
    cutoff = { text: read.cutoff, at };
  }
  const grades = expect.grades;
  const record = expect.record;
  for (const [source, state] of [
    ["grades", grades],
    ["record", record],
  ]) {
    if (state === undefined)
      usage(`--expect ${source}=known or --expect ${source}=unavailable is required`);
  }
  return {
    dispatch: read.dispatch.replace(/\/+$/, ""),
    prototype: read.prototype ? read.prototype.replace(/\/+$/, "") : null,
    project: read.project,
    label: read.label,
    from: read.from,
    to: read.to,
    cutoff,
    include,
    expect: { grades: grades ?? "unavailable", record: record ?? "unavailable" },
    dispatchHeaders,
    prototypeHeaders,
  };
}

/** A path segment, with the colon of an experiment label left as a reader writes it. */
function segment(value: string): string {
  return encodeURIComponent(value).replace(/%3A/g, ":");
}

function path(options: Options): string {
  const query = new URLSearchParams({ from: options.from, to: options.to });
  if (options.include.length > 0) query.set("include", options.include.join(","));
  return (
    `/api/v2/projects/${segment(options.project)}/activity/experiments/` +
    `${segment(options.label)}?${query.toString()}`
  );
}

async function read(base: string, target: string, headers: Record<string, string>): Promise<Reply> {
  const response = await fetch(base + target, {
    headers: { accept: "application/json", ...headers },
  });
  const text = await response.text();
  let body: unknown = text;
  let parsed = false;
  try {
    body = JSON.parse(text, (_key, value: unknown, context?: { source: string }) => {
      if (typeof value !== "number") return value;
      if (context?.source === undefined)
        throw new TypeError("Bun does not expose JSON number tokens");
      return numberJSON.rawJSON(context.source);
    });
    parsed = true;
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
  }
  const code = member(body, "code");
  return {
    status: response.status,
    body,
    parsed,
    code: typeof code === "string" ? code : null,
  };
}

/** The member at the keys' path, or undefined when a key is absent. */
function member(value: unknown, ...keys: string[]): unknown {
  let at: unknown = value;
  for (const key of keys) {
    if (at === null || typeof at !== "object" || !(key in at)) return undefined;
    at = (at as Record<string, unknown>)[key];
  }
  return at;
}

function pointer(tokens: readonly string[]): string {
  return tokens.map((token) => `/${token.replace(/~/g, "~0").replace(/\//g, "~1")}`).join("");
}

/** Whether a member is a reason: a text that is not empty. */
function isReason(value: unknown): value is string {
  return typeof value === "string" && value.trim() !== "";
}

/** A member as a verdict line shows it: its JSON, or `absent`. */
function described(value: unknown): string {
  return value === undefined ? "absent" : JSON.stringify(value);
}

/**
 * A copy of an answer without the members that the two servers do not compare: in each object
 * that holds `parts`, the parts of `expectedNullParts`, their `parts_unknown` entries and
 * `parts_may_include`; in each object that holds a `tools` list, each item's `work_ms` and the
 * object's `tools_work_unknown`. `sideFindings` checks each of them on each side alone.
 */
function comparable(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(comparable);
  if (value === null || typeof value !== "object" || numberJSON.isRawJSON(value)) return value;
  const object = value as Record<string, unknown>;
  const { parts, parts_unknown: partsUnknown, tools } = object;
  const holdsParts = parts !== null && typeof parts === "object" && !Array.isArray(parts);
  const copy: Record<string, unknown> = {};
  for (const [key, item] of Object.entries(object)) {
    if (holdsParts && key === "parts_may_include") continue;
    if (Array.isArray(tools) && key === "tools_work_unknown") continue;
    copy[key] = comparable(item);
  }
  if (holdsParts) {
    copy.parts = Object.fromEntries(
      Object.entries(parts).filter(([part]) => !expectedNullParts.includes(part))
    );
    if (Array.isArray(partsUnknown))
      copy.parts_unknown = partsUnknown.filter(
        (entry) => !expectedNullParts.includes(String(member(entry, "part")))
      );
  }
  if (Array.isArray(tools))
    copy.tools = tools.map((item) =>
      item !== null && typeof item === "object"
        ? Object.fromEntries(Object.entries(item).filter(([key]) => key !== "work_ms"))
        : item
    );
  return copy;
}

/** Every leaf of value, by its JSON pointer; a `notes` list is one leaf, its count. */
function leaves(value: unknown, tokens: string[] = [], into = new Map<string, Leaf>()) {
  if (tokens.at(-1) === "notes" && Array.isArray(value)) {
    into.set(pointer(tokens), { tokens, value, notes: value.length });
  } else if (Array.isArray(value)) {
    if (value.length === 0) into.set(pointer(tokens), { tokens, value: [], notes: null });
    for (const [index, item] of value.entries()) leaves(item, [...tokens, String(index)], into);
  } else if (value !== null && typeof value === "object" && !numberJSON.isRawJSON(value)) {
    const keys = Object.keys(value).sort();
    if (keys.length === 0) into.set(pointer(tokens), { tokens, value: {}, notes: null });
    for (const key of keys) leaves((value as Record<string, unknown>)[key], [...tokens, key], into);
  } else {
    into.set(pointer(tokens), { tokens, value, notes: null });
  }
  return into;
}

/**
 * Whether a leaf is prose, compared only by whether it is null. The reason of a changed path, in
 * `delivered.pulls[].changed_paths[]` and `delivered.commits[].changed_paths[]`, is not prose: it
 * compares exactly.
 */
function isProse(leaf: Leaf): boolean {
  const key = leaf.tokens.at(-1) ?? "";
  if (key === "reason" && leaf.tokens.at(-3) === "changed_paths") return false;
  const textual = leaf.value === null || typeof leaf.value === "string";
  const named =
    key === "reason" || key === "note" || key.endsWith("_reason") || key.endsWith("_unknown");
  return textual && named;
}

const timestampMembers: Record<string, true> = {
  at: true,
  committed_at: true,
  covered_from: true,
  covered_until: true,
  day: true,
  ended_at: true,
  from: true,
  graded_at: true,
  listed_at: true,
  loaded_at: true,
  merged_at: true,
  published_at: true,
  pushed_at: true,
  started_at: true,
  through: true,
  to: true,
};

function canonicalNumber(token: string): string {
  const [mantissa, exponent = "0"] = token.split(/[eE]/);
  const negative = mantissa.startsWith("-");
  const [whole, fraction = ""] = (negative ? mantissa.slice(1) : mantissa).split(".");
  const digits = (whole + fraction).replace(/^0+/, "");
  if (digits === "") return "number:0";
  const significant = digits.replace(/0+$/, "");
  const power = BigInt(exponent) + BigInt(digits.length - significant.length - fraction.length);
  return `number:${negative ? "-" : ""}${significant}e${power}`;
}

/** The form in which two leaves must be equal. */
function canonical(leaf: Leaf): string {
  if (leaf.notes !== null) return `notes:${leaf.notes}`;
  if (isProse(leaf)) return leaf.value === null ? "null" : "prose";
  if (numberJSON.isRawJSON(leaf.value)) return canonicalNumber(leaf.value.rawJSON);
  const key = leaf.tokens.at(-1) ?? "";
  const [top, source] = leaf.tokens;
  const versionTime =
    key === "version" && top === "sources" && (source === "grades" || source === "record");
  if (timestampMembers[key] === true || versionTime) {
    const at = instant(leaf.value);
    if (at !== null) return `instant:${at}`;
  }
  return JSON.stringify(leaf.value);
}

function shown(leaf: Leaf | undefined): string {
  if (leaf === undefined) return "<absent>";
  if (leaf.notes !== null) return `${leaf.notes} notes`;
  return JSON.stringify(leaf.value);
}

/** Whether tokens name a member of a session row, in `sessions[]` or in `roles[].top[]`. */
function inSessionRow(tokens: readonly string[]): boolean {
  const index = /^\d+$/;
  if (tokens.length === 3 && tokens[0] === "sessions") return index.test(tokens[1] ?? "");
  return (
    tokens.length === 5 &&
    tokens[0] === "roles" &&
    tokens[2] === "top" &&
    index.test(tokens[1] ?? "") &&
    index.test(tokens[3] ?? "")
  );
}

function owner(tokens: readonly string[]): Owner {
  const [top = "", source = "", key = ""] = tokens;
  const last = tokens.at(-1) ?? "";
  if (dispatchOnly[top] === true) return "skip";
  if (inSessionRow(tokens) && dispatchOnlyInRows[last] === true) return "skip";
  switch (top) {
    case "sources":
      if (key === "observed_at") return "observed";
      if (source === "grades" || source === "record") return source;
      if ((gated as readonly string[]).includes(source)) {
        if (key === "version" || key === "reason") return "cutoff";
        if (key === "published_at") return source === "merges" ? "merges" : "cutoff";
      }
      return "item";
    case "total":
    case "roles":
    case "sessions":
    case "others":
      return callMembers[last] === true ? "calls" : "sessions";
    case "cost":
      return "calls";
    case "delivered":
      return "merges";
    case "grades":
    case "record":
    case "per_proof":
      return top;
    default:
      return "item";
  }
}

/** The members of one verdict in either answer, and those whose two leaves are not equal. */
function compare(
  left: Map<string, Leaf>,
  right: Map<string, Leaf>,
  name: Verdicted
): { members: number; hasPayload: boolean; differences: Difference[] } {
  const pointers = [...new Set([...left.keys(), ...right.keys()])].sort();
  let members = 0;
  let hasPayload = false;
  const differences: Difference[] = [];
  for (const at of pointers) {
    const a = left.get(at);
    const b = right.get(at);
    const tokens = a?.tokens ?? b?.tokens ?? [];
    if (owner(tokens) !== name) continue;
    members += 1;
    if (a !== undefined && b !== undefined && canonical(a) === canonical(b)) {
      hasPayload ||=
        tokens[0] !== "sources" &&
        tokens.length > 1 &&
        (numberJSON.isRawJSON(a.value) ||
          typeof a.value === "boolean" ||
          (isReason(a.value) && isReason(b.value)));
      continue;
    }
    differences.push({ pointer: at, dispatch: shown(a), prototype: shown(b) });
  }
  return { members, hasPayload, differences };
}

/** Why one side's `sources.<source>.observed_at` does not follow the window, or null. */
function observedFault(side: string, source: string, read: unknown, options: Options) {
  const observed = member(read, "observed_at");
  const at = instant(observed);
  if (at === null)
    return `${side}'s sources.${source}.observed_at ${JSON.stringify(observed ?? null)} is no time`;
  const end = instant(options.to) ?? 0n;
  if (at <= end)
    return `the window ends at ${options.to}, not before ${side}'s sources.${source}.observed_at ${observed}`;
  return null;
}

function timedPublicationFault(
  side: Side,
  source: "sessions" | "calls",
  read: unknown,
  leaves: ReadonlyMap<string, Leaf>,
  cutoff: Cutoff
) {
  const path = `${side}'s sources.${source}`;
  const version = member(read, "version");
  const published = member(read, "published_at");
  if (version === null || version === undefined) {
    for (const leaf of leaves.values()) {
      if (numberJSON.isRawJSON(leaf.value) && owner(leaf.tokens) === source)
        return `${path}.version is ${described(version)} with known numbers`;
    }
    return published === null
      ? null
      : `${path}.published_at is ${described(published)} without a version`;
  }
  const at = instant(version);
  if (at === null) return `${path}.version ${described(version)} is invalid`;
  if (at > cutoff.at) return `${path}.version ${described(version)} is after cutoff ${cutoff.text}`;
  const publishedAt = instant(published);
  if (publishedAt === null) return `${path}.published_at ${described(published)} is no time`;
  if (at !== publishedAt) return `${path}.published_at and version name different instants`;
  return null;
}

function cutoffCauses(
  source: GatedSource,
  answers: readonly [Answer, Answer],
  options: Options,
  cutoff: Cutoff
) {
  const causes: string[] = [];
  const mergeVersions: string[] = [];
  for (const [side, answer, leaves] of answers) {
    const read = member(answer, "sources", source);
    if (read === null || typeof read !== "object") {
      causes.push(`${side} sends no sources.${source}`);
      continue;
    }
    const fault = observedFault(side, source, read, options);
    if (fault !== null) causes.push(fault);
    const reason = member(read, "reason");
    if (reason !== null)
      causes.push(`${side}'s sources.${source}.reason is ${JSON.stringify(reason ?? "<absent>")}`);
    if (source !== "merges") {
      const publicationFault = timedPublicationFault(side, source, read, leaves, cutoff);
      if (publicationFault !== null) causes.push(publicationFault);
      continue;
    }
    const published = member(read, "published_at");
    if (instant(published) === null)
      causes.push(`${side}'s sources.merges.published_at ${described(published)} is no time`);
    const version = member(read, "version");
    if (isReason(version)) mergeVersions.push(version);
    else causes.push(`${side}'s sources.merges.version ${described(version)} is invalid`);
  }
  const [a, b] = mergeVersions;
  if (a !== undefined && b !== undefined && a !== b) {
    causes.push(
      `sources.merges.version differs: Dispatch ${described(a)}, prototype ${described(b)}`
    );
  }
  return causes;
}

/** Each grade run of a measure with its JSON pointer tokens: `before`, then each item of `runs`. */
function gradeRuns(measure: unknown, at: readonly string[]): [string[], unknown][] {
  const runs = member(measure, "runs");
  const items = Array.isArray(runs)
    ? runs.map((run, index): [string[], unknown] => [[...at, "runs", String(index)], run])
    : [];
  return [[[...at, "before"], member(measure, "before")], ...items];
}

/** Each grade value of the measures: a count of a run or of `before` that is not null, and each `added` that is not null. */
function gradeValues(measures: unknown): string[] {
  if (!Array.isArray(measures)) return [];
  return measures.flatMap((measure, index) => {
    const at = ["grades", "measures", String(index)];
    const values = gradeRuns(measure, at).flatMap(([runAt, run]) =>
      gradeCounts.flatMap((count) => {
        const held = member(run, count);
        return held === null || held === undefined
          ? []
          : [`${pointer([...runAt, count])} ${JSON.stringify(held)}`];
      })
    );
    const added = member(measure, "added");
    if (added !== null && added !== undefined) values.push(pointer([...at, "added"]));
    return values;
  });
}

/** Each null of one side's grades that lacks a nonempty reason on the same run or measure. */
function gradeReasonFaults(side: string, grades: unknown): string[] {
  const measures = member(grades, "measures");
  if (!Array.isArray(measures)) return [];
  const faults: string[] = [];
  for (const [index, measure] of measures.entries()) {
    const at = ["grades", "measures", String(index)];
    for (const [runAt, run] of gradeRuns(measure, at)) {
      const reason = member(run, "reason") ?? null;
      if (isReason(reason)) continue;
      const reasonAt = pointer([...runAt, "reason"]);
      for (const count of gradeCounts) {
        if (member(run, count) !== null) continue;
        const countAt = pointer([...runAt, count]);
        faults.push(
          reason === null
            ? `a null count with a null reason: ${side}'s ${countAt} and ${reasonAt} are null`
            : `${side}'s ${reasonAt} must give a reason when ${countAt} is null`
        );
      }
    }
    const reason = member(measure, "reason") ?? null;
    const reasonAt = pointer([...at, "reason"]);
    const added = member(measure, "added");
    if (added === null || added === undefined) {
      if (!isReason(reason))
        faults.push(
          added === null && reason === null
            ? `a null added with a null reason: ${side}'s ${pointer([...at, "added"])} and ${reasonAt} are null`
            : `${side}'s ${reasonAt} must give a reason when ${pointer([...at, "added"])} is ${described(added)}`
        );
      continue;
    }
    for (const field of addedFields) {
      if (member(added, field) !== null) continue;
      const fieldAt = pointer([...at, "added", field]);
      if (reason === null)
        faults.push(
          `a null field of added with a null reason: ${side}'s ${fieldAt} and ${reasonAt} are null`
        );
      else if (
        !isReason(reason) ||
        !new RegExp(`(^|[^A-Za-z0-9_])${field}($|[^A-Za-z0-9_])`).test(reason)
      )
        faults.push(
          `a null field of added that the reason does not name: ${side}'s ${reasonAt} does not name ${field}, which ${fieldAt} sends as null`
        );
    }
  }
  return faults;
}

/** The values one side holds for a source, the values it sends as null, and the reason beside them. */
function holdings(source: ExpectedSource, answer: unknown) {
  const value = member(answer, source);
  const values: string[] = [];
  const nulls: string[] = [];
  let reason: unknown = member(answer, "sources", source, "reason");
  let reasonAt = `sources.${source}.reason`;
  let needsSourceReason = true;
  if (value === null || value === undefined) {
    nulls.push(value === null ? source : `${source} (absent)`);
  } else if (source === "record") {
    const readings = member(value, "readings");
    if (Array.isArray(readings) && readings.length > 0)
      values.push(`record.readings (${readings.length})`);
    else nulls.push("record.readings");
    reason = member(value, "reason");
    reasonAt = "record.reason";
  } else {
    const measures = member(value, "measures");
    needsSourceReason = !Array.isArray(measures) || measures.length === 0;
    values.push(...gradeValues(measures));
    if (values.length === 0)
      nulls.push(
        Array.isArray(measures)
          ? `/grades/measures (${measures.length} measures, no known count and no added)`
          : `/grades/measures (${described(measures)})`
      );
    reason = member(value, "reason");
    reasonAt = "/grades/reason";
  }
  if (source === "record") {
    const version = member(answer, "sources", "record", "version");
    if (version === null || version === undefined) nulls.push("sources.record.version");
    else values.push(`sources.record.version ${JSON.stringify(version)}`);
  }
  return { values, nulls, reason: reason ?? null, reasonAt, needsSourceReason };
}

/** How one side's answer departs from the state the run expects of a source: each fault. */
function expectationFaults(
  source: ExpectedSource,
  side: string,
  answer: unknown,
  options: Options
): string[] {
  const expected = options.expect[source];
  const faults: string[] = [];
  const read = member(answer, "sources", source);
  const observed = member(read, "observed_at");
  if (expected === "known" || (observed !== null && observed !== undefined)) {
    const fault = observedFault(side, source, read, options);
    if (fault !== null) faults.push(fault);
  }
  const { values, nulls, reason, reasonAt, needsSourceReason } = holdings(source, answer);
  if (expected === "known" && nulls.length > 0)
    faults.push(`known is expected, but ${side} sends null ${nulls.join(", ")}`);
  if (expected === "unavailable" && values.length > 0) {
    const listed =
      values.length > 4 ? [...values.slice(0, 4), `${values.length - 4} more`] : values;
    faults.push(`a value where unavailable is expected: ${side}'s ${listed.join(", ")}`);
  }
  if (nulls.length > 0 && needsSourceReason && !isReason(reason))
    faults.push(
      reason === null
        ? `a null value with a null reason: ${side}'s ${nulls.join(", ")} and ${reasonAt} are null`
        : `${side}'s ${reasonAt} must explain the missing values at ${nulls.join(", ")}`
    );
  if (source === "record" && values.length > 0 && nulls.length === 0 && reason !== null)
    faults.push(`${side}'s record gives readings and a reason`);
  if (source === "grades") faults.push(...gradeReasonFaults(side, member(answer, "grades")));
  return faults;
}

function differing(name: Verdicted, members: number, differences: Difference[]): Verdict {
  return {
    name,
    word: "DIFFERENT",
    detail: `${differences.length} of ${members} members differ`,
    differences,
  };
}

/** What one side's answer gives for the members that `comparable` leaves out: each fault, and each cause of UNKNOWN. */
interface Findings {
  faults: string[];
  unknown: string[];
}

/**
 * Each finding on the parts of `expectedNullParts` in one object of one side's answer. On
 * Dispatch's side each is null and named once in `parts_unknown` beside `modelNetReason`. On the
 * prototype's side each is a number, or a null beside its own reason, which is a cause of UNKNOWN.
 */
function modelPartFindings(
  side: Side,
  object: Record<string, unknown>,
  parts: Record<string, unknown>,
  at: string[],
  found: Findings
) {
  const named = Array.isArray(object.parts_unknown) ? object.parts_unknown : [];
  const namedAt = pointer([...at, "parts_unknown"]);
  for (const part of expectedNullParts) {
    const held = parts[part];
    const heldAt = pointer([...at, "parts", part]);
    const reasons = named
      .filter((entry) => member(entry, "part") === part)
      .map((entry) => member(entry, "reason"));
    const given = reasons.length === 0 ? "no reason" : JSON.stringify(reasons);
    if (side === "Dispatch") {
      if (held !== null)
        found.faults.push(
          `a value where null is expected: Dispatch's ${heldAt} is ${described(held)}`
        );
      else if (reasons.length !== 1 || reasons[0] !== modelNetReason)
        found.faults.push(
          `a null without its reason: Dispatch's ${namedAt} gives ${part} ${given}, where "${modelNetReason}" is expected`
        );
    } else if (held === null) {
      const [reason] = reasons;
      if (reasons.length === 1 && isReason(reason))
        found.unknown.push(
          `the prototype sends null ${heldAt} beside ${namedAt} ${JSON.stringify(reason)}`
        );
      else
        found.faults.push(
          `a null without a reason: the prototype's ${heldAt} is null, and ${namedAt} gives it ${given}`
        );
    } else if (!numberJSON.isRawJSON(held)) {
      found.faults.push(
        `neither a number nor null: the prototype's ${heldAt} is ${described(held)}`
      );
    }
  }
}

/**
 * Each finding on the `work_ms` of the items of one tool list of one side's answer. On Dispatch's
 * side each is null, beside `tools_work_unknown` equal to `toolWorkReason`. On the prototype's
 * side each is a number, or a null beside its own `tools_work_unknown`, which is a cause of UNKNOWN.
 */
function toolWorkFindings(
  side: Side,
  object: Record<string, unknown>,
  tools: unknown[],
  at: string[],
  found: Findings
) {
  const reason = object.tools_work_unknown;
  const reasonAt = pointer([...at, "tools_work_unknown"]);
  const nulls: string[] = [];
  for (const [index, item] of tools.entries()) {
    const held = member(item, "work_ms");
    const heldAt = pointer([...at, "tools", String(index), "work_ms"]);
    if (held === null) nulls.push(heldAt);
    else if (side === "Dispatch")
      found.faults.push(
        `a value where null is expected: Dispatch's ${heldAt} is ${described(held)}`
      );
    else if (!numberJSON.isRawJSON(held))
      found.faults.push(
        `neither a number nor null: the prototype's ${heldAt} is ${described(held)}`
      );
  }
  if (side === "Dispatch") {
    if (reason !== toolWorkReason)
      found.faults.push(
        `a null without its reason: Dispatch's ${reasonAt} is ${described(reason)}, where "${toolWorkReason}" is expected`
      );
    return;
  }
  if (nulls.length === 0) return;
  if (isReason(reason))
    found.unknown.push(
      `the prototype sends null ${nulls.join(", ")} beside ${reasonAt} ${JSON.stringify(reason)}`
    );
  else
    found.faults.push(
      `a null without a reason: the prototype's ${nulls.join(", ")} ${nulls.length === 1 ? "is" : "are"} null, and ${reasonAt} is ${described(reason)}`
    );
}

/** Each fault of one `parts_may_include` of one side's answer: each listed part must be known, listed once, and have a reason. */
function mayIncludeFaults(
  side: Side,
  object: Record<string, unknown>,
  parts: Record<string, unknown>,
  at: string[],
  faults: string[]
) {
  const listed = object.parts_may_include;
  const listAt = pointer([...at, "parts_may_include"]);
  if (!Array.isArray(listed)) {
    faults.push(
      `no list of parts that may include unread time: ${side}'s ${listAt} is ${described(listed)}`
    );
    return;
  }
  const times = new Map<string, number>();
  for (const entry of listed) {
    const part = String(member(entry, "part"));
    times.set(part, (times.get(part) ?? 0) + 1);
    const held = Object.hasOwn(parts, part) ? parts[part] : undefined;
    if (!numberJSON.isRawJSON(held))
      faults.push(
        `a listed part that is not known: ${side}'s ${listAt} names ${part}, and ${pointer([...at, "parts", part])} is ${described(held)}`
      );
    if (!isReason(member(entry, "reason")))
      faults.push(`a listed part without a reason: ${side}'s ${listAt} gives ${part} no reason`);
  }
  for (const [part, count] of times) {
    if (count > 1)
      faults.push(`a part listed twice: ${side}'s ${listAt} names ${part} ${count} times`);
  }
}

/**
 * Checks, in every object of one side's answer, the members that the two servers do not compare:
 * the parts of `expectedNullParts` and `parts_may_include` where the object holds `parts`, and
 * each tool class's `work_ms` where it holds a `tools` list.
 */
function sideFindings(
  side: Side,
  value: unknown,
  at: string[] = [],
  found: Findings = { faults: [], unknown: [] }
): Findings {
  if (Array.isArray(value)) {
    for (const [index, item] of value.entries())
      sideFindings(side, item, [...at, String(index)], found);
    return found;
  }
  if (value === null || typeof value !== "object" || numberJSON.isRawJSON(value)) return found;
  const object = value as Record<string, unknown>;
  const parts = object.parts;
  if (parts !== null && typeof parts === "object" && !Array.isArray(parts)) {
    modelPartFindings(side, object, parts as Record<string, unknown>, at, found);
    mayIncludeFaults(side, object, parts as Record<string, unknown>, at, found.faults);
  }
  if (Array.isArray(object.tools)) toolWorkFindings(side, object, object.tools, at, found);
  for (const key of Object.keys(object).sort())
    sideFindings(side, object[key], [...at, key], found);
  return found;
}

/** The verdict of each source, of `per_proof` and of the members that belong to no source. */
function judge(answers: readonly [Answer, Answer], options: Options, cutoff: Cutoff): Verdict[] {
  const left = leaves(comparable(answers[0][1]));
  const right = leaves(comparable(answers[1][1]));
  const findings = answers.map(([side, answer]) => sideFindings(side, answer));
  const out = new Map<Verdicted, Verdict>();
  const item = compare(left, right, "item");
  const itemFaults = answers.flatMap(([side, answer]) =>
    (["from", "to"] as const).flatMap((bound) => {
      const returned = member(answer, "window", bound);
      return instant(returned) === instant(options[bound])
        ? []
        : [`${side}'s /window/${bound} is ${described(returned)}, expected ${options[bound]}`];
    })
  );
  if (item.differences.length > 0) {
    itemFaults.push(`${item.differences.length} of ${item.members} members differ`);
  }
  out.set("item", {
    name: "item",
    word: itemFaults.length > 0 ? "DIFFERENT" : "EQUAL",
    detail: itemFaults.length > 0 ? itemFaults.join("; ") : `${item.members} members`,
    differences: item.differences,
  });
  const gatedOff: GatedSource[] = [];
  for (const source of gated) {
    const causes = cutoffCauses(source, answers, options, cutoff);
    if (causes.length > 0) gatedOff.push(source);
    const faults = source === "sessions" ? findings.flatMap((found) => found.faults) : [];
    const unknown = source === "sessions" ? findings.flatMap((found) => found.unknown) : [];
    if (faults.length > 0) {
      out.set(source, {
        name: source,
        word: "DIFFERENT",
        detail: faults.join("; "),
        differences: [],
      });
      continue;
    }
    if (causes.length > 0) {
      out.set(source, {
        name: source,
        word: "UNKNOWN",
        detail: [...causes, ...unknown].join("; "),
        differences: [],
      });
      continue;
    }
    const { members, hasPayload, differences } = compare(left, right, source);
    if (differences.length > 0) {
      const verdict = differing(source, members, differences);
      out.set(source, { ...verdict, detail: [verdict.detail, ...unknown].join("; ") });
    } else if (!hasPayload || unknown.length > 0) {
      out.set(source, {
        name: source,
        word: "UNKNOWN",
        detail: [
          hasPayload ? `${members} members equal` : "both answers hold no comparable payload",
          ...unknown,
        ].join("; "),
        differences: [],
      });
    } else {
      out.set(source, {
        name: source,
        word: "EQUAL",
        detail: `${members} members`,
        differences: [],
      });
    }
  }
  const missing = gated.filter(
    (source) => gatedOff.includes(source) || out.get(source)?.word === "UNKNOWN"
  );
  if (missing.length > 0) {
    out.set("per_proof", {
      name: "per_proof",
      word: "UNKNOWN",
      detail: `needs sessions, calls and merges, and ${missing.join(", ")} is UNKNOWN`,
      differences: [],
    });
  } else {
    const { members, hasPayload, differences } = compare(left, right, "per_proof");
    out.set(
      "per_proof",
      differences.length > 0
        ? differing("per_proof", members, differences)
        : {
            name: "per_proof",
            word: hasPayload ? "EQUAL" : "UNKNOWN",
            detail: hasPayload ? `${members} members` : "both answers hold no comparable payload",
            differences: [],
          }
    );
  }
  for (const source of expectable) {
    const faults = answers.flatMap(([side, answer]) =>
      expectationFaults(source, side, answer, options)
    );
    const { members, differences } = compare(left, right, source);
    const expected = options.expect[source];
    if (faults.length === 0 && differences.length === 0) {
      out.set(source, {
        name: source,
        word: "EQUAL",
        detail: `${expected} on both servers, as expected; ${members} members`,
        differences: [],
      });
      continue;
    }
    const parts = [...faults];
    if (differences.length > 0) parts.push(`${differences.length} of ${members} members differ`);
    out.set(source, { name: source, word: "DIFFERENT", detail: parts.join("; "), differences });
  }
  return verdicts.map(
    (name) => out.get(name) ?? { name, word: "UNKNOWN", detail: "not judged", differences: [] }
  );
}

function print(verdict: Verdict) {
  console.log(`verdict ${verdict.name} ${verdict.word}: ${verdict.detail}`);
  const shownLimit = 20;
  for (const difference of verdict.differences.slice(0, shownLimit)) {
    console.log(
      `  ${difference.pointer}: Dispatch ${difference.dispatch}, prototype ${difference.prototype}`
    );
  }
  if (verdict.differences.length > shownLimit)
    console.log(`  … and ${verdict.differences.length - shownLimit} more`);
}

/** Prints the run's last line and exits with its code. */
function finish(all: Verdict[], compared: number): never {
  const named = (word: Word) =>
    all.filter((verdict) => verdict.word === word).map((verdict) => verdict.name);
  const different = named("DIFFERENT");
  const unknown = named("UNKNOWN");
  const listed = [
    different.length > 0 ? `DIFFERENT ${different.join(", ")}` : "",
    unknown.length > 0 ? `UNKNOWN ${unknown.join(", ")}` : "",
  ]
    .filter((part) => part !== "")
    .join("; ");
  if (different.length > 0) {
    console.error(`FAIL experiment-parity: ${listed}`);
    process.exit(1);
  }
  if (unknown.length > 0) {
    console.error(`UNKNOWN experiment-parity: ${listed}`);
    process.exit(2);
  }
  console.log(
    `PASS experiment-parity: ${all.length} verdicts EQUAL over ${compared} compared members`
  );
  process.exit(0);
}

function refusal(reply: Reply): string {
  return `${reply.status} ${reply.code ?? "(no code)"}`;
}

const chosen = options(process.argv.slice(2));
const target = path(chosen);
console.log(`== the read\n${target}`);

const started = new Date();
const cutoff = chosen.cutoff ?? {
  text: started.toISOString(),
  at: BigInt(started.getTime()) * 1_000_000n,
};
let replies: [Reply, Reply | null];
try {
  replies = await Promise.all([
    read(chosen.dispatch, target, chosen.dispatchHeaders),
    chosen.prototype === null
      ? Promise.resolve(null)
      : read(chosen.prototype, target, chosen.prototypeHeaders),
  ]);
} catch (error) {
  console.error(`UNKNOWN experiment-parity: a read failed: ${String(error)}`);
  process.exit(2);
}
const [dispatchReply, prototypeReply] = replies;
const ok = (reply: Reply) => reply.status >= 200 && reply.status < 300;

if (!ok(dispatchReply) || (prototypeReply !== null && !ok(prototypeReply))) {
  console.log(
    `== Dispatch answered ${refusal(dispatchReply)}` +
      (prototypeReply === null ? "" : `, the prototype ${refusal(prototypeReply)}`)
  );
  if (prototypeReply !== null && !ok(dispatchReply) && !ok(prototypeReply)) {
    const same =
      dispatchReply.status === prototypeReply.status && dispatchReply.code === prototypeReply.code;
    const verdict: Verdict = {
      name: "refusal",
      word: same ? "EQUAL" : "DIFFERENT",
      detail: `Dispatch ${refusal(dispatchReply)}, prototype ${refusal(prototypeReply)}`,
      differences: [],
    };
    print(verdict);
    if (!same) {
      console.error("FAIL experiment-parity: the two servers refuse the read differently");
      process.exit(1);
    }
    console.error(
      "UNKNOWN experiment-parity: both servers refused the read alike, so no answer was compared"
    );
    process.exit(2);
  }
  for (const [side, reply] of [
    ["Dispatch", dispatchReply],
    ["the prototype", prototypeReply],
  ] as const) {
    if (reply !== null && !ok(reply))
      console.log(`  ${side}: ${JSON.stringify(reply.body).slice(0, 2000)}`);
  }
  console.error(
    "UNKNOWN experiment-parity: a server refused the read, so its answer was not compared"
  );
  process.exit(2);
}

for (const [side, reply] of [
  ["Dispatch", dispatchReply],
  ["the prototype", prototypeReply],
] as const) {
  if (reply !== null && !reply.parsed) {
    console.error(
      `UNKNOWN experiment-parity: ${side}'s answer is no JSON: ${String(reply.body).slice(0, 2000)}`
    );
    process.exit(2);
  }
}

const dispatchLeaves = leaves(dispatchReply.body);
console.log(`== Dispatch answered ${dispatchLeaves.size} members`);
if (prototypeReply === null) {
  for (const [at, leaf] of [...dispatchLeaves].sort(([a], [b]) => (a < b ? -1 : 1)))
    console.log(`  ${at} = ${shown(leaf)}`);
  console.error(
    "\nUNKNOWN experiment-parity: no --prototype base, so nothing was compared; " +
      "one answer is no comparison."
  );
  process.exit(2);
}
const prototypeLeaves = leaves(prototypeReply.body);
console.log(`== the prototype answered ${prototypeLeaves.size} members`);

const answers = [
  ["Dispatch", dispatchReply.body, dispatchLeaves],
  ["the prototype", prototypeReply.body, prototypeLeaves],
] as const satisfies readonly [Answer, Answer];
for (const [side, , leaves] of answers) {
  if (![...leaves.values()].some((leaf) => numberJSON.isRawJSON(leaf.value))) {
    console.error(
      `UNKNOWN experiment-parity: ${side}'s answer holds no number, so nothing was compared`
    );
    process.exit(2);
  }
}

console.log(
  "== skipped, because only Dispatch sends them: /issues, /pages, /telemetry, and found_by " +
    "and tie_version of each session row in /sessions and /roles/*/top"
);
console.log(
  "== checked on each side alone, not compared: model_work, failed_request_in_model and " +
    "parts_may_include beside each parts, and each tools item's work_ms with tools_work_unknown"
);
console.log("== observed_at, each server's own read time: checked against the window's end");
for (const source of [...gated, ...expectable]) {
  const at = (answer: unknown) =>
    JSON.stringify(member(answer, "sources", source, "observed_at") ?? null);
  console.log(
    `  ${source}: Dispatch ${at(dispatchReply.body)}, prototype ${at(prototypeReply.body)}`
  );
}
console.log(`== session and call publication cutoff ${cutoff.text}`);

console.log("== verdicts");
const all = judge(answers, chosen, cutoff);
for (const verdict of all) print(verdict);
const left = leaves(comparable(dispatchReply.body));
const right = leaves(comparable(prototypeReply.body));
const compared = [...new Set([...left.keys(), ...right.keys()])].filter((at) => {
  const tokens = left.get(at)?.tokens ?? right.get(at)?.tokens ?? [];
  const name = owner(tokens);
  return all.some((verdict) => verdict.name === name && verdict.word !== "UNKNOWN");
}).length;
finish(all, compared);
