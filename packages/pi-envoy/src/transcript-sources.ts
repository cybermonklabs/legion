import { basename, dirname, isAbsolute } from "node:path";
import {
  TRANSCRIPT_SOURCES_LIMITS,
  type TranscriptSources,
  transcriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { settledWithin } from "@legion/envoy-client/registration-lane";
import { customEntries } from "@legion/pi-shared/custom-entry";
import type { HostSessionFiles, HostSessionHead, SessionContext } from "@legion/pi-shared/pi-types";

export const TRANSCRIPT_SOURCES_WAIT_MS = 1_000;
const READS = 3;

const FOREIGN_IMPORT_ENTRY = "foreign_session_import";
const SESSION_FILE = /^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z_([^./\\]+)\.jsonl$/;

export interface TranscriptSourcesOptions {
  readonly session: () => SessionContext["sessionManager"] | undefined;
  readonly files: () => Partial<HostSessionFiles> | undefined;
  readonly changed: (sessionID: string) => void;
}

export interface TranscriptSourcesReader {
  current(sessionID: string): TranscriptSources;
  reading(): Promise<void> | undefined;
  moved(branched: boolean): void;
}

interface Held {
  readonly id: string;
  readonly parent: string | undefined;
  readonly file: string | undefined;
  readonly imported: readonly string[];
  leftUnsaved: Held | undefined;
  sources: TranscriptSources;
  reading: Promise<void> | undefined;
  waited: Promise<void> | undefined;
  stated: boolean;
  reads: number;
}

function namesFile(reference: string): boolean {
  return isAbsolute(reference) || reference.endsWith(".jsonl");
}

function idIn(reference: string): string | undefined {
  return namesFile(reference) ? SESSION_FILE.exec(basename(reference))?.[1] : reference;
}

function named(sources: TranscriptSources): readonly string[] {
  return sources.kind === "none" ? [] : sources.sessions;
}

async function parentHead(
  reference: string,
  child: string | undefined,
  files: TranscriptSourcesOptions["files"]
): Promise<(HostSessionHead & { readonly file: string }) | undefined> {
  const { findSessionFiles, readSessionInfo } = files() ?? {};
  if (findSessionFiles === undefined || readSessionInfo === undefined) return undefined;
  if (namesFile(reference)) {
    const head = await readSessionInfo(reference);
    if (head !== undefined) return { ...head, file: reference };
  }
  const id = idIn(reference);
  if (id === undefined) return undefined;
  const roots = child === undefined ? [undefined] : [dirname(dirname(child)), undefined];
  for (const root of roots) {
    for (const file of await findSessionFiles(id, root)) {
      const head = await readSessionInfo(file);
      if (head?.id === id) return { ...head, file };
    }
  }
  return undefined;
}

async function forkChain(
  held: Held,
  files: TranscriptSourcesOptions["files"]
): Promise<TranscriptSources> {
  const sessions: string[] = [];
  const chain = (complete: boolean): TranscriptSources =>
    transcriptSources([...sessions, ...held.imported], complete && held.imported.length === 0);
  let reference = held.parent;
  let child = held.file;
  while (reference !== undefined) {
    const parent = await parentHead(reference, child, files).catch(() => undefined);
    const id = parent?.id ?? idIn(reference);
    if (id === undefined || id === held.id || sessions.includes(id)) return chain(false);
    sessions.push(id);
    if (parent === undefined || sessions.length > TRANSCRIPT_SOURCES_LIMITS.sessions) {
      return chain(false);
    }
    reference = parent.parentSessionPath;
    child = parent.file;
  }
  return chain(true);
}

function importedFrom(entries: readonly unknown[]): string[] {
  return customEntries(entries, FOREIGN_IMPORT_ENTRY).flatMap((data) =>
    typeof data === "object" &&
    data !== null &&
    "sourceId" in data &&
    typeof data.sourceId === "string"
      ? [data.sourceId]
      : []
  );
}

export function createTranscriptSources(
  options: TranscriptSourcesOptions
): TranscriptSourcesReader {
  let held: Held | undefined;
  const waitedFor = new Set<string>();

  const read = (of: Held): Promise<void> => {
    of.reads += 1;
    const reading = forkChain(of, options.files).then((sources) => {
      of.reading = undefined;
      if (sources.kind === "incomplete" && named(sources).length <= named(of.sources).length) {
        return;
      }
      of.sources = sources;
      if (held === of && of.stated) options.changed(of.id);
    });
    of.reading = reading;
    return reading;
  };

  const hold = (): Held | undefined => {
    const manager = options.session();
    if (manager === undefined) return undefined;
    const id = manager.getSessionId();
    if (held?.id === id) return held;
    const header = manager.getHeader?.();
    const parent = header?.parentSession;
    const imported = importedFrom(manager.getEntries());
    const file = manager.getSessionFile();
    const first = parent === undefined ? undefined : idIn(parent);
    const starts = parent === undefined && imported.length === 0;
    const left = held;
    const leftUnsaved = starts && file === undefined ? left : undefined;
    const knownParent =
      first !== undefined && left?.id === first && left.sources.kind !== "incomplete"
        ? left
        : undefined;
    const atFirst = (): TranscriptSources => {
      if (header === undefined || header === null) return UNKNOWN_TRANSCRIPT_SOURCES;
      if (knownParent !== undefined) {
        const { sources } = knownParent;
        return transcriptSources(
          [knownParent.id, ...named(sources), ...imported],
          !imported.length
        );
      }
      if (leftUnsaved !== undefined) {
        return transcriptSources([leftUnsaved.id, ...named(leftUnsaved.sources)], false);
      }
      return transcriptSources([...(first === undefined ? [] : [first]), ...imported], starts);
    };
    held = {
      file,
      id,
      imported,
      leftUnsaved,
      parent,
      reading: undefined,
      reads: 0,
      sources: atFirst(),
      stated: false,
      waited: undefined,
    };
    if (parent !== undefined && knownParent === undefined) {
      const reading = read(held);
      if (!waitedFor.has(id)) held.waited = settledWithin(reading, TRANSCRIPT_SOURCES_WAIT_MS);
      waitedFor.add(id);
    }
    return held;
  };

  return {
    current(sessionID) {
      const now = hold();
      if (now?.id !== sessionID) return UNKNOWN_TRANSCRIPT_SOURCES;
      now.stated = true;
      return now.sources;
    },
    reading() {
      const now = hold();
      if (now?.parent === undefined) return undefined;
      const { waited } = now;
      now.waited = undefined;
      if (waited !== undefined) return waited;
      if (now.reading === undefined && now.sources.kind === "incomplete" && now.reads < READS) {
        void read(now);
      }
      return undefined;
    },
    moved(branched) {
      const now = hold();
      const left = now?.leftUnsaved;
      if (now === undefined || left === undefined) return;
      now.leftUnsaved = undefined;
      if (now.sources === UNKNOWN_TRANSCRIPT_SOURCES) return;
      now.sources = branched
        ? transcriptSources([left.id, ...named(left.sources)], left.sources.kind !== "incomplete")
        : transcriptSources([], true);
    },
  };
}
