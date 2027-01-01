import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { jetstreamManager } from "@nats-io/jetstream";
import type { DispatchGate, DispatchState } from "./host-records-dispatch-gate";
import type { Relay } from "./host-records-relay-wire";
import { type Json, Refusal, record, until } from "./host-records-runtime";

const STREAM = "ENVOY_NOTIFICATIONS";
const QUIET_MS = 5_000;
/** Well within the ten seconds that a host waits for the answer to its question for a turn. */
const ASKING_MS = 2_000;
const LATER_MAIL_MS = 45_000;
/** Up to four messages stand before the later one, and each waits 20 s for a Dispatch that does not answer. */
const BEHIND_LATE_MAIL_MS = 110_000;
/** Longer than the five minutes after which Dispatch sends what its first try missed. */
const COMMENT_MS = 60_000;
const STAYS_BACK_MS = 45_000;
/** Longer than the minute in which Dispatch lets a session take a message as the person's own words. */
const OVER_THE_MINUTE_MS = 150_000;
const KILL_TRIES = 10;
const CARD = /^envoy:$/m;

/** A running session of one host. */
export interface CopySession {
  readonly relay: Relay;
  readonly id: string;
  readonly dir: string;
  readonly tag: (label: string) => string;
  /** The text of each row that shows the words, in order. */
  readonly rows: (words: string) => Promise<readonly string[]>;
  /** Kills the host and starts it again on the same session and build. */
  readonly restart: () => Promise<void>;
  /** Reads or changes the scratch Dispatch's own database. */
  readonly sql: (statement: string) => Promise<Json[]>;
  readonly capture: (label: string) => Promise<void>;
  /** What a person types to run a command that counts its runs, on a host that has such commands. */
  readonly command?: {
    /** Two marks that the session has a command for. */
    readonly marks: readonly [string, string];
    readonly text: (mark: string) => string;
    readonly ran: (mark: string) => number;
  };
  readonly compact?: {
    readonly text: (mark: string) => string;
    readonly count: () => Promise<readonly [number, number]>;
    readonly control: (mark: string, send: () => Promise<void>) => Promise<void>;
  };
}

/** A session that starts on the released build. */
export interface UpgradedSession extends CopySession {
  /** Starts a turn that the model holds until `release`, on a host that takes a Stop from Dispatch. */
  readonly works?: () => Promise<{
    readonly turnId: string;
    readonly release: () => void;
    /** Waits until the host itself holds a message that came during the turn, where a Stop needs that. */
    readonly holds?: () => Promise<void>;
  }>;
  /** Kills the host in the middle of what it does, runs `between`, and starts it on this build. */
  readonly upgrade: (between: () => void) => Promise<void>;
  /** Keeps a person's command from its end, on a host that has such commands. */
  readonly holdCommand?: (mark: string) => void;
  readonly releaseCommand?: (mark: string) => void;
}

/** A session whose host can be stopped as soon as its conversation holds a row. */
export interface CorrectedSession extends CopySession {
  /** Runs `send`, and returns once the host stands still at the row of `words`. */
  readonly stopAtTheRow: (words: string, send: () => Promise<Json>) => Promise<Json>;
  readonly isRecorded: (delivery: Json) => Promise<boolean>;
}

/** A session that reaches Dispatch by a route of its own. */
export interface RoutedSession extends CopySession {
  readonly gate: DispatchGate;
  /** Starts a turn that the model holds until the returned function is called. */
  readonly works: () => Promise<() => void>;
  /** The session's records, as they are saved. */
  readonly records: () => Promise<string>;
  /** Kills the host, runs `between`, and starts it again on the same session. */
  readonly revive: (between: () => Promise<void>) => Promise<void>;
  /** The host takes a message that it had begun with as the person's own words, where Dispatch still lets it. */
  readonly takesLate?: true;
}

type Mode = "steer" | "aside" | "btw";

export interface Sent {
  readonly id: string;
  readonly delivery: Json;
}

function attemptOf({ data }: Json): number {
  const { payload } = JSON.parse(data) as Json;
  const { delivery } = (typeof payload === "string" ? JSON.parse(payload) : payload) as Json;
  return delivery.attempt;
}

/** Sends a person's message, and returns it with the frame that holds `marker`. */
async function send(
  { relay, id: target }: CopySession,
  body: string,
  mode: Mode,
  marker = body
): Promise<Sent> {
  const floor = relay.deliveries.length;
  const { id } = await relay.person(target, body, mode);
  return { id, delivery: await relay.delivery(target, marker, floor) };
}

/**
 * Sends the message again as a person does, and returns the frame of the new attempt.
 * The stream drops a Retry in the mode of an earlier attempt as a duplicate, so its frame, made from the first one's, is handed to the host itself.
 */
async function retry(
  session: CopySession,
  { id: message, delivery: first }: Sent,
  mode: Mode,
  changed: (data: string) => string = (data) => data
): Promise<Json> {
  const { relay, id: target } = session;
  await relay.offers(target, mode);
  const floor = relay.deliveries.length;
  const { attempt, duplicate } = await relay.retryPerson(message, mode);
  return duplicate === true
    ? relay.deliverDirectly(target, changed(relay.laterAttempt(first.data, attempt)))
    : attemptAt(session, message, attempt, floor);
}

/** The frame of one attempt of a message that came to the session since `floor`. */
function attemptAt(
  { relay, id: target }: CopySession,
  message: string,
  attempt: number,
  floor: number
): Promise<Json> {
  return until(`attempt ${attempt} of ${message} at the session`, () =>
    relay.deliveries
      .slice(floor)
      .find(
        (row) =>
          row.session === target && row.data.includes(message) && attemptOf(row) === attempt
      )
  );
}

function cardsOf(rows: readonly string[]): number {
  return rows.filter((text) => CARD.test(text)).length;
}

async function brought(session: CopySession, deliveries: readonly Json[]): Promise<void> {
  for (const delivery of deliveries)
    await session.relay.done(await session.relay.redeliver(delivery));
  await Bun.sleep(QUIET_MS);
}

