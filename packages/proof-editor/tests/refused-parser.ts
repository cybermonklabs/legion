import type { Schema } from "@milkdown/prose/model";

type MarkdownParse = { runner: (...args: never[]) => void };

/** Runs `run` while `schema`'s text runner throws on a text node holding exactly `text`, and
 *  answers how many times it threw, so a row sees its parse reach the runner rather than an earlier
 *  clipboard or editor guard. The parser has opened the document and its paragraph by then, so the
 *  throw leaves its stack open. Milkdown reads the schema's spec at each node, with a parser it has
 *  already built too; replacing the spec's own `parseMarkdown` keeps every other schema's parse,
 *  and every parse after `run`, on the runner it had. */
export async function refusalsWhileTextRefused(
  schema: Schema,
  text: string,
  run: () => unknown
): Promise<number> {
  const spec = schema.nodes.text.spec as { parseMarkdown: MarkdownParse };
  const parse = spec.parseMarkdown;
  let refusals = 0;
  spec.parseMarkdown = {
    ...parse,
    runner: (...args: never[]) => {
      const node: unknown = args[1];
      if (typeof node === "object" && node !== null && "value" in node && node.value === text) {
        refusals += 1;
        throw new Error("The host refused a text runner.");
      }
      return parse.runner(...args);
    },
  };
  try {
    await run();
  } finally {
    spec.parseMarkdown = parse;
  }
  return refusals;
}
