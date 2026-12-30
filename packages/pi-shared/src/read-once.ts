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

const CARD_FIELDS = ["event_id", "dedupe_key", "dispatchMessageId"] as const;
const CARD_TYPE = "envoy-message";
const SKILL_PROMPT_TYPE = "skill-prompt";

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

function cardDetails(raw: object): Record<string, unknown> {
  const details: Record<string, unknown> = {};
  for (const field of CARD_FIELDS) {
    const found = stringField(raw, field);
    if (found !== undefined) details[field] = found;
  }
  if ("localNotice" in raw) details["localNotice"] = Reflect.get(raw, "localNotice") === true;
  if ("envoyIdentity" in raw) details["envoyIdentity"] = Reflect.get(raw, "envoyIdentity");
  return details;
}

function skillPromptDetails(raw: object): Record<string, unknown> {
  const prompt = stringField(raw, "prompt");
  if (prompt !== undefined) return { prompt };
  const name = stringField(raw, "name");
  if (name === undefined) return {};
  const args = stringField(raw, "args");
  return args === undefined ? { name } : { args, name };
}

function readFacts(value: object): StoredFacts | undefined {
  const role = "role" in value ? value.role : undefined;
  const custom = role === "custom" || ("type" in value && value.type === "custom_message");
  if (!custom && role !== "user") return undefined;
  const rawTag: unknown = "tag" in value ? value.tag : undefined;
  const tag = typeof rawTag === "string" ? rawTag : undefined;
  const customType = custom && "customType" in value ? value.customType : undefined;
  if (customType !== CARD_TYPE && customType !== SKILL_PROMPT_TYPE) {
    return tag === undefined ? undefined : { tag };
  }
  const raw: unknown = "details" in value ? value.details : undefined;
  const card = customType === CARD_TYPE;
  const details =
    typeof raw !== "object" || raw === null
      ? undefined
      : card
        ? cardDetails(raw)
        : skillPromptDetails(raw);
  const facts = {
    ...(tag === undefined ? {} : { tag }),
    ...(details === undefined ? {} : { details }),
  };
  if (!card) return facts;
  const minted = stringField(raw, "envoyCard");
  const event = stringField(details, "event_id");
  if (event !== undefined) return { ...facts, cardKey: minted ?? event };
  const content: unknown = "content" in value ? value.content : undefined;
  const cardEvent = readInboundCard(cardText(content))?.id;
  return {
    ...facts,
    cardKey: minted ?? stringField(details, "dispatchMessageId") ?? cardContentDigest(content),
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
