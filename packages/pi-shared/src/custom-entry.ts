/**
 * The custom transcript entries a plugin reads back. A plugin state a worker keeps across a
 * `--resume` relaunch rides a `pi.appendEntry` custom entry of its own type
 * (`./phase-stall`'s `legion-phase-stall`), and is restored this way: newest first, and a record
 * this build cannot read is passed over rather than read in part.
 */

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
 *  pi-envoy's replay ledger records (`missed-messages.ts`) and the answers messages a request sent
 *  (`session-answers-context.ts`), and the re-read messages of pi-legion's controller
 *  (`src/controller-open-records.ts`). */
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

/**
 * The newest `customType` entry of the branch whose data `read` answers for, or undefined when
 * the branch holds none: the walk goes newest first and stops at the first answer, so an entry
 * `read` answers undefined for — an older build's record, one with a field of the wrong type — is
 * passed over and an older readable entry behind it is still found.
 *
 * The branch is read as `readonly unknown[]` and narrowed field by field, as every reader of it
 * in this package is: a host whose entry shape differs leaves the caller with nothing rather than
 * throwing inside an event handler.
 */
export function lastCustomEntry<T>(
  branch: readonly unknown[],
  customType: string,
  read: (data: object) => T | undefined
): T | undefined {
  for (let index = branch.length - 1; index >= 0; index -= 1) {
    const entry = branch[index];
    if (
      typeof entry === "object" &&
      entry !== null &&
      "type" in entry &&
      entry.type === "custom" &&
      "customType" in entry &&
      entry.customType === customType &&
      "data" in entry &&
      typeof entry.data === "object" &&
      entry.data !== null
    ) {
      const value = read(entry.data);
      if (value !== undefined) return value;
    }
  }
  return undefined;
}
