import { chmodSync, mkdirSync, rmSync } from "node:fs";
import { join } from "node:path";
import { heldReports } from "./served-rows-held-kit";
import { RECORD_LINE, REFUSED, storeDownAtStart } from "./served-rows-refusals";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, jsonLines, sleep, token, waitFor } from "./served-rows-stack";
import type { LiveView, RowState, SentMessage } from "./served-rows-view";
import type { OwnedProcess } from "./session-recovery-host";

export const UNDECIDED_LINE =
  "Held: the session has not confirmed whether this message arrived. Sending it again may run it twice.";
export const BEHIND_LINE = "Held: waiting behind an earlier message the session has not confirmed";
export const WAITING_LINE =
  "Waiting for the session to confirm a transcript write or store a reply.";

export function poisonReads(session: Session): () => void {
  const poison = join(session.config, "projects", "zz-no-entry");
  mkdirSync(poison, { recursive: true });
  chmodSync(poison, 0);
  return () => {
    chmodSync(poison, 0o700);
    rmSync(poison, { recursive: true, force: true });
  };
}

export const OUTPUT_HELD = "Output held: the session record cannot be saved yet";

function recordUnsavedLine(n: number): string {
  return n === 1
    ? "1 message held: the session's record cannot be saved"
    : `${n} messages held: the session's record cannot be saved`;
}

function shows(rows: RowState[], text: string): boolean {
  return rows.some(
    (row) => row.notices.some((notice) => notice.includes(text)) || row.text.includes(text)
  );
}

function order(session: Session, tokens: string[]): number[] {
  const rows = session.transcript();
  return tokens.map((t) =>
    rows.findIndex((row) => row.type === "user" && !row.isMeta && JSON.stringify(row).includes(t))
  );
}

