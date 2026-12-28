import { type FileHandle, open } from "node:fs/promises";
import type { AgentStreamHistorySource } from "@legion/pi-shared/agent-stream";
import { transcriptHistoryStart } from "./transcript-branch";
import { fields, keptBranchProjection } from "./transcript-messages";

const KEPT_RECORDS = 4;
const NEWLINE = 0x0a;
const decoder = new TextDecoder();

class SessionRecord {
  readonly #file: string;
  #identity: string | undefined;
  #read = 0;
  #byId = new Map<string, Record<string, unknown>>();
  #branch: Record<string, unknown>[] = [];
  #projection = keptBranchProjection(() => undefined);
  #reading: Promise<readonly unknown[] | undefined> = Promise.resolve(undefined);

  constructor(file: string) {
    this.#file = file;
  }

  messages(): Promise<readonly unknown[] | undefined> {
    this.#reading = this.#reading.then(
      () => this.#readNew(),
      () => this.#readNew()
    );
    return this.#reading;
  }

  async #readNew(): Promise<readonly unknown[] | undefined> {
    let handle: FileHandle;
    try {
      handle = await open(this.#file, "r");
    } catch {
      return undefined;
    }
    try {
      const { dev, ino, size } = await handle.stat();
      const identity = `${dev}:${ino}`;
      if (identity !== this.#identity || size < this.#read) this.#restart(identity);
      if (size > this.#read) {
        const unread = Buffer.alloc(size - this.#read);
        const { bytesRead } = await handle.read(unread, 0, unread.length, this.#read);
        const end = unread.lastIndexOf(NEWLINE, bytesRead - 1);
        if (end !== -1) {
          this.#take(decoder.decode(unread.subarray(0, end)));
          this.#read += end + 1;
        }
      }
    } catch {
      return undefined;
    } finally {
      await handle.close();
    }
    const branch = this.#branch;
    return this.#projection.messages(branch, transcriptHistoryStart(branch), () => undefined);
  }

  #restart(identity: string): void {
    this.#identity = identity;
    this.#read = 0;
    this.#byId = new Map();
    this.#branch = [];
    this.#projection = keptBranchProjection(() => undefined);
  }

  #take(text: string): void {
    for (const line of text.split("\n")) {
      let entry: Record<string, unknown> | undefined;
      try {
        entry = fields(JSON.parse(line));
      } catch {
        continue;
      }
      const id = entry?.id;
      if (entry === undefined || entry.type === "session" || typeof id !== "string") continue;
      this.#byId.set(id, entry);
      const leaf = this.#branch.at(-1);
      if ((entry.parentId ?? null) === (leaf?.id ?? null)) this.#branch.push(entry);
      else this.#branch = this.#branchTo(entry);
    }
  }

  #branchTo(leaf: Record<string, unknown>): Record<string, unknown>[] {
    const branch: Record<string, unknown>[] = [];
    const walked = new Set<unknown>();
    for (
      let entry: Record<string, unknown> | undefined = leaf;
      entry !== undefined && !walked.has(entry);
      entry = typeof entry.parentId === "string" ? this.#byId.get(entry.parentId) : undefined
    ) {
      walked.add(entry);
      branch.push(entry);
    }
    return branch.reverse();
  }
}

export class SubagentTranscripts {
  readonly #records = new Map<string, SessionRecord>();

  source(file: string): AgentStreamHistorySource<unknown> {
    return {
      read: async () => {
        const messages = await this.#record(file).messages();
        return messages === undefined
          ? undefined
          : { messages, withMessageBodies: (use) => use(async (message) => message) };
      },
    };
  }

  #record(file: string): SessionRecord {
    const record = this.#records.get(file) ?? new SessionRecord(file);
    this.#records.delete(file);
    this.#records.set(file, record);
    for (const kept of this.#records.keys()) {
      if (this.#records.size <= KEPT_RECORDS) break;
      this.#records.delete(kept);
    }
    return record;
  }
}
