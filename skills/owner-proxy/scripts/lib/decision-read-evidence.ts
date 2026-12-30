import { asObject, field } from "./json.ts";

export function withoutAskBlocks(markdown: string): string {
  return markdown.replace(/^(:{3,})(?:ask|decision)\b[^\n]*\n[\s\S]*?^\1\s*$/gm, "");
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
  if (record.id === askId || record.ask_id === askId || field(record.ask, "id") === askId)
    return undefined;
  const document = typeof record.markdown === "string";
  const visible: Record<string, unknown> = {};
  for (const [key, entry] of Object.entries(record)) {
    if (key === "markdown" && typeof entry === "string") {
      visible[key] = withoutAskBlocks(entry);
    } else if (document && (key === "markdown_tree" || key === "blocks" || key === "asks")) {
      continue;
    } else if ((key === "rows" || key === "results" || key === "items") && Array.isArray(entry)) {
      visible[key] = entry.map((row) => withoutCurrentAsk(row, askId) ?? { withheld: true });
    } else {
      const evidence = withoutCurrentAsk(entry, askId);
      if (evidence !== undefined) visible[key] = evidence;
    }
  }
  return visible;
}