/** What Dispatch tells the sender of a message: the state and the reason of each attempt, and each reply. */
async function toldOf({ relay, sql }: CopySession, id: string): Promise<Json> {
  assert(/^[0-9a-f-]{36}$/.test(id));
  const attempts = await sql(
    `select row_to_json(t) from (select attempt, delivery, state, error from public.message_deliveries where message_id = '${id}' order by attempt) t`
  );
  const { replies = [] } = await relay.messageThread(id);
  return {
    attempts,
    replies: (replies as Json[])
      .filter(({ in_reply_to }) => in_reply_to === id)
      .map(({ body }) => body),
  };
}

/** Sends a message to a working agent, and takes it back with a Stop on the released build. */
async function takenBack(
  session: CopySession,
  works: NonNullable<UpgradedSession["works"]>,
  words: string
): Promise<Sent> {
  const { relay, id: target } = session;
  const stopWatch = relay.watchTurns(target);
  let sent: Sent;
  try {
    const { turnId, release, holds } = await works();
    sent = await send(session, words, "steer");
    await holds?.();
    const answer = await relay.interrupt(target, turnId);
    release();
    assert.deepEqual(
      { outcome: answer.outcome, withdrawn: answer.withdrawn },
      { outcome: "stopped", withdrawn: [sent.id] },
      "The released build's Stop did not take the message back"
    );
  } finally {
    stopWatch();
  }
  await relay.done(sent.delivery);
  assert.equal((await session.rows(words)).length, 0, "The message that a Stop took back shows");
  return sent;
}

/** After an upgrade a person sends messages of the released build again, in the other of Send and Aside. */
export async function otherModeAfterTheUpgrade(session: UpgradedSession): Promise<void> {
  const { relay, id: target, tag } = session;
  const shown: { words: string; id: string; delivery: Json; mode: Mode; other: Mode }[] = [];
  for (const [mode, other] of [
    ["steer", "aside"],
    ["aside", "steer"],
  ] as const) {
    const words = tag(`shown-as-${mode}`);
    const sent = await send(session, words, mode);
    await relay.done(sent.delivery);
    await until(
      `the released build to show the ${mode}`,
      async () => ((await session.rows(words)).length === 1 ? true : undefined),
      120_000
    );
    shown.push({ words, ...sent, mode, other });
  }
  const asked: { words: string; id: string; delivery: Json; stood: number; other: Mode }[] = [];
  for (const other of ["steer", "aside"] as const) {
    const words = tag(`asked-then-${other}`);
    const { id, delivery } = await send(session, words, "btw");
    await relay.done(delivery);
    asked.push({ words, id, delivery, stood: (await session.rows(words)).length, other });
  }

  const words = tag("taken-back");
  const taken = session.works === undefined ? undefined : await takenBack(session, session.works, words);
  if (taken !== undefined) {
    const between = tag("after-the-stop");
    const next = await send(session, between, "steer");
    await relay.done(next.delivery);
    await until(
      "the released build to show a message after the Stop",
      async () => ((await session.rows(between)).length === 1 ? true : undefined),
      120_000
    );
  }

  const mark = session.command?.marks[0] ?? "";
  let started: Sent | undefined;
  if (session.command !== undefined) {
    const { text, ran } = session.command;
    session.holdCommand?.(mark);
    started = await send(session, text(mark), "steer", mark);
    const { id: command } = started;
    await until("the released build to run the command", () =>
      ran(mark) === 1 ? true : undefined
    ).finally(async () => {
      const thread = await relay.messageThread(command);
      record(join(session.dir, "released-command.jsonl"), {
        ran: ran(mark),
        attempts: thread.message.deliveries,
        replies: thread.replies,
      });
    });
  }
  await session.capture("released");
  const commandRows = started === undefined ? 0 : (await session.rows(mark)).length;
  await session.upgrade(() => session.releaseCommand?.(mark));

  const later: Json[] = [];
  const again = async (sent: Sent, mode: Mode): Promise<void> => {
    const delivery = await retry(session, sent, mode);
    await relay.done(delivery);
    later.push(delivery);
  };
  for (const each of [...shown, ...asked]) await again(each, each.other);
  if (taken !== undefined) await again(taken, "aside");
  if (started !== undefined) await again(started, "aside");
  await Bun.sleep(QUIET_MS);

  const seen = async (): Promise<Json> => ({
    shown: await Promise.all(shown.map(async (each) => (await session.rows(each.words)).length)),
    asked: await Promise.all(
      asked.map(async (each) => (await session.rows(each.words)).length - each.stood)
    ),
    taken: taken === undefined ? null : (await session.rows(words)).length,
    command:
      session.command === undefined || started === undefined
        ? null
        : { ran: session.command.ran(mark), rows: (await session.rows(mark)).length - commandRows },
  });
  const told = async (): Promise<Json> => ({
    told: await Promise.all(shown.map(({ id }) => toldOf(session, id))),
  });
  const note = (step: string, counts: Json): void =>
    record(join(session.dir, "other-mode-after-the-upgrade.jsonl"), { step, ...counts });
  const [counts, answers] = [await seen(), await told()];
  note("sent-again", { ...counts, ...answers });
  assert.deepEqual(
    { shown: counts.shown, asked: counts.asked, taken: counts.taken ?? 1, ran: counts.command?.ran ?? 1 },
    { shown: [1, 1], asked: [1, 1], taken: 1, ran: 1 },
    "A message of the released build that was sent again in the other mode"
  );
  await session.capture("sent-again");
  await session.restart();
  await brought(session, later);
  const [after, laterAnswers] = [await seen(), await told()];
  note("restarted", { ...after, ...laterAnswers });
  assert.deepEqual(after, counts, "After a restart a copy of a Retry showed or ran again");
  assert.deepEqual(
    laterAnswers,
    answers,
    "After a restart the sender of a hidden Retry was told something else"
  );
}

/** A session on the released build that reaches Dispatch by a route of its own. */
export interface TakenSession extends CopySession {
  readonly gate: DispatchGate;
  /** Brings the host to the point of the kill. Without it, that is the question to Dispatch for the turn. */
  readonly take?: (
    words: string,
    mode: "steer" | "aside"
  ) => Promise<Sent & { readonly words?: string }>;
  /** What the released build had noted of a message, read after the kill. */
  readonly notes?: (messageId: string) => Json;
  /** Kills the host, runs `between`, and starts it on this build. */
  readonly upgrade: (between: () => Promise<void>) => Promise<void>;
}


