/** @stack real the parent's three pages and an agent's message round trip, timed with a
 *  generated document at the 1 MiB limit; copied into packages/dispatch/e2e/ by
 *  scripts/e2e/engine-limits-timing/run.sh and run alone, never a row of the browser suite */

/**
 * c-engine-limits' browser readings (scripts/e2e/docs/engine-limits-timing.md). One issue holds a
 * spec generated to just under the 1 MiB document limit; alice has a comment thread on it in her
 * Inbox; a live session's replay holds an assistant turn of that document's first 200,000 bytes.
 * Each page is read `SAMPLES` times cold (a new context, its first load) and `SAMPLES` times warm
 * (a reload in that context), as the time from the navigation's start to the page's first screen:
 * the issue page's document carrying its drawn mark, the Inbox's first row, and the live view's
 * assistant turn. A press is timed from its keydown to the frame after what it changed is in the
 * page: a character typed into the document, a row's selection to its reading pane, and a
 * character typed into the live view's composer. Then a person's Send in the live view is timed
 * to the listener's receipt of the message, and a frame the session publishes to its text drawn
 * in the live view. It asserts no bound: it records every sample and the 90th percentiles, in
 * `engine-limits-timing.json` and the log, for the check to judge.
 */
import { getSentMessages, listedSession, setLiveSessions } from "./agents";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifactText,
  publishAgentStreamFrame,
} from "./api";
import { connectedDot, documentEditor } from "./editor";
import { inboxPane } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { frontLiveView } from "./live-views";
import { type BrowserContext, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

function sampleCount(): number {
  const requested = process.env.ENGINE_LIMITS_SAMPLES;
  if (requested === undefined || requested === "") return 20;
  if (/^[0-9]+$/.test(requested) && Number(requested) >= 1) return Number(requested);
  throw new Error(`ENGINE_LIMITS_SAMPLES must be a whole number above 0, not ${JSON.stringify(requested)}`);
}

const SAMPLES = sampleCount();
const DOCUMENT_BYTES = 1_048_576;
const LIVE_TURN_BYTES = 200_000;
const LOAD_MS = 120_000;
const STEP_MS = 30_000;
const SESSION = "01a0e0c1-0000-7000-8000-00000000e11a";
const DRAWN = 'article[aria-label="Document"][data-document-drawn="true"]';

type Ms = number | null;

declare global {
  interface Window {
    __engineLimitsFirst?: number;
    __engineLimitsPress?: { pressed: number[]; shown: number[] };
  }
}

const WORDS = (
  "the outbox publishes each committed event to its issue topic and every session that watches " +
  "the issue receives it within a second while the listener keeps interests in a bucket"
).split(" ");

/** A spec of headings and long prose paragraphs to just under `bytes`: prose, since a mebibyte of
 *  tables passes the server's element cap and is refused. Deterministic, so B and H read the same
 *  document. */
function generatedSpec(bytes: number): string {
  let state = 7;
  const word = () => {
    state = (state * 1103515245 + 12345) % 2147483648;
    return WORDS[state % WORDS.length];
  };
  const parts = ["# Engine limits\n\nRevision token r0\n\n"];
  let size = parts[0].length;
  for (let section = 1; ; section += 1) {
    const paragraphs = Array.from({ length: 6 }, () => `${Array.from({ length: 100 }, word).join(" ")}.\n\n`);
    const block = `## Section ${section}\n\n${paragraphs.join("")}`;
    if (size + block.length > bytes) return parts.join("");
    parts.push(block);
    size += block.length;
  }
}

/** The 90th percentile by nearest rank, a missing sample counted slowest. */
function p90(samples: readonly Ms[]): Ms {
  const sorted = samples.map((ms) => ms ?? Number.POSITIVE_INFINITY).sort((a, b) => a - b);
  const value = sorted[Math.ceil(sorted.length * 0.9) - 1];
  return value === undefined || !Number.isFinite(value) ? null : value;
}

/** Records, before the page's scripts, the page's time at which `selector` first matches. */
async function recordFirst(page: Page, selector: string): Promise<void> {
  await page.addInitScript((wanted) => {
    const observer = new MutationObserver(() => {
      if (document.querySelector(wanted) === null) return;
      window.__engineLimitsFirst = performance.now();
      observer.disconnect();
    });
    observer.observe(document, { attributes: true, childList: true, subtree: true });
  }, selector);
}

async function firstScreen(page: Page, url: string, selector: string): Promise<Ms> {
  await page.goto(url, { timeout: LOAD_MS });
  await page.locator(selector).first().waitFor({ state: "attached", timeout: LOAD_MS });
  return (await page.evaluate(() => window.__engineLimitsFirst ?? null)) as Ms;
}

/** Times `count` presses of `key` into `target`: keydown to the frame after the target's text
 *  holds one more `key`. */
async function timePresses(page: Page, target: Locator, key: string, count: number): Promise<Ms[]> {
  await target.evaluate((dom, character) => {
    const text = () => ("value" in dom ? String((dom as HTMLTextAreaElement).value) : (dom.textContent ?? ""));
    const tally = () => text().split(character).length - 1;
    const before = tally();
    let landed = 0;
    const record = { pressed: [] as number[], shown: [] as number[] };
    window.__engineLimitsPress = record;
    window.addEventListener("keydown", (event) => event.key === character && record.pressed.push(event.timeStamp), {
      capture: true,
    });
    const seen = () => {
      while (landed < tally() - before) {
        const press = landed;
        landed += 1;
        requestAnimationFrame(() => setTimeout(() => (record.shown[press] = performance.now()), 0));
      }
    };
    new MutationObserver(seen).observe(dom, { characterData: true, childList: true, subtree: true });
    dom.addEventListener("input", seen);
  }, key);
  for (let press = 0; press < count; press += 1) {
    await page.keyboard.press(key);
    await expect
      .poll(() => page.evaluate((n) => window.__engineLimitsPress?.shown[n] !== undefined, press), { timeout: STEP_MS })
      .toBe(true)
      .catch(() => undefined);
  }
  const record = await page.evaluate(() => window.__engineLimitsPress);
  return Array.from({ length: count }, (_, i) =>
    record?.pressed[i] !== undefined && record?.shown[i] !== undefined ? record.shown[i] - record.pressed[i] : null
  );
}

interface PageReadings {
  cold: Ms[];
  warm: Ms[];
  press: Ms[];
  failures: string[];
}

/** Cold and warm first screens of `url`, then `press` in the last warm page. */
async function readPage(
  newContext: () => Promise<BrowserContext>,
  url: string,
  selector: string,
  press: (page: Page) => Promise<Ms[]>
): Promise<PageReadings> {
  const readings: PageReadings = { cold: [], failures: [], press: [], warm: [] };
  for (let sample = 0; sample < SAMPLES; sample += 1) {
    const context = await newContext();
    try {
      const page = await context.newPage();
      await recordFirst(page, selector);
      readings.cold.push(await firstScreen(page, url, selector));
      readings.warm.push(await firstScreen(page, url, selector));
      if (sample === SAMPLES - 1) readings.press = await press(page);
    } catch (error) {
      readings.failures.push(`${url} sample ${sample + 1}: ${error instanceof Error ? error.message.split("\n")[0] : error}`);
      while (readings.cold.length <= sample) readings.cold.push(null);
      while (readings.warm.length <= sample) readings.warm.push(null);
    } finally {
      await context.close();
    }
  }
  return readings;
}

test("the three pages, a Send and an agent's first output with a document at the 1 MiB limit", async ({
  browser,
}, testInfo) => {
  test.setTimeout(SAMPLES * 6 * (2 * LOAD_MS) + 20 * 60_000);
  await setLiveSessions([listedSession(SESSION, "Engine limits"), THREAD_SESSION]);
  await createProject({ key: "ELT", name: "Engine limits timing" });
  const issue = await createIssue({ project: "ELT", spec: "# Engine limits\n\nRevision token r0\n", title: "Engine limits timing" });
  const spec = generatedSpec(DOCUMENT_BYTES);
  const { token } = await getArtifactText(issue.primary_artifact_id);
  await createIssueArtifact(issue.key, { content: spec, name: "spec.md", precondition: { document: token } });
  const stored = await getArtifactText(issue.primary_artifact_id);
  const thread = await seedCommentThread(issue.key, "Is the limit right for the largest specs?", "It holds the largest.");
  const turn = spec.slice(0, LIVE_TURN_BYTES);
  await publishAgentStreamFrame(
    SESSION,
    {
      frames: [
        { kind: "message", message: { at: 1_000, id: "u1", parts: [{ text: "Summarise the spec", type: "text" }], role: "user", streaming: false }, seq: 1, v: 1 },
        { kind: "message", message: { at: 2_000, id: "a1", parts: [{ text: turn, type: "text" }], role: "assistant", streaming: false }, seq: 2, v: 1 },
      ],
      session_id: SESSION,
      v: 1,
    },
    "replay"
  );
  const alice = () => asUser(browser, "alice");

  const issuePage = await readPage(alice, `/issues/${issue.key}/spec`, DRAWN, async (page) => {
    await expect(connectedDot(page)).toHaveText("connected", { timeout: LOAD_MS });
    const editor = documentEditor(page);
    await editor.locator("p").last().click();
    await page.keyboard.press("End");
    return timePresses(page, editor, "q", SAMPLES);
  });
  const row = `[data-inbox-row="${replyRowId(thread)}"]`;
  const inbox = await readPage(alice, "/", row, async (page) => {
    const times: Ms[] = [];
    for (let press = 0; press < SAMPLES; press += 1) {
      await page.goto("/", { timeout: LOAD_MS });
      await page.locator(row).first().waitFor({ timeout: LOAD_MS });
      const started = Date.now();
      await page.locator(row).locator("time").first().click();
      await inboxPane(page).getByText("It holds the largest.").first().waitFor({ timeout: STEP_MS }).then(
        () => times.push(Date.now() - started),
        () => times.push(null)
      );
    }
    return times;
  });
  const liveTurn = '[data-testid="agent-message-assistant"]';
  const live = await readPage(alice, `/agents/${SESSION}/live`, liveTurn, async (page) => {
    const composer = frontLiveView(page).getByTestId("agent-composer").locator("textarea");
    await composer.click();
    return timePresses(page, composer, "q", SAMPLES);
  });

  const delivery: Ms[] = [];
  const firstOutput: Ms[] = [];
  const context = await alice();
  try {
    const page = await context.newPage();
    await page.goto(`/agents/${SESSION}/live`, { timeout: LOAD_MS });
    await page.locator(liveTurn).first().waitFor({ timeout: LOAD_MS });
    const composer = frontLiveView(page).getByTestId("agent-composer");
    for (let sample = 0; sample < SAMPLES; sample += 1) {
      const body = `Engine limits message ${sample}`;
      const before = (await getSentMessages()).length;
      await composer.locator("textarea").fill(body);
      const started = Date.now();
      await composer.getByRole("button", { exact: true, name: "Send" }).click();
      await expect
        .poll(async () => (await getSentMessages()).slice(before).some((sent) => sent.message === body), {
          intervals: [10],
          timeout: STEP_MS,
        })
        .toBe(true)
        .then(
          () => delivery.push(Date.now() - started),
          () => delivery.push(null)
        );
      const output = `Engine limits output ${sample}`;
      const shown = page.getByText(output).first();
      const published = Date.now();
      await publishAgentStreamFrame(SESSION, {
        kind: "message",
        message: { at: published, id: `o${sample}`, parts: [{ text: output, type: "text" }], role: "assistant", streaming: false },
        seq: 3 + sample,
        v: 1,
      });
      await shown.waitFor({ timeout: STEP_MS }).then(
        () => firstOutput.push(Date.now() - published),
        () => firstOutput.push(null)
      );
    }
  } finally {
    await context.close();
  }

  const summary = {
    commit: process.env.ENGINE_LIMITS_COMMIT ?? null,
    document: { bytes: spec.length, stored_bytes: stored.markdown.length },
    samples: SAMPLES,
    issue_page: { ...issuePage, p90: { cold: p90(issuePage.cold), press: p90(issuePage.press), warm: p90(issuePage.warm) } },
    inbox: { ...inbox, p90: { cold: p90(inbox.cold), press: p90(inbox.press), warm: p90(inbox.warm) } },
    live_view: { ...live, p90: { cold: p90(live.cold), press: p90(live.press), warm: p90(live.warm) } },
    send_to_session: { ms: delivery, p90: p90(delivery) },
    first_output_shown: { ms: firstOutput, p90: p90(firstOutput) },
  };
  const text = JSON.stringify(summary, null, 2);
  console.log(`ENGINE_LIMITS_TIMING ${JSON.stringify({
    document: summary.document,
    issue_page: summary.issue_page.p90,
    inbox: summary.inbox.p90,
    live_view: summary.live_view.p90,
    send_to_session: summary.send_to_session.p90,
    first_output_shown: summary.first_output_shown.p90,
    failures: [...issuePage.failures, ...inbox.failures, ...live.failures].length,
  })}`);
  await testInfo.attach("engine-limits-timing.json", { body: text, contentType: "application/json" });
});
