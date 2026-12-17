// c-recovery-answer-live's served row, under its named test "an assistant answer without
// message.id remains visible after reload and in history".
import { appendFileSync } from "node:fs";
import type { Page, Response } from "../../../packages/dispatch/node_modules/@playwright/test";
import type { RowContext } from "./served-rows-run";
import type { Session } from "./served-rows-session";
import { check, field, token } from "./served-rows-stack";
import type { LiveView } from "./served-rows-view";

/** Where a live answer that was never drawn got to: the stand-in, the transcript, the page, and
 *  Dispatch's history reads the page made. */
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
  };
}

/** A resume after `kill`, a live Send from the page (reloaded after the new registration, or kept
 *  open across the restart), and whether the page drew its answer. */
async function resumeAndSend(
  ctx: RowContext,
  kill: "crash" | "bridge",
  reload: boolean,
  shot: string
): Promise<boolean> {
  const { session, view } = await ctx.anchored();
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
