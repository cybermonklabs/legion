import { readdir, readFile } from "node:fs/promises";
import { basename, dirname, join } from "node:path";
import { wasNative } from "@legion/envoy-client/host/records-native";
import type { OpenRecord } from "@legion/envoy-client/host/session-mail-host";
import type { HostSessionFiles, HostSessionStorage } from "@legion/pi-shared/pi-types";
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

interface SessionStore extends Partial<HostSessionFiles> {
  readonly sessionFile: string | undefined;
  readonly storage: HostSessionStorage | undefined;
}

export async function recordBeside(
  { sessionFile, storage, findSessionFiles }: SessionStore,
  sessionId: string
): Promise<OpenRecord | undefined> {
  if (sessionFile === undefined) return undefined;
  const directory = dirname(sessionFile);
  const files =
    findSessionFiles === undefined
      ? (await readdir(directory)).map((file) => join(directory, file))
      : await findSessionFiles(sessionId, dirname(directory));
  const path = files
    .filter(
      (file) => basename(file) === `${sessionId}.jsonl` || file.endsWith(`_${sessionId}.jsonl`)
    )
    .sort((one, other) => basename(one).localeCompare(basename(other)))
    .at(-1);
  if (path === undefined) return undefined;
  const entries = entriesOf(await (storage?.readText(path) ?? readFile(path, "utf8")));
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
