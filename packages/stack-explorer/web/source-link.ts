const githubTemplate =
  /^https:\/\/github\.com\/([a-z0-9](?:[a-z0-9-]{0,37}[a-z0-9])?)\/([a-z0-9_.-]{1,100})\/blob\/([a-f0-9]{40})\/\{file\}(?:#L\{line\})?$/i;

export function githubSourceLink(
  template: string,
  commit: string,
  file: string,
  line?: number,
  endLine?: number
): string | undefined {
  if (typeof template !== "string" || typeof commit !== "string" || typeof file !== "string")
    return;
  const match = githubTemplate.exec(template);
  if (match?.[0] !== template) return;
  const [, owner, repo, revision] = match;
  if (repo === "." || repo === ".." || revision.toLowerCase() !== commit.toLowerCase()) return;
  const segments = file.split("/");
  if (
    segments.some(
      (segment) => !segment || segment === "." || segment === ".." || /[\\\p{Cc}]/u.test(segment)
    )
  )
    return;
  try {
    const path = segments.map(encodeURIComponent).join("/");
    const start = line !== undefined && Number.isSafeInteger(line) && line > 0 ? line : undefined;
    const end = endLine !== undefined && Number.isSafeInteger(endLine) ? endLine : undefined;
    const fragment = start ? `#L${start}${end && end > start ? `-L${end}` : ""}` : "";
    return `https://github.com/${owner}/${repo}/blob/${revision}/${path}${fragment}`;
  } catch {
    return undefined;
  }
}
