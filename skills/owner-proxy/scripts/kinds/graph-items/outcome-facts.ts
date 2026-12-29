import { type DispatchGet, Unreadable } from "../../lib/commands.ts";
import { asObject, field, listField } from "../../lib/json.ts";
import type { GhGet } from "./coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx } from "./ctx.ts";
import { ctxErrorText, envelopeData } from "./source.ts";
import type { DatedFacts } from "./outcome.ts";
import { renderHeader, rfc3339 } from "./outcome-history.ts";

const DISPATCH_ISSUE = /^(?:dispatch:\/\/|https?:\/\/[^/]+\/issues\/)([A-Z][A-Z0-9]*-\d+)\/?$/;
const GITHUB_ITEM = /^https:\/\/github\.com\/([^/]+)\/([^/]+)\/(?:pull|issues)\/(\d+)\/?$/;
export const ASK_ID = /\/asks?\/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b/;
export function issueKey(url: string): string | null {
  return DISPATCH_ISSUE.exec(url)?.[1] ?? null;
}

async function bodyOrMissing(
  read: GhGet | DispatchGet,
  path: string,
  from: "dispatch" | "github"
): Promise<unknown | null> {
  let r: { status: number; body: unknown };
  try {
    r = await read(path);
  } catch (error) {
    throw new Unreadable(
      `${path} failed: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  if (r.status === 404 && from === "dispatch") return null;
  if (r.status === 404) {
    throw new Unreadable(
      `${path} answered 404, which GitHub also answers for a private repository the token cannot see`
    );
  }
  if (r.status !== 200) throw new Unreadable(`${path} answered ${r.status}`);
  return r.body;
}

export function datedFacts(run: RunCtx, get: DispatchGet, gh: GhGet): DatedFacts {
  return {
    async message(pointer) {
      const name = `ctx resolve ${pointer}`;
      const r = await run(["--json", "resolve", pointer], { timeoutMs: CTX_READ_TIMEOUT_MS });
      if (r.timedOut) throw new Unreadable(`${name} ran past its limit`);
      const result = listField(envelopeData(r.stdout, "resolve"), "results")[0];
      const error = field(result, "error");
      if (typeof error === "string") {
        if (error.trim() === "not found") return null;
        throw new Unreadable(`${name}: ${error}`);
      }
      if (r.code !== 0) {
        throw new Unreadable(`${name} exited ${r.code}${ctxErrorText(r.stdout, r.stderr)}`);
      }
      if (result === undefined) throw new Unreadable(`${name} printed no result`);
      const text = field(result, "text");
      if (typeof text !== "string") throw new Unreadable(`${name} gave a result with no text`);
      for (const line of text.split("\n")) {
        const header = renderHeader(line);
        if (header !== null) return { ts: rfc3339(Date.parse(header.ts)), author: header.author };
      }
      return null;
    },
    async issueAt(url, at) {
      const key = issueKey(url);
      if (key === null) return null;
      const path = `/api/v1/issues/${key}?${new URLSearchParams({ as_of: at })}`;
      const body = await bodyOrMissing(get, path, "dispatch");
      if (body === null) return null;
      const status = field(body, "status");
      const created = field(body, "created_at");
      if (typeof status !== "string" || typeof created !== "string") {
        throw new Unreadable(`${path} answered no status and created_at`);
      }
      return { open: status !== "done", created_at: rfc3339(Date.parse(created)) };
    },
    async answer(ref) {
      const id = ASK_ID.exec(ref)?.[1];
      if (id === undefined) return null;
      const path = `/api/v1/asks/${id}`;
      const body = await bodyOrMissing(get, path, "dispatch");
      if (body === null) return null;
      const ask = field(body, "ask");
      if (asObject(ask) === null) throw new Unreadable(`${path} answered no ask`);
      const answer = field(ask, "answer");
      if (answer === null || answer === undefined) return null;
      const user = field(answer, "user");
      const at = field(answer, "at");
      if (typeof user !== "string" || typeof at !== "string") {
        throw new Unreadable(`${path} answered an answer with no user and time`);
      }
      return { user, at: rfc3339(Date.parse(at)) };
    },
    async doneAt(url) {
      const github = GITHUB_ITEM.exec(url);
      if (github !== null) {
        const path = `repos/${github[1]}/${github[2]}/issues/${github[3]}`;
        const body = await bodyOrMissing(gh, path, "github");
        if (body === null) return null;
        const merged = field(field(body, "pull_request"), "merged_at");
        if (typeof merged === "string") return rfc3339(Date.parse(merged));
        const state = field(body, "state");
        const closed = field(body, "closed_at");
        if (state === "open") return null;
        if (state === "closed" && typeof closed === "string") return rfc3339(Date.parse(closed));
        throw new Unreadable(`${path} answered no open state and no closed_at`);
      }
      const key = issueKey(url);
      if (key === null) return null;
      const path = `/api/v1/issues/${key}`;
      const body = await bodyOrMissing(get, path, "dispatch");
      if (body === null) return null;
      const status = field(body, "status");
      const closed = field(body, "closed_at");
      if (typeof status !== "string") throw new Unreadable(`${path} answered no status`);
      if (status !== "done") return null;
      if (typeof closed !== "string") throw new Unreadable(`${path} is done with no closed_at`);
      return rfc3339(Date.parse(closed));
    },
  };
}
