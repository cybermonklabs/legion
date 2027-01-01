import { existsSync } from "node:fs";
import { open } from "node:fs/promises";
import { basename, dirname, isAbsolute } from "node:path";
import {
  TRANSCRIPT_SOURCES_LIMITS,
  type TranscriptSources,
  transcriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import { settledWithin } from "@legion/envoy-client/registration-lane";
import { customData } from "@legion/pi-shared/custom-entry";
import { grownFold } from "@legion/pi-shared/grown-fold";
import type { HostSessionFiles, SessionContext } from "@legion/pi-shared/pi-types";
import { z } from "zod";

export const TRANSCRIPT_SOURCES_WAIT_MS = 1_000;
const READS = 3;

const SESSION_FILE = /^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z_([^./\\]+)\.jsonl$/;
const FOREIGN_IMPORT_ENTRY = "foreign_session_import";
const IMPORTERS = ["claude", "codex", "agy"];
const IMPORTED_ENTRY_ID = new RegExp(`^(?:${IMPORTERS.join("|")})-`);
const APPROVED_PLAN = "approvedPlanFilePath";
const SUBAGENT_ENTRY = "session_init";
const MARKS = [
  `"${FOREIGN_IMPORT_ENTRY}"`,
  `"${APPROVED_PLAN}"`,
  `"type":"${SUBAGENT_ENTRY}"`,
  ...IMPORTERS.map((importer) => `"id":"${importer}-`),
].map((text) => ({ bytes: Buffer.from(text), text }));
const MARK_OVERLAP = Math.max(...MARKS.map(({ bytes }) => bytes.length)) - 1;
const SCAN_BYTES = 1 << 20;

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
  seanceSource: z.string().optional(),
});
const HeadSchema = /* @__PURE__ */ lazySchema("HeadSchema", () =>
  z.union([HeaderSchema, z.object({ type: z.literal("title") })])
);
type Header = z.infer<typeof HeaderSchema>;

export interface TranscriptSourcesOptions {
  readonly session: () => Manager | undefined;
  readonly files: () => Partial<HostSessionFiles> | undefined;
  readonly changed: (sessionID: string) => void;
}

export interface TranscriptSourcesReader {
  current(sessionID: string): TranscriptSources;
  reading(): Promise<void> | undefined;
  began(manager: Manager): void;
  branched(manager: Manager): void;
  grew(): void;
  subagent(signs: SubagentSigns): Promise<() => TranscriptSources>;
}

export interface SubagentSigns {
  readonly carried: Carried;
  headed: boolean;
  header: Header | undefined;
}

type Manager = SessionContext["sessionManager"];

interface Answer {
  readonly sessions: readonly string[];
  readonly whole: boolean;
}

interface Held {
  readonly id: string;
  readonly file: string | undefined;
  readonly manager: Manager;
  readonly left: (Answer & { readonly id: string }) | undefined;
  own: SessionLink | undefined;
  answer: Answer;
  final: boolean;
  watched: boolean;
  unread: boolean;
  reading: Promise<void> | undefined;
  stated: boolean;
  reads: number;
}

interface SessionLink {
  readonly path: string;
  readonly id: string;
  readonly parent: string | undefined;
  readonly named: boolean;
  readonly carried: Carried;
}

interface Carried {
  planned: boolean;
  foreign: "plan" | "other" | undefined;
  readonly sessions: string[];
}

interface HostList {
  readonly liveEntries: readonly unknown[];
  readonly carried: Carried;
}

interface Chain {
  readonly start: string;
  readonly known: (reference: string) => boolean;
  readonly sessions: string[];
  whole: boolean;
}

interface ParentReference {
  readonly id: string;
  readonly reference: string;
  readonly child: string;
}

function namesFile(reference: string): boolean {
  return isAbsolute(reference) || reference.endsWith(".jsonl");
}

function idIn(reference: string): string | undefined {
  return namesFile(reference) ? SESSION_FILE.exec(basename(reference))?.[1] : reference;
}

function nothingCarried(): Carried {
  return { foreign: undefined, planned: false, sessions: [] };
}

