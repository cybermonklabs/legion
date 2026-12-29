import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { discoverSocketPath } from "./discover";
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
    let serverOwn: HostAbiServer;
    let serverOther: HostAbiServer;
    let sharedDir: string;

    beforeAll(async () => {
      sharedDir = mkdtempSync(join(tmpdir(), "discover-shared-"));

      serverOwn = await startHostAbiServer({
        hostPid: process.pid,
        socketDir: mkdtempSync(join(tmpdir(), "discover-own-sock-")),
        pointerFile: join(sharedDir, hostAbiPointerFilename(process.pid)),
      });
      serverOwn.register({ session: "sess-own", major: HOST_ABI_MAJOR, capabilities: [] });

      serverOther = await startHostAbiServer({
        hostPid: 2,
        socketDir: mkdtempSync(join(tmpdir(), "discover-other-sock-")),
        pointerFile: join(sharedDir, hostAbiPointerFilename(2)),
      });
      serverOther.register({ session: "sess-other", major: HOST_ABI_MAJOR, capabilities: [] });
    });

    afterAll(async () => {
      await serverOwn.stop();
      await serverOther.stop();
    });

    test("discovers only the ancestor host's socket", async () => {
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const result = await discoverSocketPath(sharedDir);
      expect(result).toBe(serverOwn.socketPath);
    });

    test("after ancestor host stops, stale pointer is removed", async () => {
      await serverOwn.stop();
      delete process.env.HOST_ABI_SOCKET;
      delete process.env.HOST_ABI_POINTER_FILE;
      const result = await discoverSocketPath(sharedDir);
      expect(result).toBeUndefined();

      serverOwn = await startHostAbiServer({
        hostPid: process.pid,
        socketDir: mkdtempSync(join(tmpdir(), "discover-own2-sock-")),
        pointerFile: join(sharedDir, hostAbiPointerFilename(process.pid)),
      });
      serverOwn.register({ session: "sess-own", major: HOST_ABI_MAJOR, capabilities: [] });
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

  test("undefined when no pointer file exists", async () => {
    delete process.env.HOST_ABI_SOCKET;
    delete process.env.HOST_ABI_POINTER_FILE;
    const dir = mkdtempSync(join(tmpdir(), "discover-empty-"));
    const result = await discoverSocketPath(dir);
    expect(result).toBeUndefined();
  });
});
