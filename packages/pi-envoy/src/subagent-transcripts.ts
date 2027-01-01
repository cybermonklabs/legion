import path from "node:path";
import type { TranscriptSources } from "@legion/contracts";
import type { AgentStreamHistorySource } from "@legion/pi-shared/agent-stream";
import { LoopSlice } from "@legion/pi-shared/loop-slice";
import type { HostSessionStorage } from "@legion/pi-shared/pi-types";
import { markHousekeeping, type TimerHousekeeping } from "./housekeeping";
import { transcriptHistoryStart } from "./transcript-branch";
import { fields, keptBranchProjection } from "./transcript-messages";
import { newSubagentSigns, noteSubagentLine, type SubagentSigns } from "./transcript-sources";

const KEPT_RECORDS = 4;
const WINDOW_BYTES = 8 * 1024 * 1024;
const RESTARTS = 3;
const IDLE_MS = 60_000;

type Entry = Record<string, unknown>;

type SessionStore = {
  readonly storage: () => HostSessionStorage | undefined;
  readonly timerContext?: () => TimerHousekeeping | undefined;
  readonly sessionFile: () => string | undefined;
  readonly sources: (signs: SubagentSigns) => Promise<() => TranscriptSources>;
};

interface RecordRead {
  readonly messages: readonly unknown[];
  readonly signs: SubagentSigns;
}

const NO_ORIGIN = () => undefined;

async function textFrom(
  storage: HostSessionStorage,
  key: string,
  offset: number,
  maxBytes: number
): Promise<{ readonly text: string; readonly size: number }> {
  if (storage.readTextFrom !== undefined) return storage.readTextFrom(key, offset, maxBytes);
  const bytes = Buffer.from(await storage.readText(key), "utf8");
  return { size: bytes.length, text: bytes.toString("utf8", Math.min(offset, bytes.length)) };
}

function missing(error: unknown): boolean {
  return typeof error === "object" && error !== null && "code" in error && error.code === "ENOENT";
}

function leafOf(entry: Entry, id: string): string | null {
  const { activeLeafId } = entry;
  if (activeLeafId === undefined) return id;
  return typeof activeLeafId === "string" ? activeLeafId : null;
}

class SessionRecord {
  readonly #key: string;
  readonly #store: SessionStore;
  #read = 0;
  #lastLine = "";
  #byId = new Map<string, Entry>();
  #branch: Entry[] = [];
  #leaf: string | null = null;
  #lastSelf: string | null = null;
  #projection = keptBranchProjection(() => undefined);
  #signs = newSubagentSigns();
  #reading: Promise<RecordRead | undefined> = Promise.resolve(undefined);

  constructor(key: string, store: SessionStore) {
    this.#key = key;
    this.#store = store;
  }

