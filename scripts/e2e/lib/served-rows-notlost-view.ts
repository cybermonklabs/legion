// c-not-lost-local's served rows of what the person sees on the browser surface: row Stop-wait's
// browser part, where a Stop with no result by its bound gives a person's Send back and the live
// view draws it once, linked to its card, never withdrawn; and the given-up group's live-view part,
// where a Send or a card whose every offer Claude Code dropped for good shows the given-up text of
// the last drop, and a card the bridge holds back shows the cannot-tell text as its headline.
import { type Dirent, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";
import { createInboxNotifier } from "../../../packages/claude-envoy/src/legion-inbox";
import type { DispatchExchange, DispatchRule } from "./served-rows-dispatch-proxy";
import { UNDECIDED_LINE, WAITING_LINE } from "./served-rows-held";
import {
  controlClaude,
  handedLine,
  openCard,
  ownTurnAhead,
  type PluginRestart,
  type PromptHook,
  promptHook,
  proxyOf,
  queuedInClaude,
  restartPlugin,
  type SendSurface,
  type ShownSend,
} from "./served-rows-held-kit";
import type { RowContext } from "./served-rows-run";
import { NOT_YET_KNOWN } from "./served-rows-seams";
import type { Session } from "./served-rows-session";
import { check, field, PERSON, RowFailure, sleep, token, waitFor } from "./served-rows-stack";
import type { Delivery, LiveView, RowState, SentMessage } from "./served-rows-view";
import { alive, type OwnedProcess } from "./session-recovery-host";

type Rec = Record<string, unknown>;

/** The given-up texts of the spec's text table, by the lasting drop the last answer named
 *  (claude-envoy's GIVEN_UP_REPLIES). */
const GIVEN_UP_TEXT = {
  hook: "Claude Code did not run this message: a hook in the session blocked it. Send it again to run it.",
  prompt_check:
    "Claude Code did not run this message: it refused it before the turn began. Send it again to run it.",
} as const;
type Drop = keyof typeof GIVEN_UP_TEXT;

/** The bridge's words for each lasting drop of a line it answers not taken (decideNotTaken). */
const DROP_REASON: Record<Drop, string> = {
  hook: "a UserPromptSubmit hook blocked it at its turn's start",
  prompt_check: "a prompt_check result names it",
};

/** The words of a Send a Stop withdrew: Dispatch's "Not run" and the card's line, and every
 *  withdrawal reply, the bridge's late one and the plugin's alike. */
const WITHDRAWN = /Not run|withdrew/;

/** The card's headline of a Send whose write Dispatch holds. */
const DELIVERED = "Delivered to";

/** The bridge's unit rows of the Stop-wait claims no served arrangement reaches on 2.1.310 and
 *  2.1.311: Claude Code is frozen through the Stop's 4 s wait, so its claude-envoy server cannot be
 *  restarted to offer a second line of the Send then, and a line is saved behind an undecided input
 *  only for the instant between that input's undecided mark and its pass bound. */
const STOP_WAIT_UNIT_ROWS = [
  "TestALineOfASendAStopHoldsWaitsForTheStopsOutcome",
  "TestAStopsCardIntentDecidesNothingDuringItsWait",
  "TestARewriteDuringAStopsWaitKeepsTheSendItGivesBack",
];

// The prompt hook refuses a Send's prompt this many times, more than the offers up to its give-up.
const REFUSALS = 20;

// Three offers, the relay's waits between them, and the reply route's retries of about 30 s.
const GIVE_UP_MS = 150_000;

function literal(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function occurrences(text: string, part: string): number {
  return part === "" ? 0 : text.split(part).length - 1;
}

/**
 * Runs each part of a row on sessions of its own and keeps its facts under its name. A part that
 * fails ends only itself, so every part leaves its evidence; the row then fails on the first
 * part's failure.
 */
async function parts(
  ctx: RowContext,
  list: [string, (facts: Rec) => Promise<void>][]
): Promise<void> {
  const outcomes: Rec = {};
  ctx.facts.parts = outcomes;
  let first: unknown;
  for (const [name, run] of list) {
    const facts: Rec = {};
    ctx.facts[name] = facts;
    try {
      await run(facts);
      outcomes[name] = "pass";
    } catch (error) {
      first ??= error;
      outcomes[name] =
        error instanceof RowFailure
          ? `fail: ${error.assertion}`
          : `error: ${String(error).split("\n")[0]}`;
    }
    ctx.record.emit({
      kind: "row-part",
      row: ctx.row,
      pin: ctx.pin,
      part: name,
      outcome: outcomes[name],
    });
  }
  if (first !== undefined) throw first;
}

/** A person's Send of a row: its name in the row, its run token and the stored message. */
interface Sent {
  name: string;
  token: string;
  id: string;
  sent: SentMessage;
}

async function sendNamed(
  ctx: RowContext,
  view: LiveView,
  row: string,
  name: string
): Promise<Sent> {
  const t = token(name);
  const sent = await view.send(`${t}: ${row} ${name}.`);
  ctx.record.emit({ kind: "row-send", row: ctx.row, name, token: t, id: sent.id });
  return { name, token: t, id: sent.id, sent };
}

/** The journal's handover records of the person's Send `id`, in their order. */
function handoversOf(session: Session, id: string): Rec[] {
  return session.journalFile().filter((r) => r.kind === "handover" && r.message === id);
}

/** The user rows of the transcript, tool results and queue attachments aside, that hold `t`. */
function ownRows(session: Session, t: string): Rec[] {
  return session.userRows(t).filter((row) => row.type === "user");
}

interface BridgeLine {
  // Where the line stands in the bridge's own order of lines.
  index: number;
  at: number;
  line: string;
  match: RegExpMatchArray;
}

/** The first stderr line of the bridge at or after `since` that `pattern` matches. */
function lineOf(session: Session, pattern: RegExp, since = 0): BridgeLine | undefined {
  for (const [index, read] of session.stderr.entries()) {
    if (read.at < since) continue;
    const match = read.line.match(pattern);
    if (match) return { index, at: read.at, line: read.line, match };
  }
  return undefined;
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

/** The card of the message `id`, read once `holds` is true of it or 30 s passed, with a
 *  screenshot of it. */
async function readCard(
  ctx: RowContext,
  session: Session,
  id: string,
  name: string,
  holds: (shown: ShownSend) => boolean = () => true
): Promise<ShownSend | undefined> {
  const card = await openCard(ctx, session, id);
  const shown = await readUntil(card, holds, 30_000);
  await card.shot(`card-${name}`).catch(() => undefined);
  return shown;
}

// ---- What the live view drew of each Send -------------------------------------------------------

/** A script the page runs before its own: at the animation frame after each change of the page, it
 *  keeps, for each run token in a row of a person's Send, each way such a row was drawn (its test
 *  id, `data-message-id` and `data-dispatch-turn`, first seen when), how many rows held the token at
 *  once at most, and each text such a row showed. */
const LINK_DRAWS = `(() => {
  if ("__notLostDraws" in window) return;
  const TOKEN = /SR[A-Z0-9]+-[0-9a-f]{10}/g;
  const seen = {};
  Object.defineProperty(window, "__notLostDraws", { value: seen });
  const users = '[data-testid="agent-message-user"],[data-testid="agent-message-other"],[data-testid="agent-send-held"]';
  const scan = () => {
    const now = Date.now();
    const counts = {};
    for (const row of document.querySelectorAll(users)) {
      const text = row.innerText || row.textContent || "";
      for (const token of new Set(text.match(TOKEN) || [])) {
        const entry = (seen[token] ??= { draws: {}, most: 0, texts: {} });
        counts[token] = (counts[token] || 0) + 1;
        const testid = row.getAttribute("data-testid");
        const messageId = row.getAttribute("data-message-id");
        const dispatchTurn = row.getAttribute("data-dispatch-turn");
        entry.draws[testid + "|" + messageId + "|" + dispatchTurn] ??= { testid, messageId, dispatchTurn, at: now };
        const words = text.slice(0, 600);
        if (!(words in entry.texts) && Object.keys(entry.texts).length < 40) entry.texts[words] = now;
      }
    }
    for (const token in counts) if (counts[token] > seen[token].most) seen[token].most = counts[token];
  };
  let queued = false;
  new MutationObserver(() => {
    if (queued) return;
    queued = true;
    requestAnimationFrame(() => { queued = false; scan(); });
  }).observe(document, { subtree: true, childList: true, characterData: true, attributes: true });
})();`;

interface Draw {
  testid: string | null;
  messageId: string | null;
  dispatchTurn: string | null;
  at: number;
}

interface TokenDraws {
  draws: Draw[];
  most: number;
  texts: { at: number; text: string }[];
}

/** What the page drew of each token, kept across its reloads. */
class LinkDraws {
  private readonly kept = new Map<string, TokenDraws>();

  private constructor(private readonly view: LiveView) {}

  static async install(view: LiveView): Promise<LinkDraws> {
    await view.page.addInitScript(LINK_DRAWS);
    await view.page.evaluate(LINK_DRAWS);
    return new LinkDraws(view);
  }

  /** Keeps what the page drew so far; a reload starts the page's own record again, so this runs
   *  before each reload, and at the end. */
  async collect(): Promise<void> {
    const seen = (await this.view.page
      .evaluate(() => Reflect.get(window, "__notLostDraws") ?? {})
      .catch(() => ({}))) as Record<
      string,
      { draws: Record<string, Draw>; most: number; texts: Record<string, number> }
    >;
    for (const [t, entry] of Object.entries(seen)) {
      const kept = this.kept.get(t) ?? { draws: [], most: 0, texts: [] };
      for (const draw of Object.values(entry.draws)) {
        const same = kept.draws.some(
          (d) =>
            d.testid === draw.testid &&
            d.messageId === draw.messageId &&
            d.dispatchTurn === draw.dispatchTurn
        );
        if (!same) kept.draws.push(draw);
      }
      kept.most = Math.max(kept.most, entry.most);
      for (const [text, at] of Object.entries(entry.texts))
        if (!kept.texts.some((k) => k.text === text)) kept.texts.push({ at, text });
      this.kept.set(t, kept);
    }
  }

  of(t: string): TokenDraws {
    return this.kept.get(t) ?? { draws: [], most: 0, texts: [] };
  }
}

/** Every object in `value`, at any depth, whose `id` is `id`: the stream messages of that id in a
 *  live socket frame or a history page. */
function messagesWithId(value: unknown, id: string, found: Rec[] = []): Rec[] {
  if (Array.isArray(value)) {
    for (const item of value) messagesWithId(item, id, found);
  } else if (typeof value === "object" && value !== null) {
    const object = value as Rec;
    if (object.id === id) found.push(object);
    for (const item of Object.values(object)) messagesWithId(item, id, found);
  }
  return found;
}

// ---- Stop-wait --------------------------------------------------------------------------------

/** The bridge's answer to a Stop pressed at `since`, from its own line. */
function bridgeAnswer(session: Session, since: number) {
  const found = lineOf(session, /stop \S+ of turn \S+: (\S+) in (\d+) ms, withdrew (.*)$/, since);
  return found
    ? {
        at: found.at,
        outcome: found.match[1] as string,
        ms: Number(found.match[2]),
        withdrew: found.match[3] as string,
      }
    : undefined;
}

/** Claude Code's answer to the first cancel of the frame `uuid` since `since`, from the bridge's
 *  line. */
function cancelAnswer(session: Session, uuid: string, since: number) {
  const found = lineOf(
    session,
    new RegExp(`Claude Code answered legion-cancel-\\d+ of ${literal(uuid)}: `),
    since
  );
  return found ? { at: found.at, cancelled: /cancelled true$/.test(found.line) } : undefined;
}

/** The bridge's announcement that the delivery `id`, given back, goes to Claude Code again under a
 *  row of its own once its client acknowledges that row (announceRehand). */
function announced(session: Session, id: string, since: number) {
  const found = lineOf(
    session,
    new RegExp(
      `Envoy delivery ${literal(id)}, a line of whose uuid Claude Code has read, goes to Claude Code again under row (\\S+) once its client acknowledges that row`
    ),
    since
  );
  return found ? { index: found.index, at: found.at, row: found.match[1] as string } : undefined;
}

/** The bridge's lines about the row `row` it announced: its client's acknowledgement, the bound of
 *  the wait for it passing, and the hand-over under it. */
function rehandLines(session: Session, row: string, since: number) {
  return {
    acknowledged: lineOf(
      session,
      new RegExp(`the row ${literal(row)} of Envoy delivery \\S+ is acknowledged`),
      since
    ),
    expired: lineOf(
      session,
      new RegExp(`no client acknowledged the row ${literal(row)} of Envoy delivery \\S+ within`),
      since
    ),
    handedAgain: lineOf(
      session,
      new RegExp(
        `Envoy delivery \\S+, a line of whose uuid Claude Code has read, is handed over again under row ${literal(row)}`
      ),
      since
    ),
  };
}

interface StopWaitReads {
  reads: number;
  // Each read of Dispatch's record of the Send that held a withdrawal or a withdrawal's words.
  withdrawnAtDispatch: Rec[];
  // The journal's withdrawn records of the Send, provisional or not.
  withdrawnRecords: Rec[];
  // The journal's handover records of a relay's notice that names the Send.
  notices: Rec[];
}

/** Reads Dispatch's record of the Send `send` every 250 ms until `end`, then the journal, and
 *  keeps every sign that any path answered it withdrawn. */
function watchStopWait(ctx: RowContext, session: Session, send: Sent) {
  const reads: StopWaitReads = {
    reads: 0,
    withdrawnAtDispatch: [],
    withdrawnRecords: [],
    notices: [],
  };
  let open = true;
  const loop = (async () => {
    while (open) {
      const attempt = await ctx.dispatch.latest(send.id).catch(() => undefined);
      if (attempt && (attempt.withdrawn_at != null || WITHDRAWN.test(attempt.error ?? "")))
        reads.withdrawnAtDispatch.push({ at: Date.now(), attempt });
      reads.reads++;
      await sleep(250);
    }
  })();
  return {
    end: async (): Promise<StopWaitReads> => {
      open = false;
      await loop;
      const journal = session.journalFile();
      reads.withdrawnRecords = journal.filter(
        (r) => r.kind === "withdrawn" && r.message === send.id
      );
      reads.notices = journal.filter((r) => {
        if (r.kind !== "handover") return false;
        const text = handedLine(r);
        return text.includes("message not shown") && text.includes(send.id);
      });
      return reads;
    },
  };
}

/** Fails every save claude-envoy makes of its turn state from now on: it saves through a temporary
 *  file beside its state file under `turns`, and a file at that path fails each save, also as root
 *  (held-restart's writtenByRead). Gives the call that puts the directory back, once. */
function failTurnSaves(ctx: RowContext, session: Session): () => void {
  const turns = join(session.pluginData, "turns");
  const aside = `${turns}.aside`;
  renameSync(turns, aside);
  writeFileSync(turns, "");
  ctx.record.emit({ kind: "plugin-state-unwritable", session: session.id, path: turns });
  let failing = true;
  return () => {
    if (!failing) return;
    failing = false;
    rmSync(turns);
    renameSync(aside, turns);
    ctx.record.emit({ kind: "plugin-state-writable", session: session.id, path: turns });
  };
}

/**
 * Row Stop-wait's served part, on F queued in Claude Code behind its own background-task turn (the
 * kit's behind_own_turn arrangement), with G behind F in the bridge's queue where `plain`. Claude
 * Code is frozen at the press, so the Stop's cancel of F and its interrupt get no result by its
 * bound: the bridge answers not_taken naming nothing and Dispatch answers that it could not stop.
 * Continued, Claude Code drops F at that cancel, after the Stop's outcome, so the bridge gives F
 * back: it announces F's new row of its own on a rehand line and writes F under it only once
 * claude-envoy has acknowledged that row, so the live view's first draw of F's row is linked to
 * its card. Throughout, no path answers F withdrawn, and F runs once, in its order, before G. With
 * `unacknowledged` every save claude-envoy makes of its turn state fails from before the continue,
 * so it acknowledges no rehand line, while a handoff record needs no such save: F is held
 * undecided, unwritten, past the bound, the bridge asks no handoff record meanwhile, and only the
 * acknowledgement of claude-envoy restarted with its saves working lets F go; the page is reloaded
 * meanwhile. The plain part then restarts the session: F is not handed over again.
 */
async function givenBack(
  ctx: RowContext,
  facts: Rec,
  variant: "plain" | "unacknowledged"
): Promise<void> {
  const unacknowledged = variant === "unacknowledged";
  const part = unacknowledged ? "unacknowledged" : "given back";
  const { session, view } = await ctx.anchored({ pluginStderr: true }, { socketFrames: true });
  const draws = await LinkDraws.install(view);
  // A page reads earlier turns over HTTP and the rest on its live socket; either may carry the
  // stream frame of F's new row.
  const historyPages: { at: number; page: unknown }[] = [];
  view.page.on("response", (response) => {
    if (!new URL(response.url()).pathname.endsWith("/stream/history")) return;
    void response.json().then(
      (page: unknown) => historyPages.push({ at: Date.now(), page }),
      () => undefined
    );
  });
  const row = `Stop-wait row (${variant})`;
  const { task, ahead } = await ownTurnAhead(ctx, session, view, async () => {
    const f = await sendNamed(ctx, view, row, "F");
    const g = unacknowledged ? undefined : await sendNamed(ctx, view, row, "G");
    return { f, g };
  });
  const { f, g } = ahead;
  let frozen: OwnedProcess | undefined;
  try {
    const first = await waitFor(
      "F's handover record",
      () => handoversOf(session, f.id)[0],
      60_000,
      100
    );
    const firstId = String(first.id);
    const firstUuid = String(first.uuid);
    await sleep(500);
    const premise = {
      handover: first,
      taken:
        lineOf(session, new RegExp(`Envoy delivery ${literal(firstId)} is taken`))?.line ?? null,
      rows: ownRows(session, f.token).length,
      requests: ctx.provider.carrying(f.token).length,
      queuedInClaude: queuedInClaude(session),
      gHandovers: g ? handoversOf(session, g.id).length : 0,
    };
    facts.premise = premise;
    check(
      premise.taken === null &&
        premise.rows === 0 &&
        premise.requests === 0 &&
        premise.queuedInClaude >= 1 &&
        premise.gHandovers === 0,
      `${part}: at the press F waits in Claude Code's own queue behind its background-task turn, handed over, not taken, with no row and no model request${g ? ", and G waits behind it in the bridge's queue" : ""}`,
      premise
    );
    await view.until("the view to offer Stop", () => view.stopOffered(), 10_000);
    const watch = watchStopWait(ctx, session, f);
    frozen = session.freeze();
    const stop = await view.stop();
    const answer = await waitFor(
      "the bridge's answer to the Stop",
      () => bridgeAnswer(session, stop.pressedAt),
      30_000,
      100
    ).catch(() => undefined);
    const cancel = lineOf(
      session,
      new RegExp(`stop \\S+ cancels ${literal(firstUuid)}, a frame Claude Code has not started`),
      stop.pressedAt
    )?.line;
    const intent = session
      .journalFile()
      .find((r) => r.kind === "stop_target" && r.message === f.id);
    const gaveBack = lineOf(
      session,
      /stop \S+ did not take: it gives back the \d+ lines it took out of the queue and drops its \d+ intents/,
      stop.pressedAt
    )?.line;
    const outcome = await view.stopOutcome();
    await view.shot(`stop-wait-${variant}-not-taken`);
    const cardAtAnswer = await readCard(ctx, session, f.id, `F-${variant}-at-answer`);
    facts.stop = { stop, answer, cancel, intent, gaveBack, outcome, cardAtAnswer };
    let kill: PluginRestart | undefined;
    if (unacknowledged) {
      // claude-envoy acknowledges a rehand line only once its turn state holds the row, and a
      // handoff line once Dispatch holds the record, which saves nothing: with every save failing,
      // only the bridge's own wait for the rehand acknowledgement keeps F from Claude Code.
      const keepSaves = failTurnSaves(ctx, session);
      try {
        session.thaw(frozen);
        frozen = undefined;
        facts.heldOrWritten = await waitFor(
          "the bound of the wait for an acknowledgement of F's new row, or F's hand-over under it",
          () => {
            const row = announced(session, firstId, stop.pressedAt)?.row;
            if (row === undefined) return undefined;
            const lines = rehandLines(session, row, stop.pressedAt);
            return (lines.expired ?? lines.handedAgain)?.line;
          },
          30_000,
          100
        ).catch(() => undefined);
        kill = await restartPlugin(ctx, session, { kill: true, between: keepSaves });
      } finally {
        keepSaves();
      }
      facts.pluginRestart = kill;
      await draws.collect();
      await view.reload();
      await sleep(5_000);
      await draws.collect();
      facts.afterPluginRestart = { rows: await view.rows(f.token) };
      await view.shot("stop-wait-after-plugin-restart");
    } else {
      session.thaw(frozen);
      frozen = undefined;
    }
    const dropped = await waitFor(
      "Claude Code's answer to F's cancel",
      () => cancelAnswer(session, firstUuid, stop.pressedAt),
      30_000,
      100
    ).catch(() => undefined);
    const rehand = await waitFor(
      "the bridge's announcement of F's new row",
      () => announced(session, firstId, stop.pressedAt),
      60_000,
      100
    ).catch(() => undefined);
    const again = rehand
      ? await waitFor(
          "F's hand-over under its new row",
          () => handoversOf(session, f.id).find((r) => r.row_uuid === rehand.row),
          unacknowledged ? 240_000 : 60_000,
          200
        ).catch(() => undefined)
      : undefined;
    const ran = await ctx.answeredAndDrawn(view, f.token).catch(() => undefined);
    const gRan = g ? await ctx.answeredAndDrawn(view, g.token).catch(() => undefined) : undefined;
    const writtenAt = await waitFor(
      "Dispatch to hold F written",
      async () =>
        (await ctx.dispatch.latest(f.id))?.write_receipt === "written" ? Date.now() : undefined,
      60_000,
      500
    ).catch(() => undefined);
    const stopWait = await watch.end();
    await draws.collect();
    const card = await readCard(ctx, session, f.id, `F-${variant}`, (shown) =>
      shown.text.includes(DELIVERED)
    );
    const lines = rehand ? rehandLines(session, rehand.row, stop.pressedAt) : undefined;
    const transcript = session.transcript();
    const ranOnce = {
      handovers: handoversOf(session, f.id).length,
      rows: ownRows(session, f.token).map((r) => r.uuid),
      ownUuidRows: transcript.filter((r) => r.type === "user" && r.uuid === firstUuid).length,
      requests: ctx.provider.carrying(f.token).length,
      ran,
      writtenAt,
    };
    const journal = session.journalFile();
    const order = g && {
      fAgainAt: journal.findIndex(
        (r) => r.kind === "handover" && r.message === f.id && r.row_uuid === rehand?.row
      ),
      gHandoverAt: journal.findIndex((r) => r.kind === "handover" && r.message === g.id),
      fRowAt: transcript.findIndex((r) => r.type === "user" && r.uuid === rehand?.row),
      gRowAt: transcript.findIndex(
        (r) => r.type === "user" && !r.isMeta && JSON.stringify(r).includes(g.token)
      ),
      fRequest: ctx.provider.carrying(f.token)[0]?.seq ?? -1,
      gRequest: ctx.provider.carrying(g.token)[0]?.seq ?? -1,
      gRows: ownRows(session, g.token).length,
      gRequests: ctx.provider.carrying(g.token).length,
      gRan,
    };
    Object.assign(facts, { dropped, rehand, again, lines, ranOnce, order, stopWait, card });

    let afterRestart: Rec | undefined;
    if (!unacknowledged) {
      const relaunchedAt = await session.relaunch("crash");
      await sleep(20_000);
      await draws.collect();
      await view.reload();
      const viewRows = await view
        .until(
          "F's row after the restart",
          async () => {
            const rows = await view.rows(f.token);
            return rows.length > 0 ? rows : undefined;
          },
          30_000
        )
        .catch(() => view.rows(f.token));
      await sleep(2_000);
      await draws.collect();
      afterRestart = {
        relaunchedAt,
        decision:
          lineOf(
            session,
            new RegExp(
              `the restart (?:takes|withdraws|keeps|leaves|hands) attempt ${literal(firstUuid)}`
            ),
            relaunchedAt
          )?.line ?? null,
        handovers: handoversOf(session, f.id).length,
        rows: ownRows(session, f.token).length,
        requests: ctx.provider.carrying(f.token).length,
        viewRows,
      };
      facts.afterRestart = afterRestart;
      await view.shot("stop-wait-after-restart");
    }
    const drawn = draws.of(f.token);
    facts.draws = drawn;

    check(
      answer?.outcome === "not_taken" &&
        answer.withdrew === "[]" &&
        stop.status === 200 &&
        field(stop.body, "outcome") === "cannot_stop" &&
        cancel !== undefined &&
        intent !== undefined,
      `${part}: the Stop targets F, its intent in the journal and a cancel of F sent, and gets no result by its bound: the bridge answers not_taken naming nothing, and Dispatch answers that it could not stop`,
      facts.stop
    );
    const shownWithdrawn = drawn.texts.filter((t) => WITHDRAWN.test(t.text));
    check(
      stopWait.withdrawnAtDispatch.length === 0 &&
        stopWait.withdrawnRecords.length === 0 &&
        stopWait.notices.length === 0 &&
        shownWithdrawn.length === 0 &&
        !WITHDRAWN.test(cardAtAnswer?.text ?? "") &&
        !WITHDRAWN.test(card?.text ?? ""),
      `${part}: during the Stop's wait and after it, no path answers F withdrawn: Dispatch's record of F never holds a withdrawal, the journal holds no withdrawn record of F, no relay's notice names F, and neither F's live row nor its card reads withdrawn`,
      { stopWait, shownWithdrawn, cardAtAnswer, card }
    );
    check(
      dropped?.cancelled === true && dropped.at >= stop.answeredAt,
      `${part}: Claude Code, continued after the Stop's answer, drops F at its cancel (cancelled true), so the Stop gives F back`,
      { dropped, answeredAt: stop.answeredAt, gaveBack }
    );
    const acknowledgedBeforeWrite =
      rehand !== undefined &&
      lines?.acknowledged !== undefined &&
      lines.handedAgain !== undefined &&
      rehand.index < lines.acknowledged.index &&
      lines.acknowledged.index < lines.handedAgain.index &&
      again !== undefined;
    if (unacknowledged) {
      const handoffAsked = lineOf(
        session,
        new RegExp(
          `Envoy delivery ${literal(firstId)} goes to Claude Code once its client records its handoff in Dispatch`
        ),
        stop.pressedAt
      );
      facts.handoffAsked = handoffAsked ?? null;
      check(
        acknowledgedBeforeWrite &&
          lines?.expired !== undefined &&
          rehand.index < lines.expired.index &&
          lines.expired.index < (lines.acknowledged?.index ?? -1) &&
          (lines.acknowledged?.at ?? 0) >= (kill?.killedAt ?? Number.POSITIVE_INFINITY) &&
          (handoffAsked === undefined || handoffAsked.index > (lines.acknowledged?.index ?? -1)),
        `${part}: with claude-envoy's saves failing, the bridge announces F's new row and, with no acknowledgement within its 5 s bound, holds F undecided and unwritten, asking for no handoff record; only the acknowledgement of claude-envoy restarted after that bound lets F go to Claude Code under the row`,
        { rehand, lines, handoffAsked, again, kill }
      );
    } else {
      check(
        acknowledgedBeforeWrite,
        `${part}: the bridge announces F's new row on a rehand line and writes F under it only once claude-envoy has acknowledged that row`,
        { rehand, lines, again }
      );
    }
    // Two draws of F name no message by design: the page's own row of the Send before Dispatch's
    // answer gave it an id, and the stream row of F's new row that the page draws, as after a
    // reload, until Dispatch's read names the message its frame is tagged with, when the stored row
    // takes its place (AgentRuntimeThread's merge of a tagged turn). An untagged frame would stay
    // beside that row.
    const ownRow = rehand === undefined ? undefined : `u:${rehand.row}`;
    const pending = (draw: Draw) =>
      draw.testid === "agent-send-held" &&
      draw.dispatchTurn === null &&
      draw.messageId?.startsWith("send:") === true &&
      draw.at <= f.sent.answeredAt;
    const replaced = (draw: Draw) =>
      ownRow !== undefined && draw.messageId === ownRow && draw.dispatchTurn === null;
    const streamFrames =
      ownRow === undefined
        ? []
        : [
            ...view.socketFrames().map(({ at, frame }) => ({
              via: "socket",
              at,
              tags: messagesWithId(frame, ownRow).map((m) => m.dispatchMessageId ?? null),
            })),
            ...historyPages.map(({ at, page }) => ({
              via: "history",
              at,
              tags: messagesWithId(page, ownRow).map((m) => m.dispatchMessageId ?? null),
            })),
          ].filter((frame) => frame.tags.length > 0);
    const tags = streamFrames.flatMap((frame) => frame.tags);
    const streamTagged = tags.includes(f.id) && tags.every((tag) => tag === null || tag === f.id);
    const excluded = drawn.draws
      .filter((draw) => pending(draw) || replaced(draw))
      .map((draw) => ({ ...draw, why: pending(draw) ? "pending Send row" : "tagged stream row" }));
    const counted = drawn.draws.filter((draw) => !pending(draw) && !replaced(draw));
    const linked = (draw: Draw) =>
      draw.messageId === `dispatch:${f.id}` || draw.dispatchTurn === `dispatch:${f.id}`;
    facts.linkage = { excluded, streamFrames, streamTagged };
    check(
      ran !== undefined &&
        counted.length > 0 &&
        counted.every(linked) &&
        drawn.most === 1 &&
        (!drawn.draws.some(replaced) || streamTagged),
      `${part}: the live view shows F once, its row linked to its card from the first draw${unacknowledged ? ", across claude-envoy's restart and a reload" : ", and again after a reload"}: never two rows with F's words at once, and every row the page drew of F names F's message, but the page's own row of the Send before Dispatch's answer and the stream row of F's new row that the stored row replaces, whose stream frame names F's message`,
      { drawn, excluded, streamFrames, ran }
    );
    check(
      ranOnce.handovers === 2 &&
        ranOnce.rows.length === 1 &&
        ranOnce.rows[0] === rehand?.row &&
        ranOnce.ownUuidRows === 0 &&
        ranOnce.requests === 1 &&
        writtenAt !== undefined,
      `${part}: F runs once: handed over again once, under its new row, with one transcript row under that row and none under its own uuid, one model request, and its write recorded`,
      ranOnce
    );
    if (order) {
      check(
        order.fAgainAt >= 0 &&
          order.gHandoverAt > order.fAgainAt &&
          order.fRowAt >= 0 &&
          order.gRowAt > order.fRowAt &&
          order.fRequest >= 0 &&
          order.gRequest > order.fRequest &&
          order.gRows === 1 &&
          order.gRequests === 1,
        `${part}: F runs in its order: G is handed over after F's second hand-over, its row and model request come after F's, and G runs once`,
        order
      );
    }
    check(
      occurrences(card?.text ?? "", DELIVERED) === 1,
      `${part}: F's card reads delivered once`,
      card
    );
    if (afterRestart) {
      check(
        afterRestart.handovers === 2 && afterRestart.rows === 1 && afterRestart.requests === 1,
        `${part}: after a restart of the session F is not handed over again and has still run once`,
        afterRestart
      );
    }
  } finally {
    if (frozen && alive(frozen)) session.thaw(frozen);
    task.release();
  }
}

/**
 * Row Stop-wait, the browser part (c-not-lost-local): a person's Send that a Stop with no result by
 * its bound gives back is never shown withdrawn, runs once in its order, and is drawn once, its row
 * linked to its card from the first draw, also when claude-envoy acknowledges its new row only
 * after the bound, once restarted, and after a restart of the session.
 */
export async function stopWaitView(ctx: RowContext): Promise<void> {
  ctx.facts.unitRows = STOP_WAIT_UNIT_ROWS;
  ctx.record.emit({
    kind: "row-elsewhere",
    row: ctx.row,
    pin: ctx.pin,
    clause:
      "Stop-wait during the Stop's wait: a second line of the Send, a redelivery and a card get no withdrawn answer, and a journal rewrite keeps the saved record of a Send the Stop gives back",
    tests: "packages/daemon/internal/claudebridge",
    rows: STOP_WAIT_UNIT_ROWS,
  });
  await parts(ctx, [
    ["given-back", (facts) => givenBack(ctx, facts, "plain")],
    ["unacknowledged", (facts) => givenBack(ctx, facts, "unacknowledged")],
  ]);
}

// ---- The given-up group ---------------------------------------------------------------------------

/** claude-envoy's saved turn state of the session (`turns/<session>.json` below its data
 *  directory), or undefined while it saved none. */
function turnState(session: Session): Rec | undefined {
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
    return JSON.parse(readFileSync(file, "utf8")) as Rec;
  } catch {
    return undefined;
  }
}

/** The reply the turn state owes for an attempt of the message `id` in its list `list`: `given_up`
 *  (a Send's give-up reply, by its drop) or `card_replies` (a card's reply). */
function owedReply(
  session: Session,
  list: "given_up" | "card_replies",
  id: string
): string | undefined {
  const entries = field(turnState(session), list);
  if (!Array.isArray(entries)) return undefined;
  const entry = entries.find((each) => Array.isArray(each) && String(each[0]).startsWith(`${id}#`));
  return Array.isArray(entry) ? String(entry[1]) : undefined;
}

/** The posts of a reply to the message `id` that reached the session's Dispatch proxy, and those
 *  of them Dispatch took. */
function replyPosts(session: Session, id: string) {
  const posts = proxyOf(session).exchanges.filter(
    (exchange) => exchange.method === "POST" && exchange.path === `/api/v1/messages/${id}/reply`
  );
  const landed = posts.filter(
    (post) => post.outcome === "forwarded" && (post.status ?? 0) >= 200 && (post.status ?? 0) < 300
  );
  return { posts, landed };
}

/** Refuses every reply post to the message `id` at the session's Dispatch proxy (503, Dispatch's
 *  error body), as a Dispatch whose database is down refuses, until the rule ends. */
function refuseReplies(session: Session, id: string): DispatchRule {
  return proxyOf(session).rule(
    { method: "POST", path: new RegExp(`^/api/v1/messages/${literal(id)}/reply$`) },
    { kind: "refuse" }
  );
}

/** Waits until Dispatch settles the latest attempt of the message `id` failed, and gives it. */
function failedAttempt(ctx: RowContext, id: string, capMs: number): Promise<Delivery | undefined> {
  return waitFor(
    `Dispatch to fail the attempt of ${id}`,
    async () => {
      const attempt = await ctx.dispatch.latest(id);
      return attempt?.state === "failed" ? attempt : undefined;
    },
    capMs,
    500
  ).catch(() => undefined);
}

/** Each offer of the frame whose line holds `t`, or names the message `id`: the journal's
 *  handover records, the reason of each not-taken answer the bridge gave them in its order, and the
 *  lasting drops those reasons name. */
function offersOf(session: Session, t: string, id?: string) {
  const handovers = session
    .journalFile()
    .filter(
      (r) =>
        r.kind === "handover" &&
        ((id !== undefined && r.message === id) || handedLine(r).includes(t))
    );
  const ids = new Set(handovers.map((r) => String(r.id)));
  const notTaken = session.stderr.flatMap(({ line }) => {
    const match = line.match(/Envoy delivery (\S+) is not taken: (.*)$/);
    return match && ids.has(match[1] as string) ? [match[2] as string] : [];
  });
  return {
    handovers: handovers.map((r) => ({ id: r.id, uuid: r.uuid, row_uuid: r.row_uuid, at: r.at })),
    notTaken,
    drops: notTaken.flatMap((why) =>
      (Object.keys(DROP_REASON) as Drop[]).filter((drop) => why === DROP_REASON[drop])
    ),
  };
}

/** Drops each offer of the Send `t` names as `plan` says, its last kind again for any offer past
 *  it, until Dispatch settles the attempt or `capMs` passes; `plan` is prompt_check drops, then
 *  hook drops. `hook`: the prompt hook refuses the offer's prompt, a block at its turn's start.
 *  `prompt_check`: the hook holds the prompt, and an interrupt written to Claude Code ends that
 *  turn before its prompt is checked, which Claude Code reports as a prompt_check result naming the
 *  line (stop-check's way). Each offer's arrangement is in place before that offer comes; `send`
 *  sends the Send once the first is, and gives its stored message's id. */
async function dropEachOffer(
  ctx: RowContext,
  session: Session,
  hook: PromptHook,
  t: string,
  plan: Drop[],
  send: () => Promise<string>,
  capMs: number
): Promise<{ id: string; acts: Rec[] }> {
  const acts: Rec[] = [];
  const starts = () => hook.runs().filter((run) => run.event === "start" && run.prompt.includes(t));
  const kind = (n: number): Drop => plan[Math.min(n, plan.length - 1)] as Drop;
  let release: (() => void) | undefined;
  const arm = (drop: Drop) => {
    if (drop === "prompt_check") release = hook.hold(t);
    else hook.refuse(t, REFUSALS);
  };
  arm(kind(0));
  const id = await send();
  const until = Date.now() + capMs;
  try {
    for (let n = 0; ; n++) {
      const met = await waitFor(
        `offer ${n + 1} of the Send to reach the prompt hook`,
        async () => {
          if (starts().length > n) return "offer";
          if ((await ctx.dispatch.latest(id))?.state === "failed") return "settled";
          return undefined;
        },
        Math.max(1_000, until - Date.now()),
        100
      ).catch(() => "timeout");
      if (met !== "offer") {
        acts.push({ ended: met, at: Date.now() });
        break;
      }
      const drop = kind(n);
      const hookStartedAt = starts()[n]?.at;
      if (drop === "prompt_check") {
        const interruptAt = Date.now();
        controlClaude(ctx, session, { subtype: "interrupt" });
        release?.();
        release = undefined;
        acts.push({ offer: n + 1, drop, hookStartedAt, interruptAt });
        // The held run sees its file gone within its 50 ms poll before the next offer's is made.
        await sleep(150);
        arm(kind(n + 1));
      } else {
        // The refusals armed for a hook drop cover every later offer.
        acts.push({ offer: n + 1, drop, hookStartedAt });
      }
    }
  } finally {
    release?.();
  }
  return { id, acts };
}

/** What Dispatch, the live row (before and after a reload) and the card hold of a Send given up. */
interface GivenUpShown {
  attempt: Delivery | undefined;
  row: RowState | undefined;
  reloaded: RowState | undefined;
  card: ShownSend | undefined;
}

async function givenUpSurfaces(
  ctx: RowContext,
  session: Session,
  view: LiveView,
  id: string,
  name: string,
  text: string
): Promise<GivenUpShown> {
  const failed = `Failed: ${text}`;
  const rowShows = async () => {
    const row = await view.rowOf(id);
    return row?.notices.some((notice) => notice.includes(failed)) ? row : undefined;
  };
  const row = await view
    .until("the Send's row to show its failure", rowShows, 30_000)
    .catch(() => view.rowOf(id));
  await view.shot(`given-up-${name}`);
  await view.reload();
  const reloaded = await view
    .until("the Send's row to show its failure after a reload", rowShows, 30_000)
    .catch(() => view.rowOf(id));
  const card = await readCard(ctx, session, id, `given-up-${name}`, (shown) =>
    shown.text.includes(failed)
  );
  return { attempt: await ctx.dispatch.latest(id), row, reloaded, card };
}

/** Whether the session still runs and Dispatch lists it. */
async function sessionLives(ctx: RowContext, session: Session): Promise<boolean> {
  return (
    session.bridge !== undefined &&
    alive(session.bridge) &&
    session.plugin() !== undefined &&
    (await ctx.dispatch.lists(session.id).catch(() => false))
  );
}

/** The checks of a person's Send, accepted as the session's own turn, given up after its last
 *  offer met `drop`: Dispatch fails it with that drop's text and clears its hold, and its live row
 *  and its card show that text as a failed reply, with no Retry and no resend in another mode. */
function checkGivenUpSend(
  part: string,
  drop: Drop,
  shown: GivenUpShown,
  settled: Delivery | undefined,
  liveAtGiveUp: boolean
): void {
  const text = GIVEN_UP_TEXT[drop];
  const failed = `Failed: ${text}`;
  check(
    settled !== undefined &&
      settled.error === text &&
      settled.held_reason == null &&
      settled.reply_reason == null &&
      liveAtGiveUp,
    `${part}: Envoy's client gives the Send up while the session lives, and Dispatch fails its attempt with the given-up text of the last drop, "${text}", and clears its hold`,
    { settled, liveAtGiveUp }
  );
  const rowShows = (row: RowState | undefined) =>
    row !== undefined &&
    row.notices.filter((notice) => notice.includes(failed)).length === 1 &&
    !row.controls.some((control) => /retry/i.test(control));
  check(
    rowShows(shown.row) && rowShows(shown.reloaded),
    `${part}: the live row shows "${failed}" once, as a failed reply, with no Retry, also after a reload`,
    { row: shown.row, reloaded: shown.reloaded }
  );
  check(
    shown.card !== undefined &&
      occurrences(shown.card.text, failed) === 1 &&
      !shown.card.controls.some((control) => /retry|instead/i.test(control)),
    `${part}: the card shows "${failed}" once, with no Retry and no resend in another mode`,
    shown.card
  );
}

/**
 * A person's Send whose every offer Claude Code drops for good, by the drops `plan` names in their
 * order: given up at the relay's third failed delivery while the session lives, it shows the
 * given-up text of the last drop as a failed reply, and never runs.
 */
async function givenUpSend(ctx: RowContext, facts: Rec, part: string, plan: Drop[]) {
  const last = plan[plan.length - 1] as Drop;
  const { session, view } = await ctx.anchored({ promptHook: true, pluginStderr: true });
  const hook = promptHook(session);
  const t = token(`GU${part}`);
  let sent: SentMessage | undefined;
  const driven = await dropEachOffer(
    ctx,
    session,
    hook,
    t,
    plan,
    async () => {
      sent = await view.send(`${t}: given-up row, ${part}: reply with ${t}.`);
      return sent.id;
    },
    GIVE_UP_MS
  );
  const settled = await failedAttempt(ctx, driven.id, 5_000);
  const liveAtGiveUp = await sessionLives(ctx, session);
  const offers = offersOf(session, t, driven.id);
  const shown = await givenUpSurfaces(ctx, session, view, driven.id, part, GIVEN_UP_TEXT[last]);
  const ran = { rows: ownRows(session, t).length, requests: ctx.provider.reaching(t).length };
  Object.assign(facts, { sent, acts: driven.acts, settled, liveAtGiveUp, offers, shown, ran });
  // One offer may be answered on more than one line, so the drops are judged by their runs.
  const runs = (drops: Drop[]) => drops.filter((drop, n) => n === 0 || drop !== drops[n - 1]);
  check(
    offers.handovers.length >= 3 &&
      offers.drops.length >= offers.handovers.length &&
      runs(offers.drops).join() === runs(plan).join(),
    `${part}: each offer of the Send is dropped for good as the row arranges it (${plan.join(", ")}, the last again past the plan), and the bridge answers each not taken on that drop`,
    { offers, acts: driven.acts }
  );
  checkGivenUpSend(part, last, shown, settled, liveAtGiveUp);
  check(
    ran.rows === 0 && ran.requests === 0,
    `${part}: the Send never runs: no transcript row and no model request carries it`,
    ran
  );
}

/**
 * A person's Send a hook blocks at every offer, whose give-up reply Dispatch's reply route refuses
 * (503) past the route's retries: claude-envoy saves it owed in its turn file (`given_up`), and once
 * the route takes replies again a recovery pass posts it once, while the session lives, or, with
 * `restart`, the first passes of the claude-envoy server restarted while it was owed.
 */
async function owedGivenUp(ctx: RowContext, facts: Rec, restart: boolean): Promise<void> {
  const part = restart ? "owed-at-start" : "owed-live";
  const { session, view } = await ctx.anchored({ promptHook: true, pluginStderr: true });
  const hook = promptHook(session);
  const t = token(`GU${part}`);
  hook.refuse(t, REFUSALS);
  const sent = await view.send(`${t}: given-up row, ${part}: reply with ${t}.`);
  const refusal = refuseReplies(session, sent.id);
  let owedAt: number | undefined;
  let whileOwed: Delivery | undefined;
  let pluginRestart: PluginRestart | undefined;
  try {
    owedAt = await waitFor(
      "claude-envoy to save the Send's give-up reply owed",
      () => (owedReply(session, "given_up", sent.id) === "hook" ? Date.now() : undefined),
      GIVE_UP_MS,
      500
    ).catch(() => undefined);
    whileOwed = await ctx.dispatch.latest(sent.id);
    if (restart && owedAt !== undefined)
      pluginRestart = await restartPlugin(ctx, session, { kill: true });
  } finally {
    refusal.end();
  }
  const endedAt = Date.now();
  const settled = await failedAttempt(ctx, sent.id, 90_000);
  await sleep(3_000);
  const { posts, landed } = replyPosts(session, sent.id);
  const refused = posts.filter((post) => post.outcome === "refused" && post.at < endedAt);
  const owedAfter = owedReply(session, "given_up", sent.id) ?? null;
  const liveAtGiveUp = await sessionLives(ctx, session);
  const shown = await givenUpSurfaces(ctx, session, view, sent.id, part, GIVEN_UP_TEXT.hook);
  Object.assign(facts, {
    sent,
    owedAt,
    whileOwed,
    pluginRestart,
    endedAt,
    settled,
    refused: refused.length,
    landed,
    owedAfter,
    shown,
  });
  check(
    owedAt !== undefined && refused.length >= 1 && whileOwed?.state !== "failed",
    `${part}: while Dispatch refuses the reply route past its retries, claude-envoy saves the Send's give-up reply owed in its turn file (given_up names the attempt with the hook drop), and Dispatch holds no reply of it`,
    { owedAt, refused: refused.length, whileOwed }
  );
  const post = landed[0];
  check(
    landed.length === 1 &&
      post !== undefined &&
      post.at >= endedAt &&
      owedAfter === null &&
      (!restart ||
        (pluginRestart !== undefined &&
          post.caller.role === "plugin" &&
          post.caller.pid === pluginRestart.fresh.pid)),
    `${part}: once the route takes replies again, ${restart ? "the restarted claude-envoy server's" : "a"} recovery pass posts the owed reply once, and the turn file owes it no more`,
    { landed, owedAfter, pluginRestart }
  );
  checkGivenUpSend(part, "hook", shown, settled, liveAtGiveUp);
}

/** A message the person's own agent token posts to the session, and what Dispatch stored. */
interface CardMessage {
  id: string;
  stored: unknown;
}

/** Posts `body` to the session under the person's own agent token, the "aside" way: Dispatch
 *  stores it as the person's message with that token's act and refuses its accept as the session's
 *  turn (ACCEPT_WRITTEN_BY_AGENT), so the session keeps it as its card (coded-gone's M0). */
async function cardMessage(ctx: RowContext, session: Session, body: string): Promise<CardMessage> {
  const minted = await fetch(`${ctx.stack.dispatch}/api/v1/me/agent-tokens`, {
    method: "POST",
    headers: { "X-Dispatch-User": PERSON, "content-type": "application/json" },
    body: JSON.stringify({ name: token("given-up-agent") }),
    signal: AbortSignal.timeout(10_000),
  });
  const personal = field(await minted.json().catch(() => undefined), "token");
  const posted = await fetch(`${ctx.stack.dispatch}/api/v1/agents/${session.id}/messages`, {
    method: "POST",
    headers: { authorization: `Bearer ${String(personal)}`, "content-type": "application/json" },
    body: JSON.stringify({ body, delivery: "aside" }),
    signal: AbortSignal.timeout(30_000),
  });
  const stored: unknown = await posted.json().catch(() => undefined);
  const id = field(stored, "id");
  if (!minted.ok || !posted.ok || typeof id !== "string")
    throw new Error(
      `Dispatch stored no message under the person's agent token: ${minted.status}, ${posted.status}, ${JSON.stringify(stored)}`
    );
  ctx.record.emit({ kind: "card-message", session: session.id, id });
  return { id, stored };
}

/** The session's accept of the message `id` that reached Dispatch, once Dispatch answered it. */
function acceptOf(session: Session, id: string): DispatchExchange | undefined {
  const route = new RegExp(`^/api/v1/messages/${literal(id)}/deliveries/\\d+/accept$`);
  return proxyOf(session).exchanges.find(
    (exchange) =>
      exchange.method === "POST" && route.test(exchange.path) && exchange.status !== undefined
  );
}

/** Whether the message stays the session's card: stored as the person's, with an act, its accept
 *  refused ACCEPT_WRITTEN_BY_AGENT, and no acceptance of it at Dispatch. */
function keptAsCard(
  message: CardMessage,
  accept: DispatchExchange | undefined,
  attempt: Delivery | undefined
): boolean {
  return (
    field(field(message.stored, "author"), "kind") === "user" &&
    field(field(message.stored, "author"), "act") !== undefined &&
    accept?.status === 409 &&
    accept.code === "ACCEPT_WRITTEN_BY_AGENT" &&
    attempt !== undefined &&
    attempt.accepted_at == null
  );
}

/**
 * A card of a person's message, kept as the session's card, that a hook blocks at every offer, its
 * first give-up post refused past the reply route's retries: claude-envoy saves it owed
 * (`card_replies`) and posts it once the route takes replies again; Dispatch fails the attempt it
 * never accepted, and the card reads "Failed: " with the hook's given-up text, with no same-mode
 * Retry.
 */
async function cardGivenUp(ctx: RowContext, facts: Rec): Promise<void> {
  const part = "card-hook";
  const { session } = await ctx.anchored({ promptHook: true, pluginStderr: true });
  const hook = promptHook(session);
  const t = token("GUCARD");
  hook.refuse(t, REFUSALS);
  const message = await cardMessage(
    ctx,
    session,
    `${t}: given-up row, a card a hook blocks at every offer.`
  );
  const refusal = refuseReplies(session, message.id);
  let owedAt: number | undefined;
  let accept: DispatchExchange | undefined;
  try {
    accept = await waitFor(
      "the session's accept of the card's message",
      () => acceptOf(session, message.id),
      60_000,
      200
    ).catch(() => undefined);
    owedAt = await waitFor(
      "claude-envoy to save the card's give-up reply owed",
      () => (owedReply(session, "card_replies", message.id) === "hook" ? Date.now() : undefined),
      GIVE_UP_MS,
      500
    ).catch(() => undefined);
  } finally {
    refusal.end();
  }
  const endedAt = Date.now();
  const settled = await failedAttempt(ctx, message.id, 90_000);
  await sleep(3_000);
  const { posts, landed } = replyPosts(session, message.id);
  const offers = offersOf(session, t);
  const failed = `Failed: ${GIVEN_UP_TEXT.hook}`;
  const card = await readCard(ctx, session, message.id, part, (shown) =>
    shown.text.includes(failed)
  );
  const ran = { rows: ownRows(session, t).length, requests: ctx.provider.reaching(t).length };
  const attempt = settled ?? (await ctx.dispatch.latest(message.id));
  Object.assign(facts, { message, accept, owedAt, endedAt, settled, posts, offers, card, ran });
  check(
    keptAsCard(message, accept, attempt),
    `${part}: the message stays the session's card: its accept is refused ACCEPT_WRITTEN_BY_AGENT and Dispatch holds no acceptance of it`,
    { stored: message.stored, accept, attempt }
  );
  check(
    offers.handovers.length >= 3 &&
      offers.drops.length >= 3 &&
      offers.drops.every((drop) => drop === "hook"),
    `${part}: each offer of the card is blocked by the hook at its turn's start, and the bridge answers each not taken on that drop`,
    offers
  );
  check(
    owedAt !== undefined && landed.length === 1 && (landed[0]?.at ?? 0) >= endedAt,
    `${part}: while Dispatch refuses the reply route past its retries, claude-envoy saves the card's give-up reply owed (card_replies names its attempt with the hook drop), and posts it once when the route takes replies again`,
    { owedAt, posts }
  );
  check(
    settled !== undefined && settled.error === GIVEN_UP_TEXT.hook && settled.accepted_at == null,
    `${part}: Dispatch fails the attempt it never accepted with the hook's given-up text`,
    settled
  );
  check(
    card !== undefined &&
      occurrences(card.text, failed) === 1 &&
      !card.controls.some((control) => /^retry$/i.test(control)),
    `${part}: the card shows "${failed}" once, with no same-mode Retry`,
    card
  );
  check(ran.rows === 0 && ran.requests === 0, `${part}: the card never runs`, ran);
}

/**
 * A card of a person's message, kept as the session's card, that a guarded bridge holds back
 * legacy_unknown: an earlier release's line of the same message, under its tag, was written to a
 * stopped Claude Code first (legacy-unknown's stand-in, claude-envoy's own inbox notifier writing
 * rows "message"). claude-envoy's cannot-tell reply, coded transcript_unread, is refused past the
 * reply route's retries, saved owed (`card_replies`) and posted once the route takes replies again;
 * Dispatch keeps the attempt's state with the code, and the card shows the cannot-tell text as its
 * headline, with no waiting line and no same-mode Retry.
 */
async function cardCannotTell(ctx: RowContext, facts: Rec): Promise<void> {
  const part = "card-cannot-tell";
  const { session } = await ctx.anchored({ pluginStderr: true });
  const claude = session.freeze();
  let refusal: DispatchRule | undefined;
  try {
    const accepts = proxyOf(session).rule(
      {
        method: "POST",
        path: /^\/api\/v1\/messages\/[^/]+\/deliveries\/\d+\/accept$/,
        caller: "plugin",
      },
      { kind: "hold", at: "request" }
    );
    const t = token("GUCANNOT");
    const body = `${t}: given-up row, a card the bridge holds back legacy_unknown.`;
    let message: CardMessage;
    let releasedAt: number;
    try {
      message = await cardMessage(ctx, session, body);
      refusal = refuseReplies(session, message.id);
      const held = await waitFor(
        "the plugin's accept of the card's message at the Dispatch proxy",
        () => accepts.held()[0],
        60_000,
        100
      );
      const attempt = Number(held.path.match(/\/deliveries\/(\d+)\/accept$/)?.[1] ?? "1");
      const socket = readFileSync(`/proc/${claude.pid}/environ`, "utf8")
        .split("\0")
        .find((entry) => entry.startsWith("LEGION_CLAUDE_INBOX="))
        ?.slice("LEGION_CLAUDE_INBOX=".length);
      if (!socket) throw new Error("Claude Code's environment names no LEGION_CLAUDE_INBOX");
      const standIn = createInboxNotifier(socket, undefined);
      const eventId = crypto.randomUUID();
      void standIn
        .notification({
          eventId,
          content: body,
          messageId: message.id,
          nativeAttempt: { messageId: message.id, attempt },
          publishedAt: new Date().toISOString(),
        })
        .catch(() => undefined);
      ctx.record.emit({
        kind: "earlier-release-stand-in",
        session: session.id,
        message: message.id,
        eventId,
        rows: standIn.rows,
      });
      facts.earlierLine = await waitFor(
        "the earlier release's line of the message handed over",
        () => session.journalFile().find((r) => r.kind === "handover" && r.id === eventId),
        30_000,
        100
      ).catch(() => undefined);
    } finally {
      accepts.end();
      releasedAt = Date.now();
    }
    const accept = await waitFor(
      "Dispatch's answer to the card's accept",
      () => acceptOf(session, message.id),
      30_000,
      200
    ).catch(() => undefined);
    const heldBack = await waitFor(
      "the bridge's legacy_unknown answer to the card's line",
      () =>
        lineOf(
          session,
          /is not written: the bridge wrote a line of legacy UUID \S+ to Claude Code, so which attempt was written is unknown/,
          releasedAt
        ),
      60_000,
      100
    ).catch(() => undefined);
    const owedAt = await waitFor(
      "claude-envoy to save the card's cannot-tell reply owed",
      () =>
        owedReply(session, "card_replies", message.id) === "transcript_unread"
          ? Date.now()
          : undefined,
      GIVE_UP_MS,
      500
    ).catch(() => undefined);
    refusal.end();
    const endedAt = Date.now();
    const coded = await waitFor(
      "Dispatch to store the card's cannot-tell reply",
      async () => {
        const latest = await ctx.dispatch.latest(message.id);
        return latest?.reply_reason === "transcript_unread" ? latest : undefined;
      },
      90_000,
      500
    ).catch(() => undefined);
    await sleep(3_000);
    const { posts, landed } = replyPosts(session, message.id);
    const card = await readCard(ctx, session, message.id, part, (shown) =>
      shown.text.includes(NOT_YET_KNOWN)
    );
    const attempt = coded ?? (await ctx.dispatch.latest(message.id));
    Object.assign(facts, {
      message,
      accept,
      heldBack: heldBack?.line,
      owedAt,
      endedAt,
      coded,
      posts,
      card,
    });
    check(
      keptAsCard(message, accept, attempt) && facts.earlierLine !== undefined,
      `${part}: the message stays the session's card (its accept refused ACCEPT_WRITTEN_BY_AGENT, no acceptance at Dispatch), and an earlier release's line of it was written to Claude Code first`,
      { stored: message.stored, accept, attempt, earlierLine: facts.earlierLine }
    );
    check(heldBack !== undefined, `${part}: the bridge holds the card's line back legacy_unknown`, {
      heldBack: heldBack?.line,
    });
    check(
      owedAt !== undefined && landed.length === 1 && (landed[0]?.at ?? 0) >= endedAt,
      `${part}: while Dispatch refuses the reply route past its retries, claude-envoy saves the card's cannot-tell reply owed (card_replies names its attempt as transcript_unread), and posts it once when the route takes replies again`,
      { owedAt, posts }
    );
    check(
      coded !== undefined && coded.state !== "failed" && coded.accepted_at == null,
      `${part}: Dispatch stores the reply's code transcript_unread and keeps the attempt's state: not failed, never accepted`,
      coded
    );
    check(
      card?.text.includes(NOT_YET_KNOWN) === true &&
        !card.text.includes(WAITING_LINE) &&
        !card.text.includes(UNDECIDED_LINE) &&
        !card.text.includes("Failed:") &&
        !card.controls.some((control) => /^retry$/i.test(control)),
      `${part}: the card shows the cannot-tell text as its headline, with no waiting line, no "Failed:" headline and no same-mode Retry`,
      card
    );
  } finally {
    refusal?.end();
    if (alive(claude)) session.thaw(claude);
  }
}

/**
 * The given-up group, the live-view part (c-not-lost-local): what the live row and the card show of
 * a person's Send or a card whose every offer Claude Code drops for good, and of a card the bridge
 * holds back legacy_unknown, with a failed first post owed and posted again.
 */
export async function givenUpView(ctx: RowContext): Promise<void> {
  await parts(ctx, [
    ["hook-block", (facts) => givenUpSend(ctx, facts, "hook-block", ["hook"])],
    ["prompt-check", (facts) => givenUpSend(ctx, facts, "prompt-check", ["prompt_check"])],
    [
      "mixed",
      (facts) => givenUpSend(ctx, facts, "mixed", ["prompt_check", "prompt_check", "hook"]),
    ],
    ["owed-live", (facts) => owedGivenUp(ctx, facts, false)],
    ["owed-at-start", (facts) => owedGivenUp(ctx, facts, true)],
    ["card-hook", (facts) => cardGivenUp(ctx, facts)],
    ["card-cannot-tell", (facts) => cardCannotTell(ctx, facts)],
  ]);
}
