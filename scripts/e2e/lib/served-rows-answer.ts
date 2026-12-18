// c-recovery-answer-live's served row, under its named test "an assistant answer without
// message.id remains visible after reload and in history".
import { appendFileSync } from "node:fs";
import type { Page, Response } from "../../../packages/dispatch/node_modules/@playwright/test";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, field, sleep, token, waitFor } from "./served-rows-stack";
import type { LiveView, RowState } from "./served-rows-view";

/** Where a live answer that was never drawn got to: the stand-in, the transcript, the page, and
 *  Dispatch's history reads the page made; and, for a session and view that keep them, the
 *  claude-envoy server's stderr and the agent frames of the page's live socket, each whole in the
 *  row's directory (plugin-stderr-*.log, socket-*.jsonl) and its end here. */
async function undrawnDiagnosis(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  live: string,
  histories: string[]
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
    historiesHolding: histories.filter((body) => body.includes(live)).length,
    histories: histories.length,
    plugin: session.pluginLines(/\S/).slice(-80),
    socket: agentFrames(view).slice(-150),
  };
}

/** The agent view's frames of the page's live socket, with every unsubscribe, each by its time, its
 *  socket, its way, and what names it: its type, subscription and event, and its data's kind,
 *  sequence and message. */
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

/** A resume after `kill`, a live Send from the page (reloaded after the new registration, or kept
 *  open across the restart), and whether the page drew its answer. */
async function resumeAndSend(
  ctx: RowContext,
  kill: "crash" | "bridge",
  reload: boolean,
  shot: string
): Promise<boolean> {
  // The overlap rows keep the claude-envoy server's stderr and the page's live socket frames,
  // which tell where a live answer the page never drew stopped.
  const { session, view } = await ctx.anchored(kill === "bridge" ? { pluginStderr: true } : {}, {
    socketFrames: kill === "bridge",
  });
  const relaunchedAt = await session.relaunch(kill);
  const histories: string[] = [];
  const keep = async (response: Response) => {
    if (response.url().includes("/stream/history"))
      histories.push(await response.text().catch(() => ""));
  };
  const live = token("live");
  if (reload) await view.reload();
  view.page.on("response", keep);
  await view.send(`Answer comparison live Send: reply with ${live}.`);
  const drawn = await ctx.answeredAndDrawn(view, live).catch(() => undefined);
  view.page.off("response", keep);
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

/**
 * The comparison for L1's fixture: the same resume after every process of the session has ended,
 * with no fixture written, and a live Send. Where this draws the live answer and L1 does not, the
 * fixture is what L1 fails on.
 */
export async function answerResumePlain(ctx: RowContext): Promise<void> {
  const drawn = await resumeAndSend(ctx, "crash", true, "resume-plain");
  check(drawn, "after a resume with no fixture, the live answer is drawn", { ...ctx.facts });
}

/**
 * The resume of a bridge killed alone, with no fixture: Claude Code and claude-envoy end on the
 * bridge's parent-death SIGTERM, cleanly and on their own time, while the next bridge starts on
 * the session at once; a page reloaded once the new claude-envoy has registered draws the live
 * Send's answer all the same.
 */
export async function answerResumeOverlap(ctx: RowContext): Promise<void> {
  const drawn = await resumeAndSend(ctx, "bridge", true, "resume-overlap");
  check(
    drawn,
    "after a resume that overlaps the old Claude Code's end, a reloaded page draws the live answer",
    { ...ctx.facts }
  );
}

/** As answerResumeOverlap, with the page kept open across the restart, as a person leaves it. */
export async function answerResumeOverlapOpen(ctx: RowContext): Promise<void> {
  const drawn = await resumeAndSend(ctx, "bridge", false, "resume-overlap-open");
  check(
    drawn,
    "after a resume that overlaps the old Claude Code's end, a page kept open draws the live answer",
    { ...ctx.facts }
  );
}

/** Each assistant row of the page whose text holds a run token: its identity and its text. */
async function answers(page: Page): Promise<{ id: string | null; text: string }[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll('[data-testid="agent-message-assistant"]')].map((row) => ({
      id: row.getAttribute("data-message-id"),
      text: (row as HTMLElement).innerText,
    }))
  );
}

/** Presses "Load earlier turns" until every token shows in an assistant row, or no control is
 *  left, and gives how many presses it took. */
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

/**
 * L1: a valid transcript fixture holds an assistant text row with no message.id, two consecutive
 * id-less rows, and an id-less recovery-record row that names a Legion display identity, joined to
 * their actual parent and branch, with enough later turns that they are past the live view's first
 * page; a live Send's answer is then observed on stdout and read from the transcript. Each answer
 * appears once, in order, with one identity that a reload keeps; the Legion one is labelled
 * Legion's and none claims a native message.id; Dispatch's history read gives the same texts.
 */
