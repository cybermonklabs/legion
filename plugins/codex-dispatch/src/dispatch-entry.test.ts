import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import {
  HOST_ABI_MAJOR,
  HostAbiDeliveryError,
  hostAbiPointerFilename,
  startHostAbiServer,
} from "@legion/host-abi";
import { until } from "@legion/test-fixtures/wait";
import { version } from "../package.json" with { type: "json" };

test("Dispatch follows a late registration and a replacement Envoy process with no session environment", async () => {
  const home = await mkdtemp(join(tmpdir(), "sub-"));
  const data = join(home, "dispatch");
  await mkdir(data);
  const pointerFile = join(home, "envoy", hostAbiPointerFilename(process.pid));
  async function createOwner() {
    const host = await startHostAbiServer({ hostPid: process.pid, pointerFile });
    host.onMethod("conversation", async (session) => ({ conversation: session }));
    return host;
  }
  let owner = await createOwner();
  const child = Bun.spawn(
    [process.execPath, "--no-install", resolve(import.meta.dir, "./dispatch-server.ts")],
    {
      cwd: resolve(import.meta.dir, ".."),
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      env: { HOME: home, TMPDIR: home, PATH: "/usr/local/bin:/usr/bin:/bin", PLUGIN_DATA: data },
    }
  );
  const errors = new Response(child.stderr).text();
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
        return await owner.deliver(session, "probe", { type: "person-turn", session: "other" });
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
  const register = (session: string) =>
    owner.register({ session, major: HOST_ABI_MAJOR, capabilities: ["person-turn"] });
  try {
    const init = await request(1, "initialize", {
      protocolVersion: "2025-06-18",
      capabilities: {},
      clientInfo: { name: "test", version: "1.0" },
    });
    expect(init.result.serverInfo).toMatchObject({ name: "codex-dispatch", version });
    child.stdin.write(
      JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" }) + "\n"
    );
    const list = await request(2, "tools/list", {});
    expect(list.result.tools.map((tool: { name: string }) => tool.name)).toContain("dispatch");
    register("initial");
    await probe("initial");
    register("later");
    await probe("initial");
    await probe("later");
    register("later");
    await probe("later");
    owner.unregister("later");
    await probe("initial");
    await owner.stop();
    owner = await createOwner();
    register("later");
    await probe("later");
  } finally {
    child.stdin.end();
    if (child.exitCode === null) child.kill("SIGTERM");
    await child.exited;
    await consume;
    await owner.stop();
    await rm(home, { recursive: true, force: true });
  }
  expect(await errors).not.toContain("Cannot find");
});
