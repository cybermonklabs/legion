import { inboundTimestamp } from "@legion/envoy-client/delivery";
import { DELIVERY_LEDGER_TTL_MS } from "@legion/envoy-client/delivery-ledger";
import { customEntries, customEntryData } from "@legion/pi-shared/custom-entry";
import type {
  HistoryFence,
  HostEntry,
  HostModel,
  SessionReducer,
} from "@legion/pi-shared/pi-types";
import { encode } from "@toon-format/toon";
import {
  DROPPED_SLICES_FORMAT,
  type DroppedSlice,
  isDroppedSlices,
  mayHaveDroppedIn,
  sliceLive,
  withDroppedSlices,
} from "./dropped-slices";
import { branchRecordTime, REPLAY_DELIVERED_ENTRY, writtenCardIdentity } from "./missed-messages";
import { entryTime } from "./session-records";

/**
 * How long a card may take from its send to this session before its card states the wait in
 * words, and how far this machine's clock may run from the sending server's before the card says
 * so. A card read that late carries an `at:` stamp that far behind the present, and a reader that
 * takes the stamp for the present time draws wrong conclusions from it, about the clocks of the
 * machines that sent it among others; a clock that far off makes a wait out of nothing, or hides
 * one, unless the card says how the clocks stand.
 */
export const MATERIAL_WAIT_MS = 15 * 60_000;

/** The most cards whose delivery time `CardAges` keeps; past it the oldest is forgotten first. */
export const CARD_AGES_LIMIT = 20_000;

/**
 * The custom type of the session entry (`pi.appendEntry`) that records the delivery a session first
 * gave a card (`CardDelivered`), which every later request of the session reads back, in this
 * process once `CardAges` no longer holds it and in a process that resumed the session, so the card
 * reads the same in each. Oh My Pi builds no context message from a `custom` entry. A change to the
 * data's shape takes a new custom type: a reader passes over an entry it cannot read.
 */
export const CARD_DELIVERED_ENTRY = "envoy-card-delivered";

/**
 * The delivery a session first gave a card, as the session records it (`CARD_DELIVERED_ENTRY`'s
 * data): `event_id`, the event the card shows; `at`, the time it reached the session by this
 * machine's clock, in epoch milliseconds; and `clock_offset`, when measured, how many milliseconds
 * that clock ran ahead of the Envoy listener's (negative: behind).
 */
export interface CardDelivered {
  readonly event_id: string;
  readonly at: number;
  readonly clock_offset?: number;
}

/** What `CardAges` asks of the extension around it. */
export interface CardAgesDeps {
  readonly now: () => number;
  /**
   * How many milliseconds this machine's clock runs ahead of the Envoy listener's (negative:
   * behind), from the listener's latest reply (`ServerClock`, `./server-clock`); undefined before
   * any reply carried its time, or with nothing to measure.
   */
  readonly clockOffset?: () => number | undefined;
  /**
   * Writes `entry` into the file of session `sessionID` (`CARD_DELIVERED_ENTRY`), called while
   * `written` or `annotate` runs: when the session first fixes a card's delivery, and again with
   * the same time when a model that allows updates first takes a later clock difference. Never
   * called for a delivery read from the session's own entries as it was recorded. Absent, nothing
   * is recorded, and a process that resumes the session takes each card's time from its ledger
   * record or its place in the session.
   */
  readonly record?: (sessionID: string, entry: CardDelivered) => void;
}

/** When a card reached a session, by this machine's clock, and how that clock stood then. */
export interface Delivery {
  readonly at: number;
  /**
   * `CardAgesDeps.clockOffset` when the time was fixed, or the first measured afterward;
   * undefined when neither is known.
   */
  readonly clockOffset: number | undefined;
  /** The offset was measured after the time was fixed. Append-only requests ignore it. */
  readonly lateOffset?: boolean;
}

/** A card in a request's messages: its event id, and the text that holds its `envoy:` block. */
interface CardText {
  readonly eventID: string;
  readonly text: string;
  /** The message with that text replaced: a copy, since the host keeps the original. */
  readonly withText: (text: string) => unknown;
}

