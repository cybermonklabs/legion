import { createHash } from "node:crypto";
import { inboundTimestamp } from "@legion/envoy-client/delivery";
import { DELIVERY_LEDGER_TTL_MS } from "@legion/envoy-client/delivery-ledger";
import { customData } from "@legion/pi-shared/custom-entry";
import { grownFold } from "@legion/pi-shared/grown-fold";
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
import { fields } from "./transcript-messages";

export const MATERIAL_WAIT_MS = 15 * 60_000;

export const CARD_AGES_LIMIT = 20_000;

export const CARD_DELIVERED_ENTRY = "envoy-card-delivered";

export interface CardDelivered {
  readonly event_id: string;
  readonly at: number;
  readonly clock_offset?: number;
}

export interface CardAgesDeps {
  readonly now: () => number;
  readonly clockOffset?: () => number | undefined;
  readonly record?: (sessionID: string, entry: CardDelivered) => void;
}

export interface Delivery {
  readonly at: number;
  readonly clockOffset: number | undefined;
  readonly lateOffset?: boolean;
}

/** A card a reader asks about, with the time of its message where that has one. */
export interface AskedCard {
  readonly event: string;
  readonly at: number | undefined;
}

function messageTime(message: unknown): number | undefined {
  const time = fields(message)?.timestamp;
  return typeof time === "number" && Number.isFinite(time) ? time : undefined;
}

interface CardText {
  readonly eventID: string;
  readonly text: string;
  readonly withText: (text: string) => unknown;
}

export class CardAges {
  readonly #deps: CardAgesDeps;
  readonly #startedAt: number;
  readonly #delivered = new Map<string, Delivery>();

  constructor(deps: CardAgesDeps) {
    this.#deps = deps;
    this.#startedAt = deps.now();
  }

