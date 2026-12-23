#!/usr/bin/env bun
// The R2 rows of scripts/e2e/upgrade-row.sh: a Send written before a restart (cases T, B0, B1, B2
// and B3), and a Send no restart decides (cases TW, TC, TG, VN, VB and VG). Subcommands:
//   dispatch-proxy  a proxy in front of Dispatch for one case (lib/served-rows-dispatch-proxy.ts),
//                   which the case's claude-envoy reaches through DISPATCH_URL, with a control port
//                   that holds a route's posts at the request, and sends on or drops what it holds
//   watch-attempt   each change of Dispatch's record of one Send's latest attempt, with whether
//                   Dispatch lists the session, until it is stopped
//   snapshot        one read of Dispatch's record of a Send and of whether it lists the session
//   sample-procs    the state of named processes, held to their start times, until it is stopped
// It also exports the gates `upgrade-row.ts read` judges those Sends by.
import { appendFileSync, existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { DispatchProxy, type DispatchRule } from "./lib/served-rows-dispatch-proxy";

/** The Sends judged by the receipt gate, as `<case>/<label>`, whose restart came after the write was
 *  saved and before its receipt posted: in a terminal session (T), and in the upgrade from a
 *  released bridge to this checkout's, which takes receipts (B3). */
export const RECEIPT_SENDS: Record<string, true> = { "T/S1": true, "B3/S1": true };
/** The Send judged by the receipt gate with no fault armed: written by a bridge that takes no
 *  receipts and answered by the model before a restart, so its row has landed and is taken by its
 *  words (B0). */
export const ONCE_SENDS: Record<string, true> = { "B0/A0": true };
/** The Sends whose turn runs at the restart, judged by the one-run gate. */
export const ONE_RUN_SENDS: Record<string, true> = { "T/S0": true, "B1/S2": true, "B2/S2": true };
/** The Send judged by the cannot-tell gate: queued at a bridge that takes no receipts behind a held
 *  turn when the restart comes, so handed over with no row, its line dying with that bridge (B2). */
export const UNTOLD_SENDS: Record<string, true> = { "B2/S3": true };
/** The R2 cases, with the restarts each stages. */
export const R2_RESTARTS: Record<string, number> = { T: 1, B0: 1, B1: 2, B2: 1, B3: 1 };
/** The reason claude-envoy's cannot-tell reply carries (`NATIVE_WRITE_UNKNOWN_REPLY`), which
 *  Dispatch's record of the attempt keeps as its `reply_reason`. */
export const UNTOLD_REASON = "transcript_unread";

/** What the driver recorded of a case's restarts (`restart.json`): each restart's kill, what the
 *  proxy held of the write-receipts route when it came, and the resume. */
export type RestartRecord = {
  restarts: {
    held: { seq: number; path: string; at: number }[];
    killedAt: number;
    resumedAt: number;
    live: boolean;
  }[];
};

/** A case's restart.json, as upgrade-row.sh's r2_restart writes it. */
export function readRestart(dir: string): RestartRecord | undefined {
  const path = join(dir, "restart.json");
  if (!existsSync(path)) return undefined;
  const restarts = field(JSON.parse(readFileSync(path, "utf8")), "restarts");
  return {
    restarts: (Array.isArray(restarts) ? restarts : []).map((each) => {
      const held = field(each, "held");
      return {
        held: (Array.isArray(held) ? held : []).map((one) => ({
          seq: Number(field(one, "seq")),
          path: String(field(one, "path")),
          at: Number(field(one, "at")),
        })),
        killedAt: Number(field(each, "killedAt")),
        resumedAt: Number(field(each, "resumedAt")),
        live: field(each, "live") === true,
      };
    }),
  };
}

/** What the driver saw of the queued Send before the restart (`queued.json`): its id, the old
 *  bridge's line holding it for the next step, and when the driver saw that line. */
export type QueuedRecord = { id: string; line: string; at: number };

/** A case's queued.json, as upgrade-row.sh's mid_turn_case writes it. */
export function readQueued(dir: string): QueuedRecord | undefined {
  const path = join(dir, "queued.json");
  if (!existsSync(path)) return undefined;
  const record: unknown = JSON.parse(readFileSync(path, "utf8"));
  return {
    id: String(field(record, "id")),
    line: String(field(record, "line")),
    at: Number(field(record, "at")),
  };
}

/** A Send's facts as the R2 gates read them, from Dispatch and the transcript: `rows` are the
 *  transcript's user rows that carry the Send's token, and `acceptPosts`, `receiptPosts` and
 *  `replyPosts` Dispatch's log of the session's accept, write-receipt and reply posts of it. The
 *  log, not Dispatch's record, says whether and when each came: the record leaves `accepted_at`
 *  and `reply_id` empty even where the accept or the reply landed, though it keeps a reply's
 *  `reply_reason`. */
export type ReceiptFacts = {
  id: string;
  deliveries: Record<string, unknown>[];
  acceptPosts: { time: string; at: number; status: number }[];
  receiptPosts: { time: string; at: number; status: number }[];
  replyPosts: { time: string; at: number; status: number }[];
  rows: { uuid?: string; timestamp?: string; carriedAs: string }[];
  restart?: RestartRecord;
  /** For B2: what the driver saw of the queued Send before the restart. */
  queued?: QueuedRecord;
};

const ok = (post: { status: number }) => post.status >= 200 && post.status < 300;

// field reads one member of a parsed JSON value, undefined where the value has no such member.
export function field(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null && name in value
    ? Reflect.get(value, name)
    : undefined;
}
const timeOf = (row: { timestamp?: string }) => Date.parse(row.timestamp ?? "");

/** Where the restarts leave the Send: UNSTAGED where the case staged no restart or the session did
 *  not come back, where the first restart held no receipt post of it (`held`, T), or where it was
 *  not a Send whose accept Dispatch's log holds, which the old bridge held queued and Claude Code
 *  had written no row of, all before the kill (`queued`, B2). */
function staging(facts: ReceiptFacts, need: "held" | "restart" | "queued"): string | undefined {
  const first = facts.restart?.restarts[0];
  if (!first) return "UNSTAGED: no restart was recorded";
  if (first.live !== true) return "UNSTAGED: the session did not come back live after the restart";
  if (need === "held") {
    const held = first.held.filter(
      (each) => each.path.includes(`/messages/${facts.id}/`) && each.at < first.killedAt
    );
    if (held.length === 0)
      return "UNSTAGED: the proxy held no write-receipt post of the Send before the restart";
  }
  if (need === "queued") {
    if (!facts.acceptPosts.some((post) => ok(post) && post.at < first.killedAt))
      return "UNSTAGED: Dispatch's log holds no accept of the Send before the restart";
    const queued = facts.queued;
    if (queued?.id !== facts.id || !queued.line.includes(facts.id) || !(queued.at < first.killedAt))
      return "UNSTAGED: the old bridge's line holding the Send for its next step was not seen before the restart";
    const before = facts.rows.filter((row) => timeOf(row) < first.killedAt).length;
    if (before > 0)
      return `UNSTAGED: Claude Code wrote ${before} row(s) of the Send before the restart, so the old bridge handed it over`;
  }
  return undefined;
}

/** The one-run claim, which every gated Send of the R2 cases makes: Claude Code writes a row of each
 *  input it takes, so a Send the model ran once has one transcript row, its own body, written before
 *  the first restart, and none after it nor after a later restart. Model requests decide nothing
 *  here: a resumed conversation can put a row from before the restart in one user message with a
 *  later input. */
function oneRun(facts: ReceiptFacts): string[] {
  const killedAt = facts.restart?.restarts[0]?.killedAt ?? Number.POSITIVE_INFINITY;
  const before = facts.rows.filter((row) => timeOf(row) < killedAt);
  const after = facts.rows.length - before.length;
  const faults: string[] = [];
  if (before.length !== 1 || before[0]?.carriedAs !== "own")
    faults.push(
      `${before.length} transcript row(s) of it before the restart (${before.map((row) => row.carriedAs).join(", ")}), not its one own row`
    );
  if (after > 0)
    faults.push(`handed over again: ${after} transcript row(s) of it after the restart`);
  return faults;
}

/** The one-run gate (T/S0, B1/S2, B2/S2, the Sends whose turn runs at the restart). */
export function oneRunVerdict(facts: ReceiptFacts): string {
  const unstaged = staging(facts, "restart");
  if (unstaged) return unstaged;
  const faults = oneRun(facts);
  return faults.length === 0 ? "PASS" : `ONE-RUN GATE: ${faults.join("; ")}`;
}

/** How long claude-envoy waits for a Send's row before its write cannot be told (`ROW_SYNC_WAIT_MS`
 *  in packages/claude-envoy/src/claude-transcript.ts at the final core; the rig's base has none to
 *  import). */
export const ROW_SYNC_WAIT_MS = 10_000;

/** For S2 in B1 and B2: how long after S2's first transcript row the kill came, against
 *  `ROW_SYNC_WAIT_MS`. The bridge answers S2's line taken as Claude Code writes that row, which
 *  starts the wait; a control fails S2's one run only where the kill comes first, so a control S2
 *  passes past it passed on timing. */
export function restartTiming(facts: ReceiptFacts): string | undefined {
  const killedAt = facts.restart?.restarts[0]?.killedAt;
  const first = Math.min(...facts.rows.map(timeOf).filter(Number.isFinite));
  if (killedAt === undefined || !Number.isFinite(first)) return undefined;
  const gap = killedAt - first;
  return gap < ROW_SYNC_WAIT_MS
    ? `the kill came ${gap} ms after its first row, within ROW_SYNC_WAIT_MS (${ROW_SYNC_WAIT_MS} ms)`
    : `the kill came ${gap} ms after its first row, past ROW_SYNC_WAIT_MS (${ROW_SYNC_WAIT_MS} ms): a control may pass on timing`;
}

/** The receipt claim: one attempt, its receipt `written` and posted once, and no reply, each as
 *  Dispatch's log holds the posts. */
function receiptOnce(facts: ReceiptFacts): string[] {
  const faults: string[] = [];
  if (facts.deliveries.length !== 1) faults.push(`${facts.deliveries.length} attempts`);
  const receipt = facts.deliveries.at(-1)?.write_receipt;
  if (receipt !== "written") faults.push(`no written receipt (${String(receipt ?? "none")})`);
  const replies = facts.replyPosts.filter(ok).length;
  if (replies > 0) faults.push(`${replies} reply post(s)`);
  const posted = facts.receiptPosts.filter(ok).length;
  if (posted !== 1) faults.push(`the receipt posted ${posted} times`);
  return faults;
}

/** B0's gate: the receipt claim and the one-run claim, staged by the restart alone. */
export function onceVerdict(facts: ReceiptFacts): string {
  const unstaged = staging(facts, "restart");
  if (unstaged) return unstaged;
  const faults = [...receiptOnce(facts), ...oneRun(facts)];
  return faults.length === 0 ? "PASS" : `RECEIPT GATE: ${faults.join("; ")}`;
}

/** The receipt gate (T/S1, B3/S1): the receipt claim, posted after the restart, as the post before
 *  it was held and dropped, and the one-run claim, staged by the proxy's hold of the receipt post
 *  before the restart. */
export function receiptVerdict(facts: ReceiptFacts): string {
  const unstaged = staging(facts, "held");
  if (unstaged) return unstaged;
  const killedAt = facts.restart?.restarts[0]?.killedAt ?? Number.POSITIVE_INFINITY;
  const early = facts.receiptPosts.filter((post) => ok(post) && post.at < killedAt).length;
  const faults = [...receiptOnce(facts), ...oneRun(facts)];
  if (early > 0) faults.push(`${early} receipt post(s) before the restart`);
  return faults.length === 0 ? "PASS" : `RECEIPT GATE: ${faults.join("; ")}`;
}

/** The cannot-tell gate (B2/S3): one cannot-tell reply (one 2xx reply post in Dispatch's log, and an
 *  attempt whose record carries the reply's reason, `UNTOLD_REASON`), no written receipt and no
 *  receipt post, and never twice: no transcript row of it at all, as the old bridge's queued copy
 *  died with it and the cannot-tell hands nothing over again. Whether Claude Code has such a Send is
 *  known neither way, so R3's cannot-tell is its outcome, not R2's one run, which governs a Send
 *  known not taken; the person can send it again. */
export function untoldVerdict(facts: ReceiptFacts): string {
  const unstaged = staging(facts, "queued");
  if (unstaged) return unstaged;
  const faults: string[] = [];
  const replies = facts.replyPosts.filter(ok).length;
  if (replies !== 1) faults.push(`${replies} reply post(s), not one cannot-tell reply`);
  if (!facts.deliveries.some((each) => each.reply_reason === UNTOLD_REASON))
    faults.push(
      `no attempt carries the cannot-tell reason ${UNTOLD_REASON} (${facts.deliveries.map((each) => `#${String(each.attempt)} ${String(each.reply_reason ?? "none")}`).join(", ")})`
    );
  if (facts.deliveries.some((each) => each.write_receipt === "written"))
    faults.push("a written receipt");
  const receipts = facts.receiptPosts.filter(ok).length;
  if (receipts > 0) faults.push(`${receipts} receipt post(s)`);
  if (facts.rows.length > 0)
    faults.push(
      `handed over again: ${facts.rows.length} transcript row(s) of it after the restart`
    );
  return faults.length === 0 ? "PASS" : `CANNOT-TELL GATE: ${faults.join("; ")}`;
}

// ---- the Sends no restart decides -----------------------------------------------------------

/** The cases whose judged Send no restart decides (`sendVerdict`), each with whether it ends its
 *  session for real, so that Dispatch's own gone deadline decides what the Send reads; for those
 *  the run gives its listener and Dispatch short session windows (`session-windows.json`). */
export const SEND_CASES: Record<string, { readonly endsSession: boolean }> = {
  TW: { endsSession: false },
  TC: { endsSession: true },
  TG: { endsSession: true },
  VN: { endsSession: false },
  VB: { endsSession: false },
  VG: { endsSession: true },
};

/** The gate each judged Send of those cases makes, by `<case>/<label>`. */
export const SEND_GATES: Record<string, "waiting" | "cleared" | "gone" | "not-taken" | "bound"> = {
  "TW/W": "waiting",
  "TC/W": "cleared",
  "TG/S": "gone",
  "VG/S": "gone",
  "VN/G": "not-taken",
  "VB/B": "bound",
};

// The lines the spec's reply table gives an attempt, which the card's rule over Dispatch's stored
// fields must read: the waiting line, the undecided input's held line, the opening of the attempt
// Dispatch failed as not delivered, and the taken status whose transcript record is not saved yet.
export const WAITING_LINE =
  "Waiting for the session to confirm a transcript write or store a reply.";
export const UNDECIDED_LINE =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";
export const NOT_DELIVERED =
  "Not delivered: the session ended without confirming a transcript write or storing a reply.";
export const TAKEN_UNSAVED_LINE =
  "Taken by the session; its transcript record is not saved yet. It was not sent again.";
/** The released bridge's answer of a line whose step ended before Claude Code echoed it (its
 *  `errNotTaken`): the words the run reads off the real bridge, not claude-envoy's copy of them. */
export const RELEASED_NOT_TAKEN = "Claude Code ended the step without taking the delivery";
/** claude-envoy's words for a mod request that never left the link's queue
 *  (`ModRequestNotSentError`), which its relay logs with each frame it fails. */
const NOT_SENT = / was not sent before its \d+ ms timeout$/;
/** How long the mod's poll is held (`MOD_POLL_HOLD_MS`, packages/claude-envoy/hooks/mod-protocol.ts):
 *  a Send later than this after Claude Code stops finds no poll to go to. */
export const MOD_POLL_HOLD_MS = 5_000;
/** claude-envoy's bound of a Send a host may still hold, counted from its hand-over
 *  (`UNKNOWN_SEND_BOUND_MS`), less the rounding of two times of Dispatch's log. */
const SEND_BOUND_MS = 30_000 - 250;

type Post = { time: string; at: number; status: number };
/** One read of Dispatch's record of a Send's latest attempt, with whether Dispatch listed the
 *  session then (watch-attempt, snapshot). */
export type AttemptRead = { at: number; listed?: boolean; delivery?: Record<string, unknown> };
/** What the card's rule reads of a stored attempt: its outcome, and its lines, the first in the
 *  waiting line's place (`attemptOutcome`, `attemptLines`). */
export type CardRead = { outcome: string; lines: string[] };
/** A change of a process the driver named (sample-procs): its state, or that it is gone. */
export type ProcSample = { at: number; name: string; state?: string; gone?: boolean };

/** A Send's facts as the gates of a Send no restart decides read them. */
export type SendFacts = {
  id: string;
  /** Dispatch's record of the Send's attempts when the table is read. */
  deliveries: Record<string, unknown>[];
  /** Dispatch's log of the session's posts of the Send. */
  posts: { accept: Post[]; handoffs: Post[]; clears: Post[]; receipts: Post[]; replies: Post[] };
  /** The case's Dispatch proxy's record of the session's write requests of the Send. */
  proxied: { at: number; path: string; body?: string; status?: number; heldAt?: number }[];
  /** Each change of Dispatch's record of the Send's latest attempt (watch-attempt). */
  watch: AttemptRead[];
  /** The reads the driver made at a named point of the case (snapshot). */
  reads: Record<string, AttemptRead>;
  /** What the driver recorded of the case (facts.json). */
  driven: Record<string, unknown>;
  /** Every line the case's claude-envoy servers wrote to stderr. */
  stderr: string[];
  /** The bridge's log lines that name the Send. */
  bridged: string[];
  /** When each main model request whose newest user text carries the Send came. */
  requests: number[];
  /** The transcript's user rows that carry the Send. */
  rows: { timestamp?: string; carriedAs: string }[];
  /** What the driver sampled of Claude Code and the claude-envoy server (sample-procs). */
  procs: ProcSample[];
  /** The listener's and Dispatch's session windows as each ran (session-windows.json). */
  windows: unknown;
  /** The card's rule over a stored attempt, or why attempt-outcome.ts could not be read. */
  card: ((delivery: Record<string, unknown>, sessionGone: boolean) => CardRead) | string;
};
export type SendJudgement = { verdict: string; facts: Record<string, unknown> };

function stamp(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

/** The card's rule over `read`, the session gone where Dispatch no longer listed it, or why it
 *  cannot be read. */
function cardOf(facts: SendFacts, read: AttemptRead | undefined): CardRead | string {
  if (typeof facts.card === "string") return `the card's rule could not be read: ${facts.card}`;
  if (read?.delivery === undefined) return "no read of the attempt";
  if (read.listed === undefined) return "no read of Dispatch's list of sessions";
  return facts.card(read.delivery, !read.listed);
}

/** The error the servers' relays logged with each frame they failed, in order. */
function failures(stderr: string[]): string[] {
  return stderr.flatMap((line) => {
    const error = /consumer delivery: frame \d+ failed.*? — (.*)$/.exec(line)?.[1];
    return error === undefined ? [] : [error];
  });
}

/** Each 2xx handoff record of the Send in Dispatch's log between `from` and `to`, and the first 2xx
 *  clear after it and before the next record. */
function offersAtDispatch(facts: SendFacts, from: number, to: number) {
  const within = (post: Post) => ok(post) && post.at >= from && post.at <= to;
  const records = facts.posts.handoffs.filter(within);
  const clears = facts.posts.clears.filter(within);
  return records.map((record, index) => {
    const next = records[index + 1]?.at ?? Number.POSITIVE_INFINITY;
    const clear = clears.find((each) => each.at >= record.at && each.at < next);
    return { recordedAt: record.time, clearedAt: clear?.time ?? null };
  });
}

/** Each handoff time Dispatch stored for the Send between `from` and `to`, by the watch, and
 *  whether a read after it found the record cleared (`handoff` pending, `handed_over_at` null). */
function handoffsStored(facts: SendFacts, from: number, to: number) {
  const stored: { handedOverAt: string; cleared: boolean }[] = [];
  for (const read of facts.watch) {
    if (read.at < from || read.at > to) continue;
    const handoff = read.delivery?.handoff;
    const time = read.delivery?.handed_over_at;
    if (handoff === "recorded" && typeof time === "string") {
      if (stored.at(-1)?.handedOverAt !== time) stored.push({ handedOverAt: time, cleared: false });
    } else if (handoff === "pending" && time == null) {
      const last = stored.at(-1);
      if (last) last.cleared = true;
    }
  }
  return stored;
}

/** What each read's stored fields say beyond an attempt that waits: a receipt other than pending,
 *  Dispatch's expiry, a hold, a reply, a withdrawal, a cannot-tell or a failure. */
function beyondWaiting(reads: AttemptRead[]): string[] {
  const faults = new Set<string>();
  for (const { delivery } of reads) {
    if (delivery === undefined) continue;
    if (delivery.write_receipt !== "pending")
      faults.add(`write_receipt ${String(delivery.write_receipt ?? "none")}`);
    for (const name of [
      "write_receipt_expired_at",
      "held_reason",
      "reply_id",
      "withdrawn_at",
      "reply_reason",
    ])
      if (delivery[name] != null) faults.add(`${name} ${String(delivery[name])}`);
    if (delivery.state === "failed") faults.add("state failed");
  }
  return [...faults];
}

/** Why the process `name` did not stay as the case needed from `from` to `to`, by its samples, the
 *  last one before `from` included: stopped (state T or t) where `stopped`, else alive. */
function heldThroughout(
  procs: ProcSample[],
  name: string,
  from: number,
  to: number,
  stopped: boolean
): string | undefined {
  const mine = procs.filter((sample) => sample.name === name).sort((a, b) => a.at - b.at);
  const before = mine.filter((sample) => sample.at <= from).at(-1);
  if (before === undefined) return `no sample of ${name} from before ${from}`;
  const off = [before, ...mine.filter((sample) => sample.at > from && sample.at <= to)].find(
    (sample) => sample.gone === true || (stopped && sample.state !== "T" && sample.state !== "t")
  );
  if (off === undefined) return undefined;
  return `${name} read ${off.gone === true ? "gone" : `state ${String(off.state)}`} at ${off.at}, between ${from} and ${to}`;
}

function durationMs(value: unknown): number | undefined {
  const found = typeof value === "string" ? /^(\d+)(ms|s|m|h)$/.exec(value) : null;
  if (!found) return undefined;
  const units: Record<string, number> = { ms: 1, s: 1_000, m: 60_000, h: 3_600_000 };
  return Number(found[1]) * (units[found[2] ?? ""] ?? Number.NaN);
}

/** Why the run's short session windows were not in force where the case ended its session: the
 *  listener and Dispatch ran with one gone horizon under an hour (`windows`, read from each one's
 *  environment), and Dispatch stopped listing the session within twice it and 15 s of the end. */
export function shortHorizon(
  windows: unknown,
  driven: Record<string, unknown>
): string | undefined {
  const listener = durationMs(field(field(windows, "listener"), "ENVOY_SESSION_GONE_HORIZON"));
  const dispatch = durationMs(field(field(windows, "dispatch"), "ENVOY_SESSION_GONE_HORIZON"));
  if (listener === undefined || listener !== dispatch || listener >= 3_600_000)
    return `the short gone horizon is not in force: ${JSON.stringify(windows ?? null)}`;
  const ended = stamp(driven.killedAt);
  const gone = stamp(driven.goneAt);
  if (ended === undefined || gone === undefined)
    return "no time was recorded at which Dispatch stopped listing the session after its end";
  if (gone - ended > 2 * listener + 15_000)
    return `Dispatch listed the session ${gone - ended} ms after its end, past twice the gone horizon (${listener} ms) and 15 s`;
  return undefined;
}

/** The reason a taken receipt's body carries, where the body is one. */
function takenReason(body: string | undefined): unknown {
  try {
    return field(field(JSON.parse(body ?? ""), "taken"), "reason");
  } catch {
    return undefined;
  }
}

/** The Send of a terminal session whose mod stopped polling: Claude Code stopped by its pid past
 *  the mod's held poll, then the Send. Each offer queues at the mod link and fails not sent
 *  (`ModRequestNotSentError`), which wrote nothing, so each offer's record is cleared. Over two
 *  offers Dispatch stores a waiting attempt, every handoff time it stored is cleared before the
 *  next offer records a new one, and while the session lives the card reads the waiting line,
 *  never "Not delivered". */
function waitingVerdict(f: SendFacts): SendJudgement {
  const stoppedAt = stamp(f.driven.stoppedAt);
  const sentAt = stamp(f.driven.sentAt);
  const continuedAt = stamp(f.driven.continuedAt);
  const errors = failures(f.stderr);
  const notSent = errors.filter((error) => NOT_SENT.test(error));
  const span = sentAt !== undefined && continuedAt !== undefined;
  const offers = span ? offersAtDispatch(f, sentAt, continuedAt) : [];
  const stored = span ? handoffsStored(f, sentAt, continuedAt) : [];
  const waiting = f.reads.waiting;
  const card = cardOf(f, waiting);
  const facts: Record<string, unknown> = {
    stoppedAt,
    sentAt,
    continuedAt,
    errorKinds: errors,
    offersFailedNotSent: notSent.length,
    offersAtDispatch: offers,
    handoffsStored: stored,
    waitingRead: waiting ?? null,
    card,
    afterContinue: {
      modelRequests: continuedAt === undefined ? null : f.requests.filter((t) => t > continuedAt),
      transcriptRows: f.rows,
      latest: f.deliveries.at(-1) ?? null,
    },
  };
  if (stoppedAt === undefined || sentAt === undefined || continuedAt === undefined)
    return { verdict: "UNSTAGED: no stop, Send or continue of Claude Code was recorded", facts };
  if (sentAt - stoppedAt <= MOD_POLL_HOLD_MS)
    return {
      verdict: `UNSTAGED: the Send went ${sentAt - stoppedAt} ms after Claude Code stopped, within the mod's held poll (${MOD_POLL_HOLD_MS} ms)`,
      facts,
    };
  const held =
    heldThroughout(f.procs, "claude", sentAt, continuedAt, true) ??
    heldThroughout(f.procs, "server", sentAt, continuedAt, false);
  if (held) return { verdict: `UNSTAGED: ${held}`, facts };
  const faults: string[] = [];
  if (notSent.length < 2) faults.push(`${notSent.length} offer(s) failed not sent, not two`);
  const cycled = offers.filter((offer) => offer.clearedAt !== null).length;
  if (cycled < 2)
    faults.push(
      `${cycled} offer(s) recorded then cleared in Dispatch's log, not two (${JSON.stringify(offers)})`
    );
  if (stored.length < 2 || stored.slice(0, 2).some((each) => !each.cleared))
    faults.push(`Dispatch stored ${JSON.stringify(stored)}, not two handoff times each cleared`);
  const accepted = f.posts.accept.find(ok)?.at;
  const reads = f.watch.filter(
    (read) => accepted !== undefined && read.at >= accepted && read.at <= continuedAt
  );
  const beyond = beyondWaiting(reads);
  if (beyond.length > 0)
    faults.push(`Dispatch stored more than a waiting attempt: ${beyond.join(", ")}`);
  const notDelivered = reads.filter((read) => {
    const shown = cardOf(f, read);
    return (
      read.listed === true &&
      typeof shown !== "string" &&
      (shown.outcome === "unconfirmed" || (shown.lines[0] ?? "").startsWith("Not delivered"))
    );
  });
  if (notDelivered.length > 0)
    faults.push(`the card read "Not delivered" while the session lived, at ${notDelivered[0]?.at}`);
  const firstEnd = f.posts.clears.find(ok)?.at ?? accepted;
  if (typeof card === "string") faults.push(card);
  else if (
    waiting === undefined ||
    firstEnd === undefined ||
    waiting.at <= firstEnd ||
    waiting.listed !== true ||
    card.outcome !== "pending" ||
    card.lines[0] !== WAITING_LINE
  )
    faults.push(
      `past an offer, the session listed ${String(waiting?.listed)}, the card reads ${card.outcome} ${JSON.stringify(card.lines)}, not the waiting line`
    );
  const early = f.requests.filter((t) => t < continuedAt).length;
  if (early > 0) faults.push(`${early} model request(s) carried it while Claude Code was stopped`);
  return { verdict: faults.length === 0 ? "PASS" : `WAITING GATE: ${faults.join("; ")}`, facts };
}

/** The same Send as `waitingVerdict`'s, its session then ended by a kill of the stopped Claude
 *  Code, by the same pid, with the server below it, after an offer's clear: once Dispatch stops
 *  listing the session, its gone deadline fails the cleared attempt, and the card reads "Not
 *  delivered". */
function clearedVerdict(f: SendFacts): SendJudgement {
  const stoppedAt = stamp(f.driven.stoppedAt);
  const sentAt = stamp(f.driven.sentAt);
  const killedAt = stamp(f.driven.killedAt);
  const errors = failures(f.stderr);
  const notSent = errors.filter((error) => NOT_SENT.test(error));
  const span = sentAt !== undefined && killedAt !== undefined;
  const offers = span ? offersAtDispatch(f, sentAt, killedAt) : [];
  const stored = span ? handoffsStored(f, sentAt, killedAt) : [];
  const gone = f.reads.gone;
  const card = cardOf(f, gone);
  const horizon = shortHorizon(f.windows, f.driven);
  const facts: Record<string, unknown> = {
    stoppedAt,
    sentAt,
    killedAt,
    goneAt: stamp(f.driven.goneAt) ?? null,
    errorKinds: errors,
    offersFailedNotSent: notSent.length,
    offersAtDispatch: offers,
    handoffsStored: stored,
    sessionGone: gone?.listed === false,
    goneRead: gone ?? null,
    card,
    horizon: horizon ?? "in force",
  };
  if (stoppedAt === undefined || sentAt === undefined || killedAt === undefined)
    return { verdict: "UNSTAGED: no stop, Send or kill of Claude Code was recorded", facts };
  if (sentAt - stoppedAt <= MOD_POLL_HOLD_MS)
    return {
      verdict: `UNSTAGED: the Send went ${sentAt - stoppedAt} ms after Claude Code stopped, within the mod's held poll (${MOD_POLL_HOLD_MS} ms)`,
      facts,
    };
  const held =
    heldThroughout(f.procs, "claude", sentAt, killedAt, true) ??
    heldThroughout(f.procs, "server", sentAt, killedAt, false);
  if (held) return { verdict: `UNSTAGED: ${held}`, facts };
  if (horizon) return { verdict: `UNSTAGED: ${horizon}`, facts };
  const before = (post: Post) => ok(post) && post.at <= killedAt;
  const lastRecord = f.posts.handoffs.filter(before).at(-1);
  const lastClear = f.posts.clears.filter(before).at(-1);
  if (lastRecord !== undefined && lastClear !== undefined && lastClear.at < lastRecord.at)
    return {
      verdict: `UNSTAGED: the kill came while a later offer's record (${lastRecord.time}) stood, past the last clear (${lastClear.time})`,
      facts,
    };
  const faults: string[] = [];
  if (notSent.length < 2) faults.push(`${notSent.length} offer(s) failed not sent, not two`);
  const cycled = offers.filter((offer) => offer.clearedAt !== null).length;
  if (cycled < 2)
    faults.push(
      `${cycled} offer(s) recorded then cleared in Dispatch's log, not two (${JSON.stringify(offers)})`
    );
  if (stored.length < 2 || stored.some((each) => !each.cleared))
    faults.push(`Dispatch stored ${JSON.stringify(stored)}, not two handoff times each cleared`);
  if (gone?.listed !== false) faults.push("Dispatch still listed the session at the read");
  if (typeof card === "string") faults.push(card);
  else if (card.outcome !== "unconfirmed" || !(card.lines[0] ?? "").startsWith(NOT_DELIVERED))
    faults.push(
      `the card reads ${card.outcome} ${JSON.stringify(card.lines)}, not "Not delivered"`
    );
  if (gone?.delivery?.write_receipt_expired_at == null)
    faults.push("Dispatch's gone deadline recorded no expiry of the attempt");
  if (f.requests.length > 0) faults.push(`${f.requests.length} model request(s) carried it`);
  return { verdict: faults.length === 0 ? "PASS" : `CLEARED GATE: ${faults.join("; ")}`, facts };
}

/** A Send handed over, its session then ended for real before any receipt: the case's Dispatch
 *  proxy held its write receipt when the session's host was killed. Once Dispatch stops listing
 *  the session it keeps the attempt's recorded handoff, from before the end, and the card reads
 *  the Send undecided, never "Not delivered". */
function goneVerdict(f: SendFacts): SendJudgement {
  const killedAt = stamp(f.driven.killedAt);
  const gone = f.reads.gone;
  const delivery = gone?.delivery;
  const card = cardOf(f, gone);
  const horizon = shortHorizon(f.windows, f.driven);
  const handedOverAt = Date.parse(String(delivery?.handed_over_at ?? ""));
  const facts: Record<string, unknown> = {
    heldAt: stamp(f.driven.heldAt) ?? null,
    killedAt,
    goneAt: stamp(f.driven.goneAt) ?? null,
    handoff: delivery?.handoff ?? null,
    handedOverAt: delivery?.handed_over_at ?? null,
    sessionGone: gone?.listed === false,
    goneRead: gone ?? null,
    card,
    horizon: horizon ?? "in force",
  };
  if (killedAt === undefined)
    return { verdict: "UNSTAGED: no end of the session was recorded", facts };
  if (
    !f.proxied.some(
      (each) =>
        each.path.endsWith("/write-receipts") && each.heldAt !== undefined && each.heldAt < killedAt
    )
  )
    return {
      verdict:
        "UNSTAGED: the proxy held no write receipt of it before the end, so the end may have come before its hand-over",
      facts,
    };
  const receipts = f.posts.receipts.filter(ok).length;
  if (receipts > 0)
    return { verdict: `UNSTAGED: ${receipts} receipt post(s) of it reached Dispatch`, facts };
  if (horizon) return { verdict: `UNSTAGED: ${horizon}`, facts };
  const faults: string[] = [];
  if (delivery?.handoff !== "recorded")
    faults.push(`Dispatch stored handoff ${String(delivery?.handoff ?? "none")}, not recorded`);
  if (!(handedOverAt < killedAt))
    faults.push(
      `Dispatch stored handed_over_at ${String(delivery?.handed_over_at ?? "none")}, not before the end`
    );
  if (gone?.listed !== false) faults.push("Dispatch still listed the session at the read");
  if (typeof card === "string") faults.push(card);
  else if (card.outcome !== "pending" || card.lines[0] !== UNDECIDED_LINE)
    faults.push(
      `the card reads ${card.outcome} ${JSON.stringify(card.lines)}, not the undecided input's held line`
    );
  if (delivery !== undefined) {
    const beyond = beyondWaiting([gone as AttemptRead]);
    if (beyond.length > 0) faults.push(`Dispatch stored ${beyond.join(", ")}`);
  }
  return { verdict: faults.length === 0 ? "PASS" : `GONE GATE: ${faults.join("; ")}`, facts };
}

/** A Send the released bridge wrote as the step after F's held turn: F's release ends that step;
 *  where the bridge then answers the Send not taken (its exact words, no code), the Send runs at
 *  most once: one model request, at most one row of its words, no second offer to the bridge, and
 *  its outcome the written receipt of its words row or the cannot-tell at its bound. Where the
 *  bridge answers it taken the run proves nothing here. */
function notTakenVerdict(f: SendFacts): SendJudgement {
  const releasedAt = stamp(f.driven.releasedAt);
  const queuedAt = stamp(field(f.driven.queued, "at"));
  const answers = failures(f.stderr).filter((error) => error.endsWith(`: ${RELEASED_NOT_TAKEN}`));
  const offered = f.bridged.filter((line) =>
    /Envoy delivery \S+ (waits for the next step|starts a turn)/.test(line)
  );
  const latest = f.deliveries.at(-1);
  const accept = f.posts.accept.find(ok);
  const replies = f.posts.replies.filter(ok);
  const receipts = f.posts.receipts.filter(ok);
  const outcome =
    latest?.write_receipt === "written" && receipts.length === 1 && replies.length === 0
      ? "the written receipt of its words row"
      : latest?.reply_reason === UNTOLD_REASON &&
          replies.length === 1 &&
          latest?.write_receipt !== "written"
        ? "the cannot-tell"
        : "neither";
  const facts: Record<string, unknown> = {
    branch: answers.length > 0 ? "answered not taken" : "answered taken",
    notTakenAnswers: answers,
    queued: f.driven.queued ?? null,
    releasedAt: releasedAt ?? null,
    offeredToBridge: offered,
    modelRequests: f.requests.length,
    transcriptRows: f.rows.length,
    outcome,
    cannotTellAfterAcceptMs: replies[0] && accept ? replies[0].at - accept.at : null,
    latest: latest ?? null,
  };
  if (queuedAt === undefined || releasedAt === undefined || !(queuedAt < releasedAt))
    return {
      verdict:
        "UNSTAGED: the bridge was not seen holding it behind F's held turn before F's release",
      facts,
    };
  if (answers.length === 0)
    return {
      verdict:
        "UNSTAGED: the released bridge answered it taken, with no not-taken answer reaching the plugin, which is the bound case's branch",
      facts,
    };
  const faults: string[] = [];
  if (f.requests.length !== 1) faults.push(`${f.requests.length} model request(s) carried it`);
  if (f.rows.length > 1) faults.push(`${f.rows.length} transcript rows of its words`);
  if (offered.length !== 1) faults.push(`the bridge was offered it ${offered.length} times`);
  if (outcome === "neither")
    faults.push(
      `its outcome is neither its words row's written receipt nor the cannot-tell: receipt ${String(latest?.write_receipt ?? "none")}, reason ${String(latest?.reply_reason ?? "none")}, ${receipts.length} receipt post(s), ${replies.length} reply post(s)`
    );
  if (
    outcome === "the cannot-tell" &&
    accept &&
    replies[0] &&
    replies[0].at - accept.at < SEND_BOUND_MS
  )
    faults.push(
      `the cannot-tell posted ${replies[0].at - accept.at} ms after the accept, before its bound`
    );
  if (latest?.state === "failed" || latest?.withdrawn_at != null)
    faults.push(
      `Dispatch stored state ${String(latest?.state)}, withdrawn_at ${String(latest?.withdrawn_at ?? "none")}`
    );
  return { verdict: faults.length === 0 ? "PASS" : `NOT-TAKEN GATE: ${faults.join("; ")}`, facts };
}

/** A Send the released bridge holds for the step after F's held turn past the Send's bound, so its
 *  write to that bridge is still open when the cannot-tell posts there; F's release then lets the
 *  bridge write it and answer it taken, on which the plugin posts the taken receipt with reason
 *  `row_unsaved`, and the card reads the taken status whose record is not saved yet. A written
 *  receipt of its words row may replace that status after. Where the bridge answers it not taken
 *  the run proves nothing here. */
function boundVerdict(f: SendFacts): SendJudgement {
  const releasedAt = stamp(f.driven.releasedAt);
  const queuedAt = stamp(field(f.driven.queued, "at"));
  const answers = failures(f.stderr).filter((error) => error.endsWith(`: ${RELEASED_NOT_TAKEN}`));
  const accept = f.posts.accept.find(ok);
  const replies = f.posts.replies.filter(ok);
  const cannotTell = replies[0];
  const takenPosts = f.proxied.filter(
    (each) => each.path.endsWith("/write-receipts") && takenReason(each.body) === "row_unsaved"
  );
  const takenPost = takenPosts[0];
  const takenRead = f.reads.taken;
  const card = cardOf(f, takenRead);
  const early =
    releasedAt === undefined
      ? []
      : f.rows.filter((row) => Date.parse(row.timestamp ?? "") < releasedAt);
  const facts: Record<string, unknown> = {
    branch: answers.length > 0 ? "answered not taken" : "answered taken",
    notTakenAnswers: answers,
    queued: f.driven.queued ?? null,
    releasedAt: releasedAt ?? null,
    cannotTell: cannotTell ?? null,
    cannotTellAfterAcceptMs: cannotTell && accept ? cannotTell.at - accept.at : null,
    takenPosts,
    takenRead: takenRead ?? null,
    card,
    modelRequests: f.requests.length,
    transcriptRows: f.rows,
    latest: f.deliveries.at(-1) ?? null,
  };
  if (queuedAt === undefined || releasedAt === undefined || !(queuedAt < releasedAt))
    return {
      verdict:
        "UNSTAGED: the bridge was not seen holding it behind F's held turn before F's release",
      facts,
    };
  if (early.length > 0)
    return {
      verdict: `UNSTAGED: Claude Code wrote ${early.length} row(s) of it before F's release, so its write was not open at its bound`,
      facts,
    };
  if (answers.length > 0)
    return {
      verdict:
        "UNSTAGED: the released bridge answered it not taken, which is the not-taken case's branch",
      facts,
    };
  const faults: string[] = [];
  if (cannotTell === undefined || accept === undefined) faults.push("no cannot-tell reply posted");
  else {
    if (cannotTell.at - accept.at < SEND_BOUND_MS)
      faults.push(
        `the cannot-tell posted ${cannotTell.at - accept.at} ms after the accept, before its bound`
      );
    if (cannotTell.at >= releasedAt)
      faults.push("the cannot-tell posted only after F's release, once the write could end");
  }
  if (replies.length > 1) faults.push(`${replies.length} reply posts`);
  if (!f.deliveries.some((each) => each.reply_reason === UNTOLD_REASON))
    faults.push(`no attempt carries the cannot-tell reason ${UNTOLD_REASON}`);
  if (takenPost === undefined) faults.push("no taken receipt with reason row_unsaved was posted");
  else {
    if (cannotTell !== undefined && takenPost.at <= cannotTell.at)
      faults.push("the taken receipt was posted before the cannot-tell");
    if (takenPost.status === undefined || takenPost.status < 200 || takenPost.status >= 300)
      faults.push(`Dispatch answered the taken receipt ${String(takenPost.status ?? "nothing")}`);
  }
  const delivery = takenRead?.delivery;
  if (
    delivery?.write_receipt !== "taken" ||
    takenReason(JSON.stringify(delivery)) !== "row_unsaved"
  )
    faults.push(
      `past the taken receipt Dispatch stored write_receipt ${String(delivery?.write_receipt ?? "none")}, taken ${JSON.stringify(delivery?.taken ?? null)}`
    );
  if (typeof card === "string") faults.push(card);
  else if (card.outcome !== "taken" || card.lines[0] !== TAKEN_UNSAVED_LINE)
    faults.push(
      `the card reads ${card.outcome} ${JSON.stringify(card.lines)}, not the taken status`
    );
  if (f.requests.length !== 1) faults.push(`${f.requests.length} model request(s) carried it`);
  if (f.rows.length > 1) faults.push(`${f.rows.length} transcript rows of its words`);
  return { verdict: faults.length === 0 ? "PASS" : `BOUND GATE: ${faults.join("; ")}`, facts };
}

/** The gate of the judged Send `key` (`SEND_GATES`). */
export function sendVerdict(key: string, facts: SendFacts): SendJudgement {
  switch (SEND_GATES[key]) {
    case "waiting":
      return waitingVerdict(facts);
    case "cleared":
      return clearedVerdict(facts);
    case "gone":
      return goneVerdict(facts);
    case "not-taken":
      return notTakenVerdict(facts);
    case "bound":
      return boundVerdict(facts);
    default:
      return { verdict: `UNSTAGED: ${key} is no Send a gate of these cases judges`, facts: {} };
  }
}

/** The verdict of a case of a Send no restart decides itself: where it ends its session, whether
 *  the short horizon was in force (`shortHorizon`); otherwise its Sends' gates alone decide it. */
export function sendCaseVerdict(
  name: string,
  windows: unknown,
  driven: Record<string, unknown>
): string {
  if (SEND_CASES[name]?.endsSession !== true) return "PASS";
  const off = shortHorizon(windows, driven);
  return off === undefined ? "PASS" : `UNSTAGED: ${off}`;
}

function flag(args: string[], name: string, fallback?: string): string {
  const at = args.indexOf(name);
  if (at >= 0 && at + 1 < args.length) return args[at + 1] as string;
  if (fallback !== undefined) return fallback;
  throw new Error(`${name} is required`);
}

// ---- dispatch-proxy ------------------------------------------------------------------------
// The control port answers POST /hold {"path": <regex>} with the rule it made, which holds each
// later POST to a matching path at the request; GET /held?rule=<rule> with what that rule holds
// now; POST /forward {"rule": <rule>} by sending on to Dispatch what the rule holds now, the rule
// holding each later post still; POST /end {"rule": <rule>} by sending on what it holds and ending
// it; and POST /drop {"rule": <rule>} by closing each held connection unanswered, so none of them
// reaches Dispatch, and ending the rule, so every later post passes.
async function dispatchProxy(args: string[]) {
  const proxy = new DispatchProxy(flag(args, "--upstream"), flag(args, "--log"), () => ({
    tree: [],
  }));
  await proxy.start();
  const rules = new Map<string, DispatchRule>();
  const control = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (request.method === "POST" && url.pathname === "/hold") {
        const path = String(field(await request.json(), "path"));
        const rule = proxy.rule(
          { method: "POST", path: new RegExp(path) },
          { kind: "hold", at: "request" }
        );
        rules.set(rule.name, rule);
        return Response.json({ rule: rule.name });
      }
      const rule = rules.get(
        request.method === "GET"
          ? String(url.searchParams.get("rule"))
          : String(field(await request.json(), "rule"))
      );
      if (!rule) return Response.json({ error: "no such rule" }, { status: 404 });
      const held = rule
        .held()
        .map((each) => ({ seq: each.seq, path: each.path, at: each.heldAt ?? each.at }));
      if (request.method === "GET" && url.pathname === "/held") return Response.json(held);
      if (request.method === "POST" && url.pathname === "/forward") {
        rule.release("forward");
        return Response.json({ forwarded: held });
      }
      if (request.method === "POST" && (url.pathname === "/end" || url.pathname === "/drop")) {
        if (url.pathname === "/drop") rule.release("drop");
        rule.end();
        rules.delete(rule.name);
        return Response.json(url.pathname === "/drop" ? { dropped: held } : { forwarded: held });
      }
      return Response.json({ error: "no such route" }, { status: 404 });
    },
  });
  writeFileSync(flag(args, "--port-file"), proxy.url);
  writeFileSync(flag(args, "--control-file"), `http://127.0.0.1:${control.port}`);
}

