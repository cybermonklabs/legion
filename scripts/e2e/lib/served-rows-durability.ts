// c-output-durability's served rows.
import { closeSync, existsSync, fstatSync, openSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { loadEarlier, padAfterLeaf } from "./served-rows-answer";
import { OUTPUT_HELD, UNDECIDED_LINE } from "./served-rows-held";
import { RECORD_LINE, storeDownAtStart } from "./served-rows-refusals";
import type { RowContext } from "./served-rows-run";
import { pluginKind, pluginKindHolds, type Session } from "./served-rows-session";
import {
  check,
  field,
  jsonLines,
  percentile,
  RowFailure,
  sleep,
  token,
  waitFor,
} from "./served-rows-stack";
import type { LiveView } from "./served-rows-view";
import type { OwnedProcess } from "./session-recovery-host";

/** A Go duration as time.Duration.String prints it ("1.5s", "250ms", "1m2.5s"), in milliseconds. */
export function goDurationMs(text: string): number | undefined {
  const units: Record<string, number> = {
    h: 3_600_000,
    m: 60_000,
    s: 1000,
    ms: 1,
    µs: 0.001,
    us: 0.001,
    ns: 0.000001,
  };
  let total = 0;
  let matched = "";
  for (const part of text.matchAll(/([0-9.]+)(h|ms|m|s|µs|us|ns)/g)) {
    total += Number(part[1]) * (units[part[2] as string] as number);
    matched += part[0];
  }
  return matched === text && matched !== "" ? total : undefined;
}

interface HandoffSample {
  token: string;
  id: string;
  rows: number;
  handoffMs: number | undefined;
  // How the write was seen: a rise of the bytes waiting in Claude Code's stdin, or, where Claude
  // Code read the line within the sampler's millisecond, the bridge's reading of its echo.
  witness: "stdin" | "echo" | "none";
  handoverRecordMs: number | undefined;
  acceptToHandoffMs: number | undefined;
  // Claude Code's own user row of the Send, which it writes once it reads the line: after a turn's
  // Stop hooks, so later than the bridge's handoff by however long they ran.
  claudeRowMs: number | undefined;
  handoffRecordedInDispatch: string | null;
  handoffMarkMs: number | undefined;
  // Where the plugin keeps records: its own call of Dispatch's handoff record, as the session's
  // Dispatch proxy saw it, how long it took, and how long before the bridge's handover record it
  // ended (negative where it ended after).
  handoffRecordCallMs: number | undefined;
  handoffRecordLeadMs: number | undefined;
  writeReceipt: string | null;
}

/** The plugin's calls of Dispatch's handoff record of attempt `attempt` of message `id` that
 *  reached the session's Dispatch proxy, answered with success. */
function handoffRecordCalls(session: Session, id: string, attempt: number | undefined) {
  const path = `/api/v2/messages/${id}/deliveries/${attempt}/handoffs`;
  return (session.dispatchProxy?.exchanges ?? []).filter(
    (exchange) =>
      exchange.method === "POST" &&
      exchange.path === path &&
      exchange.caller.role === "plugin" &&
      exchange.status !== undefined &&
      exchange.status < 300
  );
}

/**
 * Send to handoff: a cohort of 20 person's Sends with no fault, the capture on, the journal in the
 * file and the store. Each is measured from the browser's click on Send to the bridge's handoff to
 * Claude Code: the write of its line to Claude Code's stdin, which a sampler of that pipe sees
 * (claude-served-rows/stdin-sampler.ts), or, where Claude Code read the line within the
 * sampler's millisecond, the bridge's reading of its echo, a later time. The bridge writes the line
 * only once its handover record is durable and its client has recorded the handoff in Dispatch.
 * Every sample is counted; the p90 is at most 1 s. Beside it, as diagnosis:
 * Dispatch's accept to the handoff, the handover record's time, the time the handoff record added
 * (the bridge's line that names how long after it asked Dispatch held the record), and Claude
 * Code's own row of the Send.
 */
export async function sendToHandoff(ctx: RowContext): Promise<void> {
  await measureHandoffs(ctx, false);
}

/**
 * Send to handoff in a session whose plugin keeps records (`pluginRecords`), whose setup the row
 * checks: the bridge asks for no handoff record of a line its plugin does not mark, so the plugin
 * records each Send's handoff in Dispatch itself before it hands the line to the bridge, and the
 * time that call takes is in each sample (the proxy's record of it) and in the p90.
 */
export async function sendToHandoffRecords(ctx: RowContext): Promise<void> {
  await measureHandoffs(ctx, true);
}

async function measureHandoffs(ctx: RowContext, records: boolean): Promise<void> {
  const session = await ctx.session(records ? { pluginRecords: true } : {});
  const stdin = session.sampleStdin();
  const view = await ctx.view(session);
  const anchor = token("anchor");
  await view.send(`Served rows anchor: reply with ${anchor}.`);
  await ctx.answeredAndDrawn(view, anchor);
  // The bridge's write to Claude Code's stdin is seen by the sampler only where Claude Code leaves
  // the bytes unread for a millisecond; otherwise the bound is Claude Code's echo of the line, which
  // comes after the write. Claude Code echoes its next input only seconds after a turn's end (it
  // finishes its own post-turn work first), so each Send goes to an idle Claude Code, as a
  // person's later message does, and the echo bounds the handoff closely from above.
  const IDLE_MS = 8_000;
  await waitFor("the anchor's turn to end", () => session.turnsEnded() >= 1, 60_000, 100);
  await sleep(IDLE_MS);
  const cohort: { token: string; id: string; clickedAt: number }[] = [];
  for (let i = 1; i <= 20; i++) {
    const t = token(`handoff${i}`);
    const sent = await view.send(`Send to handoff ${i}: reply with ${t}.`);
    cohort.push({ token: t, id: sent.id, clickedAt: sent.clickedAt });
    await ctx.answeredAndDrawn(view, t);
    await waitFor(`Send ${i}'s turn to end`, () => session.turnsEnded() >= i + 1, 60_000, 100);
    await sleep(IDLE_MS);
  }
  await view.shot("cohort-answered");
  const journal = session.journalFile();
  const marks = session.lines(
    /the handoff of Envoy delivery \S+ is recorded in Dispatch \S+ after the bridge asked/
  );
  const readings = jsonLines(stdin).map((reading) => ({
    at: Number(reading.at),
    queued: Number(reading.queued),
  }));
  const rises = readings.filter(
    (reading, at) => at > 0 && reading.queued > (readings[at - 1]?.queued ?? 0)
  );
  const samples: HandoffSample[] = [];
  for (const sent of cohort) {
    const handover = journal.find(
      (record) => record.kind === "handover" && record.message === sent.id
    );
    const rows = session.userRows(sent.token);
    const claudeRow = rows
      .map((row) => Date.parse(String(row.timestamp ?? "")))
      .find((at) => Number.isFinite(at));
    const attempt = await ctx.dispatch.latest(sent.id);
    const delivery = String(handover?.id ?? "");
    const mark = marks.find((line) => line.line.includes(`Envoy delivery ${delivery} is recorded`));
    const markMs = mark
      ? goDurationMs(/recorded in Dispatch (\S+) after/.exec(mark.line)?.[1] ?? "")
      : undefined;
    const handoverAt = handover ? Date.parse(String(handover.at)) : undefined;
    const call = handoffRecordCalls(session, sent.id, attempt?.attempt)[0];
    // The take's first evidence, its echo or its transcript row, comes after Claude Code read the
    // line, so it bounds the write from above.
    const echoAt = session.lines(
      new RegExp(`Envoy delivery ${delivery} is taken: its (echo|row|result)`)
    )[0]?.at;
    const rise =
      handoverAt === undefined
        ? undefined
        : rises.find(
            (reading) =>
              reading.at >= handoverAt && reading.at <= (echoAt ?? Number.POSITIVE_INFINITY)
          );
    const writeAt = rise?.at ?? echoAt;
    samples.push({
      token: sent.token,
      id: sent.id,
      rows: rows.length,
      handoffMs: writeAt === undefined ? undefined : writeAt - sent.clickedAt,
      witness: rise ? "stdin" : echoAt !== undefined ? "echo" : "none",
      handoverRecordMs: handoverAt === undefined ? undefined : handoverAt - sent.clickedAt,
      acceptToHandoffMs:
        writeAt !== undefined && attempt?.accepted_at
          ? writeAt - Date.parse(attempt.accepted_at)
          : undefined,
      claudeRowMs: claudeRow === undefined ? undefined : claudeRow - sent.clickedAt,
      handoffRecordedInDispatch: attempt?.handed_over_at ?? null,
      handoffMarkMs: markMs,
      handoffRecordCallMs: call?.endedAt === undefined ? undefined : call.endedAt - call.at,
      handoffRecordLeadMs:
        call?.endedAt === undefined || handoverAt === undefined
          ? undefined
          : handoverAt - call.endedAt,
      writeReceipt: attempt?.write_receipt ?? null,
    });
  }
  const measured = samples.flatMap((sample) =>
    sample.handoffMs === undefined ? [] : [sample.handoffMs]
  );
  const diagnosis = (
    key:
      | "acceptToHandoffMs"
      | "handoffMarkMs"
      | "handoverRecordMs"
      | "claudeRowMs"
      | "handoffRecordCallMs"
      | "handoffRecordLeadMs"
  ) => {
    const values = samples.flatMap((sample) => {
      const value = sample[key];
      return value === undefined ? [] : [value];
    });
    return { p50: percentile(values, 50), p95: percentile(values, 95), count: values.length };
  };
  ctx.facts.samples = samples;
  ctx.facts.p90Ms = percentile(measured, 90);
  ctx.facts.p50Ms = percentile(measured, 50);
  ctx.facts.witnesses = Object.fromEntries(
    ["stdin", "echo", "none"].map((kind) => [
      kind,
      samples.filter((sample) => sample.witness === kind).length,
    ])
  );
  ctx.facts.acceptToHandoff = diagnosis("acceptToHandoffMs");
  ctx.facts.handoffMark = diagnosis("handoffMarkMs");
  ctx.facts.handoverRecord = diagnosis("handoverRecordMs");
  ctx.facts.claudeRow = diagnosis("claudeRowMs");
  ctx.facts.handoffRecordCall = {
    ...diagnosis("handoffRecordCallMs"),
    p90: percentile(
      samples.flatMap((sample) =>
        sample.handoffRecordCallMs === undefined ? [] : [sample.handoffRecordCallMs]
      ),
      90
    ),
  };
  ctx.facts.handoffRecordLead = diagnosis("handoffRecordLeadMs");
  const kind = pluginKind(session);
  ctx.facts.kind = kind;
  if (records)
    check(
      pluginKindHolds(kind, true),
      "the session's plugin keeps records: its receiptBridge is false (no LEGION_CLAUDE_INBOX_RECEIPTS in its environment, while Claude Code's names the bridge's), it saves attempt records, and no line the bridge handed over carries take_receipts",
      kind
    );
  check(
    samples.every((sample) => sample.rows === 1),
    "each Send of the cohort is one user row of Claude Code's transcript",
    samples.map((sample) => ({ token: sample.token, rows: sample.rows }))
  );
  check(measured.length === cohort.length, "every Send-to-handoff sample is counted", {
    expected: cohort.length,
    counted: measured.length,
  });
  if (records)
    check(
      samples.every(
        (sample) =>
          sample.handoffRecordedInDispatch !== null &&
          sample.handoffRecordLeadMs !== undefined &&
          sample.handoffRecordLeadMs >= 0
      ),
      "the plugin recorded each Send's handoff in Dispatch before the bridge's handover record of its line",
      samples.map((sample) => ({
        token: sample.token,
        handedOverAt: sample.handoffRecordedInDispatch,
        callMs: sample.handoffRecordCallMs,
        leadMs: sample.handoffRecordLeadMs,
      }))
    );
  else
    check(
      samples.every(
        (sample) => sample.handoffRecordedInDispatch !== null && sample.handoffMarkMs !== undefined
      ),
      "the bridge waited for each Send's handoff record in Dispatch before its handoff",
      samples.map((sample) => ({
        token: sample.token,
        handedOverAt: sample.handoffRecordedInDispatch,
        markMs: sample.handoffMarkMs,
      }))
    );
  const p90 = ctx.facts.p90Ms as number;
  if (p90 > 1000)
    throw new RowFailure("the Send-to-handoff p90 is at most 1 s", {
      p90Ms: p90,
      samples: measured,
    });
  check(
    samples.every((sample) => sample.writeReceipt === "written"),
    "each Send of the cohort reads written in Dispatch",
    samples.map((sample) => ({ token: sample.token, writeReceipt: sample.writeReceipt }))
  );
}

/**
 * Idle controls: while no turn runs because a Send is held, no Stop is offered; a Stop that names
 * the ended turn is answered nothing_to_stop, withdraws nothing and leaves the held Send held. The
 * session store is down at the bridge's start; a turn of the daemon's own prompt, which needs no
 * record, runs and ends, with the bridge's turns watch naming it; then a person's Send G is refused
 * unrecorded and held.
 */
export async function idleControls(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx);
  const turns = await session.watchTurns();
  const p = token("P");
  const promptAt = Date.now();
  session.rpc({
    type: "prompt",
    id: `served-rows-${p}`,
    message: `Idle row turn: reply with ${p}.`,
  });
  const running = await waitFor(
    "the turns watch to report the prompt's turn running",
    () => turns.find((report) => report.running && report.at >= promptAt && report.turn),
    60_000
  );
  const ended = await waitFor(
    "the turns watch to report the prompt's turn over",
    () => turns.find((report) => !report.running && report.at > running.at),
    60_000
  );
  const g = token("G");
  const sentG = await view.send(`Idle row G: reply with ${g}.`);
  await view.until(
    "G's row to show that its record cannot be saved yet",
    async () => ((await view.rowOf(sentG.id))?.notices ?? []).some((n) => n.includes(RECORD_LINE)),
    60_000
  );
  await sleep(3000);
  const idle = turns.filter((report) => report.at > ended.at);
  const offered = await view.stopOffered();
  await view.shot("idle-held");
  const stop = await ctx.dispatch.interrupt(session.id, running.turn as string);
  await sleep(5000);
  const after = { attempt: await ctx.dispatch.latest(sentG.id), row: await view.rowOf(sentG.id) };
  await view.shot("after-stop");
  // A Send the Stop did not withdraw reaches Claude Code once the store returns: its row in the
  // transcript and its written receipt in Dispatch.
  ctx.store.set("pass");
  const ran = await waitFor(
    "G to reach Claude Code once the store returns",
    async () =>
      session.userRows(g).length === 1 &&
      (await ctx.dispatch.latest(sentG.id))?.write_receipt === "written"
        ? Date.now()
        : undefined,
    120_000,
    500
  ).catch(() => undefined);
  ctx.facts.turns = turns;
  ctx.facts.ended = ended;
  ctx.facts.idle = idle;
  ctx.facts.offered = offered;
  ctx.facts.stop = stop;
  ctx.facts.after = after;
  ctx.facts.ran = ran;
  check(
    idle.every((report) => !report.running),
    "no turn runs while G is held",
    { idle }
  );
  check(!offered, "with no turn running, no Stop is offered while a Send is held", { offered });
  check(
    stop.status === 200 && field(stop.body, "outcome") === "nothing_to_stop",
    "a Stop that names the ended turn is answered nothing_to_stop",
    stop
  );
  check(
    after.attempt?.withdrawn_at == null &&
      (after.row?.notices ?? []).some((n) => n.includes(RECORD_LINE)) &&
      ran !== undefined,
    "that Stop withdraws nothing and leaves the held Send held, and G runs once the store returns",
    { after, ran }
  );
}

