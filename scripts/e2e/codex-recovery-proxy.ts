import { closeSync, openSync, unlinkSync } from "node:fs";
import { request } from "node:http";
import { extname } from "node:path";
import { durableJSON, equal, json, list, named, object, parseJSON, type RecordObject } from "./codex-recovery-io.ts";

class InvalidContinuation extends Error {}

export const pendingPath = (journal: string) => journal.slice(0, journal.length - extname(journal).length) + ".pending";

async function get(socketPath: string, path: string) {
  const { promise, resolve, reject } = Promise.withResolvers<{ data: Buffer; links: string[] }>();
  const req = request({ socketPath, path, method: "GET", headers: { Host: "dispatch" }, agent: false }, response => {
    response.on("error", reject);
    if (response.statusCode !== 200) {
      reject(new InvalidContinuation(`native read returned HTTP ${response.statusCode}`));
      response.destroy();
      return;
    }
    const links: string[] = [];
    for (let i = 0; i < response.rawHeaders.length; i += 2)
      if (response.rawHeaders[i].toLowerCase() === "link") links.push(response.rawHeaders[i + 1]);
    const chunks: Buffer[] = [];
    response.on("data", (chunk: Buffer) => chunks.push(chunk));
    response.on("end", () => resolve({ data: Buffer.concat(chunks), links }));
  });
  req.on("error", reject);
  req.setTimeout(15_000, () => req.destroy(new Error("native read timed out")));
  req.end();
  return promise;
}

function queryParts(query: string, retainBlank: boolean): Map<string, string[]> {
  const result = new Map<string, string[]>();
  for (const field of query.split("&")) {
    if (!field) continue;
    if (!field.includes("=")) throw new InvalidContinuation("invalid candidate continuation query");
    for (const [key, value] of new URLSearchParams(field)) {
      if (!retainBlank && value === "") continue;
      const values = result.get(key) ?? [];
      values.push(value);
      result.set(key, values);
    }
  }
  return result;
}

function followingQuery(link: string, route: string): string {
  const match = /^<([^<>]+)>; rel="next"$/.exec(link);
  if (!match || match[0] !== link) throw new InvalidContinuation("invalid candidate continuation Link");
  const target = match[1];
  const separator = target.indexOf("?");
  if (target.includes("#") || separator < 0 || target.slice(0, separator) !== route)
    throw new InvalidContinuation("invalid candidate continuation scope or token");
  return target.slice(separator + 1);
}

async function candidates(socket: string, route: string, query: string, journal?: string, title?: string): Promise<void> {
  const filters = queryParts(query, false);
  const limit = Number(filters.get("limit")?.[0]);
  if (!Number.isSafeInteger(limit) || limit <= 0) throw new InvalidContinuation("invalid candidate continuation limit");
  let path = `${route}?${query}&continuation=true`;
  const tokens = new Set<string>();
  const rows: RecordObject[] = [];
  const keys = new Set<string>();
  let total: number | undefined;
  const pending = journal === undefined ? undefined : pendingPath(journal);
  if (pending) closeSync(openSync(pending, "wx", 0o600));
  let clear = false;
  try {
    for (let count = 0; count < 100; count++) {
      const { data, links } = await get(socket, path);
      const page = parseJSON(data);
      const items = object(page) ? page.items : undefined;
      if (journal && list(items)) {
        const matches = items.filter(row => object(row) && row.title === title && named(row.key));
        if (matches.length) {
          try {
            durableJSON(journal, matches, true);
          } catch {
            process.exitCode = 1;
            return;
          }
        }
      }
      if (!object(page) || typeof page.total !== "number" || !Number.isSafeInteger(page.total))
        throw new InvalidContinuation("invalid candidate continuation page");
      total ??= page.total;
      if (page.offset !== rows.length || page.limit !== limit || page.total !== total || !list(items)
        || items.length !== Math.min(limit, total - rows.length)) throw new InvalidContinuation("incomplete candidate continuation page");
      for (const item of items) {
        if (!object(item) || typeof item.key !== "string" || !item.key || keys.has(item.key))
          throw new InvalidContinuation("invalid or repeated candidate continuation issue key");
        keys.add(item.key);
        rows.push(item);
      }
      if (rows.length === total && links.length === 0) {
        console.log(json({ items: rows }));
        clear = true;
        return;
      }
      if (links.length !== 1 || rows.length >= total) throw new InvalidContinuation("invalid candidate continuation Link");
      const parts = queryParts(followingQuery(links[0], route), true);
      const token = parts.get("page_token");
      parts.delete("page_token");
      if (!equal(parts, filters) || token?.length !== 1 || !token[0] || tokens.has(token[0]))
        throw new InvalidContinuation("invalid candidate continuation scope or token");
      tokens.add(token[0]);
      const next = new URLSearchParams();
      for (const [key, values] of filters) for (const value of values) next.append(key, value);
      next.append("page_token", token[0]);
      path = `${route}?${next}`;
    }
    throw new InvalidContinuation("candidate continuation exceeded its page bound");
  } catch (error) {
    clear = true;
    if (error instanceof InvalidContinuation || error instanceof SyntaxError || error instanceof TypeError)
      console.log(json({ error: "invalid candidate continuation" }));
    else process.exitCode = 1;
  } finally {
    if (clear && pending) unlinkSync(pending);
  }
}

if (import.meta.main) {
  process.umask(0o077);
  const [path, query, journal, title, ...extra] = process.argv.slice(2);
  const socket = process.env.DISPATCH_PROXY_SOCKET;
  try {
    if (!socket || !path || !path.startsWith("/api/v2/") || extra.length || (journal === undefined) !== (title === undefined))
      throw new Error("invalid proxy request");
    if (query === undefined) process.stdout.write((await get(socket, path)).data);
    else await candidates(socket, path, query, journal, title);
  } catch {
    process.exitCode = 1;
  }
}
