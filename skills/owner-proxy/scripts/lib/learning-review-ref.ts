import { asObject } from "./json.ts";

export function reviewAskId(value: unknown) {
  return typeof value === "string"
    ? /^dispatch:\/\/[A-Z][A-Z0-9]*(?:-\d+)?(?:\/artifact\/[A-Za-z0-9_.-]+)?\/ask\/([\da-f]{8}-[\da-f]{4}-[\da-f]{4}-[\da-f]{4}-[\da-f]{12})$/i
        .exec(value)?.[1]
        ?.toLowerCase()
    : undefined;
}

export function learningReviewAskId(entry: Record<string, unknown>) {
  const kind =
    entry.type === "principle_update"
      ? entry.destination
      : entry.type === "principle_target" && asObject(entry.review_intent)
        ? asObject(entry.target)?.kind
        : undefined;
  return kind === "file" || kind === "document" ? reviewAskId(entry.review_ask) : undefined;
}
