// Read each Markdown of a shapes file with the browser editor's headless engine, as gen/gen.ts
// reads a corpus file, and print its outcome: the error it throws, or its document's outline in
// the form zz_shapes_probe_test.go prints Go's. Run it from pmdoc's gen directory, whose
// dependencies resolve @legion/proof-editor. Where that directory has engine.ts (#8766), the
// engine comes from its createEngine, as gen.ts takes it there; else from setBlockIdGenerator and
// createHeadlessProof, as the baseline's gen.ts takes it.
// Usage: bun engine-shapes-probe.ts <shapes.json>
import { existsSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { Window } from "happy-dom";

interface PMNode {
  type: string;
  text?: string;
  content?: PMNode[];
}

interface Engine {
  parseMarkdown(markdown: string): { toJSON(): unknown };
}

Object.assign(globalThis, { document: new Window().document });
const shapes: { name: string; markdown: string }[] = JSON.parse(readFileSync(process.argv[2] ?? "", "utf8"));
const local = join(import.meta.dir, "engine.ts");

// The imports are dynamic because each tree lacks one of the two: the baseline has no
// gen/engine.ts, and #8766's @legion/proof-editor exports no setBlockIdGenerator.
async function engineFor(blockId: () => string): Promise<Engine> {
  if (existsSync(local)) {
    const { createEngine } = await import(local);
    return createEngine(false, blockId);
  }
  const { setBlockIdGenerator } = await import("@legion/proof-editor");
  const { createHeadlessProof } = await import("@legion/proof-editor/headless");
  const blockSchema = JSON.parse(readFileSync(join(import.meta.dir, "..", "schema", "blocks.json"), "utf8"));
  setBlockIdGenerator(blockId);
  return createHeadlessProof({ blockSchema });
}

function outline(node: PMNode): string {
  if (node.type === "text") return JSON.stringify(node.text ?? "");
  const children = node.content ?? [];
  return children.length === 0 ? node.type : `${node.type}(${children.map(outline).join(" ")})`;
}

for (const shape of shapes) {
  let block = 0;
  const engine = await engineFor(() => `b-${String(++block).padStart(6, "0")}`);
  try {
    console.log(`${shape.name}\tread\t${outline(engine.parseMarkdown(shape.markdown).toJSON() as PMNode)}`);
  } catch (error) {
    console.log(`${shape.name}\trefused\t${error instanceof Error ? error.message : String(error)}`);
  }
}
