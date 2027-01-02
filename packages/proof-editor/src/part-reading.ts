import { Fragment, type Node as ProseMirrorNode } from "@milkdown/prose/model";

export interface Part {
  readonly markdown: string;
  readonly opens?: boolean;
  readonly footnotes?: readonly string[];
  readonly whole?: boolean;
}

export interface PartReading {
  readonly blocks: readonly ProseMirrorNode[];
  readonly open: boolean;
}

export const LAST = "z";

function isEmpty(cell: ProseMirrorNode): boolean {
  return cell.children.every(({ childCount }) => childCount === 0);
}

function evenRows(rows: readonly ProseMirrorNode[]): ProseMirrorNode[] {
  const headings = rows[0].children;
  return rows.map((row) => {
    if (row.childCount === 0 || row.childCount === headings.length) return row;
    if (row.childCount > headings.length) {
      const surplus = row.children.slice(headings.length);
      return surplus.every(isEmpty)
        ? row.copy(Fragment.from(row.children.slice(0, headings.length)))
        : row;
    }
    const missing = headings.slice(row.childCount).map(({ attrs: { alignment } }) => {
      return row.type.schema.nodes.table_cell.createAndFill({ alignment }) as ProseMirrorNode;
    });
    return row.copy(row.content.append(Fragment.from(missing)));
  });
}

export function withEvenRows(node: ProseMirrorNode): ProseMirrorNode {
  if (node.isLeaf || node.isTextblock) return node;
  const own = node.children.map(withEvenRows);
  const children = node.type.name === "table" ? evenRows(own) : own;
  const same = children.every((child, index) => child === node.child(index));
  return same ? node : node.copy(Fragment.from(children));
}

export function readPart(read: (markdown: string) => ProseMirrorNode, part: Part): PartReading {
  if (part.whole) return { blocks: withEvenRows(read(part.markdown)).children, open: false };
  const notes = part.footnotes ?? [];
  const before = !part.opens && /^(?:---|\ufeff)/.test(part.markdown);
  const after = [...notes.map((label) => `[^${label}]: ${LAST}`), LAST];
  const all = withEvenRows(
    read([...(before ? [LAST] : []), part.markdown, ...after].join("\n\n"))
  ).children;
  const own = all.length - after.length;
  const closed =
    own >= (before ? 1 : 0) &&
    all.slice(own).every((block, index) => {
      const kind = index < notes.length ? "footnote_definition" : "paragraph";
      return block.type.name === kind && block.textContent === LAST;
    });
  return { blocks: all.slice(before ? 1 : 0, own), open: !closed };
}
