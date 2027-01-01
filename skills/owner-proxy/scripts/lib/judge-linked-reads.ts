import { dispatchGet } from "./dispatch-ask.ts";
import { asObject, field, stringField } from "./json.ts";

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
