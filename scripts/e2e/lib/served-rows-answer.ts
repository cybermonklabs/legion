import { appendFileSync } from "node:fs";
import type { Page } from "../../../packages/dispatch/node_modules/@playwright/test";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, field, sleep, token, waitFor } from "./served-rows-stack";
import type { HistoryReads, LiveView, RowState } from "./served-rows-view";

async function undrawnDiagnosis(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  live: string,
  histories: HistoryReads
): Promise<Record<string, unknown>> {
  const shown = await answers(view.page);
  return {
    standIn: ctx.provider
      .carrying(live)
      .map((r) => ({ seq: r.seq, main: r.main, answeredAt: r.answeredAt })),
    inTranscript: session
      .transcript()
      .filter((row) => JSON.stringify(row).includes(live))
      .map((row) => ({ type: row.type, uuid: row.uuid, parentUuid: row.parentUuid })),
    pageAssistantRows: shown.length,
    pageLast: shown.slice(-3),
    historiesHolding: histories.bodies.filter((body) => body.includes(live)).length,
    histories: histories.bodies.length,
    historyFailures: histories.failures,
    plugin: session.pluginLines(/\S/).slice(-80),
    socket: agentFrames(view).slice(-150),
  };
}

function agentFrames(view: LiveView): Record<string, unknown>[] {
  return view.socketFrames().flatMap(({ at, socket, way, frame }): Record<string, unknown>[] => {
    if (typeof frame === "string") return [{ at, socket, way, frame }];
    const type = field(frame, "type");
    const agent =
      type === "agent" ||
      type === "ended" ||
      type === "unsubscribe" ||
      field(field(frame, "view"), "kind") === "agent";
    if (!agent) return [];
    const data = field(frame, "data");
    const replayed = field(data, "frames");
    return [
      {
        at,
        socket,
        way,
        type,
        sub: field(frame, "sub"),
        event: field(frame, "event"),
        reason: field(frame, "reason"),
        kind: field(data, "kind"),
        seq: field(data, "seq"),
        message: field(field(data, "message"), "id") ?? field(data, "id"),
        responding: field(data, "responding"),
        frames: Array.isArray(replayed) ? replayed.length : undefined,
        unwatchedThrough: field(data, "unwatchedThrough"),
      },
    ];
  });
}

async function resumeAndSend(
  ctx: RowContext,
  kill: "crash" | "bridge",
  reload: boolean,
  shot: string
): Promise<boolean> {
  const { session, view } = await ctx.anchored(kill === "bridge" ? { pluginStderr: true } : {}, {
    socketFrames: kill === "bridge",
  });
  const relaunchedAt = await session.relaunch(kill);
  const live = token("live");
  if (reload) await view.reload();
  const histories = await view.historyReads();
  await view.send(`Answer comparison live Send: reply with ${live}.`);
  const drawn = await ctx.answeredAndDrawn(view, live).catch(() => undefined);
  await histories.stop();
  await view.shot(shot);
  ctx.facts.kill = kill;
  ctx.facts.oldClaudeStillRan = session
    .lines(/the restart decides nothing yet: Claude Code \d+ .*still runs/, relaunchedAt)
    .map((line) => line.line)
    .slice(0, 3);
  ctx.facts.drawn = drawn;
  if (!drawn) ctx.facts.undrawn = await undrawnDiagnosis(ctx, session, view, live, histories);
  return drawn !== undefined;
}

export async function answerResumePlain(ctx: RowContext): Promise<void> {
  const drawn = await resumeAndSend(ctx, "crash", true, "resume-plain");
  check(drawn, "after a resume with no fixture, the live answer is drawn", { ...ctx.facts });
}

export async function answerResumeOverlap(ctx: RowContext): Promise<void> {
  const drawn = await resumeAndSend(ctx, "bridge", true, "resume-overlap");
  check(
    drawn,
    "after a resume that overlaps the old Claude Code's end, a reloaded page draws the live answer",
    { ...ctx.facts }
  );
}

export async function answerResumeOverlapOpen(ctx: RowContext): Promise<void> {
  const drawn = await resumeAndSend(ctx, "bridge", false, "resume-overlap-open");
  check(
    drawn,
    "after a resume that overlaps the old Claude Code's end, a page kept open draws the live answer",
    { ...ctx.facts }
  );
}

async function answers(page: Page): Promise<{ id: string | null; text: string }[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll('[data-testid="agent-message-assistant"]')].map((row) => ({
      id: row.getAttribute("data-message-id"),
      text: (row as HTMLElement).innerText,
    }))
  );
}