export async function heldUndecidedBehind(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined;
  try {
    claude = session.freeze();
    const [f, g, h] = [token("F"), token("G"), token("H")];
    const sentF = await view.send(`Held row F: reply with ${f}.`);
    await sleep(Math.max(0, sentF.answeredAt + 1000 - Date.now()));
    const sentG = await view.send(`Held row G: reply with ${g}.`);
    await sleep(Math.max(0, sentF.answeredAt + 4000 - Date.now()));
    const sentH = await view.send(`Held row H: reply with ${h}.`);
    const seen: Record<string, number | undefined> = {};
    const mark = (name: string, holds: boolean) => {
      if (holds && seen[name] === undefined) seen[name] = Date.now();
    };
    const countLine = "2 messages held, starting with one the session has not confirmed";
    const until = sentF.answeredAt + 50_000;
    let last: { f: RowState[]; g: RowState[]; h: RowState[]; line: string | null } | undefined;
    let countRead: Record<string, unknown> | undefined;
    while (Date.now() < until) {
      last = {
        f: await view.rows(f),
        g: await view.rows(g),
        h: await view.rows(h),
        line: await view.sessionLine(),
      };
      mark("fUndecided", shows(last.f, UNDECIDED_LINE));
      mark("fWaitingBeside", shows(last.f, UNDECIDED_LINE) && shows(last.f, WAITING_LINE));
      mark("gBehind", shows(last.g, BEHIND_LINE));
      mark("hBehind", shows(last.h, BEHIND_LINE));
      if (
        seen.count === undefined &&
        session
          .journalFile()
          .some((record) => record.kind === "handover" && record.message === sentG.id)
      ) {
        const read = {
          f: (await ctx.dispatch.latest(sentF.id))?.held_reason,
          g: (await ctx.dispatch.latest(sentG.id))?.held_reason,
          h: (await ctx.dispatch.latest(sentH.id))?.held_reason,
          session: await ctx.dispatch.held(session.id),
          line: await view.sessionLine(),
        };
        countRead = read;
        mark(
          "count",
          read.f === "undecided_input" &&
            read.g === "awaiting_take" &&
            read.h === "behind_undecided" &&
            Number(read.session.count) === 2 &&
            read.session.reason === "behind_undecided" &&
            read.line === countLine
        );
      }
      if (seen.fUndecided && seen.gBehind && seen.hBehind && seen.count) break;
      await sleep(500);
    }
    await view.shot("held");
    const journal = session.journalFile();
    const handoverF = journal.find(
      (record) => record.kind === "handover" && record.message === sentF.id
    );
    const undecidedF = journal.find(
      (record) => record.kind === "undecided" && record.uuid === handoverF?.uuid
    );
    const handedAt = handoverF ? Date.parse(String(handoverF.at)) : undefined;
    const undecidedAt = undecidedF ? Date.parse(String(undecidedF.at)) : undefined;
    const handoverG = journal.find(
      (record) => record.kind === "handover" && record.message === sentG.id
    );
    const gHandedAt = handoverG ? Date.parse(String(handoverG.at)) : undefined;
    const stored = {
      f: await ctx.dispatch.latest(sentF.id),
      g: await ctx.dispatch.latest(sentG.id),
      h: await ctx.dispatch.latest(sentH.id),
      session: await ctx.dispatch.held(session.id),
    };
    ctx.facts.sends = { f: sentF, g: sentG, h: sentH };
    ctx.facts.seen = seen;
    ctx.facts.lastRead = last;
    ctx.facts.journal = {
      handedAt,
      undecidedAt,
      undecidedAfterMs: handedAt && undecidedAt ? undecidedAt - handedAt : undefined,
      gHandedAt,
      gPassedAfterMs: gHandedAt && undecidedAt ? gHandedAt - undecidedAt : undefined,
    };
    ctx.facts.countRead = countRead;
    ctx.facts.stored = stored;
    check(
      handedAt !== undefined &&
        undecidedAt !== undefined &&
        undecidedAt - handedAt >= 29_500 &&
        undecidedAt - handedAt <= 35_000,
      "L0: F, handed over to the frozen Claude Code, is undecided 30 s after its handoff",
      ctx.facts.journal
    );
    check(
      stored.f?.held_reason === "undecided_input",
      "L0: Dispatch holds F as the undecided input",
      stored.f
    );
    check(
      seen.gBehind !== undefined && seen.gBehind <= sentG.answeredAt + 30_000,
      "L1: G's row shows that it waits behind an unconfirmed message within 30 s of its wait start",
      { seen: seen.gBehind, deadline: sentG.answeredAt + 30_000, row: last?.g }
    );
    check(
      seen.hBehind !== undefined && seen.hBehind <= sentH.answeredAt + 30_000,
      "L2: H's row shows that it waits behind an unconfirmed message within 30 s of its wait start",
      { seen: seen.hBehind, deadline: sentH.answeredAt + 30_000, row: last?.h }
    );
    check(
      seen.fUndecided !== undefined && seen.fWaitingBeside === undefined,
      "L-reason: F's row shows the undecided input's held line in place of the waiting line",
      { seen: seen.fUndecided, waitingBeside: seen.fWaitingBeside, row: last?.f }
    );
    check(
      seen.count !== undefined && gHandedAt !== undefined && seen.count < gHandedAt + 30_000,
      "L-count: once G has gone past F, the session line counts F, the undecided input, and H, behind G, starting with the unconfirmed one",
      {
        seen: seen.count,
        gHandedAt,
        gBound: gHandedAt === undefined ? undefined : gHandedAt + 30_000,
        read: countRead,
        stored: stored.session,
      }
    );
    await ctx.capture(view, "undecided-held-line", { send: sentF.id, words: UNDECIDED_LINE });
    await view.reload();
    const reloaded = await view
      .until(
        "the reloaded view to show the held lines",
        async () => {
          const read = {
            f: await view.rows(f),
            g: await view.rows(g),
            h: await view.rows(h),
            line: await view.sessionLine(),
          };
          return shows(read.f, UNDECIDED_LINE) &&
            shows(read.g, WAITING_LINE) &&
            !shows(read.g, BEHIND_LINE) &&
            shows(read.h, BEHIND_LINE)
            ? read
            : undefined;
        },
        20_000
      )
      .catch(() => undefined);
    await view.shot("reloaded");
    check(
      reloaded !== undefined,
      "L3: a reload keeps F's and H's held lines, and G's waiting line with no held line",
      { f: await view.rows(f), g: await view.rows(g), h: await view.rows(h) }
    );
    for (const sent of [sentF, sentG, sentH]) {
      const rows = await view.rowOf(sent.id);
      check(
        rows !== undefined &&
          !rows.controls.some((control) => /retry/i.test(control)) &&
          !rows.text.includes("Delivered"),
        "no held row offers Retry or reads Delivered",
        { id: sent.id, rows }
      );
    }
    readable();
    session.thaw(claude);
    claude = undefined;
    await waitFor(
      "F, G and H to be written",
      async () => {
        const written = await Promise.all(
          [sentF, sentG, sentH].map((sent) => ctx.dispatch.latest(sent.id))
        );
        return written.every((attempt) => attempt?.write_receipt === "written");
      },
      180_000,
      500
    ).catch(() => {});
    await view.shot("written");
    const rows = [f, g, h].map((t) => session.userRows(t).length);
    const indices = order(session, [f, g, h]);
    const receipts = await Promise.all(
      [sentF, sentG, sentH].map((sent) => ctx.dispatch.latest(sent.id))
    );
    ctx.facts.after = { rows, indices, receipts };
    check(
      rows.every((count) => count === 1),
      "L4: F, G and H are each written once",
      { rows }
    );
    check(
      (indices[0] as number) < (indices[1] as number) &&
        (indices[1] as number) < (indices[2] as number),
      "L4: F, then G, then H",
      { indices }
    );
    check(
      receipts.every((attempt) => attempt?.write_receipt === "written"),
      "L4: Dispatch reads each written",
      receipts
    );
  } finally {
    if (claude) session.thaw(claude);
    try {
      readable();
    } catch {}
  }
}

