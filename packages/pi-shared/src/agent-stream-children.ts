import { randomBytes } from "node:crypto";
import type { AgentStreamHistoryPage } from "@legion/contracts";
import {
  type AgentStreamHistoryRead,
  type AgentStreamHistorySource,
  AgentStreamPublisher,
} from "./agent-stream";
import { historyCursor } from "./agent-stream-history";

const CHILD_PREFIX = "child.";
const TOKEN_BYTES = 16;
const CHILD_CURSOR = /^child\.([A-Za-z0-9_-]{22})(?:\.(.+))?$/su;
const IDLE_MS = 60_000;

const NO_RECORD: AgentStreamHistoryRead<unknown> = {
  messages: [],
  withMessageBodies: (use) => use(async (message) => message),
};

interface Child {
  readonly token: string;
  readonly secret: Uint8Array;
  source: AgentStreamHistorySource<unknown>;
  pages: { readonly sessionID: string; readonly publisher: AgentStreamPublisher } | undefined;
  idle: Timer | undefined;
}

export class AgentStreamChildren {
  readonly #byRecord = new Map<string, Child>();
  readonly #byToken = new Map<string, Child>();
  cursor(record: string, source: AgentStreamHistorySource<unknown>): string {
    let child = this.#byRecord.get(record);
    if (child === undefined) {
      child = {
        idle: undefined,
        pages: undefined,
        secret: randomBytes(32),
        source,
        token: randomBytes(TOKEN_BYTES).toString("base64url"),
      };
      this.#byRecord.set(record, child);
      this.#byToken.set(child.token, child);
    } else if (child.source !== source) {
      child.source = source;
      child.pages = undefined;
    }
    return `${CHILD_PREFIX}${child.token}`;
  }

  owns(before: string): boolean {
    return CHILD_CURSOR.test(before);
  }

  clear(): void {
    for (const child of this.#byToken.values()) clearTimeout(child.idle);
    this.#byRecord.clear();
    this.#byToken.clear();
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
    child.idle = setTimeout(() => {
      child.pages = undefined;
    }, IDLE_MS);
    child.idle.unref?.();
    if (child.pages?.sessionID === sessionID) return child.pages.publisher;
    const publisher = new AgentStreamPublisher({ now: Date.now, publish: () => undefined });
    const { source } = child;
    publisher.attachHistory(
      sessionID,
      { read: async () => (await source.read()) ?? NO_RECORD },
      () => true,
      child.secret
    );
    publisher.noteViewer();
    child.pages = { publisher, sessionID };
    return publisher;
  }
}
