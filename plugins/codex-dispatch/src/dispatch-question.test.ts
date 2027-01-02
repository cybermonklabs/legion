import { expect, test } from "bun:test";
import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { startCodexHost } from "../../../packages/claude-envoy/src/codex/codex-host";

test("only a registered thread with a matching live Dispatch server loses its native question tool", async () => {
  const root = await mkdtemp(join(tmpdir(), "question-"));
  const home = join(root, "home"),
    data = join(root, "plugin-data"),
    plugin = join(root, "plugin");
  await Promise.all([home, data, plugin].map((dir) => mkdir(dir)));
  const owner = await startCodexHost(process.pid, join(root, "envoy"));
  const session = "thread-hook-11";
  const token = fixtureSecret("dsp");
  const env = {
    HOME: home,
    CODEX_HOME: join(home, ".codex"),
    TMPDIR: root,
    PATH: process.env["PATH"] ?? "/usr/bin:/bin",
    PLUGIN_DATA: data,
    ENVOY_CONFIG_FILE: join(root, "config.json"),
    DISPATCH_URL: "http://127.0.0.1:9",
    DISPATCH_TOKEN: token,
  };
  await writeFile(env.ENVOY_CONFIG_FILE, JSON.stringify({ envoy: { enabled: false } }));
  owner.register(
    {
      session_id: session,
      codex_home: env.CODEX_HOME,
      cwd: home,
      transcript_path: join(home, "session.jsonl"),
    },
    true,
    async () => {}
  );
  async function denies(thread = session, extra: Record<string, string> = {}) {
    const proc = Bun.spawn(
      [
        process.execPath,
        "--no-install",
        resolve(import.meta.dir, "dispatch-hook.ts"),
        "no-native-ask",
      ],
      {
        cwd: home,
        env: { ...env, PLUGIN_ROOT: plugin, ...extra },
        stdin: new TextEncoder().encode(
          JSON.stringify({ tool_name: "request_user_input_async", cwd: home, session_id: thread })
        ),
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [answer, code, errors] = await Promise.all([
      new Response(proc.stdout).text(),
      proc.exited,
      new Response(proc.stderr).text(),
    ]);
    expect(code).toBe(0);
    expect((answer + errors).includes(token)).toBe(false);
    return Boolean(answer && JSON.parse(answer).hookSpecificOutput.permissionDecision === "deny");
  }
  const server = Bun.spawn(
    [process.execPath, "--no-install", resolve(import.meta.dir, "dispatch-server.ts")],
    {
      cwd: plugin,
      env: { ...env, HOST_ABI_SOCKET: owner.server.socketPath },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  try {
    server.stdin.write(
      JSON.stringify({
        jsonrpc: "2.0",
        id: 1,
        method: "initialize",
        params: {
          protocolVersion: "2025-03-26",
          capabilities: {},
          clientInfo: { name: "test", version: "1" },
        },
      }) + "\n"
    );
    await server.stdin.flush();
    const reply = await server.stdout.getReader().read();
    expect(reply.done).toBe(false);
    expect(await denies("unknown")).toBe(false);
    expect(await denies(session, { DISPATCH_TOKEN: fixtureSecret("other") })).toBe(false);
    expect(await denies()).toBe(true);
    server.kill("SIGKILL");
    await server.exited;
    expect(await denies()).toBe(false);
  } finally {
    if (server.exitCode === null && !server.signalCode) {
      server.kill();
      await server.exited;
    }
    await owner.stop();
  }
});
