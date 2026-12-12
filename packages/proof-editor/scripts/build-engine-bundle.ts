/**
 * Builds the Markdown engine's bundle, the entry `src/engine-bundle.ts` and all it imports, into
 * packages/envoy/internal/dispatch/mdengine/engine.js, which the Go server embeds and runs in V8.
 *
 * `bun scripts/build-engine-bundle.ts` writes the file (`bun run build:engine`).
 * `--out <path>` writes to a build system's output path instead.
 * A build of the same sources writes the same bytes.
 *
 * The bundle is one minified script that runs as it loads (`format: "iife"`), built for the
 * browser, whose builds of the engine's dependencies read no Node module. One dependency's
 * browser build needs a DOM: decode-named-character-reference's decodes an entity through a
 * `document.createElement` element, so its import resolves to the package's plain build, which
 * decodes through its own table.
 */

import { dirname, join } from "node:path";
import { parseArgs } from "node:util";
import type { BunPlugin } from "bun";

const usage = "usage: bun scripts/build-engine-bundle.ts [--out <path>]";

let output: string | undefined;
try {
  ({
    values: { out: output },
  } = parseArgs({
    options: { out: { type: "string" } },
    allowPositionals: false,
  }));
} catch (error) {
  console.error(`${(error as Error).message}\n${usage}`);
  process.exit(2);
}

const packageDir = join(import.meta.dir, "..");
const entry = join(packageDir, "src", "engine-bundle.ts");
const bundlePath = "packages/envoy/internal/dispatch/mdengine/engine.js";
const out = output ?? join(packageDir, "..", "..", bundlePath);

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

const result = await Bun.build({
  entrypoints: [entry],
  target: "browser",
  format: "iife",
  // Minification alone keeps Bun's development export condition, including per-character
  // tokenizer assertions and debug calls. Match the browser's production assembly.
  define: { "process.env.NODE_ENV": '"production"' },
  minify: true,
  plugins: [plainEntities],
});
const [bundle] = result.outputs;
if (!result.success || bundle === undefined || result.outputs.length !== 1) {
  for (const log of result.logs) console.error(log);
  console.error(`the engine bundle did not build into one file (${result.outputs.length} outputs)`);
  process.exit(1);
}
const bytes = new Uint8Array(await bundle.arrayBuffer());

await Bun.write(out, bytes);
console.log(`wrote ${out} (${bytes.length} bytes)`);