/**
 * The time each Envoy card reached this session, and each card's text in a model request with it.
 *
 * A card's `envoy:` block carries `at:`, the time its sender sent it, or, on a replay failure
 * notice, `published_at:`. The host writes the card when it takes it into the session, which can
 * be much later: on a session whose inbox ran behind, hours later. So every request the session
 * makes shows each card with a second time, `delivered:`, the time the host wrote it, and, when
 * the two are `MATERIAL_WAIT_MS` or more apart, `waited:`, the gap in words. The card the host
 * persists is unchanged: these lines exist only in the requests (`annotate`, from the extension's
 * `context` handler).
 *
 * The two times come from two clocks, and only two: `at:` is set by the server that accepted the
 * message (the Envoy listener the sender sent through, or Dispatch's server for a Dispatch event),
 * never by the agent that sent it, and `delivered:` is this machine's. Each card fixes how far this
 * machine's clock ran from the listener's (`CardAgesDeps.clockOffset`) when its delivery time is
 * first used. When that is `MATERIAL_WAIT_MS` or more either way, the card says which way and by
 * how much (`clocks:`), and `waited:` is the gap less that difference, so a clock that runs ahead
 * makes no wait and one that runs behind hides none. A `delivered:` still that many minutes or more
 * before `at:`, less any difference measured, says which clock that leaves ahead: this machine's
 * behind the sending server's by at least that, or, with a difference measured, the sending
 * server's ahead of the listener's (Dispatch's, or a listener on the sender's own machine, whose
 * clocks are not measured). A smaller difference is not shown and stays in the stated wait.
 *
 * The delivery a session first gives a card is recorded in the session (`CARD_DELIVERED_ENTRY`,
 * through `CardAgesDeps.record`) and read back from it in this process and after a resume.
 * The card's write (`written`) and a request that shows a card this process holds no delivery
 * for (`annotate`) use the same order (`#fromSession`): the delivery the session records for
 * the card's event;
 * else the time its replay ledger record was written (`REPLAY_DELIVERED_ENTRY`, its `at`), when
 * the session's entries hold one; else, when they hold an entry of the card's event (written, its
 * record lost to a process that ended in between), the newest time of a `message` or
 * `custom_message` entry up to the first one; else, at the card's write, the time of that write,
 * and at a request, the time of that request when the host handed the card to this process
 * (`timestamp`) after this instance started. A card the host writes again, as a process that
 * resumed the session replays a card whose ledger record the process before it never wrote, so
 * takes the delivery of the older entry of its event, never the time of its own write, and both
 * copies read the same; a card written for the first time takes its own entry's estimate when the
 * host wrote that entry before the write's handler ran: a time no later than the write, and
 * seconds before it when the card waited for the process to start. Any of those times but the
 * session's own record is fixed when first used and recorded then. A card known by none of them
 * keeps its text as it is.
 *
 * Each of those deliveries is remembered and recorded under the session it belongs to as well as
 * the event, because one process serves a session at a time and moves between sessions: a session
 * that followed the same topic is shown the same event again, and reads it when its own host writes
 * it, hours after the session before it did. A switched session therefore takes its own record,
 * its own write, its own ledger record or its own branch position, never the time another session
 * was shown the event; a session returned to takes what it was already told.
 *
 * A request's bytes up to the newest message repeat on the next request, so the provider's prompt
 * cache can read them again: each card's delivery is fixed the first time the session uses it and
 * reused after, from memory for the `CARD_AGES_LIMIT` newest session-and-event pairs, and from the
 * session's record, which has no limit, for any other and after a resume. An append-only model
 * uses only the clock difference fixed with the time, even after a switch to and from another
 * model. Other models take the first later measurement if none was fixed with the time. The
 * session records that update with the same time, so the next process can distinguish it from
 * the original. A card with no readable record, such as one written by an older release, takes
 * its ledger record's time or branch position after a resume. The process records it when first
 * used, even if the process writes the card again before its first request.
 * That can differ from the time the process before showed by seconds: when the ledger stamped the
 * card late, and when the card has no ledger record and the host stamped its entry with the time
 * it was handed the card, seconds before the earlier release's `message_end` when the card arrived
 * while that process was still starting.
 */
export class CardAges {
  readonly #deps: CardAgesDeps;
  readonly #startedAt: number;
  readonly #delivered = new Map<string, Delivery>();

  constructor(deps: CardAgesDeps) {
    this.#deps = deps;
    this.#startedAt = deps.now();
  }

  /** The event of `message` when it is a card this process holds no delivery for in session
   *  `sessionID`: what `written` reads the session's entries for (`cardTimesReducer`). */
  writtenEvents(message: unknown, sessionID: string): string[] {
    const eventID = writtenCardIdentity(message)?.event_id;
    return eventID === undefined || this.#delivered.has(deliveryKey(sessionID, eventID))
      ? []
      : [eventID];
  }