export async function heldStartedNoBound(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const z = token("Z");
  ctx.provider.plan(z, { kind: "hold" });
  const reads: { at: number; reason: unknown; notices: string[]; line: string | null }[] = [];
  const lift = poisonReads(session);
  try {
    const sent = await view.send(`Held row Z1: reply with ${z}.`);
    await waitFor("the stand-in to hold Z's answer", () => ctx.provider.holding(z), 60_000);
    const heldAt = Date.now();
    while (Date.now() < heldAt + 40_000) {
      const attempt = await ctx.dispatch.latest(sent.id);
      const row = await view.rowOf(sent.id);
      reads.push({
        at: Date.now(),
        reason: attempt?.held_reason ?? null,
        notices: row?.notices ?? [],
        line: await view.sessionLine(),
      });
      await sleep(1000);
    }
    await view.shot("held-40s");
    ctx.provider.release(z);
  } finally {
    lift();
  }
  await ctx.answeredAndDrawn(view, z);
  const undecided = session.journalFile().filter((record) => record.kind === "undecided");
  ctx.facts.reads = reads;
  ctx.facts.undecided = undecided;
  check(undecided.length === 0, "Z1: the started frame is never undecided", undecided);
  check(
    reads.every(
      (read) =>
        read.reason === null &&
        read.line === null &&
        !read.notices.some((n) => n.startsWith("Held:"))
    ),
    "Z1: the started frame is never held",
    reads.filter((read) => read.reason !== null || read.line !== null)
  );
}

function retryOrDelivered(row: RowState | undefined): boolean {
  return (
    (row?.controls ?? []).some((control) => /retry/i.test(control)) ||
    (row?.text ?? "").includes("Delivered")
  );
}

export async function heldRecordUnsaved(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx);
  const s = token("S");
  const sent = await view.send(`Held row A, S: reply with ${s}.`);
  await recordUnsavedShown(ctx, session, view, sent);
  await recordUnsavedCleared(ctx, session, view, sent, s, () => ctx.store.set("pass"));
}

