import type { CompileContext, Extension, Token } from "mdast-util-from-markdown";
import { gfmAutolinkLiteralFromMarkdown } from "mdast-util-gfm-autolink-literal";
import { decodeString } from "micromark-util-decode-string";
import type { Processor } from "unified";
import { wholeLinkedImage } from "./editor/schema/linked-image.js";
import { settleItemSpacing } from "./item-spacing.js";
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

const holdsDefinition = (node: MdastNode): boolean =>
  isDefinition(node) || node.children?.some(holdsDefinition) === true;

function dropDefinitions(node: MdastNode, used: ReadonlySet<MdastNode>): void {
  if (node.children === undefined) return;
  node.children = node.children.flatMap((child) => {
    if (!isDefinition(child)) return [child];
    return used.has(child) ? [] : [asParagraph(child)];
  });
  for (const child of node.children) dropDefinitions(child, used);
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
    const spaced = (tree.children ?? []).filter(holdsDefinition);
    dropDefinitions(tree, used);
    for (const block of spaced) settleItemSpacing(block, (text) => this.parse(text));
  };
}
