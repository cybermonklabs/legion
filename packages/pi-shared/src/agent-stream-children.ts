import { randomBytes } from "node:crypto";
import { type AgentStreamHistoryPage, UNKNOWN_TRANSCRIPT_SOURCES } from "@legion/contracts";
import {
  type AgentStreamFailureDescriber,
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  AgentStreamPublisher,
} from "./agent-stream";
import { historyCursor } from "./agent-stream-history";
import type { AgentStreamToolDescriber } from "./agent-stream-tools";

const CHILD_PREFIX = "child.";
const TOKEN_BYTES = 16;
const CHILD_CURSOR = /^child\.([A-Za-z0-9_-]{22})(?:\.(.+))?$/su;
const IDLE_MS = 60_000;
const KEPT_PAGES = 4;

const NO_RECORD: AgentStreamHistoryRead<unknown> = {
  messages: [],
  withMessageBodies: (use) => use(async (message) => message),
};

interface Child {
  readonly record: string;
  readonly token: string;
  readonly secret: Uint8Array;
  source: AgentStreamHistorySource<unknown>;
  pages: { readonly sessionID: string; readonly publisher: AgentStreamPublisher } | undefined;
  idle: Timer | undefined;
}

export interface AgentStreamChildrenOptions {
  readonly describeTools?: (record: string) => AgentStreamToolDescriber;
  readonly describeFailure?: AgentStreamFailureDescriber;
  readonly ended?: (record: string) => boolean;
  readonly jobsGoneBefore?: number;
}

export class AgentStreamChildren {
  readonly #byRecord = new Map<string, Child>();
  readonly #byToken = new Map<string, Child>();
  readonly #paged = new Set<Child>();
  readonly #describeTools: ((record: string) => AgentStreamToolDescriber) | undefined;
  readonly #describeFailure: AgentStreamFailureDescriber | undefined;
  readonly #ended: ((record: string) => boolean) | undefined;
  readonly #jobsGoneBefore: number | undefined;

  constructor(options: AgentStreamChildrenOptions = {}) {
    this.#describeTools = options.describeTools;
    this.#describeFailure = options.describeFailure;
    this.#ended = options.ended;
    this.#jobsGoneBefore = options.jobsGoneBefore;
  }

  cursor(record: string, source: AgentStreamHistorySource<unknown>): string {
    let child = this.#byRecord.get(record);
    if (child === undefined) {
      child = {
        idle: undefined,
        pages: undefined,
        record,
        secret: randomBytes(32),
        source,
        token: randomBytes(TOKEN_BYTES).toString("base64url"),
      };
      this.#byRecord.set(record, child);
      this.#byToken.set(child.token, child);
    } else if (child.source !== source) {
      child.source = source;
      this.#drop(child);
    }
    return `${CHILD_PREFIX}${child.token}`;
  }

  owns(before: string): boolean {
    return CHILD_CURSOR.test(before);
  }

  kept(): number {
    return this.#paged.size;
  }

  clear(): void {
    for (const child of this.#byToken.values()) clearTimeout(child.idle);
    this.#byRecord.clear();
    this.#byToken.clear();
    this.#paged.clear();
  }

  async history(sessionID: string, before: string): Promise<AgentStreamHistoryPage | undefined> {
    const [, token = "", position] = CHILD_CURSOR.exec(before) ?? [];
    const child = this.#byToken.get(token);
    if (child === undefined) return undefined;
    const publisher = this.#publisher(child, sessionID);
    const page = await publisher.history(
      sessionID,
      position ?? historyCursor(child.secret, undefined)
    );
    if (page?.earlier === undefined) return page;
    return { ...page, earlier: `${CHILD_PREFIX}${token}.${page.earlier}` };
  }

  #publisher(child: Child, sessionID: string): AgentStreamPublisher {
    clearTimeout(child.idle);
    child.idle = setTimeout(() => this.#drop(child), IDLE_MS);
    child.idle.unref?.();
    this.#paged.delete(child);
    this.#paged.add(child);
    for (const oldest of this.#paged) {
      if (this.#paged.size <= KEPT_PAGES) break;
      clearTimeout(oldest.idle);
      this.#drop(oldest);
    }
    if (child.pages?.sessionID !== sessionID) {
      const publisher = new AgentStreamPublisher({
        now: Date.now,
        publish: () => undefined,
        transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
        ...(this.#describeTools !== undefined && {
          describeTools: this.#describeTools(child.record),
        }),
        ...(this.#describeFailure !== undefined && { describeFailure: this.#describeFailure }),
      });
      const { source } = child;
      publisher.attachHistory(
        sessionID,
        { read: async () => (await source.read()) ?? NO_RECORD },
        () => true,
        child.secret,
        `${CHILD_PREFIX}${child.token}.`
      );
      child.pages = { publisher, sessionID };
    }
    if (this.#ended?.(child.record) === true) {
      child.pages.publisher.hostJobs(sessionID, () => [], true);
    } else if (this.#jobsGoneBefore !== undefined) {
      child.pages.publisher.hostJobs(sessionID, () => [], true, this.#jobsGoneBefore);
    }
    child.pages.publisher.noteViewer();
    return child.pages.publisher;
  }

  #drop(child: Child): void {
    child.pages = undefined;
    this.#paged.delete(child);
  }
}
