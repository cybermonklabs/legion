import remarkParse from "remark-parse";
import { type PluggableList, unified } from "unified";
import { remarkHtmlBlockParagraphs } from "../src/html-blocks";
import { applyParseRemarkPlugins } from "../src/remark-plugins";

/** One block of a Markdown tree, or one HTML node inside a paragraph or a heading. */
export interface MarkdownBlock {
  /** Index path among each container's blocks; an HTML node inside a paragraph or a heading adds
   *  `~` and its index among that block's children. */
  path: string;
  /** The type of each node holding this one, from the root's first child down: `containerDirective:`
   *  and its name for a typed block, so `holders.at(-1)` is the node's holder. */
  holders: string[];
  type: string;
  /** For an `html` node: whether it is a block of HTML (flow), not HTML inside a line. */
  flow?: boolean;
  /** An `html` or `code` node's value, or a paragraph's or a heading's text with each HTML node's
   *  value and each other inline node as `<type>`. */
  text?: string;
}

interface MdastNode {
  type: string;
  name?: string;
  value?: string;
  children?: MdastNode[];
}

/** The nodes whose children are blocks. */
const CONTAINERS: Record<string, true> = {
  root: true,
  blockquote: true,
  list: true,
  listItem: true,
  footnoteDefinition: true,
  containerDirective: true,
};

/**
 * The parse list's plugins before the step that draws each block of HTML as a paragraph holding
 * one HTML node (`remarkHtmlBlockParagraphs`), with the options of the live editor's parse: after
 * that step a block of HTML and HTML inside a line both read as a paragraph holding one `html`
 * node, so only the tree before it tells them apart.
 */
function blockParser(): (markdown: string) => MdastNode {
  const steps: PluggableList = [];
  applyParseRemarkPlugins(
    { use: (plugins: PluggableList) => steps.push(...plugins) },
    { rawHtml: "refuse", softBreaks: "space", typedBlocks: { mode: "none" } }
  );
  const drawAt = steps.findIndex(
    (step) => Array.isArray(step) && step[0] === remarkHtmlBlockParagraphs
  );
  if (drawAt < 0) throw new Error("the parse list has no remarkHtmlBlockParagraphs step");
  const processor = unified().use(remarkParse).use(steps.slice(0, drawAt));
  // The file is the markdown itself, since `remarkKeepAddressesWhole` reads a link's opener there.
  return (markdown) => processor.runSync(processor.parse(markdown), markdown) as MdastNode;
}

let parseBlocks: ((markdown: string) => MdastNode) | undefined;

function holderName(node: MdastNode): string {
  return node.type === "containerDirective" ? `containerDirective:${node.name}` : node.type;
}

function inlineText(children: MdastNode[] | undefined): string {
  return (children ?? [])
    .map((child) =>
      child.type === "text" || child.type === "html" ? (child.value ?? "") : `<${child.type}>`
    )
    .join("");
}

/**
 * The browser editor's block-level reading of `markdown`: every block of its Markdown tree, and
 * every HTML node inside a paragraph or a heading, in document order, as the editor's parse holds
 * them before it draws each block of HTML as a paragraph (`blockParser`). A table is read as
 * one block.
 */
export function readMarkdownBlocks(markdown: string): MarkdownBlock[] {
  parseBlocks ??= blockParser();
  const tree = parseBlocks(markdown);
  const blocks: MarkdownBlock[] = [];
  const walk = (container: MdastNode, path: string, holders: string[]) => {
    for (const [index, node] of (container.children ?? []).entries()) {
      const at = path === "" ? String(index) : `${path}.${index}`;
      const block: MarkdownBlock = { path: at, holders, type: node.type };
      blocks.push(block);
      if (node.type === "html" || node.type === "code") {
        if (node.type === "html") block.flow = true;
        block.text = node.value ?? "";
      } else if (node.type === "paragraph" || node.type === "heading") {
        block.text = inlineText(node.children);
        for (const [inline, child] of (node.children ?? []).entries()) {
          if (child.type !== "html") continue;
          blocks.push({
            path: `${at}~${inline}`,
            holders: [...holders, node.type],
            type: "html",
            flow: false,
            text: child.value ?? "",
          });
        }
      } else if (CONTAINERS[node.type]) {
        walk(node, at, [...holders, holderName(node)]);
      }
    }
  };
  walk(tree, "", []);
  return blocks;
}
