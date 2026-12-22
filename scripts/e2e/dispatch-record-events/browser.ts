// run.sh's browser mode: alice opens the project list and the board in Chromium and reads the
// unread dot of two issues she read (acc.ts browser-seed): one that got only the Legion daemon's
// record writes since, and one that got bob's message. Then a step write and a message land while
// her board is open. --expect records-dark (the default) is the rule of a build whose records never
// move last_seq: the issue with record writes only shows no dot, before and after the live step
// write, and bob's live message lights it without a reload. --expect records-lit is the rule of a
// build whose records move last_seq, which the negative control's server and web build show.
//
//   bun browser.ts --dispatch <url> --nats <url> --bus <bus.jsonl> --state <state.json> \
//     --expect records-dark|records-lit --evidence <dir>
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { parseArgs } from "node:util";

import type { BrowserType } from "@playwright/test";

// Playwright is the dashboard package's dependency, so it resolves from there
// (issue-create-clients.ts loads it the same way).
const { chromium }: { chromium: BrowserType } = createRequire(
  new URL("../../../packages/dispatch/package.json", import.meta.url)
)("@playwright/test");

const { values } = parseArgs({
  options: {
    bus: { type: "string" },
    dispatch: { type: "string" },
    evidence: { type: "string" },
    expect: { type: "string" },
    nats: { type: "string" },
    state: { type: "string" },
  },
});
const base = values.dispatch ?? "";
const stateFile = values.state ?? "";
const evidence = values.evidence ?? ".";
const expect = values.expect ?? "records-dark";
if (expect !== "records-dark" && expect !== "records-lit")
  throw new Error(`--expect is records-dark or records-lit, not ${expect}`);
const state = JSON.parse(readFileSync(stateFile, "utf8"));
const { quiet, loud } = state.keys as { quiet: string; loud: string };
const project = quiet.slice(0, quiet.indexOf("-"));

let failures = 0;
function check(name: string, ok: boolean, detail: unknown): void {
  console.log(
    `${ok ? "ok  " : "FAIL"} ${name}: ${typeof detail === "string" ? detail : JSON.stringify(detail)}`
  );
  if (!ok) failures++;
}

// phase runs one of acc.ts's browser phases against the same server and state.
async function phase(name: string): Promise<boolean> {
  const child = Bun.spawn(
    [
      "bun",
      `${import.meta.dir}/acc.ts`,
      name,
      "--dispatch",
      base,
      "--nats",
      values.nats ?? "",
      "--bus",
      values.bus ?? "",
      "--state",
      stateFile,
    ],
    { stderr: "inherit", stdout: "inherit" }
  );
  return (await child.exited) === 0;
}

const browser = await chromium.launch({ headless: true });
const page = await (await browser.newContext({ baseURL: base })).newPage();
const pageErrors: string[] = [];
let loads = 0;
let listingReads = 0;
page.on("pageerror", (error) => pageErrors.push(String(error).slice(0, 300)));
page.on("load", () => loads++);
page.on("request", (request) => {
  if (request.method() === "GET" && new URL(request.url()).pathname === "/api/v1/issues")
    listingReads++;
});
const wantQuiet = expect === "records-dark" ? 0 : 1;
try {
  await page.goto("/auth/_dev/signin?login=alice");
  await page.goto(`/projects/${project}`);
  const row = (key: string) =>
    page.getByRole("row", { exact: true, name: `${key} ${state[key].title}` });
  for (const key of [quiet, loud]) await row(key).waitFor({ timeout: 30_000 });
  await page.waitForTimeout(2000);
  const listDots = {
    loud: await row(loud).locator('[title="Unread"]').count(),
    quiet: await row(quiet).locator('[title="Unread"]').count(),
  };
  await page.screenshot({ fullPage: true, path: `${evidence}/list-${expect}.png` });
  check(
    `project list: ${quiet} (read, then record writes only) shows ${wantQuiet} dot; ${loud} (read, then bob's message) shows one`,
    listDots.quiet === wantQuiet && listDots.loud === 1,
    listDots
  );

  await page.getByRole("button", { name: "Board" }).click();
  const card = (key: string) => page.getByRole("article", { name: `${key} ${state[key].title}` });
  await card(quiet).waitFor({ timeout: 15_000 });
  const boardDots = {
    loud: await card(loud).locator('[title="Unread"]').count(),
    quiet: await card(quiet).locator('[title="Unread"]').count(),
  };
  await page.screenshot({ fullPage: true, path: `${evidence}/board-${expect}.png` });
  check(
    `board: ${quiet} shows ${wantQuiet} dot, ${loud} shows one`,
    boardDots.quiet === wantQuiet && boardDots.loud === 1,
    boardDots
  );

  const loadsBefore = loads;
  const readsBefore = listingReads;
  check("the live step write ran", await phase("browser-live"), "acc.ts browser-live");
  await page.waitForTimeout(5000);
  const afterStep = await card(quiet).locator('[title="Unread"]').count();
  await page.screenshot({ fullPage: true, path: `${evidence}/board-live-${expect}.png` });
  check(
    `board after a live step write: ${quiet} shows ${wantQuiet} dot, with no reload`,
    afterStep === wantQuiet && loads === loadsBefore,
    {
      dot: afterStep,
      listing_reads: listingReads - readsBefore,
      reloads: loads - loadsBefore,
    }
  );
  if (expect === "records-dark") {
    check("bob's live message ran", await phase("browser-loud"), "acc.ts browser-loud");
    const lit = await card(quiet)
      .locator('[title="Unread"]')
      .waitFor({ timeout: 10_000 })
      .then(
        () => true,
        () => false
      );
    await page.screenshot({ fullPage: true, path: `${evidence}/board-loud-${expect}.png` });
    check(
      `board after bob's live message on ${quiet}: the dot appears with no reload`,
      lit && loads === loadsBefore,
      { lit, reloads: loads - loadsBefore }
    );
  }
  check("no page error", pageErrors.length === 0, pageErrors);
} catch (error) {
  check("the browser run reached its end", false, String(error));
  await page
    .screenshot({ fullPage: true, path: `${evidence}/error-${expect}.png` })
    .catch(() => undefined);
} finally {
  await browser.close();
}
console.log(
  failures === 0 ? `PASS browser ${expect}` : `FAIL browser ${expect} (${failures} failed)`
);
process.exit(failures === 0 ? 0 : 1);