export async function loadEarlier(view: LiveView, tokens: string[]): Promise<number> {
  let presses = 0;
  for (let i = 0; i < 30; i++) {
    const shown = await answers(view.page);
    if (tokens.every((t) => shown.some((row) => row.text.includes(t)))) break;
    const control = view.page.getByRole("button", { name: "Load earlier turns" });
    if ((await control.count()) === 0) {
      await view.page.waitForTimeout(1000);
      continue;
    }
    await control.first().click();
    presses++;
    await view.page.waitForTimeout(1500);
  }
  return presses;
}

export async function answerIdless(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  await session.crash();
  const rows = session.transcript();
  const userTemplate = [...rows].reverse().find((row) => row.type === "user" && !row.isMeta);
  const assistantTemplate = [...rows].reverse().find((row) => row.type === "assistant");
  const last = rows.at(-1);
  const templateMessage = field(assistantTemplate, "message");
  if (
    !userTemplate ||
    !assistantTemplate ||
    !last ||
    typeof templateMessage !== "object" ||
    templateMessage === null
  )
    throw new Error("the anchor's transcript has no user or assistant row to model the fixture on");
  const [i1, i2, i3] = [token("idless1"), token("idless2"), token("legionid")];
  let parent = String(last.uuid);
  let clock = Date.now();
  const fixture: Record<string, unknown>[] = [];
  const add = (row: Record<string, unknown>) => {
    const uuid = crypto.randomUUID();
    fixture.push({ ...row, uuid, parentUuid: parent, timestamp: new Date(clock++).toISOString() });
    parent = uuid;
  };
  const user = (text: string) =>
    add({ ...userTemplate, message: { role: "user", content: text }, promptId: undefined });
  const assistant = (text: string, id: string | undefined, extra: Record<string, unknown> = {}) => {
    const base = Object.entries(templateMessage).filter(
      ([key]) => key !== "id" && key !== "content"
    );
    const message = Object.fromEntries([
      ...base,
      ["content", [{ type: "text", text }]],
      ...(id === undefined ? [] : [["id", id]]),
    ]);
    add({ ...assistantTemplate, message, requestId: undefined, ...extra });
  };
  user("Fixture question before the id-less answers.");
  assistant(`Fixture answer one ${i1}`, undefined);
  assistant(`Fixture answer two ${i2}`, undefined);
  user("Fixture question before the recovery record.");
  assistant(`Fixture recovery answer ${i3}`, undefined, {
    legion: { display_id: crypto.randomUUID() },
  });
  for (let k = 0; k < 110; k++) {
    user(`Fixture padding question ${k}.`);
    assistant(`Fixture padding answer ${k}.`, `msg_fixture_${k}`);
  }
  const path = session.transcriptPath;
  if (!path) throw new Error("the session has no transcript to add the fixture to");
  appendFileSync(path, fixture.map((row) => `${JSON.stringify(row)}\n`).join(""));
  ctx.record.emit({
    kind: "transcript-fixture",
    session: session.id,
    rows: fixture.length,
    tokens: [i1, i2, i3],
  });
  const relaunchedAt = Date.now();
  session.launch();
  await session.registered(120_000, relaunchedAt);
  const live = token("live");
  await view.reload();
  const histories = await view.historyReads();
  await view.send(`Answer row live Send: reply with ${live}.`);
  try {
    await ctx.answeredAndDrawn(view, live);
  } catch (error) {
    ctx.facts.undrawn = await undrawnDiagnosis(ctx, session, view, live, histories);
    throw error;
  }
  await view.reload();
  const presses = await loadEarlier(view, [i1, i2, i3, live]);
  const first = await answers(view.page);
  await view.shot("history");
  await view.reload();
  const pressesAfterReload = await loadEarlier(view, [i1, i2, i3, live]);
  const second = await answers(view.page);
  await view.shot("reloaded-history");
  await histories.stop();
  const of = (list: { id: string | null; text: string }[], t: string) =>
    list.filter((row) => row.text.includes(t));
  const tokens = [i1, i2, i3, live];
  const summary = tokens.map((t) => ({
    token: t,
    first: of(first, t),
    second: of(second, t),
    index: first.findIndex((row) => row.text.includes(t)),
    inHistory: histories.bodies.some((body) => body.includes(t)),
  }));
  ctx.facts.presses = { presses, pressesAfterReload };
  ctx.facts.summary = summary;
  ctx.facts.histories = histories.bodies.length;
  check(
    summary.every((s) => s.first.length === 1 && s.second.length === 1),
    "each answer appears once in the live view, before and after a reload",
    summary
  );
  check(
    summary.every(
      (s, k) => k === 0 || (summary[k - 1]?.index ?? Number.POSITIVE_INFINITY) < s.index
    ),
    "the answers keep their order",
    summary.map((s) => ({ token: s.token, index: s.index }))
  );
  check(
    summary.every((s) => s.first[0]?.id !== null && s.first[0]?.id === s.second[0]?.id),
    "each answer keeps one identity across the reload",
    summary.map((s) => ({ token: s.token, first: s.first[0]?.id, second: s.second[0]?.id }))
  );
  const legionRow = summary[2]?.first[0]?.id ?? "";
  check(
    legionRow.includes("legion:") &&
      ![summary[0], summary[1], summary[2]].some((s) =>
        (s?.first[0]?.id ?? "").includes("native:")
      ),
    "the Legion identity is labelled Legion's, and no id-less answer claims a native message.id",
    summary.slice(0, 3).map((s) => ({ token: s.token, id: s.first[0]?.id }))
  );
  check(
    presses > 0 && summary.slice(0, 3).every((s) => s.inHistory),
    "Dispatch's history read gives the id-less answers' texts",
    {
      presses,
      histories: histories.bodies.length,
      failures: histories.failures,
    }
  );
  const lastPadding = first.findIndex((row) => row.text.includes("Fixture padding answer 109."));
  ctx.facts.lastPaddingIndex = lastPadding;
  check(
    lastPadding > (summary[2]?.index ?? Number.POSITIVE_INFINITY) &&
      lastPadding < (summary[3]?.index ?? Number.NEGATIVE_INFINITY),
    "the recovery answer is no new active leaf: the turns after it stay visible, before the live answer",
    { lastPadding, recovery: summary[2]?.index, live: summary[3]?.index }
  );
}

