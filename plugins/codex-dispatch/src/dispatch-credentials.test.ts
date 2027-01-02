import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { generateKeyPairSync } from "node:crypto";
import { mkdir, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { NO_TRANSPILER_CACHE } from "../../../packages/claude-envoy/tests/transpiler-cache";
import codexPlugin from "../.codex-plugin/plugin.json" with { type: "json" };
import {
  CALLING_THREAD,
  dispatchAnswer,
  dispatchBundle,
  type StoppableServer,
  sessionHookEntry,
  startedCodexServer,
} from "../test/command-rig";

const CODEX_MCP_DEFAULT_VARIABLES = [
  "HOME",
  "LOGNAME",
  "PATH",
  "SHELL",
  "USER",
  "LANG",
  "LC_ALL",
  "TERM",
  "TMPDIR",
  "TZ",
];

describe("the hook turns Codex's question tool down only where the tool's credential signs a request", () => {
  const root = temporaryDirectory("codex-dispatch-credential");
  const bearer = fixtureSecret("bearer");
  const filesToken = fixtureSecret("files");
  const traded = fixtureSecret("traded");
  const pluginRoot = join(root, "plugin");
  const work = join(root, "work");
  const files = join(root, "files");
  const configFile = join(root, "envoy.json");
  const at = (name: string) => join(files, name);
  let dispatchServer: StoppableServer | undefined;
  let brokerServer: StoppableServer | undefined;
  let dispatchUrl = "";
  let brokerUrl = "";

  beforeAll(async () => {
    for (const directory of [join(pluginRoot, "dist"), work, join(root, "home")]) {
      await mkdir(directory, { recursive: true });
    }
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`
    );
    dispatchServer = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const token = (request.headers.get("authorization") ?? "").replace(/^\S+\s+/, "");
        return [bearer, filesToken, traded].includes(token)
          ? Response.json({ kind: "agent", owner: "ada@example.com", service: null })
          : Response.json({ code: "UNAUTHENTICATED", error: "refused" }, { status: 401 });
      },
    });
    brokerServer = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        await request.text();
        return Response.json({
          access_token: traded,
          credential_id: "cred-1",
          expires_in: 900,
          issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
          token_type: "DPoP",
        });
      },
    });
    dispatchUrl = `http://127.0.0.1:${dispatchServer.port}`;
    brokerUrl = `http://127.0.0.1:${brokerServer.port}`;
  }, 60_000);

  afterAll(() => {
    dispatchServer?.stop(true);
    brokerServer?.stop(true);
  });

  const tokenCommand = async () => {
    await mkdir(at("bin"));
    await writeFile(at("bin/dispatch-token"), `#!/bin/sh\nprintf %s '${bearer}'\n`, {
      mode: 0o755,
    });
  };
  const withBin = () => `${at("bin")}:${process.env["PATH"] ?? ""}`;
  const keyPem = () =>
    generateKeyPairSync("ec", { namedCurve: "P-256" })
      .privateKey.export({ format: "pem", type: "pkcs8" })
      .toString();
  const tokenFiles = () => ({
    DISPATCH_URL: dispatchUrl,
    DISPATCH_BROKER_TOKEN_FILE: at("token"),
    DISPATCH_BROKER_DPOP_KEY_FILE: at("key"),
  });
  const machineToken = () => ({
    AGENT_SECRETS_URL: brokerUrl,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: at("machine-token"),
  });
  const noDispatch = () => ({ envoy: { enabled: false } });
  const onServer = (token?: string) => () => ({
    dispatch: { enabled: true, serverUrl: dispatchUrl, ...(token === undefined ? {} : { token }) },
    envoy: { enabled: false },
  });

  interface Setup {
    readonly env: () => Record<string, string>;
    readonly config: () => unknown;
    readonly files?: () => Promise<unknown>;
    readonly shell?: () => Record<string, string>;
  }

  const setups: [string, boolean, Setup][] = [
    [
      "broker token files that sign",
      true,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () =>
          Promise.all([writeFile(at("token"), filesToken), writeFile(at("key"), keyPem())]),
      },
    ],
    [
      "a broker token file that is a directory",
      false,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () => Promise.all([mkdir(at("token")), writeFile(at("key"), keyPem())]),
      },
    ],
    [
      "an empty broker token file",
      false,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () => Promise.all([writeFile(at("token"), ""), writeFile(at("key"), keyPem())]),
      },
    ],
    ...(process.getuid?.() === 0
      ? []
      : ([
          [
            "an unreadable broker token file",
            false,
            {
              env: tokenFiles,
              config: noDispatch,
              files: () =>
                Promise.all([
                  writeFile(at("token"), filesToken, { mode: 0o000 }),
                  writeFile(at("key"), keyPem()),
                ]),
            },
          ],
        ] satisfies [string, boolean, Setup][])),
    [
      "a DPoP key file that holds no key",
      false,
      {
        env: tokenFiles,
        config: noDispatch,
        files: () => Promise.all([writeFile(at("token"), filesToken), writeFile(at("key"), "key")]),
      },
    ],
    [
      "a machine token that the secrets broker trades",
      true,
      { env: machineToken, config: onServer(), files: () => writeFile(at("machine-token"), "sa") },
    ],
    ["a missing machine token file", false, { env: machineToken, config: onServer() }],
    [
      "a device login that the person never made",
      false,
      {
        env: () => ({
          AGENT_SECRETS_URL: brokerUrl,
          AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
          AGENT_SECRETS_DEVICE_LOGIN_FILE: at("device-login.json"),
        }),
        config: onServer(),
      },
    ],
    [
      "a token-file identity without its files",
      false,
      {
        env: () => ({
          AGENT_SECRETS_URL: brokerUrl,
          AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
          AGENT_SECRETS_SESSION: CALLING_THREAD,
          AGENT_SECRETS_KEY_DIR: at("keys"),
          CIPHER_TOKEN_FILE: at("cipher-token"),
        }),
        config: onServer(),
      },
    ],
    [
      "a token command that reads a variable Codex gives the server",
      true,
      {
        env: () => ({ ENVOY_SESSION_TITLE: bearer }),
        config: onServer('!printf %s "$ENVOY_SESSION_TITLE"'),
      },
    ],
    [
      "a token command that reads a variable Codex does not give the server",
      false,
      {
        env: () => ({ TOKEN_IN_SHELL: bearer }),
        config: onServer('!printf %s "$TOKEN_IN_SHELL"'),
      },
    ],
    [
      "Dispatch settings that only the hook's login shell exports",
      false,
      {
        env: () => ({}),
        shell: () => ({ DISPATCH_URL: dispatchUrl, DISPATCH_TOKEN: bearer }),
        config: noDispatch,
      },
    ],
    [
      "a login shell that sets the server's Dispatch settings again and rewrites PATH",
      true,
      {
        env: () => ({ DISPATCH_URL: dispatchUrl, DISPATCH_TOKEN: bearer }),
        shell: () => ({
          DISPATCH_URL: dispatchUrl,
          DISPATCH_TOKEN: bearer,
          PATH: "/usr/local/bin:/usr/bin:/bin",
        }),
        config: noDispatch,
      },
    ],
    [
      "a token command that only the hook's login-shell PATH finds",
      false,
      {
        env: () => ({}),
        shell: () => ({ PATH: withBin() }),
        config: onServer("!dispatch-token"),
        files: tokenCommand,
      },
    ],
    [
      "a token command that the server's PATH finds and the hook's login-shell PATH does not",
      true,
      {
        env: () => ({ PATH: withBin() }),
        shell: () => ({ PATH: "/usr/local/bin:/usr/bin:/bin" }),
        config: onServer("!dispatch-token"),
        files: tokenCommand,
      },
    ],
  ];

  test.each(setups)(
    "the hook and the tool agree, with the environment Codex gives the server: %s",
    async (_name, works, setup) => {
      await rm(files, { recursive: true, force: true });
      await mkdir(files, { recursive: true });
      await writeFile(configFile, JSON.stringify(setup.config()));
      await setup.files?.();
      const session: Record<string, string> = {
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        ENVOY_CONFIG_FILE: configFile,
        HOME: join(root, "home"),
        PATH: process.env["PATH"] ?? "",
        TMPDIR: root,
        ...setup.env(),
      };
      const passed = [...CODEX_MCP_DEFAULT_VARIABLES, ...codexPlugin.mcpServers.dispatch.env_vars];
      const server = await startedCodexServer({
        name: "codex-dispatch-credential-test",
        cwd: pluginRoot,
        env: {
          ...Object.fromEntries(Object.entries(session).filter(([name]) => passed.includes(name))),
          PLUGIN_DATA: join(root, "plugin-data"),
        },
      });
      let answers: [string, string, number];
      try {
        const tool = await dispatchAnswer(server.client, ["whoami"]);
        const hook = Bun.spawn(
          [process.execPath, sessionHookEntry, "no-native-ask", "--host", "codex"],
          {
            cwd: work,
            env: {
              ...session,
              ...setup.shell?.(),
              PLUGIN_DATA: join(root, "plugin-data"),
              PLUGIN_ROOT: pluginRoot,
              ...NO_TRANSPILER_CACHE,
            },
            stderr: "ignore",
            stdin: new TextEncoder().encode(
              JSON.stringify({
                cwd: work,
                hook_event_name: "PreToolUse",
                session_id: CALLING_THREAD,
                tool_name: "request_user_input_async",
              })
            ),
            stdout: "pipe",
          }
        );
        answers = [
          tool.text,
          ...(await Promise.all([new Response(hook.stdout).text(), hook.exited])),
        ];
      } finally {
        await server.close();
      }
      const [toolText, decision, exitCode] = answers;
      expect(exitCode).toBe(0);
      expect({
        hookDenies: decision.includes('"permissionDecision":"deny"'),
        toolWorks: toolText.includes("[exit 0]"),
      }).toEqual({ hookDenies: works, toolWorks: works });
    },
    60_000
  );
});
