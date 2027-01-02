import { readInboundCard } from "@legion/envoy-client/inbound-card";
import { cardContentDigest, cardText } from "./card-content";

export function readOnce<T extends {}>(
  read: (value: object) => T | undefined
): (value: object) => T | undefined {
  const known = new WeakMap<object, T | null>();
  return (value) => {
    const kept = known.get(value);
    if (kept !== undefined) return kept ?? undefined;
    const fact = read(value);
    known.set(value, fact ?? null);
    return fact;
  };
}

export const STORED_SOURCE: unique symbol = Symbol("legion.storedSource");

const IDENTITY_DETAILS = [
  "envoyCard",
  "envoyIdentity",
  "event_id",
  "dedupe_key",
  "dispatchMessageId",
  "localNotice",
  "noticeId",
  "name",
  "args",
  "prompt",
];

const KEYED_CUSTOM_TYPES: ReadonlySet<unknown> = new Set(["envoy-message", "skill-prompt"]);

export interface StoredFacts {
  readonly tag?: string;
  readonly details?: Readonly<Record<string, unknown>>;
  readonly cardKey?: string;
  readonly cardEvent?: string;
}

const NO_FACTS: StoredFacts = {};

export function stringField(value: unknown, field: string): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const found: unknown = Reflect.get(value, field);
  return typeof found === "string" && found !== "" ? found : undefined;
}

function readFacts(value: object): StoredFacts | undefined {
  const role = "role" in value ? value.role : undefined;
  const custom = role === "custom" || ("type" in value && value.type === "custom_message");
  if (!custom && role !== "user") return undefined;
  const rawTag: unknown = "tag" in value ? value.tag : undefined;
  const tag = typeof rawTag === "string" ? rawTag : undefined;
  const keyed = custom && "customType" in value && KEYED_CUSTOM_TYPES.has(value.customType);
  if (!keyed) return tag === undefined ? undefined : { tag };
  const raw: unknown = "details" in value ? value.details : undefined;
  let details: Record<string, unknown> | undefined;
  if (typeof raw === "object" && raw !== null) {
    details = {};
    for (const field of IDENTITY_DETAILS) {
      if (field in raw) details[field] = Reflect.get(raw, field);
    }
  }
  const facts = {
    ...(tag === undefined ? {} : { tag }),
    ...(details === undefined ? {} : { details }),
  };
  if (!("customType" in value) || value.customType !== "envoy-message") return facts;
  const card = stringField(details, "envoyCard");
  const event = stringField(details, "event_id");
  if (event !== undefined) return { ...facts, cardKey: card ?? event };
  const content: unknown = "content" in value ? value.content : undefined;
  const cardEvent = readInboundCard(cardText(content))?.id;
  return {
    ...facts,
    cardKey: card ?? stringField(details, "dispatchMessageId") ?? cardContentDigest(content),
    ...(cardEvent === undefined ? {} : { cardEvent }),
  };
}

const readFactsOnce = readOnce(readFacts);

export function storedFacts(value: object): StoredFacts {
  const source: unknown = Reflect.get(value, STORED_SOURCE);
  return readFactsOnce(typeof source === "object" && source !== null ? source : value) ?? NO_FACTS;
}

export function storedTag(value: unknown): string | undefined {
  return typeof value === "object" && value !== null ? storedFacts(value).tag : undefined;
}