  /**
   * The host wrote `message` in session `sessionID`. When this process holds no delivery for that
   * session and the card's event, the write fixes one in the order every caller reads
   * (`#fromSession`), whose last source here is the time of this write. So a card the host writes
   * again, as a process that resumed the session replays a card whose ledger record the process
   * before it never wrote, takes the delivery of the older entry of its event, never the time of
   * its own write. A card written for the first time takes its own entry's estimate when the host
   * wrote that entry before this handler ran (a time no later than the write, and seconds before it
   * when the card waited for the process to start), else the time of the write. `times` is what
   * that session's entries give the card's event (`writtenEvents`), read only when this process
   * holds no delivery for the pair.
   */
  written(message: unknown, sessionID: string, times: CardTimes): void {
    const eventID = writtenCardIdentity(message)?.event_id;
    if (eventID === undefined) return;
    const key = deliveryKey(sessionID, eventID);
    if (this.#delivered.has(key)) return;
    this.#fromSession(key, sessionID, eventID, times, () => this.#deps.now());
  }

  /** The events of the cards in `messages`, one model request's in session `sessionID`, that this
   *  process holds no delivery for: what `annotate` reads the session's entries for. */
  requestEvents(messages: readonly unknown[], sessionID: string): string[] {
    const events = new Set<string>();
    for (const message of messages) {
      const eventID = cardText(message)?.eventID;
      if (eventID !== undefined && !this.#delivered.has(deliveryKey(sessionID, eventID))) {
        events.add(eventID);
      }
    }
    return [...events];
  }

  /**
   * `messages`, one model request's in session `sessionID`, with each card's delivery time and,
   * when material, its wait; undefined when no card changed. A card this process holds no
   * delivery for takes one in the order every caller reads (`#fromSession`), whose last source
   * here is the time of this request when the host handed the card to this process after this
   * instance started. `times` is what that session's entries give the cards whose delivery is not
   * known yet (`requestEvents`), read at most once per request and only for those. `model` is the
   * host context's current model.
   */
  annotate(
    messages: readonly unknown[],
    times: CardTimes,
    sessionID: string,
    model?: HostModel
  ): unknown[] | undefined {
    const appendOnly = isAppendOnlyModel(model);
    let changed = false;
    const annotated = messages.map((message) => {
      const card = cardText(message);
      if (card === undefined) return message;
      const key = deliveryKey(sessionID, card.eventID);
      let delivered =
        this.#delivered.get(key) ??
        this.#fromSession(key, sessionID, card.eventID, times, () => this.#handedHere(message));
      if (delivered === undefined) return message;
      if (!appendOnly && delivered.clockOffset === undefined) {
        const clockOffset = this.#deps.clockOffset?.();
        if (clockOffset !== undefined) {
          delivered = this.#remember(key, { at: delivered.at, clockOffset, lateOffset: true });
          this.#record(sessionID, card.eventID, delivered);
        }
      }
      const clockOffset =
        appendOnly && delivered.lateOffset === true ? undefined : delivered.clockOffset;
      const text = withDelivery(card.text, delivered.at, clockOffset);
      if (text === undefined) return message;
      changed = true;
      return card.withText(text);
    });
    return changed ? annotated : undefined;
  }

  /**
   * The delivery session `sessionID` gives the card naming `eventID` (held under `key`) when this
   * process holds none, in the one order `written` and `annotate` both read: the delivery the
   * session records for the event (`recordedDeliveries`), taken as it is and not recorded again;
   * else the time the session's entries give the event (`branchTimes`: its ledger record, else
   * the newest message time up to its first entry); else `otherwise()`, the caller's last source.
   * A time read from the entries or from `otherwise` is fixed and recorded (`#fix`). Undefined
   * when no source gives one.
   */
  #fromSession(
    key: string,
    sessionID: string,
    eventID: string,
    times: CardTimes,
    otherwise: () => number | undefined
  ): Delivery | undefined {
    const recorded = times.recorded.get(eventID);
    if (recorded !== undefined) return this.#remember(key, recorded);
    const at = times.times.get(eventID) ?? otherwise();
    return at === undefined ? undefined : this.#fix(key, sessionID, eventID, at);
  }

  /** Now, for a card the host was handed after this instance started; undefined otherwise. */
  #handedHere(message: unknown): number | undefined {
    const handed =
      typeof message === "object" && message !== null && "timestamp" in message
        ? message.timestamp
        : undefined;
    return typeof handed === "number" && handed >= this.#startedAt ? this.#deps.now() : undefined;
  }

  /**
   * Fixes `at`, with the clock difference measured now, as the delivery session `sessionID` gives
   * the card naming `eventID` (held under `key`), and records it in the session.
   */
  #fix(key: string, sessionID: string, eventID: string, at: number): Delivery {
    const delivery = this.#remember(key, { at, clockOffset: this.#deps.clockOffset?.() });
    this.#record(sessionID, eventID, delivery);
    return delivery;
  }

  #record(sessionID: string, eventID: string, delivery: Delivery): void {
    this.#deps.record?.(sessionID, {
      event_id: eventID,
      at: delivery.at,
      ...(delivery.clockOffset === undefined ? {} : { clock_offset: delivery.clockOffset }),
    });
  }

  #remember(key: string, delivery: Delivery): Delivery {
    this.#delivered.set(key, delivery);
    if (this.#delivered.size > CARD_AGES_LIMIT) {
      const oldest = this.#delivered.keys().next();
      if (oldest.done !== true) this.#delivered.delete(oldest.value);
    }
    return delivery;
  }
}

/**
 * Whether the model binds reasoning to append-only Responses input with a developer system role.
 * Matches Oh My Pi's `isAppendOnlyModel` (`packages/ai/src/providers/openai-shared.ts:1020-1024`
 * at v18.18.6-sami.20261204-164134).
 */