async function recordUnsavedShown(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  sent: SentMessage
): Promise<RowState | undefined> {
  const seen: Record<string, number | undefined> = {};
  let drawn: RowState | undefined;
  while (Date.now() < sent.answeredAt + 45_000 && !(seen.row && seen.line)) {
    const row = await view.rowOf(sent.id);
    if (seen.row === undefined && row?.notices.some((n) => n.includes(RECORD_LINE))) {
      seen.row = Date.now();
      drawn = row;
    }
    if (seen.line === undefined && (await view.sessionLine()) === recordUnsavedLine(1))
      seen.line = Date.now();
    await sleep(500);
  }
  await view.shot("held-a");
  await view.reload();
  const keptRow = await view
    .until(
      "S's row to show its held line after the reload",
      async () => {
        const row = await view.rowOf(sent.id);
        return row?.notices.some((n) => n.includes(RECORD_LINE)) ? row : undefined;
      },
      30_000
    )
    .catch(() => view.rowOf(sent.id));
  const reloaded = { row: keptRow, line: await view.sessionLine() };
  ctx.facts.sent = sent;
  ctx.facts.seen = seen;
  ctx.facts.reloaded = reloaded;
  check(
    seen.row !== undefined && seen.row <= sent.answeredAt + 30_000,
    "A: S's row shows that its record cannot be saved yet within 30 s of its wait start",
    { seen, deadline: sent.answeredAt + 30_000 }
  );
  check(
    seen.line !== undefined && seen.line <= sent.answeredAt + 30_000,
    `A: the session line reads "${recordUnsavedLine(1)}" within 30 s of S's wait start`,
    { seen, line: await view.sessionLine(), stored: await ctx.dispatch.held(session.id) }
  );
  check(
    (reloaded.row?.notices ?? []).some((n) => n.includes(RECORD_LINE)) &&
      reloaded.line === recordUnsavedLine(1) &&
      !retryOrDelivered(reloaded.row),
    "A: a reload keeps the held line and the session line, with no Retry and no Delivered",
    reloaded
  );
  return drawn;
}

async function recordUnsavedCleared(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  sent: SentMessage,
  s: string,
  restore: () => void | Promise<void>
): Promise<void> {
  await restore();
  const takenAt = await waitFor(
    "S's take once its record can be saved",
    () => session.lines(/Envoy delivery \S+ is taken/, sent.clickedAt)[0]?.at,
    120_000,
    250
  ).catch(() => undefined);
  const clearedAt = await view
    .until(
      "S's held line and the session line to go",
      async () => {
        const row = await view.rowOf(sent.id);
        return !(row?.notices ?? []).some((n) => n.includes(RECORD_LINE)) &&
          (await view.sessionLine()) === null
          ? Date.now()
          : undefined;
      },
      60_000
    )
    .catch(() => undefined);
  await view.reload();
  const answerDrawn = await view
    .until("S's answer on the reloaded page", () => view.drawn(s), 30_000)
    .catch(() => undefined);
  const afterReload = {
    answerDrawn,
    row: await view.rowOf(sent.id),
    line: await view.sessionLine(),
  };
  await view.shot("held-a-cleared");
  ctx.facts.takenAt = takenAt;
  ctx.facts.clearedAt = clearedAt;
  ctx.facts.afterReload = afterReload;
  check(
    takenAt !== undefined && clearedAt !== undefined && clearedAt <= takenAt + 30_000,
    "M3: within 30 s of S's durable take its held line and the session line go",
    { takenAt, clearedAt }
  );
  check(
    afterReload.row !== undefined &&
      !afterReload.row.notices.some((n) => n.includes(RECORD_LINE)) &&
      afterReload.line === null,
    "M3: after a reload the held line and the session line stay gone",
    afterReload
  );
}

