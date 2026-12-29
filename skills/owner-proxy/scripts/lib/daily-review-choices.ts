import { isDeepStrictEqual } from "node:util";

function reviewProse(comment: string): string {
  const omit = () => "";
  const rawHtml = "\u0000";
  return Bun.markdown.render(comment, {
    blockquote: omit,
    code: omit,
    codespan: (label) => `\`${label}\``,
    heading: omit,
    hr: omit,
    html: () => rawHtml,
    list: omit,
    paragraph: (line) => (line.includes(rawHtml) ? "" : `${line}\n`),
    table: omit,
  });
}

function reviewSentences(prose: string): string[] {
  return prose.split(/(?<=[.!?])\s+|\r?\n/).map((sentence) => sentence.trim());
}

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
    reviewProse(comment).matchAll(/^[ \t]*Select:[ \t]*([^\r\n]+)$/gim),
    (match) => match[1]?.trim() ?? ""
  );
}

export function reviewContainsAnswer(comment: string, answer: string) {
  const clean = (value: string) => value.trim().replace(/[.!]$/, "");
  const expected = clean(answer);
  const prose = reviewProse(comment);
  if (clean(prose) === expected) return true;
  return reviewSentences(prose).some((part) => {
    const stated = part.replace(
      /^(?:replace (?:the )?answer with|answer with|the answer is)\s*:?\s+/i,
      ""
    );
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
    : reviewSentences(reviewProse(comment)).flatMap((sentence) => {
        const match =
          /^(?:i\s+(?:(?:would|will)\s+)?|i['’]d\s+|please\s+)?(?:select|choose|pick|use|go with|prefer)\s+(.+)$/i.exec(
            sentence
          );
        return match?.[1] ? [match[1]] : [];
      });
  const results = choices.map((choice) => choiceList(choice, labels));
  const first = results[0];
  if (!first || !results.every((result) => isDeepStrictEqual(result, first))) return;
  if (explicit.length || isDeepStrictEqual(first, [...proposed].sort())) return first;
}

type ApprovalAction = "approved" | "changes_requested";

export function reviewApprovalAction(
  comment: string,
  proposed: unknown
): ApprovalAction | undefined {
  const explicit = explicitReviewChoices(comment);
  if (explicit.length) {
    if (explicit.length !== 1) return;
    switch (explicit[0]?.toLowerCase()) {
      case "approved":
      case "approve":
        return "approved";
      case "changes_requested":
      case "request changes":
        return "changes_requested";
      default:
        return;
    }
  }
  const actions = new Set<ApprovalAction>();
  for (const sentence of reviewSentences(reviewProse(comment))) {
    if (/^(?:please )?approve(?: this)?(?: because .+|[.!])?$/i.test(sentence))
      actions.add("approved");
    if (/^(?:please )?request changes(?: because .+|[.!])?$/i.test(sentence))
      actions.add("changes_requested");
  }
  if (actions.size === 1 && (proposed === "approved" || proposed === "changes_requested")) {
    if (actions.has(proposed)) return proposed;
  }
}
