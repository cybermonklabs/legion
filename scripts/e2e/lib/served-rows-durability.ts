// c-output-durability's served rows.
import { existsSync } from "node:fs";
import { join } from "node:path";
import { BEHIND_LINE } from "./served-rows-held";
import { RECORD_LINE, storeDownAtStart } from "./served-rows-refusals";
import type { RowContext } from "./served-rows-run";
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
  writeReceipt: string | null;
}

/**
 * Send to handoff: a cohort of 20 person's Sends with no fault, the capture on, the journal in the
 * file and the store. Each is measured from the browser's click on Send to the bridge's handoff to
 * Claude Code: the write of its line to Claude Code's stdin, which a sampler of that pipe sees
 * (claude-served-rows/stdin-sampler.py), or, where Claude Code read the line within the
 * sampler's millisecond, the bridge's reading of its echo, a later time. The bridge writes the line
 * only once its handover record is durable and its client has recorded the handoff in Dispatch
 * (decision 1(a)). Every sample is counted; the p90 is at most 1 s. Beside it, as diagnosis:
 * Dispatch's accept to the handoff, the handover record's time, the time the handoff record added
 * (the bridge's line that names how long after it asked Dispatch held the record), and Claude
 * Code's own row of the Send.
 */
export async function sendToHandoff(ctx: RowContext): Promise<void> {
  const session = await ctx.session();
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
    const echoAt = session.lines(new RegExp(`Envoy delivery ${delivery} is taken: its echo`))[0]
      ?.at;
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
      writeReceipt: attempt?.write_receipt ?? null,
    });
  }
  const measured = samples.flatMap((sample) =>
    sample.handoffMs === undefined ? [] : [sample.handoffMs]
  );
  const diagnosis = (
    key: "acceptToHandoffMs" | "handoffMarkMs" | "handoverRecordMs" | "claudeRowMs"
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
  check(
    samples.every((sample) => sample.rows === 1),
    "each Send of the cohort is one user row of Claude Code's transcript",
    samples.map((sample) => ({ token: sample.token, rows: sample.rows }))
  );
  check(measured.length === cohort.length, "every Send-to-handoff sample is counted", {
    expected: cohort.length,
    counted: measured.length,
  });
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
 * Idle controls, for R4 of LINUX-2408, LINUX-2414 and LINUX-2415: while no turn runs because a
 * Send is held, no Stop is offered; a Stop that names the ended turn is answered nothing_to_stop,
 * withdraws nothing and leaves the held Send held. The session store is down at the bridge's
 * start; a turn of the daemon's own prompt, which needs no record, runs and ends, with the
 * bridge's turns watch naming it; then a person's Send G is refused unrecorded and held.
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
 * Idle controls' undecided variant: Claude Code is frozen with its transcript unreadable, F is
 * handed over and G is sent behind it. At F's 30 s evidence bound F's turn ends and G may go past
 * F, but no read of the transcript makes G sendable, so no turn runs while G is held. Then no Stop
 * is offered, a Stop that names F's ended turn is answered nothing_to_stop, and G stays held, never
 * handed over and never withdrawn.
 */
export async function idleUndecided(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const turns = await session.watchTurns();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined;
  try {
    claude = session.freeze();
    const [f, g] = [token("F"), token("G")];
    const sentF = await view.send(`Idle undecided row F: reply with ${f}.`);
    const running = await waitFor(
      "the turns watch to report F's turn running",
      () => turns.find((report) => report.running && report.at >= sentF.clickedAt && report.turn),
      30_000
    );
    await sleep(1000);
    const sentG = await view.send(`Idle undecided row G: reply with ${g}.`);
    await view.until(
      "G's row to show that it waits behind the unconfirmed F",
      async () =>
        ((await view.rowOf(sentG.id))?.notices ?? []).some((n) => n.includes(BEHIND_LINE)),
      60_000
    );
    const ended = await waitFor(
      "the turns watch to report F's turn over",
      () => turns.find((report) => !report.running && report.at > running.at),
      45_000
    );
    await sleep(3000);
    const offered = await view.stopOffered();
    const rowBefore = await view.rowOf(sentG.id);
    await view.shot("idle-undecided-held");
    const stop = await ctx.dispatch.interrupt(session.id, running.turn as string);
    await sleep(5000);
    const idle = turns.filter((report) => report.at > ended.at);
    const after = { attempt: await ctx.dispatch.latest(sentG.id), row: await view.rowOf(sentG.id) };
    const journal = session.journalFile();
    const handoverG = journal.find(
      (record) => record.kind === "handover" && record.message === sentG.id
    );
    const withdrawn = journal.filter(
      (record) => record.kind === "withdrawn" || record.kind === "stop_target"
    );
    await view.shot("idle-undecided-after-stop");
    ctx.facts.turns = turns;
    ctx.facts.ended = ended;
    ctx.facts.boundAfterMs = ended.at - running.at;
    ctx.facts.idle = idle;
    ctx.facts.offered = offered;
    ctx.facts.rowBefore = rowBefore;
    ctx.facts.stop = stop;
    ctx.facts.after = after;
    check(ended.at - running.at <= 35_000, "F's turn ends at its 30 s evidence bound", {
      boundAfterMs: ended.at - running.at,
    });
    check(
      idle.every((report) => !report.running),
      "no turn runs while G is held",
      { idle }
    );
    check(!offered, "with no turn running, no Stop is offered while a Send is held", { offered });
    check(
      stop.status === 200 && field(stop.body, "outcome") === "nothing_to_stop",
      "a Stop that names F's ended turn is answered nothing_to_stop",
      stop
    );
    check(
      handoverG === undefined && withdrawn.length === 0 && after.attempt?.withdrawn_at == null,
      "that Stop changes nothing: G stays held, never handed over and never withdrawn",
      { handoverG, withdrawn, after }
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
 * diagnosis: the stand-in to Claude Code's own assistant row, by its p50 and p95. The journal's
 * per-line sync and the transcript's fsync are not visible on the release bridge.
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
    // The capture starts whatever the settings say; a project setting that names
    // ANTHROPIC_BASE_URL sends Claude Code's model calls past it, so the capture is on where the
    // journal holds a response record with a model answer's bytes (a bodiless one, such as the
    // answer to Claude Code's first call at its start, records no answer).
    const captured = session
      .journalFile()
      .some((record) => record.kind === "response" && Number(record.bytes ?? 0) > 0);
    const samples: { token: string; displayMs?: number; toClaudeMs?: number }[] = [];
    for (let i = 1; i <= 20; i++) {
      const t = token(`clock${i}`);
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
  check(
    failures.length === 0,
    "every Clock sample is counted and each cohort's p90 is at most 1 s",
    { failures }
  );
}

export const OUTPUT_HELD = "Output held: the session record cannot be saved yet";

/** Whether any assistant row of the transcript carries `text`. */
function assistantCarries(rows: Record<string, unknown>[], text: string): boolean {
  return rows.some((row) => row.type === "assistant" && JSON.stringify(row).includes(text));
}

/**
 * Holds, decision 7(c), with the session store as the fault. Before the answer's handoff: F is
 * handed over with the store up (a handover record the store refuses would hold F itself), the
 * stand-in holds its answer, the store goes down, and the answer, a Bash tool call that leaves a
 * marker file, is released. During the fault that answer is not at Claude Code (no assistant row
 * carries it), it is not drawn, the marker is absent (the bridge acted on no tool call of it), and
 * the session line reads "Output held: the session record cannot be saved yet" within 30 s of the
 * stand-in's answer. After the store returns, the tool runs and F's answer is drawn. After the
 * first answer: G's first answer, a tool call that sleeps 6 s, reaches Claude Code with the store
 * up; the store goes down while it runs, and the later answer, to the request that carries its
 * result, is drawn during the fault, and the capture logs the outage and that answer as
 * unrecorded.
 */
export async function holds(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const f = token("F");
  const marker = join(ctx.dir, `holds-${f}`);
  ctx.provider.plan(f, {
    kind: "hold",
    after: { kind: "tool", command: `touch ${marker} # ${f}` },
  });
  const sentF = await view.send(`Holds row F: reply with ${f}.`);
  await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f), 60_000);
  ctx.store.set("down");
  const downAt = Date.now();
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
  await sleep(Math.max(0, answeredF + 10_000 - Date.now()));
  const during = {
    drawn: await view.drawn(f),
    atClaude: assistantCarries(session.transcript(), f),
    ran: existsSync(marker),
    line: await view.sessionLine(),
    holding: session.lines(/holding the answer, since the journal did not record its batch/, downAt)
      .length,
  };
  await view.shot("holds-before");
  ctx.store.set("pass");
  const returnedAt = Date.now();
  const drawnF = await view
    .until("F's answer to be drawn after the store returns", () => view.drawn(f), 60_000)
    .catch(() => undefined);
  ctx.facts.before = {
    sent: sentF,
    downAt,
    answeredAt: answeredF,
    heldLineAt,
    heldLineAfterMs: heldLineAt === undefined ? undefined : heldLineAt - answeredF,
    during,
    returnedAt,
    drawnAt: drawnF,
    ranAfter: existsSync(marker),
  };
  check(
    !during.atClaude && during.drawn === undefined,
    "before a handoff: the first answer is not at Claude Code and not drawn during the fault",
    during
  );
  check(
    !during.ran,
    "before a handoff: the bridge acts on no tool call of the held answer",
    during
  );
  check(
    heldLineAt !== undefined && heldLineAt - answeredF <= 30_000,
    `before a handoff: the session line reads "${OUTPUT_HELD}" within 30 s`,
    ctx.facts.before
  );
  check(
    drawnF !== undefined && existsSync(marker),
    "before a handoff: after the store returns the tool runs and F's answer is drawn",
    ctx.facts.before
  );
  await waitFor("F's turn to end", () => session.turnsEnded() >= 2, 60_000, 100);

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
  ctx.facts.after = { sent: sentG, downAt: downG, drawnAt: drawnG, stillDown, logged };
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
