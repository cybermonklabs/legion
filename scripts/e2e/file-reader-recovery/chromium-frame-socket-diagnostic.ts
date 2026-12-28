import { writeFile } from "node:fs/promises";
import { type Browser, chromium } from "@playwright/test";

import { buildChromiumNetlinkLibrary, chromiumLaunch, removeChromiumNetlinkLibrary } from "./chromium-network";

const frameBody = `<!doctype html><p id="outcome">pending</p><script>
  const outcome = document.querySelector('#outcome');
  setTimeout(() => { if (outcome.textContent === 'pending') outcome.textContent = 'timeout'; }, 5000);
  try {
    const socket = new WebSocket('ws://' + location.host + '/socket');
    socket.addEventListener('open', () => { outcome.textContent = 'open'; socket.close(); });
    socket.addEventListener('error', () => { outcome.textContent = 'refused'; });
  } catch (error) {
    outcome.textContent = error.name === 'SecurityError' ? 'blocked security error' : 'constructor failed';
  }
</script>`;
const frameAncestors = "frame-ancestors 'self'";
const restrictedPolicy = `sandbox allow-scripts; ${frameAncestors}`;
const relaxedPolicy = frameAncestors;
const modes = ["native", "fulfilled", "header-only"] as const;
const policies = ["restricted", "relaxed"] as const;
const trials = modes.flatMap((mode) => policies.map((policy) => ({ mode, policy })));
let parentSandbox = "";
let responsePolicy = restrictedPolicy;
let attempts = 0;
let originRefusals = 0;
let upgrades = 0;
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch(request, server) {
    const path = new URL(request.url).pathname;
    if (path === "/socket") {
      attempts += 1;
      if (request.headers.get("origin") !== server.url.origin) {
        originRefusals += 1;
        return new Response(null, { status: 403 });
      }
      if (server.upgrade(request)) {
        upgrades += 1;
        return;
      }
      return new Response(null, { status: 400 });
    }
    if (path === "/frame") {
      return new Response(frameBody, {
        headers: {
          "Content-Type": "text/html; charset=utf-8",
          "Content-Security-Policy": responsePolicy,
        },
      });
    }
    if (path === "/") {
      return new Response(`<!doctype html><iframe title="pair" sandbox="${parentSandbox}" src="/frame"></iframe>`, {
        headers: { "Content-Type": "text/html; charset=utf-8" },
      });
    }
    return new Response(null, { status: 404 });
  },
  websocket: { message() {} },
});

function networkError(message: string): string {
  return message.match(/\bERR_[A-Z_0-9]+\b/)?.[0] ??
    message.match(/Unexpected response code: \d{3}/)?.[0] ??
    (/local network access/i.test(message) ? "local network access" : "unclassified");
}

interface Observation {
  mode: (typeof modes)[number];
  policy: (typeof policies)[number];
  frameOrigin: string;
  outcome: string | null;
  responsePolicy: string | null;
  addresses: (string | null)[];
  errors: string[];
  statuses: number[];
  continued: boolean;
  attempts: number;
  originRefusals: number;
  upgrades: number;
}

