import { expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const lifecycle = new URL("../../../skills/owner-proxy/scripts/lib/lifecycle.ts", import.meta.url).href;
const parent = "00000000-0000-0000-0000-000000000001";
const worker = "00000000-0000-0000-0000-000000000002";
const invoke = `
const [module, config, action] = process.argv.slice(-3);
const { runStart, runStatus, stopForConfigError } = await import(module);
if (action === "start") console.log(JSON.stringify(await runStart([], config)));
if (action === "status") console.log(JSON.stringify(await runStatus([], config)));
if (action === "bad-config") {
  const { loadConfig } = await import(new URL("config.ts", module).href);
  try {
    loadConfig(config);
    throw new Error("The invalid fixture unexpectedly loaded");
  } catch (error) {
    console.log(JSON.stringify(await stopForConfigError(config, error)));
  }
}
`;

test("a malformed config stops across processes and restoring the YAML requires another start", () => {
  const directory = mkdtempSync(join(tmpdir(), "proxy-lifecycle-"));
  const configPath = join(directory, "owner-proxy.yaml");
  const ledger = join(directory, "ledger.md");
  const config = JSON.stringify({
    owner: { email: "owner@example.com", github: "example-owner" },
    model: "example-model",
    ledger,
    report_to: "dispatch://ALERTS-91",
    kinds: { approvals: "off", questions: "off", code_owner_reviews: "off", deployments: "off" },
  });
  try {
    for (const tool of ["dispatch", "envoy"]) {
      writeFileSync(join(directory, tool), `#!/bin/sh\nprintf '%s\\n' "$@" >> "$PROXY_FIXTURE_${tool}"\ncat >> "$PROXY_FIXTURE_${tool}"\n`, { mode: 0o700 });
    }
    function call(action: string, session: string = parent) {
      const result = Bun.spawnSync([process.execPath, "-e", invoke, lifecycle, configPath, action], {
        env: {
          ...process.env, OMP_SESSION_ID: session, PATH: `${directory}:${process.env.PATH}`,
          PROXY_FIXTURE_dispatch: join(directory, "dispatch.log"), PROXY_FIXTURE_envoy: join(directory, "envoy.log"),
        },
      });
      if (result.exitCode !== 0) throw new Error(result.stderr.toString());
      return JSON.parse(result.stdout.toString());
    }
    writeFileSync(configPath, config);
    expect(call("start")).toMatchObject({ role: "owner-proxy-example-owner", grants: [] });
    writeFileSync(configPath, "owner: [\n");
    expect(call("bad-config", worker)).toMatchObject({ stopped: true, reason: expect.stringContaining("invalid YAML") });
    expect(call("bad-config", worker)).toMatchObject({ stopped: true });
    const comment = readFileSync(join(directory, "dispatch.log"), "utf8");
    const message = readFileSync(join(directory, "envoy.log"), "utf8");
    expect(comment.match(/^comment$/gm)).toEqual(["comment"]);
    expect(comment).toContain("dispatch://ALERTS-91");
    expect(message).toContain(parent);
    expect(message).not.toContain(worker);
    writeFileSync(configPath, config);
    expect(call("status")).toMatchObject({ active: false, stopped: true, draining: false });
    expect(call("start")).toMatchObject({ role: "owner-proxy-example-owner" });
    expect(call("status")).toMatchObject({ active: true, stopped: false });
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});