/**
 * Idle controls' undecided variant, in the window after F's 30 s bound and before any turn: Claude
 * Code is frozen with its transcript unreadable, and F is handed over. At F's bound F is undecided
 * and later frames go past it, so the bridge's turn ends with F owned and held
 * undecided_input, and nothing waits behind F. Then no Stop is offered, a Stop that names F's
 * ended turn is answered nothing_to_stop, F keeps its held line and is neither withdrawn nor
 * written again, and no turn starts.
 */
export async function idleUndecided(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const turns = await session.watchTurns();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined;
  try {
    claude = session.freeze();
    const f = token("F");
    const sentF = await view.send(`Idle undecided row F: reply with ${f}.`);
    const running = await waitFor(
      "the turns watch to report F's turn running",
      () => turns.find((report) => report.running && report.at >= sentF.clickedAt && report.turn),
      30_000
    );
    const passed = await waitFor(
      "F to pass its 30 s bound undecided",
      () =>
        session.lines(
          /Envoy frame \S+ is undecided \S+ from its hand-over: later frames go past it/,
          sentF.clickedAt
        )[0],
      60_000,
      200
    );
    const ended = await waitFor(
      "the turns watch to report F's turn over",
      () => turns.find((report) => !report.running && report.at > running.at),
      30_000
    );
    const heldF = await view
      .until(
        "F's row to show the undecided input's held line",
        async () => {
          const row = await view.rowOf(sentF.id);
          return (row?.notices ?? []).some((n) => n.includes(UNDECIDED_LINE)) ? row : undefined;
        },
        30_000
      )
      .catch(() => undefined);
    await sleep(3000);
    const offered = await view.stopOffered();
    await view.shot("idle-undecided-held");
    const stop = await ctx.dispatch.interrupt(session.id, running.turn as string);
    await sleep(5000);
    const idle = turns.filter((report) => report.at > ended.at);
    const after = { attempt: await ctx.dispatch.latest(sentF.id), row: await view.rowOf(sentF.id) };
    const journal = session.journalFile();
    const handoversF = journal.filter(
      (record) => record.kind === "handover" && record.message === sentF.id
    );
    const withdrawn = journal.filter(
      (record) => record.kind === "withdrawn" || record.kind === "stop_target"
    );
    await view.shot("idle-undecided-after-stop");
    ctx.facts.turns = turns;
    ctx.facts.passed = passed;
    ctx.facts.ended = ended;
    ctx.facts.endedAfterMs = ended.at - running.at;
    ctx.facts.idle = idle;
    ctx.facts.heldF = heldF;
    ctx.facts.offered = offered;
    ctx.facts.stop = stop;
    ctx.facts.after = after;
    ctx.facts.handoversF = handoversF.length;
    check(
      ended.at - running.at <= 35_000,
      "F's turn ends at its 30 s bound, with nothing behind F",
      { endedAfterMs: ended.at - running.at }
    );
    check(heldF !== undefined, "F's row shows the undecided input's held line once idle", {
      row: await view.rowOf(sentF.id),
    });
    check(
      idle.every((report) => !report.running),
      "no turn runs while F is held",
      { idle }
    );
    check(!offered, "with no turn running, no Stop is offered while a Send is held", { offered });
    check(
      stop.status === 200 && field(stop.body, "outcome") === "nothing_to_stop",
      "a Stop that names F's ended turn is answered nothing_to_stop",
      stop
    );
    check(
      handoversF.length === 1 &&
        withdrawn.length === 0 &&
        after.attempt?.withdrawn_at == null &&
        after.attempt?.held_reason === "undecided_input" &&
        (after.row?.notices ?? []).some((n) => n.includes(UNDECIDED_LINE)),
      "that Stop changes nothing: F stays held undecided, never withdrawn and never handed over again",
      { handoversF: handoversF.length, withdrawn, after }
    );
  } finally {
    readable();
    if (claude) session.thaw(claude);
  }
}

