export function replaySpecEdit(
  markdown: string,
  old: string | null,
  text: string
): string | undefined {
  if (old === null) {
    const body = markdown.trimEnd();
    return body ? `${body}\n\n${text}\n` : `${text}\n`;
  }
  const start = markdown.indexOf(old);
  if (start < 0 || start !== markdown.lastIndexOf(old)) return;
  return markdown.slice(0, start) + text + markdown.slice(start + old.length);
}

export function removeParagraph(markdown: string, old: string) {
  const body = markdown.trimEnd();
  const start = body.indexOf(old);
  if (start < 0 || start !== body.lastIndexOf(old)) return;
  const before = body.slice(0, start);
  const after = body.slice(start + old.length);
  if ((before && !before.endsWith("\n\n")) || (after && !after.startsWith("\n\n"))) return;
  return before ? before.trimEnd() + after : after.replace(/^\n\n/, "");
}
