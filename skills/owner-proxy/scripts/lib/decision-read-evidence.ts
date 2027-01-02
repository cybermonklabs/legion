import { asObject, field, stringField } from "./json.ts";

const commentId = /^[a-f\d]{8}(?:-[a-f\d]{4}){3}-[a-f\d]{12}$/;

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

type ReadItem = (id: string) => Promise<unknown>;

function commentAncestry(
  askId: string,
  readComment: ReadItem,
  known: ReadonlyMap<string, unknown>
) {
  const parents = new Map<string, Promise<unknown>>();
  return async (value: unknown): Promise<boolean> => {
    const visited = new Set<string>();
    let comment = asObject(value);
    while (comment) {
      if (belongsToAsk(comment, askId)) return false;
      if (comment.reply_to === null) return true;
      const id = stringField(comment, "reply_to");
      if (!commentId.test(id) || visited.has(id)) return false;
      visited.add(id);
      let parent = known.get(id);
      if (!parent) {
        let read = parents.get(id);
        if (!read) {
          read = readComment(id).catch(() => null);
          parents.set(id, read);
        }
        parent = await read;
      }
      if (field(parent, "id") !== id) return false;
      comment = asObject(parent);
    }
    return false;
  };
}

export async function decisionComments(
  value: unknown,
  issue: string | null,
  askId: string | undefined,
  readComment: ReadItem,
  readArtifact: ReadItem
): Promise<unknown> {
  const page = asObject(value);
  if (!page || typeof page.status === "number") return value;
  const items = Array.isArray(page.items) ? page.items : [page];
  const known = new Map<string, unknown>();
  function remember(comment: unknown) {
    const id = stringField(comment, "id");
    known.set(id, known.has(id) ? null : comment);
    const replies = field(comment, "replies");
    if (Array.isArray(replies)) replies.forEach(remember);
  }
  items.forEach(remember);
  const safe = askId ? commentAncestry(askId, readComment, known) : undefined;
  const artifacts = new Map<string, Promise<unknown>>();
  async function visible(comment: unknown): Promise<unknown> {
    const row = asObject(comment);
    if (!row || (safe && !(await safe(row)))) return { withheld: true };
    if (issue && row.issue_key !== issue) {
      const id = stringField(row, "artifact_id");
      let read = artifacts.get(id);
      if (!read) {
        read = readArtifact(id).catch(() => null);
        artifacts.set(id, read);
      }
      if (field(await read, "issue_key") !== issue) return { withheld: true };
    }
    if (!Array.isArray(row.replies)) return row;
    return { ...row, replies: await Promise.all(row.replies.map(visible)) };
  }
  return Array.isArray(page.items)
    ? { ...page, items: await Promise.all(items.map(visible)) }
    : visible(page);
}

export async function withoutAskSearchSnippets(
  value: unknown,
  askId: string,
  readComment: ReadItem
): Promise<unknown> {
  const page = asObject(value);
  if (!page || !Array.isArray(page.items)) return value;
  const safe = commentAncestry(askId, readComment, new Map());
  const unavailableComment = {
    withheld: true,
    evidence_limit: "Could not verify comment provenance",
  };
  const items = await Promise.all(
    page.items.map(async (hit: unknown) => {
      const row = asObject(hit);
      if (row?.kind === "document") {
        const { snippet, snippet_tree, snippet_tree_task_comments, ...source } = row;
        return source;
      }
      if (row?.kind !== "comment" && row?.kind !== "message") return hit;
      const id = stringField(row, "id");
      if (!commentId.test(id)) return unavailableComment;
      const comment = asObject(await readComment(id).catch(() => null));
      if (!comment || comment.id !== id || !("ask_id" in comment)) return unavailableComment;
      return (await safe(comment)) ? hit : { withheld: true };
    })
  );
  return { ...page, items };
}