// ---- watch-attempt, snapshot, sample-procs --------------------------------------------------
async function latestAttempt(
  dispatch: string,
  user: string,
  id: string
): Promise<Record<string, unknown> | undefined> {
  const answer = await fetch(`${dispatch}/api/v1/messages/${encodeURIComponent(id)}`, {
    headers: { "X-Dispatch-User": user },
    signal: AbortSignal.timeout(5_000),
  });
  if (!answer.ok) throw new Error(`Dispatch answered the read of message ${id} ${answer.status}`);
  const listed = field(field(await answer.json(), "message"), "deliveries");
  const latest: unknown = Array.isArray(listed) ? listed.at(-1) : undefined;
  return typeof latest === "object" && latest !== null
    ? Object.fromEntries(Object.entries(latest))
    : undefined;
}

/** Whether Dispatch's list of sessions, the one the card reads a session gone by, names `session`. */
async function listsSession(dispatch: string, user: string, session: string): Promise<boolean> {
  const answer = await fetch(`${dispatch}/api/v1/agents`, {
    headers: { "X-Dispatch-User": user },
    signal: AbortSignal.timeout(5_000),
  });
  if (!answer.ok) throw new Error(`Dispatch answered the read of its sessions ${answer.status}`);
  const body: unknown = await answer.json();
  const agents = Array.isArray(body) ? body : field(body, "agents");
  return Array.isArray(agents) && agents.some((agent) => field(agent, "session_id") === session);
}

