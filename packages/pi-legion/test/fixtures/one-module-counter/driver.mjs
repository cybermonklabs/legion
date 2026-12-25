import { createRequire } from "node:module";

if (globalThis.process.env.LEGION_TEST_EXTERNAL_LOG) {
  globalThis.process
    .getBuiltinModule("node:fs")
    .appendFileSync(
      globalThis.process.env.LEGION_TEST_EXTERNAL_LOG,
      `${globalThis.JSON.stringify({ file: "driver.mjs", pid: globalThis.process.pid })}\n`
    );
}

const order = process.argv[2] ?? "esm-first";
const req = createRequire(import.meta.url);

let esmObserved;
let cjsObserved;
if (order === "cjs-first") {
  cjsObserved = req("./cjs-requirer.cjs");
  esmObserved = (await import("./esm-importer.mjs")).observed;
} else {
  esmObserved = (await import("./esm-importer.mjs")).observed;
  cjsObserved = req("./cjs-requirer.cjs");
}

process.stdout.write(
  `${JSON.stringify({
    pid: process.pid,
    order,
    esm: esmObserved,
    cjs: cjsObserved,
    kindOpenRuns: globalThis.__oneModuleKindOpenCount ?? 0,
  })}\n`
);