function isAppendOnlyModel(model: HostModel | undefined): boolean {
  if (
    model?.api !== "openai-responses" ||
    model.thinking?.prefixBinding !== true ||
    !model.reasoning
  ) {
    return false;
  }
  return model.compat?.supportsDeveloperRole === true;
}

/**
 * What a remembered delivery time is held under: the session that was shown the card and the event
 * it showed. A session id holds no newline, so no pair can read as another.
 */
function deliveryKey(sessionID: string, eventID: string): string {
  return `${sessionID}\n${eventID}`;
}

/**
 * What a session's entries give the cards one call asks about (`CardAges.#fromSession`'s
 * sources): for each event, the delivery the session records for it (`recordedDeliveries`), and,
 * for an event with none, the time its entries give it (`branchTimes`).
 */
export interface CardTimes {
  readonly recorded: ReadonlyMap<string, Delivery>;
  readonly times: ReadonlyMap<string, number>;
}

/** The answer for a call that asks about no card. */
export const NO_CARD_TIMES: CardTimes = { recorded: new Map(), times: new Map() };

/** What a full read of `branch` gives `events` (`recordedDeliveries`, then `branchTimes`): the
 *  full-history reader `cardTimesReducer` folds. */
export function cardTimes(branch: readonly unknown[], events: readonly string[]): CardTimes {
  const deliveries = recordedDeliveries(branch);
  const positions = branchTimes(branch);
  const recorded = new Map<string, Delivery>();
  const times = new Map<string, number>();
  for (const event of events) {
    const delivery = deliveries.get(event);
    if (delivery !== undefined) recorded.set(event, delivery);
    else {
      const at = positions.get(event);
      if (at !== undefined) times.set(event, at);
    }
  }
  return { recorded, times };
}

/** What a full read gives the branch's card events: each event's newest recorded delivery
 *  (`recordedDeliveries`), first ledger record time and first card time (`branchTimes`). */
interface WholeCardTimes {
  readonly deliveries: Map<string, Delivery>;
  readonly ledger: Map<string, number>;
  readonly positions: Map<string, number>;
}

/** Where the time of a row of `cardTimesReducer`'s state comes from, in the order its reads take
 *  them: a recorded delivery, else a ledger record, else the card's place in time. */
type CardTimeSource = "delivery" | "ledger" | "card";

/**
 * One card event of `cardTimesReducer`'s state, from the entries since it last entered the rows:
 * the time its reads take and where that comes from; for a delivery, its clock difference (null
 * for none) and `Delivery.lateOffset`; whether entries before the row may be missing from it
 * (`returned`); and the state's clock at its last touch (null before any entry had a time), from
 * which its age counts.
 */
type CardTimesRow = [
  event: string,
  source: CardTimeSource,
  at: number,
  clockOffset: number | null,
  lateOffset: boolean,
  returned: boolean,
  touched: number | null,
];

/** What `cardTimesReducer`'s state holds, of the branch: the rows of the events an entry named
 *  most recently, the least recently named first; the newest message time, which a card's place
 *  takes; the clock, the newest time of any entry, which ages count from; the events either cap
 *  moved out of the rows, each in the slice of the clock when it left (`./dropped-slices`); and,
 *  in a fold from `init()` alone, `whole`, which `bound` drops. */
export interface CardTimesState {
  rows: CardTimesRow[];
  newest: number | null;
  clock: number | null;
  slices: DroppedSlice[];
  whole?: WholeCardTimes;
}

/**
 * The most rows `cardTimesReducer`'s state keeps, whatever their age: those an entry named most
 * recently. At a compaction, the two replayed Legion sessions held at most 996 and 974 distinct
 * card events with an entry within 72 hours of the newest message time; this leaves half as many
 * again before an event the stream can still show is displaced.
 */
const KEPT_EVENTS = 1_536;

/**
 * The rows past which `cardTimesReducer`'s state lets a row go once its last touch is 72 hours
 * older than its clock. Over their whole branches the two replayed sessions named 3,407 and 2,036
 * card events, so without it a long session's record keeps `KEPT_EVENTS` rows no reader needs.
 * Stored, 1,536 rows of 32-digit event ids take about 54 KB and 1,024 rows about 33 KB; a long
 * session's whole state at this cap, its slices included, about 41 KB. Below it no row leaves by
 * age, so a quiet session keeps the row of every card still in its context.
 */
const SOFT_KEPT_EVENTS = 1_024;

/** The row of each event of a `CardTimesState`'s rows, built from the array the first time a step
 *  or read asks of it and kept in step by every change a step makes to the array. */
const rowIndexes = new WeakMap<CardTimesRow[], Map<string, CardTimesRow>>();

function rowIndex(rows: CardTimesRow[]): Map<string, CardTimesRow> {
  let index = rowIndexes.get(rows);
  if (index === undefined) {
    index = new Map(rows.map((row) => [row[0], row]));
    rowIndexes.set(rows, index);
  }
  return index;
}