export async function heldOpenHang(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx, {
    seam: {
      name: "rewrite: the retried open's sync of the journal's temp file, held from before the store returns until after S's held line",
    },
  });
  const seamsFile = join(session.seamDir, "seams.jsonl");
  const temp = `${session.journalPath}.rewrite`;
  const asked = Date.now();
  const seamEvents = () => jsonLines(seamsFile).filter((event) => Number(event.at_ms) >= asked);
  await session.seamMode("rewrite", "hold");
  ctx.store.set("pass");
  const syncHeld = await waitFor(
    "the retried open to hold its sync of the journal's temp file",
    () =>
      seamEvents().find(
        (event) => event.event === "sync_held" && event.seam === "rewrite" && event.file === temp
      ),
    15_000
  ).catch(() => undefined);
  const beforeS = seamEvents();
  const request = beforeS.findIndex(
    (event) => event.event === "mode" && event.seam === "rewrite" && event.mode === "hold"
  );
  const refused =
    request >= 0 && beforeS.slice(request + 1).some((event) => event.event === "rewrite_refused");
  ctx.facts.seams = beforeS;
  check(
    syncHeld !== undefined,
    "before S is sent the retried open holds its sync of the journal's temp file",
    { temp, seams: beforeS }
  );
  check(
    refused && !beforeS.some((event) => event.event === "rewrite_started"),
    "the hold request finds no open journal to rewrite, so no rewrite ran and the held sync is the open's",
    beforeS
  );
  const s = token("S");
  const sent = await view.send(`Held row open-hang, S: reply with ${s}.`);
  const writes = () => ({
    handovers: session
      .journalFile()
      .filter((record) => record.kind === "handover" && record.message === sent.id).length,
    userRows: session.userRows(s).length,
    requests: ctx.provider.carrying(s).filter((request) => !request.toolResult).length,
  });
  const drawn = await recordUnsavedShown(ctx, session, view, sent);
  ctx.facts.drawn = drawn;
  ctx.facts.count = await ctx.dispatch.held(session.id);
  check(
    drawn !== undefined && !retryOrDelivered(drawn),
    "S's row offers no Retry and reads no Delivered as its held line first shows",
    drawn
  );
  const whileHeld = writes();
  ctx.facts.whileHeld = whileHeld;
  check(
    whileHeld.handovers === 0 && whileHeld.userRows === 0,
    "while the open hangs S has no handover record and no user row",
    whileHeld
  );
  let wholeRow = whileHeld;
  try {
    await recordUnsavedCleared(ctx, session, view, sent, s, () =>
      session.seamMode("rewrite", "pass")
    );
    await sleep(10_000);
  } finally {
    ctx.facts.seams = seamEvents();
    wholeRow = writes();
    ctx.facts.wholeRow = wholeRow;
    ctx.facts.afterRelease = {
      handovers: wholeRow.handovers - whileHeld.handovers,
      userRows: wholeRow.userRows - whileHeld.userRows,
      requests: wholeRow.requests - whileHeld.requests,
    };
  }
  check(
    wholeRow.handovers === 1 && wholeRow.userRows === 1 && wholeRow.requests === 1,
    "over the whole row S is written once, after the release: one handover, one user row, one model request",
    { whileHeld, wholeRow }
  );
}

export async function heldExitCount(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx);
  const s = token("S");
  const sent = await view.send(`Held row exit, S: reply with ${s}.`);
  await view.until(
    "the session line to count S",
    async () => (await view.sessionLine()) === recordUnsavedLine(1),
    45_000
  );
  const before = await ctx.dispatch.held(session.id);
  const closedAt = Date.now();
  await session.close();
  const zeroed = await waitFor(
    "the bridge's held report of a count of 0, answered by Dispatch",
    () =>
      heldReports(session).find(
        (exchange) =>
          exchange.at >= closedAt &&
          exchange.path.startsWith("/api/v2/agents/") &&
          exchange.caller.role === "bridge" &&
          Number(exchange.report.count) === 0 &&
          exchange.status !== undefined &&
          exchange.status >= 200 &&
          exchange.status < 300
      ),
    30_000,
    500
  ).catch(() => undefined);
  const attempt = await ctx.dispatch.latest(sent.id);
  ctx.facts.before = before;
  ctx.facts.zeroed = zeroed;
  ctx.facts.listedAfter = await ctx.dispatch.held(session.id);
  ctx.facts.attempt = attempt;
  check(Number(before.count) === 1, "S is counted while the bridge runs", before);
  check(zeroed !== undefined, "M3: the bridge's exit sets the session's count to 0", {
    reports: heldReports(session).filter((exchange) => exchange.at >= closedAt),
  });
  check(
    attempt?.held_reason === "record_unsaved",
    "M3: the bridge's exit leaves S's attempt hold",
    attempt
  );
}

function outputAndMessagesLine(n: number): string {
  return `${OUTPUT_HELD}. ${n === 1 ? "1 message held." : `${n} messages held.`}`;
}