/** A running session of a host that takes a Stop from Dispatch. */
export interface StoppableSession extends CopySession {
  readonly works: NonNullable<UpgradedSession["works"]>;
}

/**
 * The agent works, a person sends a message and sends it again in another mode, and then presses Stop.
 * Dispatch must not say of an attempt that it was taken back while the conversation holds it.
 */
export async function retriedThenStopped(session: StoppableSession): Promise<void> {
  const { relay, id: target, dir, tag } = session;
  const contradictions: string[] = [];
  for (const [first, other] of [
    ["steer", "aside"],
    ["aside", "steer"],
    ["steer", "btw"],
  ] as const) {
    const words = tag(`${first}-then-${other}-then-stop`);
    const { turnId, release } = await session.works();
    const sent = await send(session, words, first);
    await until("the session to take the first attempt", async () =>
      ((await relay.messageThread(sent.id)).message.deliveries as Json[]).some(
        ({ accepted_at: at }) => at != null
      )
        ? true
        : undefined
    );
    await Bun.sleep(QUIET_MS);
    const { attempt: second, duplicate } = await relay.retryPerson(sent.id, other);
    assert(duplicate !== true, "The stream dropped the Retry in the other mode");
    await until(`attempt ${second} at the session`, () =>
      relay.deliveries.find(
        (row) => row.session === target && row.data.includes(sent.id) && attemptOf(row) === second
      )
    );
    if (other === "btw")
      await until("the answer of the side question", async () =>
        ((await relay.messageThread(sent.id)).message.deliveries as Json[]).some(
          ({ attempt, reply_id: reply }) => attempt === second && reply != null
        )
          ? true
          : undefined
      );
    await Bun.sleep(QUIET_MS);
    const beforeTheStop = (await session.rows(words)).length;
    const answer = await relay.interrupt(target, turnId);
    release();
    await Bun.sleep(STAYS_BACK_MS);
    const rows = await session.rows(words);
    const { message } = await relay.messageThread(sent.id);
    const attempts = message.deliveries as Json[];
    const taken = attempts.findLast(({ accepted_at: at }) => at != null)?.attempt;
    const shown = rows.map((text) =>
      CARD.test(text) ? Number(/^ *attempt: (\d+)$/m.exec(text)?.[1] ?? 1) : taken
    );
    const told = attempts.map(({ attempt, delivery, state, error, reply_id, accepted_at, withdrawn_at }) => ({
      attempt,
      delivery,
      state,
      error,
      isAccepted: accepted_at != null,
      isWithdrawn: withdrawn_at != null,
      isAnswered: reply_id != null,
      isShown: shown.includes(attempt),
    }));
    record(join(dir, "retried-then-stopped.jsonl"), {
      first,
      other,
      beforeTheStop,
      outcome: answer.outcome,
      isNamed: answer.withdrawn?.includes(sent.id) ?? null,
      told,
    });
    for (const { attempt, isWithdrawn, isShown, isAnswered } of told)
      if (isWithdrawn && (isShown || isAnswered))
        contradictions.push(`${first}, then ${other}: attempt ${attempt} is told as taken back, and the agent had it`);
    await session.capture(`${first}-then-${other}`);
  }
  assert.deepEqual(contradictions, [], "Dispatch says of a message that a Stop took it back, and the agent has it");
}

/**
 * The agent works, a person sends a message, and presses Stop while the host still waits for Dispatch's yes to take it.
 * Once the question has not reached Dispatch yet, and once only the answer is on its way.
 * The Stop's answer names the message, Dispatch keeps it as taken back, and it never shows.
 */
export async function stoppedWhileAsking(
  session: StoppableSession & { readonly gate: DispatchGate }
): Promise<void> {
  const { relay, id: target, dir, tag, gate } = session;
  const seen: Json[] = [];
  const kept: { readonly words: string; readonly delivery: Json }[] = [];
  for (const state of ["holds-accepts", "answers-accepts-late"] as const)
    for (const mode of ["steer", "aside"] as const) {
      const words = tag(`${state}-${mode}`);
      const { turnId, release } = await session.works();
      gate.become(state);
      const sent = await send(session, words, mode);
      await until("the host to ask Dispatch for the turn", () =>
        gate.accepts.includes(sent.id) ? true : undefined
      );
      await Bun.sleep(ASKING_MS);
      let isAnswered = false;
      const stopping = relay.interrupt(target, turnId).finally(() => {
        isAnswered = true;
      });
      await Bun.sleep(ASKING_MS);
      const cameBeforeTheYes = isAnswered;
      gate.become("open");
      const answer = await stopping;
      release();
      await Bun.sleep(STAYS_BACK_MS);
      const { message } = await relay.messageThread(sent.id);
      const [attempt] = message.deliveries as Json[];
      const result = {
        state,
        mode,
        cameBeforeTheYes,
        outcome: answer.outcome,
        isNamed: answer.withdrawn?.includes(sent.id) ?? null,
        isAccepted: attempt?.accepted_at != null,
        isWithdrawn: attempt?.withdrawn_at != null,
        error: attempt?.error,
        rows: (await session.rows(words)).length,
      };
      seen.push(result);
      record(join(dir, "stopped-while-asking.jsonl"), result);
      kept.push({ words, delivery: sent.delivery });
      await session.capture(`${state}-${mode}`);
    }
  await session.restart();
  await brought(
    session,
    kept.map(({ delivery }) => delivery)
  );
  for (const { words } of kept)
    assert.equal((await session.rows(words)).length, 0, "A message that a Stop took back shows after a restart");
  assert.deepEqual(
    seen.map(({ outcome, isNamed, isWithdrawn, rows }) => ({ outcome, isNamed, isWithdrawn, rows })),
    seen.map(() => ({ outcome: "stopped", isNamed: true, isWithdrawn: true, rows: 0 })),
    "A Stop did not take back a message whose turn the host was asking for"
  );
}

/**
 * The released build notes a person's message before it asks Dispatch for the turn, and is killed right there.
 * Nobody has seen the message, so after the upgrade a Retry of it must not end hidden.
 * Once the first send comes again beside the Retry, and once the stream no longer has it, so that only the Retry can show the words.
 * The stream drops a Retry in the same mode, so its frame is handed to the host itself.
 */
