/** `entry` when it is a `customType` entry holding `data`, else undefined. */
function customOf(entry: unknown, customType: string): { readonly data: unknown } | undefined {
  if (typeof entry !== "object" || entry === null) return undefined;
  if (!("type" in entry) || entry.type !== "custom") return undefined;
  if (!("customType" in entry) || entry.customType !== customType) return undefined;
  return "data" in entry ? entry : undefined;
}

/** The data of every `customType` entry among a session's entries (`sessionManager.getBranch` or
 *  `getEntries`: a `pi.appendEntry` write is a `custom` entry holding its `data`), in the order
 *  written. An entry with no `data` is passed over. Each reader checks the data's shape itself:
 *  the replay ledger's records (`missed-messages.ts`) and the answers messages a request sent
 *  (`session-answers-context.ts`). */
export function customEntries(entries: readonly unknown[], customType: string): unknown[] {
  const found: unknown[] = [];
  for (const entry of entries) {
    const custom = customOf(entry, customType);
    if (custom !== undefined) found.push(custom.data);
  }
  return found;
}

/** The data of `entry` when it is a `customType` entry, else undefined: `customEntries`'s rule
 *  for the one entry a session reducer's `step` is handed. */
export function customEntryData(entry: unknown, customType: string): unknown {
  return customOf(entry, customType)?.data;
}
