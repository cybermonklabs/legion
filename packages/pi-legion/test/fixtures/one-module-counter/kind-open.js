globalThis.__oneModuleKindOpenCount = (globalThis.__oneModuleKindOpenCount || 0) + 1;

if (globalThis.process.env.LEGION_TEST_EXTERNAL_LOG) {
  globalThis.process
    .getBuiltinModule("node:fs")
    .appendFileSync(
      globalThis.process.env.LEGION_TEST_EXTERNAL_LOG,
      `${globalThis.JSON.stringify({ file: "kind-open.js", pid: globalThis.process.pid })}\n`
    );
}