export async function killedAtTheTake(
  open: (name: string) => Promise<TakenSession>,
  dir: string
): Promise<void> {
  const seen: Json[] = [];
  for (const isFirstGone of [true, false])
    for (const [first, other] of [
      ["steer", "aside"],
      ["aside", "steer"],
      ["steer", "steer"],
      ["aside", "aside"],
    ] as const) {
      const session = await open(`${first}-then-${other}-${isFirstGone ? "alone" : "beside-the-first"}`);
      const { relay, id: target, gate, tag } = session;
      let words = tag(`taken-as-${first}`);
      let sent: Sent;
      if (session.take === undefined) {
        gate.become("silent");
        sent = await send(session, words, first);
        await until("the released build to ask Dispatch for the turn", () =>
          gate.accepts.includes(sent.id) ? true : undefined
        );
        assert.equal((await session.rows(words)).length, 0, "The message showed before the kill");
      } else {
        const taken = await session.take(words, first);
        words = taken.words ?? words;
        sent = taken;
      }
      const floor = relay.deliveries.length;
      let answer: Json = {};
      let notes: Json | null = null;
      await session.upgrade(async () => {
        notes = session.notes?.(sent.id) ?? null;
        gate.become("open");
        if (isFirstGone) {
          const { streams } = await jetstreamManager(relay.connection);
          const sequence = Number([sent.delivery.headers["Envoy-Stream-Seq"]].flat()[0]);
          assert(await streams.deleteMessage(STREAM, sequence), "The stream kept the first send");
        }
        answer = await relay.retryPerson(sent.id, other);
      });
      const { attempt } = answer;
      const copies = (number: number): Json[] =>
        relay.deliveries
          .slice(floor)
          .filter(
            (row) =>
              row.session === target && row.data.includes(sent.id) && attemptOf(row) === number
          );
      if (first === other)
        await relay.deliverDirectly(target, relay.laterAttempt(sent.delivery.data, attempt));
      const ended = await until(
        `the session to settle attempt ${attempt} of ${sent.id}`,
        () =>
          copies(attempt).find((row) => relay.answers(row).some(({ data }) => data === "done")),
        120_000
      );
      await Bun.sleep(QUIET_MS);
      const rows = await session.rows(words);
      await Bun.sleep(LATER_MAIL_MS);
      const later = (await session.rows(words)).length;
      const result = {
        first,
        other,
        isFirstGone,
        notes,
        isHandedDirectly: first === other,
        rowsWhenTheRetryEnded: rows.length,
        cards: cardsOf(rows),
        rowsLater: later,
        timesTheFirstCameAgain: copies(1).length,
      };
      seen.push(result);
      record(join(dir, "killed-at-the-take.jsonl"), result);
      await session.capture("retried");
      await session.restart();
      await brought(session, [ended]);
      assert.equal((await session.rows(words)).length, later, "After a restart a copy showed again");
    }
  assert.deepEqual(
    seen.filter(({ rowsLater, isFirstGone }) => rowsLater === 0 || rowsLater > (isFirstGone ? 1 : 2)),
    [],
    "A message that nobody had seen is hidden after the upgrade, or shows too often"
  );
}

interface Comment {
  readonly id: string;
  readonly old: string;
  readonly corrected: string;
  readonly editedAt: string;
  readonly first: Json;
}

/** A person's comment on an issue that mentions the session, which the agent has seen, and then its corrected words. */
async function correctedComment(
  session: CopySession,
  issue: string,
  label: string
): Promise<Comment> {
  const { relay, id: target, tag } = session;
  const [old, corrected] = [tag(`${label}-older`), tag(`${label}-corrected`)];
  const floor = relay.deliveries.length;
  await relay.offers(target, "steer");
  const { id } = await relay.commentIssue(issue, `dispatch://agent/${target} ${old}`);
  const first = await relay.delivery(target, old, floor, COMMENT_MS).catch(async (error) => {
    const kept = await fetch(`${relay.rig.dispatch}/api/v1/comments/${id}`, {
      headers: { "X-Dispatch-User": "host-records-proof" },
      signal: AbortSignal.timeout(30_000),
    }).then((response) => response.text(), String);
    record(join(session.dir, "comment-without-a-frame.jsonl"), { at: Date.now(), id, target, kept });
    throw error;
  });
  await relay.done(first);
  assert.equal((await session.rows(old)).length, 1, "The person's comment did not show once");
  const response = await fetch(`${relay.rig.dispatch}/api/v1/comments/${id}`, {
    method: "PATCH",
    headers: { "content-type": "application/json", "X-Dispatch-User": "host-records-proof" },
    body: JSON.stringify({ body: `dispatch://agent/${target} ${corrected}` }),
    signal: AbortSignal.timeout(30_000),
  });
  const raw = await response.text();
  assert(response.ok, `PATCH of comment ${id}: HTTP ${response.status}: ${raw}`);
  const { edited_at: editedAt } = JSON.parse(raw) as Json;
  assert(typeof editedAt === "string", "Dispatch gave the correction no time");
  return { id, old, corrected, editedAt, first };
}

/** The frame of a person's message as Dispatch would send it after the words were corrected. */
export function withCorrection(
  delivery: Json,
  body: string,
  editedAt: string,
  additions: Json = {}
): string {
  const envelope = JSON.parse(delivery.data) as Json;
  const isText = typeof envelope.payload === "string";
  const payload = (isText ? JSON.parse(envelope.payload) : envelope.payload) as Json;
  const inner = (payload.event ?? payload).payload as Json | undefined;
  assert(typeof inner?.body === "string", "The person's frame does not hold the words where expected");
  inner.body = body;
  inner.edited_at = editedAt;
  return JSON.stringify({
    ...envelope,
    ...additions,
    payload: isText ? JSON.stringify(payload) : payload,
  });
}

/** Sends the corrected comment again. A Retry that the stream drops as a duplicate is handed to the host itself. */
async function retryComment(session: CopySession, comment: Comment, mode: Mode): Promise<Json> {
  const { relay, id: target } = session;
  const floor = relay.deliveries.length;
  const { attempt, duplicate } = await relay.post(
    relay.rig.dispatch,
    `/api/v1/comments/${comment.id}/deliveries`,
    { delivery: mode },
    true
  );
  assert(attempt > 1, `Dispatch gave the Retry the attempt ${attempt}`);
  if (duplicate !== true)
    return relay.delivery(target, comment.corrected, floor, COMMENT_MS);
  const data = relay.laterAttempt(comment.first.data, attempt);
  return relay.deliverDirectly(
    target,
    withCorrection({ data }, `dispatch://agent/${target} ${comment.corrected}`, comment.editedAt)
  );
}

