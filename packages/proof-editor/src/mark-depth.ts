import type { CompileContext, Extension } from "mdast-util-from-markdown";
import type { Processor } from "unified";
import { engineReader } from "./engine-reader.js";

const MARKS: ReadonlySet<string> = new Set([
  "delete",
  "emphasis",
  "image",
  "inlineCode",
  "link",
  "strong",
]);

let deepest = 0;

function measure(this: CompileContext): undefined {
  const open = this.stack.filter(({ type }) => MARKS.has(type)).length;
  deepest = Math.max(deepest, open);
  return undefined;
}

const markDepth: Extension = {
  enter: {
    codeTextSequence: measure,
    emphasisText: measure,
    labelText: measure,
    strikethroughText: measure,
    strongText: measure,
  },
};

function remarkMarkDepth(this: Processor): void {
  const data = this.data();
  data.fromMarkdownExtensions ??= [];
  data.fromMarkdownExtensions.push(markDepth);
}

const MEASURING = engineReader().use(remarkMarkDepth);

export function deepestMarks(markdown: string): number {
  deepest = 0;
  MEASURING.parse(markdown);
  return deepest;
}