interface ClockCohort {
  name: string;
  capture: boolean;
  store: boolean;
}

const CLOCK_COHORTS: ClockCohort[] = [
  { name: "capture-off-file-store", capture: false, store: true },
  { name: "capture-on-file", capture: true, store: false },
  { name: "capture-on-file-store", capture: true, store: true },
];

/**
 * Clock: three cohorts of 20 Sends with no fault (the capture off with the journal in file and
 * store, the capture on with the file, the capture on with file and store). Each sample runs from
 * the stand-in's handoff of the answer (its first text bytes entering the response stream) to
 * the browser's draw of it (the animation frame after the page first held its token in an
 * assistant row). Every expected sample is counted; each cohort's p90 is at most 1 s. As
 * diagnosis: the stand-in to Claude Code's own assistant row, by its p50 and p95, and, from a
 * fourth cohort of 20 on the seam bridge with every sync let through, the journal's per-line sync
 * and the transcript's fsync by their p50 and p95, which the release bridge does not show. The
 * fourth cohort is judged on nothing.
 */
export async function clock(ctx: RowContext): Promise<void> {
  const cohorts: Record<string, unknown> = {};
  const failures: string[] = [];
  for (const cohort of CLOCK_COHORTS) {
    const session = await ctx.session({ capture: cohort.capture, store: cohort.store });
    const view = await ctx.view(session);
    const anchor = token("anchor");
    await view.send(`Served rows anchor: reply with ${anchor}.`);
    await ctx.answeredAndDrawn(view, anchor);
    // The capture is on where the bridge says it forwards Claude Code's model calls and the
    // journal holds a model answer's bytes; off where the bridge says the capture cannot start.
    const captured =
      session.lines(/Claude Code calls its model directly: the capture cannot start/).length ===
        0 &&
      session
        .journalFile()
        .some((record) => record.kind === "response" && Number(record.bytes ?? 0) > 0);
    const samples: { token: string; displayMs?: number; toClaudeMs?: number }[] = [];
    for (let i = 1; i <= 20; i++) {
      const t = token(`clock${i}`);
      await view.stopGone(`the page to end the turn before Clock ${cohort.name} ${i}`);
      await view.send(`Clock ${cohort.name} ${i}: reply with ${t}.`);
      const drawn = await ctx.answeredAndDrawn(view, t).catch(() => undefined);
      const row = session
        .transcript()
        .find((r) => r.type === "assistant" && JSON.stringify(r).includes(t));
      const rowAt = row ? Date.parse(String(row.timestamp ?? "")) : Number.NaN;
      samples.push({
        token: t,
        ...(drawn ? { displayMs: drawn.drawnAt - drawn.answeredAt } : {}),
        ...(drawn && Number.isFinite(rowAt) ? { toClaudeMs: rowAt - drawn.answeredAt } : {}),
      });
    }
    await view.shot(`clock-${cohort.name}`);
    const display = samples.flatMap((s) => (s.displayMs === undefined ? [] : [s.displayMs]));
    const toClaude = samples.flatMap((s) => (s.toClaudeMs === undefined ? [] : [s.toClaudeMs]));
    const summary = {
      ...cohort,
      captured,
      counted: display.length,
      p50Ms: percentile(display, 50),
      p90Ms: percentile(display, 90),
      toClaude: { p50: percentile(toClaude, 50), p95: percentile(toClaude, 95) },
      samples,
    };
    cohorts[cohort.name] = summary;
    if (captured !== cohort.capture)
      failures.push(`${cohort.name}: the capture is ${captured ? "on" : "off"}`);
    if (display.length !== 20)
      failures.push(`${cohort.name}: ${display.length} of 20 samples counted`);
    if ((summary.p90Ms ?? Number.POSITIVE_INFINITY) > 1000)
      failures.push(`${cohort.name}: p90 ${summary.p90Ms} ms`);
    await session.close();
  }
  ctx.facts.cohorts = cohorts;
  ctx.facts.syncDiagnosis = await syncDiagnosis(ctx);
  check(
    failures.length === 0,
    "every Clock sample is counted and each cohort's p90 is at most 1 s",
    { failures }
  );
}

