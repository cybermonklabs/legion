import { appendFile } from "node:fs/promises";
import { join } from "node:path";
import { dispatchGet } from "./dispatch-ask.ts";
import { asObject, field, stringField } from "./json.ts";

const historyLimitsName = "dispatch-history-limits";

export async function decisionHistoryLimits(directory: string): Promise<string[]> {
  const file = Bun.file(join(directory, historyLimitsName));
  if (!(await file.exists())) return [];
  return [...new Set((await file.text()).trimEnd().split("\n"))];
}

export async function readDecisionHistory(path: string, owner: string, directory: string) {
  try {
    return await readDecisionDispatch(path, owner);
  } catch (error) {
    await appendFile(
      join(directory, historyLimitsName),
      `Dispatch history could not be read: ${path}\n`,
      {
        mode: 0o600,
      }
    );
    throw error;
  }
}

export function loggedDecisionLimits(log: string): string[] {
  const limits = new Set<string>();
  for (const line of log.trimEnd().split("\n")) {
    if (!line) continue;
    let read: unknown;
    try {
      read = JSON.parse(line);
    } catch {
      continue;
    }
    if (field(read, "name") !== "dispatch_decision_support") continue;
    const value = field(field(read, "value"), "limits");
    if (Array.isArray(value)) {
      for (const limit of value) {
        if (typeof limit === "string" && limit) limits.add(limit);
      }
    }
  }
  return [...limits];
}

const metadata: Record<string, true> = {
  id: true,
  ask_id: true,
  key: true,
  issue_key: true,
  project: true,
  resolved_repo: true,
  kind: true,
  type: true,
  state: true,
  status: true,
  created_at: true,
  edited_at: true,
  at: true,
  total_count: true,
  next_cursor: true,
};
const containers: Record<string, true> = {
  ask: true,
  asks: true,
  issue: true,
  issues: true,
  results: true,
  items: true,
  data: true,
  comments: true,
  artifacts: true,
};

export async function readDecisionDispatch(
  path: string,
  owner: string,
  read = dispatchGet
): Promise<unknown> {
  const payload = await read(path);
  const linked: unknown = JSON.parse(process.env.OWNER_PROXY_READER_LINKED_DECISIONS ?? "[]");
  if (!Array.isArray(linked) || !linked.length) return payload;
  const identifiers = new Set(
    linked
      .flatMap((link: unknown) => [stringField(link, "id"), stringField(link, "issue")])
      .filter(Boolean)
  );
  const fromPath = new URL(path, "http://localhost").pathname
    .split("/")
    .some((part) => identifiers.has(part));
  const matches = (value: unknown) =>
    ["id", "ask_id", "key", "issue_key"].some((key) => identifiers.has(stringField(value, key)));

  function visit(value: unknown, protectedRecord: boolean): unknown {
    if (Array.isArray(value)) return value.map((entry) => visit(entry, protectedRecord));
    const row = asObject(value);
    if (!row) return protectedRecord ? undefined : value;
    if (!protectedRecord && !matches(row) && !matches(row.ask) && !matches(row.issue)) {
      return Object.fromEntries(
        Object.entries(row).map(([key, entry]) => [key, visit(entry, false)])
      );
    }
    const safe = Object.fromEntries(
      Object.entries(row).flatMap(([key, entry]) => {
        if (Object.hasOwn(containers, key)) return [[key, visit(entry, true)]];
        if (
          Object.hasOwn(metadata, key) &&
          (typeof entry === "string" || typeof entry === "number")
        ) {
          return [[key, entry]];
        }
        return [];
      })
    );
    if (stringField(row.answer, "user").toLowerCase() === owner.toLowerCase()) {
      const selected = field(row.answer, "selected");
      safe.answer = {
        user: stringField(row.answer, "user"),
        text: stringField(row.answer, "text"),
        at: stringField(row.answer, "at"),
        selected: Array.isArray(selected)
          ? selected.filter((label) => typeof label === "string")
          : [],
      };
    }
    return safe;
  }

  return visit(payload, fromPath);
}
