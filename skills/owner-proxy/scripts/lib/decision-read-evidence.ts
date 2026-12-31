import { asObject, field, stringField } from "./json.ts";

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

export async function withoutAskSearchSnippets(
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
      if (!/^[a-f0-9-]{36}$/.test(id)) return { withheld: true };
      const comment = asObject(field(await readComment(id).catch(() => null), "comment"));
      return comment && comment.id === id && "ask_id" in comment && !belongsToAsk(comment, askId)
        ? hit
        : { withheld: true };
    })
  );
  return { ...page, results };
}
