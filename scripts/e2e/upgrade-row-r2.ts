#!/usr/bin/env bun
// The R2 rows of scripts/e2e/upgrade-row.sh: a Send written before a restart (cases T, B0, B1, B2
// and B3). Subcommand:
//   dispatch-proxy  a proxy in front of Dispatch for one case (lib/served-rows-dispatch-proxy.ts),
//                   which the case's claude-envoy reaches through DISPATCH_URL, with a control port
//                   that holds a route's posts at the request and drops what it holds
// It also exports the R2 gates `upgrade-row.ts read` judges those Sends by.
import { existsSync, readFileSync, writeFileSync } from "node:fs";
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

function flag(args: string[], name: string, fallback?: string): string {
  const at = args.indexOf(name);
  if (at >= 0 && at + 1 < args.length) return args[at + 1] as string;
  if (fallback !== undefined) return fallback;
  throw new Error(`${name} is required`);
}

// ---- dispatch-proxy ------------------------------------------------------------------------
// The control port answers POST /hold {"path": <regex>} with the rule it made, which holds each
// later POST to a matching path at the request; GET /held?rule=<rule> with what that rule holds
// now; and POST /drop {"rule": <rule>} by closing each held connection unanswered, so none of them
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
      if (request.method === "POST" && url.pathname === "/drop") {
        rule.release("drop");
        rule.end();
        rules.delete(rule.name);
        return Response.json({ dropped: held });
      }
      return Response.json({ error: "no such route" }, { status: 404 });
    },
  });
  writeFileSync(flag(args, "--port-file"), proxy.url);
  writeFileSync(flag(args, "--control-file"), `http://127.0.0.1:${control.port}`);
}

if (import.meta.main) {
  const [mode, ...rest] = process.argv.slice(2);
  const modes: Record<string, (args: string[]) => Promise<void>> = {
    "dispatch-proxy": dispatchProxy,
  };
  const run = modes[mode ?? ""];
  if (!run) {
    console.error(`usage: upgrade-row-r2.ts <${Object.keys(modes).join("|")}> …`);
    process.exit(2);
  }
  await run(rest);
}
