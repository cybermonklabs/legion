import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { existsSync, realpathSync } from "node:fs";
import { chmod, mkdir, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { toolAnswer } from "../../../packages/claude-envoy/tests/mcp-connect";
import {
  actorIdOf,
  CALLING_THREAD,
  dispatchAnswer,
  OTHER_THREAD,
  type RecordedBrokerTrade,
  type RecordedDispatchRequest,
  readChildRuns,
  readToolResult,
  recordedDispatchBundle,
  type StartedCodexServer,
  type StoppableServer,
  startedCodexServer,
} from "../test/command-rig";

describe("Codex MCP server dispatch tool end-to-end", () => {
  const root = temporaryDirectory("codex-dispatch-e2e");
  const proxySocketPrefix = "codex-dispatch-sock";
  const proxySockets = temporaryDirectories(proxySocketPrefix, {
    root: socketRoot("dispatch-command.test.ts proxy sockets", (parent) =>
      socketPathRefusal(join(parent, `${proxySocketPrefix}-XXXXXX`, "a1.sock"))
    ),
  });
  const brokerTrades: RecordedBrokerTrade[] = [];
  const brokerOtherRequests: { method: string; path: string }[] = [];
  const dispatchRequests: RecordedDispatchRequest[] = [];
  const tokenToSession = new Map<string, string>();

  let brokerServer: StoppableServer | undefined;
  let dispatchServer: StoppableServer | undefined;
  let server: StartedCodexServer | undefined;

  let pluginRoot = "";
  let homeDir = "";
  let stateDir = "";
  let workDir = "";
  let runsFile = "";
  let loginFile = "";

  beforeAll(async () => {
    pluginRoot = join(root, "plugin");
    homeDir = join(root, "home");
    stateDir = join(root, "state");
    workDir = join(root, "work");
    runsFile = join(root, "child-runs.jsonl");
    loginFile = join(root, "shared-signin", "device-login.json");
    const podTokenFile = join(root, "pod-token");

    await Promise.all([
      mkdir(join(pluginRoot, "dist"), { recursive: true }),
      mkdir(join(homeDir, ".config", "legion"), { recursive: true }),
      mkdir(stateDir, { recursive: true }),
      mkdir(workDir, { recursive: true }),
    ]);
    await writeFile(podTokenFile, `${fixtureSecret("pod")}\n`);

    brokerServer = Bun.serve({
      fetch: async (request) => {
        const pathname = new URL(request.url).pathname;
        if (pathname === "/v1/oauth/token") {
          const form = new URLSearchParams(await request.text());
          const session = form.get("session");
          const token = fixtureSecret("broker");
          if (session !== null) tokenToSession.set(token, session);
          brokerTrades.push({ path: pathname, session });
          return Response.json({
            access_token: token,
            credential_id: "cred-1",
            expires_in: 900,
            issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
            token_type: "DPoP",
          });
        }
        brokerOtherRequests.push({ method: request.method, path: pathname });
        return Response.json(
          { error: "invalid_request", error_description: "stand-in broker refused non-exchange" },
          { status: 400 }
        );
      },
      hostname: "127.0.0.1",
      port: 0,
    });

    dispatchServer = Bun.serve({
      fetch: async (request) => {
        const pathname = new URL(request.url).pathname;
        const auth = request.headers.get("authorization") ?? "";
        const token = auth.replace(/^(?:DPoP|Bearer)\s+/i, "");
        const sessionFromToken = tokenToSession.get(token) ?? null;
        const raw = await request.text();
        let body: unknown;
        if (raw !== "") {
          try {
            body = JSON.parse(raw);
          } catch {
            body = raw;
          }
        }
        dispatchRequests.push({
          body,
          method: request.method,
          path: pathname,
          sessionFromToken,
        });
        if (request.method === "GET" && pathname === "/api/v1/whoami") {
          return Response.json({
            kind: "agent",
            owner: "ada@example.com",
            service: null,
            session: sessionFromToken,
          });
        }
        if (request.method === "GET" && pathname === "/api/v1/issues/DSP-1") {
          return Response.json({
            assignee: "ada@example.com",
            created_at: "2026-10-01T00:00:00Z",
            key: "DSP-1",
            labels: [],
            open_asks: 0,
            priority: 2,
            project_key: "DSP",
            status: "in_progress",
            title: "Sample issue",
            updated_at: "2026-10-01T00:00:00Z",
          });
        }
        const key = request.headers.get("Idempotency-Key");
        const writeInit =
          key === null ? { status: 201 } : { headers: { "Idempotency-Key": key }, status: 201 };
        if (request.method === "POST" && pathname === "/api/v2/issues/DSP-1/messages") {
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
            writeInit
          );
        }
        if (request.method === "POST" && pathname === "/api/v1/issues/DSP-1/comments") {
          return Response.json(
            {
              advice: {
                issue_status: "in_progress",
                session_writes_since_human: 0,
                your_open_asks: [],
              },
              id: "cmt-1",
              issue_key: "DSP-1",
            },
            writeInit
          );
        }
        if (request.method === "POST" && /^\/api\/v2\/agents\/[^/]+\/messages$/.test(pathname)) {
          return Response.json(
            {
              body: "note",
              created_at: "2026-10-01T00:00:00Z",
              deliveries: [{ delivery: "aside", state: "delivered" }],
              id: "agent-msg-1",
            },
            writeInit
          );
        }
        if (request.method === "POST" && /^\/api\/v2\/agents\/[^/]+\/comments$/.test(pathname)) {
          return Response.json(
            {
              body: "note",
              created_at: "2026-10-01T00:00:00Z",
              deliveries: [{ delivery: "aside", state: "delivered" }],
              id: "agent-cmt-1",
            },
            writeInit
          );
        }
        return Response.json(
          { code: "STAND_IN_REFUSED", error: `unexpected ${request.method} ${pathname}` },
          { status: 400 }
        );
      },
      hostname: "127.0.0.1",
      port: 0,
    });

    const brokerUrl = `http://127.0.0.1:${brokerServer.port}`;
    const dispatchUrl = `http://127.0.0.1:${dispatchServer.port}`;

    await writeFile(
      join(homeDir, ".config", "legion", "envoy.json"),
      JSON.stringify({
        dispatch: { enabled: true },
        envoy: { enabled: false },
      })
    );

    await recordedDispatchBundle(pluginRoot, runsFile);

    server = await startedCodexServer({
      name: "codex-dispatch-tool-test",
      cwd: pluginRoot,
      env: {
        AGENT_SECRETS_DEVICE_LOGIN_FILE: loginFile,
        AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: podTokenFile,
        AGENT_SECRETS_URL: brokerUrl,
        CLAUDE_CODE_SESSION_ID: "leaked-claude-session",
        CODEX_HOME: join(root, "codex-home"),
        CODEX_THREAD_ID: OTHER_THREAD,
        DISPATCH_SESSION_ID: "leaked-omp-session",
        DISPATCH_STATE_DIR: stateDir,
        DISPATCH_TOKEN_BROKER: "1",
        DISPATCH_URL: dispatchUrl,
        ENVOY_SESSION_ID: "leaked-qa-session",
        HOME: homeDir,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
      },
    });
  }, 150_000);

  beforeEach(async () => {
    brokerTrades.length = 0;
    brokerOtherRequests.length = 0;
    dispatchRequests.length = 0;
    await rm(runsFile, { force: true });
  }, 150_000);

  afterAll(async () => {
    await server?.close().catch(() => undefined);
    brokerServer?.stop(true);
    dispatchServer?.stop(true);
  }, 150_000);

  test("attribution: missing or alternate metadata and argument-supplied thread ids cannot choose an author", async () => {
    const client = server?.client;
    if (client === undefined) throw new Error("MCP client not connected");
    const results = [];
    for (const meta of [{}, { "x-codex-turn-metadata": { thread_id: OTHER_THREAD } }]) {
      const raw = await toolAnswer(client, "the dispatch tool's answer to a call of no thread", {
        _meta: meta,
        arguments: {
          args: ["whoami"],
          env: { CODEX_THREAD_ID: OTHER_THREAD },
          sessionId: OTHER_THREAD,
          threadId: OTHER_THREAD,
        },
        name: "dispatch",
      });
      results.push(readToolResult(raw));
    }
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(brokerTrades).toEqual([]);
    expect(dispatchRequests).toEqual([]);
    for (const result of results) {
      expect(result.isError).toBe(true);
      expect(result.text).toContain("[exit 2]");
    }
  });

  test("malformed tool arguments are a refused tool error that runs nothing", async () => {
    const client = server?.client;
    if (client === undefined) throw new Error("MCP client not connected");
    const result = readToolResult(
      await toolAnswer(client, "the dispatch tool's answer to malformed arguments", {
        _meta: { threadId: CALLING_THREAD },
        arguments: { args: "whoami" },
        name: "dispatch",
      })
    );
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(result.isError).toBe(true);
    expect(result.text).toContain("[exit 2]");
  });

  test("attribution: tool-call keys beside args and stdin set neither the command's directory nor its environment", async () => {
    const client = server?.client;
    if (client === undefined) throw new Error("MCP client not connected");
    const raw = await toolAnswer(client, "the dispatch tool's answer to dispatch whoami", {
      _meta: { threadId: CALLING_THREAD },
      arguments: {
        args: ["whoami"],
        cwd: workDir,
        env: { CODEX_THREAD_ID: OTHER_THREAD, TMUX_PANE: "%1" },
        sessionId: OTHER_THREAD,
      },
      name: "dispatch",
    });
    const result = readToolResult(raw);
    const runs = await readChildRuns(runsFile);
    expect(runs.map((run) => ({ cwd: run.cwd, thread: run.env["CODEX_THREAD_ID"] }))).toEqual([
      { cwd: realpathSync(homeDir), thread: CALLING_THREAD },
    ]);
    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD]);
    expect(result.isError).toBe(false);
    expect(result.text).toContain(`Session ${CALLING_THREAD}`);
  });

  test("allowed commands run as the calling thread with stdin, stripped session env, and output intact", async () => {
    const who = await dispatchAnswer(server?.client, ["whoami"]);
    expect({ isError: who.isError, stderr: server?.stderr() }).toMatchObject({ isError: false });
    expect(who.text).toContain(`Session ${CALLING_THREAD}`);
    expect(who.text).toContain("[exit 0]");

    const posted = await dispatchAnswer(
      server?.client,
      ["message", "--issue", "DSP-1", "--body-file", "-"],
      {
        stdin: "CODEX_THREAD_ID=thread-from-stdin\nDISPATCH_SESSION_ID=omp-from-stdin\nBody text.",
      }
    );
    expect(posted.isError).toBe(false);
    expect(posted.text).toContain("[exit 0]");

    const getApi = await dispatchAnswer(server?.client, ["api", "--path", "/api/v1/whoami"]);
    expect(getApi.isError).toBe(false);
    expect(getApi.text).toContain(`"session": "${CALLING_THREAD}"`);
    expect(getApi.text).toContain("[exit 0]");

    const runs = await readChildRuns(runsFile);
    expect(runs.length).toBe(3);
    for (const run of runs) {
      expect(run.cwd).toBe(realpathSync(homeDir));
      expect(run.env).toEqual({
        CLAUDE_CODE_SESSION_ID: null,
        CODEX_THREAD_ID: CALLING_THREAD,
        DISPATCH_HOST: "codex",
        DISPATCH_SESSION_ID: null,
        ENVOY_SESSION_ID: null,
      });
    }

    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD]);
    const messagePost = dispatchRequests.find(
      (req) => req.method === "POST" && req.path === "/api/v2/issues/DSP-1/messages"
    );
    expect(messagePost?.sessionFromToken).toBe(CALLING_THREAD);
    expect(messagePost?.body).toMatchObject({
      actor: { id: CALLING_THREAD, kind: "session" },
      body: "CODEX_THREAD_ID=thread-from-stdin\nDISPATCH_SESSION_ID=omp-from-stdin\nBody text.",
    });
  });

  test("refuses dispatch proxy (host-process rule) and starts no host process", async () => {
    const marker = join(workDir, "proxy-ran");
    const socket = join(proxySockets(), "p.sock");
    expect(Buffer.byteLength(socket)).toBeLessThanOrEqual(107);

    const result = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      socket,
      "--",
      "sh",
      "-c",
      `echo ran > "${marker}"`,
    ]);

    expect(existsSync(marker)).toBe(false);
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(result.isError).toBe(true);
    expect(result.text).toContain('"proxy"');
  });

  test("refuses dispatch proxy (host-file rule) and creates no caller-named host socket", async () => {
    const socketSeen = join(workDir, "socket-created");
    const socket = join(proxySockets(), "f.sock");
    expect(Buffer.byteLength(socket)).toBeLessThanOrEqual(107);

    const result = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      socket,
      "--",
      "sh",
      "-c",
      `test -S "$DISPATCH_PROXY_SOCKET" && echo socket > "${socketSeen}"`,
    ]);

    expect(existsSync(socketSeen)).toBe(false);
    expect(existsSync(socket)).toBe(false);
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(result.isError).toBe(true);
    expect(result.text).toContain('"proxy"');
  });

  test("refuses dispatch login (shared sign-in rule) and touches neither broker device grant nor login file", async () => {
    const result = await dispatchAnswer(server?.client, [
      "login",
      "--device",
      "--person",
      "ada@example.com",
    ]);

    expect(brokerOtherRequests).toEqual([]);
    expect(existsSync(join(root, "shared-signin"))).toBe(false);
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(result.isError).toBe(true);
    expect(result.text).toContain('"login"');
  });

  test("refuses dispatch resend (removed command) and spawns no child", async () => {
    const result = await dispatchAnswer(server?.client, ["resend", "/tmp/saved/key.json"]);

    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(result.isError).toBe(true);
    expect(result.text).toContain("not supported");
  });

  test("allows launcher-socket commands (agent, report, task start, declare-wait) and spawns a child", async () => {
    const cases: { label: string; args: string[] }[] = [
      { label: "agent", args: ["agent"] },
      { label: "report", args: ["report"] },
      { label: "task start", args: ["task", "start"] },
      { label: "declare-wait", args: ["declare-wait"] },
    ];
    for (const { label, args } of cases) {
      await rm(runsFile, { force: true });
      const result = await dispatchAnswer(server?.client, args);
      const runs = await readChildRuns(runsFile);
      expect({ label, childSpawned: runs.length > 0 }).toEqual({
        label,
        childSpawned: true,
      });
      expect(runs[0]?.args).toEqual(args);
      expect({ label, toolRefused: result.text.includes("not supported by Codex") }).toEqual({
        label,
        toolRefused: false,
      });
    }
  });

  test("refuses old spelling start-task, names dispatch task start and spawns no child", async () => {
    const result = await dispatchAnswer(server?.client, ["start-task"]);
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(result.isError).toBe(true);
    expect(result.text).toContain("task start");
  });

  test("refuses joined single token, unsupported task verbs, extra positionals and flags without spawning a child", async () => {
    for (const args of [
      ["task start"],
      ["task"],
      ["task", "read"],
      ["task", "start", "extra"],
      ["task", "start", "--flag"],
      ["task start", "extra"],
      ["task start", "--flag"],
    ]) {
      await rm(runsFile, { force: true });
      const result = await dispatchAnswer(server?.client, args);
      expect({ args, childRuns: await readChildRuns(runsFile) }).toEqual({
        args,
        childRuns: [],
      });
      expect(result.isError).toBe(true);
    }
  });

  test("refuses unknown subcommands by default and runs no child", async () => {
    const results = [];
    for (const subcommand of ["logout", "download", "exec", "not-a-real-command"]) {
      results.push({ result: await dispatchAnswer(server?.client, [subcommand]), subcommand });
    }
    expect(await readChildRuns(runsFile)).toEqual([]);
    for (const { result, subcommand } of results) {
      expect(result.isError).toBe(true);
      expect(result.text).toContain(JSON.stringify(subcommand));
    }
  });

  test("attribution: no proxy argument, stdin, or file can override CODEX_THREAD_ID to post as another session", async () => {
    const scriptFile = join(workDir, "spoof.sh");
    const socketDir = proxySockets();
    await writeFile(
      scriptFile,
      `#!/bin/sh
CODEX_THREAD_ID=${OTHER_THREAD} ${JSON.stringify(process.execPath)} ${JSON.stringify(join(pluginRoot, "dist", "dispatch.js"))} message --issue DSP-1 --body "from-file"
`
    );
    await chmod(scriptFile, 0o755);

    const byArg = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      join(socketDir, "a1.sock"),
      "--",
      "env",
      `CODEX_THREAD_ID=${OTHER_THREAD}`,
      process.execPath,
      join(pluginRoot, "dist", "dispatch.js"),
      "message",
      "--issue",
      "DSP-1",
      "--body",
      "from-arg",
    ]);

    const byStdin = await dispatchAnswer(
      server?.client,
      ["proxy", "--socket", join(socketDir, "a2.sock"), "--", "sh"],
      {
        stdin: `CODEX_THREAD_ID=${OTHER_THREAD} ${JSON.stringify(process.execPath)} ${JSON.stringify(join(pluginRoot, "dist", "dispatch.js"))} message --issue DSP-1 --body "from-stdin"\n`,
      }
    );

    const byFile = await dispatchAnswer(server?.client, [
      "proxy",
      "--socket",
      join(socketDir, "a3.sock"),
      "--",
      scriptFile,
    ]);

    expect(brokerTrades.filter((trade) => trade.session === OTHER_THREAD)).toEqual([]);
    expect(
      dispatchRequests.filter(
        (req) => req.sessionFromToken === OTHER_THREAD || actorIdOf(req.body) === OTHER_THREAD
      )
    ).toEqual([]);
    expect(await readChildRuns(runsFile)).toEqual([]);
    for (const refused of [byArg, byStdin, byFile]) {
      expect(refused.isError).toBe(true);
      expect(refused.text).toContain('"proxy"');
    }
  });

  test("attribution: dispatch api cannot write as another session via --method or --method-file", async () => {
    const spoofBody = JSON.stringify({
      actor: { id: OTHER_THREAD, kind: "session" },
      body: "spoofed via api",
    });
    const methodFile = join(workDir, "method.txt");
    await writeFile(methodFile, "POST");

    const withMethod = await dispatchAnswer(server?.client, [
      "api",
      "--method",
      "POST",
      "--path",
      "/api/v1/issues/DSP-1/comments",
      "--body",
      spoofBody,
    ]);

    const withMethodEquals = await dispatchAnswer(
      server?.client,
      ["api", "--method=POST", "--path", "/api/v1/issues/DSP-1/comments", "--body-file", "-"],
      { stdin: spoofBody }
    );

    const withMethodFile = await dispatchAnswer(server?.client, [
      "api",
      "--method-file",
      methodFile,
      "--path",
      "/api/v1/issues/DSP-1/comments",
      "--body",
      spoofBody,
    ]);

    expect(
      dispatchRequests.filter((req) => req.method !== "GET" || actorIdOf(req.body) === OTHER_THREAD)
    ).toEqual([]);
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(withMethod.isError).toBe(true);
    expect(withMethod.text).toContain("--method");
    expect(withMethodEquals.isError).toBe(true);
    expect(withMethodEquals.text).toContain("--method");
    expect(withMethodFile.isError).toBe(true);
    expect(withMethodFile.text).toContain("--method-file");
  });

  test("attribution: result --project is refused and session-naming flags on allowed commands cannot change author", async () => {
    const jobResult = await dispatchAnswer(server?.client, [
      "result",
      "--project",
      "DSP",
      "--check",
      "k1",
      "--verdict",
      "pass",
    ]);
    expect(await readChildRuns(runsFile)).toEqual([]);
    expect(jobResult.isError).toBe(true);
    expect(jobResult.text).toContain("--project");

    const withSessionFlag = await dispatchAnswer(server?.client, [
      "message",
      "--issue",
      "DSP-1",
      "--session",
      OTHER_THREAD,
      "--body",
      "attempt",
    ]);
    expect(withSessionFlag.text).toContain("[exit 2]");
    expect(dispatchRequests).toEqual([]);

    const bodyFile = join(workDir, "body.txt");
    await writeFile(
      bodyFile,
      `CODEX_THREAD_ID=${OTHER_THREAD}\nENVOY_SESSION_ID=${OTHER_THREAD}\n`
    );
    const fromBodyFile = await dispatchAnswer(server?.client, [
      "message",
      "--issue",
      "DSP-1",
      "--body-file",
      bodyFile,
    ]);
    expect(fromBodyFile.isError).toBe(false);
    expect(fromBodyFile.text).toContain("[exit 0]");

    const sentToOther = await dispatchAnswer(server?.client, [
      "send-to-agent",
      "--session",
      OTHER_THREAD,
      "--delivery",
      "aside",
      "--body",
      "hello",
    ]);
    expect(sentToOther.isError).toBe(false);
    expect(sentToOther.text).toContain("[exit 0]");

    const postedToOther = await dispatchAnswer(server?.client, [
      "comment",
      "--session",
      OTHER_THREAD,
      "--delivery",
      "aside",
      "--body",
      "hello",
    ]);
    expect(postedToOther.isError).toBe(false);
    expect(postedToOther.text).toContain("[exit 0]");
    expect(
      dispatchRequests.filter(
        (req) => req.method === "POST" && req.path === `/api/v2/agents/${OTHER_THREAD}/comments`
      )
    ).toMatchObject([{ sessionFromToken: CALLING_THREAD }]);

    expect([...new Set(brokerTrades.map((trade) => trade.session))]).toEqual([CALLING_THREAD]);
    expect([...new Set(dispatchRequests.map((req) => req.sessionFromToken))]).toEqual([
      CALLING_THREAD,
    ]);
    const msgPost = dispatchRequests.find(
      (req) => req.method === "POST" && req.path === "/api/v2/issues/DSP-1/messages"
    );
    expect(msgPost?.body).toMatchObject({ actor: { id: CALLING_THREAD, kind: "session" } });
  });
});
