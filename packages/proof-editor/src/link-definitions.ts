import type { CompileContext, Extension, Token } from "mdast-util-from-markdown";
import { gfmAutolinkLiteralFromMarkdown } from "mdast-util-gfm-autolink-literal";
import { decodeString } from "micromark-util-decode-string";
import type { Processor } from "unified";
import { wholeLinkedImage } from "./editor/schema/linked-image.js";
import { markdownSource } from "./typed-block-drawing.js";
import { keepAddressesWhole } from "./whole-addresses.js";

type MdastNode = {
  type: string;
  value?: string;
  identifier?: string;
  url?: string;
  title?: string | null;
  alt?: string | null;
  spread?: boolean | null;
  children?: MdastNode[];
  data?: { definitionSource?: string; directiveLabel?: boolean };
  position?: { start: { offset?: number }; end: { offset?: number } };
};

const definitionSourceFromMarkdown: Extension = {
  exit: {
    definition(this: CompileContext, token: Token): undefined {
      const definition = this.stack[this.stack.length - 1] as MdastNode;
      definition.data = { ...definition.data, definitionSource: this.sliceSerialize(token) };
      this.exit(token);
    },
  },
};

type Definition = MdastNode & { type: "definition"; identifier: string; url: string };

type Reference = MdastNode & { type: "imageReference" | "linkReference"; identifier: string };

const isDefinition = (node: MdastNode): node is Definition => node.type === "definition";

const isReference = (node: MdastNode): node is Reference =>
  node.type === "imageReference" || node.type === "linkReference";

const AUTOLINKS = gfmAutolinkLiteralFromMarkdown();

const BLANK = /^[\t\n\r ]*$/;

const ENDS_IN_HARD_BREAK = /[^\t ] {2,}$/;

const HOLDS_NO_TEXT = new Set(["footnoteReference", "html", "image", "link"]);

const SPACES_A_LIST = new Set<string | undefined>(["blockquote", "footnoteDefinition", "list"]);

const SPACED_WITH_ITS_ITEM = new Set(["containerDirective", "footnoteDefinition"]);

function collectDefinitions(node: MdastNode, found: Map<string, Definition>): void {
  if (isDefinition(node) && !found.has(node.identifier)) found.set(node.identifier, node);
  for (const child of node.children ?? []) collectDefinitions(child, found);
}

function holdsText(node: MdastNode, source: string): boolean {
  return (node.children ?? []).some((child) => {
    if (HOLDS_NO_TEXT.has(child.type)) return false;
    if (child.value === undefined) return holdsText(child, source);
    if (!BLANK.test(child.value)) return true;
    const { start, end } = child.position ?? {};
    return child.type === "text" && source.slice(start?.offset, end?.offset).includes("&");
  });
}

function inlineReferences(
  node: MdastNode,
  source: string,
  definitions: ReadonlyMap<string, Definition>,
  used: Set<MdastNode>
): void {
  const { children } = node;
  if (children === undefined) return;
  for (const [index, child] of children.entries()) {
    inlineReferences(child, source, definitions, used);
    if (!isReference(child)) continue;
    const definition = definitions.get(child.identifier);
    if (definition === undefined) continue;
    const { url, title } = definition;
    if (child.type === "imageReference") {
      used.add(definition);
      children[index] = { type: "image", url, title, alt: child.alt };
    } else {
      if (holdsText(child, source) || wholeLinkedImage(child, url) !== undefined) {
        used.add(definition);
      }
      children[index] = { type: "link", url, title, children: child.children };
    }
  }
}

function withoutEdges(line: string): string {
  let end = line.length;
  while (line[end - 1] === " " || line[end - 1] === "\t") end -= 1;
  return line.slice(0, end).replace(/^[\t ]+/, "");
}

function linkAddresses(root: MdastNode): void {
  const { transforms } = AUTOLINKS;
  if (transforms === undefined) {
    throw new Error("mdast-util-gfm-autolink-literal gives no transform that links an address");
  }
  for (const transform of transforms) transform(root as Parameters<typeof transform>[0]);
}

function asParagraph(definition: Definition): MdastNode {
  const source = definition.data?.definitionSource;
  if (source === undefined)
    throw new Error("a link definition reached the tree without its source");
  const lines = source.split("\n");
  const children: MdastNode[] = [];
  let text = "";
  for (const [index, line] of lines.entries()) {
    text += decodeString(withoutEdges(line));
    const last = index === lines.length - 1;
    if (!last && !ENDS_IN_HARD_BREAK.test(line)) {
      text += "\n";
      continue;
    }
    children.push({ type: "text", value: text });
    if (!last) children.push({ type: "break" });
    text = "";
  }
  const paragraph = { type: "paragraph", children, position: definition.position };
  const root = { type: "root", children: [paragraph] };
  linkAddresses(root);
  keepAddressesWhole(root, "");
  return paragraph;
}

function holdsOnlyBreaks(node: MdastNode): boolean {
  return node.type === "break" || node.children?.every(holdsOnlyBreaks) === true;
}

function writtenBlocks(blocks: readonly MdastNode[]): MdastNode[] {
  return blocks.filter((block) => block.type !== "paragraph" || !holdsOnlyBreaks(block));
}

function standsApart(block: MdastNode, previous: MdastNode): boolean {
  if (previous.type !== "paragraph" || previous.data?.directiveLabel === true) return false;
  return (
    block.type === "paragraph" ||
    (block.type === "list" && block.children?.[0]?.children?.length === 0)
  );
}

function holdsBlocksApart(blocks: readonly MdastNode[]): boolean {
  return writtenBlocks(blocks).some(
    (block, index, written) =>
      (index > 0 && standsApart(block, written[index - 1])) ||
      (SPACED_WITH_ITS_ITEM.has(block.type) && holdsBlocksApart(block.children ?? []))
  );
}

function settleDefinitions(
  node: MdastNode,
  used: ReadonlySet<MdastNode>,
  inFootnote = false,
  followed = false
): boolean {
  const { children } = node;
  if (children === undefined) return false;
  let held = false;
  const settled = children.flatMap((child) => {
    if (!isDefinition(child)) return [child];
    held = true;
    return used.has(child) ? [] : [asParagraph(child)];
  });
  node.children = settled;
  for (const [index, child] of settled.entries()) {
    const next = settled[index + 1];
    const childHeld = settleDefinitions(
      child,
      used,
      inFootnote || node.type === "footnoteDefinition",
      node.type === "list" ? followed || next !== undefined : SPACES_A_LIST.has(next?.type)
    );
    held ||= childHeld;
  }
  if (node.type !== "listItem" || !held) return held;
  if (holdsBlocksApart(settled)) node.spread = true;
  else if (
    writtenBlocks(settled).length < Math.min(children.length, 2) &&
    !settled.some((child) => SPACED_WITH_ITS_ITEM.has(child.type)) &&
    !(inFootnote && followed)
  ) {
    node.spread = false;
  }
  return held;
}

export function remarkLinkDefinitions(this: Processor) {
  const data = this.data();
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push(definitionSourceFromMarkdown);
  return (tree: MdastNode, file: { toString(): string }): void => {
    const definitions = new Map<string, Definition>();
    collectDefinitions(tree, definitions);
    if (definitions.size === 0) return;
    const used = new Set<MdastNode>();
    inlineReferences(tree, markdownSource(file), definitions, used);
    settleDefinitions(tree, used);
  };
}
