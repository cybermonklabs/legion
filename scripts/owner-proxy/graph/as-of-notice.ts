const ASK_FIELD_WORDS: Readonly<Record<string, string>> = {
  "the person an ask waits on by its project's default": "waiting_on_person",
  "the question of each ask whose wording a restore changed": "question",
};

export function asOfNotice(text: string): { at: string; absent: string[] } | null {
  const match =
    /^Left out at (\d{4}-\d{2}-\d{2}T[\d:.]+(?:Z|[+-]\d{2}:\d{2})): ([^\r\n]+)\r?$/m.exec(text);
  if (match === null) return null;
  const [, at, parts] = match;
  return { at, absent: parts === "nothing" ? [] : parts.split(",").map((part) => part.trim()) };
}

export function omittedMember(
  absent: readonly string[],
  required: readonly string[]
): string | undefined {
  for (const member of absent) {
    const word = Object.hasOwn(ASK_FIELD_WORDS, member) ? ASK_FIELD_WORDS[member] : undefined;
    const pointer = member.startsWith("/") ? member.replace(/\/\d+(?=\/|$)/g, "/*") : null;
    for (const field of required) {
      if (word !== undefined && field.endsWith(`/${word}`)) return field;
      if (pointer !== null && (field === pointer || field.startsWith(`${pointer}/`))) return field;
    }
  }
}
