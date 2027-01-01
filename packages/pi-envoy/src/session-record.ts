import { readdir, readFile } from "node:fs/promises";
import { dirname, join } from "node:path";
import { wasNative } from "@legion/envoy-client/host/records-native";
import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host";
import { stringField } from "@legion/pi-shared/read-once";
import { createEntryRecords, type JournalManager } from "./host-records";

const readOnly = (): never => {
  throw new Error("the journal of an earlier session is only read");
};

function entriesOf(journal: string): readonly unknown[] {
  return journal.split("\n").flatMap((line): unknown[] => {
    try {
      const entry: unknown = JSON.parse(line);
      return stringField(entry, "type") === "session" ? [] : [entry];
    } catch {
      return [];
    }
  });
}

export async function wasOnNative(manager: JournalManager): Promise<boolean> {
  const { binding, store } = createEntryRecords({ appendEntry: readOnly }, manager);
  const read = await store.read(binding);
  return read.kind === "found" && wasNative(read.value);
}

export async function recordBeside(
  sessionFile: string | undefined,
  sessionId: string
): Promise<OpenRecord | undefined> {
  if (sessionFile === undefined) return undefined;
  const directory = dirname(sessionFile);
  const name = (await readdir(directory))
    .filter((file) => file === `${sessionId}.jsonl` || file.endsWith(`_${sessionId}.jsonl`))
    .sort()
    .at(-1);
  if (name === undefined) return undefined;
  const entries = entriesOf(await readFile(join(directory, name), "utf8"));
  const { binding, store } = createEntryRecords(
    { appendEntry: readOnly },
    {
      getSessionId: () => sessionId,
      getEntries: () => entries,
      ensureOnDisk: async () => readOnly(),
    }
  );
  return { binding, records: store };
}
