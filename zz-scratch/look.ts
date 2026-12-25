// Drive a real build of the app in Chromium over the committed SPEC-1 recording, with the issue's
// count answered by this script, and measure the count's control in each state on both pages.
// usage: bun look.ts <dist> <out dir> <label>
import { mkdirSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { join, normalize } from "node:path";

import type { Browser, Page, Route, WebSocketRoute } from "@playwright/test";

interface Har {
  readonly log: {
    readonly entries: readonly {
      readonly request: { readonly method: string; readonly url: string };
      readonly response: { readonly content: { readonly encoding?: string; readonly text?: string } };
    }[];
  };
}
interface Launcher {
  launch(options: { args: string[]; executablePath?: string }): Promise<Browser>;
}
interface ClientFrame {
  readonly sub?: string;
  readonly type?: string;
  readonly view?: { readonly kind?: string };
}

const WS = process.env.WS ?? process.cwd();
const { chromium }: { chromium: Launcher } = createRequire(
  `${WS}/packages/dispatch/package.json`
)("@playwright/test");

const [dist, out, label] = process.argv.slice(2) as [string, string, string];
mkdirSync(out, { recursive: true });

const REC = `${WS}/packages/dispatch/e2e/__recordings__/stub/spec-primary`;
const har: Har = JSON.parse(
  readFileSync(
    `${REC}/issue-landing-keeps-spec-primary-and-puts-open-asks-in-needs-you.har`,
    "utf8"
  )
);
const LIVE = `${WS}/packages/contracts/fixtures/live`;
const OPENING: Readonly<Record<string, string>> = {
  agent: "agent",
  events: "events_start",
  timeline: "snapshot",
};
const fixtures = new Map<string, Record<string, unknown>>(
  ["agent", "events_start", "heartbeat", "snapshot"].map((name) => [
    name,
    JSON.parse(readFileSync(`${LIVE}/${name}.json`, "utf8")),
  ])
);

const byUrl = new Map<string, string>();
const byPath = new Map<string, string>();
for (const { request, response } of har.log.entries) {
  if (request.method !== "GET") continue;
  const url = new URL(request.url);
  const text =
    response.content.encoding === "base64"
      ? Buffer.from(response.content.text ?? "", "base64").toString()
      : (response.content.text ?? "");
  byUrl.set(url.pathname + url.search, text);
  byPath.set(url.pathname, text);
}

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch(request) {
    const file = join(dist, normalize(new URL(request.url).pathname));
    const seen = statSync(file, { throwIfNoEntry: false });
    return new Response(Bun.file(seen?.isFile() ? file : join(dist, "index.html")));
  },
});
const origin = `http://127.0.0.1:${server.port}`;
const ISSUE = "SPEC-1";
const CONTROL = "[data-referenced-by-control]";
const BOX = "[data-referenced-by-count-box]";

type Kind = "today" | "new";
type Count = number | null;
interface Screen {
  readonly name: string;
  readonly width: number;
  readonly height: number;
  readonly touch: boolean;
}
const SCREENS: Screen[] = [
  { height: 900, name: "1440", touch: false, width: 1440 },
  { height: 844, name: "390", touch: true, width: 390 },
  { height: 1100, name: "820-touch", touch: true, width: 820 },
];

const chrome = process.env.CHROME;
const browser = await chromium.launch({
  args: ["--no-sandbox"],
  ...(chrome === undefined ? {} : { executablePath: chrome }),
});
const rows: Record<string, unknown>[] = [];

