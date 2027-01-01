import { inboundTimestamp } from "@legion/envoy-client/delivery";
import { customData } from "@legion/pi-shared/custom-entry";
import { grownFold } from "@legion/pi-shared/grown-fold";
import type { HostModel } from "@legion/pi-shared/pi-types";
import { encode } from "@toon-format/toon";
import { recordedCardTimes } from "./host-records";
import { REPLAY_DELIVERED_ENTRY, writtenCardIdentity } from "./missed-messages";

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

interface Delivery {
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

  written(message: unknown, sessionID: string, branch: () => readonly unknown[]): void {
    const eventID = writtenCardIdentity(message)?.event_id;
    if (eventID === undefined) return;
    const key = deliveryKey(sessionID, eventID);
    if (this.#delivered.has(key)) return;
    this.#fromSession(key, sessionID, eventID, sessionReads(branch), () => this.#deps.now());
  }

  annotate(
    messages: readonly unknown[],
    branch: () => readonly unknown[],
    sessionID: string,
    model?: HostModel
  ): unknown[] | undefined {
    const appendOnly = isAppendOnlyModel(model);
    const reads = sessionReads(branch);
    let changed = false;
    const annotated = messages.map((message) => {
      const card = cardText(message);
      if (card === undefined) return message;
      const key = deliveryKey(sessionID, card.eventID);
      let delivered =
        this.#delivered.get(key) ??
        this.#fromSession(key, sessionID, card.eventID, reads, () => this.#handedHere(message));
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
    reads: SessionReads,
    otherwise: () => number | undefined
  ): Delivery | undefined {
    const recorded = reads.recorded().get(eventID);
    if (recorded !== undefined) return this.#remember(key, recorded);
    const at = reads.times().get(eventID) ?? otherwise();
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

interface SessionReads {
  readonly recorded: () => Map<string, Delivery>;
  readonly times: () => Map<string, number>;
}

function sessionReads(branch: () => readonly unknown[]): SessionReads {
  let entries: readonly unknown[] | undefined;
  let recorded: Map<string, Delivery> | undefined;
  let times: Map<string, number> | undefined;
  return {
    recorded: () => {
      entries ??= branch();
      recorded ??= recordedDeliveries(entries);
      return recorded;
    },
    times: () => {
      entries ??= branch();
      times ??= branchTimes(entries);
      return times;
    },
  };
}

const recordedDeliveries = grownFold<Map<string, Delivery>>(
  () => new Map(),
  (recorded, entry) => {
    const data = customData(entry, CARD_DELIVERED_ENTRY);
    if (!isCardDelivered(data)) return;
    const previous = recorded.get(data.event_id);
    const lateOffset =
      data.clock_offset !== undefined &&
      previous?.at === data.at &&
      (previous.clockOffset === undefined || previous.lateOffset === true);
    recorded.set(data.event_id, { at: data.at, clockOffset: data.clock_offset, lateOffset });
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
      const stamp = Date.parse(
        "timestamp" in entry && typeof entry.timestamp === "string" ? entry.timestamp : ""
      );
      if (!Number.isNaN(stamp)) times.newest = Math.max(times.newest, stamp);
    }
    if (entry.type === "custom_message") {
      const eventID = writtenCardIdentity(entry)?.event_id;
      if (eventID !== undefined && !times.positions.has(eventID) && Number.isFinite(times.newest)) {
        times.positions.set(eventID, times.newest);
      }
      return;
    }
    for (const [eventID, at] of recordedCardTimes(entry)) {
      if (!times.ledger.has(eventID)) times.ledger.set(eventID, at);
    }
    const data = customData(entry, REPLAY_DELIVERED_ENTRY);
    if (typeof data !== "object" || data === null) return;
    const eventID = "event_id" in data ? data.event_id : undefined;
    const at = "at" in data ? data.at : undefined;
    if (typeof eventID !== "string" || typeof at !== "number" || times.ledger.has(eventID)) return;
    times.ledger.set(eventID, at);
  }
);

function branchTimes(entries: readonly unknown[]): Map<string, number> {
  const { ledger, positions } = foldBranchTimes(entries);
  const times = new Map(ledger);
  for (const [eventID, at] of positions) if (!times.has(eventID)) times.set(eventID, at);
  return times;
}

export async function readCardTimesAhead(entries: readonly unknown[]): Promise<void> {
  await recordedDeliveries.advance(entries);
  await foldBranchTimes.advance(entries);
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
