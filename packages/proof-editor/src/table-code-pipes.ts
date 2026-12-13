import type { Node as ProseMirrorNode } from "@milkdown/prose/model";

/** A table row is split before inline parsing. Escaping a pipe after an odd run of backslashes
 *  would put it after an even run, ending the cell instead of keeping the pipe in code. */
export function codePipeOffsets(value: string): number[] | undefined {
  let offsets: number[] | undefined;
  let backslashes = 0;
  for (let index = 0; index < value.length; index += 1) {
    const character = value.charCodeAt(index);
    if (character === 124 && backslashes % 2 === 1) {
      if (offsets === undefined) offsets = [];
      offsets.push(index);
    }
    backslashes = character === 92 ? backslashes + 1 : 0;
  }
  return offsets;
}

export interface TableCodePipe {
  readonly table: number;
  readonly row: number;
  readonly column: number;
  readonly code: string;
}

/** The spans the table-cell writer cannot keep wholly in code, using the supplied document's
 *  indexes rather than a grid expanded for cell spans. ProseMirror merges adjacent text nodes
 *  under identical marks, so each code-marked text node is one written span. */
export function tableCodePipes(doc: ProseMirrorNode): TableCodePipe[] {
  const found: TableCodePipe[] = [];
  let ordinal = 0;
  doc.descendants((table) => {
    if (table.type.name !== "table") return;
    const index = ordinal++;
    table.forEach((row, _rowOffset, rowIndex) => {
      row.forEach((cell, _cellOffset, column) => {
        if (cell.childCount !== 1) return;
        cell.child(0).forEach((node) => {
          if (
            node.isText &&
            node.marks.some((mark) => mark.type.name === "inlineCode") &&
            codePipeOffsets(node.text ?? "") !== undefined
          ) {
            found.push({ table: index, row: rowIndex, column, code: node.text ?? "" });
          }
        });
      });
    });
  });
  return found;
}