/** The seam bridge's record of how long each sync it let through took, in microseconds, by seam. */
function syncTimes(seams: Record<string, unknown>[]): Record<string, number[]> {
  const bySeam: Record<string, number[]> = {};
  for (const event of seams)
    if (event.event === "synced" && event.failed !== true) {
      const times = bySeam[String(event.seam)] ?? [];
      times.push(Number(event.us));
      bySeam[String(event.seam)] = times;
    }
  return bySeam;
}

/** The Clock row's diagnosis cohort: 20 Sends on the seam bridge with every sync let through, the
 *  capture on and the journal in file and store, and each seam's sync p50 and p95. */
async function syncDiagnosis(ctx: RowContext): Promise<Record<string, unknown>> {
  const session = await ctx.session({
    seam: { name: "none: every sync passes, and the seam bridge records how long each took" },
  });
  const view = await ctx.view(session);
  for (let i = 1; i <= 20; i++) {
    const t = token(`syncdiag${i}`);
    await view.stopGone(`the page to end the turn before Clock sync diagnosis ${i}`);
    await view.send(`Clock sync diagnosis ${i}: reply with ${t}.`);
    await ctx.answeredAndDrawn(view, t).catch(() => undefined);
  }
  const times = syncTimes(jsonLines(join(session.seamDir, "seams.jsonl")));
  await session.close();
  return Object.fromEntries(
    Object.entries(times).map(([seam, us]) => [
      seam,
      { count: us.length, p50Us: percentile(us, 50), p95Us: percentile(us, 95) },
    ])
  );
}

/** Whether any assistant row of the transcript carries `text`. */
function assistantCarries(rows: Record<string, unknown>[], text: string): boolean {
  return rows.some((row) => row.type === "assistant" && JSON.stringify(row).includes(text));
}

/** How many characters of text the assistant rows of the transcript that carry `text` hold. */
function assistantChars(rows: Record<string, unknown>[], text: string): number {
  return rows
    .filter((row) => row.type === "assistant" && JSON.stringify(row).includes(text))
    .reduce((sum, row) => sum + JSON.stringify(field(row, "message") ?? "").length, 0);
}

/** A fault of the journal's writes: the session store stopped or blocked (the store proxy), the
 *  journal's local sync failing (the seam bridge's journal seam), or both. */
export type HoldFault = "store-down" | "store-stall" | "local-sync" | "local-and-store";

const SEAM_FAULTS: readonly HoldFault[] = ["local-sync", "local-and-store"];

async function faultOn(ctx: RowContext, session: Session, fault: HoldFault): Promise<void> {
  if (SEAM_FAULTS.includes(fault)) await session.seamMode("journal", "fail");
  if (fault === "store-down" || fault === "local-and-store") ctx.store.set("down");
  if (fault === "store-stall") ctx.store.set("stall");
}

async function faultOff(ctx: RowContext, session: Session, fault: HoldFault): Promise<void> {
  ctx.store.set("pass");
  if (SEAM_FAULTS.includes(fault)) await session.seamMode("journal", "pass");
}

/** The capture's records of the model answer whose exact bytes carry `token`: every response
 *  record of that request, in seq order, its bytes joined, as length and sha256. */
export function capturedAnswer(
  journal: Record<string, unknown>[],
  token: string
): { request?: number; records: number; bytes: number; sha256: string } {
  const data = (record: Record<string, unknown>) =>
    typeof record.data === "string" ? Buffer.from(record.data, "base64") : Buffer.alloc(0);
  const responses = journal.filter((record) => record.kind === "response");
  const carrying = responses.find((record) => data(record).includes(token));
  if (!carrying) return { records: 0, bytes: 0, sha256: "" };
  const parts = responses
    .filter(
      (record) => record.request === carrying.request && record.capture_id === carrying.capture_id
    )
    .sort((a, b) => Number(a.seq) - Number(b.seq))
    .map(data);
  const whole = Buffer.concat(parts);
  return {
    request: Number(carrying.request),
    records: parts.length,
    bytes: whole.length,
    sha256: new Bun.CryptoHasher("sha256").update(whole).digest("hex"),
  };
}

/**
 * Every record the journal's local file holds from now until the call it gives back, across its
 * rewrites, by journal seq: each file the path names is held open as soon as the path names it,
 * so the records a rewrite leaves out, such as a finished answer's capture records, stay readable
 * in the file it renamed over.
 */
function journalTail(session: Session): () => Record<string, unknown>[] {
  const files: number[] = [];
  const inodes = new Set<number>();
  const hold = () => {
    if (!existsSync(session.journalPath)) return;
    const fd = openSync(session.journalPath, "r");
    const inode = fstatSync(fd).ino;
    if (inodes.has(inode)) closeSync(fd);
    else {
      inodes.add(inode);
      files.push(fd);
    }
  };
  hold();
  const timer = setInterval(hold, 50);
  return () => {
    clearInterval(timer);
    hold();
    const bySeq = new Map<number, Record<string, unknown>>();
    for (const fd of files) {
      const lines = readFileSync(fd, "utf8").split("\n");
      closeSync(fd);
      // The last line may be one a writer has not finished.
      for (const line of lines.slice(0, -1)) {
        const record = JSON.parse(line) as Record<string, unknown>;
        bySeq.set(Number(record.seq), record);
      }
    }
    return [...bySeq.values()].sort((a, b) => Number(a.seq) - Number(b.seq));
  };
}

