import { live } from "./live.mjs";
import http from "node:http";
import { createRequire } from "node:module";
const require = createRequire(`${process.env.PW_ROOT}/package.json`);
const engines = require("@playwright/test"); const engine = engines[process.env.ENGINE ?? "chromium"];
const socketPath = process.env.DISPATCH_PROXY_SOCKET;
const far = process.env.DISPATCH_URL;
export const out = process.env.OUT;
const target = new URL(far);
export const asked = [];
export const read = (path) => new Promise((done, fail) => http.get({ headers: { accept: "application/json" }, path, socketPath }, (got) => { const all = []; got.on("data", (d) => all.push(d)); got.on("end", () => done(Buffer.concat(all).toString())); }).on("error", fail));
const server = http.createServer((ask, answer) => {
  const json = (status, body) => answer.writeHead(status, { "content-type": "application/json" }).end(JSON.stringify(body));
  const path = ask.url.split("?")[0];
  if (path === "/auth/whoami") return json(200, { event_head: "0", kind: "user", login: "infra-10522-tester@example.invalid", origins: [] });
  if (path === "/api/v1/me/state") return json(200, {});
  if (ask.method !== "GET") return json(403, { code: "NOT_SENT", error: "the look is read only" });
  const api = path.startsWith("/api/");
  const headers = { accept: ask.headers.accept ?? "*/*", host: target.host };
  if (ask.headers["accept-encoding"]) headers["accept-encoding"] = ask.headers["accept-encoding"];
  if (ask.headers["if-none-match"]) headers["if-none-match"] = ask.headers["if-none-match"];
  const started = Date.now();
  const on = api ? { socketPath } : { host: target.hostname, port: target.port };
  const sent = http.request({ ...on, headers, method: "GET", path: ask.url }, (got) => {
    let bytes = 0;
    const kept = { ...got.headers }; delete kept["content-security-policy"]; delete kept["strict-transport-security"]; answer.writeHead(got.statusCode, kept);
    got.on("data", (part) => { bytes += part.length; });
    got.on("end", () => { if (api) asked.push({ bytes, coding: got.headers["content-encoding"] ?? "plain", ms: Date.now() - started, path: ask.url, status: got.statusCode }); });
    got.pipe(answer);
  });
  sent.on("error", () => answer.destroy());
  sent.end();
});
live(server);
await new Promise((done) => server.listen(0, "127.0.0.1", done));
export const origin = `http://127.0.0.1:${server.address().port}`;
export const browser = await engine.launch();
export const end = async () => { await browser.close(); server.close(); server.closeAllConnections(); };
export async function open(width) {
  const phone = width < 600;
  const context = await browser.newContext({ deviceScaleFactor: phone ? 2 : 1, hasTouch: phone, isMobile: phone, serviceWorkers: "block", viewport: { height: phone ? 844 : 900, width } });
  await context.addInitScript(() => {
    crypto.randomUUID ??= () => {
      const hex = [...crypto.getRandomValues(new Uint8Array(16))].map((b) => b.toString(16).padStart(2, "0")).join("");
      return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-4${hex.slice(13, 16)}-a${hex.slice(17, 20)}-${hex.slice(20)}`;
    };
    window.longTasks = [];
    new PerformanceObserver((list) => { for (const one of list.getEntries()) window.longTasks.push([Math.round(one.startTime), Math.round(one.duration)]); }).observe({ entryTypes: ["longtask"] });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  return { context, errors, page };
}
export const reads = () => asked.splice(0).filter(({ path }) => /\/v\d\/issues|\/plans|plan_facts/.test(path) && !path.includes("pinned")).map(({ bytes, coding, ms, path, status }) => `     ${status} ${ms} ms ${bytes} B ${coding} ${path.slice(0, 130)}${path.length > 130 ? `… (${path.length} letters)` : ""}`).join("\n");
export const picture = (page, name, options = {}) => page.screenshot({ mask: [page.locator('aside a[href^="/projects/"], nav a[href^="/projects/"]:not([role=tab])')], maskColor: "#1e293b", path: `${out}/${name}.png`, ...options });
