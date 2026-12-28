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

const NO_RECORD: AgentStreamHistoryRead<unknown> = {
  messages: [],
  withMessageBodies: (use) => use(async (message) => message),
};

interface Child {
  readonly token: string;
  readonly secret: Uint8Array;
  source: AgentStreamHistorySource<unknown>;
}

export class AgentStreamChildren {
  readonly #byRecord = new Map<string, Child>();
  readonly #byToken = new Map<string, Child>();

  cursor(record: string, source: AgentStreamHistorySource<unknown>): string {
    let child = this.#byRecord.get(record);
    if (child === undefined) {
      child = {
        secret: randomBytes(32),
        source,
        token: randomBytes(TOKEN_BYTES).toString("base64url"),
      };
      this.#byRecord.set(record, child);
      this.#byToken.set(child.token, child);
    }
    child.source = source;
    return `${CHILD_PREFIX}${child.token}`;
  }

  owns(before: string): boolean {
    return CHILD_CURSOR.test(before);
  }

  async history(sessionID: string, before: string): Promise<AgentStreamHistoryPage | undefined> {
    const [, token = "", position] = CHILD_CURSOR.exec(before) ?? [];
    const child = this.#byToken.get(token);
    if (child === undefined) return undefined;
    const { secret, source } = child;
    const pages = new AgentStreamPublisher({ now: Date.now, publish: () => undefined });
    pages.attachHistory(
      sessionID,
      { read: async () => (await source.read()) ?? NO_RECORD },
      () => true,
      secret
    );
    pages.noteViewer();
    const page = await pages.history(sessionID, position ?? historyCursor(secret, undefined));
    if (page?.earlier === undefined) return page;
    return { ...page, earlier: `${CHILD_PREFIX}${token}.${page.earlier}` };
  }
}