/**
 * Holds' first part, under `fault`: F is handed over with the journal writable (a
 * handover record the journal refuses would hold F itself), the stand-in holds its answer, the
 * fault starts, and the answer, a Bash tool call that leaves a marker file, is released. During
 * the fault that answer is not at Claude Code (no assistant row carries it), it is not drawn, the
 * marker is absent (the bridge acted on no tool call of it), and the session line reads "Output
 * held: the session record cannot be saved yet" within 30 s of the stand-in's answer and at every
 * read through the fault. Once the fault ends, the line clears only after it, the tool runs, F's
 * answer is drawn, and the bytes the stand-in sent equal the capture's records of them.
 */
async function holdBeforeHandoff(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  fault: HoldFault
): Promise<void> {
  const f = token("F");
  const marker = join(ctx.dir, `holds-${f}`);
  ctx.provider.plan(f, {
    kind: "hold",
    after: { kind: "tool", command: `touch ${marker} # ${f}` },
  });
  const sentF = await view.send(`Holds row F (${fault}): reply with ${f}.`);
  await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f), 60_000);
  await faultOn(ctx, session, fault);
  const faultAt = Date.now();
  ctx.provider.release(f);
  const answeredF = await waitFor(
    "the stand-in to answer F's first request",
    () => ctx.provider.carrying(f).find((r) => r.main && !r.toolResult && r.answeredAt)?.answeredAt,
    60_000
  );
  const heldLineAt = await view
    .until(
      "the Output held line",
      async () => ((await view.sessionLine())?.includes(OUTPUT_HELD) ? Date.now() : undefined),
      40_000
    )
    .catch(() => undefined);
  const lapses: { at: number; line: string | null }[] = [];
  while (Date.now() < answeredF + 12_000) {
    const line = await view.sessionLine();
    if (heldLineAt !== undefined && !line?.includes(OUTPUT_HELD))
      lapses.push({ at: Date.now(), line });
    await sleep(1000);
  }
  const during = {
    drawn: await view.drawn(f),
    atClaude: assistantCarries(session.transcript(), f),
    ran: existsSync(marker),
    line: await view.sessionLine(),
    lapses,
    holding: session.lines(
      /holding the answer, since the journal did not record its batch/,
      faultAt
    ).length,
  };
  await view.shot(`holds-${fault}-during`);
  await faultOff(ctx, session, fault);
  const endedAt = Date.now();
  const drawnF = await view
    .until("F's answer to be drawn after the fault ends", () => view.drawn(f), 60_000)
    .catch(() => undefined);
  const clearedAt = await view
    .until(
      "the Output held line to clear",
      async () => (!(await view.sessionLine())?.includes(OUTPUT_HELD) ? Date.now() : undefined),
      60_000
    )
    .catch(() => undefined);
  await waitFor("F's turn to end", () => session.turnsEnded() >= 2, 60_000, 100).catch(() => {});
  const sent = ctx.provider.carrying(f).find((r) => r.main && !r.toolResult);
  const captured = capturedAnswer(session.journalFile(), f);
  ctx.facts[fault] = {
    sent: sentF,
    faultAt,
    answeredAt: answeredF,
    heldLineAt,
    heldLineAfterMs: heldLineAt === undefined ? undefined : heldLineAt - answeredF,
    during,
    endedAt,
    drawnAt: drawnF,
    clearedAt,
    ranAfter: existsSync(marker),
    provider: { bytes: sent?.bodyBytes, sha256: sent?.bodySha256 },
    captured,
  };
  check(
    !during.atClaude && during.drawn === undefined,
    `${fault}: the first answer after a handoff is not at Claude Code and not drawn during the fault`,
    during
  );
  check(!during.ran, `${fault}: the bridge acts on no tool call of the held answer`, during);
  check(
    heldLineAt !== undefined && heldLineAt - answeredF <= 30_000 && lapses.length === 0,
    `${fault}: the session line reads "${OUTPUT_HELD}" within 30 s and through the fault`,
    ctx.facts[fault]
  );
  check(
    clearedAt !== undefined && clearedAt >= endedAt,
    `${fault}: the Output held line clears only once the fault has ended and the answer's record is durable`,
    { endedAt, clearedAt }
  );
  check(
    drawnF !== undefined && existsSync(marker),
    `${fault}: once the fault ends the tool runs and F's answer is drawn`,
    ctx.facts[fault]
  );
  check(
    sent?.bodyBytes !== undefined &&
      captured.bytes === sent.bodyBytes &&
      captured.sha256 === sent.bodySha256,
    `${fault}: the bytes the stand-in sent equal the capture's records of them`,
    { provider: { bytes: sent?.bodyBytes, sha256: sent?.bodySha256 }, captured }
  );
}

/**
 * Holds with the session store stopped: the first part (holdBeforeHandoff), then, after the first
 * answer, G's first answer, a tool call that sleeps 6 s, reaches Claude Code with the store up; the
 * store goes down while it runs, and the later answer, to the request that carries its result, is
 * drawn during the fault, and the capture logs the outage and that answer as unrecorded.
 */
export async function holds(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  await holdBeforeHandoff(ctx, session, view, "store-down");
  const ended = session.turnsEnded();
  const g = token("G");
  ctx.provider.plan(g, { kind: "tool", command: `sleep 6 # ${g}` });
  const sentG = await view.send(`Holds row G: reply with ${g}.`);
  await waitFor(
    "G's first answer at Claude Code",
    () => assistantCarries(session.transcript(), `sleep 6 # ${g}`),
    60_000,
    100
  );
  ctx.store.set("down");
  const downG = Date.now();
  const drawnG = await view
    .until("G's later answer to be drawn during the fault", () => view.drawn(g), 30_000)
    .catch(() => undefined);
  const stillDown = ctx.store.mode === "down";
  await view.shot("holds-after");
  await sleep(2000);
  const logged = {
    outage: session.lines(/journal outage started/, downG).map((l) => l.line),
    unrecorded: session.lines(/answer unrecorded: request=/, downG).map((l) => l.line),
    holding: session.lines(/holding the answer, since the journal did not record its batch/, downG)
      .length,
  };
  ctx.store.set("pass");
  ctx.facts.after = { sent: sentG, downAt: downG, drawnAt: drawnG, stillDown, logged, ended };
  check(
    drawnG !== undefined && stillDown,
    "after the first answer: the later answer is drawn during the fault",
    ctx.facts.after
  );
  check(
    logged.outage.length > 0 && logged.unrecorded.length > 0 && logged.holding === 0,
    "after the first answer: the capture logs the fault and the answer it passed unrecorded",
    logged
  );
}

/** Holds with the session store blocked: it keeps each connection and forwards nothing. */
export async function holdsStall(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  await holdBeforeHandoff(ctx, session, view, "store-stall");
}

/** Holds with the journal's local sync failing, on the seam bridge's journal seam. */
export async function holdsLocal(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({
    seam: { name: "journal: each sync of the journal's local file fails" },
  });
  await holdBeforeHandoff(ctx, session, view, "local-sync");
}

