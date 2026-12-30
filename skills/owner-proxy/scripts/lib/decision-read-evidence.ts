import { dispatchGet } from "./dispatch-ask.ts";
import { asObject, field, stringField } from "./json.ts";
import type { JudgedItem } from "./judge-files.ts";
import type { DecisionEvidence } from "./judge-reader-tools.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export function withoutAskBlocks(markdown: string): string {
  return markdown.replace(/^(:{3,})(?:ask|decision)\b[^\n]*\n[\s\S]*?^\1\s*$/gm, "");
}

function belongsToAsk(record: Record<string, unknown>, askId: string): boolean {
  return (
    record.id === askId ||
    record.ask_id === askId ||
    field(record.ask, "id") === askId ||
    stringField(record.reply_block, "node").startsWith(`ask/${askId}#`)
  );
}

export function withoutCurrentAsk(value: unknown, askId: string): unknown {
  if (Array.isArray(value)) {
    return value.flatMap((entry) => {
      const visible = withoutCurrentAsk(entry, askId);
      return visible === undefined ? [] : [visible];
    });
  }
  const record = asObject(value);
  if (!record) return value;
  if (belongsToAsk(record, askId)) return undefined;
  const document = typeof record.markdown === "string";
  const visible: Record<string, unknown> = {};
  for (const [key, entry] of Object.entries(record)) {
    if (document && (key === "markdown_tree" || key === "blocks" || key === "asks")) continue;
    if (key === "markdown" && typeof entry === "string") {
      visible[key] = withoutAskBlocks(entry);
    } else if ((key === "rows" || key === "results" || key === "items") && Array.isArray(entry)) {
      visible[key] = entry.map((row) => withoutCurrentAsk(row, askId) ?? { withheld: true });
    } else {
      const evidence = withoutCurrentAsk(entry, askId);
      if (evidence !== undefined) visible[key] = evidence;
    }
  }
  return visible;
}

async function withoutAskSearchSnippets(
  value: unknown,
  askId: string,
  readComment: (id: string) => Promise<unknown>
): Promise<unknown> {
  const page = asObject(value);
  if (!page || !Array.isArray(page.results)) return value;
  const results = await Promise.all(
    page.results.map(async (hit: unknown) => {
      const row = asObject(hit);
      if (row?.kind === "document") {
        const { snippet, snippet_tree, snippet_tree_task_comments, ...source } = row;
        return source;
      }
      if (row?.kind !== "comment") return hit;
      const id = stringField(row, "id");
      const unavailable = {
        withheld: true,
        evidence_limit: "Dispatch could not verify the source of this comment.",
      };
      if (!/^[a-f0-9-]{36}$/.test(id)) return unavailable;
      const response = await readComment(id).catch((error: unknown) => {
        if (error instanceof WakeDeadlineExceeded) throw error;
        return null;
      });
      const comment = asObject(field(response, "comment"));
      if (
        !comment ||
        comment.id !== id ||
        (comment.ask_id !== null && typeof comment.ask_id !== "string")
      )
        return unavailable;
      return belongsToAsk(comment, askId) ? { withheld: true } : hit;
    })
  );
  return { ...page, results };
}

export async function withheldSearch(
  value: unknown,
  askId: string,
  cut?: string
): Promise<unknown> {
  const visible = await withoutAskSearchSnippets(value, askId, (id) =>
    dispatchGet(`/api/v1/comments/${id}`, cut)
  );
  return withoutCurrentAsk(visible, askId);
}

export async function exactDecisions(
  work: JudgedItem,
  topic: string,
  owner: string
): Promise<DecisionEvidence[]> {
  const query =
    topic
      .match(/[a-z][\w-]{3,}/gi)
      ?.slice(0, 6)
      .join(" ") ?? topic;
  if (!query) return [];
  const params = new URLSearchParams({ q: query, project: work.project, kind: "ask", limit: "20" });
  const found = await dispatchGet(`/api/v1/search?${params}`, work.evidence_at);
  const answer = "id" in work ? await withheldSearch(found, work.id, work.evidence_at) : found;
  const results = field(answer, "results");
  if (!Array.isArray(results)) throw new Error("Dispatch search returned no result list");
  const exact: DecisionEvidence[] = [];
  for (const hit of results) {
    const id = stringField(hit, "id");
    if (("id" in work && id === work.id) || !/^[0-9a-f-]{36}$/.test(id)) continue;
    const preview = field(field(hit, "ask"), "answer");
    if (stringField(preview, "user").toLowerCase() !== owner.toLowerCase()) continue;
    const envelope = await dispatchGet(`/api/v1/asks/${id}`, work.evidence_at);
    const ask = field(envelope, "ask");
    const decision = field(ask, "answer");
    const issue = stringField(ask, "issue_key");
    const date = stringField(decision, "at");
    if (!issue || !date || stringField(decision, "user").toLowerCase() !== owner.toLowerCase())
      continue;
    const selected = field(decision, "selected");
    const quotes = Array.isArray(selected)
      ? selected.filter((option): option is string => typeof option === "string")
      : [];
    const words = stringField(decision, "text");
    if (words) quotes.push(words);
    if (quotes.length === 0) continue;
    exact.push({
      kind: "answer",
      link: `dispatch://${issue}/ask/${id}`,
      date,
      quotes,
      context: stringField(ask, "question"),
      same_question: false,
    });
    if (exact.length === 8) break;
  }
  return exact;
}
