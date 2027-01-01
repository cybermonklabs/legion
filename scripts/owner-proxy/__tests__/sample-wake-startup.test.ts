import { expect, test } from "bun:test";

const launcher = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .href;
const hooks = new URL("../../../skills/owner-proxy/scripts/lib/wake-hooks.ts", import.meta.url)
  .href;

test("the owner proxy launcher registers the wake sampler once", async () => {
  const program = `
    const { wakeHooks } = await import(${JSON.stringify(hooks)});
    const existing = new Set(wakeHooks);
    await import(${JSON.stringify(launcher)});
    process.exitCode = 0;
    console.log(JSON.stringify(wakeHooks.filter(hook => !existing.has(hook) && hook.beforeWork).length));
  `;
  const child = Bun.spawn([process.execPath, "-e", program], { stdout: "pipe", stderr: "pipe" });
  const [status, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  expect(status, stderr).toBe(0);
  expect(stdout.trimEnd().split("\n").at(-1)).toBe("1");
});
