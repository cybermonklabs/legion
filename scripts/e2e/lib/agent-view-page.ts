// The cases of agent-view.sh that need Dispatch: two people open one real agent in Chromium and act on it.
// The agent is idle at the start of each case. docs/agent-view.md says what each variable names.
import { randomUUID } from "node:crypto";
import { mkdirSync } from "node:fs";
import { createRequire } from "node:module";
import type { BrowserType, Locator, Page } from "@playwright/test";
import {
  begin,
  CheckFailure,
  currentName,
  expect,
  fail,
  note,
  pass,
  sleep,
  until,
} from "./session-settings-common";

const require = createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url));
const { chromium }: { chromium: BrowserType } = require("@playwright/test");

const need = (name: string): string => process.env[name] || fail(`set ${name}`);

interface Person {
  readonly name: string;
  readonly page: Page;
}

const view = (page: Page): Locator => page.getByTestId("agent-live-view").filter({ visible: true });
const header = (page: Page) => view(page).getByTestId("agent-view-header");
const rows = (page: Page, text: string) =>
  view(page).getByTestId("agent-thread").locator("[data-message-id]").filter({ hasText: text });
const calls = (page: Page, text: string) =>
  view(page).getByTestId("agent-tool-call").filter({ hasText: text });
const stop = (page: Page) => view(page).getByRole("button", { exact: true, name: "Stop" });
const word = () => randomUUID().slice(0, 8);

const shows = (what: string, limitMs: number, place: Locator) =>
  until(what, limitMs, async () => ((await place.count()) > 0 ? true : undefined));
const gone = (what: string, limitMs: number, place: Locator) =>
  until(what, limitMs, async () => ((await place.count()) === 0 ? true : undefined));
const says = (what: string, limitMs: number, place: Locator, text: string) =>
  until(what, limitMs, async () => ((await place.innerText()).includes(text) ? true : undefined));

async function send(page: Page, text: string): Promise<void> {
  await view(page).getByTestId("agent-composer").locator("textarea").fill(text);
  await view(page).getByRole("button", { exact: true, name: "Send" }).click();
}

async function once(people: readonly Person[], text: string, writer: string): Promise<void> {
  for (const { name, page } of people) {
    await shows(`${name} to see "${text}"`, 30_000, rows(page, text));
    const found = await rows(page, text).count();
    expect(found === 1, `${name} sees the message with ${text} ${found} times`);
    const [who] = (await rows(page, text).innerText()).split("\n");
    expect(who === writer, `${name} sees ${who} as the writer of ${text}, not ${writer}`);
  }
}

const sleeps = (seconds: number, end: string) =>
  `Run exactly this shell command in the foreground, with a timeout of 120 seconds, and wait for it: sleep ${seconds} && echo ${end}. Then answer with its output only.`;

