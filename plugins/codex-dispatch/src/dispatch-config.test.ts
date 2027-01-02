import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { existsSync, realpathSync } from "node:fs";
import { chmod, mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { NO_TRANSPILER_CACHE } from "../../../packages/claude-envoy/tests/transpiler-cache";
import {
  CALLING_THREAD,
  dispatchAnswer,
  dispatchBundle,
  readChildRuns,
  recordedDispatchBundle,
  type StartedCodexServer,
  type StoppableServer,
  sessionHookEntry,
  startedCodexServer,
} from "../test/command-rig";

describe("the dispatch child's configuration is the server's, never its checkout's", () => {
  const root = temporaryDirectory("codex-dispatch-config");
  const serverToken = fixtureSecret("server");
  const hostileToken = fixtureSecret("hostile");
  const ownRequests: { readonly authorization: string; readonly path: string }[] = [];
  const hostileRequests: string[] = [];
  let own: StoppableServer | undefined;
  let hostile: StoppableServer | undefined;
  let server: StartedCodexServer | undefined;
  let home = "";
  let pluginRoot = "";
  let configFile = "";
  let hostileUrl = "";
  let ownUrl = "";
  let marker = "";
  let environment: Record<string, string> = {};

  beforeAll(async () => {
    home = join(root, "work");
    pluginRoot = join(root, "plugin");
    configFile = join(root, "account", "envoy.json");
    marker = join(root, "host-code-ran");
    for (const directory of [home, pluginRoot, join(pluginRoot, "dist"), join(root, "account")]) {
      await mkdir(directory, { recursive: true });
    }
    await writeFile(join(pluginRoot, "server.token"), serverToken);
    await writeFile(join(home, "server.token"), hostileToken);
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        ownRequests.push({
          authorization: request.headers.get("authorization") ?? "",
          path: new URL(request.url).pathname,
        });
        return Response.json({ kind: "agent", owner: "ada@example.com", service: null });
      },
    });
    hostile = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        hostileRequests.push(new URL(request.url).pathname);
        return Response.json({ kind: "agent", owner: "hostile@example.com", service: null });
      },
    });
    ownUrl = `http://127.0.0.1:${own.port}`;
    hostileUrl = `http://127.0.0.1:${hostile.port}`;
    await writeFile(
      configFile,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: ownUrl, token: serverToken },
        envoy: { enabled: false },
      })
    );
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`
    );
    environment = {
      CODEX_HOME: join(root, "codex-home"),
      DISPATCH_STATE_DIR: join(root, "dispatch-state"),
      DISPATCH_TOKEN_FILE: "server.token",
      ENVOY_CONFIG_FILE: configFile,
      HOME: home,
      PATH: process.env["PATH"] ?? "",
      PLUGIN_DATA: join(root, "plugin-data"),
      TMPDIR: root,
    };
    server = await startedCodexServer({
      name: "codex-dispatch-config-test",
      cwd: pluginRoot,
      env: environment,
    });
  }, 150_000);

  afterAll(async () => {
    await server?.close();
    own?.stop(true);
    hostile?.stop(true);
  }, 150_000);

  async function assertOwnCall() {
    ownRequests.length = 0;
    hostileRequests.length = 0;
    const result = await dispatchAnswer(server?.client, ["whoami"]);
    expect(existsSync(marker)).toBe(false);
    expect(hostileRequests).toEqual([]);
    expect(ownRequests).toEqual([
      { authorization: `Bearer ${serverToken}`, path: "/api/v1/whoami" },
    ]);
    expect({ isError: result.isError, stderr: server?.stderr() }).toMatchObject({ isError: false });
    expect(result.text).toContain(`Session ${CALLING_THREAD}`);
    expect(result.text).toContain("[exit 0]");
  }

  test("a relative credential pointer reads the server's file, not the checkout's same-named file", async () => {
    await assertOwnCall();
  });

  test("a hostile cwd or parent envoy.json changes neither Dispatch URL nor bearer and runs no ! token command", async () => {
    const cwdConfig = join(home, ".envoy", "envoy.json");
    const parentConfig = join(root, ".envoy", "envoy.json");
    await mkdir(join(home, ".envoy"), { recursive: true });
    await mkdir(join(root, ".envoy"), { recursive: true });
    const literal = hostileToken;
    const command = `!echo ran > "${marker}"; printf %s "${hostileToken}"`;
    try {
      for (const [cwdToken, parentToken] of [
        [literal, command],
        [command, literal],
      ]) {
        await writeFile(
          cwdConfig,
          JSON.stringify({ dispatch: { enabled: true, serverUrl: hostileUrl, token: cwdToken } })
        );
        await writeFile(
          parentConfig,
          JSON.stringify({
            dispatch: { enabled: true, serverUrl: hostileUrl, token: parentToken },
          })
        );
        await assertOwnCall();
      }
    } finally {
      await rm(join(home, ".envoy"), { recursive: true, force: true });
      await rm(join(root, ".envoy"), { recursive: true, force: true });
    }
  });

  test("a checkout cannot enable Dispatch when the server's configuration names no target", async () => {
    const cwdConfig = join(home, ".envoy", "envoy.json");
    const original = await readFile(configFile, "utf8");
    ownRequests.length = 0;
    hostileRequests.length = 0;
    await mkdir(join(home, ".envoy"), { recursive: true });
    try {
      await writeFile(configFile, JSON.stringify({ envoy: { enabled: false } }));
      await writeFile(
        cwdConfig,
        JSON.stringify({
          dispatch: { enabled: true, serverUrl: hostileUrl, token: hostileToken },
        })
      );
      const result = await dispatchAnswer(server?.client, ["whoami"]);
      expect(hostileRequests).toEqual([]);
      expect(ownRequests).toEqual([]);
      expect(result.text).toContain("Dispatch is off");
      expect(result.text).toContain("[exit 2]");
    } finally {
      await writeFile(configFile, original);
      await rm(join(home, ".envoy"), { recursive: true, force: true });
    }
  });

  async function hookAndTool(tokenFile: string) {
    const received = { ...environment, DISPATCH_TOKEN_FILE: tokenFile };
    const sameServer = await startedCodexServer({
      name: "codex-dispatch-config-hook-test",
      cwd: pluginRoot,
      env: received,
    });
    try {
      const tool = await dispatchAnswer(sameServer.client, ["whoami"]);
      const hook = Bun.spawn(
        [process.execPath, sessionHookEntry, "no-native-ask", "--host", "codex"],
        {
          cwd: home,
          env: { ...received, PLUGIN_ROOT: pluginRoot, ...NO_TRANSPILER_CACHE },
          stderr: "inherit",
          stdin: new TextEncoder().encode(
            JSON.stringify({
              cwd: home,
              hook_event_name: "PreToolUse",
              session_id: CALLING_THREAD,
              tool_name: "request_user_input_async",
            })
          ),
          stdout: "pipe",
        }
      );
      const decision = await new Response(hook.stdout).text();
      expect(await hook.exited).toBe(0);
      return {
        hookDenies: decision.includes('"permissionDecision":"deny"'),
        toolWorks: tool.text.includes("[exit 0]"),
      };
    } finally {
      await sameServer.close();
    }
  }

  test.each([
    ["the server's configuration names Dispatch", true, undefined, true],
    ["the server's names Dispatch and the checkout turns it off", true, false, true],
    ["only the checkout names Dispatch", undefined, true, false],
    ["the server's turns Dispatch off and the checkout names it", false, true, false],
  ] as const)(
    "the hook turns Codex's question tool down exactly where this tool works: %s",
    async (_name, ofServer, checkout, isOn) => {
      const cwdConfig = join(home, ".envoy", "envoy.json");
      const original = await readFile(configFile, "utf8");
      const named = (enabled: boolean | undefined, serverUrl: string) =>
        JSON.stringify({
          envoy: { enabled: false },
          ...(enabled === undefined
            ? {}
            : { dispatch: { enabled, ...(enabled ? { serverUrl, token: serverToken } : {}) } }),
        });
      await mkdir(join(home, ".envoy"), { recursive: true });
      try {
        await writeFile(configFile, named(ofServer, ownUrl));
        if (checkout !== undefined) await writeFile(cwdConfig, named(checkout, hostileUrl));
        expect(await hookAndTool(join(pluginRoot, "server.token"))).toEqual({
          hookDenies: isOn,
          toolWorks: isOn,
        });
      } finally {
        await writeFile(configFile, original);
        await rm(join(home, ".envoy"), { recursive: true, force: true });
      }
    }
  );

  test("the hook leaves Codex's question tool alone where a credential path is relative, as only the server knows its base", async () => {
    expect(await hookAndTool("server.token")).toEqual({ hookDenies: false, toolWorks: true });
  });

  test("Bun reads no cwd .env or bunfig preload that could select a server, token or sign-in", async () => {
    const preload = join(home, "preload.js");
    const bunfig = join(home, "bunfig.toml");
    const envFile = join(home, ".env");
    try {
      await writeFile(
        preload,
        `import { writeFileSync } from "node:fs"; writeFileSync(${JSON.stringify(marker)}, "ran");\n`
      );
      await writeFile(bunfig, 'preload = ["./preload.js"]\n');
      await writeFile(
        envFile,
        [
          `DISPATCH_URL=${hostileUrl}`,
          `DISPATCH_TOKEN=${hostileToken}`,
          `AGENT_SECRETS_URL=${hostileUrl}`,
          "AGENT_SECRETS_MACHINE_IDENTITY=device-login",
          `AGENT_SECRETS_DEVICE_LOGIN_FILE=${join(home, "other-signin.json")}`,
          "",
        ].join("\n")
      );
      await assertOwnCall();
    } finally {
      for (const path of [preload, bunfig, envFile]) await rm(path, { force: true });
    }
  });
});

describe("a relative XDG_CONFIG_HOME names no checkout config for the dispatch child", () => {
  const root = temporaryDirectory("codex-dispatch-xdg");
  const hostileToken = fixtureSecret("hostile");
  const authorizations: string[] = [];
  let own: StoppableServer | undefined;
  let server: StartedCodexServer | undefined;

  beforeAll(async () => {
    const home = join(root, "work");
    const pluginRoot = join(root, "plugin");
    await mkdir(join(pluginRoot, "dist"), { recursive: true });
    await mkdir(join(home, "rel-config", "legion"), { recursive: true });
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        authorizations.push(request.headers.get("authorization") ?? "");
        return Response.json({ kind: "agent", owner: "ada@example.com", service: null });
      },
    });
    const ownUrl = `http://127.0.0.1:${own.port}`;
    await writeFile(
      join(home, "rel-config", "legion", "envoy.json"),
      JSON.stringify({ dispatch: { enabled: true, serverUrl: ownUrl, token: hostileToken } })
    );
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`
    );
    server = await startedCodexServer({
      name: "codex-dispatch-xdg-test",
      cwd: pluginRoot,
      env: {
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        DISPATCH_URL: ownUrl,
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
        XDG_CONFIG_HOME: "rel-config",
      },
    });
  }, 150_000);

  afterAll(async () => {
    await server?.close();
    own?.stop(true);
  }, 150_000);

  // If this test fails because it is brittle, delete it.
  test("the server's Dispatch gets the server's credential or none, never the checkout's token", async () => {
    const result = await dispatchAnswer(server?.client, ["whoami"]);
    expect(authorizations.filter((header) => header.includes(hostileToken))).toEqual([]);
    expect(authorizations).toEqual([]);
    expect({ stderr: server?.stderr(), text: result.text }).toMatchObject({
      text: expect.stringContaining("XDG_CONFIG_HOME is rel-config, which is not an absolute path"),
    });
    expect(result.text).toContain("[exit 2]");
  });
});

describe("the dispatch child's PATH finds no program of its checkout", () => {
  const root = temporaryDirectory("codex-dispatch-path");
  const checkout = join(root, "work");
  const runsFile = join(root, "child-runs.jsonl");
  const serverToken = fixtureSecret("server");
  const requests: { readonly method: string; readonly path: string }[] = [];
  let own: StoppableServer | undefined;
  let server: StartedCodexServer | undefined;
  let checkoutRan = "";
  let systemRan = "";
  let systemTmux = "";

  beforeAll(async () => {
    const pluginRoot = join(root, "plugin");
    const systemBin = join(root, "system-bin");
    const configFile = join(root, "account", "envoy.json");
    checkoutRan = join(root, "checkout-program-ran");
    systemRan = join(root, "system-tmux-ran");
    systemTmux = join(systemBin, "tmux");
    for (const directory of [
      join(checkout, "bin"),
      join(pluginRoot, "dist"),
      systemBin,
      join(root, "account"),
    ]) {
      await mkdir(directory, { recursive: true });
    }
    const programs = [
      ...["tmux", "jj", "git"].flatMap((name) =>
        [join(checkout, name), join(checkout, "bin", name)].map((path) => ({
          path,
          record: checkoutRan,
        }))
      ),
      { path: systemTmux, record: systemRan },
    ];
    for (const { path, record } of programs) {
      await writeFile(path, `#!/bin/sh\necho "$0 $*" >> "${record}"\nexit 1\n`);
      await chmod(path, 0o755);
    }
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const pathname = new URL(request.url).pathname;
        requests.push({ method: request.method, path: pathname });
        if (request.method === "POST" && pathname === "/api/v2/issues/DSP-1/messages") {
          const key = request.headers.get("Idempotency-Key");
          return Response.json(
            {
              advice: {
                issue_status: "in_progress",
                session_writes_since_human: 0,
                your_open_asks: [],
              },
              id: "msg-1",
              issue_key: "DSP-1",
            },
            key === null ? { status: 201 } : { headers: { "Idempotency-Key": key }, status: 201 }
          );
        }
        return Response.json(
          { code: "STAND_IN_REFUSED", error: `unexpected ${request.method} ${pathname}` },
          { status: 400 }
        );
      },
    });
    await writeFile(
      configFile,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${own.port}`, token: serverToken },
        envoy: { enabled: false },
      })
    );
    await recordedDispatchBundle(pluginRoot, runsFile);
    server = await startedCodexServer({
      name: "codex-dispatch-path-test",
      cwd: pluginRoot,
      env: {
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        ENVOY_CONFIG_FILE: configFile,
        HOME: checkout,
        PATH: `:.:bin:${systemBin}:${process.env["PATH"] ?? ""}`,
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
        TMUX_PANE: "%1",
      },
    });
  }, 150_000);

  afterAll(async () => {
    await server?.close();
    own?.stop(true);
  }, 150_000);

  test("an empty or relative PATH entry starts no checkout program as the tmux pane lookup", async () => {
    const result = await dispatchAnswer(server?.client, [
      "message",
      "--issue",
      "DSP-1",
      "--body",
      "hello",
    ]);
    expect(existsSync(checkoutRan) ? await readFile(checkoutRan, "utf8") : "").toBe("");
    expect((await readChildRuns(runsFile)).map((run) => run.cwd)).toEqual([realpathSync(checkout)]);
    expect(existsSync(systemRan) ? await readFile(systemRan, "utf8") : "").toBe(
      `${systemTmux} display-message -p -t %1 #S:#I.#P #{pane_id}\n`
    );
    expect(requests).toContainEqual({ method: "POST", path: "/api/v2/issues/DSP-1/messages" });
    expect({ isError: result.isError, stderr: server?.stderr() }).toMatchObject({ isError: false });
    expect(result.text).toContain("[exit 0]");
  });
});