function noteCarried(carried: Carried, entry: unknown): void {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return;
  const importedID =
    "id" in entry && typeof entry.id === "string" && IMPORTED_ENTRY_ID.test(entry.id);
  if (importedID || entry.type === SUBAGENT_ENTRY) carried.foreign = "other";
  if ("customType" in entry && entry.customType === FOREIGN_IMPORT_ENTRY) {
    carried.foreign = "other";
    carried.sessions.push(...foreignSession(entry));
  }
  if (entry.type !== "mode_change" || !("mode" in entry)) return;
  if (entry.mode === "plan") carried.planned = true;
  if (entry.mode === "none" && !carried.planned && approvesPlan(entry)) carried.foreign ??= "plan";
}

function foreignSession(entry: unknown): string[] {
  const data = customData(entry, FOREIGN_IMPORT_ENTRY);
  if (typeof data !== "object" || data === null || !("sourceId" in data)) return [];
  return typeof data.sourceId === "string" ? [data.sourceId] : [];
}

function approvesPlan(entry: object): boolean {
  if (!("data" in entry)) return false;
  const { data } = entry;
  return typeof data === "object" && data !== null && APPROVED_PLAN in data;
}

const carriedBy = grownFold(nothingCarried, noteCarried);

function holdsMarkText(line: string): boolean {
  return MARKS.some(({ text }) => line.includes(text));
}

export function newSubagentSigns(): SubagentSigns {
  return { carried: nothingCarried(), headed: false, header: undefined };
}

export function noteSubagentLine(
  signs: SubagentSigns,
  line: string,
  entry: Readonly<Record<string, unknown>> | undefined
): void {
  if (!signs.headed) {
    const head = HeadSchema.safeParse(entry).data;
    if (head?.type === "title") return;
    signs.headed = true;
    signs.header = head;
  } else if (entry === undefined) {
    if (holdsMarkText(line)) signs.carried.foreign = "other";
  } else if (entry.type !== SUBAGENT_ENTRY) noteCarried(signs.carried, entry);
}

async function eachLine(path: string, take: (line: string) => boolean): Promise<void> {
  const file = await open(path);
  try {
    for await (const line of file.readLines()) if (!take(line)) return;
  } finally {
    await file.close();
  }
}

async function readHeader(path: string): Promise<Header | undefined> {
  let header: z.infer<typeof HeadSchema> | undefined;
  await eachLine(path, (line) => {
    header = HeadSchema.parse(JSON.parse(line));
    return header.type === "title";
  });
  return header?.type === "session" ? header : undefined;
}

async function holdsMark(path: string): Promise<boolean> {
  const file = await open(path);
  try {
    const buffer = Buffer.allocUnsafe(SCAN_BYTES + MARK_OVERLAP);
    let kept = 0;
    for (;;) {
      const { bytesRead } = await file.read(buffer, kept, SCAN_BYTES, null);
      if (bytesRead === 0) return false;
      const end = kept + bytesRead;
      const read = buffer.subarray(0, end);
      if (MARKS.some(({ bytes }) => read.includes(bytes))) return true;
      kept = Math.min(MARK_OVERLAP, end);
      buffer.copyWithin(0, end - kept, end);
    }
  } finally {
    await file.close();
  }
}

async function carriedIn(path: string): Promise<Carried> {
  const carried = nothingCarried();
  if (!(await holdsMark(path))) return carried;
  await eachLine(path, (line) => {
    const marked = holdsMarkText(line);
    if (!marked && !line.includes('"mode_change"')) return true;
    try {
      noteCarried(carried, JSON.parse(line));
    } catch {
      if (marked) carried.foreign = "other";
    }
    return true;
  });
  return carried;
}

async function readSessionFile(path: string): Promise<SessionLink | undefined> {
  try {
    const header = await readHeader(path);
    if (header === undefined) return undefined;
    const { id, parentSession: parent } = header;
    return { carried: await carriedIn(path), id, named: idIn(path) === id, parent, path };
  } catch {
    return undefined;
  }
}

