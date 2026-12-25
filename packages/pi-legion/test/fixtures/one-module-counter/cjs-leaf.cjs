"use strict";

if (globalThis.process.env.LEGION_TEST_EXTERNAL_LOG) {
  globalThis.process
    .getBuiltinModule("node:fs")
    .appendFileSync(
      globalThis.process.env.LEGION_TEST_EXTERNAL_LOG,
      `${globalThis.JSON.stringify({ file: "cjs-leaf.cjs", pid: globalThis.process.pid })}\n`
    );
}

module.exports = {
  tag: "cjs-leaf",
  value: 41,
};
