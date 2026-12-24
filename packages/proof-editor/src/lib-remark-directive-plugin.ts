import { directiveFromMarkdown, directiveToMarkdown } from "mdast-util-directive";
import type { Processor } from "unified";
import { boundBlockNesting } from "./block-nesting.js";
import { directiveContainerSyntax } from "./directive-container.js";

boundBlockNesting();

export function remarkContainerDirectives(this: Processor): void {
  const data = this.data();
  if (!data.micromarkExtensions) data.micromarkExtensions = [];
  data.micromarkExtensions.push(directiveContainerSyntax);
  if (!data.fromMarkdownExtensions) data.fromMarkdownExtensions = [];
  data.fromMarkdownExtensions.push(directiveFromMarkdown());
  if (!data.toMarkdownExtensions) data.toMarkdownExtensions = [];
  data.toMarkdownExtensions.push(directiveToMarkdown());
}