// watch-attempt appends each change of the Send's latest attempt and of whether Dispatch lists the
// session to --out, the attempt read every 100 ms and the list every second, until it is stopped.
async function watchAttempt(args: string[]) {
  const [dispatch, user, id, session, out] = [
    "--dispatch",
    "--user",
    "--id",
    "--session",
    "--out",
  ].map((name) => flag(args, name)) as [string, string, string, string, string];
  let last = "";
  let listed: boolean | undefined;
  let listedAt = 0;
  for (;;) {
    const at = Date.now();
    let seen: Record<string, unknown>;
    try {
      if (at - listedAt >= 1_000) {
        listed = await listsSession(dispatch, user, session);
        listedAt = at;
      }
      seen = { listed, delivery: await latestAttempt(dispatch, user, id) };
    } catch (error) {
      seen = { error: String(error) };
    }
    const said = JSON.stringify(seen);
    if (said !== last) appendFileSync(out, `${JSON.stringify({ at, ...seen })}\n`);
    last = said;
    await Bun.sleep(100);
  }
}

// snapshot writes one read of the Send's latest attempt and of whether Dispatch lists the session
// to --out, the read the card's rule is judged over at that point of the case.
async function snapshot(args: string[]) {
  const dispatch = flag(args, "--dispatch");
  const user = flag(args, "--user");
  const at = Date.now();
  const [delivery, listed] = await Promise.all([
    latestAttempt(dispatch, user, flag(args, "--id")),
    listsSession(dispatch, user, flag(args, "--session")),
  ]);
  writeFileSync(flag(args, "--out"), `${JSON.stringify({ at, listed, delivery }, null, 2)}\n`);
}