const output: Observation[] = [];
let browser: Browser | undefined;
try {
  buildChromiumNetlinkLibrary();
  browser = await chromium.launch(chromiumLaunch());
  const origin = server.url.origin;
  const frameAddress = `${origin}/frame`;
  for (const { mode, policy } of trials) {
    const relaxed = policy === "relaxed";
    const expectedPolicy = relaxed ? relaxedPolicy : restrictedPolicy;
    parentSandbox = relaxed ? "allow-scripts allow-same-origin" : "allow-scripts";
    responsePolicy = mode === "native" ? expectedPolicy : restrictedPolicy;
    const before = { attempts, originRefusals, upgrades };
    const context = await browser.newContext();
    await context.route("**/*", (route) =>
      new URL(route.request().url()).origin === origin ? route.fallback() : route.abort()
    );
    try {
      const page = await context.newPage();
      const cdp = await context.newCDPSession(page);
      const addresses: (string | null)[] = [];
      const errors: string[] = [];
      const sockets = new Set<string>();
      const statuses: number[] = [];
      let continued = false;
      cdp.on("Network.responseReceived", ({ response }) => {
        if (response.url === frameAddress) addresses.push(response.remoteIPAddress ?? null);
      });
      cdp.on("Network.webSocketCreated", ({ requestId, url }) => {
        if (new URL(url).host === server.url.host) sockets.add(requestId);
      });
      cdp.on("Network.webSocketHandshakeResponseReceived", ({ requestId, response }) => {
        if (sockets.has(requestId)) statuses.push(response.status);
      });
      cdp.on("Network.webSocketFrameError", ({ requestId, errorMessage }) => {
        if (sockets.has(requestId)) errors.push(networkError(errorMessage));
      });
      cdp.on("Network.loadingFailed", ({ requestId, errorText, blockedReason }) => {
        if (sockets.has(requestId)) errors.push(blockedReason ?? networkError(errorText));
      });
      page.on("websocket", (socket) => {
        if (new URL(socket.url()).host === server.url.host) {
          socket.on("socketerror", (error) => errors.push(networkError(error)));
        }
      });
      await cdp.send("Network.enable");
      if (mode === "fulfilled") {
        await page.route(frameAddress, async (route) => {
          const response = await route.fetch({ maxRedirects: 0 });
          const headers = response.headers();
          headers["content-security-policy"] = expectedPolicy;
          await route.fulfill({ response, headers });
        });
      }
      if (mode === "header-only") {
        cdp.on("Fetch.requestPaused", async ({ requestId, responseStatusCode, responseHeaders }) => {
          try {
            await cdp.send("Fetch.continueResponse", {
              requestId,
              responseCode: responseStatusCode,
              responseHeaders: [
                ...(responseHeaders ?? []).filter(({ name }) => name.toLowerCase() !== "content-security-policy"),
                { name: "Content-Security-Policy", value: expectedPolicy },
              ],
            });
            continued = true;
          } catch {
            errors.push("header continuation rejected");
            await cdp.send("Fetch.continueRequest", { requestId });
          }
        });
        await cdp.send("Fetch.enable", { patterns: [{ urlPattern: frameAddress, requestStage: "Response" }] });
      }
      const frameResponse = page.waitForResponse((response) => response.url() === frameAddress);
      await page.goto(origin);
      const outcome = page.frameLocator('iframe[title="pair"]').locator("#outcome");
      await outcome.waitFor({ state: "attached" });
      const frame = page.frames().find((candidate) => candidate.url() === frameAddress);
      if (!frame) throw new Error("missing local frame");
      await frame.waitForFunction(() => document.getElementById("outcome")?.textContent !== "pending", undefined, { timeout: 7_000 });
      const observation = {
        mode,
        policy,
        frameOrigin: await frame.evaluate(() => window.origin),
        outcome: await outcome.textContent(),
        responsePolicy: await (await frameResponse).headerValue("content-security-policy"),
        addresses,
        errors,
        statuses,
        continued,
        attempts: attempts - before.attempts,
        originRefusals: originRefusals - before.originRefusals,
        upgrades: upgrades - before.upgrades,
      };
      output.push(observation);
      console.log(JSON.stringify(observation));
      if (observation.frameOrigin !== (relaxed ? origin : "null") ||
          observation.responsePolicy !== expectedPolicy ||
          (mode === "header-only" && !continued)) {
        throw new Error(`The ${mode}/${policy} frame did not receive its test policy`);
      }
      if (!relaxed && observation.upgrades !== 0) {
        throw new Error(`The restricted ${mode} frame opened a WebSocket`);
      }
      if (mode === "native" && relaxed &&
          (observation.outcome !== "open" || observation.upgrades !== 1)) {
        throw new Error("The native relaxed frame did not open its loopback WebSocket");
      }
    } finally {
      await context.close();
    }
  }
} finally {
  await writeFile("/work/out/chromium-frame-socket-diagnostic.json", JSON.stringify(output, null, 2));
  await browser?.close();
  server.stop(true);
  removeChromiumNetlinkLibrary();
}
