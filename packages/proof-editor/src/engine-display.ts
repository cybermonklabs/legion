import remarkParse from "remark-parse";
import { unified } from "unified";
import type { BlockSchema } from "./block-schema.js";
import { createHeadlessProof } from "./lib-headless.js";
import { applyParseRemarkPlugins } from "./remark-plugins.js";

interface TreeNode {
  readonly type: string;
  readonly children?: readonly TreeNode[];
  readonly position?: { readonly start: { offset?: number }; readonly end: { offset?: number } };
}

interface Texts {
  readonly texts: readonly { readonly markdown: string }[];
}

export async function displayOps(blockSchema: BlockSchema) {
  let minted = 0;
  const blockId = () => `b${++minted}`;
  const editor = await createHeadlessProof({ blockSchema, blockId, readOnly: true });
  const syntax = applyParseRemarkPlugins(unified().use(remarkParse), {
    rawHtml: "refuse",
    softBreaks: "space",
    typedBlocks: { mode: "none" },
  });
  const ranges = (tree: TreeNode) => {
    const lists: Record<string, number[]> = {};
    const walk = (node: TreeNode) => {
      lists[node.type] ??= [];
      lists[node.type]?.push(node.position?.start.offset ?? 0, node.position?.end.offset ?? 0);
      node.children?.forEach(walk);
    };
    walk(tree);
    return lists;
  };
  return {
    "display-trees": ({ texts }: Texts) => ({
      trees: texts.map(({ markdown }) => JSON.stringify(editor.parseMarkdown(markdown).toJSON())),
    }),
    "display-outlines": ({ texts }: Texts) => ({
      outlines: texts.map(({ markdown }) => ranges(syntax.parse(markdown) as TreeNode)),
    }),
  };
}
