/**
 * A reader of one fact of an entry or message the host wrote, which reads each object at most once
 * per process and answers again from what it read: `null` marks an object read with no fact.
 *
 * Oh My Pi keeps an older entry's fields outside a small set behind accessors that read the entry's
 * stored record back from the session store and parse it whole on each access, so work that walks
 * a long session's entries on every model request or every card would read every record again. It
 * changes a written entry in place only through its entry patches (`entry-patches.ts`): on an
 * entry `warning`, `tokensAfter`, `preserveData` and `content`, and on a message `retryRecovery`,
 * `continued`, `contextSnapshot`, `elidedOutputTokens`, `prunedAt` and `content`, whose shaken
 * regions never touch a tool call. A fact read through here is one those leave as it was, as a
 * user message's tag, a card's details and the ids of a reply's tool calls are.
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
 *  event or delivery it came from, the Dispatch message it carries, and a local notice's mark. */
const IDENTITY_DETAILS = [
  "envoyCard",
  "event_id",
  "dedupe_key",
  "dispatchMessageId",
  "localNotice",
];

/** What a message the host wrote says of itself, as `storedFacts` read it. */
export interface StoredFacts {
  /** A user or custom message's `tag`. */
  readonly tag?: unknown;
  /** A custom message's `details`, kept to its identity fields (`IDENTITY_DETAILS`); undefined
   *  where it has no details object. */
  readonly details?: Readonly<Record<string, unknown>>;
  /** An Envoy card's content, read only where its details name neither its event nor both a
   *  delivery and a card or message: a digest of what it says, or the event its rendered text
   *  names, keys it then. */
  readonly content?: unknown;
}

const NO_FACTS: StoredFacts = {};

function named(details: Readonly<Record<string, unknown>> | undefined, field: string): boolean {
  const value = details?.[field];
  return typeof value === "string" && value !== "";
}

function readFacts(value: object): StoredFacts | undefined {
  const role = "role" in value ? value.role : undefined;
  const custom = role === "custom" || ("type" in value && value.type === "custom_message");
  if (!custom && role !== "user") return undefined;
  const tag = "tag" in value ? value.tag : undefined;
  if (!custom) return tag === undefined ? undefined : { tag };
  const raw: unknown = "details" in value ? value.details : undefined;
  let details: Record<string, unknown> | undefined;
  if (typeof raw === "object" && raw !== null) {
    details = {};
    for (const field of IDENTITY_DETAILS) {
      if (field in raw) details[field] = Reflect.get(raw, field);
    }
  }
  const card = "customType" in value && value.customType === "envoy-message";
  const keyed =
    named(details, "event_id") ||
    (named(details, "dedupe_key") &&
      (named(details, "envoyCard") || named(details, "dispatchMessageId")));
  const content = card && !keyed && "content" in value ? value.content : undefined;
  return {
    tag,
    ...(details === undefined ? {} : { details }),
    ...(content === undefined ? {} : { content }),
  };
}

const readFactsOnce = readOnce(readFacts);

/**
 * What `value`, a user or custom message the host wrote or a `custom_message` entry, says of
 * itself, read once per process (`readOnce`): its tag, its details' identity fields, and the
 * content of a card those leave unkeyed. A projection read through `STORED_SOURCE` shares the read
 * of its entry. Every per-request, per-watch and per-page reader of these fields reads them here.
 */
export function storedFacts(value: object): StoredFacts {
  const source: unknown = Reflect.get(value, STORED_SOURCE);
  return readFactsOnce(typeof source === "object" && source !== null ? source : value) ?? NO_FACTS;
}