/** Corrects a direct message while the relay still holds it, and then brings the copies that carry the correction. */
async function correctedBeforeTaken(
  session: CopySession,
  label: string,
  old: string,
  corrected: string,
  marker: string
): Promise<{ readonly copies: readonly Json[]; readonly taken: Json }> {
  const { relay, id: target } = session;
  const release = await relay.holdMail(target);
  const floor = relay.deliveries.length;
  const { id } = await relay.person(target, old, "steer");
  assert(/^[0-9a-f-]{36}$/.test(id));
  const [row] = await session.sql(
    `with edited as (update public.messages set body = '${corrected.replaceAll("'", "''")}', edited_at = now() where id = '${id}' returning edited_at) select row_to_json(edited) from edited`
  );
  assert(row?.edited_at, "Dispatch's database did not take the corrected words");
  await release();
  const taken = await until(`the ${label} at the session`, () =>
    relay.deliveries
      .slice(floor)
      .find(({ session: at, data }) => at === target && data.includes(id))
  );
  await relay.done(taken);
  await Bun.sleep(QUIET_MS);
  record(join(session.dir, "corrected-words.jsonl"), {
    step: `${label}-taken`,
    rowsOfTheOlder: (await session.rows(old)).length,
    rowsOfTheCorrected: (await session.rows(marker)).length,
  });
  const event = randomUUID();
  const editedAt = new Date(row.edited_at).toISOString();
  const copy = await relay.deliverDirectly(
    target,
    withCorrection(taken, corrected, editedAt, {
      event_id: event,
      source_event_id: event,
    })
  );
  await relay.done(copy);
  const again = await retry(session, { id, delivery: taken }, "steer", (data) =>
    withCorrection({ data }, corrected, editedAt)
  );
  await relay.done(again);
  await Bun.sleep(QUIET_MS);
  return { copies: [copy, again], taken };
}

/** A person corrects the words of a message, after the agent saw it and before the session took it. */
export async function correctedWords(session: CorrectedSession): Promise<void> {
  const { relay, tag } = session;
  const note = (step: string, counts: Json): void =>
    record(join(session.dir, "corrected-words.jsonl"), { step, ...counts });
  const issue = await relay.ensureIssue("CORR", "Corrected words of a person");

  const count = async ({ old, corrected }: Comment): Promise<Json> => ({
    older: (await session.rows(old)).length,
    corrected: (await session.rows(corrected)).length,
  });
  for (const mode of ["steer", "aside"] as const) {
    const seen = await correctedComment(session, issue, `seen-${mode}`);
    const retried = await retryComment(session, seen, mode);
    await relay.done(retried);
    await until(
      "the corrected words to show",
      async () => ((await session.rows(seen.corrected)).length === 1 ? true : undefined),
      60_000
    );
    await brought(session, [seen.first, retried]);
    const counts = await count(seen);
    note(`seen-then-${mode}`, counts);
    assert.deepEqual(
      counts,
      { older: 1, corrected: 1 },
      "A corrected message that the agent had seen"
    );
  }

  let isBetween = false;
  for (let turn = 1; turn <= KILL_TRIES && !isBetween; turn += 1) {
    const cut = await correctedComment(session, issue, `cut-${turn}`);
    const at = await session.stopAtTheRow(cut.corrected, () => retryComment(session, cut, "steer"));
    isBetween = !(await session.isRecorded(at));
    await session.restart();
    await brought(session, [at]);
    const standing = await count(cut);
    assert.deepEqual(
      standing,
      { older: 1, corrected: 1 },
      "After a kill at its row a corrected message showed again"
    );
    await brought(session, [cut.first]);
    const after = await count(cut);
    note(isBetween ? "killed-before-the-record" : "killed-after-the-record", after);
    assert.equal(after.corrected, 1, "The older words brought the corrected ones back");
    assert(
      after.older === 1 || (isBetween && after.older === 2),
      `The older words show ${after.older} times`
    );
  }
  assert(isBetween, "No kill came between the corrected row and its record");

  const post = [tag("post-older"), tag("post-corrected")] as const;
  const letGo = await relay.holdMail(session.id);
  const floor = relay.deliveries.length;
  const { id: comment } = await relay.commentIssue(issue, `dispatch://agent/${session.id} ${post[0]}`);
  const patched = await fetch(`${relay.rig.dispatch}/api/v1/comments/${comment}`, {
    method: "PATCH",
    headers: { "content-type": "application/json", "X-Dispatch-User": "host-records-proof" },
    body: JSON.stringify({ body: `dispatch://agent/${session.id} ${post[1]}` }),
    signal: AbortSignal.timeout(30_000),
  });
  assert(patched.ok, `PATCH of comment ${comment}: HTTP ${patched.status}`);
  const { edited_at: postEditedAt } = (await patched.json()) as Json;
  await letGo();
  const early = await until("the post at the session", () =>
    relay.deliveries
      .slice(floor)
      .find((row) => row.session === session.id && row.data.includes(comment))
  );
  await relay.done(early);
  const event = randomUUID();
  const later = await relay.deliverDirectly(
    session.id,
    withCorrection(early, `dispatch://agent/${session.id} ${post[1]}`, postEditedAt, {
      event_id: event,
      source_event_id: event,
    })
  );
  await relay.done(later);
  await Bun.sleep(QUIET_MS);
  const postRows = [await session.rows(post[0]), await session.rows(post[1])] as const;
  note("untaken-post", {
    older: postRows[0].length,
    corrected: postRows[1].length,
    cards: cardsOf(postRows.flat()),
  });
  assert.equal(cardsOf(postRows.flat()), postRows.flat().length, "A post on an issue is not a card");
  assert(
    postRows[0].length <= 1 && postRows[1].length >= 1 && postRows[1].length <= 2,
    "A post that was corrected before the session had it"
  );

  const [old, corrected] = [tag("untaken-older"), tag("untaken-corrected")];
  const direct = await correctedBeforeTaken(session, "untaken", old, corrected, corrected);
  const rows = await session.rows(corrected);
  note("untaken-copies", { older: (await session.rows(old)).length, corrected: rows.length, cards: cardsOf(rows) });
  assert.equal((await session.rows(old)).length, 0, "The agent got the words from before the correction");
  assert(rows.length === 1 || rows.length === 2, `The corrected words show ${rows.length} times`);
  const isAsWritten = rows.length - cardsOf(rows) === 1;

  const replays = [early, later, ...direct.copies];
  if (session.command !== undefined) {
    const { marks, text, ran } = session.command;
    const [first, second] = marks;
    const command = await correctedBeforeTaken(session, "command", text(first), text(second), second);
    replays.push(...command.copies);
    note("command-copies", { older: ran(first), corrected: ran(second) });
    assert.deepEqual(
      { older: ran(first), corrected: ran(second) },
      { older: 0, corrected: 1 },
      "A corrected command"
    );
    await session.restart();
    await brought(session, replays);
    assert.deepEqual(
      { older: ran(first), corrected: ran(second) },
      { older: 0, corrected: 1 },
      "A corrected command ran again after a restart"
    );
  } else {
    await session.restart();
    await brought(session, replays);
  }
  const last = (await session.rows(corrected)).length;
  note("restarted", { corrected: last });
  assert(last <= 2, `After a restart the corrected words show ${last} times`);
  await session.capture("corrected");
  assert(isAsWritten, "The words that were corrected before the session took them show once more, and not as a card");
}

