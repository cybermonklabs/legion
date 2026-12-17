// c-output-durability's served rows.
import { BEHIND_LINE } from "./served-rows-held";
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
  const cohort: { token: string; id: string; clickedAt: number }[] = [];
  for (let i = 1; i <= 20; i++) {
    const t = token(`handoff${i}`);
    const sent = await view.send(`Send to handoff ${i}: reply with ${t}.`);
    cohort.push({ token: t, id: sent.id, clickedAt: sent.clickedAt });
    await ctx.answeredAndDrawn(view, t);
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
 * Idle controls, for R4 of LINUX-2408, LINUX-2414 and LINUX-2415: with no turn, no Stop is
 * offered, also while a Send is held behind an undecided input; a Stop that names the ended turn
 * is answered nothing_to_stop, changes nothing and leaves the held Send held. Claude Code is
 * frozen with its transcript unreadable, so F, handed over, is undecided at its bound, its step
 * ends, and G waits held behind it with no turn running. The ended turn is F's, as the bridge's
 * turns watch named it.
 */
export async function idleControls(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const turns = await session.watchTurns();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined;
  try {
    claude = session.freeze();
    const [f, g] = [token("F"), token("G")];
    const sentF = await view.send(`Idle row F: reply with ${f}.`);
    const running = await waitFor(
      "the turns watch to report F's turn running",
      () => turns.find((report) => report.running && report.at >= sentF.clickedAt && report.turn),
      30_000
    );
    await sleep(1000);
    const sentG = await view.send(`Idle row G: reply with ${g}.`);
    await view.until(
      "G's row to show that it waits behind the unconfirmed F",
      async () =>
        ((await view.rowOf(sentG.id))?.notices ?? []).some((n) => n.includes(BEHIND_LINE)),
      60_000
    );
    const ended = await waitFor(
      "the turns watch to report F's turn over",
      () => turns.find((report) => !report.running && report.at > running.at),
      30_000
    );
    await sleep(3000);
    const offered = await view.stopOffered();
    await view.shot("idle-held");
    const stop = await ctx.dispatch.interrupt(session.id, running.turn as string);
    await sleep(5000);
    const after = { attempt: await ctx.dispatch.latest(sentG.id), row: await view.rowOf(sentG.id) };
    const withdrawn = session
      .journalFile()
      .filter((record) => record.kind === "withdrawn" || record.kind === "stop_target");
    await view.shot("after-stop");
    ctx.facts.turns = turns;
    ctx.facts.ended = ended;
    ctx.facts.offered = offered;
    ctx.facts.stop = stop;
    ctx.facts.after = after;
    ctx.facts.withdrawn = withdrawn;
    check(!offered, "with no turn running, no Stop is offered while a Send is held", { offered });
    check(
      stop.status === 200 && field(stop.body, "outcome") === "nothing_to_stop",
      "a Stop that names the ended turn is answered nothing_to_stop",
      stop
    );
    check(
      withdrawn.length === 0 &&
        after.attempt?.withdrawn_at == null &&
        (after.row?.notices ?? []).some((n) => n.includes(BEHIND_LINE)),
      "that Stop changes nothing and leaves the held Send held",
      { withdrawn, after }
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
    const captured = session.lines(/capture \S+ forwards Claude Code's model calls/).length > 0;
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
