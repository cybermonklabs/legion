import type { Handle, State } from "mdast-util-to-markdown";
import { attentionTypes, type WriteNode } from "./attention-readback";

function referenceEdgeWhitespace(children: WriteNode[]): void {
  for (const last of [false, true]) {
    let index = last ? children.length - 1 : 0;
    while (children[index]?.type === "text" && children[index]?.value === "")
      index += last ? -1 : 1;
    const edge = children[index];
    const value = edge?.value ?? "";
    if (edge?.type !== "text" || !(last ? /[ \t]$/ : /^[ \t]/).test(value)) continue;
    const reference = {
      type: "dispatchNumericReference",
      value: last ? value.slice(-1) : value[0],
    };
    const rest = { ...edge, value: last ? value.slice(0, -1) : value.slice(1) };
    const kept = rest.value === "" ? [] : [rest];
    children.splice(index, 1, ...(last ? [...kept, reference] : [reference, ...kept]));
  }
}

/**
 * A delimiter beside whitespace cannot open or close. Reference a mark's inner edge space or tab
 * before planning so every candidate sees the punctuation Go's text writer writes there.
 */
export function writeEdgeWhitespace(node: WriteNode): void {
  for (const child of node.children ?? []) writeEdgeWhitespace(child);
  if (attentionTypes.has(node.type) && node.children !== undefined)
    referenceEdgeWhitespace(node.children);
}

/** GFM trims a cell's bare edge whitespace. Milkdown wraps a cell's text in one paragraph. */
export function writeCellEdgeWhitespace(node: WriteNode): void {
  if (node.type !== "tableCell") {
    for (const child of node.children ?? []) writeCellEdgeWhitespace(child);
    return;
  }
  const only = node.children?.length === 1 ? node.children[0] : undefined;
  const children = only?.type === "paragraph" ? only.children : node.children;
  if (children !== undefined) referenceEdgeWhitespace(children);
}

/**
 * mdast-util-to-markdown's encodeInfo makes hexadecimal references beside attention runs.
 * Go writes only the planner's and the text writer's decimal references in a formula document.
 */
export function writeAttentionUnencoded(state: State): void {
  for (const type of ["strong", "emphasis"] as const) {
    const handle = state.handlers[type] as Handle & { peek?: Handle };
    state.handlers[type] = Object.assign(
      (...[node, , current, info]: Parameters<Handle>) => {
        const marker = current.options[type] ?? "*";
        const run = type === "strong" ? marker + marker : marker;
        const exit = current.enter(type);
        const tracker = current.createTracker(info);
        const before = tracker.move(run);
        const between = tracker.move(
          current.containerPhrasing(node as Parameters<State["containerPhrasing"]>[0], {
            after: marker,
            before,
            ...tracker.current(),
          })
        );
        const after = tracker.move(run);
        exit();
        return before + between + after;
      },
      { peek: handle.peek }
    );
  }
}
