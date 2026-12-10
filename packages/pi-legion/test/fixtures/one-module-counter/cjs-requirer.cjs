"use strict";

const cjsEntry = require("./cjs-entry.cjs");
const kindOpen = require("./kind-open.js");

if (globalThis.process.env.LEGION_TEST_EXTERNAL_LOG) {
  globalThis.process
    .getBuiltinModule("node:fs")
    .appendFileSync(
      globalThis.process.env.LEGION_TEST_EXTERNAL_LOG,
      `${globalThis.JSON.stringify({ file: "cjs-requirer.cjs", pid: globalThis.process.pid })}\n`
    );
}

const resolvedCjsEntry = require.resolve("./cjs-entry.cjs");
const resolvedCjsLeaf = require.resolve("./cjs-leaf.cjs");
const resolvedKindOpen = require.resolve("./kind-open.js");

module.exports = {
  cjsEntry,
  kindOpenKeys: Object.keys(kindOpen).sort(),
  resolvedCjsEntry,
  resolvedCjsLeaf,
  resolvedKindOpen,
  inRequireCache: {
    cjsEntry: Boolean(require.cache[resolvedCjsEntry]),
    cjsLeaf: Boolean(require.cache[resolvedCjsLeaf]),
    kindOpen: Boolean(require.cache[resolvedKindOpen]),
  },
};