/** Holds with the journal's local sync failing and the session store stopped at once. */
export async function holdsLocalStore(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({
    seam: {
      name: "journal: each sync of the journal's local file fails, beside the store stopped",
    },
  });
  await holdBeforeHandoff(ctx, session, view, "local-and-store");
}

/**
 * Holds with the capture off (two project settings that name different ANTHROPIC_BASE_URLs) and
 * the store stopped after F's handover: the session line reads "Output held: the session record
 * cannot be saved yet" within 30 s and clears once the store returns. Recorded, not judged: whether
 * the view drew F's answer during the fault and whether the transcript holds its row.
 */
export async function holdsCaptureOff(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({ capture: false });
  const f = token("F");
  ctx.provider.plan(f, { kind: "hold" });
  await view.send(`Holds row F, capture off: reply with ${f}.`);
  await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f), 60_000);
  ctx.store.set("down");
  ctx.provider.release(f);
  const answeredF = await waitFor(
    "the stand-in to answer F",
    () => ctx.provider.carrying(f).find((r) => r.main && r.answeredAt)?.answeredAt,
    60_000
  );
  const heldLineAt = await view
    .until(
      "the Output held line",
      async () => ((await view.sessionLine())?.includes(OUTPUT_HELD) ? Date.now() : undefined),
      40_000
    )
    .catch(() => undefined);
  await sleep(Math.max(0, answeredF + 10_000 - Date.now()));
  const during = {
    drawn: await view.drawn(f),
    transcriptRow: assistantCarries(session.transcript(), f),
    captureOff: session.lines(/the capture cannot start/).length > 0,
  };
  await view.shot("holds-capture-off-during");
  ctx.store.set("pass");
  const endedAt = Date.now();
  const clearedAt = await view
    .until(
      "the Output held line to clear",
      async () => (!(await view.sessionLine())?.includes(OUTPUT_HELD) ? Date.now() : undefined),
      60_000
    )
    .catch(() => undefined);
  ctx.facts.captureOff = { answeredAt: answeredF, heldLineAt, during, endedAt, clearedAt };
  check(during.captureOff, "the capture is off: the bridge says it cannot start", during);
  check(
    heldLineAt !== undefined && heldLineAt - answeredF <= 30_000,
    `with the capture off, the session line reads "${OUTPUT_HELD}" within 30 s`,
    ctx.facts.captureOff
  );
  check(
    clearedAt !== undefined && clearedAt >= endedAt,
    "with the capture off, the Output held line clears once the store returns",
    ctx.facts.captureOff
  );
}

const NINE_MIB = 9 * 1024 * 1024;

/** Where a run's answer was drawn, as times or undefined (`drawsOf`). */
interface Draws {
  live?: number;
  reload?: number;
  history?: number;
  presses: number;
}

/** Where a run's answer carrying `t` was drawn: on the open page within 60 s, after a reload
 *  within 30 s, and in earlier history. `bound-8mib-output` and `bound-8mib-plain` judge it
 *  (`checkAnswerOnPage`); `bound-8mib-capture` keeps it as a fact. */
async function drawsOf(view: LiveView, t: string): Promise<Draws> {
  const live = await view
    .until("the answer to be drawn", () => view.drawn(t), 60_000)
    .catch(() => undefined);
  await view.reload();
  const reload = await view
    .until("the answer to be drawn after a reload", () => view.drawn(t), 30_000)
    .catch(() => undefined);
  const presses = await loadEarlier(view, [t]);
  return { live, reload, history: await view.drawn(t), presses };
}

/** When the page's live socket first carried, from `since` on, the assistant message holding `t`
 *  settled (`streaming: false`), in a frame of its own or in a reload's replay: the last snapshot
 *  of the answer's step, which reaches the page only in a post Claude Code sends (claude-envoy's
 *  `hooks/mod.ts`). */
function settledAt(view: LiveView, t: string, since: number): number | undefined {
  const settled = (frame: unknown): boolean => {
    const message = field(frame, "message");
    const parts = field(message, "parts");
    return (
      field(message, "role") === "assistant" &&
      field(message, "streaming") === false &&
      Array.isArray(parts) &&
      parts.some((part) => String(field(part, "text") ?? "").includes(t))
    );
  };
  for (const { at, way, frame } of view.socketFrames()) {
    if (way !== "in" || at < since) continue;
    const data = field(frame, "data");
    const replayed = field(data, "frames");
    if ((Array.isArray(replayed) ? replayed : [data]).some(settled)) return at;
  }
  return undefined;
}

/**
 * Judges, on this checkout's stack, that an answer over 8 MiB reached the page: the page's live
 * socket carried it settled (`settled`, from `settledAt`), and the live view drew it on the open
 * page, after a reload and in earlier history (`draws`). Claude Code refuses a `$.http.fetch` body
 * over 4 MiB, and claude-envoy's mod posts each step's snapshot with each part only as far as the
 * live view shows it, so the answer's last snapshot reaches the page in every run. On main's stack
 * (`--main-stack`), which only the 8 MiB comparison runs, both stay facts: that run compares the
 * two stacks.
 */
function checkAnswerOnPage(
  ctx: RowContext,
  row: string,
  draws: Draws,
  settled: number | undefined,
  facts: Record<string, unknown>
): void {
  if (ctx.stack.mainStack) return;
  check(settled !== undefined, `${row}: the page's live socket carries the answer settled`, facts);
  check(
    draws.live !== undefined && draws.reload !== undefined && draws.history !== undefined,
    `${row}: the answer is drawn on the open page, after a reload and in earlier history`,
    facts
  );
}

/** The records of the journal's local file and of its store row, once they hold the same ones. */
async function fileMatchesStore(
  session: Session
): Promise<{ same: boolean; file: number; store: number; firstDiff?: number }> {
  const compare = async () => {
    const file = session.journalFile().map((record) => JSON.stringify(record));
    const store = (await session.journalStore()).map((record) => JSON.stringify(record));
    const firstDiff = file.findIndex((line, at) => store[at] !== line);
    return {
      same: file.length === store.length && firstDiff < 0,
      file: file.length,
      store: store.length,
      ...(firstDiff >= 0 ? { firstDiff } : {}),
    };
  };
  return (
    (await waitFor(
      "the store row to match the local file",
      async () => {
        const read = await compare();
        return read.same ? read : undefined;
      },
      60_000,
      1000
    ).catch(() => undefined)) ?? compare()
  );
}

/** Records of `id`'s attempt that would claim a take, settlement or recovery from no evidence. */
function unprovedTakes(journal: Record<string, unknown>[], id: string): Record<string, unknown>[] {
  return journal.filter(
    (record) =>
      (record.id === id || record.message === id) &&
      ((record.kind === "take" && !["echo", "row", "result"].includes(String(record.evidence))) ||
        record.kind === "decided" ||
        record.kind === "recovery_repaired" ||
        record.kind === "repair_done")
  );
}

/**
 * 8 MiB: G's first answer, a tool call that sleeps 8 s, reaches Claude Code with the store up;
 * the store stops while the tool runs, and the later answer, over 8 MiB of text, runs through the
 * capture, so Claude Code writes more than 8 MiB of stdout lines the bridge cannot
 * record: its reader stops at the cap and Claude Code's writes wait. Once the store returns, no
 * line is lost (the journal's local file and its store row hold the same records, in order), the
 * answer reaches Claude Code whole, G runs once, and no take, settlement or recovery is recorded
 * from the bound hit. The page's live socket carries the answer settled, and the live view draws
 * it on the open page, after a reload and in earlier history (`checkAnswerOnPage`): the mod's
 * posts leave that to no race, so a miss is the bridge's hold path's defect.
 */
