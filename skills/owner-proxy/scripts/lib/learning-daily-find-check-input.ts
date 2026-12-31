import type { DailySpecDocument } from "./learning-daily-find-check.ts";

export const blockId = /^[a-z\d][\w-]*$/i;

export function plainLine(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value === value.trim() &&
    value.length > 0 &&
    value.length <= 1000 &&
    !/\p{Cc}|[<>`[\]_*~]|\b(?:https?|dispatch):|\bwww\.|^[-+#>]|^\d+[.)]\s|^['“"]|(?:^|\s)(?:statement|id)[:#]\s/iu.test(
      value
    )
  );
}

export function documentPacket({
  artifact,
  project,
  document,
  markdown,
  paragraphs,
  version,
  start,
}: DailySpecDocument) {
  return {
    artifact,
    project,
    document,
    markdown,
    paragraphs: Object.fromEntries(paragraphs),
    version,
    start: {
      markdown: start.markdown,
      paragraphs: Object.fromEntries(start.paragraphs),
      version: start.version,
    },
  };
}
