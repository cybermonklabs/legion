export interface Mark {
  type: string;
  attrs?: Record<string, unknown> | null;
}

export interface DocumentNode {
  type: string;
  text?: string;
  attrs?: Record<string, unknown> | null;
  marks?: Mark[];
  content?: DocumentNode[];
}

export interface Reading {
  pm?: DocumentNode;
  err?: string;
}

export interface Side {
  id: string;
  md: string;
  editor: Reading | null;
  shown: Reading | null;
  stored: DocumentNode | null;
  refusal: string;
  refusesOwnText: boolean;
  editorRefused: boolean;
  text: string | null;
  textStored: DocumentNode | null;
  textEditor: Reading | null;
  display: DocumentNode | null;
  version: DocumentNode | null;
  panics: string[];
}

export interface Pair {
  head: Side;
  base?: Side;
}

export interface Verdict {
  state: "NEW" | "HELD" | "FOUND";
  kind: string;
}

interface Compared {
  spacing: boolean;
  commentMarks: boolean;
}

const exact: Compared = { spacing: true, commentMarks: true };
const stored: Compared = { spacing: true, commentMarks: false };
const words: Compared = { spacing: false, commentMarks: false };

function marksComment({ type }: Mark): boolean {
  return type.startsWith("proof") || type === "dispatchAsk" || type === "dispatch_ask";
}

function sorted(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sorted);
  if (value === null || typeof value !== "object") return value;
  const entries = Object.entries(value).filter(([, held]) => held !== null && held !== undefined);
  entries.sort(([a], [b]) => (a < b ? -1 : 1));
  return Object.fromEntries(entries.map(([name, held]) => [name, sorted(held)]));
}

function withShortRowsFilled(rows: DocumentNode[]): DocumentNode[] {
  const header = rows[0]?.content ?? [];
  return rows.map((row, index) => {
    const cells = row.content ?? [];
    if (index === 0 || cells.length === 0 || cells.length >= header.length) return row;
    const added = header.slice(cells.length).map(
      (above): DocumentNode => ({
        type: "table_cell",
        attrs: { alignment: above.attrs?.alignment, colspan: 1, colwidth: null, rowspan: 1 },
        content: [{ type: "paragraph" }],
      })
    );
    return { ...row, content: [...cells, ...added] };
  });
}

function canonical(node: DocumentNode, compared: Compared): DocumentNode {
  const { blockId: _, ...attrs } = node.attrs ?? {};
  if (!compared.spacing) delete attrs.spread;
  const marks = (node.marks ?? [])
    .filter((mark) => compared.commentMarks || !marksComment(mark))
    .map((mark) => JSON.stringify(sorted(mark)))
    .sort();
  const children = node.content ?? [];
  const content: DocumentNode[] = [];
  for (const child of node.type === "table" ? withShortRowsFilled(children) : children) {
    const next = canonical(child, compared);
    const last = content.at(-1);
    if (
      last?.text !== undefined &&
      next.text !== undefined &&
      JSON.stringify(last.marks) === JSON.stringify(next.marks)
    ) {
      last.text += next.text;
    } else {
      content.push(next);
    }
  }
  const held = sorted(attrs) as Record<string, unknown>;
  return {
    type: node.type,
    ...(node.text === undefined ? {} : { text: node.text }),
    ...(Object.keys(held).length > 0 ? { attrs: held } : {}),
    ...(marks.length > 0 ? { marks: marks.map((mark) => JSON.parse(mark)) } : {}),
    ...(content.length > 0 ? { content } : {}),
  };
}

function same(a: DocumentNode, b: DocumentNode | null | undefined, compared: Compared): boolean {
  return (
    b !== null &&
    b !== undefined &&
    JSON.stringify(canonical(a, compared)) === JSON.stringify(canonical(b, compared))
  );
}