/** A Retry under a key of its own, which names the attempt, is new, also with the same words. One under the first key is a repeat. */
export async function retryWithItsOwnKey(session: CopySession): Promise<void> {
  const { relay, id: target, tag } = session;
  const issue = await relay.ensureIssue("OWNK", "Retries with a key of their own");
  const kinds = {
    message: async (words: string) => {
      const { id, delivery } = await send(session, words, "steer");
      return { id, first: delivery, again: () => relay.retryPerson(id, "steer") };
    },
    comment: async (words: string) => {
      const floor = relay.deliveries.length;
      const { id } = await relay.commentIssue(issue, `dispatch://agent/${target} ${words}`);
      return {
        id,
        first: await relay.delivery(target, words, floor),
        again: () =>
          relay.post(
            relay.rig.dispatch,
            `/api/v1/comments/${id}/deliveries`,
            { delivery: "steer" },
            true
          ),
      };
    },
  };
  const { streams } = await jetstreamManager(relay.connection);
  const all: { words: string; frames: Json[] }[] = [];
  const payloadOf = (envelope: Json): Json =>
    typeof envelope.payload === "string" ? JSON.parse(envelope.payload) : envelope.payload;
  const headerOf = (frame: Json, name: string): string | undefined =>
    [frame.headers[name]].flat()[0];
  const isProbe = (frame: Json): boolean =>
    frame.data === "" && headerOf(frame, "Envoy-Probe") === "1";
  for (const [kind, sendFirst] of Object.entries(kinds)) {
    const words = tag(`own-key-${kind}`);
    const { id, first, again } = await sendFirst(words);
    await relay.done(first);
    await Bun.sleep(QUIET_MS);
    const counts = [(await session.rows(words)).length];
    const firstKey = (JSON.parse(first.data) as Json).dedupe_key;
    if (attemptOf(first) !== 1 || typeof firstKey !== "string" || firstKey === "")
      throw new Refusal(`The first delivery of ${kind} ${id} is no attempt 1 with a key`);
    const floor = relay.deliveries.length;
    const controlled: Json[] = [];
    const native: { attempt: number; sequence: number; data: string }[] = [];
    const frames: Json[] = [first];
    const note = (step: string, facts: Json): void =>
      record(join(session.dir, "retry-with-its-own-key.jsonl"), { kind, step, id, ...facts });
    const targetFrames = (): Json[] =>
      relay.deliveries.slice(floor).filter((frame) => {
        if (frame.session !== target || isProbe(frame) || !frame.data.includes(id)) return false;
        const envelope = JSON.parse(frame.data) as Json;
        return envelope.source === "dispatch" && payloadOf(envelope)?.event?.payload?.id === id;
      });
    const describe = (frame: Json): Json => {
      const envelope = JSON.parse(frame.data) as Json;
      return {
        at: frame.at,
        reply: frame.reply,
        event: envelope.event_id,
        key: envelope.dedupe_key,
        attempt: payloadOf(envelope).delivery?.attempt,
        stream: headerOf(frame, "Envoy-Stream-Id"),
        sequence: headerOf(frame, "Envoy-Stream-Seq"),
      };
    };
    const inventory = (step: string, expected: readonly Json[]): void => {
      const actual = targetFrames();
      note(step, {
        actual: actual.map(describe),
        expected: expected.map(describe),
        probes: relay.deliveries
          .slice(floor)
          .filter((frame) => frame.session === target && isProbe(frame)).length,
      });
      if (
        actual.length !== expected.length ||
        actual.some((frame, index) => frame.reply !== expected[index]!.reply)
      )
        throw new Refusal(`Uncontrolled delivery of ${kind} ${id} during ${step}`);
    };
    const requestAttempt = async (wanted: number): Promise<Json> => {
      const before = (await streams.info(STREAM)).state.last_seq;
      const answer = await again();
      note("authorized-retry", { wanted, answer, afterSequence: before });
      if (
        answer.attempt !== wanted ||
        answer[`${kind}_id`] !== id ||
        answer.session_id !== target ||
        answer.state !== "sent" ||
        typeof answer.duplicate !== "boolean"
      )
        throw new Refusal(
          `Dispatch did not send attempt ${wanted} of ${kind} ${id}: ${JSON.stringify(answer)}`
        );
      inventory(`attempt-${wanted}-held`, controlled);
      if (answer.duplicate) return JSON.parse(relay.laterAttempt(first.data, wanted)) as Json;
      let sequence = before + 1;
      const stored = await until(`Envoy to store attempt ${wanted} of ${id}`, async () => {
        const last = (await streams.info(STREAM)).state.last_seq;
        for (; sequence <= last; sequence++) {
          const message = await streams.getMessage(STREAM, { seq: sequence });
          if (message?.subject !== `notifications.agent.${target}`) continue;
          const data = message.string();
          if (!data.includes(id)) continue;
          const envelope = JSON.parse(data) as Json;
          const payload = payloadOf(envelope);
          if (
            envelope.source === "dispatch" && payload?.event?.payload?.id === id &&
            payload.delivery?.attempt === wanted
          )
            return { envelope, sequence, data };
        }
        return undefined;
      });
      const { envelope } = stored;
      note("publisher-envelope-held", { attempt: wanted, sequence: stored.sequence, envelope });
      if (
        envelope.event_id !== answer.envelope_id ||
        envelope.dedupe_key !== `${firstKey}:${wanted}`
      )
        throw new Refusal(
          `Envoy's attempt ${wanted} of ${kind} ${id} is not the one that Dispatch named, with a key of its own`
        );
      native.push({ attempt: wanted, sequence: stored.sequence, data: stored.data });
      inventory(`attempt-${wanted}-captured`, controlled);
      return envelope;
    };
    const settle = async (step: string, delivery: Json): Promise<readonly string[]> => {
      frames.push(delivery);
      const { at, data } = await relay.done(delivery);
      await Bun.sleep(QUIET_MS);
      const rows = await session.rows(words);
      note(step, {
        delivery: describe(delivery),
        settlement: { at, data },
        rows: rows.length,
        cards: cardsOf(rows),
      });
      return rows;
    };
    const inject = async (step: string, envelope: Json): Promise<readonly string[]> => {
      const delivery = await relay.deliverDirectly(target, JSON.stringify(envelope));
      controlled.push(delivery);
      const rows = await settle(step, delivery);
      inventory(`${step}-settled`, controlled);
      return rows;
    };
    const releaseMail = await relay.holdMail(target);
    try {
      inventory("before-retry", controlled);
      const second = await requestAttempt(2);
      const ownRows = await inject("own-key-attempt-2", {
        ...second,
        dedupe_key: `${firstKey}:2`,
      });
      counts.push(ownRows.length);
      const third = await requestAttempt(3);
      const oldRows = await inject("first-key-attempt-3", {
        ...third,
        event_id: randomUUID(),
        source_event_id: randomUUID(),
        dedupe_key: firstKey,
      });
      counts.push(oldRows.length);
      note("counts", { counts });
      assert.deepEqual(
        counts,
        [1, 2, 2],
        `A ${kind} that was seen, its Retry with a key of its own, and one with the first key`
      );
      assert(CARD.test(ownRows[1]!), `The Retry of a ${kind} with a key of its own is no card`);
    } finally {
      await releaseMail();
    }
    const released: Json[] = [];
    for (const { attempt, sequence, data } of native) {
      const delivery = await relay.copyAt(target, sequence, floor);
      if (delivery.data !== data)
        throw new Refusal(`The held attempt ${attempt} of ${kind} ${id} left Envoy changed`);
      released.push(delivery);
      const rows = await settle(`native-attempt-${attempt}-released`, delivery);
      assert.equal(rows.length, 2, `Envoy's own copy of attempt ${attempt} of a ${kind} showed again`);
    }
    await Bun.sleep(QUIET_MS);
    inventory("released", [...controlled, ...released]);
    assert.equal((await session.rows(words)).length, 2, "Released native mail changed the row count");
    all.push({ words, frames });
  }
  await session.capture("retried");
  await session.restart();
  for (const { words, frames } of all) {
    await brought(session, frames);
    assert.equal((await session.rows(words)).length, 2, "After a restart a copy showed again");
  }
}

