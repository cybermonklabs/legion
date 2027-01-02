import { dirname, join } from "node:path";
import { parseArgs } from "node:util";
import type { BunPlugin } from "bun";

const plainEntities: BunPlugin = {
  name: "plain-named-character-references",
  setup(build) {
    build.onResolve({ filter: /^decode-named-character-reference$/ }, (args) => ({
      path: join(
        dirname(Bun.resolveSync("decode-named-character-reference", dirname(args.importer))),
        "index.js"
      ),
    }));
  },
};

export async function buildEngineBundle(): Promise<string> {
  const { logs, outputs, success } = await Bun.build({
    entrypoints: [join(import.meta.dir, "..", "src", "engine-bundle.ts")],
    target: "browser",
    format: "iife",
    define: { "process.env.NODE_ENV": '"production"' },
    minify: process.env.ENGINE_NAMES ? { whitespace: true, syntax: true } : true,
    plugins: [plainEntities],
  });
  const [bundle] = outputs;
  if (!success || bundle === undefined || outputs.length !== 1) {
    throw new AggregateError(logs, `the engine bundle built into ${outputs.length} files, not one`);
  }
  return bundle.text();
}

if (import.meta.main) {
  const { out } = parseArgs({ options: { out: { type: "string" } } }).values;
  if (out === undefined) {
    console.error("usage: bun scripts/build-engine-bundle.ts --out <path>");
    process.exit(2);
  }
  const bytes = await Bun.write(out, await buildEngineBundle());
  console.log(`wrote ${out} (${bytes} bytes)`);
}
