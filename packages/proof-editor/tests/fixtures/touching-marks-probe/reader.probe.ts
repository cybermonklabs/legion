// The engine reader's half of the touching-marks probe (docs/touching-marks-probe.md).
// `scripts/touching-marks-probe/run.sh readers` copies it into a scratch copy as
// packages/proof-editor/tests/touching-marks-probe/runner/reader.test.ts, three directories
// below the package as here, so its imports resolve in both places, and runs from
// <copy>/packages/proof-editor:
//   PROBE_IN=<markdowns.json> PROBE_OUT=<out.json> [PROBE_FROM=0] [PROBE_TO=50000] \
//     bun test tests/touching-marks-probe/runner/reader.test.ts
// Its name does not end in .test.ts here, so no test run of this package picks it up.
// PROBE_IN is a JSON array of Markdown strings (null where a writer wrote none); the output is the
// engine's parse of each of $PROBE_IN[FROM, TO) as a ProseMirror document's JSON, null, or {err}.
import { test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { createHeadlessProof } from "../../../src/lib-headless.js";
import { serverBlockSchema } from "../../../tests/block-schema-fixture";

const IN = process.env.PROBE_IN;
const OUT = process.env.PROBE_OUT;
const FROM = Number(process.env.PROBE_FROM ?? 0);
const TO = Number(process.env.PROBE_TO ?? 1e9);

test("reader", async () => {
  if (IN === undefined || OUT === undefined) throw new Error("set PROBE_IN and PROBE_OUT");
  const mds: (string | null)[] = JSON.parse(readFileSync(IN, "utf8"));
  const engine = await createHeadlessProof({ blockSchema: serverBlockSchema });
  const out = mds.slice(FROM, TO).map((md) => {
    if (md === null) return null;
    try {
      return engine.parseMarkdown(md).toJSON();
    } catch (error) {
      return { err: String(error) };
    }
  });
  writeFileSync(OUT, JSON.stringify(out));
}, 600000);
