import { expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { HostAbiDeliveryError } from "@legion/host-abi";
import { until } from "@legion/test-fixtures/wait";
import { startCodexHost } from "../../../packages/claude-envoy/src/codex/codex-host";

test("Dispatch follows a late registration and a replacement Envoy process with no session environment", async () => {
  const home = await mkdtemp(join(tmpdir(), "sub-"));
  const data = join(home, "dispatch");
  await mkdir(data);
  const work = join(home, "installed");
  await mkdir(join(work, "dist"), { recursive: true });
  await writeFile(
    join(work, "dist", "dispatch.js"),
    `if(process.env.INHERITED_FROM_WORKSPACE)process.exit(31);console.log(JSON.stringify([process.env.CODEX_THREAD_ID,process.env.CODEX_HOME,process.cwd()]))`
  );
  const createOwner = () => startCodexHost(process.pid, join(home, "envoy"));
  let owner = await createOwner();
  const child = Bun.spawn(
    [process.execPath, "--no-install", resolve(import.meta.dir, "./dispatch-server.ts")],
    {
      cwd: work,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      env: {
        HOME: home,
        TMPDIR: home,
        PATH: "/usr/local/bin:/usr/bin:/bin",
        PLUGIN_DATA: data,
        DISPATCH_URL: "http://127.0.0.1:1",
      },
    }
  );
  const stderr = new Response(child.stderr).text();
  const output = child.stdout.getReader();
  let replies = "";
  const consume = (async () => {
    const decoder = new TextDecoder();
    for (;;) {
      const row = await output.read();
      if (row.done) return;
      replies += decoder.decode(row.value, { stream: true });
    }
  })();
  async function request(id: number, method: string, params: unknown) {
    child.stdin.write(JSON.stringify({ jsonrpc: "2.0", id, method, params }) + "\n");
    await child.stdin.flush();
    return until(`Dispatch replied to ${method}`, () => {
      if (child.exitCode !== null) throw new Error(`entry exited with ${child.exitCode}`);
      for (const row of replies.split("\n").slice(0, -1)) {
        const reply = JSON.parse(row);
        if (reply.id === id) return reply;
      }
      return undefined;
    });
  }
  async function probe(session: string) {
    const outcome = await until(`the Dispatch entry subscribed to ${session}`, async () => {
      if (child.exitCode !== null) throw new Error(`entry exited with ${child.exitCode}`);
      try {
        return await owner.server.deliver(session, "probe", {
          type: "person-turn",
          session: "other",
        });
      } catch (e) {
        if (e instanceof HostAbiDeliveryError && e.code === "NO_SUBSCRIBER") return undefined;
        throw e;
      }
    });
    expect(outcome.id).toBe("probe");
    expect(outcome.accepted).toBe(false);
    expect(outcome.result).toMatchObject({
      kind: "refused",
      messageId: "probe",
      reason: "wrong session",
    });
  }
  const register = async (session: string, folder = session) => {
    const cwd = join(home, folder);
    await mkdir(cwd, { recursive: true });
    return owner.register(
      {
        session_id: session,
        codex_home: join(home, "user-" + folder),
        cwd,
        transcript_path: join(cwd, "rollout.jsonl"),
      },
      true,
      async () => {}
    );
  };
  async function check(id: number, thread: string, folder?: string) {
    const call = await request(id, "tools/call", {
      name: "dispatch",
      _meta: { threadId: thread },
      arguments: { args: ["--help"] },
    });
    const text = call.result.content[0].text;
    if (folder === undefined) {
      expect(call.result.isError).toBe(true);
      expect(text).toContain("not registered");
      return;
    }
    expect(text).toBe(
      JSON.stringify([thread, join(home, "user-" + folder), join(home, folder)]) + "\n[exit 0]"
    );
  }
  try {
    const init = await request(1, "initialize", {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "test", version: "1.0" },
    });
    expect(init.result.serverInfo.name).toBe("codex-dispatch");
    child.stdin.write(
      JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" }) + "\n"
    );
    const list = await request(2, "tools/list", {});
    expect(list.result.tools.map((tool: { name: string }) => tool.name)).toContain("dispatch");
    await check(3, "unknown");
    await register("initial");
    await probe("initial");
    await check(4, "initial", "initial");
    const call = async (id: number, args: string[]) => {
      const response = await request(id, "tools/call", {
        name: "dispatch",
        _meta: { threadId: "initial" },
        arguments: { args },
      });
      return response.result;
    };
    const refused: [string[], string][] = [
      [["issue", "close"], "Legion daemon"],
      [["plan", "register"], "Legion daemon"],
      [["task", "take"], "Legion daemon"],
      [["task", "start", "extra"], "does not accept extra arguments"],
      [["task start"], "separate element"],
      [["start-task"], "task start"],
      [["api", "--method=POST"], "not allowed"],
      [["result", "--project-file", "x"], "not allowed"],
    ];
    const errors = [];
    let n = 10;
    for (const [args, message] of refused) {
      const answer = await call(++n, args);
      if (answer.isError !== true || !answer.content[0].text.includes(message))
        errors.push(args[0]);
    }
    await writeFile(join(home, "initial", ".env"), "INHERITED_FROM_WORKSPACE=1\n");
    for (const args of [
      ["task", "start"],
      ["agent"],
      ["report"],
      ["declare-wait"],
      ["check"],
      ["requirement"],
      ["milestone"],
      ["--help"],
    ]) {
      const answer = await call(++n, args);
      if (answer.isError === true || !answer.content[0].text.endsWith("[exit 0]"))
        errors.push(args[0]);
    }
    expect(errors).toEqual([]);
    const moved = join(home, "moved");
    await mkdir(moved);
    await writeFile(
      join(home, "initial", "rollout.jsonl"),
      JSON.stringify({ type: "turn_context", payload: { cwd: moved } }) + "\n"
    );
    const answer = await call(++n, ["--help"]);
    expect(answer.content[0].text).toBe(
      JSON.stringify(["initial", join(home, "user-initial"), moved]) + "\n[exit 0]"
    );
    const revoke = await register("later");
    await probe("later");
    const side = randomUUID();
    const sideHome = join(home, "user-side");
    const stamp = new Date().toISOString().slice(0, 19).replaceAll(":", "-");
    const directory = join(sideHome, "sessions", ...stamp.slice(0, 10).split("-"));
    const filename = `rollout-${stamp}-${side}.jsonl`;
    const sideWork = join(home, "side-work");
    await mkdir(directory, { recursive: true });
    await mkdir(sideWork);
    await writeFile(
      join(directory, filename),
      [
        { type: "session_meta", payload: { id: side } },
        { type: "turn_context", payload: { cwd: moved } },
        { type: "turn_context", payload: { cwd: sideWork } },
        { type: "turn_start", payload: { cwd: moved } },
      ].map((row) => JSON.stringify(row)).join("\n") + "\n"
    );
    owner.register(
      { session_id: side, codex_home: sideHome, cwd: home, transcript_path: join(home, filename) },
      true,
      async () => {}
    );
    await probe(side);
    const [, original, childCall] = await Promise.all([
      check(5, "later", "later"),
      call(6, ["--help"]),
      request(++n, "tools/call", {
        name: "dispatch",
        _meta: { threadId: side },
        arguments: { args: ["--help"] },
      }),
    ]);
    expect(original.content[0].text).toBe(answer.content[0].text);
    expect(childCall.result.content[0].text).toBe(
      JSON.stringify([side, sideHome, sideWork]) + "\n[exit 0]"
    );
    await register("later", "rebound");
    revoke();
    await probe("later");
    await check(7, "later", "rebound");
    await owner.stop();
    owner = await createOwner();
    await register("later", "standby");
    await probe("later");
    await check(8, "later", "standby");
    await check(9, "initial");
    await check(++n, side);
  } finally {
    child.stdin.end();
    if (child.exitCode === null) child.kill("SIGTERM");
    await child.exited;
    await consume;
    await stderr;
    await owner.stop();
    await rm(home, { recursive: true, force: true });
  }
});