/** What stands of a late message and of the one behind it, while Dispatch is away and once it answers. */
/** The late messages of this run that showed once and not as a card. */
const notAsCards: string[] = [];

type LateOrder = "old" | "begun" | "begun-long";

async function lateEnds(
  session: RoutedSession,
  state: DispatchState,
  order: LateOrder,
  { id, late, after, floor, unchanged }: {
    id: string;
    late: string;
    after: string;
    floor: number;
    unchanged?: (step: string) => Promise<void>;
  }
): Promise<void> {
  const { relay, id: target, gate } = session;
  const from = Date.now();
  await until(
    "the later message to show while Dispatch is away",
    async () => ((await session.rows(after)).length === 1 ? true : undefined),
    BEHIND_LATE_MAIL_MS
  );
  const laterMs = Date.now() - from;
  const frames = (): Json[] =>
    relay.deliveries.slice(floor).filter((row) => row.session === target && row.data.includes(id));
  const awayMs = order === "begun-long" ? OVER_THE_MINUTE_MS : STAYS_BACK_MS;
  await Bun.sleep(Math.max(0, awayMs - laterMs));
  const away = {
    rows: (await session.rows(late)).length,
    frames: frames().length,
    isSettled: relay.answered(target, id, floor) !== undefined,
  };
  const note = (step: string, counts: Json): void =>
    record(join(session.dir, "late.jsonl"), { step, state, order, ...counts });
  note("away", { laterMs, ...away });
  await unchanged?.("away");
  assert(away.rows <= 1, `The late message shows ${away.rows} times while Dispatch is away`);
  assert.equal(
    away.isSettled,
    away.rows === 1,
    away.rows === 1
      ? "The late message shows, and Envoy still brings it"
      : "The late message was settled, and the agent never saw it"
  );
  gate.become("open");
  await relay.settled(target, id, floor, 180_000);
  const rows = await until(
    "the late message to show once Dispatch answers",
    async () => {
      const shown = await session.rows(late);
      return shown.length > 0 ? shown : undefined;
    },
    120_000
  );
  await Bun.sleep(QUIET_MS);
  const back = { rows: (await session.rows(late)).length, cards: cardsOf(rows) };
  note("back", { backMs: Date.now() - from, frames: frames().length, ...back });
  assert.equal(back.rows, 1, "The late message did not show once");
  if (order === "begun-long")
    assert.equal(back.cards, 1, "The message that came 150 seconds late is not a card");
  if (back.cards !== 1 && !(session.takesLate && order === "begun"))
    notAsCards.push(`${state}, ${order}: the person's own words, and no card`);
  assert.equal((await session.rows(after)).length, 1, "The later message showed again");
  await unchanged?.("recovered");
  await session.capture(`${order}-answered`);
  await session.restart();
  await brought(session, [frames().at(-1)!, await relay.delivery(target, after, floor)]);
  assert.deepEqual(
    [(await session.rows(late)).length, (await session.rows(after)).length],
    [1, 1],
    "After a restart the late message or the later one showed again"
  );
  await unchanged?.("restarted");
}

