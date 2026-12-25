import { createRequire } from "node:module";
import cjsDefault, * as cjsNamespace from "./cjs-entry.cjs";
import * as kindOpenNamespace from "./kind-open.js";

if (globalThis.process.env.LEGION_TEST_EXTERNAL_LOG) {
  globalThis.process
    .getBuiltinModule("node:fs")
    .appendFileSync(
      globalThis.process.env.LEGION_TEST_EXTERNAL_LOG,
      `${globalThis.JSON.stringify({ file: "esm-importer.mjs", pid: globalThis.process.pid })}\n`
    );
}

const esmRequire = createRequire(import.meta.url);

export const observed = {
  cjsDefault,
  cjsNamespaceKeys: Object.keys(cjsNamespace).sort(),
  cjsNamespaceTag: cjsNamespace.tag,
  cjsNamespaceSum: cjsNamespace.sum,
  cjsNamespaceDefaultTag: cjsNamespace.default?.tag,
  cjsNamespaceDefaultSum: cjsNamespace.default?.sum,
  kindOpenNamespaceKeys: Object.keys(kindOpenNamespace).sort(),
  importMetaResolveCjs: import.meta.resolve("./cjs-entry.cjs"),
  importMetaResolveKindOpen: import.meta.resolve("./kind-open.js"),
  esmRequireResolveCjs: esmRequire.resolve("./cjs-entry.cjs"),
  esmRequireResolveKindOpen: esmRequire.resolve("./kind-open.js"),
};