async function sends(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [
      ...document.querySelectorAll(
        '[data-testid="agent-message-user"],[data-testid="agent-message-other"],[data-testid="agent-send-held"]'
      ),
    ].map((row) => (row as HTMLElement).innerText)
  );
}

function placed(rows: string[], tokens: string[]) {
  return tokens.map((t) => ({
    token: t,
    count: rows.filter((text) => text.includes(t)).length,
    index: rows.findIndex((text) => text.includes(t)),
  }));
}

function onceInOrder(found: { count: number; index: number }[]): boolean {
  return (
    found.every((f) => f.count === 1) &&
    found.every((f, k) => k === 0 || (found[k - 1]?.index ?? Number.POSITIVE_INFINITY) < f.index)
  );
}

function conversationRows(
  rows: Record<string, unknown>[],
  token: string
): Record<string, unknown>[] {
  return rows.filter(
    (row) =>
      (row.type === "user" || row.type === "assistant") && JSON.stringify(row).includes(token)
  );
}

export async function padAfterLeaf(
  ctx: RowContext,
  session: Session,
  count: number
): Promise<void> {
  await session.crash();
  const rows = session
    .transcript()
    .filter((row) => typeof row.uuid === "string" && row.isSidechain !== true);
  const native = rows.filter((row) => row.legion === undefined);
  const userTemplate = [...native].reverse().find((row) => row.type === "user" && !row.isMeta);
  const assistantTemplate = [...native].reverse().find((row) => row.type === "assistant");
  const parents = new Set(rows.map((row) => row.parentUuid));
  const leaf = rows
    .filter((row) => !parents.has(row.uuid))
    .reduce<Record<string, unknown> | undefined>(
      (newest, row) =>
        newest === undefined ||
        Date.parse(String(row.timestamp)) >= Date.parse(String(newest.timestamp))
          ? row
          : newest,
      undefined
    );
  const message = field(assistantTemplate, "message");
  if (
    !userTemplate ||
    !assistantTemplate ||
    !leaf ||
    typeof message !== "object" ||
    message === null
  )
    throw new Error("the transcript has no native user, assistant and leaf row to pad after");
  const base = Object.entries(message).filter(([key]) => key !== "id" && key !== "content");
  let parent = String(leaf.uuid);
  let clock = Date.now();
  const padding: string[] = [];
  const add = (row: Record<string, unknown>) => {
    const uuid = crypto.randomUUID();
    padding.push(
      JSON.stringify({
        ...row,
        uuid,
        parentUuid: parent,
        timestamp: new Date(clock++).toISOString(),
      })
    );
    parent = uuid;
  };
  for (let k = 0; k < count; k++) {
    add({
      ...userTemplate,
      message: { role: "user", content: `R padding question ${k}.` },
      promptId: undefined,
    });
    add({
      ...assistantTemplate,
      message: Object.fromEntries([
        ...base,
        ["content", [{ type: "text", text: `R padding answer ${k}.` }]],
        ["id", `msg_rpad_${k}`],
      ]),
      requestId: undefined,
    });
  }
  const path = session.transcriptPath;
  if (!path) throw new Error("the session has no transcript to pad");
  appendFileSync(path, padding.map((line) => `${line}\n`).join(""));
  ctx.record.emit({
    kind: "transcript-fixture",
    session: session.id,
    rows: padding.length,
    leaf: leaf.uuid,
  });
  const relaunchedAt = Date.now();
  session.launch();
  await session.registered(120_000, relaunchedAt);
}