export async function heldOutputCount(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const f = token("F");
  ctx.provider.plan(f, { kind: "hold" });
  const sentF = await view.send(`Held row T, F: reply with ${f}.`);
  await waitFor("the stand-in to hold F's answer", () => ctx.provider.holding(f), 60_000);
  ctx.store.set("down");
  ctx.provider.release(f);
  const answeredF = await waitFor(
    "the stand-in to answer F",
    () => ctx.provider.carrying(f).find((r) => r.main && r.answeredAt)?.answeredAt,
    60_000
  );
  const outputLineAt = await view
    .until(
      "the Output held line",
      async () => ((await view.sessionLine()) === OUTPUT_HELD ? Date.now() : undefined),
      40_000
    )
    .catch(() => undefined);
  const g = token("G");
  const sentG = await view.send(`Held row B, G: reply with ${g}.`);
  await waitFor(
    "G to be refused unrecorded",
    () => session.lines(REFUSED, sentG.clickedAt).length > 0,
    60_000,
    250
  ).catch(() => undefined);
  const both = await view
    .until(
      "the session line of output and messages held",
      async () => {
        const line = await view.sessionLine();
        return line?.startsWith(`${OUTPUT_HELD}. `) ? line : undefined;
      },
      40_000
    )
    .catch(() => undefined);
  await sleep(3000);
  const attempts = {
    f: await ctx.dispatch.latest(sentF.id),
    g: await ctx.dispatch.latest(sentG.id),
  };
  const stored = await ctx.dispatch.held(session.id);
  const counted = [attempts.f, attempts.g].filter(
    (attempt) => attempt?.held_reason != null && attempt.held_reason !== "awaiting_take"
  ).length;
  const line = await view.sessionLine();
  await view.shot("held-output-and-messages");
  ctx.store.set("pass");
  await waitFor(
    "F and G to read written",
    async () =>
      (await ctx.dispatch.latest(sentF.id))?.write_receipt === "written" &&
      (await ctx.dispatch.latest(sentG.id))?.write_receipt === "written",
    180_000,
    500
  ).catch(() => {});
  const drained = await view
    .until(
      "the session line to go",
      async () => ((await view.sessionLine()) === null ? Date.now() : undefined),
      60_000
    )
    .catch(() => undefined);
  const storedAfter = await ctx.dispatch.held(session.id);
  ctx.facts.output = { answeredAt: answeredF, outputLineAt };
  ctx.facts.both = { line, first: both, attempts, stored, counted };
  ctx.facts.drained = { at: drained, stored: storedAfter };
  check(
    outputLineAt !== undefined && outputLineAt - answeredF <= 30_000,
    `T: the session line reads "${OUTPUT_HELD}" within 30 s`,
    ctx.facts.output
  );
  check(
    line === outputAndMessagesLine(counted) && Number(stored.count) === counted,
    "B and U: the session line reads output held beside each held identity counted once, as Dispatch counts them",
    ctx.facts.both
  );
  check(
    drained !== undefined && Number(storedAfter.count ?? 0) === 0,
    "T: once the output drains and F and G are written, the count is 0 and the line goes",
    ctx.facts.drained
  );
}

export async function heldEvent(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx);
  const registryReads: { at: number; path: string }[] = [];
  view.page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (path === "/api/v1/agents/states" || path === "/api/v1/agents")
      registryReads.push({ at: Date.now(), path });
  });
  await view.page.addInitScript(() => {
    Reflect.set(window, "__dispatchAgentRegistryPollMs", 3_600_000);
  });
  await view.reload();
  await sleep(5000);
  const quietFrom = Date.now();
  await sleep(20_000);
  const quietReads = registryReads.filter((read) => read.at >= quietFrom);
  check(quietReads.length === 0, "Event: the agent registry's poll is paused", { quietReads });
  const s = token("S");
  const sent = await view.send(`Held row Event, S: reply with ${s}.`);
  const lineAt = await view
    .until(
      "the session line with the registry's poll paused",
      async () => ((await view.sessionLine()) === recordUnsavedLine(1) ? Date.now() : undefined),
      45_000
    )
    .catch(() => undefined);
  await view.shot("held-event");
  const eventReads = registryReads.filter(
    (read) => read.at >= sent.clickedAt && (lineAt === undefined || read.at <= lineAt)
  );
  ctx.facts.quietFrom = quietFrom;
  ctx.facts.quietReads = quietReads;
  ctx.facts.sent = sent;
  ctx.facts.lineAt = lineAt;
  ctx.facts.eventReads = eventReads;
  ctx.facts.stored = await ctx.dispatch.held(session.id);
  check(
    lineAt !== undefined && lineAt <= sent.answeredAt + 30_000,
    "Event: with the poll paused, the open view shows the session line within 30 s of S's wait start",
    { lineAt, deadline: sent.answeredAt + 30_000, stored: ctx.facts.stored }
  );
  check(
    eventReads.length > 0,
    "Event: the view read the registry after the Send and before it drew the line, with no poll to read it",
    { eventReads }
  );
}