export async function bound8MiBOutput(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({}, { socketFrames: true });
  const g = token("G");
  ctx.provider.plan(g, {
    kind: "tool",
    command: `sleep 8 # ${g}`,
    next: { kind: "large", bytes: NINE_MIB },
  });
  const sentG = await view.send(`8 MiB row G: reply with ${g}.`);
  await waitFor(
    "G's first answer at Claude Code",
    () => assistantCarries(session.transcript(), `sleep 8 # ${g}`),
    60_000,
    100
  );
  ctx.store.set("down");
  const downAt = Date.now();
  const capped = await waitFor(
    "the bridge's reader to stop at its cap",
    () =>
      session.lines(
        /Claude Code's output waits: (unconfirmed native bytes reached its cap|the bridge holds \d+ bytes of it not acted on, its cap)/,
        downAt
      )[0],
    90_000,
    200
  ).catch(() => undefined);
  await sleep(5000);
  await view.shot("8mib-capped");
  ctx.store.set("pass");
  const returnedAt = Date.now();
  await waitFor("G's turn to end", () => session.turnsEnded() >= 2, 180_000, 200).catch(() => {});
  const draws = await drawsOf(view, g);
  const settled = settledAt(view, g, sentG.clickedAt);
  const matched = await fileMatchesStore(session);
  const journal = session.journalFile();
  ctx.facts.output = {
    sent: sentG,
    downAt,
    capped,
    returnedAt,
    drawn: draws.live,
    draws,
    settledAt: settled,
    matched,
    answerChars: assistantChars(session.transcript(), g),
    userRows: session.userRows(g).length,
    requests: ctx.provider.carrying(g).filter((r) => !r.toolResult).length,
    unproved: unprovedTakes(journal, sentG.id),
  };
  const facts = ctx.facts.output as Record<string, unknown>;
  check(
    capped !== undefined,
    "8 MiB: the bridge's reader stops at its cap while the store is stopped",
    facts
  );
  check(
    matched.same,
    "8 MiB: no line is lost: the local file and the store row hold the same records once the store returns",
    matched
  );
  check(
    Number(facts.answerChars) >= NINE_MIB,
    "8 MiB: the answer over 8 MiB reaches Claude Code whole",
    facts
  );
  check(
    facts.userRows === 1 && facts.requests === 1,
    "8 MiB: G is handed over once and runs once",
    facts
  );
  check(
    (facts.unproved as unknown[]).length === 0,
    "8 MiB: no take, settlement or recovery is recorded from the bound hit",
    facts.unproved
  );
  checkAnswerOnPage(ctx, "8 MiB", draws, settled, facts);
}

/**
 * 8 MiB at the capture: F's first answer after its handoff, over 8 MiB, comes while the store is
 * stopped, so the capture holds it, reading no more of it than its own hold. During the fault it
 * is not at Claude Code and not drawn; once the store returns it reaches Claude Code whole, the
 * bytes the stand-in sent equal the capture's records, F runs once, and no take, settlement or
 * recovery is recorded from the bound hit.
 */
export async function bound8MiBCapture(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const f = token("F");
  ctx.provider.plan(f, { kind: "hold", after: { kind: "large", bytes: NINE_MIB } });
  const sentF = await view.send(`8 MiB capture row F: reply with ${f}.`);
  await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f), 60_000);
  ctx.store.set("down");
  const downAt = Date.now();
  // A rewrite once the answer is handed on leaves its capture records out of the file it writes.
  const tail = journalTail(session);
  ctx.provider.release(f);
  const holding = await waitFor(
    "the capture to hold F's answer",
    () =>
      session.lines(/holding the answer, since the journal did not record its batch/, downAt)[0],
    60_000,
    200
  ).catch(() => undefined);
  await sleep(8000);
  const sent = ctx.provider.carrying(f).find((r) => r.main && !r.toolResult);
  const during = {
    drawn: await view.drawn(f),
    atClaude: assistantCarries(session.transcript(), f),
    providerEnded: sent?.endedAt !== undefined,
  };
  await view.shot("8mib-capture-held");
  ctx.store.set("pass");
  await waitFor("F's turn to end", () => session.turnsEnded() >= 2, 180_000, 200).catch(() => {});
  const draws = await drawsOf(view, f);
  const journal = session.journalFile();
  const captured = capturedAnswer(tail(), f);
  ctx.facts.capture = {
    sent: sentF,
    holding,
    during,
    drawn: draws.live,
    draws,
    provider: { bytes: sent?.bodyBytes, sha256: sent?.bodySha256 },
    captured,
    answerChars: assistantChars(session.transcript(), f),
    userRows: session.userRows(f).length,
    requests: ctx.provider.carrying(f).filter((r) => !r.toolResult).length,
    unproved: unprovedTakes(journal, sentF.id),
  };
  const facts = ctx.facts.capture as Record<string, unknown>;
  check(
    holding !== undefined && !during.atClaude && during.drawn === undefined,
    "8 MiB at the capture: the answer is held, not at Claude Code and not drawn, while the store is stopped",
    facts
  );
  check(
    Number(facts.answerChars) >= NINE_MIB,
    "8 MiB at the capture: once the store returns the answer reaches Claude Code whole",
    facts
  );
  check(
    sent?.bodyBytes !== undefined &&
      captured.bytes === sent.bodyBytes &&
      captured.sha256 === sent.bodySha256,
    "8 MiB at the capture: the bytes the stand-in sent equal the capture's records of them",
    { provider: facts.provider, captured }
  );
  check(facts.userRows === 1 && facts.requests === 1, "8 MiB at the capture: F runs once", facts);
  check(
    (facts.unproved as unknown[]).length === 0,
    "8 MiB at the capture: no take, settlement or recovery is recorded from the bound hit",
    facts.unproved
  );
}

/**
 * 8 MiB plain, with no fault: F's answer, over 8 MiB, comes with the store up. It reaches Claude
 * Code whole, F runs once, and the page's live socket carries it settled, and the live view draws
 * it on the open page, after a reload and in earlier history (`checkAnswerOnPage`). The bytes the
 * stand-in answered with are kept too, since a run on main's stack and one on the head's are
 * compared only where those bytes agree, and so are the page's live socket frames, which say
 * whether Dispatch sent the page an answer it did not draw.
 */
