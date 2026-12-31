import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts";
import { HandledIdentitySchema, PersonIdentitySchema } from "@legion/envoy-client/host/identity";
import { CARD_HEAD_CAP, readInboundCardHead } from "@legion/envoy-client/inbound-card";
import type { z } from "zod";
import { cardContentDigest, cardText } from "./card-content";

export function readOnce<T extends {}>(
  read: (value: object) => T | undefined,
  known = new WeakMap<object, T | null>()
): (value: object) => T | undefined {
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
const LEGACY_IDENTITY_FIELDS = ["eventId", "dedupeKey", "publicationDigest"] as const;
const keptIdentity = HandledIdentitySchema.strip().extend({
  person: PersonIdentitySchema.strip().optional(),
});
type KeptIdentity = z.output<typeof keptIdentity>;
type StoredIdentity = KeptIdentity & { readonly endedSubagentMessages?: KeptIdentity[] };
type LegacyIdentity = Partial<Pick<KeptIdentity, (typeof LEGACY_IDENTITY_FIELDS)[number]>> & {
  readonly person?: { readonly id: string };
};
const CARD_TYPE = "envoy-message";
const SKILL_PROMPT_TYPE = "skill-prompt";

export interface StoredDetails {
  readonly event_id?: string;
  readonly dedupe_key?: string;
  readonly dispatchMessageId?: string;
  readonly localNotice?: boolean;
  readonly envoyIdentity?: StoredIdentity | LegacyIdentity;
  readonly prompt?: string;
  readonly name?: string;
  readonly args?: string;
}

export interface StoredFacts {
  readonly tag?: string;
  readonly details?: StoredDetails;
  readonly cardKey?: string;
  readonly cardEvent?: string;
}

const NO_FACTS: StoredFacts = {};

export function stringField(value: unknown, field: string): string | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const found: unknown = Reflect.get(value, field);
  return typeof found === "string" && found !== "" ? found : undefined;
}

function copiedString(value: string): string {
  return Buffer.from(value, "utf16le").toString("utf16le");
}

function copyIdentity({
  dedupeKey,
  eventId,
  person,
  publicationDigest,
  sender,
  sessionId,
  sessionMail,
  silent,
  source,
  sourceEventId,
  wordsDigest,
}: KeptIdentity): KeptIdentity {
  return {
    sessionId: copiedString(sessionId),
    source: copiedString(source),
    ...(dedupeKey !== undefined && { dedupeKey: copiedString(dedupeKey) }),
    ...(eventId !== undefined && { eventId: copiedString(eventId) }),
    ...(publicationDigest !== undefined && { publicationDigest: copiedString(publicationDigest) }),
    ...(sender !== undefined && { sender: copiedString(sender) }),
    ...(sessionMail !== undefined && { sessionMail }),
    ...(silent !== undefined && { silent }),
    ...(sourceEventId !== undefined && { sourceEventId: copiedString(sourceEventId) }),
    ...(wordsDigest !== undefined && { wordsDigest: copiedString(wordsDigest) }),
    ...(person !== undefined && {
      person: {
        attempt: person.attempt,
        id: copiedString(person.id),
        mode: person.mode,
        resource: person.resource,
        target: copiedString(person.target),
        ...(person.direct !== undefined && { direct: person.direct }),
        ...(person.edited_at !== undefined && { edited_at: copiedString(person.edited_at) }),
      },
    }),
  };
}

function endedMessages(raw: unknown): KeptIdentity[] | undefined {
  const members =
    typeof raw === "object" && raw !== null ? Reflect.get(raw, "endedSubagentMessages") : undefined;
  if (!Array.isArray(members)) return undefined;
  return members.flatMap((member) => {
    const parsed = keptIdentity.safeParse(member);
    return parsed.success ? [copyIdentity(parsed.data)] : [];
  });
}

function identityFacts(raw: unknown): StoredIdentity | LegacyIdentity | undefined {
  const parsed = keptIdentity.safeParse(raw);
  if (parsed.success) {
    const ended = endedMessages(raw);
    return {
      ...copyIdentity(parsed.data),
      ...(ended !== undefined && { endedSubagentMessages: ended }),
    };
  }
  const facts: { -readonly [Field in keyof LegacyIdentity]: LegacyIdentity[Field] } = {};
  for (const field of LEGACY_IDENTITY_FIELDS) {
    const value = stringField(raw, field);
    if (value !== undefined) facts[field] = copiedString(value);
  }
  const person = typeof raw === "object" && raw !== null ? Reflect.get(raw, "person") : undefined;
  const message = stringField(person, "id");
  if (message !== undefined) facts.person = { id: copiedString(message) };
  return Object.keys(facts).length === 0 ? undefined : facts;
}

function cardDetails(raw: object): StoredDetails {
  const details: { -readonly [Field in keyof StoredDetails]: StoredDetails[Field] } = {};
  for (const field of CARD_FIELDS) {
    const found = stringField(raw, field);
    if (found !== undefined) details[field] = copiedString(found);
  }
  if ("localNotice" in raw) details.localNotice = Reflect.get(raw, "localNotice") === true;
  const identity = identityFacts(Reflect.get(raw, "envoyIdentity"));
  if (identity !== undefined) details.envoyIdentity = identity;
  return details;
}

function partCopy(value: string): string {
  return copiedString(capAgentStreamText(value, AGENT_STREAM_LIMITS.partChars));
}

function skillPromptDetails(raw: object): StoredDetails {
  const prompt = stringField(raw, "prompt");
  if (prompt !== undefined) return { prompt: partCopy(prompt) };
  const name = stringField(raw, "name");
  if (name === undefined) return {};
  const args = stringField(raw, "args");
  return args === undefined
    ? { name: partCopy(name) }
    : { args: partCopy(args), name: partCopy(name) };
}

function readFacts(value: object): StoredFacts | undefined {
  const role = "role" in value ? value.role : undefined;
  const custom = role === "custom" || ("type" in value && value.type === "custom_message");
  if (!custom && role !== "user") return undefined;
  const rawTag: unknown = "tag" in value ? value.tag : undefined;
  const tag = typeof rawTag === "string" ? copiedString(rawTag) : undefined;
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
  const key = minted === undefined ? undefined : copiedString(minted);
  const event = stringField(details, "event_id");
  if (event !== undefined) return { ...facts, cardKey: key ?? event };
  const content: unknown = "content" in value ? value.content : undefined;
  const cardEvent = readInboundCardHead(cardText(content, CARD_HEAD_CAP + 1), CARD_HEAD_CAP)?.id;
  return {
    ...facts,
    cardKey: key ?? stringField(details, "dispatchMessageId") ?? cardContentDigest(content),
    ...(cardEvent === undefined ? {} : { cardEvent: copiedString(cardEvent) }),
  };
}

const knownFacts = new WeakMap<object, StoredFacts | null>();
const readFactsOnce = readOnce(readFacts, knownFacts);

export function storedFacts(value: object): StoredFacts {
  const source: unknown = Reflect.get(value, STORED_SOURCE);
  return readFactsOnce(typeof source === "object" && source !== null ? source : value) ?? NO_FACTS;
}

export function keepStoredFacts(value: object, from: object): void {
  const facts = storedFacts(from);
  knownFacts.set(value, facts === NO_FACTS ? null : facts);
}

export function storedTag(value: unknown): string | undefined {
  return typeof value === "object" && value !== null ? storedFacts(value).tag : undefined;
}