export async function heldChain(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  let readable: (() => void) | undefined = session.unreadableTranscript();
  let claude: OwnedProcess | undefined;
  try {
    claude = session.freeze();
    const ahead = [];
    for (const label of ["F1", "F2", "F3"]) {
      const t = token(label);
      ahead.push(await view.send(`Held chain ${label}: reply with ${t}.`));
      await sleep(1000);
    }
    const s = token("S");
    const sent = await view.send(`Held chain S, behind three: reply with ${s}.`);
    let firstSeen: number | undefined;
    const lapses: { at: number; notices: string[] }[] = [];
    let handedAt: number | undefined;
    let resumedAt: number | undefined;
    while (Date.now() < sent.answeredAt + 240_000) {
      if (resumedAt === undefined && Date.now() >= sent.answeredAt + 120_000) {
        await view.shot("held-chain-frozen");
        readable?.();
        readable = undefined;
        if (claude) session.thaw(claude);
        claude = undefined;
        resumedAt = Date.now();
      }
      const row = await view.rowOf(sent.id);
      const handed = session
        .journalFile()
        .some((record) => record.kind === "handover" && record.message === sent.id);
      const behind = (row?.notices ?? []).some((n) => n.includes(BEHIND_LINE));
      if (behind && firstSeen === undefined) firstSeen = Date.now();
      if (!behind && firstSeen !== undefined && !handed)
        lapses.push({ at: Date.now(), notices: row?.notices ?? [] });
      if (handed) {
        handedAt = Date.now();
        break;
      }
      await sleep(1000);
    }
    await view.shot("held-chain");
    ctx.facts.ahead = ahead;
    ctx.facts.sent = sent;
    ctx.facts.firstSeen = firstSeen;
    ctx.facts.firstSeenAfterMs = firstSeen === undefined ? undefined : firstSeen - sent.answeredAt;
    ctx.facts.resumedAt = resumedAt;
    ctx.facts.handedAt = handedAt;
    ctx.facts.lapses = lapses;
    check(
      firstSeen !== undefined && firstSeen <= sent.answeredAt + 30_000,
      "the fourth Send shows that it waits behind an unconfirmed message within 30 s of its own wait start",
      { firstSeenAfterMs: ctx.facts.firstSeenAfterMs }
    );
    check(handedAt !== undefined, "the bridge hands the fourth Send over", { resumedAt });
    check(
      lapses.length === 0,
      "the fourth Send keeps that line at every read until the bridge hands it over",
      { lapses, handedAt }
    );
  } finally {
    readable?.();
    if (claude) session.thaw(claude);
  }
}

export async function heldTakenNoLine(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const [f, g] = [token("F"), token("G")];
  ctx.provider.plan(f, { kind: "stall" });
  const sentF = await view.send(`Held taken-in-time F: reply with ${f}.`);
  await waitFor("the stand-in to stall F's answer", () => ctx.provider.holding(f), 60_000);
  const sentG = await view.send(`Held taken-in-time G: reply with ${g}.`);
  const takenAt = await waitFor(
    "F's take",
    () =>
      session.lines(/Envoy delivery \S+ is taken: its (echo|row|result)/, sentF.clickedAt)[0]?.at,
    20_000,
    100
  ).catch(() => undefined);
  const reads: { at: number; notices: string[] }[] = [];
  while (Date.now() < sentG.answeredAt + 30_000) {
    reads.push({ at: Date.now(), notices: (await view.rowOf(sentG.id))?.notices ?? [] });
    await sleep(1000);
  }
  await view.shot("held-taken-in-time");
  ctx.provider.release(f);
  const ran = await ctx.answeredAndDrawn(view, g).catch(() => undefined);
  ctx.facts.takenAt = takenAt;
  ctx.facts.takenAfterMs = takenAt === undefined ? undefined : takenAt - sentF.answeredAt;
  ctx.facts.reads = reads;
  ctx.facts.ran = ran;
  check(
    takenAt !== undefined && takenAt - sentF.answeredAt <= 20_000,
    "F is taken within 20 s of its wait start",
    { takenAfterMs: ctx.facts.takenAfterMs }
  );
  check(
    reads.every((read) => !read.notices.some((n) => n.includes(BEHIND_LINE))),
    "G, behind F taken in time, never shows that it waits behind an unconfirmed message",
    reads.filter((read) => read.notices.some((n) => n.includes(BEHIND_LINE)))
  );
  check(ran !== undefined, "once F's answer ends, G runs", {});
}
