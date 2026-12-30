import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { readdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { HostAbiClient } from "./client";
import { discoverSocketPath, findHostAbiPointerFile } from "./discover";
import { type HostAbiServer, startHostAbiServer } from "./server";
import { HOST_ABI_MAJOR, hostAbiPointerFilename } from "./types";

describe("discoverSocketPath", () => {
  const savedEnv: Record<string, string | undefined> = {};
  const envKeys = ["HOST_ABI_SOCKET", "HOST_ABI_POINTER_FILE", "CLAUDE_PLUGIN_DATA", "PLUGIN_DATA"];

  beforeAll(() => {
    for (const key of envKeys) savedEnv[key] = process.env[key];
  });

  afterEach(() => {
    for (const key of envKeys) {
      if (savedEnv[key] === undefined) delete process.env[key];
      else process.env[key] = savedEnv[key];
    }
  });

  test("HOST_ABI_SOCKET env takes precedence", async () => {
    process.env.HOST_ABI_SOCKET = "/tmp/fake.sock";
    const result = await discoverSocketPath();
    expect(result).toBe("/tmp/fake.sock");
  });

  test("HOST_ABI_POINTER_FILE env reads pointer file", async () => {
    delete process.env.HOST_ABI_SOCKET;
    const dir = mkdtempSync(join(tmpdir(), "discover-ptr-"));
    const pointerFile = join(dir, "pointer");
    const server = await startHostAbiServer({ hostPid: process.pid, socketDir: dir });
    writeFileSync(pointerFile, server.socketPath);

    process.env.HOST_ABI_POINTER_FILE = pointerFile;
    const result = await discoverSocketPath();
    expect(result).toBe(server.socketPath);
    await server.stop();
  });

  test("rejects pointer file with leading-zero PID", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;
    const dir = mkdtempSync(join(tmpdir(), "discover-leadzero-"));
    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: mkdtempSync(join(tmpdir(), "discover-leadzero-sock-")),
    });
    const badName = `host-abi.0${process.pid}.pointer`;
    writeFileSync(join(dir, badName), server.socketPath);

    const result = await findHostAbiPointerFile(dir);
    expect(result).toBeUndefined();
    await server.stop();
    rmSync(dir, { recursive: true, force: true });
  });

  test("rejects pointer whose content is a regular file, not a socket", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;
    const dir = mkdtempSync(join(tmpdir(), "discover-notsock-"));
    const regularFile = join(dir, "not-a-socket");
    writeFileSync(regularFile, "");
    writeFileSync(join(dir, hostAbiPointerFilename(process.pid)), regularFile);

    const result = await findHostAbiPointerFile(dir);
    expect(result).toBeUndefined();
    rmSync(dir, { recursive: true, force: true });
  });

  test("pointer with nonexistent parent directory is created on startup", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;
    const root = mkdtempSync(join(tmpdir(), "discover-nested-"));
    const nestedDir = join(root, "a", "b", "c");
    const pointerFile = join(nestedDir, hostAbiPointerFilename(process.pid));

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: mkdtempSync(join(tmpdir(), "discover-nested-sock-")),
      pointerFile,
    });
    server.register({ session: "nested-sess", major: HOST_ABI_MAJOR, capabilities: [] });

    expect(existsSync(nestedDir)).toBe(true);
    expect(existsSync(pointerFile)).toBe(true);

    const result = await discoverSocketPath(nestedDir);
    expect(result).toBe(server.socketPath);

    const client = new HostAbiClient({ socketPath: server.socketPath });
    const conn = await client.connect("nested-sess");
    conn.close();

    await server.stop();
    rmSync(root, { recursive: true, force: true });
  });

  test("prefers nearest ancestor when two valid ancestors share a directory", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;

    const root = mkdtempSync(join(tmpdir(), "discover-nearest-"));
    const dir = join(root, "data");
    mkdirSync(dir);

    const nearServer = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: mkdtempSync(join(root, "near-sock-")),
      pointerFile: join(dir, hostAbiPointerFilename(process.pid)),
    });
    const farServer = await startHostAbiServer({
      hostPid: process.ppid,
      socketDir: mkdtempSync(join(root, "far-sock-")),
      pointerFile: join(dir, hostAbiPointerFilename(process.ppid)),
    });
    try {
      nearServer.register({ session: "near-sess", major: HOST_ABI_MAJOR, capabilities: [] });
      farServer.register({ session: "far-sess", major: HOST_ABI_MAJOR, capabilities: [] });

      const farOnly = join(root, "far-only");
      mkdirSync(farOnly);
      writeFileSync(join(farOnly, hostAbiPointerFilename(process.ppid)), farServer.socketPath);
      expect(await findHostAbiPointerFile(farOnly)).toBeDefined();

      const pointer = await findHostAbiPointerFile(dir);
      expect(pointer).toBe(join(dir, hostAbiPointerFilename(process.pid)));

      const result = await discoverSocketPath(dir);
      expect(result).toBeDefined();
      expect(result).toBe(nearServer.socketPath);

      const client = new HostAbiClient({ socketPath: result as string });
      const conn = await client.connect("near-sess");
      conn.close();
    } finally {
      await nearServer.stop();
      await farServer.stop();
      rmSync(root, { recursive: true, force: true });
    }
  });

  describe("two simultaneous hosts (Claude Code sessions)", () => {
    let serverA: HostAbiServer;
    let serverB: HostAbiServer;
    let dataDirA: string;
    let dataDirB: string;

    beforeAll(async () => {
      const parent = mkdtempSync(join(tmpdir(), "discover-claude-"));
      dataDirA = join(parent, "session-A");
      dataDirB = join(parent, "session-B");
      mkdirSync(dataDirA);
      mkdirSync(dataDirB);

      serverA = await startHostAbiServer({
        hostPid: process.pid,
        socketDir: mkdtempSync(join(tmpdir(), "discover-sockA-")),
        pointerFile: join(dataDirA, hostAbiPointerFilename(process.pid)),
      });
      serverA.onMethod("whoami", async () => "host-A");
      serverA.register({ session: "sess-A", major: HOST_ABI_MAJOR, capabilities: [] });

      serverB = await startHostAbiServer({
        hostPid: process.pid,
        socketDir: mkdtempSync(join(tmpdir(), "discover-sockB-")),
        pointerFile: join(dataDirB, hostAbiPointerFilename(process.pid)),
      });
      serverB.onMethod("whoami", async () => "host-B");
      serverB.register({ session: "sess-B", major: HOST_ABI_MAJOR, capabilities: [] });
    });

    afterAll(async () => {
      await serverA.stop();
      await serverB.stop();
    });

    test("session A's data directory discovers A's socket", async () => {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const result = await discoverSocketPath(dataDirA);
      expect(result).toBe(serverA.socketPath);
    });

    test("session B's data directory discovers B's socket", async () => {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const result = await discoverSocketPath(dataDirB);
      expect(result).toBe(serverB.socketPath);
    });

    test("A and B discover different sockets", async () => {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const resultA = await discoverSocketPath(dataDirA);
      const resultB = await discoverSocketPath(dataDirB);
      expect(resultA).not.toBe(resultB);
      expect(resultA).toBe(serverA.socketPath);
      expect(resultB).toBe(serverB.socketPath);
    });

    test("CLAUDE_PLUGIN_DATA env scopes to that session", async () => {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      process.env.CLAUDE_PLUGIN_DATA = dataDirA;
      const result = await discoverSocketPath();
      expect(result).toBe(serverA.socketPath);

      process.env.CLAUDE_PLUGIN_DATA = dataDirB;
      const result2 = await discoverSocketPath();
      expect(result2).toBe(serverB.socketPath);
    });
  });

  describe("same directory, two hosts with different pids", () => {
    const FIXTURE = resolve(import.meta.dir, "..", "test", "fixtures", "shared-dir-host.ts");
    let sharedDir: string;

    function startHost(dir: string) {
      return Bun.spawn(["bun", "run", FIXTURE], {
        env: { ...process.env, SHARED_DIR: dir },
        stdout: "pipe",
        stdin: "pipe",
        stderr: "pipe",
      });
    }

    type HostProc = ReturnType<typeof startHost>;

    interface HostHandle {
      proc: HostProc;
      info: { pid: number; session: string; socketPath: string };
      read: () => Promise<{ done: boolean; value: Uint8Array | undefined }>;
      buf: string;
    }

    async function readLine(h: HostHandle): Promise<string> {
      const decoder = new TextDecoder();
      while (true) {
        const nl = h.buf.indexOf("\n");
        if (nl >= 0) {
          const line = h.buf.slice(0, nl);
          h.buf = h.buf.slice(nl + 1);
          return line;
        }
        const { done, value } = await h.read();
        if (done) throw new Error("process exited before producing a line");
        h.buf += decoder.decode(value, { stream: true });
      }
    }

    async function send(h: HostHandle, cmd: string): Promise<void> {
      h.proc.stdin.write(`${cmd}\n`);
      await h.proc.stdin.flush();
    }

    async function spawnHost(dir: string): Promise<HostHandle> {
      const proc = startHost(dir);
      const reader = proc.stdout.getReader();
      const h: HostHandle = {
        proc,
        info: { pid: 0, session: "", socketPath: "" },
        read: () => reader.read(),
        buf: "",
      };
      try {
        h.info = JSON.parse(await readLine(h));
      } catch (err) {
        proc.kill();
        await proc.exited;
        throw err;
      }
      return h;
    }

    let hostA: HostHandle;
    let hostB: HostHandle;

    beforeAll(async () => {
      sharedDir = mkdtempSync(join(tmpdir(), "discover-shared-"));
      hostA = await spawnHost(sharedDir);
      hostB = await spawnHost(sharedDir);
    });

    afterAll(async () => {
      for (const h of [hostA, hostB]) {
        if (h == null) continue;
        try {
          if (!h.proc.killed && h.proc.exitCode === null) {
            h.proc.stdin.write("stop\n");
            await h.proc.stdin.flush();
          }
        } catch {}
        await h.proc.exited;
      }
      if (sharedDir) {
        try {
          rmSync(sharedDir, { recursive: true, force: true });
        } catch {}
      }
    });

    test("each host discovers only its own socket", async () => {
      await send(hostA, "discover");
      const resultA = JSON.parse(await readLine(hostA));
      expect(resultA.discovered).toBe(hostA.info.socketPath);

      await send(hostB, "discover");
      const resultB = JSON.parse(await readLine(hostB));
      expect(resultB.discovered).toBe(hostB.info.socketPath);
    });

    test("each host can connect through its own discovered socket", async () => {
      await send(hostA, "connect");
      const connA = JSON.parse(await readLine(hostA));
      expect(connA.connected).toBe(true);
      expect(connA.result.hostPid).toBe(hostA.info.pid);

      await send(hostB, "connect");
      const connB = JSON.parse(await readLine(hostB));
      expect(connB.connected).toBe(true);
      expect(connB.result.hostPid).toBe(hostB.info.pid);
    });

    test("after host A stops, host B still discovers and connects to its own socket", async () => {
      await send(hostA, "stop");
      const stopResult = JSON.parse(await readLine(hostA));
      expect(stopResult.stopped).toBe(true);
      await hostA.proc.exited;

      await send(hostB, "discover");
      const resultB = JSON.parse(await readLine(hostB));
      expect(resultB.discovered).toBe(hostB.info.socketPath);

      await send(hostB, "connect");
      const connB = JSON.parse(await readLine(hostB));
      expect(connB.connected).toBe(true);
      expect(connB.result.hostPid).toBe(hostB.info.pid);
    });
  });

  describe("Codex sibling directory walk", () => {
    let server: HostAbiServer;
    let pluginParent: string;
    let envoyDataDir: string;
    let dispatchDataDir: string;

    beforeAll(async () => {
      pluginParent = mkdtempSync(join(tmpdir(), "discover-codex-"));
      envoyDataDir = join(pluginParent, "codex-envoy-data");
      dispatchDataDir = join(pluginParent, "codex-dispatch-data");
      mkdirSync(envoyDataDir);
      mkdirSync(dispatchDataDir);

      server = await startHostAbiServer({
        hostPid: process.pid,
        socketDir: mkdtempSync(join(tmpdir(), "discover-codex-sock-")),
        pointerFile: join(envoyDataDir, hostAbiPointerFilename(process.pid)),
      });
      server.onMethod("ping", async () => "pong");
      server.register({ session: "thread-1", major: HOST_ABI_MAJOR, capabilities: [] });
    });

    afterAll(async () => {
      await server.stop();
    });

    test("dispatch plugin discovers envoy's socket via sibling walk", async () => {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const result = await discoverSocketPath(dispatchDataDir);
      expect(result).toBe(server.socketPath);
    });

    test("two Codex instances with different parents are isolated", async () => {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;

      const parent2 = mkdtempSync(join(tmpdir(), "discover-codex2-"));
      const envoy2Dir = join(parent2, "codex-envoy-data");
      const dispatch2Dir = join(parent2, "codex-dispatch-data");
      mkdirSync(envoy2Dir);
      mkdirSync(dispatch2Dir);

      const server2 = await startHostAbiServer({
        hostPid: process.pid,
        socketDir: mkdtempSync(join(tmpdir(), "discover-codex2-sock-")),
        pointerFile: join(envoy2Dir, hostAbiPointerFilename(process.pid)),
      });

      const result1 = await discoverSocketPath(dispatchDataDir);
      expect(result1).toBe(server.socketPath);

      const result2 = await discoverSocketPath(dispatch2Dir);
      expect(result2).toBe(server2.socketPath);

      expect(result1).not.toBe(result2);

      await server2.stop();
    });
  });

  describe("sibling walk prefers nearest ancestor across folders", () => {
    async function runSiblingTest(nearFirst: boolean) {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;

      const parent = mkdtempSync(join(tmpdir(), "discover-sib-order-"));
      const slotA = join(parent, "slot-a");
      const slotB = join(parent, "slot-b");
      const callerDir = join(parent, "caller");
      mkdirSync(slotA);
      mkdirSync(slotB);
      mkdirSync(callerDir);

      const order = (await readdir(parent)).filter((e) => e === "slot-a" || e === "slot-b");
      expect(order.length).toBe(2);
      const firstDir = join(parent, order[0]);
      const secondDir = join(parent, order[1]);

      const nearDir = nearFirst ? firstDir : secondDir;
      const farDir = nearFirst ? secondDir : firstDir;

      const nearServer = await startHostAbiServer({
        hostPid: process.pid,
        socketDir: mkdtempSync(join(parent, "near-sock-")),
        pointerFile: join(nearDir, hostAbiPointerFilename(process.pid)),
      });
      const farServer = await startHostAbiServer({
        hostPid: process.ppid,
        socketDir: mkdtempSync(join(parent, "far-sock-")),
        pointerFile: join(farDir, hostAbiPointerFilename(process.ppid)),
      });
      try {
        nearServer.register({ session: "near-sess", major: HOST_ABI_MAJOR, capabilities: [] });
        farServer.register({ session: "far-sess", major: HOST_ABI_MAJOR, capabilities: [] });

        expect(nearDir).toBe(nearFirst ? firstDir : secondDir);
        expect(farDir).toBe(nearFirst ? secondDir : firstDir);

        const result = await discoverSocketPath(callerDir);
        expect(result).toBeDefined();
        expect(result).toBe(nearServer.socketPath);

        const client = new HostAbiClient({ socketPath: result as string });
        const conn = await client.connect("near-sess");
        conn.close();
      } finally {
        await nearServer.stop();
        await farServer.stop();
        rmSync(parent, { recursive: true, force: true });
      }
    }

    test("far directory first in readdir order", async () => {
      await runSiblingTest(false);
    });

    test("near directory first in readdir order", async () => {
      await runSiblingTest(true);
    });
  });

  test("inner pointer in sibling beats outer pointer in calling directory", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;

    const parent = mkdtempSync(join(tmpdir(), "discover-mixed-"));
    const callerDir = join(parent, "caller");
    const siblingDir = join(parent, "sibling");
    mkdirSync(callerDir);
    mkdirSync(siblingDir);

    const outerServer = await startHostAbiServer({
      hostPid: process.ppid,
      socketDir: mkdtempSync(join(parent, "outer-sock-")),
      pointerFile: join(callerDir, hostAbiPointerFilename(process.ppid)),
    });
    const innerServer = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: mkdtempSync(join(parent, "inner-sock-")),
      pointerFile: join(siblingDir, hostAbiPointerFilename(process.pid)),
    });
    try {
      outerServer.register({ session: "outer-sess", major: HOST_ABI_MAJOR, capabilities: [] });
      innerServer.register({ session: "inner-sess", major: HOST_ABI_MAJOR, capabilities: [] });

      const outerOnly = join(parent, "outer-only");
      mkdirSync(outerOnly);
      writeFileSync(join(outerOnly, hostAbiPointerFilename(process.ppid)), outerServer.socketPath);
      expect(await findHostAbiPointerFile(outerOnly)).toBeDefined();

      const result = await discoverSocketPath(callerDir);
      expect(result).toBeDefined();
      expect(result).toBe(innerServer.socketPath);

      const client = new HostAbiClient({ socketPath: result as string });
      const conn = await client.connect("inner-sess");
      conn.close();
    } finally {
      await outerServer.stop();
      await innerServer.stop();
      rmSync(parent, { recursive: true, force: true });
    }
  });

  test("stale same-dir pointer falls through to valid sibling for same PID", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;

    const parent = mkdtempSync(join(tmpdir(), "discover-stale-alt-"));
    const callerDir = join(parent, "caller");
    const siblingDir = join(parent, "sibling");
    mkdirSync(callerDir);
    mkdirSync(siblingDir);

    const server = await startHostAbiServer({
      hostPid: process.pid,
      socketDir: mkdtempSync(join(parent, "sock-")),
      pointerFile: join(siblingDir, hostAbiPointerFilename(process.pid)),
    });
    try {
      server.register({ session: "live-sess", major: HOST_ABI_MAJOR, capabilities: [] });

      writeFileSync(join(callerDir, hostAbiPointerFilename(process.pid)), "/nonexistent.sock");

      const result = await discoverSocketPath(callerDir);
      expect(result).toBeDefined();
      expect(result).toBe(server.socketPath);

      const client = new HostAbiClient({ socketPath: result as string });
      const conn = await client.connect("live-sess");
      conn.close();
    } finally {
      await server.stop();
      rmSync(parent, { recursive: true, force: true });
    }
  });

  test("undefined when no pointer file exists", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;
    const parent = mkdtempSync(join(tmpdir(), "discover-empty-parent-"));
    const dir = join(parent, "data");
    mkdirSync(dir);
    try {
      const result = await discoverSocketPath(dir);
      expect(result).toBeUndefined();
    } finally {
      rmSync(parent, { recursive: true, force: true });
    }
  });
});
