"use strict";

const leaf = require("./cjs-leaf.cjs");

if (globalThis.process.env.LEGION_TEST_EXTERNAL_LOG) {
  globalThis.process
    .getBuiltinModule("node:fs")
    .appendFileSync(
      globalThis.process.env.LEGION_TEST_EXTERNAL_LOG,
      `${globalThis.JSON.stringify({ file: "cjs-entry.cjs", pid: globalThis.process.pid })}\n`
    );
}

module.exports = {
  tag: "cjs-entry",
  sum: leaf.value + 1,
  leaf,
};
