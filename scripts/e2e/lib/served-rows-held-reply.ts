// c-held-status-view's served rows on a person's Send whose client posted the cannot-be-told
// reply with the reason code transcript_unread (Coded-gone, Inbox-thread, Coded-written's and
// Coded-reply's cards, Reply-gone's replacement and M3's host refusal), on many such Sends and a
// restart of claude-envoy (Watch-65, Merged-row), and on the session's Dispatch proxy (Resend,
// M4), under the check's named test "held status reaches the live view and changes no delivery
// decision".
import { type Dirent, readdirSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";
import type { Page } from "../../../packages/dispatch/node_modules/@playwright/test";
import type { DispatchExchange, DispatchRule, KillHold } from "./served-rows-dispatch-proxy";
import { UNDECIDED_LINE, WAITING_LINE } from "./served-rows-held";
import {
  dispatchFault,
  HELD_REPORT_ROUTE,
  type HeldReport,
  heldReports,
  openCard,
  openInboxThread,
  type PluginRestart,
  promptHook,
  proxyOf,
  restartPlugin,
  type SendSurface,
  type ShownSend,
} from "./served-rows-held-kit";
import { postedEachOutcomeOnceBy } from "./served-rows-receipts";
import { RECORD_LINE, storeDownAtStart } from "./served-rows-refusals";
import type { RowContext } from "./served-rows-run";
import { NOT_YET_KNOWN } from "./served-rows-seams";
import type { Session } from "./served-rows-session";
import { check, field, jsonLines, PERSON, sleep, token, waitFor } from "./served-rows-stack";
import type { Delivery, SentMessage } from "./served-rows-view";
import type { OwnedProcess } from "./session-recovery-host";

/** claude-envoy's error reply of a Send answered transcript_unread whose later evidence decided
 *  that Claude Code did not take it (NATIVE_WRITE_REFUSED_REPLY, src/user-turn-router.ts). */
const REFUSED_REPLY =
  "Claude Code did not run this message: the session never took it. Send it again to run it.";

/** The headline of a card whose Send's native write is confirmed. */
const DELIVERED = "Delivered to";

const WRITE_RECEIPT_ROUTE = /^\/api\/v2\/messages\/([^/]+)\/deliveries\/\d+\/write-receipts$/;

/** The session line of `n` messages held because their records cannot be saved. */
function recordUnsavedLine(n: number): string {
  return n === 1
    ? "1 message held: the session's record cannot be saved"
    : `${n} messages held: the session's record cannot be saved`;
}

/** Whether controls offer Retry, or a send in another mode. */
function offersResend(controls: string[] | undefined): boolean {
  return (controls ?? []).some((control) => /retry|instead/i.test(control));
}

/** The status lines a live row and an Inbox thread draw for a Send whose reply carries
 *  transcript_unread. */
const CODED_LINES = [WAITING_LINE, UNDECIDED_LINE, NOT_YET_KNOWN];

/** The journal's handover records of the person's Send `message`. */
function handovers(session: Session, message: string): Record<string, unknown>[] {
  return session
    .journalFile()
    .filter((record) => record.kind === "handover" && record.message === message);
}

/** claude-envoy's posts of each message's write receipt that the session's Dispatch proxy saw,
 *  by message. */
function writeReceiptPosts(session: Session): Map<string, DispatchExchange[]> {
  const posts = new Map<string, DispatchExchange[]>();
  for (const exchange of proxyOf(session).exchanges) {
    const message = WRITE_RECEIPT_ROUTE.exec(exchange.path)?.[1];
    if (exchange.method !== "POST" || message === undefined) continue;
    posts.set(message, [...(posts.get(message) ?? []), exchange]);
  }
  return posts;
}

/** Holds claude-envoy's posts of the write receipts of `messages` at the session's Dispatch
 *  proxy, so a row can kill the server that posts them and drop what it posted. */
function holdWriteReceipts(session: Session, messages: string[]): KillHold {
  return proxyOf(session).holdForKill({
    method: "POST",
    path: new RegExp(`^/api/v2/messages/(?:${messages.join("|")})/deliveries/\\d+/write-receipts$`),
    caller: "plugin",
  });
}

/** Kills claude-envoy and restarts it, so that no write receipt `hold` keeps of the old server
 *  reaches Dispatch: the hold keeps the old server's posts until it has ended, and drops what the
 *  proxy reads of it after that until the new server runs. */
async function restartDroppingReceipts(
  ctx: RowContext,
  session: Session,
  hold: KillHold
): Promise<PluginRestart> {
  try {
    return await restartPlugin(ctx, session, { kill: true, between: () => hold.drop() });
  } finally {
    hold.end();
  }
}

/** Whether the bridge proved the take of the Send `message` by its echo or a result, not by its
 *  row: its stderr, since a rewrite of its journal drops a settled delivery's take record. */
function takenOffRow(session: Session, message: string): boolean {
  const proof = new RegExp(`Envoy delivery ${message} is taken: its (?:echo|result)$`);
  return session.lines(proof).length > 0;
}

/** The newest attempt of each of `sends`, as Dispatch holds it now. */
function attemptsOf(
  ctx: RowContext,
  sends: { sent: SentMessage }[]
): Promise<(Delivery | undefined)[]> {
  return Promise.all(sends.map(({ sent }) => ctx.dispatch.latest(sent.id)));
}

/** Reads `surface` every half second until `holds` is true of what it shows or `capMs` passed,
 *  and gives what it showed last. */
async function readUntil(
  surface: SendSurface,
  holds: (shown: ShownSend) => boolean,
  capMs: number
): Promise<ShownSend | undefined> {
  const until = Date.now() + capMs;
  let shown = await surface.read();
  while (!(shown && holds(shown)) && Date.now() < until) {
    await sleep(500);
    shown = await surface.read();
  }
  return shown;
}

/** When `probe` first held, reading it every half second for `capMs` at most. */
async function heldAt(probe: () => Promise<boolean>, capMs: number): Promise<number | undefined> {
  const until = Date.now() + capMs;
  for (;;) {
    if (await probe()) return Date.now();
    if (Date.now() >= until) return undefined;
    await sleep(500);
  }
}

/** The text of the card of each message on an Agents page that `openCard` opened, its row's
 *  older exchanges shown. */
async function cardTexts(page: Page, ids: string[]): Promise<Record<string, string | undefined>> {
  const texts: Record<string, string | undefined> = {};
  for (const id of ids) {
    const card = page.locator(`li[data-turn="message:${id}"]`);
    texts[id] = (await card.count()) > 0 ? await card.first().innerText() : undefined;
  }
  return texts;
}

/** Why coded-gone's M0 is a message an agent sends for the person, by the code that decides each
 *  step; the row's facts and the run record carry it. */
const AGENT_ROOT_TRACE = {
  inboxLists: [
    "packages/envoy/internal/dispatch/api/replies_agent.go:127-136 (myAgentRootFilter): an Inbox agent thread's root is a message of the person's that no session accepted as a user turn; the filter reads the root alone",
    "packages/envoy/internal/dispatch/api/replies_agent.go:191-213 (myAgentRowFacts): and only once a session wrote a reply in its thread",
  ],
  liveViewSendIsNoRoot: [
    "packages/envoy/internal/dispatch/api/message_delivery.go:483-493: the session's accept of a person's Send stores accepted_as user_turn before the bridge answers it transcript_unread, so such a Send is no Inbox root",
  ],
  lateSendCardGetsNoCodedReply: [
    "packages/envoy/internal/dispatch/api/message_delivery.go:478-480: a first accept past the minute with no stated reason is refused ACCEPT_STALE",
    "packages/pi-shared/src/accept-user-turn.ts:387-416, 1136-1142: claude-envoy takes that refusal as final and keeps the frame its card",
    "packages/claude-envoy/src/envoy-channel-server.ts:1145-1167 and packages/claude-envoy/src/legion-inbox.ts:1139-1159: a card's inbox line names no Dispatch message",
    "packages/daemon/internal/claudebridge/native_writes.go:607-636, 664-666: at the first read's 30 s bound the bridge refuses such a line with no code and keeps it to write later, so claude-envoy's answerCardCannotTell (envoy-channel-server.ts:1843-1855) never posts its cannot-be-told reply",
  ],
  agentMessageRoot: [
    "packages/envoy/internal/dispatch/api/server.go:2593-2619 (actingPerson): a message posted under the person's own agent token is the person's, with the token's act",
    "packages/envoy/internal/dispatch/api/message_delivery.go:429-431: the accept refuses it ACCEPT_WRITTEN_BY_AGENT before any write",
    "packages/pi-shared/src/accept-user-turn.ts:387-416, 1136-1142: claude-envoy takes that refusal as final and keeps the frame its card",
  ],
  sendInThread: [
    "packages/envoy/internal/dispatch/api/message_delivery.go:151-163 (acceptDirect): F, the person's Send in M0's thread, is accepted as the session's turn, since the check reads the thread's root",
    "packages/daemon/internal/claudebridge/native_writes.go:664-670: F's line names its message, so at its bound the bridge answers it transcript_unread",
  ],
};

/**
 * Coded-gone and Inbox-thread: a fresh session's transcript is unreadable before its first Send,
 * so the bridge's first read of it fails, and each Send waits in the bridge's queue until its
 * 30 s bound, where the bridge answers it transcript_unread without ever handing it over; its
 * client posts the cannot-be-told reply with that reason code. The Inbox lists an agent thread
 * only for a root that no session took as its turn, and only once the session replied in it. So
 * M0, the root, is a message an agent sends for the person under the person's own token: its
 * author carries that act, so the session's accept is refused and M0 stays the session's card.
 * M0 then gets the session's reply, posted as an agent's reply is, and F, the person's Send, goes
 * in M0's thread. F's live row, card and the thread show F's not-yet-known outcome and text, the
 * thread the lines the row shows. Then the session is killed whole: Dispatch's gone-deadline pass
 * still reaches F, whose handoff was never recorded, and expires it, keeping its reply's reason,
 * and F's row, card and Inbox thread keep the reply's text above the expiry, never "Not
 * delivered", with no Retry, also after a reload. (A Send handed over has its handoff recorded,
 * and the pass keeps such a Send unexpired: an undecided Send's coded reply past the deadline is
 * gone-replied's.)
 */
export async function codedGone(ctx: RowContext): Promise<void> {
  ctx.facts.agentRoot = AGENT_ROOT_TRACE;
  ctx.record.emit({
    kind: "arrangement",
    row: ctx.row,
    pin: ctx.pin,
    clause:
      "Inbox-thread's root M0 is a message an agent sends for the person: the session never accepts it as its turn, so the Inbox lists its thread",
    trace: AGENT_ROOT_TRACE,
  });
  const session = await ctx.session();
  const view = await ctx.view(session);
  await waitFor(
    "Claude Code to write the session's transcript",
    () => session.transcriptPath,
    60_000
  );
  const readable = session.unreadableTranscript();
  try {
    // Dispatch's read of a message answers its whole thread, the root as `message`, so F, a
    // message in M0's thread, is found among the thread's entries by its own id.
    const attemptOf = async (id: string): Promise<Delivery | undefined> => {
      const answer = await fetch(`${ctx.stack.dispatch}/api/v1/messages/${id}`, {
        headers: { "X-Dispatch-User": PERSON },
        signal: AbortSignal.timeout(10_000),
      });
      if (!answer.ok) throw new Error(`Dispatch answered ${answer.status} to the read of ${id}`);
      const thread: unknown = await answer.json();
      const replies = field(thread, "replies");
      const entry = [field(thread, "message"), ...(Array.isArray(replies) ? replies : [])].find(
        (each) => field(each, "id") === id
      );
      const deliveries = field(entry, "deliveries");
      return Array.isArray(deliveries) ? (deliveries.at(-1) as Delivery | undefined) : undefined;
    };
    const coded = (message: string) =>
      waitFor(
        "Dispatch to store the Send's cannot-be-told reply",
        async () => {
          const attempt = await attemptOf(message);
          return attempt?.reply_reason === "transcript_unread" ? attempt : undefined;
        },
        90_000,
        500
      ).catch(() => undefined);
    const minted = await fetch(`${ctx.stack.dispatch}/api/v1/me/agent-tokens`, {
      method: "POST",
      headers: { "X-Dispatch-User": PERSON, "content-type": "application/json" },
      body: JSON.stringify({ name: token("coded-gone-agent") }),
      signal: AbortSignal.timeout(10_000),
    });
    const personal = field(await minted.json().catch(() => undefined), "token");
    const sentM0 = await fetch(`${ctx.stack.dispatch}/api/v1/agents/${session.id}/messages`, {
      method: "POST",
      headers: { authorization: `Bearer ${String(personal)}`, "content-type": "application/json" },
      body: JSON.stringify({
        body: `Coded-gone row M0, which an agent sends for the person: reply with ${token("M0")}.`,
        delivery: "aside",
      }),
      signal: AbortSignal.timeout(30_000),
    });
    const storedM0: unknown = await sentM0.json().catch(() => undefined);
    const storedId = field(storedM0, "id");
    check(
      minted.ok &&
        sentM0.ok &&
        typeof storedId === "string" &&
        field(field(storedM0, "author"), "kind") === "user" &&
        field(field(storedM0, "author"), "act") !== undefined,
      "M0, sent under the person's own agent token, is stored as the person's message with that token's act",
      { mintStatus: minted.status, sendStatus: sentM0.status, stored: storedM0 }
    );
    const m0 = String(storedId);
    const acceptRoute = new RegExp(`^/api/v1/messages/${m0}/deliveries/\\d+/accept$`);
    const accept = await waitFor(
      "the session's accept of M0",
      () =>
        proxyOf(session).exchanges.find(
          (exchange) =>
            exchange.method === "POST" &&
            acceptRoute.test(exchange.path) &&
            exchange.status !== undefined
        ),
      60_000,
      500
    ).catch(() => undefined);
    const attemptM0 = await attemptOf(m0);
    const replied = await fetch(`${ctx.stack.dispatch}/api/v1/messages/${m0}/reply`, {
      method: "POST",
      headers: {
        authorization: `Bearer ${readFileSync(ctx.stack.agentTokenFile, "utf8").trim()}`,
        "content-type": "application/json",
      },
      body: JSON.stringify({
        actor: { kind: "session", id: session.id },
        attempt: attemptM0?.attempt ?? 1,
        body: "Served rows: the session's reply to M0.",
      }),
      signal: AbortSignal.timeout(10_000),
    });
    const factsM0 = { id: m0, accept, attempt: attemptM0, replyStatus: replied.status };
    ctx.facts.m0 = factsM0;
    check(
      accept?.status === 409 &&
        accept.code === "ACCEPT_WRITTEN_BY_AGENT" &&
        attemptM0 !== undefined &&
        attemptM0.accepted_as == null &&
        replied.ok,
      "M0 stays the session's card, never its turn: its accept is refused ACCEPT_WRITTEN_BY_AGENT and Dispatch holds no acceptance of it; the session's reply then gives the person's Inbox its thread",
      { ...factsM0, reply: await replied.text() }
    );
    const f = token("F");
    const posted = await fetch(`${ctx.stack.dispatch}/api/v1/agents/${session.id}/messages`, {
      method: "POST",
      headers: { "X-Dispatch-User": PERSON, "content-type": "application/json" },
      body: JSON.stringify({
        body: `Coded-gone row F, in M0's thread: reply with ${f}.`,
        delivery: "steer",
        in_reply_to: m0,
      }),
      signal: AbortSignal.timeout(30_000),
    });
    const sent = { id: String(field(await posted.json(), "id")), postedAt: Date.now() };
    const codedF = await coded(sent.id);
    const handed = handovers(session, sent.id);
    ctx.facts.sent = sent;
    ctx.facts.coded = codedF;
    ctx.facts.handovers = handed;
    check(
      codedF !== undefined && codedF.handed_over_at == null && handed.length === 0,
      "F, queued before any read of the transcript succeeded, gets the cannot-be-told reply with its reason code and is never handed over",
      { attempt: codedF ?? (await attemptOf(sent.id)), handed }
    );
    const row = await view
      .until(
        "F's row to show the cannot-be-told text",
        async () => {
          const shown = await view.rowOf(sent.id);
          return shown?.text.includes(NOT_YET_KNOWN) ? shown : undefined;
        },
        30_000
      )
      .catch(() => view.rowOf(sent.id));
    const card = await openCard(ctx, session, sent.id);
    const cardBefore = await readUntil(card, (shown) => shown.text.includes(NOT_YET_KNOWN), 30_000);
    const thread = await openInboxThread(ctx, m0);
    const threadBefore = await readUntil(
      thread,
      (shown) => shown.text.includes(NOT_YET_KNOWN),
      30_000
    );
    await view.shot("coded");
    await card.shot("coded-card");
    await thread.shot("coded-thread");
    ctx.facts.before = { row, card: cardBefore, thread: threadBefore };
    const keepsReply = (shown: { text: string; controls: string[] } | undefined) =>
      shown?.text.includes(NOT_YET_KNOWN) === true &&
      !shown.text.includes("Not delivered") &&
      !shown.text.includes("Failed:") &&
      !offersResend(shown.controls);
    check(
      keepsReply(row) && keepsReply(cardBefore),
      "F's live row and card show the cannot-be-told reply, with no Failed: headline and no Retry",
      ctx.facts.before
    );
    check(
      row !== undefined &&
        threadBefore !== undefined &&
        CODED_LINES.filter((line) => threadBefore.text.includes(line)).join("\n") ===
          CODED_LINES.filter((line) => row.text.includes(line)).join("\n") &&
        threadBefore.text.includes(NOT_YET_KNOWN) &&
        !threadBefore.text.includes("Failed:"),
      "Inbox-thread: F's Inbox thread shows the not-yet-known outcome and text that its live row shows",
      { row: row?.text, thread: threadBefore?.text }
    );
    await session.crash();
    const killedAt = Date.now();
    const horizonMs = Number(ctx.stack.goneHorizon.replace(/s$/, "")) * 1000;
    const expired = await waitFor(
      "Dispatch's gone deadline to expire F",
      async () => {
        const attempt = await attemptOf(sent.id);
        return attempt?.write_receipt_expired_at ? attempt : undefined;
      },
      horizonMs * 2 + 90_000,
      1000
    ).catch(() => undefined);
    ctx.facts.killedAt = killedAt;
    ctx.facts.expired = expired;
    check(
      expired !== undefined && expired.reply_reason === "transcript_unread",
      "Coded-gone: Dispatch's gone-deadline pass still reaches F after its coded reply: past the deadline it holds F's write_receipt_expired_at, with the reply's reason kept",
      expired ?? (await attemptOf(sent.id))
    );
    // The open pages read the expiry's receipt event; each surface is then read again as loaded.
    await sleep(10_000);
    const cardPast = await card.read();
    await view.reload();
    const rowPast = await view
      .until(
        "F's row to show its delivery lines after the reload",
        async () => {
          const shown = await view.rowOf(sent.id);
          return shown?.text.includes(NOT_YET_KNOWN) || shown?.text.includes("Not delivered")
            ? shown
            : undefined;
        },
        30_000
      )
      .catch(() => view.rowOf(sent.id));
    await thread.reload();
    const threadPast = await readUntil(
      thread,
      (shown) => shown.text.includes(NOT_YET_KNOWN) || shown.text.includes("Not delivered"),
      30_000
    );
    await view.shot("coded-past-deadline");
    await thread.shot("coded-thread-past-deadline");
    let cardReloaded: ShownSend | string | undefined;
    try {
      await card.reload();
      cardReloaded = await readUntil(
        card,
        (shown) => shown.text.includes(NOT_YET_KNOWN) || shown.text.includes("Not delivered"),
        20_000
      );
    } catch (error) {
      cardReloaded = `the Agents page shows the gone session's row no more: ${String(error).split("\n")[0]}`;
    }
    ctx.facts.past = { row: rowPast, card: cardPast, cardReloaded, thread: threadPast };
    check(
      keepsReply(rowPast),
      "Coded-gone: past the deadline F's live row, reloaded, keeps the reply's text above the expiry: never Not delivered, no Failed: headline, no Retry",
      rowPast
    );
    // The Agents page draws only live sessions' rows, so past the gone horizon F's card may be
    // drawn nowhere; where it is still drawn, it must rank the reply as the row does.
    check(
      [cardPast, cardReloaded].every(
        (shown) => shown === undefined || typeof shown === "string" || keepsReply(shown)
      ),
      "Coded-gone: past the deadline F's card, where the Agents page still draws it, keeps the reply's text above the expiry",
      { cardPast, cardReloaded }
    );
    check(
      threadPast?.text.includes(NOT_YET_KNOWN) === true &&
        !threadPast.text.includes("Not delivered") &&
        !threadPast.text.includes("Failed:"),
      "Inbox-thread: past the deadline F's Inbox thread, reloaded, still shows the not-yet-known outcome and text",
      threadPast
    );
  } finally {
    readable();
  }
}

/**
 * Coded-written's card, Coded-reply's card, Reply-gone's replacement and M3's host refusal:
 * Claude Code is frozen with its transcript unreadable, and W, then R, are handed over: each is
 * undecided at its bound, goes past at its pass bound, and gets the cannot-be-told reply with
 * its reason code, keeping its undecided_input hold. The session's own prompt hook is set to block
 * R. Then the transcript is readable and Claude Code continues: W runs, and the bridge's settled
 * line has its client post W's written receipt, which Dispatch records over the coded reply; R is
 * blocked by the hook at its own turn's start, which the bridge's later read decides not taken,
 * and its client posts its error reply with no reason code, a host refusal, which Dispatch
 * settles failed with the hold cleared. Within 30 s W's card and row read delivered and R's card
 * shows the refusal reply, with no Retry and no other mode, so a new Send from the composer is the
 * way on, also after a reload; the session line drops the holds.
 */
export async function codedLaterOutcome(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored({ promptHook: true });
  const hook = promptHook(session);
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined = session.freeze();
  const [w, r] = [token("W"), token("R")];
  try {
    const sentW = await view.send(`Later-outcome row W, written later: reply with ${w}.`);
    const sentR = await view.send(`Later-outcome row R, refused later: reply with ${r}.`);
    const coded = await waitFor(
      "Dispatch to store W's and R's cannot-be-told replies",
      async () => {
        const both = [await ctx.dispatch.latest(sentW.id), await ctx.dispatch.latest(sentR.id)];
        return both.every((attempt) => attempt?.reply_reason === "transcript_unread")
          ? both
          : undefined;
      },
      150_000,
      1000
    ).catch(() => undefined);
    const cardW = await openCard(ctx, session, sentW.id);
    const cardR = await openCard(ctx, session, sentR.id);
    const before = {
      cardW: await readUntil(cardW, (shown) => shown.text.includes(NOT_YET_KNOWN), 30_000),
      cardR: await readUntil(cardR, (shown) => shown.text.includes(NOT_YET_KNOWN), 30_000),
      rowW: await view.rowOf(sentW.id),
      rowR: await view.rowOf(sentR.id),
    };
    await view.shot("coded");
    ctx.facts.sends = { w: sentW, r: sentR };
    ctx.facts.coded = coded;
    ctx.facts.before = before;
    check(
      coded?.every((attempt) => attempt?.held_reason === "undecided_input") === true,
      "W and R, undecided at their bounds, get the cannot-be-told reply with its reason code and keep their undecided_input holds",
      coded ?? [await ctx.dispatch.latest(sentW.id), await ctx.dispatch.latest(sentR.id)]
    );
    check(
      Object.values(before).every((shown) => shown?.text.includes(NOT_YET_KNOWN)),
      "W's and R's cards and rows show the cannot-be-told reply before their outcomes",
      before
    );
    hook.refuse(r);
    readable();
    session.thaw(claude);
    claude = undefined;
    const written = await waitFor(
      "W to read written",
      async () => {
        const attempt = await ctx.dispatch.latest(sentW.id);
        return attempt?.write_receipt === "written" ? attempt : undefined;
      },
      120_000,
      500
    ).catch(() => undefined);
    const writtenAt = Date.now();
    const shownW = await heldAt(async () => {
      const [card, row] = [await cardW.read(), await view.rowOf(sentW.id)];
      return (
        card?.text.includes(DELIVERED) === true &&
        !card.text.includes(NOT_YET_KNOWN) &&
        row !== undefined &&
        !row.text.includes(NOT_YET_KNOWN) &&
        !row.text.includes(UNDECIDED_LINE)
      );
    }, 45_000);
    const refused = await waitFor(
      "R to read failed with the refusal reply",
      async () => {
        const attempt = await ctx.dispatch.latest(sentR.id);
        return attempt?.state === "failed" && attempt.error === REFUSED_REPLY ? attempt : undefined;
      },
      120_000,
      500
    ).catch(() => undefined);
    const refusedAt = Date.now();
    const shownR = await heldAt(async () => {
      const [card, row] = [await cardR.read(), await view.rowOf(sentR.id)];
      return (
        card?.text.includes(`Failed: ${REFUSED_REPLY}`) === true &&
        !card.text.includes(NOT_YET_KNOWN) &&
        row?.text.includes(REFUSED_REPLY) === true &&
        !row.text.includes(NOT_YET_KNOWN)
      );
    }, 45_000);
    const shows = {
      w: shownW,
      r: shownR,
      line: await heldAt(async () => (await view.sessionLine()) === null, 45_000),
    };
    await view.shot("outcomes");
    await cardW.shot("written-card");
    await cardR.shot("refused-card");
    await cardW.reload();
    await cardR.reload();
    await view.reload();
    const reloaded = {
      cardW: await readUntil(cardW, (shown) => shown.text.includes(DELIVERED), 30_000),
      cardR: await readUntil(cardR, (shown) => shown.text.includes(REFUSED_REPLY), 30_000),
      rowW: await view
        .until("W's row after the reload", () => view.rowOf(sentW.id), 30_000)
        .catch(() => undefined),
      rowR: await view
        .until(
          "R's row to show its refusal after the reload",
          async () => {
            const shown = await view.rowOf(sentR.id);
            return shown?.text.includes(REFUSED_REPLY) ? shown : undefined;
          },
          30_000
        )
        .catch(() => view.rowOf(sentR.id)),
      line: await view.sessionLine(),
    };
    const hookRefusals = hook
      .runs()
      .filter((run) => run.event === "refused" && run.prompt.includes(r));
    ctx.facts.written = written;
    ctx.facts.writtenAt = writtenAt;
    ctx.facts.refused = refused;
    ctx.facts.refusedAt = refusedAt;
    ctx.facts.shows = shows;
    ctx.facts.reloaded = reloaded;
    ctx.facts.hookRefusals = hookRefusals;
    ctx.facts.modelRequestsOfR = ctx.provider.carrying(r).length;
    ctx.facts.bridgeLinesOfR = session.lines(new RegExp(sentR.id)).map((line) => line.line);
    check(
      written !== undefined && written.held_reason == null,
      "Coded-written: after the coded reply W's later written receipt is recorded, settling W and clearing its hold",
      written ?? (await ctx.dispatch.latest(sentW.id))
    );
    check(
      shows.w !== undefined && shows.w <= writtenAt + 30_000,
      "Coded-written and Reply-gone: within 30 s W's card reads delivered and its row drops the cannot-be-told text and the held line",
      { shownAt: shows.w, writtenAt, card: await cardW.read(), row: await view.rowOf(sentW.id) }
    );
    check(
      hookRefusals.length > 0 && ctx.provider.carrying(r).length === 0,
      "R is blocked by the prompt hook at its own turn's start and never reaches the model",
      { hookRefusals, modelRequests: ctx.provider.carrying(r).length }
    );
    check(
      refused !== undefined &&
        refused.held_reason == null &&
        refused.reply_reason == null &&
        refused.withdrawn_at == null,
      "M3 and Coded-reply: the host's refusal after the coded reply settles R failed with the refusal reply, clearing its hold and reason code",
      refused ?? (await ctx.dispatch.latest(sentR.id))
    );
    check(
      shows.r !== undefined && shows.r <= refusedAt + 30_000,
      "Coded-reply and Reply-gone: within 30 s R's card shows the refusal reply in place of the cannot-be-told text, and its row the reply",
      { shownAt: shows.r, refusedAt, card: await cardR.read(), row: await view.rowOf(sentR.id) }
    );
    check(
      !offersResend((await cardR.read())?.controls) &&
        !offersResend((await view.rowOf(sentR.id))?.controls),
      "Coded-reply: R's refusal reply offers no Retry and no other mode, so its words point to a new Send from the composer",
      { card: await cardR.read(), row: await view.rowOf(sentR.id) }
    );
    check(
      shows.line !== undefined && shows.line <= Math.max(writtenAt, refusedAt) + 30_000,
      "M3: the session line drops the holds within 30 s of the outcome that ends the last",
      { shownAt: shows.line, line: await view.sessionLine() }
    );
    check(
      reloaded.cardW?.text.includes(DELIVERED) === true &&
        !reloaded.cardW.text.includes(NOT_YET_KNOWN) &&
        reloaded.cardR?.text.includes(`Failed: ${REFUSED_REPLY}`) === true &&
        !reloaded.cardR.text.includes(NOT_YET_KNOWN) &&
        !offersResend(reloaded.cardR.controls) &&
        reloaded.rowW !== undefined &&
        !reloaded.rowW.text.includes(NOT_YET_KNOWN) &&
        reloaded.rowR?.text.includes(REFUSED_REPLY) === true &&
        reloaded.line === null,
      "a reload keeps W delivered and R refused, neither with the cannot-be-told text, R with no Retry, and no session line",
      reloaded
    );
  } finally {
    if (claude) session.thaw(claude);
    try {
      readable();
    } catch {}
  }
}

const WATCHED = 65;

/** The attempt keys of the watched Sends claude-envoy's saved turn state names (`late_writes` of
 *  `turns/<session>.json` below its data directory), or undefined where it saved none. */
function savedWatches(session: Session): string[] | undefined {
  const name = `${encodeURIComponent(session.id)}.json`;
  const find = (directory: string, depth: number): string | undefined => {
    let entries: Dirent[];
    try {
      entries = readdirSync(directory, { withFileTypes: true });
    } catch {
      return undefined;
    }
    for (const entry of entries) {
      const path = join(directory, entry.name);
      if (entry.isFile() && entry.name === name && basename(directory) === "turns") return path;
      if (entry.isDirectory() && depth > 0) {
        const found = find(path, depth - 1);
        if (found) return found;
      }
    }
    return undefined;
  };
  const file = find(session.pluginData, 3);
  if (!file) return undefined;
  try {
    const watches = field(JSON.parse(readFileSync(file, "utf8")), "late_writes");
    return Array.isArray(watches) ? watches.map((watch) => String(field(watch, "key"))) : [];
  } catch {
    return undefined;
  }
}

/**
 * Watch-65: Claude Code is frozen with its transcript unreadable, and 65 Sends go: each goes past
 * the one ahead at that one's 30 s bound, is undecided at its own, and gets the cannot-be-told
 * reply with its reason code, so claude-envoy watches all 65 at once, each named in its saved
 * state. Then the session's Dispatch proxy holds claude-envoy's write receipts, the transcript is
 * readable, Claude Code continues, and claude-envoy is killed at once and restarted, the receipts
 * the old server posted dropped, so every outcome comes after the restart: the restarted
 * claude-envoy posts each Send's written receipt once, the oldest's included, and no card keeps
 * the cannot-be-told text after its outcome. A Send whose take Claude Code's echo or a result
 * proves before a read finds its row gets the taken receipt of the bridge's taken line first,
 * once, which its written receipt replaces.
 */
export async function watch65(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined = session.freeze();
  const sends: { label: string; token: string; sent: SentMessage }[] = [];
  let restart: PluginRestart | undefined;
  try {
    for (let i = 1; i <= WATCHED; i++) {
      const t = token(`W${i}`);
      sends.push({
        label: `W${i}`,
        token: t,
        sent: await view.send(`Watch row W${i}: reply with ${t}.`),
      });
    }
    ctx.facts.sends = sends.map(({ label, sent }) => ({ label, ...sent }));
    const coded = await waitFor(
      `Dispatch to store each of the ${WATCHED} Sends' cannot-be-told replies`,
      async () => {
        const attempts = await attemptsOf(ctx, sends);
        return attempts.every((attempt) => attempt?.reply_reason === "transcript_unread")
          ? attempts
          : undefined;
      },
      WATCHED * 30_000 + 300_000,
      10_000
    ).catch(() => undefined);
    const attempts = coded ?? (await attemptsOf(ctx, sends));
    const keys = savedWatches(session);
    const unwatched = sends
      .filter(({ sent }) => !(keys ?? []).some((key) => key.includes(sent.id)))
      .map(({ label }) => label);
    await view.shot("all-coded");
    ctx.facts.codedAt = Date.now();
    ctx.facts.savedWatches = keys?.length;
    ctx.facts.unwatched = unwatched;
    check(
      coded !== undefined,
      `each of the ${WATCHED} Sends, undecided at its bound while Claude Code is frozen, gets the cannot-be-told reply with its reason code`,
      {
        notCoded: sends
          .filter((_, i) => attempts[i]?.reply_reason !== "transcript_unread")
          .map(({ label }) => label),
      }
    );
    check(
      attempts.every((attempt) => attempt?.write_receipt !== "written"),
      "no Send is decided while Claude Code is frozen",
      attempts
    );
    check(
      keys !== undefined && unwatched.length === 0,
      `claude-envoy watches all ${WATCHED} Sends at once: its saved state names each, the oldest among them`,
      { savedWatches: keys?.length, unwatched }
    );
    const hold = holdWriteReceipts(
      session,
      sends.map(({ sent }) => sent.id)
    );
    readable();
    session.thaw(claude);
    claude = undefined;
    restart = await restartDroppingReceipts(ctx, session, hold);
  } finally {
    if (claude) session.thaw(claude);
    try {
      readable();
    } catch {}
  }
  const written = await waitFor(
    `each of the ${WATCHED} Sends to read written`,
    async () => {
      const attempts = await attemptsOf(ctx, sends);
      return attempts.every((attempt) => attempt?.write_receipt === "written")
        ? attempts
        : undefined;
    },
    900_000,
    5_000
  ).catch(() => undefined);
  const final = written ?? (await attemptsOf(ctx, sends));
  const posts = writeReceiptPosts(session);
  const oldest = sends[0] as (typeof sends)[number];
  const card = await openCard(ctx, session, oldest.sent.id);
  await readUntil(card, (shown) => shown.text.includes(DELIVERED), 30_000);
  const cards = await cardTexts(
    card.page,
    sends.map(({ sent }) => sent.id)
  );
  await card.shot("cards");
  // The Agents page reads a session's 50 conversations that moved last, and no older page
  // (packages/envoy/internal/dispatch/api/messages.go:1359-1371), so the oldest Sends of 65 have
  // no card a person reaches; Dispatch's written receipt, which a card draws from, stands for
  // them, and the card's ranking of it is TargetedMessageCard.reply-first.test.tsx:477's.
  const undrawn = sends.filter(({ sent }) => cards[sent.id] === undefined);
  const undrawnAreOldest = sends
    .slice(0, undrawn.length)
    .every(({ sent }) => cards[sent.id] === undefined);
  const keptText = sends
    .filter(
      ({ sent }) =>
        cards[sent.id] !== undefined &&
        (!cards[sent.id]?.includes(DELIVERED) || cards[sent.id]?.includes(NOT_YET_KNOWN))
    )
    .map(({ label, sent }) => ({ label, card: cards[sent.id] }));
  ctx.facts.undrawn = undrawn.map(({ label }) => label);
  const liveRows = (
    await Promise.all(
      sends.map(async ({ label, sent }) => ({ label, text: (await view.rowOf(sent.id))?.text }))
    )
  ).filter((row) => row.text !== undefined);
  await view.shot("live-rows");
  const liveKept = liveRows.filter(
    (row) =>
      !row.text?.includes("Delivered to the session's conversation.") ||
      row.text.includes(NOT_YET_KNOWN)
  );
  ctx.facts.liveView = {
    drawn: liveRows.map(({ label }) => label),
    offersEarlierTurns:
      (await view.page.getByRole("button", { name: "Load earlier turns" }).count()) > 0,
    kept: liveKept,
  };
  const offRow = sends
    .filter(({ sent }) => takenOffRow(session, sent.id))
    .map(({ label }) => label);
  const notOnce = sends
    .map(({ label, sent }) => ({ label, posts: posts.get(sent.id) ?? [] }))
    .filter(
      (sent) => !postedEachOutcomeOnceBy(sent.posts, restart?.fresh, offRow.includes(sent.label))
    );
  ctx.facts.restart = restart;
  ctx.facts.written = final.map((attempt, i) => ({
    label: sends[i]?.label,
    writeReceipt: attempt?.write_receipt,
    writtenAt: attempt?.written_at,
  }));
  ctx.facts.takenOffRow = offRow;
  ctx.facts.notOnce = notOnce;
  ctx.facts.keptText = keptText;
  check(
    final[0]?.write_receipt === "written",
    "Watch-65: the oldest Send, W1, reads written after the restart",
    final[0]
  );
  check(
    written !== undefined,
    `Watch-65: Dispatch reads each of the ${WATCHED} Sends written`,
    ctx.facts.written
  );
  check(
    notOnce.length === 0,
    "Watch-65: the restarted claude-envoy posts every outcome once: one written receipt for each Send, the oldest's included, after at most one taken receipt where its echo or a result proved its take",
    { notOnce, fresh: restart?.fresh, takenOffRow: offRow }
  );
  check(
    undrawnAreOldest && undrawn.length < sends.length,
    "Watch-65: the Sends with no card on the Agents page are the oldest ones, outside the window of 50 conversations the page reads",
    { undrawn: ctx.facts.undrawn }
  );
  check(
    keptText.length === 0,
    "Watch-65: no card keeps the cannot-be-told text after its outcome: each card the Agents page draws reads delivered",
    { keptText, undrawn: ctx.facts.undrawn }
  );
  check(
    liveRows.length > 0 && liveKept.length === 0,
    "Watch-65: each Send's row the live view draws reads delivered, with no cannot-be-told text",
    ctx.facts.liveView
  );
}

/** The Sends of `sends`, whose lines have the row ids `uuids`, that Claude Code wrote only into a
 *  later user row's mergedSendUuids, with that row. */
function foldedSends<T>(
  session: Session,
  sends: T[],
  uuids: string[]
): { send: T; uuid: string; row: Record<string, unknown> }[] {
  const rows = session.transcript().filter((row) => row.type === "user");
  return sends.flatMap((send, i) => {
    const uuid = uuids[i] as string;
    if (rows.some((row) => row.uuid === uuid)) return [];
    const row = rows.find(
      (candidate) =>
        Array.isArray(candidate.mergedSendUuids) && candidate.mergedSendUuids.includes(uuid)
    );
    return row ? [{ send, uuid, row }] : [];
  });
}

/**
 * Merged-row: Claude Code is frozen with its transcript unreadable, and F, G and H go: G goes past
 * F at F's 30 s bound and H past G at G's, so all three wait on Claude Code's stdin, F and G
 * answered with the cannot-be-told reply. The session's Dispatch proxy holds claude-envoy's
 * write receipts of the three, the transcript is readable, and Claude Code continues: it runs F,
 * and takes the inputs queued behind it in one later turn whose user row names the earlier ones
 * in mergedSendUuids. Once the bridge holds the take of each Send that row names, read from that
 * row, claude-envoy is killed and restarted, and the receipts the old server posted are dropped.
 * The restarted claude-envoy posts each such Send's written receipt once; the Send is handed
 * over once, and its card reads delivered.
 */
export async function mergedRow(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined = session.freeze();
  const sends: { label: string; token: string; sent: SentMessage }[] = [];
  let uuids: string[] = [];
  let restart: PluginRestart | undefined;
  try {
    for (const label of ["F", "G", "H"]) {
      const t = token(label);
      sends.push({
        label,
        token: t,
        sent: await view.send(`Merged row ${label}: reply with ${t}.`),
      });
    }
    uuids = await waitFor(
      "the bridge to hand F, G and H over to the frozen Claude Code",
      () => {
        const found = sends.map(({ sent }) => handovers(session, sent.id)[0]?.uuid);
        return found.every((uuid) => typeof uuid === "string") ? (found as string[]) : undefined;
      },
      150_000,
      500
    );
    await waitFor(
      "Dispatch to store F's and G's cannot-be-told replies",
      async () =>
        (await attemptsOf(ctx, sends.slice(0, 2))).every(
          (attempt) => attempt?.reply_reason === "transcript_unread"
        ),
      30_000,
      500
    ).catch(() => {});
    const hold = holdWriteReceipts(
      session,
      sends.map(({ sent }) => sent.id)
    );
    readable();
    session.thaw(claude);
    claude = undefined;
    const takenFromFold = await waitFor(
      "a fold's row and the bridge's take of each Send it names",
      () => {
        const folded = foldedSends(session, sends, uuids);
        const takes = session.journalFile().filter((record) => record.kind === "take");
        return (
          folded.length > 0 && folded.every(({ uuid }) => takes.some((take) => take.uuid === uuid))
        );
      },
      180_000,
      100
    ).catch(() => false);
    if (takenFromFold) restart = await restartDroppingReceipts(ctx, session, hold);
    else hold.end();
  } finally {
    if (claude) session.thaw(claude);
    try {
      readable();
    } catch {}
  }
  const folded = foldedSends(session, sends, uuids);
  ctx.facts.sends = sends.map(({ label, sent }, i) => ({ label, ...sent, uuid: uuids[i] }));
  ctx.facts.folded = folded.map(({ send, uuid, row }) => ({
    label: send.label,
    uuid,
    row: { uuid: row.uuid, mergedSendUuids: row.mergedSendUuids },
  }));
  ctx.facts.restart = restart;
  check(
    folded.length > 0,
    "Claude Code takes an earlier Send into a later user row that names it only in mergedSendUuids",
    {
      rows: session
        .transcript()
        .filter((row) => row.type === "user" || row.type === "queue-operation")
        .map((row) => ({
          type: row.type,
          uuid: row.uuid,
          operation: row.operation,
          mergedSendUuids: row.mergedSendUuids,
        })),
    }
  );
  check(
    folded.every(({ uuid }) =>
      session.journalFile().some((record) => record.kind === "take" && record.uuid === uuid)
    ),
    "the bridge counts each Send that row names written: its journal holds the Send's take",
    ctx.facts.folded
  );
  check(
    restart !== undefined,
    "claude-envoy is killed and restarted after the bridge's take of each folded Send",
    {}
  );
  const ids = folded.map(({ send }) => send.sent.id);
  const written = await waitFor(
    "each folded Send to read written",
    async () => {
      const attempts = await Promise.all(ids.map((id) => ctx.dispatch.latest(id)));
      return attempts.every((attempt) => attempt?.write_receipt === "written")
        ? attempts
        : undefined;
    },
    120_000,
    500
  ).catch(() => undefined);
  const posted = writeReceiptPosts(session);
  const posts = Object.fromEntries(ids.map((id) => [id, posted.get(id) ?? []]));
  const handed = Object.fromEntries(ids.map((id) => [id, handovers(session, id).length]));
  const first = folded[0]?.send.sent.id as string;
  const card = await openCard(ctx, session, first);
  const shown = await readUntil(card, (each) => each.text.includes(DELIVERED), 30_000);
  await card.shot("folded-card");
  ctx.facts.written = written;
  ctx.facts.posts = posts;
  ctx.facts.handed = handed;
  ctx.facts.card = shown;
  check(
    written !== undefined,
    "Merged-row: Dispatch reads each folded Send written",
    await Promise.all(ids.map((id) => ctx.dispatch.latest(id)))
  );
  check(
    ids.every((id) =>
      postedEachOutcomeOnceBy(posts[id] ?? [], restart?.fresh, takenOffRow(session, id))
    ),
    "Merged-row: the restarted claude-envoy posts each folded Send's written receipt once",
    { posts, fresh: restart?.fresh }
  );
  check(
    ids.every((id) => handed[id] === 1),
    "each folded Send is handed over once, never again",
    handed
  );
  check(
    shown?.text.includes(DELIVERED) === true && !shown.text.includes(NOT_YET_KNOWN),
    "the folded Send's card reads delivered, without the cannot-be-told text",
    shown
  );
}

/** A held report the bridge sends. */
interface Wanted {
  name: string;
  is: (report: HeldReport) => boolean;
}

function attemptReport(message: string, reason: string | undefined): Wanted {
  return {
    name: reason ? `the ${reason} hold of ${message}` : `the clear of ${message}`,
    is: (report) =>
      report.path.includes(`/messages/${message}/deliveries/`) &&
      report.report.held === (reason !== undefined) &&
      (reason === undefined || report.report.reason === reason),
  };
}

function countReport(count: number): Wanted {
  return {
    name: `the session's count ${count}`,
    is: (report) => report.path.includes("/agents/") && report.report.count === count,
  };
}

/** The session's held reports `rule` answered with `outcome`, once each of `wanted` is among
 *  them, or as they stand after `capMs`. */
async function reportsOf(
  session: Session,
  rule: DispatchRule,
  outcome: HeldReport["outcome"],
  wanted: Wanted[],
  capMs: number
): Promise<HeldReport[]> {
  const of = () =>
    heldReports(session).filter(
      (report) => report.rule === rule.name && report.outcome === outcome
    );
  return waitFor(
    `${wanted.map(({ name }) => name).join(", ")} to be ${outcome}`,
    () => {
      const found = of();
      return wanted.every(({ is }) => found.some(is)) ? found : undefined;
    },
    capMs,
    100
  ).catch(() => of());
}

/** Whether each of `wanted` is among `reports`. */
function each(reports: HeldReport[], wanted: Wanted[]): boolean {
  return wanted.every(({ is }) => reports.some(is));
}

/** The session's held reports Dispatch took after `since`, once each of `wanted` is among them,
 *  or as they stand after `capMs`. */
async function takenAfter(
  session: Session,
  since: number,
  wanted: Wanted[],
  capMs: number
): Promise<HeldReport[]> {
  const of = () =>
    heldReports(session).filter(
      (report) =>
        report.at >= since &&
        report.outcome === "forwarded" &&
        (report.status ?? 0) >= 200 &&
        (report.status ?? 0) < 300
    );
  return waitFor(
    `Dispatch to take ${wanted.map(({ name }) => name).join(", ")} again`,
    () => (each(of(), wanted) ? of() : undefined),
    capMs,
    100
  ).catch(() => of());
}

/** A held report as the run's record keeps it. */
function brief(report: HeldReport) {
  return {
    seq: report.seq,
    at: report.at,
    path: report.path,
    caller: report.caller.role,
    outcome: report.outcome,
    status: report.status,
    report: report.report,
  };
}

/**
 * Resend, on a session whose store is down at its bridge's start, with a turn of the daemon's
 * running whose answer the stand-in holds. Three outages of Dispatch for the bridge's held
 * reports, each refusing them (503) until the first of each kind is refused, then dropping them
 * unanswered until each has been sent again, then over:
 * (1) a person's Send S is refused unrecorded: its record_unsaved hold and the session's count 1;
 *     within 30 s of the recovery S's live row and card show its held line and the session line
 *     counts it.
 * (2) a second Send S2: its hold and the count 2; a Stop while those are dropped answers within
 *     its 4 s bound, naming S and S2; the count 0 that follows is dropped too; within 30 s of the
 *     recovery the session line is gone and S's row and card drop the held line.
 * (3) a third Send S3, held as S was with Dispatch up; then the store returns and S3 is taken: the
 *     clear of S3's hold and the count 0; within 30 s of the recovery S3's row and card drop the
 *     held line and the session line is gone.
 */
export async function heldResend(ctx: RowContext): Promise<void> {
  const { session, view } = await storeDownAtStart(ctx);
  const p = token("P");
  ctx.provider.plan(p, { kind: "hold" });
  session.rpc({
    type: "prompt",
    id: `served-rows-${p}`,
    message: `Resend row turn: reply with ${p}.`,
  });
  await waitFor("the stand-in to hold the turn's answer", () => ctx.provider.holding(p), 90_000);
  await view.until("the view to offer Stop", () => view.stopOffered(), 30_000);
  const outages: Record<string, unknown> = {};
  ctx.facts.outages = outages;
  const outage = async <T>(
    name: string,
    refusing: DispatchRule,
    wanted: Wanted[],
    capMs: number,
    whileDropped?: { act: () => Promise<T>; wanted: Wanted[] }
  ): Promise<{ recoveredAt: number; acted: T | undefined }> => {
    const refused = await reportsOf(session, refusing, "refused", wanted, capMs);
    refusing.end();
    const dropping = dispatchFault(session, "held", { kind: "drop" });
    const droppedAt = Date.now();
    let dropped = await reportsOf(session, dropping, "dropped", wanted, 45_000);
    let acted: T | undefined;
    if (whileDropped && each(dropped, wanted)) {
      acted = await whileDropped.act();
      dropped = await reportsOf(session, dropping, "dropped", whileDropped.wanted, 45_000);
    }
    dropping.end();
    const recoveredAt = Date.now();
    // A newer state replaces the report its chain has not got taken yet, so after the act only
    // the act's newer state is owed to Dispatch on that chain.
    const newest = whileDropped?.wanted ?? wanted;
    const again = await takenAfter(session, recoveredAt, newest, 45_000);
    outages[name] = {
      refused: refused.map(brief),
      droppedAt,
      dropped: dropped.map(brief),
      recoveredAt,
      takenAgain: again.map(brief),
    };
    check(
      each(refused, wanted),
      `Resend (${name}): Dispatch refuses ${wanted.map(({ name: report }) => report).join(" and ")}`,
      outages[name]
    );
    check(
      each(dropped, wanted),
      `Resend (${name}): the bridge sends each refused report again while Dispatch cannot be reached`,
      outages[name]
    );
    if (whileDropped)
      check(
        each(dropped, whileDropped.wanted),
        `Resend (${name}): the newer state after the act, ${whileDropped.wanted.map(({ name: report }) => report).join(" and ")}, is sent while Dispatch cannot be reached`,
        outages[name]
      );
    check(
      each(again, newest),
      `Resend (${name}): once Dispatch recovers the bridge sends the newest state again and Dispatch takes it`,
      outages[name]
    );
    return { recoveredAt, acted };
  };

  const s = token("S");
  const first = dispatchFault(session, "held", { kind: "refuse" });
  const sentS = await view.send(`Resend row S: reply with ${s}.`);
  const cardS = await openCard(ctx, session, sentS.id);
  const one = await outage(
    "hold and count",
    first,
    [attemptReport(sentS.id, "record_unsaved"), countReport(1)],
    60_000
  );
  const shownOne = await heldAt(
    async () =>
      ((await view.rowOf(sentS.id))?.notices ?? []).some((n) => n.includes(RECORD_LINE)) &&
      ((await cardS.read())?.text ?? "").includes(RECORD_LINE) &&
      (await view.sessionLine()) === recordUnsavedLine(1),
    45_000
  );
  await view.shot("resend-held");
  ctx.facts.shownOne = { at: shownOne, recoveredAt: one.recoveredAt };
  check(
    shownOne !== undefined && shownOne <= one.recoveredAt + 30_000,
    `Resend: within 30 s of Dispatch's recovery S's row and card show its held line and the session line reads "${recordUnsavedLine(1)}"`,
    {
      shownAt: shownOne,
      recoveredAt: one.recoveredAt,
      row: await view.rowOf(sentS.id),
      card: await cardS.read(),
      line: await view.sessionLine(),
    }
  );

  const s2 = token("S2");
  const second = dispatchFault(session, "held", { kind: "refuse" });
  const sentS2 = await view.send(`Resend row S2: reply with ${s2}.`);
  const two = await outage(
    "a Stop during the outage",
    second,
    [attemptReport(sentS2.id, "record_unsaved"), countReport(2)],
    60_000,
    { act: () => view.stop(), wanted: [countReport(0)] }
  );
  const stop = two.acted;
  const withdrawn = field(stop?.body, "withdrawn");
  const named: unknown[] = Array.isArray(withdrawn) ? withdrawn : [];
  const shownTwo = await heldAt(
    async () =>
      (await view.sessionLine()) === null &&
      !((await view.rowOf(sentS.id))?.notices ?? []).some((n) => n.includes(RECORD_LINE)) &&
      !((await cardS.read())?.text ?? "").includes(RECORD_LINE),
    45_000
  );
  await view.shot("resend-stopped");
  ctx.provider.release(p);
  ctx.facts.stop = stop;
  ctx.facts.shownTwo = { at: shownTwo, recoveredAt: two.recoveredAt };
  check(
    stop !== undefined &&
      stop.status === 200 &&
      field(stop.body, "outcome") === "stopped" &&
      named.includes(sentS.id) &&
      named.includes(sentS2.id) &&
      stop.answeredAt - stop.pressedAt <= 4_000,
    "Resend: a Stop pressed while the bridge's held reports are being sent again answers stopped within its 4 s bound, naming S and S2",
    stop
  );
  check(
    shownTwo !== undefined && shownTwo <= two.recoveredAt + 30_000,
    "Resend: within 30 s of Dispatch's recovery the session line is gone and S's row and card drop its held line",
    {
      shownAt: shownTwo,
      recoveredAt: two.recoveredAt,
      line: await view.sessionLine(),
      row: await view.rowOf(sentS.id),
      card: await cardS.read(),
    }
  );

  const s3 = token("S3");
  const sentS3 = await view.send(`Resend row S3: reply with ${s3}.`);
  const cardS3 = await openCard(ctx, session, sentS3.id);
  await waitFor(
    "Dispatch to hold S3 record_unsaved and count it",
    async () =>
      (await ctx.dispatch.latest(sentS3.id))?.held_reason === "record_unsaved" &&
      Number((await ctx.dispatch.held(session.id)).count) === 1,
    60_000,
    500
  );
  const third = dispatchFault(session, "held", { kind: "refuse" });
  ctx.store.set("pass");
  const three = await outage(
    "clear and count",
    third,
    [attemptReport(sentS3.id, undefined), countReport(0)],
    180_000
  );
  const shownThree = await heldAt(
    async () =>
      (await view.sessionLine()) === null &&
      !((await view.rowOf(sentS3.id))?.notices ?? []).some((n) => n.includes(RECORD_LINE)) &&
      !((await cardS3.read())?.text ?? "").includes(RECORD_LINE),
    45_000
  );
  await view.shot("resend-cleared");
  ctx.facts.shownThree = { at: shownThree, recoveredAt: three.recoveredAt };
  check(
    shownThree !== undefined && shownThree <= three.recoveredAt + 30_000,
    "Resend: within 30 s of Dispatch's recovery S3's row and card drop its held line and the session line is gone",
    {
      shownAt: shownThree,
      recoveredAt: three.recoveredAt,
      line: await view.sessionLine(),
      row: await view.rowOf(sentS3.id),
      card: await cardS3.read(),
      held: await ctx.dispatch.held(session.id),
    }
  );
}

/** Every held report the Dispatch proxies of the rows that ran before this one on its pin
 *  recorded (`rows/<row>-<pin>/dispatch-<session>.jsonl`), by row. */
function earlierHeldReports(ctx: RowContext): Record<string, Record<string, unknown>[]> {
  const rows = join(ctx.stack.evidence, "rows");
  const found: Record<string, Record<string, unknown>[]> = {};
  for (const name of readdirSync(rows)) {
    const directory = join(rows, name);
    if (!name.endsWith(`-${ctx.pin}`) || directory === ctx.dir) continue;
    for (const file of readdirSync(directory)) {
      if (!file.startsWith("dispatch-") || !file.endsWith(".jsonl")) continue;
      const reports = jsonLines(join(directory, file)).filter(
        (event) =>
          event.kind === "exchange" &&
          event.method === "POST" &&
          HELD_REPORT_ROUTE.test(String(event.path))
      );
      found[name] = [...(found[name] ?? []), ...reports];
    }
  }
  return found;
}

/**
 * M4: only the bridge writes the held fields, traced to the process that sent each report, not
 * only to its token's subject. This row's own session holds an undecided F, with G behind it and
 * then past it, with Claude Code frozen and its transcript unreadable; then Claude Code continues
 * and both are written, so the bridge sends attempt holds, clears and session counts. Every held
 * report of that session reached Dispatch from the bridge's own process, as its Dispatch proxy
 * traced it; and so did every held report of each row that ran before this one on its pin, read
 * from those rows' proxy records.
 */
export async function heldWriter(ctx: RowContext): Promise<void> {
  const { session, view } = await ctx.anchored();
  const readable = session.unreadableTranscript();
  let claude: OwnedProcess | undefined = session.freeze();
  try {
    const [f, g] = [token("F"), token("G")];
    const sentF = await view.send(`Writer row F: reply with ${f}.`);
    const sentG = await view.send(`Writer row G: reply with ${g}.`);
    await waitFor(
      "Dispatch to hold F undecided and G, and count the session's holds",
      async () =>
        (await ctx.dispatch.latest(sentF.id))?.held_reason === "undecided_input" &&
        (await ctx.dispatch.latest(sentG.id))?.held_reason != null &&
        Number((await ctx.dispatch.held(session.id)).count) >= 1,
      75_000,
      500
    ).catch(() => {});
    await view.shot("held");
    readable();
    session.thaw(claude);
    claude = undefined;
    await waitFor(
      "F and G to be written and the session line to go",
      async () =>
        (await ctx.dispatch.latest(sentF.id))?.write_receipt === "written" &&
        (await ctx.dispatch.latest(sentG.id))?.write_receipt === "written" &&
        (await view.sessionLine()) === null,
      180_000,
      500
    ).catch(() => {});
  } finally {
    if (claude) session.thaw(claude);
    try {
      readable();
    } catch {}
  }
  const own = heldReports(session);
  const earlier = earlierHeldReports(ctx);
  const others = Object.entries(earlier).flatMap(([row, reports]) =>
    reports
      .filter((report) => field(field(report, "caller"), "role") !== "bridge")
      .map((report) => ({ row, report }))
  );
  ctx.facts.own = own.map(brief);
  ctx.facts.earlier = Object.fromEntries(
    Object.entries(earlier).map(([row, reports]) => [row, reports.length])
  );
  ctx.facts.notBridge = others;
  check(
    own.some((report) => report.path.includes("/deliveries/")) &&
      own.some((report) => report.path.includes("/agents/")),
    "this row's session sends attempt and session held reports through its Dispatch proxy",
    ctx.facts.own
  );
  check(
    own.every((report) => report.caller.role === "bridge"),
    "M4: every held report of this row's session reaches Dispatch from the bridge's own process",
    own.filter((report) => report.caller.role !== "bridge").map(brief)
  );
  check(
    others.length === 0,
    "M4: every held report of each earlier row on this pin reached Dispatch from that session's bridge",
    others
  );
}