export async function answerIdless(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  // Every process of the session ends before the fixture is appended: Claude Code outlives a
  // killed bridge until its parent-death SIGTERM takes effect, and could still write the file.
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
  const histories: string[] = [];
  const keep = async (response: Response) => {
    if (response.url().includes("/stream/history"))
      histories.push(await response.text().catch(() => ""));
  };
  const live = token("live");
  await view.reload();
  view.page.on("response", keep);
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
  view.page.off("response", keep);
  const of = (list: { id: string | null; text: string }[], t: string) =>
    list.filter((row) => row.text.includes(t));
  const tokens = [i1, i2, i3, live];
  const summary = tokens.map((t) => ({
    token: t,
    first: of(first, t),
    second: of(second, t),
    index: first.findIndex((row) => row.text.includes(t)),
    inHistory: histories.some((body) => body.includes(t)),
  }));
  ctx.facts.presses = { presses, pressesAfterReload };
  ctx.facts.summary = summary;
  ctx.facts.histories = histories.length;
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
      histories: histories.length,
    }
  );
  // The recovery answer is joined to its actual parent, so it is no new active leaf: the turns
  // after it stay the conversation, between it and the live answer.
  const lastPadding = first.findIndex((row) => row.text.includes("Fixture padding answer 109."));
  ctx.facts.lastPaddingIndex = lastPadding;
  check(
    lastPadding > (summary[2]?.index ?? Number.POSITIVE_INFINITY) &&
      lastPadding < (summary[3]?.index ?? Number.NEGATIVE_INFINITY),
    "the recovery answer is no new active leaf: the turns after it stay visible, before the live answer",
    { lastPadding, recovery: summary[2]?.index, live: summary[3]?.index }
  );
}

/** The person's rows of the page whose text holds a run token, in order. */
async function sends(page: Page): Promise<string[]> {
  return page.evaluate(() =>
    [
      ...document.querySelectorAll(
        '[data-testid="agent-message-user"],[data-testid="agent-message-other"],[data-testid="agent-send-held"]'
      ),
    ].map((row) => (row as HTMLElement).innerText)
  );
}

/** For each token, the page's rows that hold it and the index of the first, in `rows`. */
function placed(rows: string[], tokens: string[]) {
  return tokens.map((t) => ({
    token: t,
    count: rows.filter((text) => text.includes(t)).length,
    index: rows.findIndex((text) => text.includes(t)),
  }));
}

/** Whether each token shows once and the tokens keep their order. */
function onceInOrder(found: { count: number; index: number }[]): boolean {
  return (
    found.every((f) => f.count === 1) &&
    found.every((f, k) => k === 0 || (found[k - 1]?.index ?? Number.POSITIVE_INFINITY) < f.index)
  );
}

/** The user and assistant rows of the transcript that carry `token`: not the request-shape rows
 *  (api-request-blob) a later request writes, which hold the whole conversation it sends. */
function conversationRows(
  rows: Record<string, unknown>[],
  token: string
): Record<string, unknown>[] {
  return rows.filter(
    (row) =>
      (row.type === "user" || row.type === "assistant") && JSON.stringify(row).includes(token)
  );
}

/**
 * Ends every process of the session, appends `count` question-and-answer exchanges after its
 * transcript's leaf, modelled on the transcript's own native rows, and starts it again, so the
 * rows before them are past the live view's first page and only earlier history, Dispatch's
 * transcript read, shows them. The leaf is the newest row no row names as its parent: a repaired
 * row where the repair wrote the end of the conversation back, else the native row after it.
 */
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

/**
 * R's continuity through the served consumers: Q and its answer A are written;
 * then every append Claude Code makes to its transcript fails while LOST, a person's Send, and its
 * answer run, so the live page draws them from the plugin's events while the transcript loses
 * them; writes go on, and LATER, a later Send of the same Claude Code, is written, naming as its
 * parent a row the failed write took. The session is then killed whole and restarted, and the
 * start's repair writes LOST and its answer back (REPAIRED) from the bridge's observed-row
 * records, labelled as Legion's. Before the restart, by 15 s past the bridge's 30 s bound from
 * LOST's take, LOST's card shows its held or not-saved text, and it never reads Delivered at any
 * read; the live page's order then is kept as a fact only, since nothing repairs the live session
 * before a restart. A reload, and, once later turns push
 * them past the first page, a fetch of earlier history and Dispatch's transcript read each show
 * Q, A, LOST, its answer and LATER once, in order; the repaired answer's identity is the one the
 * live page showed for it before the restart or a Legion-labelled one, never another native
 * identity; nothing runs twice. The raw parent walk from LATER steps past a missing row only
 * where that row is one Claude Code never printed:
 * no observed-row record of the bridge names it, so the repair had no copy of it; any other
 * missing parent fails the row.
 */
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
  // LOST's take rests on its echo and no sync can cover its missing row. Until the bridge says so
  // the card only waits for the row's sync (spec "The settlement point"); the bridge says so at
  // its bound, 30 s after the take (`expireSyncWait`, "no sync of the transcript covered its row
  // within 30s of its take"), and only then can the card read "Taken by the session; its
  // transcript record is not saved yet". So the card is read until it shows held or not-saved
  // text, up to 15 s past that bound, and every read is kept to judge Delivered.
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
  const histories: string[] = [];
  const keep = async (response: Response) => {
    if (response.url().includes("/stream/history"))
      histories.push(await response.text().catch(() => ""));
  };
  view.page.on("response", keep);
  await view.reload();
  // The reloaded page draws its rows after its frame, so it is read once every token shows.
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
  view.page.off("response", keep);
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
  ctx.facts.historyHolds = tokens.map((t) => histories.some((body) => body.includes(t)));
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
    { histories: histories.length, holds: ctx.facts.historyHolds }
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
