import { expect, test } from "bun:test";
import { once } from "node:events";
import { readFile, rename, rm, writeFile } from "node:fs/promises";
import type { AddressInfo } from "node:net";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { createModelProxy } from "./session-model-proxy";

const scratch = temporaryDirectories("session-model-proxy");

for (const { authHeader, base, call, clientKey, first, second } of [
  {
    authHeader: "x-api-key",
    base: "/anthropic",
    call: "/v1/messages?beta=true",
    clientKey: "local-test-key",
    first: "token-one",
    second: "token-two",
  },
  {
    authHeader: "authorization",
    base: "/v1",
    call: "/responses",
    clientKey: "Bearer local-test-key",
    first: "Bearer token-one",
    second: "Bearer token-two",
  },
] as const) {
  test(`refreshes the projected token on every ${authHeader} request`, async () => {
    const dir = scratch(authHeader);
    const tokenFile = join(dir, "token");
    const log = join(dir, "requests.jsonl");
    await writeFile(tokenFile, "token-one\n");
    const seen: unknown[] = [];
    const upstream = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      async fetch(request) {
        const url = new URL(request.url);
        seen.push({
          path: url.pathname + url.search,
          authorization: request.headers.get("authorization"),
          apiKey: request.headers.get("x-api-key"),
          body: await request.json(),
        });
        return new Response("data: fixture event\n\n", {
          headers: { "content-type": "text/event-stream" },
        });
      },
    });
    const proxy = createModelProxy(
      new URL(base, upstream.url),
      { tokenFile, localKey: "local-test-key", authHeader },
      log
    );
    try {
      const listening = once(proxy, "listening");
      proxy.listen(0, "127.0.0.1");
      await listening;
      const modelURL = `http://127.0.0.1:${(proxy.address() as AddressInfo).port}${call}`;
      const send = (headers: HeadersInit) =>
        fetch(modelURL, { method: "POST", headers, body: '{"model":"fixture"}' });
      expect((await send({ authorization: "Bearer wrong-key" })).status).toBe(401);
      const clientHeader = { [authHeader]: clientKey };
      const before = await send(clientHeader);
      expect(before.status).toBe(200);
      expect(await before.text()).toBe("data: fixture event\n\n");
      await writeFile(`${tokenFile}.next`, "token-two\n");
      await rename(`${tokenFile}.next`, tokenFile);
      const after = await send({
        authorization: "Bearer local-test-key",
        "x-api-key": "do-not-forward",
      });
      expect(after.status).toBe(200);
      expect(await after.text()).toBe("data: fixture event\n\n");
      await rm(tokenFile);
      const missing = await send(clientHeader);
      expect(missing.status).toBe(503);
      expect(await missing.text()).not.toContain(tokenFile);
      expect(seen).toEqual(
        [first, second].map((credential) => ({
          path: base + call,
          authorization: authHeader === "authorization" ? credential : null,
          apiKey: authHeader === "x-api-key" ? credential : null,
          body: { model: "fixture" },
        }))
      );
      const evidence = await readFile(log, "utf8");
      const lines = evidence.trim().split("\n");
      expect(lines.map((line) => JSON.parse(line).status)).toEqual([200, 200]);
      for (const secret of ["local-test-key", "token-one", "token-two", "do-not-forward"]) {
        expect(evidence).not.toContain(secret);
      }
    } finally {
      proxy.closeAllConnections();
      proxy.close();
      await upstream.stop(true);
    }
  });
}