async function open(kind: Kind, screen: Screen, first: Count, scheme: "light" | "dark") {
  const context = await browser.newContext({
    colorScheme: scheme,
    hasTouch: screen.touch,
    isMobile: screen.touch,
    locale: "en-US",
    timezoneId: "UTC",
    viewport: { height: screen.height, width: screen.width },
  });
  if (kind === "new") {
    await context.addInitScript(() => {
      window.localStorage.setItem("dispatch.issue.page:alice", "outline");
    });
  }
  const page = await context.newPage();
  page.setDefaultTimeout(20_000);
  let count = first;
  const notices: (() => void)[] = [];
  await page.routeWebSocket(/\/ws\//, (ws: WebSocketRoute) => {
    ws.onMessage((data) => {
      if (!String(data).startsWith("{")) return;
      const sent: ClientFrame = JSON.parse(String(data));
      if (sent.type === "heartbeat") ws.send(JSON.stringify(fixtures.get("heartbeat")));
      if (sent.type !== "subscribe") return;
      const opening = OPENING[sent.view?.kind ?? ""];
      if (opening !== undefined) {
        ws.send(JSON.stringify({ ...fixtures.get(opening), sub: sent.sub }));
      }
      if (sent.view?.kind === "backlink_count") {
        const frame = { issue: ISSUE, sub: sent.sub, type: "backlink_count" };
        ws.send(JSON.stringify({ ...frame, count }));
        notices.push(() => ws.send(JSON.stringify(frame)));
      }
    });
  });
  await page.route(/\/(api|auth)\//, async (route: Route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (request.method() !== "GET") return route.fulfill({ body: "{}", status: 200 });
    if (url.pathname === `/api/v1/issues/${ISSUE}`) {
      const body = JSON.parse(byPath.get(url.pathname) ?? "{}");
      return route.fulfill({ json: { ...body, referenced_by_count: count } });
    }
    if (url.pathname === "/api/v1/references") {
      const node = { id: ISSUE, issue_key: ISSUE, kind: "issue", parent: null };
      return route.fulfill({ json: { edges: [], node: { ...node, ref: `dispatch://${ISSUE}` } } });
    }
    const text = byUrl.get(url.pathname + url.search) ?? byPath.get(url.pathname);
    return text === undefined
      ? route.fulfill({ json: { code: "NOT_FOUND", error: "not recorded" }, status: 404 })
      : route.fulfill({ body: text, contentType: "application/json", status: 200 });
  });
  await page.goto(`${origin}/issues/${ISSUE}`);
  if (kind === "today") {
    const header = page.getByTestId("issue-header");
    await header.getByRole("button", { exact: true, name: "Details" }).click();
    await header.getByTestId("issue-details").waitFor();
  } else {
    await page.locator("[data-issue-page]").first().waitFor();
    await page.waitForTimeout(500);
    if (!(await page.locator(CONTROL).isVisible())) await page.keyboard.press("Shift+M");
  }
  await page.locator(CONTROL).waitFor();
  await page.evaluate(() => document.fonts.ready);
  return {
    close: () => context.close(),
    page,
    setCount: async (next: Count) => {
      count = next;
      for (const notify of notices) notify();
      const drawn = next === null ? "\u00a0" : kind === "today" ? String(next) : `(${next})`;
      await page.waitForFunction(
        ([selector, text]) => document.querySelector(selector)?.textContent === text,
        [BOX, drawn] as const
      );
    },
  };
}

const measure = (page: Page) =>
  page.evaluate(
    ([controlAt, boxAt]) => {
      const control = document.querySelector<HTMLElement>(controlAt);
      const box = document.querySelector<HTMLElement>(boxAt);
      if (control === null || box === null) throw new Error("no control");
      const rect = (element: Element) => {
        const { height, width, x, y } = element.getBoundingClientRect();
        return [x, y, width, height].map((n) => Math.round(n * 100) / 100);
      };
      const style = getComputedStyle(control);
      const before = getComputedStyle(control, "::before");
      const next =
        control.closest("[data-testid^='issue-details-']")?.nextElementSibling ??
        control.closest("[data-details-property], div.grid")?.nextElementSibling;
      return {
        box: rect(box),
        colour: style.color,
        control: rect(control),
        cursor: style.cursor,
        expanded: control.getAttribute("aria-expanded"),
        fill: style.backgroundColor,
        font: `${style.fontWeight} ${style.fontSize}/${style.lineHeight}`,
        name: control.getAttribute("aria-label"),
        next: next == null ? null : rect(next),
        tabIndex: control.tabIndex,
        tag: control.tagName,
        target: before.position === "absolute" ? [before.width, before.height] : null,
        text: control.textContent,
        underline: `${style.textDecorationLine} ${style.textDecorationColor}`,
      };
    },
    [CONTROL, BOX] as const
  );