/** Whether `value` reads as a `CardTimesRow`, every number in it finite. */
function isCardTimesRow(value: unknown): value is CardTimesRow {
  return (
    Array.isArray(value) &&
    value.length === 7 &&
    typeof value[0] === "string" &&
    (value[1] === "delivery" || value[1] === "ledger" || value[1] === "card") &&
    Number.isFinite(value[2]) &&
    (value[3] === null || Number.isFinite(value[3])) &&
    typeof value[4] === "boolean" &&
    typeof value[5] === "boolean" &&
    (value[6] === null || Number.isFinite(value[6]))
  );
}

/** Whether `value` is a `WholeCardTimes`, which only `init()` makes and no record holds. */
function isWholeCardTimes(value: unknown): value is WholeCardTimes {
  return (
    typeof value === "object" &&
    value !== null &&
    "deliveries" in value &&
    value.deliveries instanceof Map &&
    "ledger" in value &&
    value.ledger instanceof Map &&
    "positions" in value &&
    value.positions instanceof Map
  );
}

/**
 * The deliveries and times the branch gives the cards a call asks about (`cardTimes`): each
 * event's newest recorded delivery (`CARD_DELIVERED_ENTRY`), else its first ledger record's time
 * (`REPLAY_DELIVERED_ENTRY`), else the newest `message` or `custom_message` time up to its first
 * card. The state keeps one row of each event an entry named, holding the one of those its reads
 * take (`CardTimesRow`), the least recently named first. Its clock is the newest time of any
 * entry, not of messages alone: the host can record a card's delivery or ledger record before
 * its card's message is written, after an idle gap, and that record is as young as its own time.
 * Each step that names an event moves its row to the newest end, touched at the clock. After each
 * step, rows leave from the least recently named end, into the slice of the clock then: past
 * `KEPT_EVENTS` rows whatever their age, and past `SOFT_KEPT_EVENTS` rows each one touched 72
 * hours or more before the clock, or before any entry had a time, up to the first younger row.
 * Each step that raises the clock forgets every slice wholly 72 hours older (`./dropped-slices`).
 * An event that left stays in its slice. All of this depends on the entries alone, so a state
 * built on a bounded one passes through the states one built from every entry passes through:
 * `bound` keeps the state as it is, and no record built on the one before can differ from one
 * built from every entry.
 *
 * An entry naming an event a slice may hold starts a fresh row of the entries from it on, marked
 * `returned`. Its read could need an entry from before the row: a delivery's `lateOffset` depends
 * on the delivery before it (`recordedDeliveries`), and a ledger record or card can follow a
 * delivery the row does not hold. So the read of a returned row throws the fence while the row
 * lives, as does the read of an event with no row that a slice may hold. A ledger time that is not
 * finite cannot pass through JSON: its event goes to the slice of no time, which no step forgets.
 *
 * A slice forgets its events 72 hours after they left. That rests on one premise: no card or
 * ledger record names an event, and no call asks about one, 72 hours after it left. The stream
 * keeps a message no longer (`DELIVERY_LEDGER_TTL_MS`, the stream's retention), so a replay shows
 * a card again only within 72 hours of its first showing, which came before the event left. A call
 * asks about the cards of one request, or the card the host writes: far fewer than the
 * `KEPT_EVENTS` events named after any event the first cap moved out, and a row leaves by age only
 * while the state holds more than `SOFT_KEPT_EVENTS` rows, so a quiet session keeps the row of
 * every card in its context. A delivery is the exception: `CardAges` records the first clock
 * difference measured later for a card still in a request, with that delivery's time, at any age.
 * Such a record came late only after a delivery of the same time, which was recorded no earlier
 * than that time and so, had it left the rows, left no earlier; its slice held it until the clock
 * passed 72 hours beyond. So a delivery with a clock difference that starts a row with a time 72
 * hours or more before the clock may lack its predecessor, and its row is marked `returned` too.
 *
 * A fold from `init()` also keeps what a full read gives every event (`whole`), so a read of it
 * answers as the full read does and never throws the fence; `bound` drops it.
 */