  writtenEvents(message: unknown, sessionID: string): AskedCard[] {
    const event = writtenCardIdentity(message)?.event_id;
    return event === undefined || this.#delivered.has(deliveryKey(sessionID, event))
      ? []
      : [{ event, at: this.#deps.now() }];
  }

  written(message: unknown, sessionID: string, times: CardTimes): void {
    const eventID = writtenCardIdentity(message)?.event_id;
    if (eventID === undefined) return;
    const key = deliveryKey(sessionID, eventID);
    if (this.#delivered.has(key)) return;
    this.#fromSession(key, sessionID, eventID, times, () => this.#deps.now());
  }

  requestEvents(messages: readonly unknown[], sessionID: string): AskedCard[] {
    const cards = new Map<string, AskedCard>();
    for (const message of messages) {
      const event = cardText(message)?.eventID;
      if (event !== undefined && !this.#delivered.has(deliveryKey(sessionID, event))) {
        cards.set(event, { event, at: messageTime(message) });
      }
    }
    return [...cards.values()];
  }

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

  #handedHere(message: unknown): number | undefined {
    const handed = messageTime(message);
    return handed !== undefined && handed >= this.#startedAt ? this.#deps.now() : undefined;
  }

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

function deliveryKey(sessionID: string, eventID: string): string {
  return `${sessionID}\n${eventID}`;
}

export interface CardTimes {
  readonly recorded: ReadonlyMap<string, Delivery>;
  readonly times: ReadonlyMap<string, number>;
}

export const NO_CARD_TIMES: CardTimes = { recorded: new Map(), times: new Map() };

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

interface WholeCardTimes {
  readonly deliveries: Map<string, Delivery>;
  readonly ledger: Map<string, number>;
  readonly positions: Map<string, number>;
}

type CardTimeSource = "delivery" | "ledger" | "card";

type CardTimesRow = [
  key: string,
  source: CardTimeSource,
  at: number,
  clockOffset: number | null,
  lateOffset: boolean,
  returned: boolean,
  touchedMinute: number | null,
];

/** The rows as a record holds them, a value of each per row. By column and as differences they
 *  take under half of what the rows themselves take there once compressed. */
interface StoredRows {
  /** The rows' keys end to end, in base64. */
  readonly keys: string;
  /** A digit of base 12: the source, the late-offset flag and the returned flag. */
  readonly marks: string;
  /** Each `at` less the one before it. */
  readonly at: readonly number[];
  readonly clockOffset: readonly (number | null)[];
  /** Each touched minute less the minute of the row's `at`. */
  readonly touched: readonly (number | null)[];
}

export interface CardTimesState {
  rows: CardTimesRow[] | StoredRows;
  newest: number | null;
  clock: number | null;
  slices: DroppedSlice[];
  /** The end of the newest slice forgotten: an event that left the rows before then is in none. */
  forgottenThrough: number | null;
  whole?: WholeCardTimes;
}

const KEPT_EVENTS = 1_536;

const SOFT_KEPT_EVENTS = 1_024;

const KEY_BYTES = 10;

/** What a row and the slices know an event by. A row only looks an event up and never gives its
 *  id back, and the random bytes of whole ids are most of what the rows took in a record. */
export function cardEventKey(event: string): string {
  return createHash("sha256").update(event, "utf8").digest().toString("base64url", 0, KEY_BYTES);
}

const MINUTE = 60_000;

const SOURCES: readonly CardTimeSource[] = ["delivery", "ledger", "card"];

function storedRows(rows: readonly CardTimesRow[]): StoredRows {
  return {
    keys: Buffer.concat(rows.map(([key]) => Buffer.from(key, "base64url"))).toString("base64"),
    marks: rows
      .map(([, source, , , late, returned]) =>
        (SOURCES.indexOf(source) * 4 + Number(late) * 2 + Number(returned)).toString(12)
      )
      .join(""),
    at: rows.map(([, , at], place) => at - (rows[place - 1]?.[2] ?? 0)),
    clockOffset: rows.map(([, , , clockOffset]) => clockOffset),
    touched: rows.map(([, , at, , , , touched]) =>
      touched === null ? null : touched - Math.floor(at / MINUTE)
    ),
  };
}

/** The rows of a state, a stored one's or a live one's. */
export function cardTimesRows(rows: CardTimesState["rows"]): CardTimesRow[] {
  if (Array.isArray(rows)) return rows;
  const keys = Buffer.from(rows.keys, "base64");
  let at = 0;
  return Array.from(rows.marks, (digit, place): CardTimesRow => {
    const mark = Number.parseInt(digit, 12);
    const touched = rows.touched[place] ?? null;
    at += rows.at[place] ?? 0;
    return [
      keys.toString("base64url", place * KEY_BYTES, (place + 1) * KEY_BYTES),
      SOURCES[mark >> 2] ?? "card",
      at,
      rows.clockOffset[place] ?? null,
      (mark & 2) !== 0,
      (mark & 1) !== 0,
      touched === null ? null : touched + Math.floor(at / MINUTE),
    ];
  });
}

const rowIndexes = new WeakMap<CardTimesState["rows"], Map<string, CardTimesRow>>();

function rowIndex(rows: CardTimesState["rows"]): Map<string, CardTimesRow> {
  let index = rowIndexes.get(rows);
  if (index === undefined) {
    index = new Map(cardTimesRows(rows).map((row) => [row[0], row]));
    rowIndexes.set(rows, index);
  }
  return index;
}

function isStoredRows(value: unknown): value is StoredRows {
  const stored = fields(value);
  if (typeof stored?.keys !== "string" || typeof stored.marks !== "string") return false;
  const rows = stored.marks.length;
  const column = (values: unknown, valid: (value: unknown) => boolean): boolean =>
    Array.isArray(values) && values.length === rows && values.every(valid);
  return (
    /^[0-9ab]*$/.test(stored.marks) &&
    Buffer.from(stored.keys, "base64").length === rows * KEY_BYTES &&
    column(stored.at, Number.isSafeInteger) &&
    column(stored.clockOffset, (value) => value === null || Number.isFinite(value)) &&
    column(stored.touched, (value) => value === null || Number.isSafeInteger(value))
  );
}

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

export function cardTimesReducer(
  fence: HistoryFence
): SessionReducer<CardTimesState, CardTimes, readonly (string | AskedCard)[]> {
  const opened = (state: CardTimesState): CardTimesRow[] => {
    if (Array.isArray(state.rows)) return state.rows;
    const rows = cardTimesRows(state.rows);
    state.rows = rows;
    return rows;
  };
  const take = (state: CardTimesState, key: string): CardTimesRow | undefined => {
    const rows = opened(state);
    const index = rowIndex(rows);
    const row = index.get(key);
    if (row === undefined) return undefined;
    rows.splice(rows.indexOf(row), 1);
    index.delete(key);
    return row;
  };
  /** Puts `row` last, touched now. */
  const put = (state: CardTimesState, row: CardTimesRow): void => {
    const rows = opened(state);
    // Rounded up, so no row leaves before 72 hours.
    row[6] = state.clock === null ? null : Math.ceil(state.clock / MINUTE);
    rows.push(row);
    rowIndex(rows).set(row[0], row);
  };
  /** For an event whose time no row can store: a read of it then loads the history. */
  const forget = (state: CardTimesState, key: string): void => {
    state.slices = withDroppedSlices(
      state.slices,
      [{ at: null, keys: [key] }],
      state.clock ?? Number.NEGATIVE_INFINITY
    );
  };
  const settle = (state: CardTimesState): void => {
    const { clock } = state;
    const rows = opened(state);
    let leaving = Math.max(0, rows.length - KEPT_EVENTS);
    if (clock !== null) {
      const young = clock - DELIVERY_LEDGER_TTL_MS;
      while (leaving < rows.length - SOFT_KEPT_EVENTS) {
        const touched = rows[leaving]?.[6];
        if (touched === undefined || (touched !== null && touched * MINUTE > young)) break;
        leaving += 1;
      }
    }
    if (leaving === 0) return;
    const index = rowIndex(rows);
    const left = rows.splice(0, leaving);
    for (const [key] of left) index.delete(key);
    state.slices = withDroppedSlices(
      state.slices,
      left.map(([key]) => ({ at: clock, keys: [key] })),
      clock ?? Number.NEGATIVE_INFINITY
    );
  };
  const returned = (state: CardTimesState, key: string, row: CardTimesRow | undefined) =>
    row?.[5] ?? mayHaveDroppedIn(state.slices, [key]);
  const note = (state: CardTimesState, entry: HostEntry): void => {
    const { whole, newest, clock } = state;
    if (entry.type === "custom_message") {
      const event = writtenCardIdentity(entry)?.event_id;
      if (event === undefined) return;
      if (whole !== undefined && newest !== null && !whole.positions.has(event)) {
        whole.positions.set(event, newest);
      }
      const key = cardEventKey(event);
      const row = take(state, key);
      if (row !== undefined) put(state, row);
      else if (newest !== null) {
        put(state, [key, "card", newest, null, false, returned(state, key, row), null]);
      }
      return;
    }
    const time = branchRecordTime(customData(entry, REPLAY_DELIVERED_ENTRY));
    if (time !== undefined) {
      const { event, at } = time;
      if (whole !== undefined && !whole.ledger.has(event)) whole.ledger.set(event, at);
      const key = cardEventKey(event);
      const row = take(state, key);
      if (row !== undefined && row[1] !== "card") put(state, row);
      else if (Number.isSafeInteger(at)) {
        put(state, [key, "ledger", at, null, false, returned(state, key, row), null]);
      } else forget(state, key);
      return;
    }
    const data = customData(entry, CARD_DELIVERED_ENTRY);
    if (!isCardDelivered(data)) return;
    const event = data.event_id;
    if (whole !== undefined) {
      whole.deliveries.set(event, nextDelivery(whole.deliveries.get(event), data));
    }
    const key = cardEventKey(event);
    const row = take(state, key);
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
    if (!Number.isSafeInteger(delivery.at)) {
      forget(state, key);
      return;
    }
    put(state, [
      key,
      "delivery",
      delivery.at,
      delivery.clockOffset ?? null,
      delivery.lateOffset === true,
      afterForgotten || returned(state, key, row),
      null,
    ]);
  };
  return {
    id: "pi-envoy.card-times",
    version: 9,
    scope: "path",
    retains: `a row of each card event an entry named, under the first ${KEY_BYTES} bytes of its id's SHA-256 and by column, least recently named first, of the entries since it last entered the rows: its newest recorded delivery including its late-offset flag, else its first ledger record time, else its first card time on the branch, whether entries before the row may be missing from it (a slice may have held its event when it began, or it began with a delivery with a clock difference dated 72 hours or more before the clock), and the clock at its last touch in minutes, rounded up; at most ${KEPT_EVENTS} rows, and past ${SOFT_KEPT_EVENTS} rows none touched 72 hours or more before the clock; the newest message time; the clock, the newest time of any entry; and each event moved out of the rows, by its key, in ${DROPPED_SLICES_FORMAT}, by the clock when it left, and the end of the newest slice forgotten`,
    init: () => ({
      rows: [],
      newest: null,
      clock: null,
      slices: [],
      forgottenThrough: null,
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
          const forgotten = state.slices.filter(([through]) => !sliceLive(through, stamp)).at(-1);
          if (forgotten !== undefined) {
            state.forgottenThrough = forgotten[0];
            state.slices = state.slices.filter(([through]) => sliceLive(through, stamp));
          }
        }
      }
      note(state, entry);
      settle(state);
    },
    bound: ({ rows, newest, clock, slices, forgottenThrough }) => ({
      rows: Array.isArray(rows) ? storedRows(rows) : rows,
      newest,
      clock,
      slices,
      forgottenThrough,
    }),
    // A card with no row and in no slice has no time to give, unless its row may have left into a slice since
    // forgotten. That left no sooner than the card came, so a card younger than every forgotten slice was in none. A card
    // whose time nobody gives counts as older: a load too many is slow, a missing time is wrong.
    read(state, _now, cards) {
      const recorded = new Map<string, Delivery>();
      const times = new Map<string, number>();
      const whole = state.whole;
      if (whole !== undefined) {
        for (const card of cards) {
          const event = typeof card === "string" ? card : card.event;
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
      const { slices, forgottenThrough } = state;
      for (const card of cards) {
        const { event, at } = typeof card === "string" ? { event: card, at: undefined } : card;
        const key = cardEventKey(event);
        const row = index.get(key);
        const forgotten = forgottenThrough !== null && (at === undefined || at < forgottenThrough);
        if (row === undefined ? forgotten || mayHaveDroppedIn(slices, [key]) : row[5]) {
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
    // The state of `init` has `whole`; the state of a record has none, and its rows by column.
    validate: (state): state is CardTimesState =>
      typeof state === "object" &&
      state !== null &&
      "rows" in state &&
      "newest" in state &&
      (state.newest === null || Number.isFinite(state.newest)) &&
      "clock" in state &&
      (state.clock === null || Number.isFinite(state.clock)) &&
      "slices" in state &&
      isDroppedSlices(state.slices) &&
      "forgottenThrough" in state &&
      (state.forgottenThrough === null || Number.isFinite(state.forgottenThrough)) &&
      ("whole" in state
        ? isWholeCardTimes(state.whole) && Array.isArray(state.rows)
        : isStoredRows(state.rows)),
  };
}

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

const recordedDeliveries = grownFold<Map<string, Delivery>>(
  () => new Map(),
  (recorded, entry) => {
    const data = customData(entry, CARD_DELIVERED_ENTRY);
    if (!isCardDelivered(data)) return;
    recorded.set(data.event_id, nextDelivery(recorded.get(data.event_id), data));
  }
);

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

interface BranchTimes {
  newest: number;
  readonly positions: Map<string, number>;
  readonly ledger: Map<string, number>;
}

const foldBranchTimes = grownFold<BranchTimes>(
  () => ({ ledger: new Map(), newest: Number.NEGATIVE_INFINITY, positions: new Map() }),
  (times, entry) => {
    if (typeof entry !== "object" || entry === null || !("type" in entry)) return;
    if (entry.type === "message" || entry.type === "custom_message") {
      const stamp = entryTime(entry);
      if (stamp !== null) times.newest = Math.max(times.newest, stamp);
    }
    if (entry.type === "custom_message") {
      const eventID = writtenCardIdentity(entry)?.event_id;
      if (eventID !== undefined && !times.positions.has(eventID) && Number.isFinite(times.newest)) {
        times.positions.set(eventID, times.newest);
      }
      return;
    }
    const time = branchRecordTime(customData(entry, REPLAY_DELIVERED_ENTRY));
    if (time !== undefined && !times.ledger.has(time.event)) times.ledger.set(time.event, time.at);
  }
);

function branchTimes(entries: readonly unknown[]): Map<string, number> {
  const { ledger, positions } = foldBranchTimes(entries);
  const times = new Map(ledger);
  for (const [eventID, at] of positions) if (!times.has(eventID)) times.set(eventID, at);
  return times;
}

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

const SENT_LINE = /^ {2}(at|published_at): (.+)$/;

const DELIVERED_LINE = /^ {2}delivered: /;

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

function toonString(raw: string): string {
  if (!raw.startsWith('"')) return raw;
  try {
    const value: unknown = JSON.parse(raw);
    return typeof value === "string" ? value : raw;
  } catch {
    return raw;
  }
}

function duration(ms: number): string {
  const minutes = Math.floor(ms / 60_000);
  const hours = Math.floor(minutes / 60);
  return hours === 0 ? `${minutes} min` : `${hours} h ${minutes % 60} min`;
}