const cases: Record<string, (first: Person, second: Person) => Promise<void>> = {
  /** Both see a turn from its message on; each writes once; a message goes into the running turn. */
  async "two-viewers"(first, second) {
    const [end, plum] = [word(), word()];
    await send(first.page, sleeps(40, end));
    for (const { name, page } of [first, second]) {
      await shows(`${name} to see the call run`, 90_000, calls(page, `echo ${end}`));
    }
    await send(second.page, `Answer with the word ${plum} too.`);
    for (const { name, page } of [first, second]) {
      await gone(`the turn to end for ${name}`, 180_000, stop(page));
      const text = await view(page).getByTestId("agent-thread").innerText();
      const [ran, answered] = [text.lastIndexOf(end), text.lastIndexOf(plum)];
      expect(ran > 0 && answered > 0, `${name} misses the output or the answer`);
    }
    await once([first, second], `echo ${end}`, first.name);
    await once([first, second], `the word ${plum} too`, second.name);
  },

  /** The second person stops the turn of the first. */
  async stop(first, second) {
    const end = word();
    await send(first.page, sleeps(60, end));
    await shows("the second to see the call run", 90_000, calls(second.page, `echo ${end}`));
    const pressed = Date.now();
    await stop(second.page).click();
    await gone("the turn to end for the first", 10_000, stop(first.page));
    note(`the first page showed the end ${Date.now() - pressed} ms after the press`);
    await says(
      "the second to read that the turn stopped",
      10_000,
      view(second.page).getByTestId("agent-stop-outcome"),
      "The turn stopped."
    );
    await sleep(15_000);
    expect((await stop(first.page).count()) === 0, "a turn started by itself after the stop");
  },

  /** The second page is without its connection for 30 seconds of a turn. */
  async "lost-connection"(first, second) {
    const end = word();
    await send(first.page, sleeps(45, end));
    await shows("the second to see the call run", 90_000, calls(second.page, `echo ${end}`));
    await second.page.context().setOffline(true);
    await sleep(30_000);
    expect((await stop(first.page).count()) === 1, "the turn did not go on for the first");
    await second.page.context().setOffline(false);
    for (const { name, page } of [first, second]) {
      await gone(`the turn to end for ${name}`, 180_000, stop(page));
    }
    await once([first, second], `echo ${end}`, first.name);
    await until("both pages to show the same rows", 30_000, async () => {
      const [one, two] = await Promise.all([first, second].map(({ page }) => rowIds(page)));
      const last = (ids: string[] = []) => ids.slice(-20).join();
      return last(one) === last(two) ? true : undefined;
    });
  },

  /** A side question is answered, and a later turn of the conversation does not know it. */
  async "side-question"(first) {
    const secret = word();
    await pick(first.page, "BTW");
    await send(first.page, `This is a side question. Answer with the word ${secret} only.`);
    await shows(
      "the answer to the side question",
      120_000,
      view(first.page).getByTestId("agent-dispatch-reply").filter({ hasText: secret })
    );
    await pick(first.page, "Send");
    const end = word();
    await send(
      first.page,
      `Which word did I ask you to answer with just before this message? Answer with that word, or with NONE-${end} if you know of no such message.`
    );
    await shows(
      "the answer in the conversation",
      120_000,
      view(first.page)
        .getByTestId("agent-message-assistant")
        .filter({ hasText: `NONE-${end}` })
    );
  },

  /** A command of a person runs while a turn runs, starts none, and the agent knows its output later. */
  async shell(first, second) {
    const [end, output] = [word(), word()];
    await send(first.page, `!echo idle-${output}`);
    await shows("the second to see the output", 60_000, rows(second.page, `idle-${output}`));
    await sleep(10_000);
    expect((await stop(first.page).count()) === 0, "the command started a turn");
    await send(first.page, sleeps(40, end));
    await shows("the second to see the call run", 90_000, calls(second.page, `echo ${end}`));
    await send(second.page, `!echo busy-${output}`);
    await shows(
      "the first to see the output during the turn",
      30_000,
      rows(first.page, `busy-${output}`)
    );
    expect((await stop(first.page).count()) === 1, "the turn ended with the command");
    await gone("the turn to end", 180_000, stop(first.page));
    await send(
      first.page,
      "Which two words did my two shell commands print? Answer with both only."
    );
    const answer = view(first.page).getByTestId("agent-message-assistant").last();
    await says("the agent to know both outputs", 120_000, answer, `idle-${output}`);
    await says("the agent to know the second output", 10_000, answer, `busy-${output}`);
  },

  /** A person takes back a message that the agent has read: the turn stops, and the agent no longer knows it. */
  async "take-back"(first, second) {
    const [end, secret] = [word(), word()];
    await send(first.page, `Remember the word ${secret}. ${sleeps(60, end)}`);
    await shows("the second to see the call run", 90_000, calls(second.page, `echo ${end}`));
    await rows(second.page, secret).getByRole("button", { name: "Take back" }).click();
    await second.page.getByRole("dialog").getByRole("button", { name: "Take back" }).click();
    for (const { name, page } of [first, second]) {
      await gone(`the turn to end for ${name}`, 30_000, stop(page));
      await gone(`the call to leave the page of ${name}`, 30_000, calls(page, `echo ${end}`));
    }
    const none = word();
    await send(
      first.page,
      `Which word did I ask you to remember? Answer with it, or with NONE-${none} if I asked for none.`
    );
    const answer = view(first.page).getByTestId("agent-message-assistant").last();
    await says("the agent not to know the word", 120_000, answer, `NONE-${none}`);
  },

  /** A login that may only read sends a message, a command and a stop in a turn: each is refused, and the turn goes on. */
  async "who-may-write"(first, second) {
    const token = (await Bun.file(need("LEGION_TEST_READER_TOKEN_FILE")).text()).trim();
    const headers = { Authorization: `Bearer ${token}`, "Content-Type": "application/json" };
    const reads = await fetch(`${base}/api/v1/whoami`, { headers });
    expect(reads.status === 200, `UNKNOWN: Dispatch answers this token ${reads.status}`);
    const [end, refused] = [word(), word()];
    await send(first.page, sleeps(40, end));
    await shows("the second to see the call run", 90_000, calls(second.page, `echo ${end}`));
    for (const [what, path, body] of [
      ["a message", "messages", { body: `Say ${refused}.` }],
      ["a command", "messages", { body: `!echo ${refused}` }],
      ["a stop", "interrupts", { turn_id: "any" }],
    ] as const) {
      const answer = await fetch(`${base}/api/v1/agents/${session}/${path}`, {
        body: JSON.stringify(body),
        headers,
        method: "POST",
      });
      const text = await answer.text();
      expect(
        answer.status === 403 && text.includes("READ_ONLY_TOKEN"),
        `${what} is answered ${answer.status} ${text.slice(0, 200)}`
      );
    }
    await sleep(5_000);
    expect((await stop(first.page).count()) === 1, "the turn ended after the refused stop");
    for (const { name, page } of [first, second]) {
      await gone(`the turn to end for ${name}`, 180_000, stop(page));
      expect((await rows(page, refused).count()) === 0, `${name} sees what was refused`);
    }
  },

  /** The view opens at the newest rows, and a person loads the earlier ones up to the first, each once. */
  async earlier({ page }) {
    const more = view(page).getByRole("button", { name: /earlier/i });
    const before = await rowIds(page);
    let pressed = 0;
    for (; (await more.count()) > 0; pressed++) {
      const known = (await rowIds(page)).length;
      await more.first().click();
      await until("earlier rows", 60_000, async () =>
        (await rowIds(page)).length > known || (await more.count()) === 0 ? true : undefined
      );
    }
    const all = await rowIds(page);
    note(`${before.length} rows at first, ${all.length} after ${pressed} times "earlier"`);
    expect(pressed > 0, "UNKNOWN: this conversation has no earlier part; take a longer one");
    expect(new Set(all).size === all.length, "a row stands twice");
    expect(all.slice(-before.length).join() === before.join(), "the newest rows changed");
  },

  /** The program is frozen: the page says so within a minute, and that it answers again. */
  async hang({ page }) {
    await run(need("LEGION_TEST_FREEZE"));
    try {
      const frozen = Date.now();
      await says(
        "the page to say that the agent does not answer",
        60_000,
        header(page),
        "The agent does not answer"
      );
      note(`said after ${Date.now() - frozen} ms`);
    } finally {
      await run(need("LEGION_TEST_THAW"));
    }
    await until("the page to say that it answers again", 60_000, async () =>
      (await header(page).innerText()).includes("does not answer") ? undefined : true
    );
    const end = word();
    await send(page, `Answer with the word ${end} only.`);
    await shows(
      "the agent to go on",
      120_000,
      view(page).getByTestId("agent-message-assistant").filter({ hasText: end })
    );
  },
};