export function cardTimesReducer(
  fence: HistoryFence
): SessionReducer<CardTimesState, CardTimes, readonly string[]> {
  /** `event`'s row, taken out of the rows. */
  const take = (state: CardTimesState, event: string): CardTimesRow | undefined => {
    const index = rowIndex(state.rows);
    const row = index.get(event);
    if (row === undefined) return undefined;
    state.rows.splice(state.rows.indexOf(row), 1);
    index.delete(event);
    return row;
  };
  /** `row` at the newest end of the rows, touched at the clock. */
  const put = (state: CardTimesState, row: CardTimesRow): void => {
    row[6] = state.clock;
    state.rows.push(row);
    rowIndex(state.rows).set(row[0], row);
  };
  /** The rows past either cap moved out, the least recently named first, into the slice of the
   *  clock. */
  const settle = (state: CardTimesState): void => {
    const { rows, clock } = state;
    let leaving = Math.max(0, rows.length - KEPT_EVENTS);
    if (clock !== null) {
      const young = clock - DELIVERY_LEDGER_TTL_MS;
      while (leaving < rows.length - SOFT_KEPT_EVENTS) {
        const touched = rows[leaving]?.[6];
        if (touched === undefined || (touched !== null && touched > young)) break;
        leaving += 1;
      }
    }
    if (leaving === 0) return;
    const index = rowIndex(rows);
    const left = rows.splice(0, leaving);
    for (const [event] of left) index.delete(event);
    state.slices = withDroppedSlices(
      state.slices,
      left.map(([event]) => ({ at: clock, keys: [event] })),
      clock ?? Number.NEGATIVE_INFINITY
    );
  };
  /** Whether a row `event` starts may lack entries before it. */
  const returned = (state: CardTimesState, event: string, row: CardTimesRow | undefined) =>
    row?.[5] ?? mayHaveDroppedIn(state.slices, [event]);
  /** The row `entry` names, moved or started. */
  const note = (state: CardTimesState, entry: HostEntry): void => {
    const { whole, newest, clock } = state;
    if (entry.type === "custom_message") {
      const event = writtenCardIdentity(entry)?.event_id;
      if (event === undefined) return;
      if (whole !== undefined && newest !== null && !whole.positions.has(event)) {
        whole.positions.set(event, newest);
      }
      const row = take(state, event);
      if (row !== undefined) put(state, row);
      else if (newest !== null) {
        put(state, [event, "card", newest, null, false, returned(state, event, row), clock]);
      }
      return;
    }
    const time = branchRecordTime(customEntryData(entry, REPLAY_DELIVERED_ENTRY));
    if (time !== undefined) {
      const { event, at } = time;
      if (whole !== undefined && !whole.ledger.has(event)) whole.ledger.set(event, at);
      const row = take(state, event);
      if (row !== undefined && row[1] !== "card") put(state, row);
      else if (Number.isFinite(at)) {
        put(state, [event, "ledger", at, null, false, returned(state, event, row), clock]);
      } else {
        // A time that is not finite cannot pass through JSON.
        state.slices = withDroppedSlices(
          state.slices,
          [{ at: null, keys: [event] }],
          clock ?? Number.NEGATIVE_INFINITY
        );
      }
      return;
    }
    const data = customEntryData(entry, CARD_DELIVERED_ENTRY);
    if (!isCardDelivered(data)) return;
    const event = data.event_id;
    if (whole !== undefined) {
      whole.deliveries.set(event, nextDelivery(whole.deliveries.get(event), data));
    }
    const row = take(state, event);
    const delivery = nextDelivery(
      row?.[1] === "delivery"
        ? { at: row[2], clockOffset: row[3] ?? undefined, lateOffset: row[4] }
        : undefined,
      data
    );
    const afterForgotten =
      row === undefined &&
      data.clock_offset !== undefined &&
      clock !== null &&
      data.at <= clock - DELIVERY_LEDGER_TTL_MS;
    put(state, [
      event,
      "delivery",
      delivery.at,
      delivery.clockOffset ?? null,
      delivery.lateOffset === true,
      afterForgotten || returned(state, event, row),
      clock,
    ]);
  };
  return {
    id: "pi-envoy.card-times",
    version: 7,
    scope: "path",
    retains: `a row of each card event an entry named, least recently named first, of the entries since it last entered the rows: its newest recorded delivery including its late-offset flag, else its first ledger record time, else its first card time on the branch, whether entries before the row may be missing from it (a slice may have held its event when it began, or it began with a delivery with a clock difference dated 72 hours or more before the clock), and the clock at its last touch; at most ${KEPT_EVENTS} rows, and past ${SOFT_KEPT_EVENTS} rows none touched 72 hours or more before the clock; the newest message time; the clock, the newest time of any entry; and each event moved out of the rows in ${DROPPED_SLICES_FORMAT}, by the clock when it left`,
    init: () => ({
      rows: [],
      newest: null,
      clock: null,
      slices: [],
      whole: { deliveries: new Map(), ledger: new Map(), positions: new Map() },
    }),
    step(state, entry: HostEntry) {
      const stamp = entryTime(entry);
      if (stamp !== null) {
        if (entry.type === "message" || entry.type === "custom_message") {
          state.newest = Math.max(state.newest ?? stamp, stamp);
        }
        if (state.clock === null || stamp > state.clock) {
          state.clock = stamp;
          const oldest = state.slices[0];
          if (oldest !== undefined && !sliceLive(oldest[0], stamp)) {
            state.slices = state.slices.filter(([through]) => sliceLive(through, stamp));
          }
        }
      }
      note(state, entry);
      settle(state);
    },
    bound: ({ rows, newest, clock, slices }) => ({ rows, newest, clock, slices }),
    read(state, _now, events) {
      const recorded = new Map<string, Delivery>();
      const times = new Map<string, number>();
      const whole = state.whole;
      if (whole !== undefined) {
        for (const event of events) {
          const delivery = whole.deliveries.get(event);
          if (delivery !== undefined) recorded.set(event, delivery);
          else {
            const at = whole.ledger.get(event) ?? whole.positions.get(event);
            if (at !== undefined) times.set(event, at);
          }
        }
        return { recorded, times };
      }
      const index = rowIndex(state.rows);
      for (const event of events) {
        const row = index.get(event);
        if (row === undefined ? mayHaveDroppedIn(state.slices, [event]) : row[5]) {
          throw fence(
            `read pi-envoy.card-times (the delivery and times of card event ${event}, displaced from the ${KEPT_EVENTS} card events named most recently)`
          );
        }
        if (row === undefined) continue;
        if (row[1] === "delivery") {
          recorded.set(event, { at: row[2], clockOffset: row[3] ?? undefined, lateOffset: row[4] });
        } else times.set(event, row[2]);
      }
      return { recorded, times };
    },
    validate: (state): state is CardTimesState =>
      typeof state === "object" &&
      state !== null &&
      "rows" in state &&
      Array.isArray(state.rows) &&
      state.rows.every(isCardTimesRow) &&
      "newest" in state &&
      (state.newest === null || Number.isFinite(state.newest)) &&
      "clock" in state &&
      (state.clock === null || Number.isFinite(state.clock)) &&
      "slices" in state &&
      isDroppedSlices(state.slices) &&
      (!("whole" in state) || isWholeCardTimes(state.whole)),
  };
}