async function shot(page: Page, kind: Kind, name: string) {
  const target =
    kind === "today"
      ? page.getByTestId("issue-details")
      : page.locator('[data-margin-section="references"]');
  await target.scrollIntoViewIfNeeded();
  await target.screenshot({ path: join(out, `${label}-${name}.png`) });
}

try {
  for (const screen of SCREENS) {
    const pictured = screen.name !== "820-touch";
    for (const kind of ["today", "new"] as const) {
      for (const first of [null, 0, 1] as Count[]) {
        const at = `${kind}-${screen.name}`;
        const view = await open(kind, screen, first, "light");
        const from = await measure(view.page);
        rows.push({ kind, screen: screen.name, state: `${first}`, ...from });
        if (pictured) await shot(view.page, kind, `${at}-${first}`);
        if (first === 0) {
          const zero = view.page.locator(CONTROL);
          const read = await zero.ariaSnapshot();
          await zero.click();
          const lists = await view.page
            .getByRole("region", { exact: true, name: "Referenced by" })
            .count();
          rows.push({ kind, lists, read, screen: screen.name, state: "0 pressed" });
        }
        for (const next of first === null ? [0, 1] : first === 0 ? [1, 12345] : [0, 1]) {
          const was = await measure(view.page);
          await view.setCount(next);
          const is = await measure(view.page);
          const moved = Math.max(
            ...is.control.map((n, i) => Math.abs(n - (was.control[i] ?? 0))),
            ...is.box.map((n, i) => Math.abs(n - (was.box[i] ?? 0)))
          );
          const state = `${was.text} -> ${is.text}`;
          rows.push({ kind, moved: Math.round(moved * 100) / 100, screen: screen.name, state, ...is });
        }
        if (first === 1) {
          const control = view.page.locator(CONTROL);
          await control.click();
          await view.page.getByRole("region", { exact: true, name: "Referenced by" }).waitFor();
          rows.push({ kind, screen: screen.name, state: "1 open", ...(await measure(view.page)) });
          if (pictured) await shot(view.page, kind, `${at}-1-open`);
          await control.click();
          await view.page.keyboard.press("Shift+Tab");
          await view.page.keyboard.press("Tab");
          const ring = await control.evaluate((element) => {
            const style = getComputedStyle(element);
            const { outlineColor, outlineOffset, outlineStyle, outlineWidth } = style;
            return {
              focused: document.activeElement === element,
              outline: `${outlineStyle} ${outlineWidth} ${outlineOffset} ${outlineColor}`,
              shadow: style.boxShadow,
            };
          });
          rows.push({ kind, ring, screen: screen.name, state: "1 focused" });
          if (pictured) await shot(view.page, kind, `${at}-1-focus`);
        }
        await view.close();
      }
      if (pictured) {
        const dark = await open(kind, screen, 0, "dark");
        rows.push({ kind, screen: screen.name, state: "dark 0", ...(await measure(dark.page)) });
        await dark.setCount(1);
        rows.push({ kind, screen: screen.name, state: "dark 1", ...(await measure(dark.page)) });
        await dark.close();
      }
    }
  }
} finally {
  writeFileSync(join(out, `${label}.jsonl`), `${rows.map((r) => JSON.stringify(r)).join("\n")}\n`);
  await browser.close();
  server.stop(true);
}
console.log(`${rows.length} rows`);
