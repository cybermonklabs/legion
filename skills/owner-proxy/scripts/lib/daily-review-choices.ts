import { isDeepStrictEqual } from "node:util";

function reviewProse(comment: string, maskCode = false): string {
  const omit = () => "";
  const rawHtml = "\u0000";
  return Bun.markdown.render(comment, {
    blockquote: omit,
    code: omit,
    codespan: (label) =>
      maskCode && !label.includes(rawHtml) ? "_".repeat(label.length + 2) : `\`${label}\``,
    heading: omit,
    hr: omit,
    html: () => rawHtml,
    list: omit,
    paragraph: (line) => (line.includes(rawHtml) ? "" : `${line}\n`),
    table: omit,
  });
}

const quoteClosers: Record<string, string | undefined> = {
  '"': '"',
  "'": "'",
  "“": "”",
  "‘": "’",
  "„": "“",
  "‚": "‘",
  "«": "»",
  "‹": "›",
};

function proseBoundaries(comment: string): string {
  const prose = reviewProse(comment, true);
  const beforeWord = /^[\p{L}\p{M}\p{N}]/u;
  const afterWord = /[\p{L}\p{M}\p{N}]$/u;
  const closers: string[] = [];
  const parts: string[] = [];
  let start = 0;
  let quoteStart = 0;
  for (const mark of prose.matchAll(/["'“”‘’„‚«»‹›]/gu)) {
    const at = mark.index;
    const previous = prose.slice(Math.max(0, at - 2), at);
    if (mark[0] === '"' && /\d$/.test(previous) && /^[ \t]+\p{L}/u.test(prose.slice(at + 1)))
      continue;
    if (closers.at(-1) === mark[0] && !beforeWord.test(prose.slice(at + 1, at + 3))) {
      closers.pop();
      if (!closers.length) {
        parts.push(prose.slice(start, quoteStart), "_".repeat(at + 1 - quoteStart));
        start = at + 1;
      }
    } else {
      const closer = quoteClosers[mark[0]];
      if (!closer || afterWord.test(previous)) continue;
      if (!closers.length) quoteStart = at;
      closers.push(closer);
    }
  }
  // Keep offsets for labels in real choices. An unclosed quote cannot supply an instruction.
  parts.push(
    closers.length
      ? prose.slice(start, quoteStart) + "_".repeat(prose.length - quoteStart)
      : prose.slice(start)
  );
  return parts.join("");
}

function reviewSentences(comment: string, prose = reviewProse(comment)): string[] {
  const sentences: string[] = [];
  let start = 0;
  for (const boundary of proseBoundaries(comment).matchAll(/(?<=[.!?])\s+|\r?\n/g)) {
    sentences.push(prose.slice(start, boundary.index).trim());
    start = boundary.index + boundary[0].length;
  }
  sentences.push(prose.slice(start).trim());
  return sentences;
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
  const prose = reviewProse(comment);
  return Array.from(
    proseBoundaries(comment).matchAll(/^[ \t]*Select:[ \t]*[^\r\n]+$/gim),
    (match) =>
      prose
        .slice(match.index, match.index + match[0].length)
        .replace(/^[ \t]*Select:[ \t]*/i, "")
        .trim()
  );
}

export function reviewContainsAnswer(comment: string, answer: string) {
  const clean = (value: string) => value.trim().replace(/[.!]$/, "");
  const expected = clean(answer);
  const prose = reviewProse(comment);
  if (clean(prose) === expected) return true;
  return reviewSentences(comment, prose).some((part) => {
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
    : reviewSentences(comment).flatMap((sentence) => {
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
  for (const sentence of reviewSentences(comment)) {
    if (/^(?:please )?approve(?: this)?(?: because .+|[.!])?$/i.test(sentence))
      actions.add("approved");
    if (/^(?:please )?request changes(?: because .+|[.!])?$/i.test(sentence))
      actions.add("changes_requested");
  }
  if (actions.size === 1 && (proposed === "approved" || proposed === "changes_requested")) {
    if (actions.has(proposed)) return proposed;
  }
}
