import type { MdastNode } from "./typed-block-drawing.js";

const OPENER = "<!--";

const DASHES = "--";

function dropFromEnd(kept: string[], count: number): void {
  let left = count;
  while (left > 0 && kept.length > 0) {
    const piece = kept[kept.length - 1];
    if (piece.length > left) {
      kept[kept.length - 1] = piece.slice(0, piece.length - left);
      return;
    }
    kept.pop();
    left -= piece.length;
  }
}

function afterTheCloser(value: string, at: number): number {
  if (value[at] === ">") return at + 1;
  if (value[at] === "-" && value[at + 1] === ">") return at + 2;
  for (
    let dashes = value.indexOf(DASHES, at);
    dashes >= 0;
    dashes = value.indexOf(DASHES, dashes + 1)
  ) {
    if (value[dashes + 2] === ">") return dashes + 3;
    if (value[dashes + 2] === "!" && value[dashes + 3] === ">") return dashes + 4;
  }
  return -1;
}

export function withoutComments(value: string): string {
  if (!value.includes(OPENER)) return value;
  const kept: string[] = [];
  let from = 0;
  let at = 0;
  const before = (back: number): string => {
    let left = back;
    if (left < at - from) return value[at - 1 - left];
    left -= at - from;
    for (let piece = kept.length - 1; piece >= 0; piece -= 1) {
      const text = kept[piece];
      if (left < text.length) return text[text.length - 1 - left];
      left -= text.length;
    }
    return "";
  };
  const straddling = (): number => {
    for (let taken = OPENER.length - 1; taken > 0; taken -= 1) {
      let spelled = true;
      for (let index = 0; index < OPENER.length && spelled; index += 1) {
        spelled =
          index < taken
            ? before(taken - 1 - index) === OPENER[index]
            : value[at + index - taken] === OPENER[index];
      }
      if (spelled) return taken;
    }
    return 0;
  };
  for (;;) {
    const taken = straddling();
    if (taken === 0) {
      const opener = value.indexOf(OPENER, at);
      if (opener < 0) break;
      at = opener;
    }
    if (at > from) kept.push(value.slice(from, at));
    dropFromEnd(kept, taken);
    at += OPENER.length - taken;
    const closed = afterTheCloser(value, at);
    if (closed < 0) return kept.join("");
    at = closed;
    from = at;
  }
  if (value.length > from) kept.push(value.slice(from));
  return kept.join("");
}

function rewrite(node: MdastNode, keepComments: boolean): void {
  const children = node.children;
  if (children === undefined) return;
  let kept: MdastNode[] | undefined;
  for (const [index, child] of children.entries()) {
    if (child.type !== "html") {
      rewrite(child, keepComments);
      kept?.push(child);
      continue;
    }
    const value = child.value ?? "";
    const shown = (keepComments ? value : withoutComments(value)).trim();
    if (shown === "") {
      kept ??= children.slice(0, index);
      continue;
    }
    if (shown !== value) {
      child.value = shown;
    }
    kept?.push(child);
  }
  if (kept !== undefined) {
    node.children = kept;
  }
}

export function remarkRawHtmlAsText(keepComments = false) {
  return (tree: MdastNode) => {
    rewrite(tree, keepComments);
  };
}
