import { createRequire } from "node:module";
import type { BrowserType } from "@playwright/test";

const LOAD_MS = 60_000;

const [address, person, executablePath, words, line] = process.argv.slice(2);
if (address === undefined || person === undefined || words === undefined || line === undefined) {
  console.error("usage: page.ts <address> <person> <chromium> <words of the comment> <line>");
  process.exit(2);
}

const require = createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url));
const { chromium }: { chromium: BrowserType } = require("@playwright/test");
const browser = await chromium.launch({ executablePath });
try {
  const context = await browser.newContext({
    extraHTTPHeaders: { "X-Dispatch-User": person },
    viewport: { height: 1000, width: 1280 },
  });
  const page = await context.newPage();
  await page.goto(address, { waitUntil: "domcontentloaded" });
  await page.getByText(words).first().waitFor({ timeout: LOAD_MS });
  const lines = page.getByText(line, { exact: true });
  await lines
    .first()
    .waitFor({ timeout: LOAD_MS })
    .catch(async () => console.error(await page.locator("main").innerText()));
  console.log(await lines.count());
} finally {
  await browser.close();
}
