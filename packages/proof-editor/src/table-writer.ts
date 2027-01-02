import { gfmTableToMarkdown } from "mdast-util-gfm-table";
import type { Handle, Info, State } from "mdast-util-to-markdown";
import { changesParagraph, indexIn } from "./hard-break-before-html.js";

type Parent = NonNullable<Parameters<Handle>[1]>;
type Table = Extract<Parent["children"][number], { type: "table" }>;

const DASHED_ROW = /^[\t :|]*-[\t :|-]*$/;

const { table: writeTable } = gfmTableToMarkdown().handlers as { readonly table: Handle };

function lineAbove(node: Table, parent: Parent | undefined, state: State, info: Info): string {
  if (parent?.type !== "listItem" || parent.spread) return "";
  const index = indexIn(parent, node, state) - 1;
  const before = parent.children[index];
  if (before?.type !== "paragraph") return "";
  const checkbox = index === 0 && typeof parent.checked === "boolean" ? "[x] " : "";
  const written = checkbox + state.handle(before, parent, state, info);
  return written.slice(Math.max(written.lastIndexOf("\n"), written.lastIndexOf("\r")) + 1);
}

export function tableHandler(write: Handle): Handle {
  return (node: Table, parent, state, info) => {
    const written = write(node, parent, state, info);
    const [heading = ""] = written.split("\n", 1);
    if (!DASHED_ROW.test(heading)) return written;
    const above = lineAbove(node, parent, state, info);
    return above !== "" && changesParagraph(heading, above, false)
      ? heading.replace("-", "\\-") + written.slice(heading.length)
      : written;
  };
}

export const tableHandlers = { table: tableHandler(writeTable) };