async function readParent(
  { child, id, reference }: ParentReference,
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

function headerOf(manager: Manager): Header | undefined {
  return HeaderSchema.safeParse(manager.getHeader?.()).data;
}

function wholeList(manager: Manager): HostList | undefined {
  if (manager.loadedMalformedRecords) return undefined;
  try {
    const liveEntries = manager.getEntriesView?.() ?? manager.getEntries();
    return { carried: carriedBy(liveEntries), liveEntries };
  } catch {
    return undefined;
  }
}

function ownLink({ file, id, manager }: Held): SessionLink | undefined {
  if (file === undefined || manager.loadedMalformedRecords === undefined) return undefined;
  const header = headerOf(manager);
  const list = wholeList(manager);
  if (header?.id !== id || list === undefined || list.liveEntries.length === 0) return undefined;
  const { parentSession: parent } = header;
  return { carried: list.carried, id, named: idIn(file) === id, parent, path: file };
}

function newChain(start: string, known: Chain["known"] = () => false): Chain {
  return { known, sessions: [], start, whole: true };
}

function follow(
  chain: Chain,
  { carried, named, parent, path }: SessionLink
): ParentReference | undefined {
  if (carried.foreign || !named) chain.whole = false;
  chain.sessions.push(...carried.sessions);
  if (parent === undefined || chain.known(parent)) return undefined;
  const next = idIn(parent);
  if (next === undefined || next === chain.start || chain.sessions.includes(next)) {
    chain.whole = false;
    return undefined;
  }
  chain.sessions.push(next);
  if (chain.sessions.length <= TRANSCRIPT_SOURCES_LIMITS.sessions) {
    return { child: path, id: next, reference: parent };
  }
  chain.whole = false;
  return undefined;
}

async function followAll(
  chain: Chain,
  first: SessionLink,
  files: TranscriptSourcesOptions["files"]
): Promise<Answer & { readonly unread: boolean }> {
  let next = follow(chain, first);
  while (next !== undefined) {
    const parent = await readParent(next, files).catch(() => undefined);
    if (parent === undefined) return { sessions: chain.sessions, unread: true, whole: false };
    next = follow(chain, parent);
  }
  return { sessions: chain.sessions, unread: false, whole: chain.whole };
}

async function readChain(
  { answer, file, id, own }: Held,
  files: TranscriptSourcesOptions["files"]
): Promise<Answer & { readonly unread: boolean }> {
  const first = own ?? (file === undefined ? undefined : await readSessionFile(file));
  if (first?.id !== id) return { ...answer, unread: true };
  return followAll(newChain(id), first, files);
}

function readBehind(
  { id, parentSession, seanceSource }: Header,
  of: Held,
  file: string,
  files: TranscriptSourcesOptions["files"]
): Promise<Answer> {
  const chain = newChain(id, (reference) => {
    const named = idIn(reference);
    if (reference === file || named === of.id) return true;
    return named !== undefined && of.answer.sessions.includes(named);
  });
  const consulted = seanceSource === undefined ? parentSession : idIn(seanceSource);
  if (parentSession === undefined || consulted !== parentSession) {
    chain.whole = false;
    if (consulted !== undefined && !chain.known(consulted)) chain.sessions.push(consulted);
  }
  const link = { carried: nothingCarried(), id, named: true, parent: parentSession, path: file };
  return followAll(chain, link, files);
}

export function createTranscriptSources(
  options: TranscriptSourcesOptions
): TranscriptSourcesReader {
  let held: Held | undefined;
  const waitedFor = new Set<string>();
  const behind = new WeakMap<Header, { readonly of: Held; readonly answer: Promise<Answer> }>();

  const say = (of: Held, answer: Answer): void => {
    of.answer = answer;
    if (held === of && of.stated) options.changed(of.id);
  };

  const settle = (of: Held, answer: Answer): void => {
    if (of.final) return;
    of.final = answer.whole;
    if (answer.whole || answer.sessions.length > of.answer.sessions.length) say(of, answer);
  };

  const read = (of: Held): void => {
    of.reads += 1;
    of.own ??= ownLink(of);
    const chain = newChain(of.id);
    const next = of.own && follow(chain, of.own);
    if (of.own !== undefined && next === undefined) {
      settle(of, { sessions: chain.sessions, whole: chain.whole });
      return;
    }
    if (chain.whole && of.left?.whole && next?.id === of.left.id) {
      settle(of, continued(of.left));
      return;
    }
    of.reading = readChain(of, options.files).then(({ sessions, unread, whole }) => {
      of.reading = undefined;
      of.unread = unread;
      settle(of, { sessions, whole });
    });
  };

  const lookAgain = (of: Held): void => {
    const carried = of.watched ? wholeList(of.manager)?.carried : undefined;
    if (!carried?.foreign) return;
    of.watched = false;
    of.final = true;
    const planned = carried.foreign === "plan" && of.left !== undefined;
    say(of, planned ? continued(of.left) : { sessions: [...carried.sessions], whole: false });
  };

  const hold = (manager = options.session()): Held | undefined => {
    if (manager === undefined) return undefined;
    const id = manager.getSessionId();
    const file = manager.getSessionFile();
    if (held?.id === id && held.file === file) {
      lookAgain(held);
      return held;
    }
    const left = held && { ...held.answer, id: held.id };
    const reference = headerOf(manager)?.parentSession;
    const parent = reference === undefined ? undefined : idIn(reference);
    const goesOn =
      left !== undefined && (parent === left.id || (reference === undefined && file === undefined));
    const known = goesOn ? continued(left).sessions : parent === undefined ? [] : [parent];
    held = {
      answer: { sessions: known, whole: false },
      file,
      final: false,
      id,
      left,
      manager,
      own: undefined,
      reading: undefined,
      reads: 0,
      stated: false,
      unread: false,
      watched: false,
    };
    if (file !== undefined) read(held);
    else if (left !== undefined && parent === left.id) {
      const list = wholeList(manager);
      if (list !== undefined && !list.carried.foreign) settle(held, continued(left));
    }
    return held;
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
      if (now === undefined || now.final) return undefined;
      const waits = !waitedFor.has(now.id);
      waitedFor.add(now.id);
      if (now.reading !== undefined) {
        return waits ? settledWithin(now.reading, TRANSCRIPT_SOURCES_WAIT_MS) : undefined;
      }
      if (now.unread && now.reads < READS) read(now);
      return undefined;
    },
    began(manager) {
      const now = hold(manager);
      const header = headerOf(manager);
      const list = wholeList(manager);
      if (now === undefined || header === undefined || header.parentSession !== undefined) return;
      if (list?.carried.foreign) return;
      now.watched = true;
      if (!list?.liveEntries.every(holdsNoWords)) return;
      if (now.file !== undefined && existsSync(now.file)) return;
      settle(now, { sessions: [], whole: true });
    },
    branched(manager) {
      const now = hold(manager);
      if (now?.left === undefined || now.file !== undefined) return;
      settle(now, continued(now.left));
    },
    grew() {
      hold();
    },
    async subagent({ carried, header }) {
      const of = hold();
      if (of === undefined) return () => UNKNOWN_TRANSCRIPT_SOURCES;
      let known = header && behind.get(header);
      if (header !== undefined && of.file !== undefined && known?.of !== of) {
        known = { answer: readBehind(header, of, of.file, options.files), of };
        behind.set(header, known);
      }
      const { sessions, whole } = (await known?.answer) ?? { sessions: [], whole: false };
      return () => {
        if (hold() !== of) return UNKNOWN_TRANSCRIPT_SOURCES;
        const { answer, id } = of;
        return transcriptSources(
          [...carried.sessions, ...sessions, ...answer.sessions].filter((from) => from !== id),
          whole && carried.foreign === undefined && answer.whole
        );
      };
    },
  };
}

function continued(left: Answer & { readonly id: string }): Answer {
  return { sessions: [left.id, ...left.sessions], whole: left.whole };
}

function holdsNoWords(entry: unknown): boolean {
  if (typeof entry !== "object" || entry === null || !("type" in entry)) return false;
  return WORDLESS_ENTRIES.has(entry.type);
}