export async function bound8MiBPlain(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({}, { socketFrames: true });
  const f = token("F");
  ctx.provider.plan(f, { kind: "large", bytes: NINE_MIB });
  const sentF = await view.send(`8 MiB plain row F: reply with ${f}.`);
  await waitFor("F's turn to end", () => session.turnsEnded() >= 2, 180_000, 200).catch(() => {});
  const draws = await drawsOf(view, f);
  const settled = settledAt(view, f, sentF.clickedAt);
  const answered = ctx.provider.carrying(f).find((r) => !r.toolResult);
  // By the page's socket since F's send: the first is the open page's, each later one a reload's.
  const socketIn: Record<number, { frames: number; chars: number }> = {};
  for (const kept of view.socketFrames()) {
    if (kept.way !== "in" || kept.at < sentF.clickedAt) continue;
    const into = socketIn[kept.socket] ?? { frames: 0, chars: 0 };
    into.frames++;
    into.chars += JSON.stringify(kept.frame).length;
    socketIn[kept.socket] = into;
  }
  ctx.facts.plain = {
    sent: sentF,
    draws,
    settledAt: settled,
    answer: { bytes: answered?.textBytes, sha256: answered?.textSha256 },
    socketIn,
    answerChars: assistantChars(session.transcript(), f),
    userRows: session.userRows(f).length,
    requests: ctx.provider.carrying(f).filter((r) => !r.toolResult).length,
  };
  const facts = ctx.facts.plain as Record<string, unknown>;
  check(
    Number(facts.answerChars) >= NINE_MIB,
    "8 MiB plain: the answer over 8 MiB reaches Claude Code whole",
    facts
  );
  check(facts.userRows === 1 && facts.requests === 1, "8 MiB plain: F runs once", facts);
  checkAnswerOnPage(ctx, "8 MiB plain", draws, settled, facts);
}

/** Each assistant row of the page whose text holds `token`, by the identity the page gives it. */
async function assistantRowsOf(view: LiveView, t: string): Promise<(string | null)[]> {
  return view.page.evaluate(
    (t) =>
      [...document.querySelectorAll('[data-testid="agent-message-assistant"]')]
        .filter((row) => (row.textContent ?? "").includes(t))
        .map((row) => row.getAttribute("data-message-id")),
    t
  );
}

/**
 * View-before-row: every append Claude Code makes to its transcript fails while V's turn runs, so
 * the view draws V's answer from the plugin's events while no transcript row of the turn is
 * written; the session is then killed whole and restarted. Nothing is replayed (the stand-in gets
 * one request that carries V), and the next start's repair writes the turn's rows back from the
 * bridge's observed-row records, labelled as Legion's, so a reload and a fetch of
 * earlier history show V's answer once.
 */
export async function viewBeforeRow(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const kept = session.failTranscriptWrites();
  const v = token("V");
  let restored = false;
  try {
    await view.send(`View-before-row V: reply with ${v}.`);
    await ctx.answeredAndDrawn(view, v);
    await waitFor("V's turn to end", () => session.turnsEnded() >= 2, 60_000, 100).catch(() => {});
    await sleep(3000);
    const before = {
      userRows: session.userRows(v).length,
      answer: assistantCarries(session.transcript(), v),
    };
    ctx.facts.before = before;
    await session.crash();
    kept();
    restored = true;
    check(
      before.userRows === 0 && !before.answer,
      "V's turn reached no transcript row before the kill",
      before
    );
  } finally {
    if (!restored) kept();
  }
  const restartedAt = Date.now();
  session.launch();
  await session.registered(120_000, restartedAt);
  const repaired = await waitFor(
    "the start's repair of the lost rows",
    () => session.journalFile().find((record) => record.kind === "repair_done"),
    60_000,
    250
  ).catch(() => undefined);
  const histories = await view.historyReads();
  await view.reload();
  await view.until("V's answer on the reloaded page", () => view.drawn(v), 30_000).catch(() => {});
  const reloaded = await assistantRowsOf(view, v);
  await view.shot("view-before-row-reloaded");
  // Later turns push V past the first page, so only a fetch of earlier history shows it.
  await padAfterLeaf(ctx, session, 110);
  await view.reload();
  const presses = await loadEarlier(view, [v]);
  const inHistory = await assistantRowsOf(view, v);
  await view.shot("view-before-row-history");
  await histories.stop();
  const rows = session
    .transcript()
    .filter(
      (row) => (row.type === "user" || row.type === "assistant") && JSON.stringify(row).includes(v)
    );
  ctx.facts.after = {
    repaired,
    reloaded,
    inHistory,
    presses,
    historyHolds: histories.bodies.some((body) => body.includes(v)),
    historyFailures: histories.failures,
    rows: rows.map((row) => ({ type: row.type, uuid: row.uuid, legion: row.legion !== undefined })),
    requests: ctx.provider.carrying(v).filter((r) => !r.toolResult).length,
  };
  const after = ctx.facts.after as Record<string, unknown>;
  check(
    after.requests === 1,
    "nothing is replayed: the stand-in gets one request that carries V",
    after
  );
  check(
    repaired !== undefined && rows.length > 0 && rows.every((row) => row.legion !== undefined),
    "the next start's repair writes V's rows back, labelled as Legion's",
    after
  );
  check(
    reloaded.length === 1 && inHistory.length === 1 && after.historyHolds === true,
    "a reload and a fetch of earlier history show V's answer once",
    after
  );
}

/**
 * Transcript: T is handed over and Claude Code writes T's row; the stand-in holds T's answer. In
 * the first part the store stops, the answer is released (the capture holds it), the session is
 * killed whole and restarted with the store still stopped, and the store then returns; in the
 * second the session is killed and restarted with the store up. Each time the transcript the
 * view drew from still holds T's row, the restart takes T from it, and nothing hands T over a
 * second time.
 */
export async function transcriptSurvives(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  for (const part of ["store-down", "store-up"] as const) {
    const t = token(`T${part === "store-down" ? "down" : "up"}`);
    ctx.provider.plan(t, { kind: "hold" });
    const sent = await view.send(`Transcript row T (${part}): reply with ${t}.`);
    await waitFor("the stand-in to hold T's answer", () => ctx.provider.holding(t), 60_000);
    await waitFor("T's row in the transcript", () => session.userRows(t).length === 1, 30_000, 100);
    if (part === "store-down") {
      ctx.store.set("down");
      ctx.provider.release(t);
      await sleep(3000);
    }
    await session.crash();
    ctx.provider.release(t);
    const restartedAt = Date.now();
    session.launch();
    if (part === "store-down") {
      await waitFor(
        "the restarted bridge to say its journal cannot be opened",
        () => session.lines(/the journal cannot be opened/, restartedAt).length > 0,
        60_000
      ).catch(() => undefined);
      await sleep(5000);
      ctx.store.set("pass");
    }
    await session.registered(120_000, restartedAt);
    const taken = await waitFor(
      "the restart to take T from its row",
      () =>
        session
          .lines(/the restart takes attempt \S+/, restartedAt)
          .find((l) => l.line.includes("restored transcript holds it")) ??
        session.lines(/Envoy delivery \S+ is taken/, restartedAt)[0],
      90_000,
      250
    ).catch(() => undefined);
    await sleep(10_000);
    await view.reload();
    ctx.facts[part] = {
      sent,
      taken: taken?.line,
      userRows: session.userRows(t).length,
      requests: ctx.provider.carrying(t).filter((r) => !r.toolResult).length,
      handovers: session.journalFile().filter((r) => r.kind === "handover" && r.message === sent.id)
        .length,
      attempt: await ctx.dispatch.latest(sent.id),
    };
    const facts = ctx.facts[part] as Record<string, unknown>;
    check(
      facts.userRows === 1,
      `${part}: the transcript the view drew from still holds T's row`,
      facts
    );
    check(taken !== undefined, `${part}: the restart takes T from its row`, facts);
    check(
      facts.requests === 1 && facts.handovers === 1,
      `${part}: nothing hands T over a second time`,
      facts
    );
  }
}
