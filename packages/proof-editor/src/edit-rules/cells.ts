import type { Mark, Node as ProseMirrorNode } from "@milkdown/prose/model";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { withoutUnwrittenMarks } from "../read-back.js";
import { spacedAlike } from "./matches.js";
import { quoted } from "./quoted.js";
import { textOf } from "./quotes.js";

const PIPE_BEHIND_A_BACKSLASH = /(?:^|[^\\])(?:\\\\)*\\\|/;

interface CodeInCell {
  readonly table: ProseMirrorNode;
  readonly row: number;
  readonly cell: number;
  readonly code: string;
}

export interface WrittenValue {
  readonly opening: string;
  readonly value: string;
}

function codeIn(text: ProseMirrorNode): readonly string[] {
  const codes: { readonly marks: readonly Mark[]; text: string }[] = [];
  let last: (typeof codes)[number] | undefined;
  for (const run of text.children) {
    const { marks } = withoutUnwrittenMarks(run);
    if (!run.isText || !marks.some(({ type }) => type.name === "inlineCode")) last = undefined;
    else if (
      last !== undefined &&
      last.marks.length === marks.length &&
      last.marks.every((mark) => mark.isInSet(marks))
    ) {
      last.text += run.text;
    } else {
      last = { marks, text: run.text ?? "" };
      codes.push(last);
    }
  }
  return codes.map(({ text: code }) => code).filter((code) => PIPE_BEHIND_A_BACKSLASH.test(code));
}

function codeInCells(blocks: readonly ProseMirrorNode[]): readonly CodeInCell[] {
  return blocks.flatMap((block): readonly CodeInCell[] => {
    if (block.isTextblock) return [];
    if (block.type.name !== "table") return codeInCells(block.children);
    return block.children.flatMap(({ children }, row) =>
      children.flatMap((cell, index) =>
        cell.childCount === 1
          ? codeIn(cell.child(0)).map((code) => ({ table: block, row, cell: index, code }))
          : []
      )
    );
  });
}

function headerAbove({ table, row, cell }: CodeInCell): ProseMirrorNode | undefined {
  const heads: ProseMirrorNode[] = [];
  const coveredTo: number[] = [];
  for (let index = 0; index <= row; index++) {
    let column = 0;
    for (const [at, each] of table.child(index).children.entries()) {
      while ((coveredTo[column] ?? 0) > index) column++;
      if (index === row && at === cell) return heads[column];
      const { colspan = 1, rowspan = 1 } = each.attrs;
      for (let covered = 0; covered < colspan; covered++) {
        coveredTo[column] = index + rowspan;
        if (index === 0) heads[column] = each;
        column++;
      }
    }
  }
  return undefined;
}

function sentence(found: CodeInCell): string {
  const { table, row, cell, code } = found;
  const id = blockIdOf(table);
  const header = row === 0 ? undefined : headerAbove(found);
  const heading =
    row === 0
      ? " (the header row)"
      : header === undefined
        ? ""
        : ` (under the header "${spacedAlike(textOf([header]))}")`;
  return `${id === null ? "a table" : `table ${quoted(id)}`} holds code in row ${row}, column ${cell}${heading} whose text has a | right after a backslash, "${code}", which a table cell's markdown cannot write: in a cell a | is written \\|, in code too, \\\\| ends the cell, and a backslash escapes nothing in code; drop the backslash before the |, or end the code before the | and write the | as text`;
}

export function codePipeProblem(
  before: readonly ProseMirrorNode[],
  after: readonly ProseMirrorNode[],
  { opening, value }: WrittenValue
): string | undefined {
  const held = codeInCells(before).map(({ code }) => code);
  const gained = codeInCells(after).find(({ code }) => {
    const at = held.indexOf(code);
    if (at !== -1) held.splice(at, 1);
    return at === -1;
  });
  return (
    gained &&
    `${opening} ${quoted(value)} leaves code the document cannot store where it lands: ${sentence(gained)}`
  );
}