function pictureLinks(node: DocumentNode): string[] {
  const own =
    node.type === "image" && node.attrs?.link
      ? [JSON.stringify([node.attrs.link, node.attrs.linkTitle ?? null])]
      : [];
  return [...own, ...(node.content ?? []).flatMap(pictureLinks)];
}

export function judge(side: Side): string[] {
  const kinds: string[] = [];
  const read = side.editor?.pm;
  if (side.stored) {
    if (!read || !same(read, side.stored, exact)) kinds.push("reading");
    if (read) {
      const kept = pictureLinks(side.stored);
      if (pictureLinks(read).some((link, index) => kept[index] !== link)) {
        kinds.push("picture's link");
      }
      const back = [side.textStored, side.textEditor?.pm];
      if (!back.every((document) => same(read, document, words))) kinds.push("server's text");
      else if (!back.every((document) => same(read, document, stored))) kinds.push("spacing");
      if (side.version && !same(read, side.version, exact)) kinds.push("version");
    }
    if (side.display && side.shown?.pm && !same(side.shown.pm, side.display, exact)) {
      kinds.push("display");
    }
  }
  if (side.refusesOwnText) kinds.push("refused for the server's own text");
  if (side.editorRefused) kinds.push("server's schema");
  for (const step of side.panics) kinds.push(`panic in ${step}`);
  return kinds;
}

export function verdicts(head: Side, base?: Side): Verdict[] {
  const kinds = judge(head);
  if (!base) return kinds.map((kind) => ({ state: "FOUND", kind }));
  if (kinds.length > 0 && !base.editor) {
    throw new Error(`the base's editor did not read ${head.id}, and the head has a fault there`);
  }
  const before = kinds.length > 0 ? judge(base) : [];
  const found = kinds.map(
    (kind): Verdict => ({ state: before.includes(kind) ? "HELD" : "NEW", kind })
  );
  if (base.stored && !head.stored) found.push({ state: "NEW", kind: "refused" });
  return found;
}

function counted(count: number): string {
  return count === 1 ? "1 text" : `${count} texts`;
}

function shorter(a: Side, b: Side): boolean {
  return a.md.length === b.md.length ? a.md < b.md : a.md.length < b.md.length;
}

export function summarize(pairs: Iterable<Pair>, { failOnFound }: { failOnFound: boolean }) {
  const groups = new Map<string, { count: number; shortest: Side }>();
  const changes = { reads: 0, writes: 0, rewrites: 0 };
  let texts = 0;
  let storedTexts = 0;
  let failed = false;
  for (const { head, base } of pairs) {
    texts++;
    if (head.stored) storedTexts++;
    for (const { state, kind } of verdicts(head, base)) {
      if (state === "NEW" || (state === "FOUND" && failOnFound)) failed = true;
      const name = `${state} ${kind}`;
      const group = groups.get(name);
      if (!group) {
        groups.set(name, { count: 1, shortest: head });
        continue;
      }
      group.count++;
      if (shorter(head, group.shortest)) group.shortest = head;
    }
    if (!base?.stored || judge(base.editor ? base : head).length > 0) continue;
    if (!same(base.stored, head.stored, exact)) changes.reads++;
    if (base.text !== head.text) {
      changes.writes++;
      if (base.text === base.md) changes.rewrites++;
    }
  }
  const lines = [`judged ${counted(texts)}, of which the server stores ${storedTexts}`];
  for (const [name, { count, shortest }] of [...groups].sort(([a], [b]) => (a < b ? -1 : 1))) {
    lines.push(
      `${name}: ${counted(count)}, the shortest ${JSON.stringify(shortest.md)} (${shortest.id})`
    );
  }
  lines.push(
    `REPORTED the server reads otherwise than the base: ${counted(changes.reads)}`,
    `REPORTED the server writes otherwise than the base: ${counted(changes.writes)}`,
    `REPORTED the server no longer writes the text as it was sent: ${counted(changes.rewrites)}`
  );
  return { lines, failed: failed || texts === 0 };
}
