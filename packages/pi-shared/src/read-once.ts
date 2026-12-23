import { cardContentDigest, cardEventID, cardText } from "./card-content";

/**
 * A reader of one fact of an entry or message the host wrote, which reads each object at most once
 * per process and answers again from what it read: `null` marks an object read with no fact.
 *
 * Oh My Pi keeps an older entry's fields outside a small set behind accessors that read the entry's
 * stored record back from the session store and parse it whole on each access, so work that walks
 * a long session's entries on every model request or every card would read every record again. It
 * changes a written entry in place through its entry patches (`entry-patches.ts`): on an entry
 * `warning`, `tokensAfter`, `preserveData` and `content`, and on a message `retryRecovery`,
 * `continued`, `contextSnapshot`, `elidedOutputTokens`, `prunedAt` and `content`, whose shaken
 * regions never touch a tool call. It also sets a reply's `errorMessage` and `errorId` on the
 * object its entry holds once the entry's line is written (`session/turn-recovery.ts:2011-2012`,
 * `:2388`, `:2431`, `:2591`), which no record follows, so a read of that object fixes them at its
 * first read, and a reload reads them as appended (`replyStop` in `agent-stream-frames.ts`). A fact
 * read through here is one none of those change, as a user message's tag, a card's details and
 * the ids of a reply's tool calls are, or a key that stands for the entry as it was first read, as
 * the digest of a card's content does: a later patch of the content leaves the card the same card.
 */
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

/**
 * The object whose stored record backs a projection of it. An adapter that wraps an entry the host
 * wrote names the entry here, so every reader of the entry's facts (`storedFacts`) shares one read
 * whether it holds the entry or a wrapper of it.
 */
export const STORED_SOURCE: unique symbol = Symbol("legion.storedSource");

/** The fields of a custom message's `details` that name what it is: the card a wake shows, the
 *  event or delivery it came from, the Dispatch message it carries, a local notice's mark, and a
 *  typed `/skill:` invocation's skill, arguments and typed words. */
const IDENTITY_DETAILS = [
  "envoyCard",
  "event_id",
  "dedupe_key",
  "dispatchMessageId",
  "localNotice",
  "name",
  "args",
  "prompt",
];

/** The custom message types whose `details` a reader of `storedFacts` keys: an Envoy card and a
 *  typed `/skill:` invocation. Oh My Pi keeps a short `customType` in memory, but no custom message's
 *  `details` past a few hundred bytes: reading them parses the whole stored record, and every 16 MiB
 *  of records parsed runs a full collection (`paceCollection`, `cold-entry-store.ts`), so the
 *  details of any other type, a background job's output among them, are never read here. */
const KEYED_CUSTOM_TYPES: ReadonlySet<unknown> = new Set(["envoy-message", "skill-prompt"]);

/** What a message the host wrote says of itself, as `storedFacts` read it. */
export interface StoredFacts {
  /** A user or custom message's `tag`, when it is a string. */
  readonly tag?: string;
  /** An Envoy card's or a typed skill's `details` (`KEYED_CUSTOM_TYPES`), kept to its identity
   *  fields (`IDENTITY_DETAILS`); undefined for every other message, and where it has no details
   *  object. A reader of any other type's details reads the host's message itself. */
  readonly details?: Readonly<Record<string, unknown>>;
  /** The slot an Envoy card takes in the agent stream: its wake's id, else the event it shows,
   *  else the Dispatch message it reports, else the digest of what it says (`cardContentDigest`).
   *  The content itself is not kept. */
  readonly cardKey?: string;
  /** The event an Envoy card's rendered text names (`cardEventID`), for a card whose details
   *  name no event. */
  readonly cardEvent?: string;
}

const NO_FACTS: StoredFacts = {};

/** A string field of an object the host handed over, if it is one and not empty. */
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
  const cardEvent = cardEventID(cardText(content));
  return {
    ...facts,
    cardKey: card ?? stringField(details, "dispatchMessageId") ?? cardContentDigest(content),
    ...(cardEvent === undefined ? {} : { cardEvent }),
  };
}

const readFactsOnce = readOnce(readFacts);

/**
 * What `value`, a user or custom message the host wrote or a `custom_message` entry, says of
 * itself, read once per process (`readOnce`): its tag, the identity fields of an Envoy card's or a
 * typed skill's details, and the keys of an Envoy card whose details name no event. It reads no
 * other message's details. A projection read through `STORED_SOURCE` shares the read of its entry.
 * Every per-request, per-watch and per-page reader of these fields reads them here.
 */
export function storedFacts(value: object): StoredFacts {
  const source: unknown = Reflect.get(value, STORED_SOURCE);
  return readFactsOnce(typeof source === "object" && source !== null ? source : value) ?? NO_FACTS;
}

/** A user or custom message's tag, read once per process (`storedFacts`). */
export function storedTag(value: unknown): string | undefined {
  return typeof value === "object" && value !== null ? storedFacts(value).tag : undefined;
}