const pick = async (page: Page, mode: string): Promise<void> => {
  await view(page).getByTestId("agent-delivery-picker").click();
  await page.getByRole("option", { exact: true, name: mode }).click();
};

async function run(command: string): Promise<void> {
  const status = await Bun.spawn(["bash", "-c", command], { stdout: "inherit", stderr: "inherit" })
    .exited;
  expect(status === 0, `"${command}" ended with ${status}`);
}

const rowIds = (page: Page): Promise<string[]> =>
  view(page)
    .getByTestId("agent-thread")
    .locator("[data-message-id]")
    .evaluateAll((all) => all.map((one) => one.getAttribute("data-message-id") ?? ""));

const chosen = cases[process.argv[2] ?? ""] ?? fail(`the cases: ${Object.keys(cases).join(", ")}`);
const [base, session] = [need("LEGION_TEST_DISPATCH_PAGE"), need("LEGION_TEST_DISPATCH_AGENT")];
const evidence = need("LEGION_TEST_EVIDENCE");
mkdirSync(evidence, { recursive: true });
const browser = await chromium.launch({ executablePath: process.env.LEGION_TEST_CHROMIUM });
const people: Person[] = [];
try {
  for (const which of ["FIRST", "SECOND"]) {
    const context = await browser.newContext({ storageState: need(`LEGION_TEST_${which}_LOGIN`) });
    people.push({ name: need(`LEGION_TEST_${which}_NAME`), page: await context.newPage() });
  }
  const [first, second] = people as [Person, Person];
  begin(process.argv[2] ?? "");
  for (const { name, page } of people) {
    await page.goto(`${base}/agents/${session}/live`);
    await says(`the page of ${name} to be live`, 60_000, header(page), "Live");
    expect((await stop(page).count()) === 0, "a turn runs already; the case needs an idle agent");
  }
  await chosen(first, second);
  pass();
} catch (error) {
  if (!(error instanceof CheckFailure)) throw error;
  console.error(`FAIL ${currentName()}: ${error.message}`);
  process.exitCode = 1;
} finally {
  for (const { name, page } of people) {
    await page.screenshot({ fullPage: true, path: `${evidence}/${process.argv[2]}-${name}.png` });
  }
  await browser.close();
}
