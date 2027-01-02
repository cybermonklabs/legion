import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, watch } from "node:fs";
import { mkdir, readdir, readFile, stat, writeFile } from "node:fs/promises";
import { userInfo } from "node:os";
import { join, relative } from "node:path";
import {
  type DeviceLoginBroker,
  stubDeviceLoginBroker,
  writeDeviceLoginFile,
} from "@legion/cipher-client/test/device-logins";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import {
  CALLING_THREAD,
  dispatchAnswer,
  dispatchBundle,
  OTHER_THREAD,
  type StartedCodexServer,
  type StoppableServer,
  startedCodexServer,
} from "../test/command-rig";

async function fileDigests(directory: string): Promise<Record<string, string>> {
  const digests: Record<string, string> = {};
  for (const entry of await readdir(directory, { recursive: true, withFileTypes: true })) {
    if (!entry.isFile()) continue;
    const path = join(entry.parentPath, entry.name);
    digests[relative(directory, path)] = createHash("sha256")
      .update(await readFile(path))
      .digest("hex");
  }
  return digests;
}

describe("the routine refresh of the machine's existing device login through the dispatch tool", () => {
  const root = temporaryDirectory("codex-dispatch-refresh");
  const authorizations: string[] = [];
  let broker: DeviceLoginBroker | undefined;
  let own: StoppableServer | undefined;
  let server: StartedCodexServer | undefined;
  let outside = "";
  let loginFile = "";

  beforeAll(async () => {
    const home = join(root, "work");
    const pluginRoot = join(root, "plugin");
    outside = join(root, "outside");
    loginFile = join(outside, "legion", "device-login.json");
    await mkdir(join(pluginRoot, "dist"), { recursive: true });
    await mkdir(home, { recursive: true });
    broker = stubDeviceLoginBroker({ refreshOverlapMs: 2_000 });
    own = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        authorizations.push(request.headers.get("authorization") ?? "");
        return Response.json({ kind: "agent", owner: "ada@example.com", service: null });
      },
    });
    await writeDeviceLoginFile(loginFile, broker.url, {
      access_token: fixtureSecret("lapsed"),
      access_expires_at: new Date(Date.now() - 60_000).toISOString(),
    });
    await writeFile(join(outside, "legion", "other-shared.json"), "{}\n");
    const accountConfig = join(outside, "envoy.json");
    await writeFile(
      accountConfig,
      JSON.stringify({
        dispatch: { enabled: true, serverUrl: `http://127.0.0.1:${own.port}` },
        envoy: { enabled: false },
      })
    );
    await writeFile(
      join(pluginRoot, "dist", "dispatch.js"),
      `import ${JSON.stringify(dispatchBundle)};\n`
    );
    server = await startedCodexServer({
      name: "codex-dispatch-refresh-test",
      cwd: pluginRoot,
      env: {
        AGENT_SECRETS_DEVICE_LOGIN_FILE: loginFile,
        AGENT_SECRETS_MACHINE_IDENTITY: "device-login",
        AGENT_SECRETS_URL: broker.url,
        CODEX_HOME: join(root, "codex-home"),
        DISPATCH_STATE_DIR: join(root, "dispatch-state"),
        DISPATCH_TOKEN_BROKER: "1",
        ENVOY_CONFIG_FILE: accountConfig,
        HOME: home,
        PATH: process.env["PATH"] ?? "",
        PLUGIN_DATA: join(root, "plugin-data"),
        TMPDIR: root,
      },
    });
  }, 150_000);

  afterAll(async () => {
    await server?.close();
    own?.stop(true);
    broker?.stop();
  }, 150_000);

  const whoami = (threadId: string) => dispatchAnswer(server?.client, ["whoami"], { threadId });

  async function lapse() {
    const saved = JSON.parse(await readFile(loginFile, "utf8"));
    await writeFile(
      loginFile,
      JSON.stringify({ ...saved, access_expires_at: new Date(Date.now() - 60_000).toISOString() })
    );
    return saved;
  }

  async function binding() {
    const info = await stat(loginFile);
    const saved = JSON.parse(await readFile(loginFile, "utf8"));
    return {
      broker: saved.broker,
      credential: saved.credential_id,
      key: createHash("sha256").update(String(saved.key)).digest("hex"),
      mode: (info.mode & 0o777).toString(8),
      owner: info.uid,
    };
  }

  function outsideChanges(before: Record<string, string>, after: Record<string, string>) {
    const paths = [...new Set([...Object.keys(before), ...Object.keys(after)])].sort();
    return {
      added: paths.filter((path) => !(path in before)),
      changed: paths.filter(
        (path) => path in before && path in after && before[path] !== after[path]
      ),
      removed: paths.filter((path) => !(path in after)),
    };
  }

  function eachCallTraded(): boolean {
    const tradeTokens = broker?.tradeTokens ?? [];
    return (
      authorizations.length > 0 &&
      authorizations.every((header) => tradeTokens.some((token) => header === `DPoP ${token}`))
    );
  }

  test("refused proxy and login calls leave the expired sign-in and the caller's paths untouched", async () => {
    if (broker === undefined) throw new Error("not started");
    await lapse();
    const proxyRan = join(outside, "proxy-ran");
    const callerSocket = join(outside, "caller-path.sock");
    const rules = [
      {
        rule: "process",
        args: [
          "proxy",
          "--socket",
          join(outside, "p.sock"),
          "--",
          "/bin/sh",
          "-c",
          `echo ran > "${proxyRan}"`,
        ],
      },
      { rule: "host file", args: ["proxy", "--socket", callerSocket, "--", "/bin/true"] },
      { rule: "sign-in", args: ["login", "--device", "--person", "ada@example.com"] },
    ];
    for (const { rule, args } of rules) {
      const before = await fileDigests(outside);
      const mtimeBefore = (await stat(loginFile, { bigint: true })).mtimeNs;
      const seenBefore = {
        deviceGrants: broker.authorizations.length,
        refreshes: broker.refreshes.length,
        trades: broker.trades.length,
      };
      const appeared = new Set<string>();
      const watcher = watch(outside, (_event, name) => {
        if (name !== null) appeared.add(String(name));
      });
      let result: { isError: boolean; text: string };
      try {
        result = await dispatchAnswer(server?.client, args);
      } finally {
        watcher.close();
      }
      const after = await fileDigests(outside);

      expect({
        rule,
        appeared: [...appeared].sort(),
        callerPaths: [proxyRan, callerSocket].filter((path) => existsSync(path)),
        defaultSignIn: existsSync(join(root, "work", ".config", "legion", "device-login.json")),
        outside: outsideChanges(before, after),
        seen: {
          deviceGrants: broker.authorizations.length,
          refreshes: broker.refreshes.length,
          trades: broker.trades.length,
        },
        signInDigest: after["legion/device-login.json"],
        signInMtime: (await stat(loginFile, { bigint: true })).mtimeNs,
      }).toEqual({
        rule,
        appeared: [],
        callerPaths: [],
        defaultSignIn: false,
        outside: { added: [], changed: [], removed: [] },
        seen: seenBefore,
        signInDigest: before["legion/device-login.json"],
        signInMtime: mtimeBefore,
      });
      expect(result.isError).toBe(true);
      expect(result.text).toContain(JSON.stringify(args[0]));
      expect(result.text).toContain("[exit 2]");
    }
  });

  test("keeps the same sign-in and rewrites only its configured device-login file", async () => {
    if (broker === undefined) throw new Error("not started");
    const before = await fileDigests(outside);
    const bindingBefore = await binding();
    const loginBefore = await lapse();
    const result = await whoami(CALLING_THREAD);
    const loginAfter = JSON.parse(await readFile(loginFile, "utf8"));
    expect(await binding()).toEqual(bindingBefore);
    expect({ mode: bindingBefore.mode, owner: bindingBefore.owner }).toEqual({
      mode: "600",
      owner: userInfo().uid,
    });
    expect(outsideChanges(before, await fileDigests(outside))).toEqual({
      added: [],
      changed: ["legion/device-login.json"],
      removed: [],
    });
    expect({
      accessReplaced: loginAfter.access_token !== loginBefore.access_token,
      refreshRotated: loginAfter.refresh_token !== loginBefore.refresh_token,
      refreshed: broker.refreshes.length > 0,
      sameBroker: loginAfter.broker === loginBefore.broker,
      sameCredential: loginAfter.credential_id === loginBefore.credential_id,
      sameKey: loginAfter.key === loginBefore.key,
    }).toEqual({
      accessReplaced: true,
      refreshRotated: true,
      refreshed: true,
      sameBroker: true,
      sameCredential: true,
      sameKey: true,
    });
    expect(eachCallTraded()).toBe(true);
    expect({ isError: result.isError, stderr: server?.stderr() }).toMatchObject({ isError: false });
    expect(result.text).toContain(`Session ${CALLING_THREAD}`);
    expect(result.text).toContain("[exit 0]");
  });

  test("two refreshes at once leave one valid saved sign-in under the CLI's own lock", async () => {
    if (broker === undefined) throw new Error("not started");
    const bindingBefore = await binding();
    const lapsed = await lapse();
    const before = await fileDigests(outside);
    const refreshesBefore = broker.refreshes.length;
    const revokedBefore = broker.revokedTrades.length;
    const threads = [CALLING_THREAD, OTHER_THREAD];
    const results = await Promise.all(threads.map((thread) => whoami(thread)));
    const saved = JSON.parse(await readFile(loginFile, "utf8"));
    const presented = broker.refreshes
      .slice(refreshesBefore)
      .map((request) => request.form.get("refresh_token"));

    expect(outsideChanges(before, await fileDigests(outside))).toEqual({
      added: [],
      changed: ["legion/device-login.json"],
      removed: [],
    });
    expect(await binding()).toEqual(bindingBefore);
    expect(presented.length === 1 || presented.length === 2).toBe(true);
    expect({
      eachPresentedOnce: new Set(presented).size === presented.length,
      firstPresentedTheLapsedLogin: presented[0] === lapsed.refresh_token,
      refreshRotated: saved.refresh_token !== lapsed.refresh_token,
      savedIsLive: saved.access_token === broker.loginTokens.at(-1),
      sameBroker: saved.broker === lapsed.broker,
      sameCredential: saved.credential_id === lapsed.credential_id,
      sameKey: saved.key === lapsed.key,
      noRevokedTrade: broker.revokedTrades.length === revokedBefore,
    }).toEqual({
      eachPresentedOnce: true,
      firstPresentedTheLapsedLogin: true,
      refreshRotated: true,
      savedIsLive: true,
      sameBroker: true,
      sameCredential: true,
      sameKey: true,
      noRevokedTrade: true,
    });
    for (const [at, result] of results.entries()) {
      expect(result.isError).toBe(false);
      expect(result.text).toContain(`Session ${threads[at]}`);
      expect(result.text).toContain("[exit 0]");
    }

    const refreshesAfter = broker.refreshes.length;
    const tradesAfter = broker.trades.length;
    const check = await whoami("thread-check-3333");
    expect({
      noRefresh: broker.refreshes.length === refreshesAfter,
      noRevokedTrade: broker.revokedTrades.length === revokedBefore,
      traded: broker.trades.length > tradesAfter,
      eachCallTraded: eachCallTraded(),
    }).toEqual({ noRefresh: true, noRevokedTrade: true, traded: true, eachCallTraded: true });
    expect(check.isError).toBe(false);
    expect(check.text).toContain("[exit 0]");
  });
});