/**
 * A person's message comes late while Dispatch is away: once it is old, and once the host had begun with it before a kill.
 * In each state it also stays away for 150 seconds, with supported commands behind it that must not run.
 */
export async function lateWhileDispatchIsAway(
  session: RoutedSession,
  state: DispatchState
): Promise<void> {
  const { relay, id: target, gate, tag, compact } = session;
  if (compact !== undefined) {
    const mark = tag("dispatch-compact-control");
    const before = await compact.count();
    const floor = relay.deliveries.length;
    let sent: Json | undefined;
    await compact.control(mark, async () => {
      sent = await relay.person(target, compact.text(mark), "steer");
    });
    assert(sent !== undefined, "The /compact control was not sent through Dispatch");
    await relay.settled(target, sent.id, floor, 180_000);
    const thread = await relay.messageThread(sent.id);
    const after = await compact.count();
    const outcome = await until("Dispatch to hold the /compact control's outcome", () =>
      relay.commandOutcome(target, sent!.id)
    );
    record(join(session.dir, "late.jsonl"), { step: "compact-control", state, mark, before, after, outcome, thread });
    assert.deepEqual(after, before.map((count) => count + 1), "The Dispatch /compact control did not execute exactly once");
    assert.equal(outcome, "ran", "Dispatch does not say that the successful /compact control ran");
  }
  const [old, afterTheOld] = [tag("old"), tag("after-the-old-one")];
  const release = await relay.holdMail(target);
  let floor = relay.deliveries.length;
  const { id } = await relay.person(target, old, "steer");
  assert(/^[0-9a-f-]{36}$/.test(id));
  const [aged] = await session.sql(
    `with aged as (update public.message_deliveries set created_at = created_at - interval '2 minutes' where message_id = '${id}' returning attempt) select row_to_json(aged) from aged`
  );
  assert(aged?.attempt, "Dispatch's database holds no attempt of the message");
  await relay.agent(target, afterTheOld);
  gate.become(state);
  await release();
  await lateEnds(session, state, "old", { id, late: old, after: afterTheOld, floor });

  for (const order of ["begun", "begun-long"] as const) {
    const [begun, afterTheBegun] = [tag(order), tag(`after-the-${order}-one`)];
    floor = relay.deliveries.length;
    const goOn = await session.works();
    const sent = await send(session, begun, "steer");
    await until("the host to begin with the message", async () =>
      (await session.records()).includes(sent.id) ? true : undefined
    );
    assert.equal((await session.rows(begun)).length, 0, "The message showed before the kill");
    const [mark] = session.command?.marks ?? [];
    let command: Json | undefined;
    const compactMark = tag("late-compact");
    const compactBefore =
      order === "begun-long" && compact !== undefined ? await compact.count() : undefined;
    let compaction: Json | undefined;
    await session.revive(async () => {
      goOn();
      gate.become(state);
      if (order === "begun-long") {
        if (mark !== undefined)
          command = await relay.person(target, session.command!.text(mark), "steer");
        if (compact !== undefined)
          compaction = await relay.person(target, compact.text(compactMark), "steer");
      }
      await relay.agent(target, afterTheBegun);
    });
    const unchanged = async (step: string): Promise<void> => {
      if (order !== "begun-long") return;
      const ran = mark === undefined ? undefined : session.command!.ran(mark);
      const compactCount = compactBefore === undefined ? undefined : await compact!.count();
      record(join(session.dir, "late.jsonl"), {
        step: `late-commands-${step}`,
        state,
        command: command?.id,
        floor,
        ran,
        compact: compaction?.id,
        compactMark,
        compactBefore,
        compactCount,
      });
      if (ran !== undefined) assert.equal(ran, 0, "The late command executed");
      if (compactBefore !== undefined)
        assert.deepEqual(compactCount, compactBefore, "The late /compact executed");
    };
    await lateEnds(session, state, order, {
      id: sent.id,
      late: begun,
      after: afterTheBegun,
      floor,
      unchanged,
    });
    const commands: { id: string; marker: string; kind: "command" | "compact" }[] = [];
    if (command !== undefined && mark !== undefined)
      commands.push({ id: command.id, marker: mark, kind: "command" });
    if (compaction !== undefined)
      commands.push({ id: compaction.id, marker: compactMark, kind: "compact" });
    for (const sent of commands) {
      await relay.settled(target, sent.id, floor, 180_000);
      const { message, replies } = await relay.messageThread(sent.id);
      const rows = await session.rows(sent.marker);
      const outcome = await relay.commandOutcome(target, sent.id);
      record(join(session.dir, "late.jsonl"), {
        step: `late-${sent.kind}`,
        state,
        id: sent.id,
        marker: sent.marker,
        rows: rows.length,
        cards: cardsOf(rows),
        outcome,
        attempts: (message.deliveries as Json[]).map(
          ({ attempt, state: now, error, accepted_at: at }) => ({
            attempt,
            state: now,
            error,
            isAccepted: at != null,
          })
        ),
        replies: replies?.length,
      });
      assert.notEqual(outcome, "ran", `Dispatch says that the late ${sent.kind} ran`);
      assert.equal(rows.length, 1, `The late ${sent.kind} did not show once`);
      assert.equal(cardsOf(rows), 1, `The late ${sent.kind} did not show as a card`);
    }
    if (commands.length > 0) {
      await unchanged("settled");
      await session.restart();
      const frames = commands.map(({ id }) => {
        const frame = relay.deliveries.slice(floor).find(
          (row) => row.session === target && row.data.includes(id)
        );
        assert(frame !== undefined, `The late command ${id} has no delivered frame`);
        return frame;
      });
      await brought(session, frames);
      await unchanged("redelivered-after-restart");
      for (const { marker, kind } of commands) {
        const rows = await session.rows(marker);
        assert.equal(rows.length, 1, `The late ${kind} showed again after replay`);
        assert.equal(cardsOf(rows), 1, `The late ${kind} lost its card after replay`);
      }
    }
  }
  if (state === AWAY.at(-1))
    assert.deepEqual(notAsCards, [], "A late message showed once, and not as a card");
}

export const AWAY: readonly DispatchState[] = ["signed-out", "unavailable", "silent"];
