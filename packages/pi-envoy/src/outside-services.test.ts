import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

test("a test run of the extension trades no credential of the machine it runs on, before, in or after a row", async () => {
  const hits: string[] = [];
  const broker = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      hits.push(new URL(request.url).pathname);
      return Response.json({ error: "invalid_grant" }, { status: 400 });
    },
  });
  const home = mkdtempSync(join(tmpdir(), "pi-envoy-outside-services-"));
  const token = join(home, "token");
  writeFileSync(token, "header.payload.signature\n");
  try {
    const inherited = {
      AGENT_SECRETS_URL: broker.url.origin,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: token,
      NATS_AUTH: "broker",
      ENVOY_NATS_URL: `nats://127.0.0.1:${broker.port}`,
      ENVOY_TOKEN: "inherited-envoy-token",
      DISPATCH_URL: broker.url.origin,
      DISPATCH_TOKEN: "inherited-dispatch-token",
    };
    const child = Bun.spawn([process.execPath, "test", "./test/outside-services-child.test.ts"], {
      cwd: join(import.meta.dir, ".."),
      env: {
        PATH: process.env.PATH ?? "",
        HOME: home,
        ENVOY_TEST_OUTSIDE_SERVICES_CHILD: "1",
        ENVOY_TEST_INHERITED_ENVIRONMENT: JSON.stringify(inherited),
        ...inherited,
      },
      stdout: "pipe",
      stderr: "pipe",
    });
    const [code, output] = await Promise.all([child.exited, new Response(child.stderr).text()]);

    expect(output).toContain(" 1 pass");
    expect({ code, hits }).toEqual({ code: 0, hits: [] });
  } finally {
    await broker.stop(true);
    rmSync(home, { recursive: true, force: true });
  }
}, 60_000);

test("startup ignores inherited Dispatch settings files", async () => {
  const scratch = mkdtempSync(join(tmpdir(), "pi-envoy-inherited-config-"));
  const fixture = join(scratch, "config", "legion");
  mkdirSync(fixture, { recursive: true });
  writeFileSync(
    join(fixture, "envoy.json"),
    JSON.stringify({ dispatch: { enabled: true, serverUrl: "http://inherited-config.invalid" } })
  );
  const emptyBunfig = join(scratch, "bunfig.toml");
  writeFileSync(emptyBunfig, "");
  try {
    for (const control of [true, false]) {
      const child = Bun.spawn(
        [
          process.execPath,
          ...(control ? [`--config=${emptyBunfig}`] : []),
          "test",
          "./test/outside-services-child.test.ts",
        ],
        {
          cwd: join(import.meta.dir, ".."),
          env: {
            PATH: process.env.PATH ?? "",
            HOME: scratch,
            XDG_CONFIG_HOME: join(scratch, "config"),
            DISPATCH_TEST_INHERITED_SETTINGS: control ? "read" : "ignore",
          },
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [code, output] = await Promise.all([child.exited, new Response(child.stderr).text()]);
      expect({ code, output }).toEqual({ code: 0, output: expect.stringContaining(" 1 pass") });
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}, 60_000);
