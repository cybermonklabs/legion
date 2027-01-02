import { resolve } from "node:path";
import { parseArgs } from "node:util";

const usage =
  "usage: bun scripts/engine-answers.ts --engine <engine.js> --out <path> [<file of texts>...]";

interface TreeNode {
  readonly type: string;
  readonly content?: readonly TreeNode[];
  readonly text?: string;
}

interface Exchange {
  readonly request: string;
  readonly answer: string;
}

interface Answer {
  readonly error?: { readonly message: string };
  readonly doc?: TreeNode;
  readonly markdown?: string;
}

interface Given {
  readonly markdown: string;
  readonly pm_json?: TreeNode;
}

const FIXED_TEXT = `# The fixed text

A *first* paragraph with **bold**, \`code\` and [a link](https://example.com/a_b), and an end.

- one
- two
  - inner

1. first
2. second

| Name | Count |
| :--- | ---: |
| a | 1 |

:::callout{#b-000001 kind="note" title="A title"}
Inside the callout.
:::

\`\`\`go
fmt.Println("text")
\`\`\`

> A quote, and a note.[^1]

[^1]: The note.
`;

const { values, positionals } = parseArgs({
  options: { engine: { type: "string" }, out: { type: "string" } },
  allowPositionals: true,
});
if (values.engine === undefined || values.out === undefined) {
  console.error(usage);
  process.exit(2);
}

const scope = globalThis as unknown as {
  engineClock: () => number;
  dispatchEngine: {
    install(schemaJSON: string): void;
    ready(): boolean;
    call(requestJSON: string): string;
  };
};
scope.engineClock = () => 0;
await import(resolve(values.engine));
const engine = scope.dispatchEngine;
const schema = resolve(import.meta.dir, "../../envoy/internal/dispatch/pmdoc/schema/blocks.json");
engine.install(await Bun.file(schema).text());
await Bun.sleep(0);
if (!engine.ready()) throw new Error("the engine waits for more than its own promises");

const exchanges: Exchange[] = [];

function ask(request: Readonly<Record<string, unknown>>): Answer {
  const text = JSON.stringify(request);
  const ids = Array.from(
    { length: text.split(":::").length - 1 },
    (_, index) => `b-${String(index + 1).padStart(6, "0")}`
  );
  const json = JSON.stringify({ ...request, ids });
  const answer = JSON.parse(engine.call(json)) as Answer;
  const kept = answer.error === undefined ? answer : { error: { message: answer.error.message } };
  exchanges.push({ request: json, answer: JSON.stringify(kept) });
  return answer;
}

function exercise({ markdown, pm_json: given }: Given): void {
  const tree = ask({ op: "read", markdown }).doc ?? given;
  if (given !== undefined) ask({ op: "write", doc: given });
  if (tree === undefined) return;
  ask({ op: "write", doc: tree });
  const paragraph = tree.content?.find(
    ({ type, content }) => type === "paragraph" && content?.[0]?.text !== undefined
  );
  if (paragraph === undefined) return;
  const own = ask({ op: "write", doc: { type: "doc", content: [paragraph] } }).markdown;
  if (own === undefined) return;
  const words = "some *new* words ";
  const block = (at: number) => ({
    block: paragraph,
    markdown: own,
    changes: [{ from: at, to: at, with: words }],
  });
  ask({ op: "edit blocks", blocks: [block(1)] });
  ask({ op: "upload blocks", blocks: [block(0)] });
}

if (positionals.length === 0) {
  exercise({ markdown: FIXED_TEXT });
  const refused = exchanges.find(({ answer }) => answer.startsWith('{"error"'));
  if (refused !== undefined) {
    throw new Error(`the engine refuses the fixed text: ${refused.answer}`);
  }
}
for (const path of positionals) {
  const file = (await Bun.file(path).json()) as
    | readonly Given[]
    | { readonly cases: readonly Given[] };
  for (const given of "cases" in file ? file.cases : file) exercise(given);
}
await Bun.write(values.out, `${JSON.stringify(exchanges)}\n`);
console.log(`wrote ${exchanges.length} requests and their answers to ${values.out}`);
