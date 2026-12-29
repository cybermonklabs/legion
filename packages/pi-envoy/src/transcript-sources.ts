import { existsSync } from "node:fs";
import { open } from "node:fs/promises";
import { basename, dirname, isAbsolute } from "node:path";
import {
  TRANSCRIPT_SOURCES_LIMITS,
  type TranscriptSources,
  transcriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { settledWithin } from "@legion/envoy-client/registration-lane";
import { customData } from "@legion/pi-shared/custom-entry";
import type { HostSessionFiles, SessionContext } from "@legion/pi-shared/pi-types";
import { z } from "zod";

export const TRANSCRIPT_SOURCES_WAIT_MS = 1_000;
const READS = 3;

const SESSION_FILE = /^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z_([^./\\]+)\.jsonl$/;
const FOREIGN_IMPORT_ENTRY = "foreign_session_import";
const FOREIGN_IMPORT = Buffer.from(JSON.stringify(FOREIGN_IMPORT_ENTRY));
const SCAN_BYTES = 1 << 20;

/** The kinds of entry that hold no words. A new session with any other kind is not known to begin empty. */
const WORDLESS_ENTRIES: ReadonlySet<unknown> = new Set([
  "credential_pin",
  "custom",
  "mode_change",
  "model_change",
  "model_preset",
  "sampling_change",
  "service_tier_change",
  "session_activation",
  "thinking_level_change",
]);

const HeaderSchema = z.object({
  type: z.literal("session"),
  id: z.string(),
  parentSession: z.string().optional(),
});
const HeadSchema = z.union([HeaderSchema, z.object({ type: z.literal("title") })]);

export interface TranscriptSourcesOptions {
  readonly session: () => Manager | undefined;
  readonly files: () => Partial<HostSessionFiles> | undefined;
  readonly changed: (sessionID: string) => void;
}

export interface TranscriptSourcesReader {
  current(sessionID: string): TranscriptSources;
  reading(): Promise<void> | undefined;
  /** The host says that a new session has begun. */
  began(manager: Manager): void;
  /** The host says that this session is a branch of the one before it. */
  branched(manager: Manager): void;
}

type Manager = SessionContext["sessionManager"];

/** `sessions` is whole only where a proof made it so: anything else that is known is `whole: false`. */
interface Answer {
  readonly sessions: readonly string[];
  readonly whole: boolean;
}

interface Held {
  readonly id: string;
  readonly file: string | undefined;
  readonly manager: Manager;
  /** What the host itself proves of this session, once it does. */
  own: SessionLink | undefined;
  readonly left: (Answer & { readonly id: string }) | undefined;
  answer: Answer;
  unread: boolean;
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

/** One session of a chain. */
interface SessionLink {
  readonly path: string;
  readonly id: string;
  readonly parent: string | undefined;
  /** The other agents' sessions that it holds; empty where it holds one that it does not name. */
  readonly imported: readonly string[] | undefined;
}

async function eachLine(path: string, take: (line: string) => boolean): Promise<void> {
  const file = await open(path);
  try {
    for await (const line of file.readLines()) if (!take(line)) return;
  } finally {
    await file.close();
  }
}

async function readHeader(path: string): Promise<z.infer<typeof HeaderSchema> | undefined> {
  let header: z.infer<typeof HeadSchema> | undefined;
  await eachLine(path, (line) => {
    header = HeadSchema.parse(JSON.parse(line));
    return header.type === "title";
  });
  return header?.type === "session" ? header : undefined;
}

async function holdsForeignImport(path: string): Promise<boolean> {
  const file = await open(path);
  try {
    const overlap = FOREIGN_IMPORT.length - 1;
    const buffer = Buffer.allocUnsafe(SCAN_BYTES + overlap);
    let kept = 0;
    for (;;) {
      const { bytesRead } = await file.read(buffer, kept, SCAN_BYTES, null);
      if (bytesRead === 0) return false;
      const end = kept + bytesRead;
      if (buffer.subarray(0, end).includes(FOREIGN_IMPORT)) return true;
      kept = Math.min(overlap, end);
      buffer.copyWithin(0, end - kept, end);
    }
  } finally {
    await file.close();
  }
}

function foreignSession(entry: unknown): string[] {
  const data = customData(entry, FOREIGN_IMPORT_ENTRY);
  if (typeof data !== "object" || data === null || !("sourceId" in data)) return [];
  return typeof data.sourceId === "string" ? [data.sourceId] : [];
}

async function foreignSessions(path: string): Promise<string[]> {
  const found: string[] = [];
  await eachLine(path, (line) => {
    if (!line.includes(FOREIGN_IMPORT_ENTRY)) return true;
    try {
      found.push(...foreignSession(JSON.parse(line)));
    } catch {}
    return true;
  });
  return found;
}

/**
 * The plugin reads the file itself: the host's own reader stops after 4 KB, where a long header has
 * not named its parent yet. It reads all of it, since the host writes the import entry after the
 * imported messages, and a branch copies only what stands before the message that it leaves from:
 * the branch holds the other agent's words, and only its parent's file shows it.
 */
async function readSessionFile(path: string): Promise<SessionLink | undefined> {
  try {
    const header = await readHeader(path);
    if (header === undefined) return undefined;
    const imported = (await holdsForeignImport(path)) ? await foreignSessions(path) : undefined;
    return { id: header.id, imported, parent: header.parentSession, path };
  } catch {
    return undefined;
  }
}

async function readParent(
  reference: string,
  id: string,
  child: string,
  files: TranscriptSourcesOptions["files"]
): Promise<SessionLink | undefined> {
  if (namesFile(reference)) {
    const named = await readSessionFile(reference);
    if (named?.id === id) return named;
  }
  const { findSessionFiles } = files() ?? {};
  if (findSessionFiles === undefined) return undefined;
  for (const root of [dirname(dirname(child)), undefined]) {
    const found: SessionLink[] = [];
    for (const path of await findSessionFiles(id, root)) {
      const at = idIn(path) === id ? await readSessionFile(path) : undefined;
      if (at?.id === id) found.push(at);
    }
    if (found.length > 0) return found.length === 1 ? found[0] : undefined;
  }
  return undefined;
}

/** Every entry of the session; nothing where the host left some out, or throws since it has not read the older ones yet. */
function wholeList(manager: Manager): readonly unknown[] | undefined {
  if (manager.loadedMalformedRecords) return undefined;
  try {
    return manager.getEntries();
  } catch {
    return undefined;
  }
}

/**
 * The session as the host holds it, which is all there is where the host keeps its sessions in a
 * database. A host that does not count the records it left out proves nothing, and neither does an
 * empty list: closing a session empties it and keeps the header.
 */
function ownLink({ file, id, manager }: Held): SessionLink | undefined {
  if (file === undefined || manager.loadedMalformedRecords === undefined) return undefined;
  const header = HeaderSchema.safeParse(manager.getHeader?.()).data;
  const entries = wholeList(manager);
  if (header?.id !== id || entries === undefined || entries.length === 0) return undefined;
  const imports = entries.filter(isForeignImport);
  const imported = imports.length === 0 ? undefined : imports.flatMap(foreignSession);
  return { id, imported, parent: header.parentSession, path: file };
}

async function readChain(
  { answer, file, id, own }: Held,
  files: TranscriptSourcesOptions["files"]
): Promise<Answer & { readonly unread: boolean }> {
  let at = own ?? (file === undefined ? undefined : await readSessionFile(file));
  if (at?.id !== id) return { ...answer, unread: true };
  const sessions: string[] = [];
  let foreign = false;
  while (at !== undefined) {
    if (at.imported !== undefined) {
      foreign = true;
      sessions.push(...at.imported);
    }
    const { parent, path }: SessionLink = at;
    if (parent === undefined) return { sessions, unread: false, whole: !foreign };
    const next = idIn(parent);
    if (next === undefined || next === id || sessions.includes(next)) {
      return { sessions, unread: false, whole: false };
    }
    sessions.push(next);
    if (sessions.length > TRANSCRIPT_SOURCES_LIMITS.sessions) {
      return { sessions, unread: false, whole: false };
    }
    at = await readParent(parent, next, path, files).catch(() => undefined);
  }
  return { sessions, unread: true, whole: false };
}

export function createTranscriptSources(
  options: TranscriptSourcesOptions
): TranscriptSourcesReader {
  let held: Held | undefined;
  const waitedFor = new Set<string>();

  const settle = (of: Held, answer: Answer): void => {
    if (of.answer.whole) return;
    if (!answer.whole && answer.sessions.length <= of.answer.sessions.length) return;
    of.answer = answer;
    if (held === of && of.stated) options.changed(of.id);
  };

  const read = (of: Held): void => {
    of.reads += 1;
    of.own ??= ownLink(of);
    if (of.own !== undefined && of.own.parent === undefined && of.own.imported === undefined) {
      settle(of, { sessions: [], whole: true });
      return;
    }
    of.reading = readChain(of, options.files).then(({ sessions, unread, whole }) => {
      of.reading = undefined;
      of.unread = unread;
      settle(of, { sessions, whole });
    });
  };

  const hold = (manager = options.session()): Held | undefined => {
    if (manager === undefined) return undefined;
    const id = manager.getSessionId();
    const file = manager.getSessionFile();
    if (held?.id === id && held.file === file) return held;
    const left = held && { ...held.answer, id: held.id };
    const reference = manager.getHeader?.()?.parentSession;
    const parent = reference === undefined ? undefined : idIn(reference);
    const known: Answer = { sessions: parent === undefined ? [] : [parent], whole: false };
    const now: Held = {
      answer: known,
      file,
      id,
      left,
      manager,
      own: undefined,
      reading: undefined,
      reads: 0,
      stated: false,
      unread: false,
      waited: undefined,
    };
    if (left !== undefined && parent === left.id) now.answer = continued(left);
    else if (reference === undefined && file === undefined && left !== undefined) {
      now.answer = { ...continued(left), whole: false };
    }
    held = now;
    if (file !== undefined && !now.answer.whole) {
      read(now);
      if (now.reading !== undefined && !waitedFor.has(id)) {
        now.waited = settledWithin(now.reading, TRANSCRIPT_SOURCES_WAIT_MS);
      }
      waitedFor.add(id);
    }
    return now;
  };

  return {
    current(sessionID) {
      const now = hold();
      if (now?.id !== sessionID) return UNKNOWN_TRANSCRIPT_SOURCES;
      now.stated = true;
      return transcriptSources(now.answer.sessions, now.answer.whole);
    },
    reading() {
      const now = hold();
      if (now === undefined || now.answer.whole) return undefined;
      const { waited } = now;
      now.waited = undefined;
      if (waited !== undefined) return waited;
      if (now.reading === undefined && now.unread && now.reads < READS) read(now);
      return undefined;
    },
    began(manager) {
      const now = hold(manager);
      const header = manager.getHeader?.();
      if (now === undefined || !header || header.parentSession !== undefined) return;
      if (now.file !== undefined && existsSync(now.file)) return;
      if (wholeList(manager)?.every(holdsNoWords)) settle(now, { sessions: [], whole: true });
    },
    branched(manager) {
      const now = hold(manager);
      if (now?.left === undefined || now.file !== undefined) return;
      settle(now, continued(now.left));
    },
  };
}

function continued(left: Answer & { readonly id: string }): Answer {
  return { sessions: [left.id, ...left.sessions], whole: left.whole };
}

function isForeignImport(entry: unknown): boolean {
  if (typeof entry !== "object" || entry === null) return false;
  return "customType" in entry && entry.customType === FOREIGN_IMPORT_ENTRY;
}

function holdsNoWords(entry: unknown): boolean {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return false;
  return WORDLESS_ENTRIES.has(entry.type) && !isForeignImport(entry);
}
