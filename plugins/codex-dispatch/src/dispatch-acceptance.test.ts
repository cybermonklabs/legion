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

test("a subscriber binds the actual Dispatch write to the saved thread, attempt, proof and timing", async () => {
  const home = await mkdtemp(join(tmpdir(), "sub-"));
  const data = join(home, "dispatch");
  await mkdir(data);
  const pointerFile = join(home, "envoy", hostAbiPointerFilename(process.pid));
  async function createOwner() {
    const host = await startHostAbiServer({ hostPid: process.pid, pointerFile });
    host.onMethod("conversation", async (session) => ({ conversation: session }));
    return host;
  }
  const owner = await createOwner();
  const writes: { path: string; method: string; key: string | null; body: unknown }[] = [];
  let change: Record<string, unknown> = {};
  const api = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const key = request.headers.get("Idempotency-Key");
      const path = new URL(request.url).pathname;
      writes.push({ path, method: request.method, key, body: await request.json() });
      const answer = {
        attempt: 4,
        session_id: "thread",
        accepted_at: new Date().toISOString(),
        accepted_as: "user_turn",
        body: "accepted words",
        delivery: "steer",
      };
      return Response.json(
        {
          ...answer,
          ...change,
          ...(path.includes("comments") ? { comment_id: "post" } : { message_id: "post" }),
        },
        { headers: { "Idempotency-Key": key ?? "" } }
      );
    },
  });
  const dispatchUrl = `http://127.0.0.1:${api.port}`;
  const child = Bun.spawn(
    [process.execPath, "--no-install", resolve(import.meta.dir, "./dispatch-server.ts")],
    {
      cwd: resolve(import.meta.dir, ".."),
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
      env: {
        HOME: home,
        TMPDIR: home,
        PATH: "/usr/local/bin:/usr/bin:/bin",
        PLUGIN_DATA: data,
        DISPATCH_URL: dispatchUrl,
        DISPATCH_TOKEN: "only-a-local-fixture",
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
    expect(init.result.serverInfo.name).toBe("codex-dispatch");
    child.stdin.write(
      JSON.stringify({ jsonrpc: "2.0", method: "notifications/initialized" }) + "\n"
    );
    const list = await request(2, "tools/list", {});
    expect(list.result.tools.map((tool: { name: string }) => tool.name)).toContain("dispatch");
    register("thread");
    await probe("thread");
    const saved = {
      key: crypto.randomUUID(),
      proof: "sample-proof",
      timing: { envoy_stored_at: new Date().toISOString(), plugin_receipt_to_accept_ms: 25 },
    };
    const delivery = {
      resource: "message",
      id: "post",
      body: "original",
      issueKey: null,
      replyFields: {},
      mode: "steer",
      attempt: 4,
    };
    const data = {
      type: "person-turn",
      session: "thread",
      conversation: "thread",
      content: "shown",
      envelopeSource: "dispatch",
      actor: { kind: "user", id: "reader" },
      delivery,
      request: saved,
    };
    const invalid: unknown[] = [
      { ...data, actor: { kind: "session", id: "agent" } },
      { ...data, actor: undefined },
      { ...data, envelopeSource: undefined },
      { ...data, conversation: "other" },
      { ...data, content: 42 },
      { ...data, request: undefined },
      { ...data, request: { ...saved, key: "" } },
      { ...data, request: { ...saved, proof: 7 } },
      {
        ...data,
        request: { ...saved, timing: { envoy_stored_at: "bad", plugin_receipt_to_accept_ms: -1 } },
      },
      ...[
        { attempt: 0 },
        { attempt: 1.2 },
        { resource: "unknown" },
        { body: 4 },
        { body: "!pwd" },
        { body: "/stop" },
        { replyFields: null },
        { issueKey: "DEMO-1" },
        { broadcastId: "broadcast" },
        { id: "other" },
        { resource: "comment", direct: true, replyFields: { target: "session:other" } },
      ].map((edit) => ({ ...data, delivery: { ...delivery, ...edit } })),
    ];
    invalid.push(
      { ...data, request: { ...saved, extra: true } },
      { ...data, request: { ...saved, timing: { ...saved.timing, extra: true } } },
      {
        ...data,
        delivery: {
          ...delivery,
          resource: "comment",
          direct: true,
          replyFields: { target: "session:thread", extra: "value" },
        },
      },
      { ...data, request: { ...saved, timing: { ...saved.timing, envoy_stored_at: "bad" } } },
      { ...data, actor: { ...data.actor, id: " " } },
      { ...data, delivery: { ...delivery, replyFields: { target: "session:other" } } },
      { ...data, actor: { ...data.actor, extra: 1 } },
      { ...data, frame: { storedAt: "bogus" } },
      { ...data, delivery: { ...delivery, mode: "btw" } },
      { ...data, request: { ...saved, proof: " " } }
    );
    for (const [index, bad] of invalid.entries()) {
      const answer = await owner.deliver("thread", "post", bad);
      expect({ accepted: answer.accepted, index }).toEqual({ accepted: false, index });
      expect(answer.result).toMatchObject({ kind: "refused", messageId: "post" });
    }
    expect(writes).toHaveLength(0);
    const comment = { ...saved, key: crypto.randomUUID(), proof: "comment-proof" };
    for (const resource of ["message", "comment"]) {
      const direct =
        resource === "message" ? {} : { direct: true, replyFields: { target: "session:thread" } };
      const result = await owner.deliver("thread", "post", {
        ...data,
        request: resource === "message" ? saved : comment,
        delivery: { ...delivery, ...direct, resource },
      });
      expect(result).toMatchObject({
        id: "post",
        accepted: true,
        result: {
          kind: "accepted",
          messageId: "post",
          attempt: 4,
          body: "accepted words",
          conversation: "thread",
          mode: "steer",
        },
      });
    }
    expect(writes).toEqual([
      {
        path: "/api/v1/messages/post/deliveries/4/accept",
        method: "POST",
        key: saved.key,
        body: {
          actor: { kind: "session", id: "thread" },
          first_handling: "sample-proof",
          ...saved.timing,
        },
      },
      {
        path: "/api/v2/comments/post/deliveries/4/state",
        method: "PUT",
        key: comment.key,
        body: {
          state: "accepted",
          actor: { kind: "session", id: "thread" },
          first_handling: "comment-proof",
          ...comment.timing,
        },
      },
    ]);
    for (const edit of [
      { attempt: 5 },
      { session_id: "another" },
      { accepted_as: "card" },
      { accepted_at: "" },
      { delivery: "aside" },
    ]) {
      change = edit;
      const answer = await owner.deliver("thread", "post", {
        ...data,
        request: { key: crypto.randomUUID() },
      });
      expect(answer.accepted).toBe(false);
      expect(typeof answer.result).toBe("string");
    }
    change = { withdrawn_at: new Date().toISOString() };
    const withdrawn = await owner.deliver("thread", "post", {
      ...data,
      request: { key: crypto.randomUUID() },
    });
    expect(withdrawn).toMatchObject({
      accepted: false,
      result: { kind: "withdrawn", attempt: 4, messageId: "post" },
    });
    expect(writes).toHaveLength(8);
  } finally {
    child.stdin.end();
    if (child.exitCode === null) child.kill("SIGTERM");
    await child.exited;
    await consume;
    await stderr;
    await owner.stop();
    api.stop(true);
    await rm(home, { recursive: true, force: true });
  }
});
