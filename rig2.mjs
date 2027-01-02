// Serves a build from DIST; each /api GET is answered from DATA, and read once from production through `dispatch proxy` when DATA lacks it.
import { createHash } from "node:crypto";
import { existsSync, readFileSync, statSync, writeFileSync, appendFileSync, mkdirSync } from "node:fs";
import http from "node:http";
import { live } from "./live.mjs";
export { subscribed } from "./live.mjs";
import { extname, join, normalize } from "node:path";
import { createRequire } from "node:module";
const require = createRequire(`${process.env.PW_ROOT}/package.json`);
const engines = require("@playwright/test");
const engine = engines[process.env.ENGINE ?? "chromium"];
const { DATA, DIST, OUT, DISPATCH_PROXY_SOCKET: socketPath } = process.env;
mkdirSync(DATA, { recursive: true });
mkdirSync(OUT, { recursive: true });
export const out = OUT;
const own = `/${/assets\/index-[^"]+\.js/.exec(readFileSync(join(DIST, "index.html"), "utf8"))[0]}`;
const TYPES = { ".css": "text/css", ".html": "text/html", ".js": "text/javascript", ".json": "application/json", ".png": "image/png", ".svg": "image/svg+xml", ".woff2": "font/woff2" };
export const asked = [];
export const fromProduction = [];
const fromSocket = (path) => new Promise((done, fail) => http.get({ headers: { accept: "application/json" }, path, socketPath }, (got) => { const all = []; got.on("data", (d) => all.push(d)); got.on("end", () => done({ body: Buffer.concat(all), status: got.statusCode })); }).on("error", fail));
const server = http.createServer(async (ask, answer) => {
  const json = (status, body) => answer.writeHead(status, { "content-type": "application/json" }).end(JSON.stringify(body));
  const path = ask.url.split("?")[0];
  if (path === "/auth/whoami") return json(200, { event_head: "0", kind: "user", login: "infra-10522-tester@example.invalid", origins: [] });
  if (path === "/api/v1/me/state") return json(200, {});
  if (path === "/api/v2/dashboard-builds") return json(200, { items: [{ entry: own, serving: true }], limit: 50, offset: 0, total: 1 });
  if (ask.method !== "GET") return json(403, { code: "NOT_SENT", error: "the look is read only" });
  if (path.startsWith("/api/")) {
    const name = join(DATA, createHash("sha256").update(ask.url).digest("hex").slice(0, 20));
    if (!existsSync(name)) {
      if (!socketPath) return json(503, { code: "NOT_RECORDED", error: "no recorded answer" });
      const got = await fromSocket(ask.url);
      writeFileSync(name, got.body);
      writeFileSync(`${name}.status`, String(got.status));
      appendFileSync(join(DATA, "index.txt"), `${name.split("/").at(-1)} ${got.status} ${got.body.length} ${ask.url.slice(0, 300)}\n`);
      fromProduction.push(ask.url);
    }
    const body = readFileSync(name);
    const status = Number(readFileSync(`${name}.status`, "utf8"));
    asked.push({ at: Date.now(), bytes: body.length, path: ask.url, status });
    return answer.writeHead(status, { "content-type": "application/json" }).end(body);
  }
  let file = normalize(join(DIST, path));
  if (!file.startsWith(DIST) || !existsSync(file) || statSync(file).isDirectory()) file = join(DIST, "index.html");
  return answer.writeHead(200, { "content-type": TYPES[extname(file)] ?? "application/octet-stream" }).end(readFileSync(file));
});
live(server);
await new Promise((done) => server.listen(0, "127.0.0.1", done));
export const origin = `http://127.0.0.1:${server.address().port}`;
const browser = await engine.launch();
export const end = async () => { await browser.close(); server.close(); server.closeAllConnections(); };
export async function open(width, clock) {
  const phone = process.env.TOUCH ? process.env.TOUCH === "1" : width < 600;
  const context = await browser.newContext({ deviceScaleFactor: Number(process.env.SCALE ?? (phone ? 2 : 1)), hasTouch: phone, isMobile: phone, serviceWorkers: "block", viewport: { height: phone ? 844 : 900, width } });
  if (clock) await context.clock.setFixedTime(new Date(clock));
  await context.addInitScript(() => {
    window.longTasks = [];
    new PerformanceObserver((list) => { for (const one of list.getEntries()) window.longTasks.push([Math.round(one.startTime), Math.round(one.duration)]); }).observe({ entryTypes: ["longtask"] });
  });
  const page = await context.newPage();
  const errors = [];
  page.on("pageerror", (error) => errors.push(error.message));
  return { context, errors, page };
}
export const ROW = "tr[data-issue-row]";
/** The height of each drawn row, the lines of its key and its title, and where the table and its pager end. */
export const measure = (page) => page.evaluate((row) => {
  const lines = (node) => {
    const spans = [];
    const walk = document.createTreeWalker(node, NodeFilter.SHOW_TEXT);
    while (walk.nextNode()) {
      const text = walk.currentNode;
      if (!text.data.trim() || text.parentElement.closest(".sr-only")) continue;
      const range = document.createRange();
      range.selectNodeContents(text);
      let clip = text.parentElement;
      while (clip && clip !== node && getComputedStyle(clip).overflow !== "hidden") clip = clip.parentElement;
      const edge = (clip ?? node).getBoundingClientRect();
      for (const r of range.getClientRects()) if (r.width > 1 && r.height > 1 && r.top < edge.bottom - 3 && r.bottom > edge.top + 3) spans.push([r.top, r.bottom]);
    }
    spans.sort((x, y) => x[0] - y[0]);
    let count = 0;
    let middle = -1e9;
    for (const [top, bottom] of spans) {
      const mid = (top + bottom) / 2;
      if (mid - middle > 8) { count += 1; middle = mid; }
    }
    return count;
  };
  const first = document.querySelector(row);
  let box = first?.closest("table")?.parentElement;
  while (box && !/auto|scroll/.test(getComputedStyle(box).overflowY)) box = box.parentElement;
  const edge = box.getBoundingClientRect();
  const head = box.querySelector("thead").getBoundingClientRect();
  const names = [...box.querySelectorAll("thead tr:last-child th")].map((th) => th.innerText.trim().split("\n")[0]);
  const at = names.indexOf("Key");
  const rows = [...document.querySelectorAll(row)].map((one) => {
    const r = one.getBoundingClientRect();
    const all = [...one.querySelectorAll(":scope > td, :scope > th")];
    const link = all[at]?.querySelector("a");
    return { cells: Object.fromEntries(all.map((cell, i) => [names[i] || String(i), lines(cell)]).filter(([, n]) => n > 1)), height: Math.round(r.height * 10) / 10, key: link?.getAttribute("aria-label") ?? link?.innerText.trim(), keyLines: link ? lines(link) : 0, keyTop: link && Math.round(link.getBoundingClientRect().height), priority: all[names.indexOf("Priority")]?.innerText.replace(/\s+/g, " ").slice(0, 24), whole: r.top >= head.bottom - 1 && r.bottom <= edge.bottom + 1 };
  });
  const pager = [...document.querySelectorAll("button")].find((b) => /Next/.test(b.innerText))?.getBoundingClientRect();
  return { box: [Math.round(edge.top), Math.round(edge.bottom)], foot: pager && Math.round(pager.bottom), page: [document.documentElement.clientHeight, document.documentElement.scrollHeight], rows };
}, ROW);
/** Every row of the page, the drawn rows gathered while its box scrolls to the end. */
export const measureAll = async (page) => {
  const rows = new Map();
  const move = (start) => page.evaluate(([row, top]) => {
    let box = document.querySelector(row).closest("table").parentElement;
    while (!/auto|scroll/.test(getComputedStyle(box).overflowY)) box = box.parentElement;
    box.scrollTop = top ? 0 : box.scrollTop + box.clientHeight * 0.6;
    return box.scrollTop + box.clientHeight >= box.scrollHeight - 2;
  }, [ROW, start]);
  const shown = await measure(page);
  for (let last = false, step = 0; step < 90; step += 1) {
    for (const one of (await measure(page)).rows) rows.set(one.key, one);
    if (last) break;
    last = await move(false);
    await page.waitForTimeout(120);
  }
  await move(true);
  await page.waitForTimeout(200);
  return { ...shown, all: [...rows.values()], rows: shown.rows };
};
export const picture = (page, name) => page.screenshot({ mask: [page.locator('aside a[href^="/projects/"], nav a[href^="/projects/"]:not([role=tab])')], maskColor: "#1e293b", path: `${OUT}/${name}.png` });