/** The delivery `data` records after `previous`, the event's delivery before it, if any. A clock
 *  difference recorded with the time of a delivery that had none, or whose own came late, came
 *  late. */
function nextDelivery(previous: Delivery | undefined, data: CardDelivered): Delivery {
  return {
    at: data.at,
    clockOffset: data.clock_offset,
    lateOffset:
      data.clock_offset !== undefined &&
      previous?.at === data.at &&
      (previous.clockOffset === undefined || previous.lateOffset === true),
  };
}

/**
 * The delivery each card's event has in the session's entries (`CARD_DELIVERED_ENTRY`), by event
 * id. A correction keeps the same time and adds an offset to an entry that had none. Keep
 * that distinction for append-only requests even though the newest record holds the offset.
 * Data that does not read as a recorded delivery (`isCardDelivered`) is passed over.
 */
function recordedDeliveries(entries: readonly unknown[]): Map<string, Delivery> {
  const recorded = new Map<string, Delivery>();
  for (const data of customEntries(entries, CARD_DELIVERED_ENTRY)) {
    if (!isCardDelivered(data)) continue;
    recorded.set(data.event_id, nextDelivery(recorded.get(data.event_id), data));
  }
  return recorded;
}

/**
 * Whether `data` reads as a recorded delivery (`CardDelivered`): `event_id` a string that is not
 * empty, `at` a finite number, and `clock_offset`, when set, a finite number.
 */
function isCardDelivered(data: unknown): data is CardDelivered {
  if (typeof data !== "object" || data === null) return false;
  if (!("event_id" in data) || typeof data.event_id !== "string" || data.event_id === "") {
    return false;
  }
  if (!("at" in data) || typeof data.at !== "number" || !Number.isFinite(data.at)) return false;
  return (
    !("clock_offset" in data) ||
    data.clock_offset === undefined ||
    (typeof data.clock_offset === "number" && Number.isFinite(data.clock_offset))
  );
}

/**
 * The time each card was written, from the session's entries, for a card the session records no
 * delivery for (`recordedDeliveries`): its ledger record's (`ReplayLedgerEntry.at`), else, for a
 * card whose entry is there with no record (the process ended between the host's write and the
 * record's), the newest time of a `message` or `custom_message` entry up to and including the
 * card's own. Oh My Pi writes a card's entry through its message_end persistence queue, stamped
 * with the time it was handed the card, while it appends a `custom` entry such as
 * `date-cwd-reminder` synchronously as it prepares a request, after the `context` hooks have shown
 * the card, so such an entry can stand before the card's entry with a later stamp, and no entry of
 * another type moves the time. `message` and `custom_message` entries go through the same queue,
 * in message_end order, so the newest of them up to the card's own is no later than the time the
 * session first showed the card.
 */
function branchTimes(entries: readonly unknown[]): Map<string, number> {
  const ledger = new Map<string, number>();
  const positions = new Map<string, number>();
  let newest = Number.NEGATIVE_INFINITY;
  for (const entry of entries) {
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
    if (entry.type === "message" || entry.type === "custom_message") {
      const stamp = entryTime(entry);
      if (stamp !== null) newest = Math.max(newest, stamp);
    }
    if (entry.type === "custom_message") {
      const eventID = writtenCardIdentity(entry)?.event_id;
      if (eventID !== undefined && !positions.has(eventID) && Number.isFinite(newest)) {
        positions.set(eventID, newest);
      }
      continue;
    }
    const time = branchRecordTime(customEntryData(entry, REPLAY_DELIVERED_ENTRY));
    if (time !== undefined && !ledger.has(time.event)) ledger.set(time.event, time.at);
  }
  for (const [eventID, at] of positions) if (!ledger.has(eventID)) ledger.set(eventID, at);
  return ledger;
}

