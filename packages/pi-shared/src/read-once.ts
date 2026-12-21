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
