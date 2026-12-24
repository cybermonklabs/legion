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

  writtenEvents(message: unknown, sessionID: string): string[] {
    const eventID = writtenCardIdentity(message)?.event_id;
    return eventID === undefined || this.#delivered.has(deliveryKey(sessionID, eventID))
      ? []
      : [eventID];
  }

  written(message: unknown, sessionID: string, times: CardTimes): void {
    const eventID = writtenCardIdentity(message)?.event_id;
    if (eventID === undefined) return;
    const key = deliveryKey(sessionID, eventID);
    if (this.#delivered.has(key)) return;
    this.#fromSession(key, sessionID, eventID, times, () => this.#deps.now());
  }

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
    const handed =
      typeof message === "object" && message !== null && "timestamp" in message
        ? message.timestamp
        : undefined;
    return typeof handed === "number" && handed >= this.#startedAt ? this.#deps.now() : undefined;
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
  event: string,
  source: CardTimeSource,
  at: number,
  clockOffset: number | null,
  lateOffset: boolean,
  returned: boolean,
  touched: number | null,
];

export interface CardTimesState {
  rows: CardTimesRow[];
  newest: number | null;
  clock: number | null;
  slices: DroppedSlice[];
  whole?: WholeCardTimes;
}

const KEPT_EVENTS = 1_536;

const SOFT_KEPT_EVENTS = 1_024;

const rowIndexes = new WeakMap<CardTimesRow[], Map<string, CardTimesRow>>();

function rowIndex(rows: CardTimesRow[]): Map<string, CardTimesRow> {
  let index = rowIndexes.get(rows);
  if (index === undefined) {
    index = new Map(rows.map((row) => [row[0], row]));
    rowIndexes.set(rows, index);
  }
  return index;
}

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
): SessionReducer<CardTimesState, CardTimes, readonly string[]> {
  const take = (state: CardTimesState, event: string): CardTimesRow | undefined => {
    const index = rowIndex(state.rows);
    const row = index.get(event);
    if (row === undefined) return undefined;
    state.rows.splice(state.rows.indexOf(row), 1);
    index.delete(event);
    return row;
  };
  const put = (state: CardTimesState, row: CardTimesRow): void => {
    row[6] = state.clock;
    state.rows.push(row);
    rowIndex(state.rows).set(row[0], row);
  };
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
  const returned = (state: CardTimesState, event: string, row: CardTimesRow | undefined) =>
    row?.[5] ?? mayHaveDroppedIn(state.slices, [event]);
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
    const time = branchRecordTime(customData(entry, REPLAY_DELIVERED_ENTRY));
    if (time !== undefined) {
      const { event, at } = time;
      if (whole !== undefined && !whole.ledger.has(event)) whole.ledger.set(event, at);
      const row = take(state, event);
      if (row !== undefined && row[1] !== "card") put(state, row);
      else if (Number.isFinite(at)) {
        put(state, [event, "ledger", at, null, false, returned(state, event, row), clock]);
      } else {
        state.slices = withDroppedSlices(
          state.slices,
          [{ at: null, keys: [event] }],
          clock ?? Number.NEGATIVE_INFINITY
        );
      }
      return;
    }
    const data = customData(entry, CARD_DELIVERED_ENTRY);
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
