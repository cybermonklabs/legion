export function planIssue(issue: string, artifactId: string) {
  return {
    key: issue,
    artifacts: [{ id: artifactId, slug: "plan-md", name: "plan.md", kind: "doc", primary: false }],
  };
}

export function planTaskVersion(number: number, tasks: Readonly<Record<string, Record<string, string>>>) {
  const encoder = new TextEncoder();
  let markdown = "";
  const blocks = Object.entries(tasks).map(([id, fields]) => {
    const attributes = Object.entries(fields);
    const opener = attributes.map(([name, value]) => ` ${name}="${value}"`).join("");
    const from = encoder.encode(markdown).length;
    markdown += `:::plan_task{#${id}${opener}}\nDo ${id}.\n:::`;
    const to = encoder.encode(markdown).length;
    markdown += "\n\n";
    return {
      id,
      type: "plan_task",
      from,
      to,
      token: `sha256:${id}`,
      references: {},
      attributes: attributes.map(([name, value]) => ({ name, value, kind: "string" })),
    };
  });
  return {
    number,
    markdown,
    named: true,
    summary: null,
    authors: [],
    created_at: "2026-12-25T00:00:00Z",
    blocks,
  };
}