/** The card `message` is, when it is an `envoy-message` card naming an event with an `envoy:` block. */
function cardText(message: unknown): CardText | undefined {
  if (typeof message !== "object" || message === null) return undefined;
  if (!("role" in message) || message.role !== "custom") return undefined;
  const eventID = writtenCardIdentity(message)?.event_id;
  if (eventID === undefined) return undefined;
  const content: unknown = "content" in message ? message.content : undefined;
  if (typeof content === "string") {
    if (!content.startsWith("envoy:\n")) return undefined;
    return { eventID, text: content, withText: (text) => ({ ...message, content: text }) };
  }
  if (!Array.isArray(content)) return undefined;
  for (const [block, part] of content.entries()) {
    if (typeof part !== "object" || part === null) continue;
    const text = "text" in part ? part.text : undefined;
    if (typeof text !== "string" || !text.startsWith("envoy:\n")) continue;
    return {
      eventID,
      text,
      withText: (replaced) => ({
        ...message,
        content: content.map((other, index) =>
          index === block ? { ...part, text: replaced } : other
        ),
      }),
    };
  }
  return undefined;
}

/**
 * The line an `envoy:` block dates a card's send by, two spaces in, as the renderers encode it:
 * `at:` on the card a frame is rendered as (`renderInbound`), `published_at:` on the notice shown
 * in place of a frame the session could not be shown (`failureNoticeFields`).
 */
const SENT_LINE = /^ {2}(at|published_at): (.+)$/;

/** The `delivered:` line this module adds, which another copy of the extension may have added. */
const DELIVERED_LINE = /^ {2}delivered: /;

/**
 * A card's text with `delivered:`, and `waited:` and `clocks:` when material, after the line that
 * dates its send; undefined for a text with no such line, or one that already says when it was
 * delivered. `clockOffset` is how far this machine's clock ran ahead of the Envoy listener's
 * (negative: behind), when known and allowed on the request's model.
 */
export function withDelivery(
  text: string,
  delivered: number,
  clockOffset?: number
): string | undefined {
  const lines = text.split("\n");
  const sentIndex = lines.findIndex((line) => SENT_LINE.test(line));
  if (sentIndex < 0 || lines.some((line) => DELIVERED_LINE.test(line))) return undefined;
  const matched = SENT_LINE.exec(lines[sentIndex] ?? "");
  const field = matched?.[1] ?? "at";
  const sent = Date.parse(toonString(matched?.[2] ?? ""));
  const fields: Record<string, string> = { delivered: inboundTimestamp(delivered) };
  if (!Number.isNaN(sent)) {
    // `delivered - sent` crosses two clocks: this machine's and the sending server's.
    const gap = delivered - sent;
    const skew =
      clockOffset !== undefined && Math.abs(clockOffset) >= MATERIAL_WAIT_MS ? clockOffset : 0;
    const waitedMs = gap - skew;
    const whose = `delivered is this machine's clock and ${field} the sending server's`;
    if (waitedMs >= MATERIAL_WAIT_MS) {
      const less = skew === 0 ? "" : ", less the difference in clocks";
      fields.waited = `${duration(waitedMs)} between ${field} and delivered${less}; ${whose}, and ${field} is when it was sent, not the present time`;
    }
    const said: string[] = [];
    if (skew !== 0) {
      const way = skew > 0 ? "ahead of" : "behind";
      said.push(
        `this machine's clock runs ${duration(Math.abs(skew))} ${way} the Envoy listener's, read from the listener's replies`
      );
    }
    // A card delivered before it was sent, by this machine's clock less any difference measured.
    if (waitedMs <= -MATERIAL_WAIT_MS) {
      const early = duration(-waitedMs);
      said.push(
        skew === 0
          ? `delivered is ${early} before ${field}, so this machine's clock runs at least ${early} behind the sending server's`
          : `delivered is still ${early} before ${field} less that difference, so the sending server's clock runs at least ${early} ahead of the Envoy listener's`
      );
    }
    if (said.length > 0) fields.clocks = `${said.join("; ")}; ${whose}`;
  }
  const added = encode(fields)
    .split("\n")
    .map((line) => `  ${line}`);
  return [...lines.slice(0, sentIndex + 1), ...added, ...lines.slice(sentIndex + 1)].join("\n");
}

/** A TOON value as a string: a quoted one is JSON. */
function toonString(raw: string): string {
  if (!raw.startsWith('"')) return raw;
  try {
    const value: unknown = JSON.parse(raw);
    return typeof value === "string" ? value : raw;
  } catch {
    return raw;
  }
}

/** A wait in whole minutes: `52 min`, or `4 h 45 min`. */
export function duration(ms: number): string {
  const minutes = Math.floor(ms / 60_000);
  const hours = Math.floor(minutes / 60);
  return hours === 0 ? `${minutes} min` : `${hours} h ${minutes % 60} min`;
}