export async function answerRepaired(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const [q, lost, later] = [token("Q"), token("LOST"), token("LATER")];
  await view.send(`R row Q: reply with ${q}.`);
  await ctx.answeredAndDrawn(view, q);
  await waitFor("Q's turn to end", () => session.turnsEnded() >= 2, 60_000, 100);
  await sleep(3000);
  const kept = session.failTranscriptWrites();
  let lostSent: { id: string; answeredAt: number } | undefined;
  try {
    lostSent = await view.send(`R row LOST: reply with ${lost}.`);
    await ctx.answeredAndDrawn(view, lost);
    await waitFor("LOST's turn to end", () => session.turnsEnded() >= 3, 60_000, 100);
    await sleep(3000);
  } finally {
    kept();
  }
  await view.send(`R row LATER: reply with ${later}.`);
  await ctx.answeredAndDrawn(view, later);
  await waitFor("LATER's turn to end", () => session.turnsEnded() >= 4, 60_000, 100);
  await sleep(3000);
  const tokens = [q, lost, later];
  const live = {
    sends: placed(await sends(view.page), tokens),
    answers: placed(
      (await answers(view.page)).map((row) => row.text),
      tokens
    ),
  };
  await view.shot("r-live");
  const liveLostId = (await answers(view.page)).find((row) => row.text.includes(lost))?.id ?? null;
  const lostTakeAt = session.lines(new RegExp(`Envoy delivery ${lostSent?.id} is taken`))[0]?.at;
  const lostReads: { at: number; cards: RowState[] }[] = [];
  const showsHeldOrUnsaved = (cards: RowState[]) =>
    cards.some((card) =>
      card.notices.some((n) => n.startsWith("Held:") || n.includes("not saved"))
    );
  await view
    .until(
      "LOST's card to show its held or not-saved text",
      async () => {
        const cards = await view.rows(lost);
        lostReads.push({ at: Date.now(), cards });
        return showsHeldOrUnsaved(cards);
      },
      Math.max(1000, (lostTakeAt ?? lostSent?.answeredAt ?? Date.now()) + 45_000 - Date.now())
    )
    .catch(() => false);
  const lostCards = lostReads.at(-1)?.cards ?? [];
  const lostAttempt = lostSent === undefined ? undefined : await ctx.dispatch.latest(lostSent.id);
  await view.shot("r-lost-card");
  const lostRowsBefore = conversationRows(session.transcript(), lost).length;
  await session.relaunch("crash");
  const repaired = await waitFor(
    "the start's repair of LOST's rows",
    () => session.journalFile().find((record) => record.kind === "repair_done"),
    60_000,
    250
  ).catch(() => undefined);
  const histories = await view.historyReads();
  await view.reload();
  await view
    .until(
      "Q, LOST and LATER on the reloaded page",
      async () => {
        const shown = await answers(view.page);
        return tokens.every((t) => shown.some((row) => row.text.includes(t)));
      },
      30_000
    )
    .catch(() => undefined);
  const reloaded = {
    sends: placed(await sends(view.page), tokens),
    answers: placed(
      (await answers(view.page)).map((row) => row.text),
      tokens
    ),
  };
  await view.shot("r-reloaded");
  await padAfterLeaf(ctx, session, 110);
  await view.reload();
  const presses = await loadEarlier(view, tokens);
  const shownAnswers = await answers(view.page);
  const history = {
    sends: placed(await sends(view.page), tokens),
    answers: placed(
      shownAnswers.map((row) => row.text),
      tokens
    ),
  };
  await histories.stop();
  ctx.facts.presses = presses;
  await view.shot("r-history");
  const rows = session.transcript();
  const journal = session.journalFile();
  const observed = new Set(
    journal
      .filter((record) => record.kind === "observed_row")
      .map((record) => String(record.row_uuid))
  );
  const laterRow = rows.find(
    (row) => row.type === "user" && !row.isMeta && JSON.stringify(row).includes(later)
  );
  const walk: { uuid: string; missing: boolean; observed: boolean }[] = [];
  for (let parent = laterRow?.parentUuid; typeof parent === "string" && walk.length < 500; ) {
    const row = rows.find((r) => r.uuid === parent);
    walk.push({ uuid: parent, missing: row === undefined, observed: observed.has(parent) });
    if (row === undefined) break;
    parent = row.parentUuid;
  }
  const lostRows = conversationRows(rows, lost);
  const lostAnswerId = shownAnswers.find((row) => row.text.includes(lost))?.id ?? null;
  const standInIds = ctx.provider
    .carrying(lost)
    .filter((request) => !request.toolResult)
    .map((request) => `native:msg_sr_${request.seq}`);
  ctx.facts.live = live;
  ctx.facts.lostRowsBefore = lostRowsBefore;
  ctx.facts.repaired = repaired;
  ctx.facts.reloaded = reloaded;
  ctx.facts.history = history;
  ctx.facts.walk = walk;
  ctx.facts.lostRows = lostRows.map((row) => ({
    type: row.type,
    uuid: row.uuid,
    legion: row.legion ?? null,
  }));
  ctx.facts.lostAnswerId = lostAnswerId;
  ctx.facts.liveLostId = liveLostId;
  ctx.facts.lostCards = lostCards;
  ctx.facts.lostCardReads = {
    sentAt: lostSent?.answeredAt,
    takenAt: lostTakeAt,
    reads: lostReads.length,
    first: lostReads[0]?.at,
    last: lostReads.at(-1)?.at,
    deliveredAt: lostReads.find((read) =>
      read.cards.some((card) => card.text.includes("Delivered"))
    )?.at,
  };
  ctx.facts.lostAttempt = lostAttempt;
  ctx.facts.liveInOrder = onceInOrder(live.sends) && onceInOrder(live.answers);
  ctx.facts.standInIds = standInIds;
  ctx.facts.historyHolds = tokens.map((t) => histories.bodies.some((body) => body.includes(t)));
  check(lostRowsBefore === 0, "LOST's turn reached no transcript row before the restart", {
    lostRowsBefore,
  });
  check(
    showsHeldOrUnsaved(lostCards) &&
      !lostReads.some((read) => read.cards.some((card) => card.text.includes("Delivered"))),
    "before the restart LOST's card shows its held or not-saved text, never Delivered",
    { lostCards, reads: ctx.facts.lostCardReads, lostAttempt }
  );
  check(
    repaired !== undefined &&
      lostRows.length > 0 &&
      lostRows.every((row) => row.legion !== undefined),
    "the start's repair writes LOST and its answer back, labelled as Legion's",
    { repaired, lostRows: ctx.facts.lostRows }
  );
  check(
    onceInOrder(reloaded.sends) && onceInOrder(reloaded.answers),
    "a reload shows Q, LOST and LATER and their answers once each, in order",
    reloaded
  );
  check(
    onceInOrder(history.sends) && onceInOrder(history.answers),
    "earlier history shows Q, LOST and LATER and their answers once each, in order",
    history
  );
  check(
    (ctx.facts.historyHolds as boolean[]).every(Boolean),
    "Dispatch's transcript read gives Q, LOST and LATER",
    {
      histories: histories.bodies.length,
      failures: histories.failures,
      holds: ctx.facts.historyHolds,
    }
  );
  check(
    lostAnswerId !== null &&
      (lostAnswerId === liveLostId || lostAnswerId.includes("legion:")) &&
      (!lostAnswerId.includes("native:") || standInIds.some((id) => lostAnswerId.includes(id))),
    "the repaired answer keeps the identity the live page showed for it, or a Legion-labelled one, never another native identity",
    { lostAnswerId, liveLostId, standInIds }
  );
  check(
    walk.filter((step) => step.missing).every((step) => !step.observed),
    "the raw parent walk from LATER steps past only a row Claude Code never printed",
    walk
  );
  check(
    ctx.provider.carrying(lost).filter((r) => !r.toolResult).length === 1 &&
      ctx.provider.carrying(later).filter((r) => !r.toolResult).length === 1,
    "nothing runs twice: one request carries LOST, one carries LATER",
    {}
  );
}
