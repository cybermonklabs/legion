import assert from "node:assert/strict";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import { takesPromptsInATurn } from "./host-records-claude-version";
import type { Host } from "./host-records-host";
import type { Relay } from "./host-records-relay-wire";
import {
  eligible,
  endHost,
  heldNotes,
  hostRecords,
  inputUuid,
  isPluginNote,
  type Json,
  jsonl,
  matching,
  present,
  quotesNotes,
  Refusal,
  record,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";
import { startBusyTurn } from "./host-records-terminal";

const ORDERS = [
  ["steer", "aside"],
  ["aside", "steer"],
] as const;
const IN_THE_TURN_MS = 5_000;
const LATER_MS = 45_000;
/** Longer than the 60 s after which Envoy sends an unanswered message again. */
const COMES_AGAIN_MS = 75_000;
const WAIT_MS = 120_000;
const CARD = /^envoy:$/m;
const CARD_ATTEMPT = /^ *attempt: (\d+)$/m;
const NOTICE_START = "The person withdrew ";
const NOTICE =
  /The person withdrew \d+ messages? before you acted on (?:it|them): .*?Do not act on (?:it|them) unless the person sends (?:it|them) again\./gs;
const NOT_KNOWN = /\boutcome is not known\b/i;
const DID_NOT_RUN =
  /\b(?:dropped the prompt|nobody has sent input since|taken back|withdr(?:ew|awn|awal)|did not run|didn't run|not run|not sent|not (?:been )?(?:received|delivered)|never (?:received|delivered)|(?:did not|didn't|has not|hasn't) (?:receive|reach))\b/i;
const IN_THE_BRIDGE = /Envoy delivery (\S+) (?:waits for the next step|takes the place of)\b/;
const BRIDGE_STOP = /\bstop \S+ (?:of turn|joins stop|waits for)\b/;
const THIS_ATTEMPT = /\bthis attempt\b/i;
const NAMED_LINE = /\d\d:\d\d:\d\dZ "/g;
/** The plugin's label over a person's message that it quotes in a prompt of its own. */
const QUOTED = /^\[[0-9a-z]+\] Dispatch message ([^\s,]+)(?:, attempt (\d+))?, the person's own words:$/m;

type Mode = (typeof ORDERS)[number][number];
/** The mode of each attempt before the Stop, and whether the host starts again before the Retry after it. */
interface Variant {
  readonly modes: readonly Mode[];
  readonly isRestarted: boolean;
}
type Log = (row: Json) => void;

/** One message that a person sent, and each mode in which it was sent before the Stop. */
interface Sent {
  readonly words: string;
  readonly fresh: string;
  readonly id: string;
  readonly modes: readonly Mode[];
  readonly at: number;
  readonly requestsFrom: number;
}
/** A place in one text that holds the person's words: a card, or the words with no card around them. */
interface Piece {
  readonly form: "card" | "own-words";
  readonly attempt?: number;
  readonly times: number;
  /** Whether it stands in the plugin's prompt that quotes what the agent has not read. */
  readonly isQuoted?: true;
}
interface SeenRow {
  readonly uuid: string;
  readonly type: string;
  readonly form: Piece["form"];
  readonly attempt?: number;
  readonly attemptFrom: "card" | "label" | "person-row" | "only-accepted-attempt" | "nothing";
  readonly isNote: boolean;
  readonly isInConversation: boolean;
  readonly holdsFreshPrompt: boolean;
  readonly timestamp?: string;
  readonly text: string;
}
interface SeenRequest {
  readonly index: number;
  readonly at: number;
  readonly pieces: readonly Piece[];
  readonly notices: readonly string[];
  readonly holdsFreshPrompt: boolean;
  /** The words where one text holds them together with the prompt that the driver typed later. */
  readonly mixed: readonly Piece[];
  readonly texts: readonly string[];
}
interface Observation {
  readonly phase: string;
  readonly rows: readonly SeenRow[];
  readonly keptBack: readonly Piece[];
  readonly notices: readonly string[];
  readonly oddNotices: readonly string[];
  readonly requests: readonly SeenRequest[];
  readonly deliveries: readonly Json[];
  readonly replies: readonly Json[];
  readonly outcomes: readonly Json[];
  readonly inTheBridge: readonly number[];
  /** The attempts that the host's record names without an outcome. */
  readonly openRecords: readonly number[];
}
/** A sentence that says "not run". One about "this attempt" speaks of that attempt alone, any other of the message. */
interface Denial {
  readonly attempt?: number;
  readonly isOfAttempt: boolean;
  readonly text: string;
}
interface Judgement {
  readonly accounts: readonly Json[];
  readonly notes: readonly string[];
  readonly failures: readonly string[];
}

const CANNOT_TELL = "The driver cannot tell, which is no verdict on the product: ";
const said = (error: unknown): string => (error instanceof Error ? error.message : String(error));
const withoutNotices = (value: string): string => value.replace(NOTICE, "");
const noticesIn = (value: string): readonly string[] => value.match(NOTICE) ?? [];

function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap((each) => strings(each));
  return typeof value === "object" && value !== null
    ? Object.values(value).flatMap((each) => strings(each))
    : [];
}

/** The texts of a request. A card that was pasted into a pane lies in several blocks, and each later one starts with two spaces. */
function requestTexts(messages: readonly Json[]): string[] {
  return messages.flatMap(({ content }) => {
    if (!Array.isArray(content)) return strings(content);
    const texts: string[] = [];
    let isAfterText = false;
    for (const block of content as Json[]) {
      const isText = block.type === "text";
      if (isText && isAfterText && block.text.startsWith("  "))
        texts.push(`${texts.pop()}\n${block.text}`);
      else texts.push(...(isText ? [block.text as string] : strings(block)));
      isAfterText = isText;
    }
    return texts;
  });
}

function sentAs({ data }: Json): { eventId: string; attempt?: number; mode?: string } {
  const { event_id: eventId, payload } = JSON.parse(data) as Json;
  const { delivery } = ((typeof payload === "string" ? JSON.parse(payload) : payload) ?? {}) as Json;
  return { eventId, attempt: delivery?.attempt, mode: delivery?.mode };
}

function framesOf(relay: Relay, host: Host, { words, id }: Pick<Sent, "words" | "id">): Json[] {
  if (relay.failure) throw relay.failure;
  return relay.deliveries.filter(
    (row) => row.session === host.id && (row.data.includes(words) || row.data.includes(id))
  );
}

function latestTurn({ relay }: Scenarios, host: Host): Json | undefined {
  if (relay.failure) throw relay.failure;
  return relay.turns.findLast(
    (row) => row.session === host.id && row.at >= host.launchedAt && row.frame.kind === "turn"
  );
}

/** Each part of a text that holds the words, outside the plugin's own withdrawal notice, which quotes them. */
function piecesOf(
  value: string,
  words: string,
  id: string,
  eventIds: ReadonlyMap<string, number>
): readonly Piece[] {
  const quote = quotesNotes(value) ? { isQuoted: true as const } : {};
  return withoutNotices(value)
    .split(/^(?=envoy:$|\[[0-9a-z]+\] )/m)
    .filter((part) => part.includes(words))
    .map((part): Piece => {
      const times = part.split(words).length - 1;
      const quoted = QUOTED.exec(part);
      if (quoted?.[1] === id)
        return { form: "own-words", attempt: Number(quoted[2] ?? 1), times, ...quote };
      const named = [...eventIds].find(([eventId]) => part.includes(eventId))?.[1];
      return named !== undefined || CARD.test(part)
        ? {
            form: "card",
            attempt: named ?? Number(CARD_ATTEMPT.exec(part)?.[1] ?? 1),
            times,
            ...quote,
          }
        : { form: "own-words", times, ...quote };
    });
}

/** The rows that the session goes on from: its newest row, and each row before that. */
function conversation(rows: readonly Json[], session: string): ReadonlySet<string> {
  const own = rows.filter((row) => typeof row.uuid === "string" && row.isSidechain !== true);
  const byId = new Map(own.map((row) => [row.uuid as string, row]));
  const chain = new Set<string>();
  for (const end of [
    own.findLast(({ type }) => type === "user" || type === "assistant"),
    own.findLast((row) => eligible(row, session)),
  ])
    for (let row = end; row !== undefined && !chain.has(row.uuid); row = byId.get(row.parentUuid))
      chain.add(row.uuid);
  return chain;
}

async function observe(
  scenarios: Scenarios,
  host: Host,
  sent: Sent,
  phase: string,
  log: Log
): Promise<Observation> {
  const { model, relay } = scenarios;
  const { words, fresh, id } = sent;
  const frames = framesOf(relay, host, sent);
  const eventIds = new Map(
    frames.flatMap((frame) => {
      const { eventId, attempt } = sentAs(frame);
      return attempt === undefined ? [] : [[eventId, attempt] as const];
    })
  );
  const names = [id, ...eventIds.keys()];
  const isNamed = (value: string): boolean => names.some((name) => value.includes(name));

  const transcript = await host.stored("transcript");
  const saved = await host.stored("records");
  const events = jsonl(await host.file("events")).filter((row) => isNamed(JSON.stringify(row)));
  const { message, replies = [] } = await relay.messageThread(id);
  const deliveries = message.deliveries as Json[];

  const lines = jsonl(transcript);
  const chain = conversation(lines, host.id);
  const attributions = jsonl(saved).filter(
    (row) => row.kind === "person-row" && row.payload?.identity?.person?.id === id
  );
  const accepted = deliveries.filter(({ accepted_at: at }) => at != null);
  const ownAttempt = (row: Json): Pick<SeenRow, "attempt" | "attemptFrom"> => {
    const named = attributions.findLast(
      ({ payload }) => payload.attribution?.uuid === inputUuid(row)
    );
    if (named !== undefined)
      return { attempt: named.payload.identity.person.attempt, attemptFrom: "person-row" };
    return accepted.length === 1
      ? { attempt: accepted[0]!.attempt, attemptFrom: "only-accepted-attempt" }
      : { attemptFrom: "nothing" };
  };
  const rows = matching(transcript, host.id, words).flatMap((row) => {
    const text = rowText(row);
    const found = new Map(
      piecesOf(text, words, id, eventIds).map((piece) => [`${piece.form} ${piece.attempt}`, piece])
    );
    return [...found.values()].map(
      ({ form, attempt }): SeenRow => ({
        uuid: row.uuid,
        type: row.attachment?.type ?? row.type,
        form,
        ...(form === "card"
          ? { attempt, attemptFrom: "card" as const }
          : attempt === undefined
            ? ownAttempt(row)
            : { attempt, attemptFrom: "label" as const }),
        isNote: isPluginNote(row),
        isInConversation: chain.has(row.uuid),
        holdsFreshPrompt: text.includes(fresh),
        timestamp: row.timestamp,
        text,
      })
    );
  });
  const heldTexts = heldNotes(transcript);
  const noteTexts = [
    ...lines.filter((row) => eligible(row, host.id)).map((row) => rowText(row)),
    ...heldTexts,
  ].filter((value) => value.includes(words));
  const otherLines = lines.flatMap((row) => {
    if (row.type === "queue-operation")
      return Date.parse(row.timestamp) >= sent.at ? [row] : [];
    if (eligible(row, host.id) || String(row.type).startsWith("api-request")) return [];
    const isWritten = JSON.stringify(row).includes(words);
    return isWritten ? [row] : [];
  });
  const requests = model.requests
    .slice(sent.requestsFrom)
    .flatMap(({ at, input }, offset): SeenRequest[] => {
      const all = requestTexts(input.messages);
      const texts = all.filter((each) => each.includes(words));
      const holdsFreshPrompt = all.some((each) => each.includes(fresh));
      return texts.length === 0 && !holdsFreshPrompt
        ? []
        : [
            {
              index: sent.requestsFrom + offset,
              at,
              pieces: texts
                .filter((each) => !each.includes(fresh))
                .flatMap((each) => piecesOf(each, words, id, eventIds)),
              notices: texts.flatMap(noticesIn),
              holdsFreshPrompt,
              mixed: texts
                .filter((each) => each.includes(fresh))
                .flatMap((each) => piecesOf(each, words, id, eventIds)),
              texts,
            },
          ];
    });
  const outcomes = hostRecords(saved).flatMap(({ kind, payload }): Json[] => {
    if (kind !== "completion") return [];
    const { person, eventId } = (payload.identity ?? {}) as Json;
    const attempt = person?.id === id ? person.attempt : eventIds.get(eventId);
    const { outcome } = payload;
    return attempt === undefined
      ? []
      : [{ attempt, eventId, kind: outcome?.kind, reason: outcome?.reason }];
  });
  const openRecords = hostRecords(saved).flatMap(({ kind, payload }): number[] => {
    const { person, eventId } = (payload?.identity ?? {}) as Json;
    const attempt = person?.id === id ? person.attempt : eventIds.get(eventId);
    return kind === "completion" || attempt === undefined ? [] : [attempt];
  });
  const hostLog = present(join(host.root, "host-stderr.log")).split("\n");
  const bridgeLines = hostLog.filter((line) => isNamed(line));
  const inTheBridge = [...eventIds].flatMap(([eventId, attempt]) => {
    const last = bridgeLines.findLast(
      (line) => line.includes(eventId) || (line.includes(id) && BRIDGE_STOP.test(line))
    );
    return last !== undefined && IN_THE_BRIDGE.exec(last)?.[1] === eventId ? [attempt] : [];
  });

  const seen: Observation = {
    phase,
    rows,
    keptBack: heldTexts.flatMap((each) => piecesOf(each, words, id, eventIds)),
    notices: noteTexts.flatMap(noticesIn),
    oddNotices: [...noteTexts, ...requests.flatMap(({ texts }) => texts)].filter((each) =>
      withoutNotices(each).includes(NOTICE_START)
    ),
    requests,
    deliveries,
    replies: (replies as Json[]).filter(({ in_reply_to: to }) => to === id),
    outcomes,
    inTheBridge,
    openRecords: openRecords.filter((attempt) => !outcomes.some((each) => each.attempt === attempt)),
  };
  log({
    ...seen,
    otherLines,
    hostRecords: jsonl(saved).filter((row) => isNamed(JSON.stringify(row))),
    pluginEvents: events,
    frames: frames.map((frame) => ({
      ...sentAs(frame),
      ...frame,
      answers: relay.answers(frame),
    })),
    bridge: {
      hasLog: hostLog.some((line) => line !== ""),
      lines: bridgeLines,
      stops: hostLog.filter((line) => BRIDGE_STOP.test(line)),
    },
    turns: relay.turns.filter((row) => row.session === host.id && row.at >= sent.at),
  });
  return seen;
}

/** Who else than the plugin shows that it has an attempt. An empty list does not say that the plugin has it. */
function signsOf(seen: Observation, attempt: number): readonly string[] {
  const isOf = (each: { readonly attempt?: number }): boolean => each.attempt === attempt;
  return [
    ...(seen.rows.some((row) => isOf(row) && row.isInConversation)
      ? ["Claude Code: a row in the conversation"]
      : []),
    ...(seen.rows.some((row) => isOf(row) && !row.isInConversation)
      ? ["Claude Code: a row outside the conversation"]
      : []),
    ...(seen.keptBack.some(isOf) ? ["Claude Code: a note that it keeps for its next request"] : []),
    ...(seen.requests.some(({ pieces }) => pieces.some(isOf))
      ? ["Claude Code: a card in a model request"]
      : []),
    ...(seen.inTheBridge.includes(attempt) ? ["the bridge: its last line puts it in the queue"] : []),
  ];
}

function tells(words: unknown): "nothing" | "not-known" | "not-run" | "other" {
  if (typeof words !== "string" || words === "") return "nothing";
  if (NOT_KNOWN.test(words)) return "not-known";
  return DID_NOT_RUN.test(words) ? "not-run" : "other";
}

/**
 * `isSettled` says that `last` is the look after a whole fresh turn. Without that look nothing counts as lost.
 * `isWrittenInATurn` says that this Claude Code gets a person's message as a line while a turn runs.
 */
function judge(
  sent: Sent,
  before: Observation,
  last: Observation,
  isSettled: boolean,
  isWrittenInATurn: boolean,
  stop?: Json
): Judgement {
  const notes: string[] = [];
  const failures: string[] = [];
  const unclear = (what: string): void => {
    failures.push(`${CANNOT_TELL}${what}`);
  };
  const accepted = last.deliveries.filter(({ accepted_at: at }) => at != null);
  // Dispatch accepts a message once, and each other attempt comes as a card. So with one accepted attempt the
  // person's own words are that attempt's, unless they stand in a withdrawal notice of an unknown form.
  const isAcceptedSure = accepted.length === 1 && last.oddNotices.length === 0;
  /** Words that share a text with the fresh prompt, or that name no attempt, can be the ones that seem lost. */
  const hasUnplacedWords = (attempt?: number): boolean => {
    const canBe = (named: number | undefined): boolean =>
      attempt === undefined || named === undefined || named === attempt;
    const ofOwnWords = isAcceptedSure ? (accepted[0]!.attempt as number) : undefined;
    return (
      last.rows.some(
        (row) => (row.attempt === undefined || row.holdsFreshPrompt) && canBe(row.attempt)
      ) ||
      last.requests.some(({ mixed }) =>
        mixed.some(({ attempt: named, times }) => canBe(times > 1 ? undefined : (named ?? ofOwnWords)))
      )
    );
  };
  const lost = (what: string, attempt?: number): void => {
    if (!isSettled) unclear(`${what}, and the session was not seen after a whole fresh turn`);
    else if (hasUnplacedWords(attempt))
      unclear(`${what}, and the session holds words of the message that it cannot place`);
    else failures.push(what);
  };

  for (const each of last.oddNotices)
    unclear(`a withdrawal notice has a form that it does not know: ${each}`);
  for (const { uuid, form, attempt } of last.rows)
    if (attempt === undefined) unclear(`nothing says of which attempt row ${uuid} (${form}) is`);
  for (const { uuid, holdsFreshPrompt } of last.rows)
    if (holdsFreshPrompt)
      unclear(`row ${uuid} holds the words together with the prompt that the driver typed later`);
  const denials: Denial[] = stop?.withdrawn?.includes(sent.id)
    ? [{ isOfAttempt: false, text: "the Stop's answer names the message as taken back" }]
    : [];

  const own = new Set(
    [...before.rows, ...last.rows].flatMap(({ form, attempt }) =>
      form === "own-words" && attempt !== undefined ? [attempt] : []
    )
  );
  if (own.size === 0 && accepted.length === 1) own.add(accepted[0]!.attempt);
  const isOwnSure = own.size === 1 && (isAcceptedSure || accepted.length !== 1);
  const read = new Set<number>();
  /** The attempts that a card or a label in a request names, or that only one person row can be. */
  const surelyRead = new Set<number>();
  for (const { index, pieces } of last.requests) {
    let times = 0;
    for (const piece of pieces)
      if (piece.attempt === undefined) times += piece.times;
      else {
        read.add(piece.attempt);
        surelyRead.add(piece.attempt);
      }
    if (times === 0) continue;
    if (own.size > 0 && times >= own.size)
      for (const attempt of own) {
        read.add(attempt);
        if (isOwnSure) surelyRead.add(attempt);
      }
    else unclear(`model request ${index} holds the person's own words of an unnamed attempt`);
  }

  const byReply = new Map(last.replies.map((reply) => [reply.id as string, reply]));
  const mapped = new Set(last.deliveries.map(({ reply_id: reply }) => reply).filter(Boolean));
  const unmapped = last.replies.filter(({ id }) => !mapped.has(id));
  const hasNotice = last.notices.length > 0 || last.requests.some((each) => each.notices.length > 0);

  const accounts = sent.modes.map((mode, index): Json => {
    const attempt = index + 1;
    const name = `attempt ${attempt} (${mode})`;
    const isOf = (each: { readonly attempt?: number }): boolean => each.attempt === attempt;
    const delivery = last.deliveries.find((each) => each.attempt === attempt);
    const reply = byReply.get(delivery?.reply_id);
    const isWithdrawn = delivery?.withdrawn_at != null;
    const error = tells(delivery?.error);
    const answer = delivery?.reply_id == null ? "nothing" : reply ? tells(reply.body) : "other";
    const rows = last.rows.filter(isOf);
    const standing = rows.filter((row) => row.isInConversation && !row.holdsFreshPrompt);
    const outcomes = last.outcomes.filter((each) => each.attempt === attempt);
    const has = [
      ...(standing.length > 0 ? ["its text stands in the conversation"] : []),
      ...(read.has(attempt) ? ["a model request held it"] : []),
      ...(answer === "other" ? ["Dispatch holds an answer to it"] : []),
    ];
    const isSurelyHad =
      surelyRead.has(attempt) ||
      answer === "other" ||
      standing.some(({ attemptFrom }) => attemptFrom !== "only-accepted-attempt" || isAcceptedSure);
    const denied: Denial[] = [
      ...(isWithdrawn ? [{ isOfAttempt: false, text: "Dispatch marks it as taken back" }] : []),
      ...(error === "not-run"
        ? [
            {
              isOfAttempt: THIS_ATTEMPT.test(delivery?.error),
              text: `its error in Dispatch says "${delivery?.error}"`,
            },
          ]
        : []),
      ...(answer === "not-run"
        ? [
            {
              isOfAttempt: THIS_ATTEMPT.test(reply?.body),
              text: `its reply in Dispatch says "${reply?.body}"`,
            },
          ]
        : []),
    ].map((each) => ({ ...each, attempt, text: `${name}: ${each.text}` }));
    const isNotKnown = error === "not-known" || answer === "not-known";
    const isTold =
      denied.length > 0 || isNotKnown || error === "other" || delivery?.state === "failed";
    denials.push(...denied);
    // Once a later request has gone out, a note that is still kept back is one that Claude Code never sent.
    if (denied.length > 0 && has.length === 0 && !isSettled) {
      if (rows.length > 0)
        unclear(`${name} is told as not run, and a row outside the newest conversation holds it`);
      if (last.keptBack.some(isOf))
        unclear(`${name} is told as not run, and Claude Code keeps a note with it`);
    }

    const account =
      has.length > 0
        ? "the agent got it"
        : denied.length > 0
          ? "Dispatch says that it did not run"
          : isNotKnown
            ? "Dispatch says that the outcome is not known"
            : isTold
              ? "Dispatch says something else"
              : outcomes.length > 0
                ? "only the host's record"
                : unmapped.length > 0
                  ? "only a reply that names no attempt"
                  : "none";
    // After the fresh turn, a note that is still kept back was never sent, and the bridge's queue is empty: its log
    // does not say when it sends a message from the queue, so the last line there can be old.
    const isStillHeld =
      !isSettled && (last.keptBack.some(isOf) || last.inTheBridge.includes(attempt));
    if (account === "none" && isStillHeld)
      unclear(`${name} has no outcome, and Claude Code or the bridge still has it`);
    if (account === "none" && !isStillHeld)
      lost(
        `${name} is lost: no row, no model request, nothing in Dispatch and no completion in the host's record${last.openRecords.includes(attempt) ? ", which still holds it as open" : ""}`,
        attempt
      );
    if (standing.length > 0 && !before.rows.some(isOf)) notes.push(`${name}: shows only after the Stop`);
    if (standing.length > 1) notes.push(`${name}: shows in ${standing.length} rows`);
    if (rows.length > standing.length)
      notes.push(
        `${name}: ${rows.length - standing.length} rows are outside the newest conversation or hold the fresh prompt`
      );
    if (isWithdrawn && isNotKnown)
      notes.push(`${name}: Dispatch says both that it was taken back and that its outcome is not known`);
    if (account === "only the host's record")
      lost(
        outcomes.some(({ kind }) => kind === "conversation")
          ? `${name} is lost: the host's record says that it shows, and no row of the conversation and no model request has it`
          : `${name} ended, and the person is told nothing (state ${delivery?.state}): only the host's record says how, ${outcomes.map(({ kind }) => kind).join(", ")}`,
        attempt
      );
    return {
      attempt,
      mode,
      signsBeforeTheStop: signsOf(before, attempt),
      signsAtTheEnd: signsOf(last, attempt),
      agent: has,
      isSurelyHad,
      isStillHeld,
      dispatch: delivery ?? null,
      reply: reply ?? null,
      hostRecord: outcomes,
      account,
    };
  });

  const hadBy = (attempt?: number): readonly Json[] =>
    accounts.filter((each) => each.agent.length > 0 && (attempt === undefined || each.attempt === attempt));
  const seenIn = (which: readonly Json[]): string =>
    which
      .flatMap(({ attempt, agent }) => agent.map((each: string) => `attempt ${attempt}: ${each}`))
      .join("; ");
  for (const { body } of unmapped) {
    if (tells(body) !== "not-run") continue;
    denials.push({ isOfAttempt: THIS_ATTEMPT.test(body), text: `a reply that names no attempt says "${body}"` });
  }
  const contradicted = new Set<string>();
  const against = new Set<Json>();
  for (const { attempt, isOfAttempt, text } of denials) {
    const had = hadBy(isOfAttempt ? attempt : undefined);
    if (had.length === 0) continue;
    if (isOfAttempt && attempt === undefined)
      unclear(`${text}, and the agent has words of the message (${seenIn(had)})`);
    else if (
      (isOfAttempt || last.oddNotices.length > 0) &&
      !had.some((each) => each.isSurelyHad)
    )
      unclear(`${text}, and only a guess says that the words are of that attempt (${seenIn(had)})`);
    else {
      contradicted.add(text);
      for (const each of had) against.add(each);
    }
  }
  if (contradicted.size > 0)
    failures.push(
      `The person is told "not run" of words that the agent has: ${[...contradicted].join("; ")}; ${seenIn([...against])} (${hasNotice ? "a withdrawal notice that names the words is there too" : "no withdrawal notice names the words"})`
    );
  for (const { index, mixed } of last.requests)
    if (mixed.length > 0 && denials.length > 0 && contradicted.size === 0)
      unclear(`model request ${index} holds the words in one text with the prompt that the driver typed later`);
  if (
    unmapped.length === 0 &&
    accounts.every(
      ({ account, isStillHeld }) =>
        !isStillHeld && (account === "only the host's record" || account === "none")
    )
  )
    lost("The message is lost: the agent has no attempt, and Dispatch tells of none");
  const wasCarried = before.requests.some(({ pieces }) => pieces.length > 0);
  const stood = accounts.filter(({ attempt }) =>
    before.rows.some((row) => row.attempt === attempt && row.isInConversation)
  );
  // Claude Code has a line that stands, and nothing confirmed that it did not run, also where a notice names it.
  for (const { attempt, mode, dispatch, reply } of wasCarried ? [] : stood) {
    const told = [tells(dispatch?.error), tells(reply?.body)];
    if (told.includes("not-known")) continue;
    const what = `attempt ${attempt} (${mode}): its line stood at the Stop, and the person is not told that its outcome is not known (state ${dispatch?.state}, error ${JSON.stringify(dispatch?.error ?? null)})`;
    if (unmapped.length > 0) unclear(`${what}, but a reply names no attempt`);
    else if (!isSettled || stop?.outcome !== "stopped")
      unclear(`${what}, but it did not see both a Stop that took effect and a whole fresh turn`);
    else failures.push(what);
  }
  const namedLines = Math.max(
    0,
    ...last.notices.map((each) => [...each.matchAll(NAMED_LINE)].length)
  );
  // A notice names the lines that the person's own words made. A card gets none, and the agent may act on it once.
  const typed = stood.filter(({ attempt }) =>
    before.rows.some(
      (row) => row.attempt === attempt && row.isInConversation && row.form === "own-words"
    )
  );
  if (stood.length > 0)
    notes.push(
      `${stood.length} lines stood at the Stop, ${typed.length} of them typed, and notices name ${namedLines}`
    );
  const typedRows = before.rows.filter((row) => row.isInConversation && row.form === "own-words").length;
  if (isWrittenInATurn && !wasCarried && namedLines > Math.max(1, typedRows))
    failures.push(
      `The withdrawal notice names ${namedLines} lines, and only ${typedRows} typed ones stood at the Stop, so it tells the agent not to act on a card`
    );
  if (isWrittenInATurn && !wasCarried && typed.length > 0 && namedLines === 0)
    unclear("no notice names the typed line that stood at the Stop, and it does not know whether Claude Code refused one");
  if (wasCarried) unclear("a request held the message before the Stop, so the Stop met no waiting line");
  if (stop !== undefined && stop.outcome !== "stopped")
    unclear(`the Stop did not stop the held turn: ${JSON.stringify(stop)}`);
  return { accounts, notes, failures };
}

/**
 * How often one model request holds the words, of one attempt or of all. Each request repeats the conversation.
 * The plugin's prompt can quote a card that Claude Code puts into the same request, and that quote is no second showing.
 */
function timesRead(seen: Observation, attempt?: number): number {
  return Math.max(
    0,
    ...seen.requests.map(({ pieces, mixed }) =>
      [...pieces, ...mixed]
        .filter(
          (piece, _, all) =>
            piece.isQuoted !== true ||
            !all.some(
              (each) =>
                each.isQuoted !== true &&
                (each.attempt === piece.attempt ||
                  (each.attempt === undefined && each.form === piece.form))
            )
        )
        .filter((piece) => attempt === undefined || piece.attempt === attempt)
        .reduce((sum, { times }) => sum + times, 0)
    )
  );
}

async function stoppedAndRetried(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean,
  { modes, isRestarted }: Variant
): Promise<readonly string[]> {
  const { model, relay } = scenarios;
  const first = modes[0]!;
  const other = modes[1];
  const order = `${modes.join("-then-")}${isRestarted ? "-and-a-restart" : ""}`;
  const transport = isAtTerminal ? "terminal" : "bridge";
  const claude = scenarios.rig.claudeVersion;
  const isWrittenInATurn = isAtTerminal && !takesPromptsInATurn(claude);
  const host = scenarios.host(join(dir, order), isAtTerminal);
  const log: Log = (row) =>
    record(join(dir, "retried-then-stopped.jsonl"), {
      at: Date.now(),
      order,
      transport,
      claude,
      session: host.id,
      ...row,
    });
  const cut = async <T>(prerequisite: string, work: () => T | Promise<T>): Promise<T> => {
    try {
      return await work();
    } catch (error) {
      log({ phase: "invalid-cut", prerequisite, error: said(error) });
      throw new Refusal(
        `${transport}, ${order}: the run did not reach ${prerequisite}, and sent no Stop: ${said(error)}`,
        { cause: error }
      );
    }
  };
  const failures: string[] = [];
  const tried = async <T>(what: string, work: () => Promise<T>): Promise<T | undefined> => {
    try {
      return await work();
    } catch (error) {
      log({ phase: "failed-after-the-stop", what, error: said(error) });
      failures.push(`${CANNOT_TELL}${what} failed after the cut: ${said(error)}`);
      return undefined;
    }
  };

  const others = new Set(model.held.keys());
  let unwatch: (() => void) | undefined;
  let hasFailed = true;
  let findings: readonly string[] = [];
  let cleanup: string | undefined;
  try {
    await cut("a running session", () => host.start());
    unwatch = relay.watchTurns(host.id);
    const busy = await cut("a turn whose model reply is held", () =>
      startBusyTurn(scenarios, host)
    );
    const turn = await cut("the held turn's id", () => relay.heldTurn(host));
    const requestsFrom = model.requests.length;
    const at = Date.now();
    const words = tag(`${order}-then-stop`);
    const { id } = await cut("a sent message", () => relay.person(host.id, words, first));
    const sent: Sent = { words, fresh: tag(`${order}-fresh`), id, modes, at, requestsFrom };
    const reached = (attempt: number, mode: string): Promise<Json> =>
      cut(`attempt ${attempt} at the session`, () =>
        until(`the frame of attempt ${attempt}`, () =>
          framesOf(relay, host, sent).find((frame) => {
            const was = sentAs(frame);
            return was.attempt === attempt && was.mode === mode;
          })
        )
      );
    const firstFrame = await reached(1, first);
    await cut("the session's acceptance of attempt 1", () =>
      until(
        "Dispatch to give the session attempt 1",
        async () =>
          ((await relay.messageThread(id)).message.deliveries as Json[]).some(
            (each) => each.attempt === 1 && each.accepted_at != null
          )
            ? true
            : undefined,
        WAIT_MS
      )
    );
    await Bun.sleep(IN_THE_TURN_MS);
    if (other !== undefined) {
      await cut("a Retry as attempt 2", async () => {
        const retry = await relay.retryPerson(id, other);
        log({ phase: "retry", retry });
        assert(
          retry.duplicate !== true && retry.attempt === 2,
          `Dispatch made no new attempt 2: ${JSON.stringify(retry)}`
        );
      });
      await reached(2, other);
      await Bun.sleep(IN_THE_TURN_MS);
    }
    const before = await cut("a look at the session before the Stop", () =>
      observe(scenarios, host, sent, "before-the-stop", log)
    );
    if (other === undefined)
      await cut("a line of the message that no request has carried", () =>
        assert(
          before.rows.some((row) => row.isInConversation) && timesRead(before) === 0,
          `The conversation has ${before.rows.length} lines of the message, and requests hold it ${timesRead(before)} times`
        )
      );
    const { turnId } = turn.frame;
    await cut("the same held turn just before the Stop", () => {
      const now = latestTurn(scenarios, host);
      assert(
        typeof turnId === "string" &&
          turnId !== "" &&
          model.held.has(busy) &&
          now?.frame.turnId === turnId &&
          now.frame.running === true &&
          now.frame.stoppable === true,
        `The turn is ${JSON.stringify(now?.frame)}, and the model holds its reply: ${model.held.has(busy)}`
      );
    });

    const pressedAt = Date.now();
    let stop: Json | undefined;
    try {
      stop = await tried("The Stop", () => relay.interrupt(host.id, turnId));
    } finally {
      model.release(busy);
    }
    log({
      phase: "stop",
      turnId,
      pressedAt,
      answeredAt: Date.now(),
      answer: stop ?? null,
      namesTheMessage: stop?.withdrawn?.includes(id) ?? null,
    });
    let last = before;
    const look = async (phase: string, fresh = sent.fresh): Promise<boolean> => {
      const seen = await tried(phase, () => observe(scenarios, host, { ...sent, fresh }, phase, log));
      last = seen ?? last;
      await tried(`${phase} capture`, () => host.capture(phase));
      return seen !== undefined;
    };
    const wholeTurn = async (fresh: string): Promise<true> => {
      const from = Date.now();
      await host.prompt(fresh);
      await until(
        "the model request of the fresh prompt",
        () =>
          model.requests
            .slice(requestsFrom)
            .some(({ input }) => JSON.stringify(input.messages).includes(fresh))
            ? true
            : undefined,
        WAIT_MS
      );
      await Bun.sleep(IN_THE_TURN_MS);
      return until(
        "the end of the fresh turn",
        () => {
          const now = latestTurn(scenarios, host);
          return now !== undefined && now.at >= from && now.frame.running === false
            ? true
            : undefined;
        },
        WAIT_MS
      );
    };
    await look("after-the-stop");
    await Bun.sleep(LATER_MS);
    await look("45-s-later");
    const isFreshTurnOver = await tried("The fresh prompt", () => wholeTurn(sent.fresh));
    const isLatest = await look("after-a-fresh-prompt");

    const isCounted = isLatest && isFreshTurnOver === true;
    const judgement = judge(sent, before, last, isCounted, isWrittenInATurn, stop);
    failures.push(...judgement.failures);
    // Without a Stop that took effect, the plugin quotes the unread lines in a prompt of its own.
    const isSure = stop?.outcome === "stopped" && last.oddNotices.length === 0;
    if (timesRead(last) > modes.length || modes.some((_, index) => timesRead(last, index + 1) > 1))
      failures.push(
        `${isSure ? "" : CANNOT_TELL}After the Stop one request holds the words ${timesRead(last)} times, for ${modes.length} attempts: one of them shows more than once`
      );
    findings = failures;
    try {
      log({ phase: "account", ...judgement, failures, stop: stop ?? null });
    } catch (error) {
      failures.push(`${CANNOT_TELL}the account was not saved: ${said(error)}`);
    }
    for (const { attempt, mode, signsBeforeTheStop, account } of judgement.accounts)
      console.log(
        `retried-then-stopped ${transport} ${claude} ${order}, attempt ${attempt} (${mode}): before the Stop: ${signsBeforeTheStop.join("; ") || "not seen outside the plugin"}. At the end: ${account}.`
      );
    for (const note of judgement.notes)
      console.log(`retried-then-stopped ${transport} ${claude} ${order}: ${note}`);
    if (isRestarted) {
      const readBefore = timesRead(last);
      const fresh = tag(`${order}-restarted`);
      const isBack = await tried("The restart", async () => {
        await host.kill();
        await host.start(true);
        await Bun.sleep(COMES_AGAIN_MS);
        return wholeTurn(fresh);
      });
      const isSeen = await look("after-the-restart", fresh);
      if (isBack === true && isSeen && timesRead(last) > readBefore)
        failures.push(
          `${isCounted ? "" : CANNOT_TELL}The stopped message came back by itself after a restart: a request holds it ${timesRead(last)} times, and ${readBefore} before`
        );
    }
    const readBefore = timesRead(last);
    const again = modes.length + 1;
    const lastMode = modes.includes("aside") ? first : "aside";
    const fresh = tag(`${order}-retried`);
    const isRetried = await tried(`The Retry as attempt ${again}`, async () => {
      const retry = await relay.retryPerson(id, lastMode);
      log({ phase: "retry-after-the-stop", retry });
      assert(
        retry.attempt === again,
        `Dispatch made no new attempt ${again}: ${JSON.stringify(retry)}`
      );
      if (retry.duplicate === true) {
        // The stream drops a Retry in a mode that was used before. So the host gets its frame here, as if it had a key of its own.
        const envelope = JSON.parse(relay.laterAttempt(firstFrame.data, again)) as Json;
        await relay.deliverDirectly(
          host.id,
          JSON.stringify({
            ...envelope,
            dedupe_key: `${envelope.dedupe_key}:${again}`,
            issued_at: Date.now(),
          })
        );
      }
      await until(`the frame of attempt ${again}`, () =>
        framesOf(relay, host, sent).find((frame) => sentAs(frame).attempt === again)
      );
      await Bun.sleep(COMES_AGAIN_MS);
      return wholeTurn(fresh);
    });
    const isSeen = await look("after-the-retry", fresh);
    if (isRetried === true && isSeen) {
      const read = timesRead(last, again);
      const rows = last.rows.filter((row) => row.attempt === again && row.isInConversation);
      const lines = rows.length;
      const told = last.deliveries.find((each) => each.attempt === again);
      const what = `The Retry after the Stop (attempt ${again}): ${lines} lines (${rows.map(({ form }) => form).join(", ")}), ${read} times in one request, state ${told?.state}, error ${JSON.stringify(told?.error ?? null)}`;
      console.log(`retried-then-stopped ${transport} ${claude} ${order}: ${what}`);
      if (read > 1 || lines > 1) failures.push(`${what}. It shows more than once`);
      else if (read === 0 && timesRead(last) > readBefore)
        failures.push(`${CANNOT_TELL}${what}, and a request holds new words of an unnamed attempt`);
      else if (timesRead(last) > readBefore + read)
        failures.push(`${isCounted ? "" : CANNOT_TELL}${what}. An earlier attempt came back beside it`);
      else if (read === 0)
        failures.push(`${what}. It has a key of its own and does not show`);
    }
    hasFailed = failures.length > 0;
  } finally {
    for (const marker of [...model.held.keys()]) if (!others.has(marker)) model.release(marker);
    unwatch?.();
    try {
      await endHost(host, hasFailed);
    } catch (error) {
      cleanup = `${CANNOT_TELL}the session's end failed: ${said(error)}`;
    }
  }
  return [...findings, ...(cleanup === undefined ? [] : [cleanup])].map(
    (finding) => `${transport}, ${order}: ${finding}`
  );
}

async function eachIn(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean,
  variants: readonly Variant[]
): Promise<void> {
  const failures: string[] = [];
  const refusals: string[] = [];
  for (const variant of variants)
    try {
      for (const each of await stoppedAndRetried(scenarios, dir, isAtTerminal, variant))
        (each.includes(CANNOT_TELL) ? refusals : failures).push(each);
    } catch (error) {
      // Each verdict on the product is a returned finding, so an error that ends the run is the driver's own.
      refusals.push(said(error));
    }
  assert(failures.length === 0, [...failures, ...refusals].join(" ## "));
  if (refusals.length > 0) throw new Refusal(refusals.join(" ## "));
}

function onlyLocal({ selection }: Scenarios, name: string): void {
  if (selection.host !== "claude" || selection.placement !== "local")
    throw new Refusal(`stop/${name} on Claude Code runs only on local hosts`);
}

/**
 * The agent works, a person sends a message and sends it again in the other mode, presses Stop, and sends it once more.
 * Each order runs in a session of its own, and the first one once more with a restart before the last Retry. It records who shows each attempt before the Stop and what became of it.
 * It fails where the person is told "not run" of words that the agent has, where a line that stood at the Stop is not
 * called "not known", where an attempt is lost, and where the Retry after the Stop, which has a key of its own, does not show once.
 * A sentence about "this attempt" speaks of that attempt alone, and any other of the whole message. It refuses where it cannot tell.
 */
export async function claudeRetriedThenStopped(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  onlyLocal(scenarios, "retried-then-stopped");
  await eachIn(
    scenarios,
    dir,
    isAtTerminal,
    [
      ...ORDERS.map((modes) => ({ modes, isRestarted: false })),
      { modes: ORDERS[0], isRestarted: true },
    ]
  );
}

/** The same with one attempt whose line stands at the Stop. The Retry comes in the same process, or after a restart. */
export async function claudeStoppedOnItsLine(
  scenarios: Scenarios,
  dir: string,
  isAtTerminal: boolean
): Promise<void> {
  onlyLocal(scenarios, "stopped-on-its-line");
  if (!isAtTerminal || takesPromptsInATurn(scenarios.rig.claudeVersion))
    throw new Refusal(
      "stop/stopped-on-its-line needs a terminal whose Claude Code gets a person's message as a line in a turn"
    );
  await eachIn(
    scenarios,
    dir,
    isAtTerminal,
    [false, true].map((isRestarted) => ({ modes: ["steer"], isRestarted }))
  );
}
