import { referenceSpans } from "@legion/contracts/reference-spans";
import { markdownSource } from "./typed-block-drawing";

type MdastNode = {
  type: string;
  value?: string;
  children?: MdastNode[];
  position?: { start: { offset?: number } };
};

function literalText(node: MdastNode, source: string): string | undefined {
  if (node.type !== "link" || node.children?.length !== 1) return undefined;
  const [text] = node.children;
  if (text.type !== "text" || text.value === undefined) return undefined;
  const start = node.position?.start.offset;
  if (start === undefined) return text.position === undefined ? text.value : undefined;
  const opener = source.charAt(start);
  return opener === "<" || opener === "[" ? undefined : text.value;
}

function unlinkInRun(children: MdastNode[], from: number, shown: string[]): void {
  const spans = referenceSpans(shown.join(""), "dispatch://");
  let span = 0;
  let start = 0;
  for (let index = 0; index < shown.length; index += 1) {
    const child = children[from + index];
    if (child.type !== "text") {
      while (span < spans.length && spans[span].start + spans[span].value.length <= start) {
        span += 1;
      }
      if (span === spans.length) return;
      if (spans[span].start <= start) {
        const text: MdastNode = { type: "text", value: shown[index] };
        if (child.position !== undefined) text.position = child.position;
        children[from + index] = text;
      }
    }
    start += shown[index].length;
  }
}

function keepWhole(node: MdastNode, source: string, shown: string[]): void {
  const children = node.children;
  if (children === undefined) return;
  for (let from = 0; from < children.length; from += shown.length + 1) {
    shown.length = 0;
    let links = false;
    for (let index = from; index < children.length; index += 1) {
      const child = children[index];
      const text = child.type === "text" ? child.value : literalText(child, source);
      if (text === undefined) break;
      links ||= child.type !== "text";
      shown.push(text);
    }
    if (links) unlinkInRun(children, from, shown);
  }
  for (const child of children) keepWhole(child, source, shown);
}

export function keepAddressesWhole(tree: MdastNode, source: string): void {
  keepWhole(tree, source, []);
}

export function remarkKeepAddressesWhole() {
  return (tree: MdastNode, file: { value?: unknown; toString(): string }) => {
    if (typeof file.value !== "string") {
      if ((tree.children?.length ?? 0) > 0) {
        throw new Error(
          "remarkKeepAddressesWhole: the file holds no markdown, so no link's opener can be read; run the processor with the markdown as its file"
        );
      }
      return;
    }
    keepAddressesWhole(tree, markdownSource(file));
  };
}
