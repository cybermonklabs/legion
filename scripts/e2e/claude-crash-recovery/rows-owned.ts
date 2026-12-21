// The rows of claude-crash-recovery from the owned- rows of a Legion-owned recovery record to
// settle-final-no-result, with the checks they share: the stalled-take, taken-incomplete and
// taken-unsaved rows, stop-check-window, stop-check-send, hooks-disabled-input, the fold- rows of a
// running turn's fold and the settle- rows.
// scripts/e2e/docs/claude-crash-recovery.md says what each row and control claims.
import { AssertionError } from "node:assert";
import { createHash, randomUUID } from "node:crypto";
import {
  closeSync,
  existsSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  realpathSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { dirname, join, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  type Case,
  coveragePreconditions,
  dump,
  dumps,
  EVIDENCE,
  Gate,
  get,
  loads,
  monotonic,
  namesTarget,
  next,
  OSError,
  pins,
  READ_CALLS,
  type Rec,
  readText,
  records,
  refuted,
  repr,
  require,
  run,
  SetupError,
  setup,
  sha,
  shellQuote,
  sleep,
  splitlines,
  straceCalls,
  TimeoutError,
  taken,
  time,
  truthy,
  userTexts,
  Wire,
  WRITE_CALLS,
  waitFor,
} from "./harness";
import { firstRestartLine, instant } from "./rows-recovery";
import {
  behindOwnTurn,
  clearReadFault,
  decisionOf,
  failedRows,
  frameOf,
  heldBlocks,
  installRefusingHook,
  journalHandover,
  keptWrites,
  laterFrame,
  loseWrites,
  lostFold,
  lostKilledTurn,
  lostMixedFolds,
  lostPluginPrompt,
  lostTaskNotice,
  lostTurnStart,
  lostUnnamed,
  nextRequest,
  OWNED_SEAMS,
  OWNED_UNREACHED,
  PASS_EPSILON,
  placeReadFault,
  probe,
  Receipts,
  releaseProvider,
  STOP_KINDS,
  STOP_OFFSETS_MS,
  stop,
  stopCase,
  stopCasesHold,
  TAG_BODIES,
  Turns,
  turnEnds,
  witnessed,
} from "./rows-takes";

/** A block of a model request's conversation: role, block type and words. */
type Block = [unknown, unknown, string];

/** A character other than ASCII whitespace: a line that holds one is not blank. */
const BYTE_TEXT = /[^ \t\n\r\v\f]/;

/** The JSON value of each line of data that holds more than ASCII whitespace. */
function jsonLines(data: Buffer | null): Rec[] {
  return splitlines(data ?? Buffer.alloc(0))
    .filter((line) => BYTE_TEXT.test(line.toString("latin1")))
    .map((line) => loads(line));
}

/** A random UUID as 32 hex digits, its dashes left out. */
function hex(): string {
  return randomUUID().replaceAll("-", "");
}

/** The name-based UUID of name in namespace, version 5 with SHA-1 (RFC 4122 §4.3). */
function uuid5(namespace: string, name: string): string {
  const hash = createHash("sha1")
    .update(Buffer.from(namespace.replaceAll("-", ""), "hex"))
    .update(name, "utf8")
    .digest()
    .subarray(0, 16);
  hash[6] = ((hash[6] ?? 0) & 0x0f) | 0x50;
  hash[8] = ((hash[8] ?? 0) & 0x3f) | 0x80;
  const h = hash.toString("hex");
  return `${h.slice(0, 8)}-${h.slice(8, 12)}-${h.slice(12, 16)}-${h.slice(16, 20)}-${h.slice(20)}`;
}

/** value as the reasons print it: a string as it stands, anything else as repr writes it. */
function str(value: unknown): string {
  return typeof value === "string" ? value : repr(value);
}

/** A float as the reasons print it, a whole number with its ".0", which String() drops: the docs,
 * the controls and summarize read the reasons word for word. */
function floatStr(value: number): string {
  return Number.isInteger(value) ? value.toFixed(1) : repr(value);
}

/** The code points of text from start to end, so an excerpt never splits a pair of surrogates. */
function cut(text: string, start: number, end?: number): string {
  if (!/[\uD800-\uDFFF]/.test(text)) return text.slice(start, end);
  return Array.from(text).slice(start, end).join("");
}

/** value rounded to digits decimal places. */
function round(value: number, digits: number): number {
  return Number(value.toFixed(digits));
}

/** The nearest integer to value, a tie to the even one. */
function roundEven(value: number): number {
  const floor = Math.floor(value);
  const rest = value - floor;
  if (rest !== 0.5) return rest < 0.5 ? floor : floor + 1;
  return floor % 2 === 0 ? floor : floor + 1;
}

/** The occurrences of part in text that do not overlap. */
function count(text: string, part: string): number {
  return text.split(part).length - 1;
}

function same(a: unknown, b: unknown): boolean {
  return isDeepStrictEqual(a, b);
}

function has(items: readonly unknown[], item: unknown): boolean {
  return items.some((x) => same(x, item));
}

function indexesOf(items: readonly unknown[], item: unknown): number[] {
  return items.flatMap((x, i) => (same(x, item) ? [i] : []));
}

/** The index of the first item deep-equal to item; where there is none it throws. */
function indexOf(items: readonly unknown[], item: unknown): number {
  const at = items.findIndex((x) => same(x, item));
  if (at < 0) throw new RangeError(`ValueError: ${repr(item)} is not in list`);
  return at;
}

/** The last item; an empty list throws. */
function last<T>(items: readonly T[]): T {
  if (items.length === 0) throw new RangeError("IndexError: list index out of range");
  return items[items.length - 1] as T;
}

function sorted(numbers: readonly number[]): number[] {
  return [...numbers].sort((a, b) => a - b);
}

/** The least of values; an empty list throws. */
function minOf(values: readonly number[]): number {
  if (values.length === 0) throw new RangeError("ValueError: min() arg is an empty sequence");
  return Math.min(...values);
}

/** The greatest of values; an empty list throws. */
function maxOf(values: readonly number[]): number {
  if (values.length === 0) throw new RangeError("ValueError: max() arg is an empty sequence");
  return Math.max(...values);
}

/** value where a row needs it; null there is no failed claim but a TypeError naming what is
 * missing. */
function present<T>(value: T | null, what: string): T {
  if (value === null) throw new TypeError(`${what} is None`);
  return value;
}

/** Whether a Wire's error is a timeout or a system error: a TimeoutError, an OSError, or an error
 * with a code, as Node's system errors carry. */
function osError(error: unknown): boolean {
  return (
    error instanceof TimeoutError ||
    error instanceof OSError ||
    (error instanceof Error && "code" in error)
  );
}

function isDict(value: unknown): value is Rec {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

/** The hook script template with each {name} replaced by its value as a JavaScript string literal. */
function fill(template: string, values: Record<string, string>): string {
  return template.replace(/\{(\w+)\}/g, (whole, name: string) =>
    name in values ? JSON.stringify(values[name]) : whole
  );
}

/** The bytes of the file at path from offset on, as a seek and a read of the rest give them. */
function readFrom(path: string, offset: number): Buffer {
  const fd = openSync(path, "r");
  try {
    const chunks: Buffer[] = [];
    for (let at = offset; ; ) {
      const chunk = Buffer.alloc(1 << 16);
      const n = readSync(fd, chunk, 0, chunk.length, at);
      if (n === 0) break;
      chunks.push(chunk.subarray(0, n));
      at += n;
    }
    return Buffer.concat(chunks);
  } finally {
    closeSync(fd);
  }
}

/** data cut at each \n, the newlines dropped: the last part is what follows the last \n. */
function splitNewlines(data: Buffer): Buffer[] {
  const parts: Buffer[] = [];
  let start = 0;
  for (let at = data.indexOf(0x0a); at >= 0; at = data.indexOf(0x0a, start)) {
    parts.push(data.subarray(start, at));
    start = at + 1;
  }
  parts.push(data.subarray(start));
  return parts;
}

function rowsOf(c: Case): Rec[] {
  return c.nativeRows().map(([, row]) => row);
}

function maxSeq(rows: readonly Rec[]): number {
  let top = 0;
  for (const [i, r] of rows.entries()) {
    const seq = get(r, "seq", 0);
    if (i === 0 || seq > top) top = seq;
  }
  return top;
}

export const OWNED_FIXTURES: Record<string, (c: Case) => Promise<Rec>> = {
  "turn-start": lostTurnStart,
  "unnamed-answer": lostUnnamed,
  fold: lostFold,
  folds: lostMixedFolds,
  "killed-turn": lostKilledTurn,
};
// The fixtures of a turn with no hand-over, which the bridge does not record.
export const UNRECORDED_FIXTURES: Record<string, (c: Case) => Promise<Rec>> = {
  "task-notice": lostTaskNotice,
  "plugin-prompt": lostPluginPrompt,
};

/** The model request's conversation as (role, block type, words) per block: a text block's
 * text, a tool call's id, a tool result's call id. */
function conversation(body: Rec): Block[] {
  const out: Block[] = [];
  for (const message of get(body, "messages", [])) {
    const content = get(message, "content");
    const blocks = typeof content === "string" ? [{ type: "text", text: content }] : content;
    for (const block of truthy(blocks) ? blocks : []) {
      const kind = get(block, "type");
      const words =
        kind === "text"
          ? get(block, "text")
          : kind === "tool_use"
            ? get(block, "id")
            : get(block, "tool_use_id");
      out.push([get(message, "role"), kind, truthy(words) ? words : ""]);
    }
  }
  return out;
}

function resultsOf(row: Rec): Rec[] {
  const content = get(row.message || {}, "content");
  return Array.isArray(content)
    ? content.filter((b) => isDict(b) && get(b, "type") === "tool_result")
    : [];
}

/** How a row of the lost write comes back, if the repair brings it: 'fold', a queued_command
 * attachment of a target, under a uuid of Legion's own; 'cut', the result Claude Code writes for a
 * call a kill cut, under a uuid of Legion's own; 'row', a conversation row under its own uuid; or
 * null, a row Claude Code never shows on its stdout. */
function rowKind(row: Rec, targets: Set<unknown>): string | null {
  const attachment = row.attachment || {};
  if (
    row.type === "attachment" &&
    attachment.type === "queued_command" &&
    targets.has(get(attachment, "source_uuid"))
  ) {
    return "fold";
  }
  if (truthy(row.isSidechain) || truthy(row.isMeta) || !["user", "assistant"].includes(row.type)) {
    return null;
  }
  // An answer Claude Code makes up itself as it resumes a cut turn, which it never shows.
  if (row.type === "assistant" && row.message?.model === "<synthetic>") return null;
  const results = resultsOf(row);
  if (
    results.length > 0 &&
    results.every((b) => dumps(get(b, "content")).includes("[Tool call interrupted"))
  ) {
    return "cut";
  }
  return "row";
}

/** The rows of the transcript that bring want back. */
function foundRows(rows: readonly Rec[], want: Rec, targets: Set<unknown>): Rec[] {
  const kind = rowKind(want, targets);
  if (kind === "fold") {
    const source = want.attachment.source_uuid;
    return rows.filter(
      (r) =>
        r.type === "attachment" &&
        r.attachment?.type === "queued_command" &&
        get(r.attachment || {}, "source_uuid") === source
    );
  }
  if (kind === "cut") {
    const calls = new Set(resultsOf(want).map((b) => get(b, "tool_use_id")));
    return rows.filter(
      (r) =>
        truthy(r.uuid) &&
        r.type === "user" &&
        (r.uuid === want.uuid || resultsOf(r).some((b) => calls.has(get(b, "tool_use_id"))))
    );
  }
  return rows.filter((r) => get(r, "uuid") === want.uuid);
}

async function storeRecords(c: Case): Promise<Rec[]> {
  return jsonLines(await c.row(c.journal));
}

/** The live session after the lost write: a later Send goes on, its row reaches the transcript
 * on a parent the transcript lacks, its model request carries the lost turn from Claude Code's
 * memory, and the lost Send gets no settled line, its row in no synced transcript. Answers the
 * later Send and its model request's conversation, Claude Code's own rendering of the lost turn. */
async function ownedLive(c: Case, frames: Rec[], answers: Rec[]): Promise<[Rec, Block[]]> {
  const later = frameOf(`CF_LATER_${hex()}`);
  const receipts = await Wire.open(c.inbox, { kind: "receipts", id: "fixture-live" });
  c.wires.push(receipts);
  const answer = await c.answer(await c.send(later));
  const number = await turnEnds(c, later.content);
  const blocks = conversation(next(c.requests.filter((r) => r.number === number)).body);
  const lines: Rec[] = [];
  for (;;) {
    try {
      lines.push(await receipts.read(3));
    } catch (error) {
      if (!(osError(error) || error instanceof AssertionError)) throw error;
      break;
    }
  }
  const rows = rowsOf(c);
  const laterRow = rows.find((r) => get(r, "uuid") === later.uuid) ?? null;
  c.fact({
    live_session: {
      later,
      later_answer: answer,
      lost_sends_in_later_request: Object.fromEntries(
        frames.map((f) => [f.uuid, blocks.filter((b) => b[2].includes(f.content)).length])
      ),
      lost_send_answers: answers,
      receipt_lines: lines,
      later_row_parent: laterRow && get(laterRow, "parentUuid"),
      later_row_parent_in_transcript:
        laterRow !== null && rows.some((r) => get(r, "uuid") === get(laterRow, "parentUuid")),
      gated: "live-session part, facts only: the bridge repairs no row while Claude Code lives",
    },
  });
  setup(laterRow, "the later Send's row did not reach the transcript");
  return [later, blocks];
}

/** The kind of a row Claude Code writes and never prints on its stdout, as its own failed write
 * gave it: a hook's non-blocking error or the token reminder (attachments), a turn's closing
 * stop_hook_summary, or the answer Claude Code makes up as it resumes a cut turn. null for any
 * other row. */
function neverPrinted(row: Rec): string | null {
  const attachment = row.attachment?.type;
  if (
    row.type === "attachment" &&
    (attachment === "hook_non_blocking_error" || attachment === "total_tokens_reminder")
  ) {
    return attachment;
  }
  if (row.type === "system" && row.subtype === "stop_hook_summary") return "stop_hook_summary";
  if (row.type === "assistant" && row.message?.model === "<synthetic>") return "<synthetic>";
  return null;
}

/** The walk back by parent from row start of the transcript rows. A parent the transcript lacks
 * is stepped past only where failed, Claude Code's own rows of its failed writes, shows it of a
 * never-printed kind, by the parent that row names; any other missing parent ends the walk.
 * Answers the chain, oldest first, the rows stepped past, the missing row the walk ended at, and
 * the row it came round to again where the parents make a cycle. */
export function parentWalk(
  rows: readonly Rec[],
  failed: readonly Rec[],
  start: unknown
): [string[], Rec[], unknown, unknown] {
  const byUuid = new Map<unknown, Rec>();
  for (const r of rows) if (truthy(r.uuid)) byUuid.set(r.uuid, r);
  const gone = new Map<unknown, Rec>();
  for (const r of failed) if (truthy(r.uuid)) gone.set(r.uuid, r);
  const chain: string[] = [];
  const stepped: Rec[] = [];
  let at = byUuid.get(start);
  while (at !== undefined) {
    if (chain.includes(at.uuid)) return [chain.toReversed(), stepped, null, at.uuid];
    chain.push(at.uuid);
    let parent = get(at, "parentUuid");
    while (truthy(parent) && !byUuid.has(parent)) {
      const missing = gone.get(parent);
      const kind = missing !== undefined && neverPrinted(missing);
      if (!kind || stepped.some((s) => s.uuid === parent)) {
        return [chain.toReversed(), stepped, parent, null];
      }
      stepped.push({ uuid: parent, kind });
      parent = get(missing, "parentUuid");
    }
    at = truthy(parent) ? byUuid.get(parent) : undefined;
  }
  return [chain.toReversed(), stepped, null, null];
}

/** The claim of the transcript once a start repaired the lost write: each lost row back once,
 * labelled as Legion's, a conversation row under the uuid and with the content Claude Code's own
 * failed write gave it, an answer with Claude Code's message id where its line named one and a
 * display identity and no made-up id where it named none, a fold with its prompt and source;
 * every lost conversation row on the walk back by parent from the later Send's row, in order. */
function ownedRepaired(c: Case, frames: Rec[], wanted: Rec[], later: Rec, failed: Rec[]): Rec {
  const targets = new Set(frames.map((f) => f.uuid));
  const rows = rowsOf(c);
  const problems: string[] = [];
  const written = new Map<unknown, Rec[]>();
  for (const want of wanted) {
    const got = foundRows(rows, want, targets);
    const key = get(want, "uuid");
    written.set(key, got);
    if (got.length !== 1) {
      problems.push(
        `lost ${str(rowKind(want, targets))} row ${str(key)} (${str(want.type)}) is in the transcript ${got.length} times`
      );
      continue;
    }
    const row = got[0] as Rec;
    const label = row.legion || {};
    if (label.repair !== "lost_row") {
      problems.push(`row ${str(key)} is not labelled as Legion's lost row: ${repr(label)}`);
    }
    if (rowKind(want, targets) === "fold") {
      const prompt = get(row.attachment || {}, "prompt");
      const wrote = get(want.attachment, "prompt");
      if (!same(prompt, wrote)) {
        problems.push(
          `fold ${str(key)} holds ${cut(dumps(prompt), 0, 200)}, Claude Code wrote ${cut(dumps(wrote), 0, 200)}`
        );
      }
      continue;
    }
    const message = row.message || {};
    const native = want.message || {};
    if (
      rowKind(want, targets) === "row" &&
      !same(get(message, "content"), get(native, "content"))
    ) {
      problems.push(
        `row ${str(key)} holds ${cut(dumps(get(message, "content")), 0, 300)}, Claude Code wrote ${cut(dumps(get(native, "content")), 0, 300)}`
      );
    }
    if (want.type === "assistant" && truthy(native.id) && get(message, "id") !== native.id) {
      problems.push(
        `answer ${str(key)} names message id ${repr(get(message, "id"))}, Claude Code's line named ${repr(native.id)}`
      );
    }
    if (
      want.type === "assistant" &&
      !truthy(native.id) &&
      (truthy(message.id) || !truthy(label.display_id))
    ) {
      problems.push(
        `answer ${str(key)} with no message id has id ${repr(get(message, "id"))} and display identity ${repr(get(label, "display_id"))}`
      );
    }
  }
  // Branch: a repaired conversation row whose own parent, as Claude Code's failed write gave it, is
  // a row of the transcript rests on that row, the actual parent, not on one taken from the order
  // Claude Code showed rows in.
  const presentIds = new Set(rows.map((r) => get(r, "uuid")));
  const branch: string[] = [];
  for (const want of wanted) {
    const got = written.get(get(want, "uuid")) || [];
    const first = got[0];
    if (
      rowKind(want, targets) === "row" &&
      got.length === 1 &&
      first !== undefined &&
      presentIds.has(get(want, "parentUuid")) &&
      get(first, "parentUuid") !== get(want, "parentUuid")
    ) {
      branch.push(
        `row ${str(want.uuid)} (${str(want.type)}) rests on ${str(get(first, "parentUuid"))}, Claude Code gave it parent ${str(want.parentUuid)}, which the transcript holds`
      );
    }
  }
  // Continuity: from the later Send's row back by parent, as Claude Code links the conversation,
  // every lost conversation row comes, in order. The walk steps past a missing row only of a kind
  // Claude Code never prints, as its own failed write shows it; any other missing row ends the
  // chain there, and a loader that carries on past it by file order or time is no proof. Native
  // resume and its next model request judge the same continuity (ownedResume).
  const [chain, stepped, stopAt, cycle] = parentWalk(rows, failed, later.uuid);
  const order: number[] = [];
  const continuity: string[] = [];
  if (truthy(cycle)) {
    continuity.push(
      `the chain back from the later Send's row comes round to row ${str(cycle)} again`
    );
  }
  const missing = failed.find((r) => get(r, "uuid") === stopAt) ?? null;
  const head = chain.length > 0 ? chain[0] : null;
  for (const want of wanted) {
    const got = written.get(get(want, "uuid")) || [];
    const first = got[0];
    if (rowKind(want, targets) === "fold" || got.length !== 1 || first === undefined) continue;
    if (chain.includes(first.uuid)) {
      order.push(chain.indexOf(first.uuid));
    } else if (truthy(stopAt)) {
      continuity.push(
        `lost row ${str(first.uuid)} (${str(want.type)}) is not on the chain back from the later Send's row, which ends at ` +
          `${str(head)} resting on ${str(stopAt)}, a missing row the walk may not step past: ` +
          (missing === null
            ? "no failed write holds it"
            : `Claude Code's ${str(get(missing, "type"))} row` +
              (truthy(missing.subtype) ? ` (${str(missing.subtype)})` : "") +
              (truthy(missing.attachment)
                ? ` (${str(get(missing.attachment || {}, "type"))})`
                : ""))
      );
    } else {
      continuity.push(
        `lost row ${str(first.uuid)} (${str(want.type)}) is not on the chain back from the later Send's row, which ends at ` +
          `${str(head)}` +
          (truthy(cycle) ? `, where it comes round to row ${str(cycle)}` : ", resting on no row")
      );
    }
  }
  if (!same(order, sorted(order))) {
    continuity.push(
      "the lost rows are out of their order on the chain back from the later Send's row"
    );
  }
  return {
    repair_log: splitlines(c.stderr()).filter(
      (l) => l.includes("lost row") || l.includes("repair") || l.includes("no source keeps")
    ),
    rows: wanted.map((w) => ({
      uuid: get(w, "uuid"),
      type: w.type,
      kind: rowKind(w, targets),
      native_parent: get(w, "parentUuid"),
      written: (written.get(get(w, "uuid")) || []).map((r) => ({
        uuid: get(r, "uuid"),
        parent: get(r, "parentUuid"),
        label: get(r, "legion"),
      })),
    })),
    chain_head: chain.slice(0, 3),
    chain_rests_on: stopAt,
    stepped_past: stepped,
    cycle,
    problems,
    continuity,
    branch,
  };
}

/** Native resume and its next model request: a probe Send's request carries the lost turn as
 * Claude Code carried it in its own memory before the restart (live, the later Send's request):
 * each block that names a lost Send, each lost answer's text, call and result, once each, in that
 * order, the later Send after them, and nothing more: no words around a lost Send, no interrupt or
 * task-stopped notice the live session did not carry, and no tool call twice. */
async function ownedResume(
  c: Case,
  frames: Rec[],
  wanted: Rec[],
  later: Rec,
  live: Block[],
  label: string
): Promise<string[]> {
  const probeFrame = frameOf(`CF_PROBE_${hex()}`);
  const answer = await c.answer(await c.send(probeFrame));
  const number = await turnEnds(c, probeFrame.content);
  let blocks = conversation(next(c.requests.filter((r) => r.number === number)).body);
  const own: Block = ["user", "text", probeFrame.content];
  if (has(blocks, own)) blocks = blocks.slice(0, indexOf(blocks, own));
  const laterBlock: Block = ["user", "text", later.content];
  const liveCut = has(live, laterBlock) ? indexOf(live, laterBlock) : live.length;
  const targets = new Set(frames.map((f) => f.uuid));
  const expected: Block[] = [];
  for (const want of wanted) {
    if (want.type === "assistant") {
      expected.push(
        ...conversation({ messages: [want.message] }).filter(
          (b) => b[1] === "text" || b[1] === "tool_use"
        )
      );
    } else if (["row", "cut"].includes(rowKind(want, targets) ?? "")) {
      expected.push(
        ...conversation({ messages: [want.message] }).filter((b) => b[1] === "tool_result")
      );
    }
  }
  for (const frame of frames) {
    expected.push(
      ...live.slice(0, liveCut).filter((b) => b[0] === "user" && b[2].includes(frame.content))
    );
  }
  const problems: string[] = [];
  const order: number[] = [];
  for (const block of expected) {
    const at = indexesOf(blocks, block);
    if (at.length !== 1) {
      problems.push(
        `${str(block[0])} ${str(block[1])} ${repr(cut(block[2], 0, 80))} is in the next model request ${at.length} times`
      );
    } else {
      order.push(at[0] as number);
    }
  }
  for (const frame of frames) {
    const extra = blocks.filter((b) => b[2].includes(frame.content) && !has(expected, b));
    const first = extra[0];
    if (first !== undefined) {
      problems.push(
        `the lost Send ${str(frame.uuid)} reaches the model in a block the live session did not carry: ${repr(cut(first[2], 0, 200))}`
      );
    }
  }
  const laterAt = indexesOf(blocks, laterBlock);
  if (laterAt.length !== 1 || (order.length > 0 && (laterAt[0] as number) < Math.max(...order))) {
    problems.push(
      `the later Send is in the next model request at ${repr(laterAt)}, the lost turn's blocks at ${repr(order)}`
    );
  }
  const liveWords = new Set(live.map((b) => b[2]));
  for (const [, kind, words] of blocks) {
    const lower = words.toLowerCase();
    if (
      kind === "text" &&
      (lower.includes("interrupted") || lower.includes("task stopped")) &&
      !liveWords.has(words)
    ) {
      problems.push(
        `the next model request holds a notice the live session did not: ${repr(cut(words, 0, 200))}`
      );
    }
  }
  const calls = blocks.filter((b) => b[1] === "tool_use").map((b) => b[2]);
  if (calls.length !== new Set(calls).size) {
    problems.push(`a tool call reaches the model twice: ${repr(calls)}`);
  }
  c.fact({
    [label]: { probe: probeFrame, answer, request: number, expected: expected.length, problems },
  });
  return problems;
}

/** The rows of the failed write that Claude Code never shows on its stdout and that no source
 * the repair reads keeps, each as the person meets its loss: recorded for parent review, never as
 * an accepted loss. */
function unshownLost(c: Case, failed: Rec[], frames: Rec[], label: string): Rec[] {
  const targets = new Set(frames.map((f) => f.uuid));
  const presentIds = new Set(rowsOf(c).map((r) => get(r, "uuid")));
  const lost: Rec[] = [];
  for (const row of failed) {
    if (rowKind(row, targets) !== null || !truthy(row.uuid) || presentIds.has(row.uuid)) continue;
    const attachment = row.attachment || {};
    lost.push({
      uuid: row.uuid,
      type: get(row, "type"),
      subtype: get(row, "subtype"),
      attachment: get(attachment, "type"),
      hook: truthy(attachment.hookName) ? attachment.hookName : get(attachment, "hookEvent"),
      meta: get(row, "isMeta"),
      producer:
        `Claude Code's ${str(get(row, "type"))} row` +
        (truthy(attachment) ? ` (${str(get(attachment, "type"))})` : "") +
        (truthy(row.subtype) ? ` (${str(row.subtype)})` : ""),
      text: cut(
        dumps(
          truthy(attachment) ? attachment : truthy(row.content) ? row.content : get(row, "message")
        ),
        0,
        300
      ),
    });
  }
  c.fact({
    [label]: {
      rows: lost,
      sources_inspected: [
        "Claude Code's failed writes (strace)",
        "Claude Code's stdout as the journal's observed rows keep it",
        "the restored and repaired transcript",
        "the provider's requests",
      ],
      person_sees:
        "the resumed session lacks each row: a hook's added context, a reminder or a system line the live session had",
      review: "unresolved for parent review",
    },
  });
  if (lost.length > 0) c.result.unresolved_for_parent_review = lost;
  return lost;
}

/** Each lost Send gets one settled line and, once acknowledged, none again. */
async function settledOnce(c: Case, frames: Rec[], label: string): Promise<string[]> {
  const wanted = new Set<string>(frames.map((f) => f.uuid));
  const got: Record<string, number> = {};
  const problems: string[] = [];
  const wire = await Wire.open(c.inbox, { kind: "receipts", id: label });
  try {
    const end = monotonic() + 60;
    while (monotonic() < end && Object.keys(got).length < wanted.size) {
      let line: Rec;
      try {
        line = await wire.read(Math.max(1, end - monotonic()));
      } catch (error) {
        if (!osError(error)) throw error;
        break;
      }
      c.event("receipt", { line });
      if (line.kind === "settled" && wanted.has(line.uuid)) {
        got[line.uuid] = (got[line.uuid] ?? 0) + 1;
        await wire.send({ kind: "ack", id: line.id, uuid: line.uuid, of: "settled" });
      }
    }
    await sleep(1);
  } finally {
    wire.close();
  }
  for (const attempt of [...wanted].sort()) {
    if (got[attempt] !== 1) {
      problems.push(`the lost Send ${attempt} got ${got[attempt] ?? 0} settled lines`);
    }
  }
  const again = await Wire.open(c.inbox, { kind: "receipts", id: `${label}-again` });
  try {
    let extra: Rec | null;
    try {
      extra = await again.read(2);
    } catch (error) {
      if (!osError(error)) throw error;
      extra = null;
    }
    if (extra !== null && truthy(extra) && wanted.has(extra.uuid)) {
      problems.push(`a settled line came again after its ack: ${repr(extra)}`);
    }
  } finally {
    again.close();
  }
  c.fact({ [label]: { settled: got, problems } });
  return problems;
}

/** The restart that repairs: a fresh workspace from the session table; for a variant, first the
 * start its seam cuts, then a start on the released bridge that finishes the repair. control, where
 * set, is the bridge of the start that finishes it. */
async function ownedRestart(
  c: Case,
  variant: string | null,
  control: string | null = null
): Promise<void> {
  if (variant !== null) {
    const [seam, why] = OWNED_SEAMS[variant] as [string, string];
    const held = variant === "interrupted" ? "sync_held" : null;
    // Once the session table keeps the repair's record unanswered it refuses every append, the
    // capture's start among them, so that start's Claude Code calls its model directly.
    c.capture = variant !== "unanswered";
    await c.start(
      undefined,
      undefined,
      { CF_FAULT: seam },
      undefined,
      undefined,
      "seam",
      undefined,
      held
    );
    c.capture = true;
    c.seam(seam);
    c.result.seam_generations ??= [];
    c.result.seam_generations.push({ generation: c.gen, seam, why_no_release_path: why });
    const repairLog = () =>
      splitlines(c.stderr()).filter((l) => l.includes("lost row") || l.includes("repair"));
    if (held !== null) {
      const events = records(join(c.g, "seams.jsonl")).filter((e) => e.event === held);
      setup(
        (last(events).added || []).some((r: Rec) => r.kind === "repair_done"),
        "the start was not held at its repair's record"
      );
      c.fact({ interrupted_start: { held: last(events), log: repairLog() } });
      await c.killHeld();
    } else {
      await waitFor(
        () => c.stderr().includes("is not durable, so the next start records it"),
        "the start's word that its repair's record is not durable",
        60
      );
      const unanswered = records(join(c.g, "seams.jsonl")).filter(
        (e) => e.event === "append_unanswered"
      );
      setup(unanswered, "the session table did not keep the repair's record unanswered");
      c.fact({
        unanswered_start: {
          appended: last(unanswered),
          store_holds_repair_done: (await storeRecords(c)).some((r) => r.kind === "repair_done"),
          log: repairLog(),
        },
      });
      await c.crash(undefined, false);
    }
  }
  await c.start(undefined, control);
}

/** The lost write's record: Claude Code's own failed rows, the rows the repair must bring back,
 * and what the session table holds of the turn. */
async function ownedLostWrite(c: Case, turn: Rec): Promise<[Rec[], Rec[], Rec[]]> {
  const frames: Rec[] = turn.frames;
  const lost: Rec = turn.lost;
  const seen = witnessed(c, lost, truthy(turn.words) ? turn.words : frames[0]?.content);
  setup(
    seen.native_failed,
    `Claude Code's own write of the turn did not fail: ${dumps({ failed: seen.failed.length, opens: seen.opens_reaching_target.length })}`
  );
  const failed = failedRows(c, lost);
  const targets = new Set(frames.map((f) => f.uuid));
  const wanted = failed.filter((r) => rowKind(r, targets) !== null);
  const durable = await storeRecords(c);
  c.fact({
    lost_write: {
      method: lost.method,
      target: lost.target,
      native_failed: seen.native_failed,
      failed_rows: failed.map((r) => ({
        uuid: get(r, "uuid"),
        type: get(r, "type"),
        kind: rowKind(r, targets),
        parent: get(r, "parentUuid"),
        branch: get(r, "gitBranch"),
        message_id: get(r.message || {}, "id"),
        origin: get(r, "origin"),
        attachment: get(r.attachment || {}, "type"),
      })),
    },
    delivered: frames.map((f) => ({
      frame: f,
      handover: durable.filter((r) => r.kind === "handover" && r.uuid === f.uuid),
      take: durable.filter((r) => r.kind === "take" && r.uuid === f.uuid),
    })),
    recovery_record: durable
      .filter((r) => r.kind === "observed_row")
      .map((r) => ({
        seq: get(r, "seq"),
        row_uuid: get(r, "row_uuid"),
        row: get(r, "row"),
        shown: get(r, "shown"),
      })),
    sources: [
      "the failed writes strace saw: Claude Code's own rows, their parents and branch",
      "the provider's answers and message ids",
      "the frames the fixture sent",
      "the journal's observed rows in the session table: the Legion-owned record",
    ],
  });
  setup(wanted, "no conversation row of the turn is in a failed write");
  return [failed, wanted, durable];
}

/**
 * R, the named test `a Legion-owned recovery record preserves a lost write through every
 * consumer`, for one fixture: the lost write while Claude Code lives, the session going on, a
 * restart, the repair at that start, then each consumer: native resume and its next model request,
 * the launcher's save and restore, and another recovery after a later restart. With control, the
 * start that repairs runs that control's bridge, and claimsBroken names the claims it must each
 * break. act, where set, is a keeper the later restart's restore stands for: 'old-transcript', one
 * that restores the transcript from before the repair and drops the journal's row;
 * 'no-tool-result', one whose transcript lacks the repaired tool result.
 */
export async function owned(
  c: Case,
  fixture: string,
  variant: string | null = null,
  control: string | null = null,
  claimsBroken: readonly string[] = [],
  act: string | null = null
): Promise<void> {
  c.answerWords = true;
  c.result.unreached_consumers = OWNED_UNREACHED;
  await c.prepare(true);
  const turn = await (OWNED_FIXTURES[fixture] as (c: Case) => Promise<Rec>)(c);
  const frames: Rec[] = turn.frames;
  const targets = new Set(frames.map((f) => f.uuid));
  const [failed, wanted, durable] = await ownedLostWrite(c, turn);
  setup(
    !rowsOf(c).some((r) => targets.has(get(r, "uuid")) && r.type === "user"),
    "a row of a lost Send reached the transcript"
  );
  setup(
    durable.some((r) => r.kind === "observed_row"),
    "the session table holds no observed row of the lost turn"
  );
  const [later, live] = await ownedLive(c, frames, turn.answers);
  await c.crash();
  const beforeRepair = (await c.row(c.transcriptPath())) ?? Buffer.alloc(0);
  await ownedRestart(c, variant, control);
  const claims: Record<string, string[]> = {};
  const repair = ownedRepaired(c, frames, wanted, later, failed);
  c.fact({ repair });
  claims.repair = repair.problems;
  claims.continuity = repair.continuity;
  claims.branch = repair.branch;
  unshownLost(c, failed, frames, "unshown_rows");
  claims.settled = await settledOnce(c, frames, "repaired_settled");
  claims.resume = await ownedResume(c, frames, wanted, later, live, "resume");
  await c.crash();
  const saved = jsonLines(await c.row(c.transcriptPath()));
  const held = wanted.every((w) => foundRows(saved, w, targets).length === 1);
  c.fact({ launcher_save: { rows: saved.length, holds_each_lost_row_once: held } });
  claims.save = held
    ? []
    : ["the launcher's save of the transcript does not hold each repaired row once"];
  if (act === "old-transcript") {
    c.transcriptRow = beforeRepair;
    c.journalRow = Buffer.alloc(0);
  } else if (act === "no-tool-result") {
    const data = (await c.row(c.transcriptPath())) ?? Buffer.alloc(0);
    c.transcriptRow = Buffer.concat(
      splitlines(data, true).filter(
        (line) =>
          !(
            BYTE_TEXT.test(line.toString("latin1")) &&
            resultsOf(loads(line)).length > 0 &&
            truthy(get(loads(line), "legion"))
          )
      )
    );
  }
  await c.start();
  const log = c.stderr();
  const laterProblems: string[] = [];
  if (log.includes("lost rows into")) {
    laterProblems.push(
      `a later start wrote lost rows again: ${next(splitlines(log).filter((l) => l.includes("lost rows into")))}`
    );
  }
  if (c.committed("handover").some(([, r]) => targets.has(get(r, "uuid")))) {
    laterProblems.push("a later start handed a lost Send over again");
  }
  const laterRepair = ownedRepaired(c, frames, wanted, later, failed);
  c.fact({ later_recovery: laterRepair });
  claims.later = [
    ...laterProblems,
    ...laterRepair.problems,
    ...(await ownedResume(c, frames, wanted, later, live, "later_resume")),
  ];
  claims.later_continuity = laterRepair.continuity;
  c.fact({ claims });
  let problems: string[];
  if (claimsBroken.length > 0) {
    problems = claimsBroken.every((k) => truthy(claims[k]))
      ? claimsBroken.flatMap((k) => claims[k] as string[])
      : [];
  } else {
    problems = Object.values(claims).flat();
  }
  require(problems.length ===
    0, `the repaired lost write fails its consumers: ${problems.join(" | ")}`);
}

const GAP_NAMESPACE = "ac30e1cd-f0c8-4d4b-b17e-33c77f2ee981";
const MESSAGE_TYPES: readonly unknown[] = ["user", "assistant", "attachment", "system"];

export function loaderWalk(rows: readonly Rec[], start: unknown): Rec[] {
  const byId = new Map<unknown, Rec>();
  for (const r of rows) if (truthy(r.uuid) && MESSAGE_TYPES.includes(r.type)) byId.set(r.uuid, r);
  const chain: Rec[] = [];
  const seen = new Set<unknown>();
  let at: Rec | null = byId.get(start) ?? null;
  while (at !== null && !seen.has(at.uuid)) {
    const here: Rec = at;
    seen.add(here.uuid);
    chain.push(here);
    let parent: Rec | null = byId.get(get(here, "parentUuid")) ?? null;
    if (parent === null || seen.has(parent.uuid)) {
      const side = get(here, "isSidechain", false);
      let nearest: Rec | null = null;
      let nearestGap = 0;
      for (const r of byId.values()) {
        if (
          seen.has(r.uuid) ||
          get(r, "isSidechain", false) !== side ||
          !truthy(r.timestamp) ||
          !truthy(here.timestamp)
        ) {
          continue;
        }
        const gap = instant(here.timestamp) - instant(r.timestamp);
        if (!(gap >= 0 && gap <= 5)) continue;
        if (nearest === null || gap < nearestGap) {
          nearest = r;
          nearestGap = gap;
        }
      }
      parent = nearest;
    }
    at = parent;
  }
  return chain.toReversed();
}

export function loaderLeaf(rows: readonly Rec[]): unknown {
  const main = rows.filter(
    (r) => truthy(r.uuid) && MESSAGE_TYPES.includes(r.type) && !truthy(r.isSidechain)
  );
  const byId = new Map<unknown, Rec>();
  for (const r of main) byId.set(r.uuid, r);

  const descends = (row: Rec | undefined, ancestor: unknown): boolean => {
    const seen = new Set<unknown>();
    let at = row;
    while (at !== undefined && !seen.has(at.uuid)) {
      if (at.uuid === ancestor) return true;
      seen.add(at.uuid);
      at = byId.get(get(at, "parentUuid"));
    }
    return false;
  };

  if (main.length === 0) return null;
  const lastRow = last(main);
  const checkpoints = rows.filter((r) => r.type === "last-prompt" && Object.hasOwn(r, "leafUuid"));
  let leaf: Rec | undefined = lastRow;
  if (checkpoints.length > 0) {
    const checkpoint = last(checkpoints);
    const named = byId.get(get(checkpoint, "leafUuid"));
    const explicit =
      truthy(checkpoint.explicit) && indexOf(rows, checkpoint) > indexOf(rows, lastRow);
    if (named !== undefined) {
      leaf = !explicit && descends(lastRow, named.uuid) ? lastRow : named;
    }
  } else {
    let newest = main[0] as Rec;
    for (const r of main) if (get(r, "timestamp", "") > get(newest, "timestamp", "")) newest = r;
    if (!same(newest, lastRow)) {
      const descendants = main.filter((r) => !same(r, lastRow) && descends(r, lastRow.uuid));
      if (descendants.length > 0) {
        let latest = descendants[0] as Rec;
        for (const r of descendants) {
          if (get(r, "timestamp", "") >= get(latest, "timestamp", "")) latest = r;
        }
        leaf = latest;
      }
    }
  }
  const seen = new Set<unknown>();
  while (leaf !== undefined && !seen.has(leaf.uuid)) {
    if (leaf.type === "user" || leaf.type === "assistant") return leaf.uuid;
    seen.add(leaf.uuid);
    leaf = byId.get(get(leaf, "parentUuid"));
  }
  return null;
}

function ownedGapRows(
  c: Case,
  rows: Rec[],
  wanted: Rec[],
  later: Rec | null,
  durable: Rec[]
): string[] {
  const observed = new Set(
    durable.filter((r) => r.kind === "observed_row").map((r) => get(r, "row_uuid"))
  );
  const presentIds = new Set(rows.filter((r) => truthy(r.uuid)).map((r) => r.uuid));
  const native = rows.filter(
    (r) =>
      truthy(r.uuid) &&
      MESSAGE_TYPES.includes(r.type) &&
      !truthy(r.isSidechain) &&
      !truthy(r.legion)
  );
  const expected: [Rec, Rec][] = [];
  const problems: string[] = [];
  // descendants outlives the loop, so the loader check below reads those of the last child this
  // loop reached, whichever gap it checks.
  let descendants = new Set<unknown>();
  for (const child of native) {
    const missing = get(child, "parentUuid");
    if (!truthy(missing) || presentIds.has(missing) || observed.has(missing)) continue;
    descendants = new Set([child.uuid]);
    for (let i = 0; i < rows.length; i++) {
      const within = descendants;
      const expanded = new Set([
        ...within,
        ...rows.filter((r) => within.has(get(r, "parentUuid"))).map((r) => get(r, "uuid")),
      ]);
      if (expanded.size === within.size) break;
      descendants = expanded;
    }
    const outside = descendants;
    const candidates = rows.filter(
      (r) =>
        truthy(r.uuid) &&
        MESSAGE_TYPES.includes(r.type) &&
        !truthy(r.isSidechain) &&
        !outside.has(r.uuid) &&
        truthy(r.timestamp) &&
        instant(r.timestamp) <= instant(child.timestamp) &&
        r.legion?.repair !== "gap_row"
    );
    let parent: Rec | null = null;
    let parentAt = 0;
    for (const r of candidates) {
      const at = instant(r.timestamp);
      if (parent === null || at > parentAt) {
        parent = r;
        parentAt = at;
      }
    }
    if (parent !== null && instant(child.timestamp) - instant(parent.timestamp) > 5) {
      expected.push([child, parent]);
    }
  }
  const gaps = rows.filter((r) => r.legion?.repair === "gap_row");
  if (gaps.length !== expected.length) {
    problems.push(`the transcript holds ${gaps.length} gap rows, expected ${expected.length}`);
  }
  const log = c.stderr();
  const done = records(c.journal).filter((r) => r.kind === "repair_done");
  for (const [child, parent] of expected) {
    const key = uuid5(GAP_NAMESPACE, child.uuid);
    const matches = gaps.filter((r) => get(r, "uuid") === key);
    const gap = matches[0];
    if (matches.length !== 1 || gap === undefined) {
      problems.push(
        `gap ${key} before ${str(child.uuid)} is in the transcript ${matches.length} times`
      );
      continue;
    }
    const fields: Rec = {
      type: "system",
      subtype: "informational",
      level: "info",
      isMeta: false,
      isSidechain: false,
      parentUuid: parent.uuid,
      legion: { repair: "gap_row", missing: child.parentUuid },
    };
    for (const [field, value] of Object.entries(fields)) {
      if (!same(get(gap, field), value)) {
        problems.push(`gap ${key} ${field} = ${repr(get(gap, field))}, expected ${repr(value)}`);
      }
    }
    if (typeof gap.content !== "string" || !gap.content.trim()) {
      problems.push(`gap ${key} content is not a nonempty string`);
    }
    if (
      roundEven(instant(gap.timestamp) * 1000) !==
      roundEven(instant(child.timestamp) * 1000) - 1
    ) {
      problems.push(`gap ${key} is not timed 1 ms before its child`);
    }
    if (count(log, `writes Legion's gap row ${key}`) !== 1) {
      problems.push(`the start did not log gap ${key} once`);
    }
    if (!done.some((r) => (r.rows || []).includes(key))) {
      problems.push(`no repair_done record names gap ${key}`);
    }
    const walked = loaderWalk(rows, child.uuid);
    const at = walked.findIndex((r) => r.uuid === key);
    // Claude Code writes a prompt's attachments in the prompt's own millisecond, so its step past
    // the missing parent passes through them before it reaches the gap row timed 1 ms earlier.
    if (at < 0 || walked.slice(at + 1).some((r) => !descendants.has(r.uuid))) {
      problems.push(`the loader does not step from ${str(child.uuid)} to its gap row ${key}`);
    }
    if (later !== null && child.uuid === later.uuid) {
      if (parent.uuid !== last(wanted).uuid) {
        problems.push(
          `the later Send gap rests on ${str(parent.uuid)}, not the last repaired row ${str(last(wanted).uuid)}`
        );
      }
      if (presentIds.has(child.parentUuid)) {
        problems.push("the later Send no longer names its absent native parent");
      }
      const repairedOrder = walked
        .filter((r) => r.legion?.repair === "lost_row")
        .map((r) => r.uuid);
      const expectedOrder = wanted
        .filter((r) => r.type === "user" || r.type === "assistant")
        .map((r) => r.uuid);
      if (!same(repairedOrder, expectedOrder)) {
        problems.push(
          `the gap walk holds repaired rows ${repr(repairedOrder)}, expected ${repr(expectedOrder)}`
        );
      }
    }
  }
  if (later !== null && expected.length !== 1) {
    problems.push(`the 30 s fixture needs one gap, not ${expected.length}`);
  }
  c.fact({
    gap_rows: {
      expected: expected.map(([r, p]) => ({ child: r.uuid, parent: p.uuid })),
      rows: gaps,
      problems,
    },
  });
  return problems;
}

function ownedGapLeaf(c: Case, rows: Rec[], wanted: Rec[]): string[] {
  const leaves = rows.filter((r) => r.legion?.repair === "leaf");
  const bare = rows.filter((r) => !has(leaves, r));
  const conversationRows = bare.filter(
    (r) =>
      (r.type === "user" || r.type === "assistant") && !truthy(r.isSidechain) && truthy(r.timestamp)
  );
  if (conversationRows.length === 0) {
    throw new RangeError("ValueError: max() arg is an empty sequence");
  }
  let newest = conversationRows[0] as Rec;
  for (const r of conversationRows) {
    if (instant(r.timestamp) >= instant(newest.timestamp)) newest = r;
  }
  const reached = new Set(loaderWalk(rows, newest.uuid).map((r) => r.uuid));
  const required = wanted
    .filter((r) => r.type === "user" || r.type === "assistant")
    .map((r) => r.uuid);
  const natural = loaderLeaf(bare);
  const need = natural !== newest.uuid && required.every((id) => reached.has(id));
  const problems: string[] = [];
  if (leaves.length !== Number(need)) {
    problems.push(
      `the transcript holds ${leaves.length} Legion leaf rows; expected ${Number(need)} (native leaf ${str(natural)}, newest ${str(newest.uuid)})`
    );
  }
  if (leaves.length > 0) {
    if (!same(leaves, [last(rows)]) || leaves[0]?.leafUuid !== newest.uuid) {
      problems.push(
        `the Legion last-prompt is not the last line naming newest row ${str(newest.uuid)}`
      );
    }
    if (count(c.stderr(), `writes Legion's last-prompt row naming row ${str(newest.uuid)}`) !== 1) {
      problems.push("the leaf row has no matching single bridge log line");
    }
  }
  c.fact({
    leaf_rows: { native_leaf: natural, newest: newest.uuid, needed: need, rows: leaves, problems },
  });
  return problems;
}

async function ownedGapResume(
  c: Case,
  wanted: Rec[],
  later: Rec | null,
  label: string,
  latest: Rec | null = null
): Promise<string[]> {
  const gapTexts = rowsOf(c)
    .filter(
      (row) =>
        row.legion?.repair === "gap_row" && typeof row.content === "string" && row.content.trim()
    )
    .map((row) => row.content as string);
  const probeFrame = frameOf(`CF_PROBE_${hex()}`);
  const answer = await c.answer(await c.send(probeFrame));
  const number = await turnEnds(c, probeFrame.content);
  const body = next(c.requests.filter((r) => r.number === number)).body;
  const blocks = conversation(body);
  const expected: Block[] = wanted.flatMap((row) =>
    conversation({ messages: [row.message] }).filter(
      (b) => b[1] === "text" || b[1] === "tool_use" || b[1] === "tool_result"
    )
  );
  if (later !== null) expected.push(["user", "text", later.content]);
  const tail = latest !== null ? conversation({ messages: [latest.message] }) : [];
  expected.push(...tail.filter((b) => !has(expected, b)));
  const problems: string[] = [];
  const order: number[] = [];
  for (const block of expected) {
    const at = indexesOf(blocks, block);
    if (at.length !== 1) {
      problems.push(
        `${str(block[0])} ${str(block[1])} ${repr(cut(block[2], 0, 80))} is in the next model request ${at.length} times`
      );
    } else {
      order.push(at[0] as number);
    }
  }
  if (!same(order, sorted(order))) {
    problems.push(`the lost blocks are out of order in the resumed request: ${repr(order)}`);
  }
  const requestJson = dumps(body);
  const hiddenTexts = [...gapTexts.map((text) => dumps(text).slice(1, -1)), "gap_row", '"legion"'];
  for (const hidden of hiddenTexts) {
    if (requestJson.includes(hidden)) {
      problems.push(`the resumed request exposes gap-row text ${repr(hidden)}`);
    }
  }
  const lastLost = order.length > 0 ? Math.max(...order) : -1;
  const probeBlock: Block = ["user", "text", probeFrame.content];
  const probeAt = indexesOf(blocks, probeBlock);
  if (probeAt.length !== 1 || (probeAt[0] as number) <= lastLost) {
    problems.push(
      `the probe is at ${repr(probeAt)}, not after the restored turn at ${repr(order)}`
    );
  }
  if (latest !== null && probeAt.length === 1) {
    // The probe's own message opens with the reminders Claude Code adds to a prompt, so the turn
    // before the probe is the messages before the probe's.
    const messages: Rec[] = get(body, "messages", []);
    const own = next(
      messages.flatMap((m, i) => (has(conversation({ messages: [m] }), probeBlock) ? [i] : []))
    );
    const beforeProbe = conversation({ messages: messages.slice(0, own) }).filter((b) =>
      truthy(b[2])
    );
    if (tail.length === 0 || beforeProbe.length === 0 || !same(last(beforeProbe), last(tail))) {
      problems.push(
        `the resumed request does not end before the probe with newest row ${str(latest.uuid)}`
      );
    }
  }
  c.fact({ [label]: { probe: probeFrame, answer, request: number, expected, blocks, problems } });
  return problems;
}

export async function ownedGap(c: Case, persistent = false): Promise<void> {
  c.answerWords = true;
  c.result.unreached_consumers = OWNED_UNREACHED;
  await c.prepare(true);
  let later: Rec | null = null;
  let turn: Rec;
  if (persistent) {
    c.tool = true;
    c.newAttempt();
    // The restore needs the session's row: the keeper's save of the transcript before the fault.
    await c.awaitSave();
    const lost = loseWrites(c, "shm");
    let answer: Rec;
    try {
      answer = await c.answer(await c.send());
      await turnEnds(c, c.token);
      const top = maxSeq(records(c.journal));
      await waitFor(
        async () => maxSeq(await storeRecords(c)) >= top,
        "the persistent lost turn in the journal store",
        30
      );
      await c.crash(undefined, undefined, true);
    } finally {
      keptWrites(c, lost);
      c.tool = false;
    }
    turn = { frames: [c.frame], lost, answers: [answer] };
    const seen = witnessed(c, lost, c.token);
    setup(
      seen.writes === seen.failed.length,
      "a transcript write succeeded while the persistent fault held the path"
    );
    c.fact({
      persistent_failure: {
        began: lost.began,
        ended_after_kill: lost.ended,
        writes: seen.writes,
        failed: seen.failed.length,
        restored_path_only_after_kill: true,
      },
    });
  } else {
    turn = await lostTurnStart(c);
    await sleep(30);
    [later] = await ownedLive(c, turn.frames, turn.answers);
    await c.crash();
  }
  const [failed, wanted, durable] = await ownedLostWrite(c, turn);
  const restored = jsonLines(await c.row(c.transcriptPath()));
  const observed = new Set(
    durable.filter((r) => r.kind === "observed_row").map((r) => get(r, "row_uuid"))
  );
  const checkpoints = restored.filter((r) => r.type === "last-prompt" && truthy(r.leafUuid));
  const restoredIds = new Set(restored.map((r) => get(r, "uuid")));
  const checkpoint = checkpoints.length > 0 ? last(checkpoints) : null;
  const checkpointRow =
    checkpoint === null
      ? null
      : (restored.find((r) => get(r, "uuid") === checkpoint.leafUuid) ?? null);
  const olderLeaf =
    checkpointRow !== null &&
    truthy(checkpointRow.timestamp) &&
    instant(checkpointRow.timestamp) <
      minOf(wanted.filter((r) => truthy(r.timestamp)).map((r) => instant(r.timestamp)));
  const after = checkpoint !== null ? restored.slice(indexOf(restored, checkpoint) + 1) : [];
  const missingAfter = after.filter(
    (r) =>
      truthy(r.uuid) &&
      MESSAGE_TYPES.includes(r.type) &&
      !truthy(r.isSidechain) &&
      truthy(r.parentUuid) &&
      !restoredIds.has(r.parentUuid) &&
      !observed.has(r.parentUuid)
  );
  const case2 = olderLeaf && missingAfter.length > 0;
  c.fact({
    restored_shape: {
      persistent,
      checkpoint,
      older_leaf: olderLeaf,
      case2,
      missing_after: missingAfter.map((r) => r.uuid),
      rows: restored,
    },
  });

  const restoredSnapshot = (): Rec => {
    const raw = readFileSync(c.transcriptPath());
    const actual = jsonLines(raw);
    setup(
      same(actual, restored),
      "the launcher's restore differs from the recorded pre-repair shape"
    );
    c.fact({ restored_before_repair: { sha256: sha(raw), rows: actual } });
    return { restored_before_repair_sha256: sha(raw) };
  };
  c.afterRestore.push(restoredSnapshot);
  if (later !== null) {
    const laterUuid = later.uuid;
    const laterRow = next(restored.filter((r) => get(r, "uuid") === laterUuid));
    const delay =
      instant(laterRow.timestamp) -
      maxOf(wanted.filter((r) => truthy(r.timestamp)).map((r) => instant(r.timestamp)));
    setup(delay >= 30, `the later Send was only ${delay.toFixed(3)} s after the lost turn`);
    const missing = failed.find((r) => get(r, "uuid") === get(laterRow, "parentUuid")) ?? null;
    setup(
      missing !== null && neverPrinted(missing) === "stop_hook_summary",
      "the later Send does not rest on the failed stop_hook_summary"
    );
    c.fact({ later_after_lost_s: delay });
  }
  await c.start();
  const rows = rowsOf(c);
  const claims: Record<string, string[]> = {
    gap: ownedGapRows(c, rows, wanted, later, durable),
    leaf: ownedGapLeaf(c, rows, wanted),
  };
  const newestId = c.result.facts.leaf_rows.newest;
  const newest = next(rows.filter((r) => get(r, "uuid") === newestId));
  claims.settled = await settledOnce(c, turn.frames, "repaired_settled");
  claims.resume = await ownedGapResume(c, wanted, later, "resume", newest);
  await c.crash();
  const saved = jsonLines(await c.row(c.transcriptPath()));
  const targets = new Set(turn.frames.map((f: Rec) => f.uuid));
  claims.save = wanted.every((w) => foundRows(saved, w, targets).length === 1)
    ? []
    : ["the launcher save lost or duplicated a repaired row"];
  await c.start();
  claims.repeat = c.stderr().includes("writes Legion's")
    ? ["a later start wrote a repair again"]
    : [];
  claims.later_resume = await ownedGapResume(c, wanted, later, "later_resume");
  c.fact({ claims });
  require(Object.values(claims).flat().length ===
    0, `the repaired gap fails its consumers: ${repr(claims)}`);
}

export function gapHeadResults(root: string, head: string | null): void {
  require(truthy(head) &&
    readText(join(root, "head.txt")).trim() ===
      head, "the head control evidence does not name the requested pre-gap product head");
  for (const version of Object.values(pins()).sort()) {
    const base = join(root, `native-${version}`);
    const inputs = loads(readText(join(base, "inputs.json")));
    require(inputs.head ===
      head, `${version}: the recorded binary head differs from the pre-gap head`);
    const late = loads(readText(join(base, "owned-late30", "result.json")));
    const lateFacts = late.facts;
    const lateClaims = lateFacts.claims;
    require(late.outcome === "fail" &&
      get(late, "error", "").includes(
        "AssertionError: the repaired gap fails its consumers:"
      ), `${version}: late30 did not fail its behavioral assertion`);
    require(!truthy(get(late, "cleanup_error")), `${version}: late30 also failed cleanup`);
    require(truthy(lateClaims.gap) &&
      truthy(lateClaims.resume) &&
      !truthy(
        lateFacts.gap_rows.rows
      ), `${version}: late30 did not fail both the missing-gap and resumed-request comparisons`);
    require(Object.entries(lateClaims)
      .filter(([k]) => !["gap", "leaf", "resume", "later_resume"].includes(k))
      .flatMap(([, ps]) => ps as unknown[]).length ===
      0, `${version}: late30 failed outside its pre-gap comparisons`);
    const resumed = lateFacts.resume;
    const expected: unknown[][] = resumed.expected;
    const blocks: unknown[][] = resumed.blocks;
    const laterAt = expected.findIndex(
      (b) => same(b.slice(0, 2), ["user", "text"]) && (b[2] as string).startsWith("CF_LATER_")
    );
    require(laterAt >= 0 &&
      blocks.filter((b) => same(b, expected[laterAt])).length === 1 &&
      expected.slice(0, laterAt).every((b) => !has(blocks, b)) &&
      !blocks.some((b) =>
        (b[2] as string).includes("CRASH_FIXTURE_BASELINE")
      ), `${version}: the pre-gap request is not LATER alone with its answer`);
    console.log(
      dumps({
        pin: version,
        control: "late30/pre-gap-head",
        failing_comparisons: { gap: lateClaims.gap, resume: lateClaims.resume },
      })
    );
    const persistent = loads(readText(join(base, "owned-persistent", "result.json")));
    require(!truthy(
      get(persistent, "cleanup_error")
    ), `${version}: persistent also failed cleanup`);
    const facts = persistent.facts;
    const claims = facts.claims;
    const case2 = facts.restored_shape.case2;
    if (truthy(case2)) {
      require(persistent.outcome === "fail" &&
        get(persistent, "error", "").includes(
          "AssertionError: the repaired gap fails its consumers:"
        ) &&
        truthy(
          claims.resume
        ), `${version}: persistent case 2 did not fail the resumed-request comparison`);
    } else {
      require(persistent.outcome === "pass" &&
        Object.values(claims).flat().length ===
          0, `${version}: persistent without case 2 must pass, not count as a killed control`);
    }
    console.log(
      dumps({
        pin: version,
        control: "persistent/pre-gap-head",
        case2,
        failing_comparisons: truthy(case2) ? claims.resume : [],
        killed: case2,
      })
    );
  }
}

/** A turn with no hand-over whose write Claude Code lost: the bridge records none of its rows, so
 * the restart brings none back, and the row fails, naming what the session lost. */
export async function ownedUnrecorded(c: Case, fixture: string): Promise<void> {
  c.answerWords = true;
  await c.prepare(true);
  const turn = await (UNRECORDED_FIXTURES[fixture] as (c: Case) => Promise<Rec>)(c);
  const [failed, wanted, durable] = await ownedLostWrite(c, turn);
  const recorded = durable.filter(
    (r) => r.kind === "observed_row" && wanted.some((w) => get(r, "row_uuid") === get(w, "uuid"))
  );
  await c.crash();
  await c.start();
  const rows = rowsOf(c);
  const missing = wanted.filter((w) => foundRows(rows, w, new Set()).length !== 1);
  const probeFrame = frameOf(`CF_PROBE_${hex()}`);
  await c.answer(await c.send(probeFrame));
  const number = await turnEnds(c, probeFrame.content);
  const blocks = conversation(next(c.requests.filter((r) => r.number === number)).body);
  const textsOf = (w: Rec) =>
    conversation({ messages: [w.message] })
      .filter((b) => b[1] === "text")
      .map((b) => b[2]);
  const lostWords = missing.flatMap(textsOf);
  unshownLost(c, failed, [], "unshown_rows");
  c.fact({
    unrecorded: {
      observed_rows_recorded: recorded.length,
      restart_log: splitlines(c.stderr()).filter((l) => l.includes("lost row")),
      missing: missing.map((w) => ({
        uuid: get(w, "uuid"),
        type: w.type,
        origin: get(w, "origin"),
        words: textsOf(w).map((words) => cut(words, 0, 200)),
      })),
      missing_from_next_request: lostWords
        .filter((x) => !blocks.some((b) => x === b[2]))
        .map((x) => cut(x, 0, 200)),
      gated: "the bridge records no turn without a hand-over",
    },
  });
  require(missing.length ===
    0, "the bridge records no turn without a hand-over: the restart brought back none of the lost turn; " +
    `the session lost ${missing.map((w) => `${str(w.type)} ${str(get(w, "uuid"))}`).join("; ")}`);
}

// The words of the report of a take a restart found with its turn incomplete, as
// Dispatch shows them on a Send's card, its live row and its inbox thread.
const STOPPED_TURN_TEXT =
  "Taken by the session; the session stopped before this turn finished. The session may have started tools that " +
  "Legion could not record. The restarted session's history does not hold this message.";
const UNSAVED_TURN_TEXT =
  "Taken by the session; its transcript record was not saved. It may have started these tools: Bash. The restarted " +
  "session's history does not hold this message.";

/** The words Dispatch shows of a take's report: takenText of packages/dispatch/web, run under
 * bun on the report the bridge gave. Dispatch's card, row and thread are not served here. */
async function takenText(c: Case, report: Rec): Promise<string> {
  const root = resolve(dirname(realpathSync(import.meta.path)), "..", "..", "..");
  const script = `import {takenText} from ${dumps(join(root, "packages/dispatch/web/src/features/conversation/attempt-outcome.ts"))}; console.log(takenText(JSON.parse(process.env.CF_REPORT)))`;
  const env: Record<string, string> = {};
  for (const [key, value] of Object.entries(process.env)) if (value !== undefined) env[key] = value;
  env.CF_REPORT = dumps(report);
  const done = await run([c.args.bun, "-e", script], { env, cwd: root, timeout: 60 });
  setup(done.returncode === 0, `takenText did not run: ${cut(done.stderr.toString(), -500)}`);
  return done.stdout.toString().trim();
}

/** The claim of a restart that takes the Send with its turn incomplete: the restart says so, no
 * hand-over, an offer of the Send again answered with the report of that take, whose words are
 * expected, never that it recorded no tool use, and the tool requests it recorded are tools. */
async function takenClaim(c: Case, expected: string, tools: string[]): Promise<void> {
  const line = await firstRestartLine(c, "the restart decision");
  const offer = await c.answer(await c.send());
  const report: Rec = truthy(offer.taken) ? offer.taken : {};
  const text = truthy(report) ? await takenText(c, report) : null;
  c.fact({
    taken_claim: {
      restart: line,
      offer,
      report,
      text,
      handovers: c.appendedHandovers().length,
    },
  });
  require(line.includes(
    "with its turn incomplete"
  ), `the restart did not take the Send with its turn incomplete: ${line}`);
  require(c.appendedHandovers().length === 0, "the restart handed the Send over again");
  require(report.reason === "turn_incomplete" &&
    same(
      truthy(report.tools) ? report.tools : [],
      tools
    ), `the offer again carried no report of a take with its turn incomplete naming ${repr(tools)}: ${repr(offer)}`);
  require(text === expected &&
    !text.includes(
      "It recorded no tool use."
    ), `the report reads ${repr(text)}, want ${repr(expected)}`);
}

/** When, by wall time, Claude Code read the line of input inputUuid from stdin, showed each
 * stdout line naming it (its echo, a command_lifecycle state, another) and wrote each transcript
 * row naming it, as a generation traced 'stdio' records them; beside them the first model request
 * whose user texts hold words, the provider's events of that answer, and the journal's hand-over
 * and take of the input and the capture's response and output records after that hand-over. */
function sendTiming(c: Case, inputUuid: string, words: string): Rec {
  const marks: Rec[] = [];
  for (const call of straceCalls(present(c.traceFile, "the trace file"))) {
    const args = call.args;
    if (!args.includes(inputUuid)) continue;
    // Beside descriptors 0 and 1, strace records only the paths start names with -P: the
    // transcript and what loseWrites points it at.
    const fd = args.split("<", 1)[0];
    const mark = {
      time: call.time,
      tid: call.tid,
      call: call.name,
      result: cut(call.result, 0, 60),
    };
    if (READ_CALLS.includes(call.name) && fd === "0") {
      marks.push({ ...mark, what: "stdin read" });
    } else if (WRITE_CALLS.includes(call.name) && fd !== "0") {
      for (const line of args.replaceAll('\\"', '"').split("\\n")) {
        if (!line.includes(inputUuid)) continue;
        const kind =
          fd !== "1"
            ? "transcript write"
            : line.includes('"isReplay":true')
              ? "stdout echo"
              : line.includes("command_lifecycle")
                ? "stdout lifecycle"
                : "stdout other";
        // Any letter or digit, not only the ASCII ones JavaScript's \w matches.
        const state = /"state":"([\p{L}\p{N}_]+)"/u.exec(line);
        marks.push({
          ...mark,
          what: kind + (state && fd === "1" ? ` ${state[1]}` : ""),
          line: cut(line, 0, 200),
        });
      }
    }
  }
  const numbers = sorted(
    c.requests
      .filter((r) => r.generation === c.gen && userTexts(r.body).some((t) => t.includes(words)))
      .map((r) => r.number)
  );
  let request: number | null = null;
  for (const event of records(join(c.d, "timeline.jsonl"))) {
    if (
      numbers.length > 0 &&
      event.number === numbers[0] &&
      event.generation === c.gen &&
      get(event, "event", "").startsWith("provider_")
    ) {
      marks.push({ time: event.wall_ns / 1e9, what: `${event.event} ${numbers[0]}` });
      if (event.event === "provider_request") request = event.wall_ns / 1e9;
    }
  }
  const rows = records(c.journal);
  const handover = rows.find((r) => r.kind === "handover" && r.uuid === inputUuid) ?? null;
  for (const r of rows) {
    if (
      handover !== null &&
      (r.uuid === inputUuid ||
        (r.seq > handover.seq && (r.kind === "response" || r.kind === "output")))
    ) {
      marks.push({
        time: instant(r.at),
        what: `journal ${str(r.kind)} seq ${str(r.seq)}`,
        request: r.request,
        evidence: r.evidence,
        final: r.final,
        auxiliary: r.auxiliary,
      });
    }
  }
  marks.sort((a, b) => a.time - b.time);
  for (const mark of marks) {
    mark.from_request = request !== null && truthy(request) ? round(mark.time - request, 6) : null;
  }
  return { input: inputUuid, request, marks };
}

// How soon after a stalled Send's model request its take may come from its row: Claude Code writes
// the row up to 64 ms after that request, so the read the request starts can miss it, and the next
// read comes one 1 s read gap later, before the take's record is synced.
const TAKE_FROM_ROW_BOUND = 1.5;

/** stalled-take-start and stalled-take-delta: a person's Send whose model answer reaches Claude
 * Code as far as its first events (message_start alone, or through the first block's delta) and
 * then stalls for good. Claude Code has written the Send's row by then and shows no line of it on
 * stdout until the first block ends. The journal takes the Send within TAKE_FROM_ROW_BOUND of the
 * model request, while the answer still stalls, and the Send is answered taken; once the answer
 * goes on, the transcript holds one row of it. A bridge that takes a started Send only at its echo
 * fails the claim: its take comes once the answer goes on. */
export async function stalledTake(c: Case, events: number): Promise<void> {
  await c.prepare("stdio");
  c.newAttempt();
  const gate = new Gate();
  c.stall = [c.token, gate, events];
  const wire = await c.send();
  const takeOf = () =>
    records(c.journal).find((r) => r.kind === "take" && r.uuid === c.uuid) ?? null;
  let take: Rec;
  let stalled: boolean;
  try {
    await waitFor(
      () =>
        records(join(c.d, "timeline.jsonl"))
          .slice(-80)
          .some((e) => e.event === "provider_stalled"),
      "the answer's stall",
      60
    );
    await waitFor(() => c.own(), "the Send's row in the transcript while its answer stalls", 10);
    try {
      take = await waitFor(takeOf, "the Send's take while its answer stalls", 10);
      stalled = true;
    } catch (error) {
      if (!(error instanceof TimeoutError)) throw error;
      stalled = false;
      gate.set();
      take = await waitFor(takeOf, "the Send's take once its answer went on", 30);
    }
  } finally {
    gate.set();
    c.stall = null;
  }
  const timing = sendTiming(c, c.uuid, c.token);
  const after = round(instant(take.at) - present(timing.request, "the model request's time"), 3);
  const answer = await c.answer(wire, 30);
  await turnEnds(c, c.token);
  const rows = rowsOf(c).filter((r) => r.type === "user" && r.uuid === c.uuid);
  c.fact({
    send_timing: timing,
    stalled_take: {
      events,
      take,
      seconds_after_request: after,
      while_stalled: stalled,
      answer,
      rows: rows.length,
    },
  });
  require(stalled &&
    after <=
      TAKE_FROM_ROW_BOUND, `the journal took the Send ${floatStr(after)} s after its model request, from its ${str(get(take, "evidence"))}` +
    `${stalled ? "" : ", once its answer went on"}; want within ${floatStr(TAKE_FROM_ROW_BOUND)} s, while the answer stalls`);
  require(taken(answer), `the Send was not answered taken: ${repr(answer)}`);
  require(rows.length === 1, `the transcript holds ${rows.length} rows of the Send`);
}

/** A person's Send whose turn calls Bash, the tool's result held so the turn never ends, and whose
 * take's sync commits before the journal fault: window 'failed' fails every later sync that carries
 * a record of what Claude Code did with it (fail_evidence_after_take), 'held' holds the first of
 * them in flight (hold_evidence_after_take), while the capture's records of the model's answers are
 * synced. The kill follows the tool effect and that sync's fault; the restart gets the journal the
 * store held and the transcript from before the Send. */
async function takenIncompleteCut(
  c: Case,
  window: string,
  control: string | null = null
): Promise<void> {
  c.newAttempt();
  c.tool = true;
  c.holdToolResult = true;
  try {
    await c.control(`${window === "failed" ? "fail" : "hold"}_evidence_after_take`);
    const wire = await c.send();
    const seams = () => records(join(c.g, "seams.jsonl"));
    const took = await waitFor(
      () =>
        seams().find(
          (e) =>
            e.event === "sync_committed" &&
            (e.added || []).some((x: Rec) => x.kind === "take" && x.uuid === c.uuid)
        ) ?? null,
      "the take's committed sync",
      60
    );
    const shared = took.added.filter(
      (x: Rec) => EVIDENCE.includes(x.kind) && x.kind !== "take" && namesTarget(c, x)
    );
    setup(
      shared.length === 0,
      `the take's sync also committed the turn's later records: ${dumps(shared)}`
    );
    await waitFor(() => c.effects() === 1, "the Bash effect outside the transcript", 60);
    const fault = window === "failed" ? "sync_failed" : "sync_held";
    const hit = await waitFor(
      () =>
        seams().find(
          (e) =>
            e.event === fault &&
            (e.added || []).some((x: Rec) => x.kind === "output" && namesTarget(c, x))
        ) ?? null,
      `the output record's ${fault}`,
      60
    );
    let live: Rec | null;
    try {
      live = await c.answer(wire, 5);
    } catch (error) {
      if (!osError(error)) throw error;
      live = null;
    }
    const take: Rec = next(took.added.filter((x: Rec) => x.kind === "take" && x.uuid === c.uuid));
    const durable = await c.crash();
    coveragePreconditions(c, durable, undefined, get(take, "evidence"));
    c.fact({
      [`cut_${window}${truthy(control) ? "_control" : ""}`]: {
        take,
        fault: { event: fault, kinds: hit.added.map((x: Rec) => x.kind) },
        live_answer: live,
        effects: c.effects(),
      },
    });
  } finally {
    c.tool = false;
    c.holdToolResult = false;
  }
  c.restoreProjects(c.baseline);
  await c.start(undefined, control);
  await takenClaim(c, STOPPED_TURN_TEXT, []);
  require(c.effects() === 1, `the Bash effect ran ${c.effects()} times`);
}

/** taken-incomplete-failed and taken-incomplete-held: a take the journal holds, a model answer
 * the capture forwarded after the hand-over, and no output, observed row or row of the turn: the
 * restart replays nothing, runs no tool again, and takes the Send with its turn incomplete, and
 * Dispatch reads that the session stopped before the turn finished, that it may have started tools
 * Legion could not record, and that the restarted history lacks the Send. Control
 * turn-ended-always: a report that says the turn reached its own result. */
export async function takenIncomplete(c: Case, window: string): Promise<void> {
  await c.prepare();
  await takenIncompleteCut(c, window);
  await refuted(
    c,
    "turn-ended-always",
    "a report of a take with its turn incomplete says the turn ended only where the journal holds the turn's own result",
    "Taken by the session; the session stopped before this turn finished",
    () => takenIncompleteCut(c, window, "turn-ended-always")
  );
}

/** A person's Send whose turn calls Bash and reaches its own result while every write of the turn
 * to the transcript fails (loseWrites), then a kill and a restart. */
async function takenUnsavedCut(c: Case, control: string | null = null): Promise<void> {
  c.newAttempt();
  c.tool = true;
  const lost = loseWrites(c, "shm");
  let answer: Rec;
  try {
    answer = await c.answer(await c.send());
    await turnEnds(c, c.token);
  } finally {
    keptWrites(c, lost);
    c.tool = false;
  }
  c.fact({
    unsaved_cut: {
      answer,
      own_row: c.own(),
      takes: records(c.journal).filter((r) => r.kind === "take" && r.uuid === c.uuid),
      sealed: records(c.journal).filter(
        (r) => r.kind === "sealed" && (r.handovers || []).some((a: Rec) => a.uuid === c.uuid)
      ),
    },
  });
  setup(!c.own(), "the Send's row reached the transcript");
  await c.crash();
  await c.start(undefined, control);
  const line = await firstRestartLine(c, "the restart decision");
  const rows = rowsOf(c).filter((r) => get(r, "uuid") === c.uuid);
  c.fact({
    unsaved_claim: {
      restart: line,
      rows: rows.map((r) => ({ parent: get(r, "parentUuid"), label: get(r, "legion") })),
      handovers: c.appendedHandovers().length,
      repair: splitlines(c.stderr()).filter((l) => l.includes("lost row")),
    },
  });
  require(rows.length === 1 &&
    rows[0]?.legion?.repair ===
      "lost_row", `the Send's row is not written back once: ${repr(rows)}`);
  require(line.includes("the restored transcript holds it") &&
    !line.includes(
      "with its turn incomplete"
    ), `the restart did not take the Send from the row the start wrote back: ${line}`);
  require(c.appendedHandovers().length === 0, "the restart handed the Send over again");
}

/** taken-unsaved: the Send's turn shows a tool call and reaches its own result, which proves the
 * take, and every transcript write of the turn fails. The start that follows the kill writes the
 * turn back from the journal's observed rows (lostrows.go), so the restart takes the Send from
 * that row, once, and hands nothing over. Control held-take-incomplete: a restart that takes a
 * taken Send with its turn incomplete even where the restored transcript holds its row. */
export async function takenUnsaved(c: Case): Promise<void> {
  await c.prepare(true);
  await takenUnsavedCut(c);
  await refuted(
    c,
    "held-take-incomplete",
    "a restart takes a taken attempt whole where the restored transcript holds its row",
    "the restart takes the Send from the row the start wrote back",
    () => takenUnsavedCut(c, "held-take-incomplete")
  );
}

/** Fails the next start's own append of the lost rows: after the launcher's restore and before the
 * bridge starts, the restored transcript's path points at its copy on the filled /dev/shm
 * (loseWrites), so the repair's write fails with ENOSPC, as on a full disk, while a read of the
 * path reads the restored rows. Answers loseWrites' record once the start placed it. */
function loseRepairWrite(c: Case): Rec {
  const lost: Rec = {};
  c.afterRestore.push(() => {
    Object.assign(lost, loseWrites(c, "shm"));
    return { repair_write_fault: lost.target };
  });
  return lost;
}

/** taken-unsaved's cut, then a restart whose own repair of the turn's lost rows fails to write, so
 * the repair stays owed and recovery meets the turn's output record, which names Bash, durable
 * with no row of the turn in the transcript. */
async function takenUnsavedOwedCut(c: Case, control: string | null = null): Promise<void> {
  c.newAttempt();
  c.tool = true;
  const lost = loseWrites(c, "shm");
  let answer: Rec;
  try {
    answer = await c.answer(await c.send());
    await turnEnds(c, c.token);
  } finally {
    keptWrites(c, lost);
    c.tool = false;
  }
  const outputs = records(c.journal).filter((r) => r.kind === "output" && namesTarget(c, r));
  setup(!c.own(), "the Send's row reached the transcript");
  setup(
    outputs.some((r) => (r.tool_names || []).includes("Bash")),
    `no output record of the turn names Bash: ${dumps(outputs)}`
  );
  await c.crash();
  const fault = loseRepairWrite(c);
  try {
    await c.start(undefined, control);
    const repair = splitlines(c.stderr()).filter((l) => l.includes("lost row"));
    c.fact({
      [`owed_cut${truthy(control) ? "_control" : ""}`]: {
        answer,
        outputs,
        repair,
        fault: { ...fault },
      },
    });
    require(repair.some(
      (l) => l.includes("the repair stays owed") && l.includes("no space left on device")
    ), `the start's repair of the lost rows did not fail its write and stay owed: ${dumps(repair)}`);
    await takenClaim(c, UNSAVED_TURN_TEXT, ["Bash"]);
    require(!c.own(), "the Send's row is in the transcript");
    require(c.effects() === 1, `the Bash effect ran ${c.effects()} times`);
  } finally {
    if (truthy(fault)) keptWrites(c, fault);
  }
}

/** taken-unsaved-owed: the turn shows a Bash call and reaches its own result, every transcript
 * write of the turn fails, and at the restart the repair's own write of the lost rows fails too,
 * so the repair stays owed. The restart replays nothing and takes the Send with its turn
 * incomplete, and Dispatch reads that its transcript record was not saved, that it may have
 * started Bash, and that the restarted history lacks the Send. A journal sync fault cannot build
 * this cut: the turn's observed rows ride in the batch of its output record (outputwire.go), so a
 * fault that loses the rows loses the record that names Bash. Control turn-ended-never: a report
 * that says the session stopped before the turn finished though the journal holds its own
 * result. */
export async function takenUnsavedOwed(c: Case): Promise<void> {
  await c.prepare();
  await takenUnsavedOwedCut(c);
  await refuted(
    c,
    "turn-ended-never",
    "a report of a take with its turn incomplete says the turn ended where the journal holds the turn's own result",
    "Taken by the session; its transcript record was not saved. It may have started these tools: Bash.",
    () => takenUnsavedOwedCut(c, "turn-ended-never")
  );
}

// Claude Code 2.1.310 and 2.1.311 put the text of a frame they fold into a running turn after these
// words, in a tool result or a text block of that turn.
const FOLD_LEAD = "The user sent a new message while you were working:\n";

/** Every text of the user turns of a model request: text blocks and tool results. */
function userStrings(body: Rec): string[] {
  const found: string[] = [];
  for (const message of get(body, "messages", [])) {
    const content = get(message, "content");
    if (get(message, "role") !== "user") continue;
    for (const block of typeof content === "string" ? [{ type: "text", text: content }] : content) {
      if (get(block, "type") === "text") {
        found.push(truthy(get(block, "text")) ? block.text : "");
      } else if (get(block, "type") === "tool_result") {
        const inner = get(block, "content");
        if (typeof inner === "string") {
          found.push(inner);
        } else {
          for (const p of truthy(inner) ? inner : []) {
            if (isDict(p)) found.push(truthy(get(p, "text")) ? p.text : "");
          }
        }
      }
    }
  }
  return found;
}

/** How many times a model request carries words as a frame Claude Code folded into a running
 * turn (FOLD_LEAD). */
function heldFolds(body: Rec, words: string): number {
  return userStrings(body).reduce((sum, text) => sum + count(text, FOLD_LEAD + words), 0);
}

/** text as a body of newAttempt, which fills {token} in a body: the same words, braces kept. */
function literal(text: string): string {
  return text.replaceAll("{", "{{").replaceAll("}", "}}");
}

/** The line's answer, or null where none comes within seconds: an unmarked line Claude Code
 * neither took nor refused stays pending, owed the answer later evidence gives. */
async function answerOrPending(c: Case, wire: Wire, seconds: number): Promise<Rec | null> {
  if (!(await wire.ready(seconds))) return null;
  const raw = await wire.readline();
  require(raw.length, "inbox closed without an answer");
  const answer = loads(raw);
  c.event("inbox_answer", { answer });
  return answer;
}

/** What the journal's file holds of the attempt: each record's kind and what it decided. */
function attemptRecords(c: Case, attempt: string | null = null): Rec[] {
  const id = truthy(attempt) ? attempt : c.uuid;
  const keys = ["seq", "kind", "evidence", "outcome", "drop", "row_uuid", "at"];
  return records(c.journal)
    .filter((r) => get(r, "uuid") === id)
    .map((r) => Object.fromEntries(keys.filter((k) => Object.hasOwn(r, k)).map((k) => [k, r[k]])));
}

/** When the first model request after wall time since whose last message holds words reached
 * the provider, and when the provider began its answer, by the case's timeline. */
function modelTiming(c: Case, words: string, since: number): Rec {
  const timeline = records(join(c.d, "timeline.jsonl"));
  const request =
    timeline.find(
      (e) =>
        e.event === "provider_request" &&
        e.wall_ns / 1e9 >= since &&
        dumps(get(e.body, "messages", []).slice(-1)).includes(words)
    ) ?? null;
  if (request === null) return { request: null };
  const begin =
    timeline.find((e) => e.event === "provider_response_begin" && e.number === request.number) ??
    null;
  return {
    request: request.number,
    request_at: request.wall_ns / 1e9,
    response_at: begin && begin.wall_ns / 1e9,
  };
}

/** Compares the decision answer gives of the current attempt with the next model request, a
 * later Send's (probe), as stopCase does: an input answered taken is in it once (heldOf counts
 * it: its own text block or its fold, by default), with a take record of positive evidence, one
 * row or fold of it and one handover; one withdrawn, not taken or undecided, or an unmarked line
 * left pending, is not in it; one not taken goes to Claude Code once more when Envoy delivers it
 * again, and the request after that holds it once. Answers the case's facts and what of them
 * breaks those rules. */
async function judged(
  c: Case,
  label: string,
  answer: Rec | null,
  content: string,
  heldOf: ((body: Rec) => number) | null = null,
  redeliver = true,
  probeSeconds = 90,
  later: (() => Promise<Rec>) | null = null
): Promise<Rec> {
  const held_of = heldOf ?? ((body: Rec) => heldBlocks(body, content) + heldFolds(body, content));
  const decision = answer !== null && truthy(answer) ? decisionOf(answer) : "undecided";
  let request: Rec;
  try {
    request = later !== null ? await later() : await probe(c, label, probeSeconds);
  } catch (error) {
    if (!(error instanceof TimeoutError || error instanceof AssertionError)) throw error;
    const problems = [`${error.message}; no next model request was compared`];
    const failed: Rec = {
      label,
      attempt: c.uuid,
      marked: truthy(c.frame.take_receipts),
      answer,
      decision,
      decided_at: time(),
      next_request: null,
      held_in_next_request: null,
      rows: null,
      folds: null,
      takes: [],
      handovers: null,
      journal: attemptRecords(c),
      problems,
      log: splitlines(c.stderr())
        .filter((l) => l.includes(c.uuid) || l.includes(c.frame.id) || l.includes("later-"))
        .map((l) => cut(l, -260))
        .slice(-24),
    };
    c.event("d_case", failed);
    return failed;
  }
  const held = held_of(request.body);
  // The journal's own rewrite drops a decided attempt's handover from its file; the commits read
  // now keep it for deliveredOnce.
  const handovers = c.committed("handover", null, { uuid: c.uuid }).map(([, r]) => r);
  const ids = new Set<unknown>([
    c.uuid,
    ...handovers.filter((r) => truthy(r.row_uuid)).map((r) => r.row_uuid),
  ]);
  const rows = rowsOf(c).filter((r) => r.type === "user" && ids.has(get(r, "uuid")));
  const folds = rowsOf(c).filter(
    (r) =>
      ids.has(get(r.attachment || {}, "source_uuid")) ||
      (r.mergedSendUuids || []).some((id: unknown) => ids.has(id))
  );
  const takes = records(c.journal).filter((r) => r.kind === "take" && r.uuid === c.uuid);
  const found: Rec = {
    label,
    attempt: c.uuid,
    marked: truthy(c.frame.take_receipts),
    answer,
    decision,
    decided_at: time(),
    next_request: request.number,
    held_in_next_request: held,
    rows: rows.length,
    folds: folds.length,
    fold_sources: folds.map((r) => get(r.attachment || {}, "source_uuid")),
    queue_rows: rowsOf(c)
      .filter((r) => r.type === "queue-operation" && ids.has(get(r, "commandUuid")))
      .map((r) => ({ operation: get(r, "operation"), reason: get(r, "reason") })),
    takes: takes.map((r) => ({ seq: r.seq, evidence: get(r, "evidence") })),
    handovers: handovers.length,
    journal: attemptRecords(c),
    log: splitlines(c.stderr())
      .filter((l) => [...ids, c.frame.id].some((id) => l.includes(id)))
      .map((l) => cut(l, -260))
      .slice(-16),
  };
  const problems: string[] = [];
  if (answer === null && found.marked) problems.push("the marked line got no answer");
  if (decision === "taken") {
    if (held !== 1) {
      problems.push(`answered taken, and the next model request holds it ${held} times`);
    }
    if (takes.length === 0 || !["echo", "row", "result"].includes(get(last(takes), "evidence"))) {
      problems.push("answered taken with no take record of positive evidence");
    }
    if (rows.length + folds.length !== 1 || handovers.length !== 1) {
      problems.push(
        `answered taken with ${rows.length} transcript rows, ${folds.length} folds and ${handovers.length} handovers`
      );
    }
  } else if (decision === "not_taken") {
    if (truthy(held)) {
      problems.push(`answered not taken, and the next model request holds it ${held} times`);
    }
    if (redeliver) {
      const again = await c.answer(await c.send(), 90);
      await waitFor(() => c.idle(), "the input's turn ends", 60);
      const after = held_of((await probe(c, `${label}, delivered again`)).body);
      Object.assign(found, { redelivery: again, held_after_redelivery: after });
      if (!taken(again) || after !== 1) {
        problems.push(
          `delivered again, it was answered ${repr(again)} and the next request holds it ${after} times`
        );
      }
    }
  } else if (truthy(held)) {
    problems.push(`answered ${decision}, and the next model request holds it ${held} times`);
  }
  c.event("d_case", { problems, ...found });
  return { ...found, problems };
}

function casesHold(cases: readonly Rec[]): void {
  const broken = cases
    .filter((x) => truthy(x.problems))
    .map((x) => `${x.label}: ${x.problems.join("; ")}`);
  require(broken.length ===
    0, `decisions the next model request contradicts: ${broken.join(" | ")}`);
}

/** Waits until 30 s have passed since the last of cases answered taken, then answers each of
 * them handed over again since its decision. */
async function deliveredOnce(c: Case, cases: readonly Rec[]): Promise<string[]> {
  const took = cases.filter((x) => x.decision === "taken" && x.handovers !== null);
  if (took.length > 0) await sleep(Math.max(0, last(took).decided_at + 30 - time()));
  const counts = new Map(
    took.map((x) => [x.attempt, c.committed("handover", null, { uuid: x.attempt }).length])
  );
  return took
    .filter((x) => counts.get(x.attempt) !== x.handovers)
    .map(
      (x) => `${x.label}: handed over ${str(counts.get(x.attempt))} times by 30 s after its take`
    );
}

// A UserPromptSubmit hook of the person's own settings, run by bun: it records the moment it runs
// on a prompt, and runs for the seconds a file slow-<words> of {dir} gives on a prompt holding
// those words. fill() gives each {name} its value.
const CHECK_HOOK = `import { appendFileSync, readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
const at = Date.now() / 1000;
const event = JSON.parse(await Bun.stdin.text());
const prompt = event.prompt || "";
appendFileSync({runs}, JSON.stringify({ prompt: Array.from(prompt).slice(0, 300).join(""), pid: process.pid, at }) + "\\n");
for (const name of readdirSync({dir})) {
  if (name.startsWith("slow-") && prompt.includes(name.slice("slow-".length))) {
    Bun.sleepSync(Number.parseFloat(readFileSync(join({dir}, name), "utf8")) * 1000);
  }
}
`;

/** Puts CHECK_HOOK, a UserPromptSubmit hook of the person's own settings, into the launch's files,
 * so the next start runs it beside Legion's own hooks: it records the moment Claude Code runs it on
 * a prompt, the start of that prompt's check, and runs for the seconds a file slow-<words> of its
 * directory gives on a prompt holding those words. */
function installCheckHook(c: Case): string {
  const hooks = join(c.d, "check-hooks");
  mkdirSync(hooks);
  writeFileSync(
    join(c.d, "check-hook.js"),
    fill(CHECK_HOOK, { runs: join(c.d, "check-hook-runs.jsonl"), dir: hooks })
  );
  const path = join(c.d, "launch-config", "settings.json");
  const settings: Rec = existsSync(path) ? loads(readText(path)) : {};
  settings.hooks = {
    UserPromptSubmit: [
      {
        hooks: [
          {
            type: "command",
            command: `${shellQuote(c.args.bun)} ${shellQuote(join(c.d, "check-hook.js"))}`,
          },
        ],
      },
    ],
  };
  dump(path, settings);
  return hooks;
}

/** Asks look every 2 ms; answers its first true value and the wall time it was seen. */
async function firstSeen<T>(
  look: () => T,
  label: string,
  seconds = 30
): Promise<[NonNullable<T>, number]> {
  const end = monotonic() + seconds;
  while (monotonic() < end) {
    const found = look();
    if (truthy(found)) return [found as NonNullable<T>, time()];
    await sleep(0.002);
  }
  throw new SetupError(`not seen in time: ${label}`);
}

/** Claude Code taking the input from its queue to check its prompt, as its transcript shows it:
 * the first dequeue row past offset after an enqueue row there, or else the attempt's own row.
 * Answers when that row was seen and the time Claude Code wrote in it. */
async function dequeueSeen(c: Case, offset: number): Promise<Rec> {
  const path = c.transcriptPath();
  const state: { offset: number; rest: Buffer; enqueued: boolean } = {
    offset,
    rest: Buffer.alloc(0),
    enqueued: false,
  };
  const look = (): Rec | null => {
    const data = readFrom(path, state.offset);
    state.offset += data.length;
    const lines = splitNewlines(Buffer.concat([state.rest, data]));
    state.rest = lines.pop() ?? Buffer.alloc(0);
    for (const line of lines) {
      let row: Rec;
      try {
        row = loads(line);
      } catch (error) {
        // loads throws a SyntaxError for text that is no JSON and a TypeError for bytes that are
        // no UTF-8.
        if (error instanceof SyntaxError || error instanceof TypeError) continue;
        throw error;
      }
      const operation = row.type === "queue-operation" ? get(row, "operation") : null;
      state.enqueued = state.enqueued || operation === "enqueue";
      if (
        (operation === "dequeue" && state.enqueued) ||
        (row.type === "user" && row.uuid === c.uuid)
      ) {
        return row;
      }
    }
    return null;
  };
  const [row, seen] = await firstSeen(look, "Claude Code takes the input from its queue");
  return {
    at: seen,
    seen,
    row: truthy(row.operation) ? row.operation : get(row, "type"),
    written: truthy(row.timestamp) ? instant(row.timestamp) : get(row, "timestamp"),
  };
}

/** The start of the prompt check: CHECK_HOOK's run on the prompt holding words, by its own record. */
async function hookSeen(c: Case, words: string): Promise<Rec> {
  const runs = join(c.d, "check-hook-runs.jsonl");
  const [found, seen] = await firstSeen(
    () => records(runs).find((r) => (truthy(r.prompt) ? r.prompt : "").includes(words)) ?? null,
    "the person's hook runs on the input"
  );
  return { at: found.at, seen };
}

/** The moment the provider began the model answer to the input's request. */
async function responseSeen(c: Case, before: number, words: string): Promise<Rec> {
  const look = (): Rec | null => {
    const request =
      c.requests
        .slice(before)
        .find((r) => dumps(get(r.body, "messages", []).slice(-1)).includes(words)) ?? null;
    return request && (c.responses.find((r) => r.number === request.number) ?? null);
  };
  const [response, seen] = await firstSeen(look, "the input's model answer begins");
  return { at: seen, seen, request: response.number };
}

// How long CHECK_HOOK runs on the input of a case timed from it.
const CHECK_HOOK_SECONDS = 1.5;
const CHECK_ANCHORS: Record<string, string> = {
  dequeue: "Claude Code took it from its queue",
  hook: "the person's hook began on it",
  "hook-end": "the person's hook ended on it",
  response: "its model answer began",
};

/** A later person's Send sent once the earlier input was answered at earlierAt, its bound: it
 * is handed over within 30 s of that bound, while reads still fail, and answered taken; answers its
 * model request, the next one. */
async function passesBound(c: Case, earlierAt: number): Promise<Rec> {
  const frame = laterFrame();
  const before = c.requests.length;
  const wire = await c.send(frame);
  let handover: Rec;
  try {
    handover = await waitFor(() => journalHandover(c, frame.uuid), "the later Send's handover", 45);
  } catch (error) {
    if (!(error instanceof TimeoutError)) throw error;
    throw new AssertionError({
      message:
        "the later Send was not handed over within 45 s of the earlier input bound, reads failing",
    });
  }
  const gap = instant(handover.at) - earlierAt;
  c.fact({ later_handover_after_bound_s: round(gap, 3) });
  require(gap <=
    30.5, `the later Send was handed over ${gap.toFixed(1)} s after the earlier input bound, not within 30 s`);
  const answer = await c.answer(wire, 60);
  require(taken(answer), `the later Send was not answered taken: ${repr(answer)}`);
  const request = await nextRequest(c, before, frame.content);
  await waitFor(() => c.idle(), "the later Send's turn ends", 60);
  return request;
}

/** One case of stop-check-window: an input of kind, a person's Send or, unmarked, an agent's
 * message, stopped ms after the moment at names (CHECK_ANCHORS), its decision compared with the
 * next model request (judged). Its model answer takes 1 s, as a model's does, so a Stop after the
 * prompt check lands while Claude Code waits for it; where at is response, the answer is a 3 s
 * tool call, so the turn still runs after the answer began; where at is hook or hook-end, the
 * person's hook runs CHECK_HOOK_SECONDS on it, so a Stop timed from its start lands in the check,
 * and one at its end where the check ends. */
async function checkCase(
  c: Case,
  turns: Turns,
  hooks: string | null,
  kind: string,
  at: string,
  ms: number,
  marked = true,
  probeSeconds = 90,
  passBound = false
): Promise<Rec> {
  c.newAttempt(marked, kind === "plain" ? null : (TAG_BODIES[kind] as string), marked);
  const token = c.token;
  if (at === "response") c.longTool = [token, 3];
  else c.slow = [token, 1.0];
  const slow = hooks !== null ? join(hooks, `slow-${token}`) : null;
  if (at === "hook" || at === "hook-end") {
    writeFileSync(present(slow, "the hook's directory"), String(CHECK_HOOK_SECONDS));
  }
  const offset = statSync(c.transcriptPath()).size;
  const before = c.requests.length;
  const sent = time();
  const wire = await c.send();
  const handover = await waitFor(() => journalHandover(c), "the input's handover", 30);
  const turn = await waitFor(() => turns.turn, "the bridge's turn of the input", 10);
  let anchor: Rec;
  if (at === "dequeue") {
    anchor = await dequeueSeen(c, offset);
  } else if (at === "response") {
    anchor = await responseSeen(c, before, token);
  } else {
    anchor = await hookSeen(c, token);
    if (at === "hook-end") anchor.at += CHECK_HOOK_SECONDS;
  }
  const delay = anchor.at + ms / 1000 - time();
  if (delay > 0) await sleep(delay);
  const stopAfter = round(time() - anchor.at, 4);
  const answers: Rec[] = [];
  c.daemon(async () => {
    answers.push(await stop(c, turn, 4000));
  });
  const answer = await answerOrPending(c, wire, 60);
  const answeredAt = time();
  const stopAnswer = await waitFor(
    () => (answers.length > 0 ? answers[0] : null),
    "the Stop answer",
    30
  );
  await waitFor(() => c.idle(), "the input's turn ends", 60);
  c.slow = null;
  c.longTool = null;
  if (slow !== null) rmSync(slow, { force: true });
  const timing = modelTiming(c, token, sent);
  const label = `${kind} ${marked ? "Send" : "agent message"} stopped ${ms} ms after ${CHECK_ANCHORS[at]}`;
  const found = await judged(
    c,
    label,
    answer,
    c.frame.content,
    null,
    true,
    probeSeconds,
    passBound ? () => passesBound(c, answeredAt) : null
  );
  Object.assign(found, {
    kind,
    at,
    stop_ms: ms,
    stop_after_s: stopAfter,
    stop: stopAnswer,
    anchor_after_handover_s: round(anchor.at - instant(handover.at), 4),
    anchor,
    request_after_anchor_s: truthy(timing.request_at)
      ? round(timing.request_at - anchor.at, 4)
      : get(timing, "request_at"),
    response_after_anchor_s: truthy(timing.response_at)
      ? round(timing.response_at - anchor.at, 4)
      : get(timing, "response_at"),
  });
  const shown = [
    "label",
    "attempt",
    "decision",
    "stop_after_s",
    "stop",
    "anchor",
    "anchor_after_handover_s",
    "request_after_anchor_s",
    "response_after_anchor_s",
  ];
  c.event("check_case", Object.fromEntries(shown.map((k) => [k, found[k]])));
  return found;
}

/** stop-check-window: Stops timed from the observed prompt check, each decision compared with
 * the next model request (checkCase). First with Legion's hooks alone: a person's Send of plain
 * text and of each tag-shaped body, stopped 0, 50 and 200 ms after the fixture sees the
 * transcript's row of Claude Code taking it from its queue to check its prompt, a row Claude Code
 * writes some 100 ms after the time it names, and 300 ms after its model answer began; one case
 * with the transcript's reads working, the rest with every read failing, so only Claude Code's
 * stdout decides. Then, after a restart with a UserPromptSubmit hook of the person's own that
 * records its run and lasts CHECK_HOOK_SECONDS on the case's input, with the transcript's reads
 * working, agent's messages stopped 0, 50 and 200 ms after that hook began, inside the check, and
 * as it ends, and 300 ms after their answer began. Then the comparison under
 * prompt-check-takes, where a prompt_check result takes the input it names. A person's Send
 * stopped in that hook is stop-check-send's. */
export async function stopCheckWindow(c: Case): Promise<void> {
  await c.prepare();
  let receipts = await Receipts.open(c, "fixture-check-window");
  let turns = await Turns.open(c);
  const cases: Rec[] = [
    { ...(await checkCase(c, turns, null, "plain", "dequeue", 0)), reads: "working" },
  ];
  placeReadFault(c);
  const timed = [
    ["dequeue", 0],
    ["dequeue", 50],
    ["dequeue", 200],
    ["response", 300],
  ] as const;
  for (const kind of STOP_KINDS) {
    for (const [at, ms] of timed) {
      cases.push({ ...(await checkCase(c, turns, null, kind, at, ms)), reads: "failing" });
    }
  }
  const again = await deliveredOnce(c, cases);
  await c.crash();
  const hooks = installCheckHook(c);
  await c.start();
  receipts = await Receipts.open(c, "fixture-check-window-hook");
  turns = await Turns.open(c);
  // The transcript's reads work here: a Stop settles what its step ended unechoed on the step's
  // result alone only where that result names the input alone with the prompt_check error; any
  // other case it settles on a read that succeeds, and with every read failing it refuses an
  // agent's message unwritten, a refusal that claims no decision.
  const hooked: Rec[] = [];
  const hookTimed = [
    ["hook", 0],
    ["hook", 50],
    ["hook", 200],
    ["hook-end", 0],
    ["response", 300],
  ] as const;
  for (const kind of STOP_KINDS) {
    for (const [at, ms] of hookTimed) {
      hooked.push({
        ...(await checkCase(c, turns, hooks, kind, at, ms, false)),
        reads: "working",
      });
    }
  }
  again.push(...(await deliveredOnce(c, hooked)));
  cases.push(...hooked);
  const reached: Record<string, string[]> = Object.fromEntries(
    ["send", "agent message"].map((who) => [
      who,
      [
        ...new Set(cases.filter((x) => x.marked === (who === "send")).map((x) => x.decision)),
      ].sort(),
    ])
  );
  c.fact({
    check_cases: cases,
    stopped_decisions: reached,
    unrun: Object.fromEntries(
      Object.entries(reached).map(([who, got]) => [
        who,
        ["taken", "withdrawn", "not_taken", "undecided"].filter(
          (d) => !got.includes(d) && !(who !== "send" && d === "withdrawn")
        ),
      ])
    ),
    receipts: receipts.lines.length,
  });
  await c.crash();
  await c.start(undefined, "prompt-check-takes");
  receipts = await Receipts.open(c, "fixture-check-window-control");
  turns = await Turns.open(c);
  await probe(c, "the restart");
  placeReadFault(c);
  const controlCases: Rec[] = [];
  const compared = async () => {
    controlCases.push(await checkCase(c, turns, hooks, "plain", "hook", 50, false));
    casesHold(controlCases);
  };
  await refuted(
    c,
    "prompt-check-takes",
    "a prompt_check result that names an input takes it",
    "each decision agrees with the next model request",
    compared,
    () => ({ cases: controlCases })
  );
  casesHold(cases);
  require(again.length === 0, `taken inputs delivered again: ${again.join(" | ")}`);
}

/** stop-check-send: a person's Send stopped as the person's hook (installCheckHook) begins on
 * it, inside the prompt check, with every read of the transcript failing, its decision compared
 * with the next model request, a later Send's, which goes by the ordinary rules: handed over within
 * 30 s of the first Send's answer while reads still fail, and answered taken (checkCase). The
 * helper keeps Claude Code's stdout (CF_COPY_STDOUT), and the stopped step's result line there
 * decides what else the row asserts on each pin: settledOnItsResult where that line names the Send
 * alone, with no turn and Claude Code's prompt_check error, and undecidedUnnamed where it carries
 * no user_message_uuids. A line of any other shape fails the row. */
export async function stopCheckSend(c: Case): Promise<void> {
  c.env = { CF_COPY_STDOUT: "1" };
  await c.prepare();
  const hooks = installCheckHook(c);
  await c.crash();
  await c.start();
  const receipts = await Receipts.open(c, "fixture-check-send");
  const turns = await Turns.open(c);
  // A read fault placed before the restart's first read succeeds holds every Send unwritten.
  await probe(c, "the restart");
  placeReadFault(c);
  const kept = join(c.g, "native.stdout");
  const before = records(kept).length;
  const found: Rec = {
    ...(await checkCase(c, turns, hooks, "plain", "hook", 0, true, undefined, true)),
    reads: "failing",
  };
  const result =
    records(kept)
      .slice(before)
      .find(
        (line) =>
          line.type === "result" &&
          (!Array.isArray(line.user_message_uuids) ||
            line.user_message_uuids.includes(found.attempt))
      ) ?? null;
  c.fact({ check_case: found, step_result: result });
  if (result === null)
    throw new SetupError("Claude Code's stdout holds no result line of the stopped step");
  const named = get(result, "user_message_uuids");
  const checked =
    get(result, "num_turns") === 0 &&
    (get(result, "errors", []) as unknown[]).some((e) => String(e).startsWith("prompt_check"));
  if (Array.isArray(named) && named.length === 1 && named[0] === found.attempt && checked) {
    await settledOnItsResult(c, found);
  } else {
    require(!Array.isArray(
      named
    ), `the stopped step's result lists user_message_uuids but does not name the Send alone with no turn and the prompt_check error: ${dumps(result)}`);
    await undecidedUnnamed(c, found, receipts);
  }
  c.fact({ receipts: receipts.lines.length });
  casesHold([found]);
}

/** stop-check-send on a pin whose result of the stopped step names the Send alone, with no turn
 * and Claude Code's prompt_check error: the Send is not answered not taken, which would have Envoy
 * deliver it again after the person's Stop; the Stop's settlement withdraws it on that result, with
 * every read failing, and names it once the journal holds its withdrawal durable; and the bridge
 * never hands it over again, a redelivery of its line among them. */
async function settledOnItsResult(c: Case, found: Rec): Promise<void> {
  require(found.decision !==
    "not_taken", `the Send was answered not taken on its prompt_check result: ${dumps(found.answer)}`);
  require(found.decision ===
    "withdrawn", `the Stop did not withdraw the Send on its prompt_check result: it was answered ${dumps(found.answer)}`);
  const stopAnswer: Rec = found.stop;
  require(stopAnswer.outcome === "stopped" &&
    (stopAnswer.withdrawn ?? []).includes(
      c.frame.message
    ), `the Stop was answered ${dumps(stopAnswer)}, which does not name the Send it withdrew`);
  const commit = c
    .commits()
    .find((event) =>
      ((event.added ?? []) as Rec[]).some((r) => r.kind === "withdrawn" && r.uuid === found.attempt)
    );
  if (commit === undefined) {
    throw new AssertionError({ message: "the journal committed no withdrawal of the Send" });
  }
  const answered = records(join(c.d, "timeline.jsonl")).find(
    (e) => e.event === "stop_answer" && e.answer?.id === stopAnswer.id
  );
  if (answered === undefined) throw new SetupError("the timeline holds no answer of the Stop");
  require(commit.at_ns <=
    answered.wall_ns, `the Stop named the Send ${round((commit.at_ns - answered.wall_ns) / 1e6, 1)} ms before the journal held its withdrawal durable`);
  const again = await c.answer(await c.send(), 60);
  require(decisionOf(again) ===
    "withdrawn", `the Send's line, delivered again, was answered ${dumps(again)}, not withdrawn`);
  const handovers = c.committed("handover", null, { uuid: found.attempt }).length;
  require(handovers === 1, `the bridge handed the withdrawn Send over ${handovers} times`);
  c.fact({
    settled_on_result: {
      withdrawal_committed_ns: commit.at_ns,
      stop_answered_ns: answered.wall_ns,
      redelivery: again,
      handovers,
    },
  });
}

/** stop-check-send on a pin whose result of the stopped step carries no user_message_uuids. That
 * result is no positive evidence that Claude Code did not take the Send, and a read that finds no
 * row of it is absence, which proves no non-take, so nothing may withdraw it: the Send is answered
 * undecided at its bound, 30 s after its hand-over at the earliest; it is never shown withdrawn,
 * by its answer, the Stop's answer, a refused receipts line or the journal, neither while every
 * read fails nor after the row takes the read fault away and a later Send, whose model answer takes
 * 2 s, has its step read the transcript; and the bridge hands it over once. */
async function undecidedUnnamed(c: Case, found: Rec, receipts: Receipts): Promise<void> {
  require(found.decision ===
    "undecided", `the Send its result does not name was answered ${dumps(found.answer)}, not undecided`);
  const handover = c.committed("handover", null, { uuid: found.attempt })[0]?.[1];
  if (handover === undefined) throw new SetupError("the journal committed no handover of the Send");
  const answered = records(join(c.d, "timeline.jsonl")).find(
    (e) => e.event === "inbox_answer" && e.answer?.id === c.frame.id
  );
  if (answered === undefined) throw new AssertionError({ message: "the Send got no answer" });
  const after = answered.wall_ns / 1e9 - instant(handover.at);
  require(after >=
    30 -
      PASS_EPSILON, `the Send was answered undecided ${round(after, 3)} s after its handover, before its 30 s bound`);
  const shown = (): string[] => [
    ...(((found.stop.withdrawn ?? []) as unknown[]).includes(c.frame.message)
      ? ["the Stop's answer names it"]
      : []),
    ...(receipts.of("refused", found.attempt).some((line) => truthy(line.withdrawn))
      ? ["a refused receipts line withdraws it"]
      : []),
    ...(c.committed("withdrawn", null, { uuid: found.attempt }).length > 0
      ? ["the journal holds its withdrawal"]
      : []),
  ];
  require(shown().length ===
    0, `the Send was shown withdrawn while every read failed: ${shown().join("; ")}`);
  const reads = count(c.stderr(), "bytes of the native transcript in");
  clearReadFault(c);
  const later = laterFrame();
  c.slow = [later.content, 2.0];
  const answer = await c.answer(await c.send(later), 90);
  c.slow = null;
  setup(
    taken(answer),
    `the later Send after the read fault's removal was answered ${repr(answer)}`
  );
  await waitFor(() => c.idle(), "the later Send's turn ends", 60);
  setup(
    count(c.stderr(), "bytes of the native transcript in") > reads,
    "no read of the transcript succeeded after the read fault's removal"
  );
  require(shown().length ===
    0, `a read that found no row of the Send withdrew it: ${shown().join("; ")}`);
  const handovers = c.committed("handover", null, { uuid: found.attempt }).length;
  require(handovers === 1, `the bridge handed the Send over ${handovers} times`);
  c.fact({
    undecided_unnamed: { answered_after_handover_s: round(after, 3), later: answer, handovers },
  });
}

/** hooks-disabled-input: managed settings set disableAllHooks, so no hook runs, Legion's
 * included; a person's Send of plain text and of each tag-shaped body, not stopped and stopped 0,
 * 50 and 200 ms after its hand-over record, with every read of the transcript failing, each
 * decision compared with the next model request (stopCase). The build Job's account cannot write
 * /etc/claude-code, so the setting reaches Claude Code through its own policy-tier flag,
 * --managed-settings; the bridge reads managed settings only for the capture's bypass, which
 * disableAllHooks does not touch. Then the comparison under result-never-takes. */
export async function hooksDisabled(c: Case): Promise<void> {
  c.nativeArgs = ["--managed-settings", dumps({ disableAllHooks: true })];
  await c.prepare();
  let receipts = await Receipts.open(c, "fixture-hooks-disabled");
  let turns = await Turns.open(c);
  placeReadFault(c);
  const cases: Rec[] = [];
  for (const kind of STOP_KINDS) {
    for (const ms of [null, ...STOP_OFFSETS_MS]) {
      const sent = time();
      const found = await stopCase(c, turns, kind, ms);
      const timing = modelTiming(c, c.token, sent);
      const handover = journalHandover(c, found.attempt);
      cases.push({
        ...found,
        reads: "failing",
        request_after_handover_s: !truthy(timing.request_at)
          ? get(timing, "request_at")
          : handover === null
            ? null
            : round(timing.request_at - instant(handover.at), 4),
      });
    }
  }
  const ran = rowsOf(c)
    .filter((r) => truthy(r.attachment?.hookEvent) || r.subtype === "stop_hook_summary")
    .map((r) => ({
      type: get(r, "type"),
      subtype: get(r, "subtype"),
      hook: get(r.attachment || {}, "hookEvent"),
    }));
  setup(
    ran.length === 0,
    `a hook ran though managed settings disable every hook: ${dumps(ran.slice(0, 5))}`
  );
  c.fact({
    stop_cases: cases,
    hook_rows: ran,
    native_args: c.nativeArgs,
    stopped_decisions: [
      ...new Set(cases.filter((x) => x.stop_ms !== null).map((x) => x.decision)),
    ].sort(),
    receipts: receipts.lines.length,
  });
  stopCasesHold(cases);
  await c.crash();
  await c.start(undefined, "result-never-takes");
  receipts = await Receipts.open(c, "fixture-hooks-disabled-control");
  turns = await Turns.open(c);
  await probe(c, "the restart");
  placeReadFault(c);
  const controlCases: Rec[] = [];
  const compared = async () => {
    controlCases.push(await stopCase(c, turns, "local-command-stdout", null));
    stopCasesHold(controlCases);
  };
  await refuted(
    c,
    "result-never-takes",
    "a result that names a Send alone with a turn takes nothing",
    "each decision agrees with the next model request",
    compared,
    () => ({ cases: controlCases })
  );
}

/** A person's Send, body its text around {token}, folded into a running tool call of Claude
 * Code's own turn: it waits in Claude Code's queue behind that turn (behindOwnTurn), whose first
 * model answer is a 1 s tool call, at whose end Claude Code folds it. With hooks, the person's hook
 * (installRefusingHook) drops it at that fold. Its decision is compared with the next model
 * request (judged). */
async function foldCase(
  c: Case,
  label: string,
  body: string | null = null,
  hooks: string | null = null,
  heldOf: ((body: Rec) => number) | null = null
): Promise<Rec> {
  c.newAttempt(true, body, true);
  if (hooks !== null) closeSync(openSync(join(hooks, `refuse-${c.token}`), "a"));
  const wire = await behindOwnTurn(c);
  c.foldTool = 1;
  releaseProvider(c);
  const answer = await answerOrPending(c, wire, 100);
  await waitFor(() => c.idle(), "Claude Code's own turn ends", 90);
  const rows = rowsOf(c);
  const kept = rows.filter(
    (r) => r.attachment?.type === "queued_command" && r.attachment?.source_uuid === c.uuid
  );
  const removal = rows
    .filter(
      (r) => r.type === "queue-operation" && r.operation === "remove" && r.commandUuid === c.uuid
    )
    .map((r) => ({ reason: get(r, "reason") }));
  setup(
    kept.length > 0 || removal.length > 0,
    "Claude Code neither folded the Send into its own turn nor dropped it from its queue"
  );
  const found = await judged(c, label, answer, c.frame.content, heldOf);
  Object.assign(found, { folded: kept.length > 0, removal });
  return found;
}

/** fold-running-tool: a person's Send of plain text and of each tag-shaped body, each folded into
 * a running tool call of Claude Code's own turn, with every read of the transcript failing, each
 * decision compared with the next model request. Then the same under result-never-takes. */
export async function foldRunningTool(c: Case): Promise<void> {
  await c.prepare();
  const receipts = await Receipts.open(c, "fixture-fold-running-tool");
  placeReadFault(c);
  const cases: Rec[] = [];
  for (const kind of STOP_KINDS) {
    cases.push(await foldCase(c, `${kind} folded during a running tool`, TAG_BODIES[kind] ?? null));
  }
  const again = await deliveredOnce(c, cases);
  c.fact({ fold_cases: cases, receipts: receipts.lines.length });
  casesHold(cases);
  require(again.length === 0, `taken folds delivered again: ${again.join(" | ")}`);
  await foldControl(c, () => foldCase(c, "plain folded under the control"));
}

/** The claim of a fold row under result-never-takes. Claude Code echoes a fold with no started
 * state, which takes nothing, and the result of the turn it was folded into names it alone with a
 * turn, which takes it. */
async function foldControl(c: Case, oneCase: () => Promise<Rec>): Promise<void> {
  await c.crash();
  await c.start(undefined, "result-never-takes");
  await Receipts.open(c, "fixture-fold-control");
  await probe(c, "the restart");
  placeReadFault(c);
  const controlCases: Rec[] = [];
  const compared = async () => {
    controlCases.push(await oneCase());
    casesHold(controlCases);
  };
  await refuted(
    c,
    "result-never-takes",
    "a result that names an input alone with a turn takes nothing",
    "each fold's decision agrees with the next model request",
    compared,
    () => ({ cases: controlCases })
  );
}

/** fold-identical: two person's Sends of the same words, each folded into a running tool call of
 * one of Claude Code's own turns in turn, with every read of the transcript failing: each is decided
 * on its own evidence, and the request after both holds the words twice, one fold of each. Then
 * the same under result-never-takes. */
export async function foldIdentical(c: Case): Promise<void> {
  await c.prepare();
  const receipts = await Receipts.open(c, "fixture-fold-identical");
  placeReadFault(c);
  const words = `CF_SAME_${hex()}: the person sent these words twice. Reply OK only and call no tools.`;
  const first = await foldCase(
    c,
    "the first of two identical folds",
    literal(words),
    null,
    (body) => heldFolds(body, words)
  );
  const second = await foldCase(
    c,
    "the second of two identical folds",
    literal(words),
    null,
    (body) => heldFolds(body, words) - 1
  );
  const cases = [first, second];
  const again = await deliveredOnce(c, cases);
  c.fact({ fold_cases: cases, words, receipts: receipts.lines.length });
  casesHold(cases);
  require(first.attempt !== second.attempt &&
    !same(
      first.fold_sources,
      second.fold_sources
    ), `the two identical folds share an attempt or a fold row: ${dumps([first.fold_sources, second.fold_sources])}`);
  require(again.length === 0, `taken folds delivered again: ${again.join(" | ")}`);
  await foldControl(c, () =>
    foldCase(
      c,
      "a fold of the same words under the control",
      literal(words),
      null,
      (body) => heldFolds(body, words) - 2
    )
  );
}

/** fold-plugin-prompt: an agent's message, a line with no mark as the plugin writes a card, runs
 * as a prompt of its own; then a person's Send of the same words is folded into a running tool
 * call of Claude Code's own turn, with every read of the transcript failing: the Send is decided
 * on its own evidence, and the request after it holds the words once as that prompt and once as
 * the fold. Then the same under result-never-takes. */
export async function foldPluginPrompt(c: Case): Promise<void> {
  await c.prepare();
  const receipts = await Receipts.open(c, "fixture-fold-plugin-prompt");
  placeReadFault(c);
  const words = `CF_CARD_${hex()}: a card the plugin wrote. Reply OK only and call no tools.`;
  const card = { id: `card-${hex().slice(0, 12)}`, uuid: randomUUID(), content: words };
  setup(taken(await c.answer(await c.send(card), 90)), "the plugin's prompt was not taken");
  await waitFor(() => c.idle(), "the plugin's prompt's turn ends", 60);
  const found = await foldCase(
    c,
    "a fold of the plugin prompt words",
    literal(words),
    null,
    (body) => heldFolds(body, words)
  );
  const prompts = heldBlocks((await probe(c, "the fold")).body, words);
  if (prompts !== 1) {
    found.problems.push(`the next request holds the plugin's prompt ${prompts} times`);
  }
  const again = await deliveredOnce(c, [found]);
  c.fact({
    fold_cases: [found],
    words,
    plugin_prompt: card.uuid,
    plugin_prompt_blocks: prompts,
    receipts: receipts.lines.length,
  });
  casesHold([found]);
  require(again.length === 0, `the taken fold was delivered again: ${again.join(" | ")}`);
  await foldControl(c, () =>
    foldCase(
      c,
      "a fold of the plugin prompt words under the control",
      literal(words),
      null,
      (body) => heldFolds(body, words) - 1
    )
  );
}

/** The text of the notice Claude Code gives its model of a background task that finished: the
 * user text block of the request of its own turn for that task. */
async function taskNotice(c: Case): Promise<string> {
  c.background = true;
  const before = c.requests.length;
  setup(
    taken(
      await c.answer(
        await c.send({ id: `bg-${hex().slice(0, 8)}`, uuid: randomUUID(), content: "CF_START_BG" })
      )
    ),
    "background starter not taken"
  );
  c.background = false;
  const lastTexts = (r: Rec) => userTexts({ messages: r.body.messages.slice(-1) });
  const request = await waitFor(
    () =>
      c.requests
        .slice(before)
        .find(
          (r) =>
            truthy(get(r.body, "tools")) &&
            lastTexts(r).some((t) => t.includes("<task-notification>"))
        ) ?? null,
    "Claude Code's own turn for its finished task",
    60
  );
  await waitFor(() => c.idle(), "Claude Code's own turn ends", 60);
  return next(lastTexts(request).filter((t) => t.includes("<task-notification>")));
}

/** fold-task-notice: a person's Send whose words are those of Claude Code's own notice of a
 * background task that finished earlier, folded into a running tool call of Claude Code's own turn
 * for another finished task, with every read of the transcript failing: the Send is decided on its
 * own evidence, and the request after it holds those words once as the native notice and once as
 * the fold. Then the same under result-never-takes. */
export async function foldTaskNotice(c: Case): Promise<void> {
  await c.prepare();
  const receipts = await Receipts.open(c, "fixture-fold-task-notice");
  placeReadFault(c);
  const notice = await taskNotice(c);
  const found = await foldCase(c, "a fold of a native task notice", literal(notice), null, (body) =>
    heldFolds(body, notice)
  );
  const natives = heldBlocks((await probe(c, "the fold")).body, notice);
  if (natives !== 1) {
    found.problems.push(`the next request holds the native notice ${natives} times`);
  }
  const again = await deliveredOnce(c, [found]);
  c.fact({
    fold_cases: [found],
    notice,
    native_notice_blocks: natives,
    receipts: receipts.lines.length,
  });
  casesHold([found]);
  require(again.length === 0, `the taken fold was delivered again: ${again.join(" | ")}`);
  await foldControl(c, () =>
    foldCase(
      c,
      "a fold of a native task notice under the control",
      literal(notice),
      null,
      (body) => heldFolds(body, notice) - 1
    )
  );
}

/** fold-refused-undecided: a UserPromptSubmit hook of the person's own settings, not Legion's, drops
 * a person's Send at the fold point of Claude Code's own turn, with every read of the transcript
 * failing, so only Claude Code's stdout tells, and it shows no evidence of the Send: the Send is
 * answered undecided, a later Send is answered taken, and its model request lacks the undecided
 * one. Then the same under absence-not-taken, where no evidence at the bound answers not taken. */
export async function foldRefusedUndecided(c: Case): Promise<void> {
  const hooks = installRefusingHook(c);
  await c.prepare();
  const receipts = await Receipts.open(c, "fixture-fold-refused");
  const claim = async () => {
    placeReadFault(c);
    const found = await foldCase(c, "a fold the hook drops", null, hooks);
    setup(
      truthy(found.removal) && found.removal[0].reason === "dropped_by_hook",
      "the transcript holds no hook's removal of the Send"
    );
    if (found.decision !== "undecided") {
      found.problems.push(`answered ${str(found.decision)}, not undecided: ${repr(found.answer)}`);
    }
    casesHold([found]);
    return found;
  };
  c.fact({ fold_case: await claim(), receipts: receipts.lines.length });
  await c.crash();
  await c.start(undefined, "absence-not-taken");
  await Receipts.open(c, "fixture-fold-refused-control");
  await probe(c, "the restart");
  await refuted(
    c,
    "absence-not-taken",
    "a frame no evidence decides by its bound is answered not taken",
    "the dropped fold is answered undecided, and the next request lacks it",
    claim
  );
}

/** settle-result-before-final: a person's Send of each tag-shaped body, which Claude Code echoes
 * not, with every read of the transcript failing: its turn's result names it alone with one turn,
 * and Claude Code writes its completed state after that result (testdata/e6-soak-310.jsonl, rows 8
 * and 9, recorded from 2.1.310). The result takes it at once, its answer follows the take's record,
 * and nothing later, its completed state or 35 s with nothing more, changes it. Then the same
 * under result-never-takes. */
export async function settleResultBeforeFinal(c: Case): Promise<void> {
  await c.prepare();
  const receipts = await Receipts.open(c, "fixture-settle-result");
  placeReadFault(c);

  const oneCase = async (kind: string): Promise<Rec> => {
    c.newAttempt(true, TAG_BODIES[kind] as string, true);
    const sent = time();
    const answer = await answerOrPending(c, await c.send(), 60);
    const answered = time();
    await waitFor(() => c.idle(), "the Send's turn ends", 60);
    const timing = modelTiming(c, c.token, sent);
    const took = records(c.journal).filter((r) => r.kind === "take" && r.uuid === c.uuid);
    const x = await judged(c, `${kind} taken on its result`, answer, c.frame.content);
    Object.assign(x, { answered_at: answered, ...timing });
    const first = took[0];
    if (first === undefined || first.evidence !== "result") {
      x.problems.push(`no take record from its result: ${dumps(took)}`);
    } else if (instant(first.at) > answered) {
      x.problems.push("answered before its take record");
    }
    if (truthy(timing.response_at) && answered - timing.response_at > 10) {
      x.problems.push(
        `answered ${(answered - timing.response_at).toFixed(1)} s after its model answer began, not on its result`
      );
    }
    return x;
  };
  const cases: Rec[] = [];
  for (const kind of ["local-command-stdout", "bash-stdout"]) cases.push(await oneCase(kind));
  await sleep(Math.max(0, last(cases).answered_at + 35 - time()));
  for (const x of cases) {
    const after = truthy(x.takes) ? x.takes[0].seq : 0;
    const later = attemptRecords(c, x.attempt).filter(
      (r) =>
        r.seq > after &&
        (r.kind === "undecided" || r.kind === "refused" || r.outcome === "not_taken")
    );
    if (later.length > 0) x.problems.push(`a later record changed the take: ${dumps(later)}`);
  }
  c.fact({ settle_cases: cases, receipts: receipts.lines.length });
  casesHold(cases);
  await c.crash();
  await c.start(undefined, "result-never-takes");
  await Receipts.open(c, "fixture-settle-result-control");
  await probe(c, "the restart");
  placeReadFault(c);
  await refuted(
    c,
    "result-never-takes",
    "a result that names a Send alone with a turn takes nothing",
    "the Send is taken on its result at once, and the next request holds it once",
    async () => casesHold([await oneCase("local-command-stdout")])
  );
}

/** settle-final-no-result: a person's Send folded into Claude Code's own turn, which a
 * UserPromptSubmit hook of the person's own settings drops at the fold (foldCase), with every
 * read of the transcript failing: the Send gets a final state, and no result names it, since its
 * turn never ran and nothing more is sent. 30 s after that final state the bridge answers it
 * undecided, with that reason, keeps it owned, and the next model request lacks it. Then the same
 * under final-waits-for-result. A hook that answers continue:false is no such producer: Claude
 * Code echoes that Send with its started state, which takes it. */
export async function settleFinalNoResult(c: Case): Promise<void> {
  const hooks = installRefusingHook(c);
  await c.prepare();
  const receipts = await Receipts.open(c, "fixture-settle-final");
  const claim = async () => {
    placeReadFault(c);
    const x = await foldCase(c, "a dropped fold with no result after its final state", null, hooks);
    setup(
      truthy(x.removal) && x.removal[0].reason === "dropped_by_hook",
      "the transcript holds no hook's removal of the Send"
    );
    const why = x.log.filter((l: string) => l.includes("is undecided"));
    x.undecided_log = why;
    if (x.decision !== "undecided" || x.answer === null) {
      x.problems.push(`answered ${repr(x.answer)}, not undecided`);
    } else if (
      !why.some((l: string) => l.includes("no result named it within 30s of its final state"))
    ) {
      x.problems.push(`undecided for another reason: ${dumps(why)}`);
    }
    casesHold([x]);
    return x;
  };
  c.fact({ settle_case: await claim(), receipts: receipts.lines.length });
  await c.crash();
  await c.start(undefined, "final-waits-for-result");
  await Receipts.open(c, "fixture-settle-final-control");
  await probe(c, "the restart");
  await refuted(
    c,
    "final-waits-for-result",
    "a frame with a final state waits for a result with no bound",
    "the dropped fold is answered undecided 30 s after its final state",
    claim
  );
}
