import { directiveFromMarkdown } from "mdast-util-directive";
import remarkFrontmatter from "remark-frontmatter";
import remarkParse from "remark-parse";
import { type Processor, unified } from "unified";
import { boundBlockNesting } from "./block-nesting.js";
import { directiveContainerSyntax } from "./directive-container.js";
import { typedBlocksToMarkdown } from "./typed-block-fence.js";

boundBlockNesting();

export function remarkContainerDirectives(this: Processor): void {
  const data = this.data();
  if (!data.micromarkExtensions) data.micromarkExtensions = [];
  data.micromarkExtensions.push(directiveContainerSyntax);
  if (!data.fromMarkdownExtensions) data.fromMarkdownExtensions = [];
  data.fromMarkdownExtensions.push(directiveFromMarkdown());
  if (!data.toMarkdownExtensions) data.toMarkdownExtensions = [];
  data.toMarkdownExtensions.push(typedBlocksToMarkdown());
}

export function hasContainerDirective(markdown: string, name: string): boolean {
  const root = unified()
    .use(remarkParse)
    .use(remarkFrontmatter, ["yaml"])
    .use(remarkContainerDirectives)
    .parse(markdown);
  const pending = [...root.children];
  for (let node = pending.pop(); node !== undefined; node = pending.pop()) {
    if (node.type === "containerDirective" && node.name === name) return true;
    if ("children" in node) {
      for (const child of node.children) pending.push(child);
    }
  }
  return false;
}