// sample-procs reads, every 250 ms until it is stopped, each process `--pid PID:START:NAME` names,
// held to the start time /proc gives it, and appends to --out each change of its state, or that it
// is gone: no process of that pid started then.
async function sampleProcs(args: string[]) {
  const out = flag(args, "--out");
  const named = args
    .filter((_, index) => args[index - 1] === "--pid")
    .map((spec) => {
      const [pid, start, name] = spec.split(":");
      return { pid, start, name: name ?? spec };
    });
  const last = new Map<string, string>();
  for (;;) {
    const at = Date.now();
    for (const each of named) {
      let state: string | undefined;
      try {
        const stat = readFileSync(`/proc/${each.pid}/stat`, "utf8");
        const fields = stat.slice(stat.lastIndexOf(") ") + 2).split(" ");
        if (fields[19] === each.start) state = fields[0];
      } catch {
        state = undefined;
      }
      if (last.get(each.name) === (state ?? "gone")) continue;
      last.set(each.name, state ?? "gone");
      appendFileSync(
        out,
        `${JSON.stringify(state === undefined ? { at, name: each.name, gone: true } : { at, name: each.name, state })}\n`
      );
    }
    await Bun.sleep(250);
  }
}

if (import.meta.main) {
  const [mode, ...rest] = process.argv.slice(2);
  const modes: Record<string, (args: string[]) => Promise<void>> = {
    "dispatch-proxy": dispatchProxy,
    "watch-attempt": watchAttempt,
    snapshot,
    "sample-procs": sampleProcs,
  };
  const run = modes[mode ?? ""];
  if (!run) {
    console.error(`usage: upgrade-row-r2.ts <${Object.keys(modes).join("|")}> …`);
    process.exit(2);
  }
  await run(rest);
}