  read(): Promise<RecordRead | undefined> {
    this.#reading = this.#reading.then(
      () => this.#readNew(),
      () => this.#readNew()
    );
    return this.#reading;
  }

  async #readNew(): Promise<RecordRead | undefined> {
    const storage = this.#store.storage();
    if (storage === undefined) return undefined;
    for (const key of this.#places()) {
      try {
        return await this.#readAt(storage, key);
      } catch (error) {
        if (!missing(error)) throw error;
      }
    }
    if (this.#read > 0) throw new Error("the record moved while it was read");
    return undefined;
  }

  #places(): Set<string> {
    const session = this.#store.sessionFile();
    if (session === undefined) return new Set([this.#key]);
    const folder = session.replace(/\.jsonl$/u, "");
    return new Set([this.#key, path.join(folder, path.basename(this.#key))]);
  }

  async #readAt(storage: HostSessionStorage, key: string): Promise<RecordRead> {
    const slice = new LoopSlice();
    let window = WINDOW_BYTES;
    let restarts = 0;
    for (;;) {
      const held = this.#read > 0 ? `${this.#lastLine}\n` : "";
      const overlap = Buffer.byteLength(held);
      const found = await textFrom(storage, key, this.#read - overlap, overlap + window);
      if (!found.text.startsWith(held)) {
        this.#restart();
        if (restarts === RESTARTS) throw new Error("the record kept changing while it was read");
        restarts += 1;
        window = WINDOW_BYTES;
        continue;
      }
      const { size } = found;
      const text = found.text.slice(held.length);
      const end = text.lastIndexOf("\n");
      if (end === -1) {
        if (this.#read + Buffer.byteLength(text) >= size) break;
        window *= 2;
        continue;
      }
      const complete = text.slice(0, end);
      await this.#take(complete, slice);
      this.#read += Buffer.byteLength(complete) + 1;
      this.#lastLine = complete.slice(complete.lastIndexOf("\n") + 1);
      window = WINDOW_BYTES;
      if (this.#read >= size) break;
      if (slice.spent) await slice.next();
    }
    const branch = this.#branch;
    const start = transcriptHistoryStart(branch);
    const projection = this.#projection.read(branch, start, NO_ORIGIN);
    if (!Array.isArray(projection)) {
      for (const _message of projection) {
        if (slice.spent) await slice.next();
      }
    }
    const messages = this.#projection.messages(branch, start, NO_ORIGIN);
    return { messages, signs: this.#signs };
  }

  #restart(): void {
    this.#read = 0;
    this.#lastLine = "";
    this.#byId = new Map();
    this.#branch = [];
    this.#leaf = null;
    this.#lastSelf = null;
    this.#projection = keptBranchProjection(() => undefined);
    this.#signs = newSubagentSigns();
  }

  async #take(text: string, slice: LoopSlice): Promise<void> {
    for (let start = 0; start <= text.length; ) {
      if (slice.spent) await slice.next();
      const end = text.indexOf("\n", start);
      const line = text.slice(start, end === -1 ? text.length : end);
      start = end === -1 ? text.length + 1 : end + 1;
      let entry: Entry | undefined;
      try {
        entry = fields(JSON.parse(line));
      } catch {
        entry = undefined;
      }
      noteSubagentLine(this.#signs, line, entry);
      const id = entry?.id;
      if (entry === undefined || entry.type === "session" || typeof id !== "string") continue;
      this.#byId.set(id, entry);
      const named = leafOf(entry, id);
      if (named === id) this.#lastSelf = id;
      const leaf = named === null || named === id || this.#byId.has(named) ? named : this.#lastSelf;
      if (leaf === this.#leaf) continue;
      if (leaf === id && (entry.parentId ?? null) === this.#leaf) this.#branch.push(entry);
      else this.#branch = leaf === null ? [] : this.#branchTo(leaf);
      this.#leaf = leaf;
    }
  }

  #branchTo(leafId: string): Entry[] {
    const branch: Entry[] = [];
    const walked = new Set<string>();
    for (
      let id: unknown = leafId;
      typeof id === "string" && !walked.has(id);
      id = this.#byId.get(id)?.parentId
    ) {
      const entry = this.#byId.get(id);
      if (entry === undefined) break;
      walked.add(id);
      branch.push(entry);
    }
    return branch.reverse();
  }
}

export class SubagentTranscripts {
  readonly #records = new Map<string, { record: SessionRecord; idle: Timer | undefined }>();
  readonly #store: SessionStore;

  constructor(store: SessionStore) {
    this.#store = store;
  }

  source(key: string): AgentStreamHistorySource<unknown> {
    return {
      read: async () => {
        const read = await this.#record(key).read();
        if (read === undefined) return undefined;
        return {
          messages: read.messages,
          transcriptSources: await this.#store.sources(read.signs),
          withMessageBodies: (use) => use(async (message) => message),
        };
      },
    };
  }

  kept(): number {
    return this.#records.size;
  }

  clear(): void {
    for (const { idle } of this.#records.values()) clearTimeout(idle);
    this.#records.clear();
  }

  #record(key: string): SessionRecord {
    const held = this.#records.get(key);
    clearTimeout(held?.idle);
    const record = held?.record ?? new SessionRecord(key, this.#store);
    this.#records.delete(key);
    const idle = setTimeout(() => {
      if (this.#records.get(key)?.record === record) this.#records.delete(key);
    }, IDLE_MS);
    idle.unref?.();
    this.#records.set(key, {
      idle: markHousekeeping(
        this.#store.timerContext?.(),
        idle,
        "Evict an idle subagent transcript"
      ),
      record,
    });
    for (const [kept, { idle: timer }] of this.#records) {
      if (this.#records.size <= KEPT_RECORDS) break;
      clearTimeout(timer);
      this.#records.delete(kept);
    }
    return record;
  }
}
