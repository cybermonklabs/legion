import { isDeepStrictEqual } from "node:util";

function choiceList(value: string, labels: readonly string[]): string[] | undefined {
  const match = (text: string) => {
    const cleaned = text.trim().replace(/^(["'`])(.*)\1$/, "$2");
    if (labels.includes(cleaned)) return cleaned;
    const folded = labels.filter((label) => label.toLowerCase() === cleaned.toLowerCase());
    if (folded.length === 1) return folded[0];
  };
  const exact = match(value) ?? match(value.replace(/[.!]$/, ""));
  if (exact) return [exact];
  const parts = value
    .replace(/[.!]$/, "")
    .split(/\s*,\s*|\s+and\s+/i)
    .map(match);
  if (parts.some((part) => !part)) return;
  const selected = parts.filter((part): part is string => part !== undefined);
  if (selected.length && new Set(selected).size === selected.length) return selected.sort();
}

export function explicitReviewChoices(comment: string) {
  return Array.from(
    comment.matchAll(/^[ \t]*Select:[ \t]*([^\r\n]+)$/gim),
    (match) => match[1]?.trim() ?? ""
  );
}

export function reviewContainsAnswer(comment: string, answer: string) {
  const clean = (value: string) => value.trim().replace(/[.!]$/, "");
  const expected = clean(answer);
  if (clean(comment) === expected) return true;
  return comment.split(/(?<=[.!?])\s+|\r?\n/).some((part) => {
    const stated = part
      .trim()
      .replace(/^(?:replace (?:the )?answer with|answer with|the answer is)\s*:?\s+/i, "");
    return clean(stated) === expected;
  });
}

export function reviewChoices(
  comment: string,
  proposed: readonly string[],
  labels: readonly string[]
): readonly string[] | undefined {
  const explicit = explicitReviewChoices(comment);
  const choices = explicit.length
    ? explicit
    : comment.split(/(?<=[.!?])\s+|\r?\n/).flatMap((sentence) => {
        const match =
          /^(?:i\s+(?:(?:would|will)\s+)?|i['’]d\s+|please\s+)?(?:select|choose|pick|use|go with|prefer)\s+(.+)$/i.exec(
            sentence.trim()
          );
        return match?.[1] ? [match[1]] : [];
      });
  const results = choices.map((choice) => choiceList(choice, labels));
  const first = results[0];
  if (!first || !results.every((result) => isDeepStrictEqual(result, first))) return;
  if (explicit.length || isDeepStrictEqual(first, [...proposed].sort())) return first;
}
