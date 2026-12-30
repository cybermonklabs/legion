import { randomUUID } from "node:crypto";
import { mkdir, readFile, rename, writeFile } from "node:fs/promises";
import { createRequire } from "node:module";
import { isAbsolute, join } from "node:path";
import type { BrowserType, Page, expect as playwrightExpect } from "@playwright/test";

const { chromium, expect }: { chromium: BrowserType; expect: typeof playwrightExpect } =
  createRequire(new URL("../../../packages/dispatch/package.json", import.meta.url))(
    "@playwright/test"
  );

const caseLimitMs = 240_000;
const routes = ["mention", "collaborator"] as const;
type Route = (typeof routes)[number];
type Agent = { issue: string; session: string; role: string; token: string; fact: string; path: string };
type Fixture = { base: string; login: string; tester: Agent; alternate: Agent };
type Author = { kind: string; id: string };
type Delivery = { target?: string; state: string; session_id?: string };
type Question = { id: string; author: Author; body: string; deliveries?: Delivery[] };
type Reply = { id: string; author: Author; body: string; answers?: string; reply_to?: string };
type Evidence = {
  issue: string;
  conversation?: string;
  question: Question;
  reply: Reply;
  rendered: string;
  elapsedMs: number;
};
const answerMark = /<!-- legion-answer:[^ ]+ -->/;
const issuePath = (agent: Agent) => `/issues/${encodeURIComponent(agent.issue)}`;
const agentPath = (agent: Agent) => `/agents/${encodeURIComponent(agent.session)}`;

function mismatches(route: Route, evidence: Evidence, agent: Agent): string[] {
  const delivery = evidence.question.deliveries?.[0];
  const destination =
    evidence.issue === agent.issue &&
    evidence.question.deliveries?.length === 1 &&
    delivery?.state === "sent" &&
    delivery.session_id === agent.session &&
    (route === "mention"
      ? delivery.target === `role:${agent.token}` &&
        (evidence.reply.answers ?? evidence.reply.reply_to) === evidence.question.id
      : evidence.conversation === `${agentPath(agent)}/live`);
  const author = evidence.reply.author.kind === "session" && evidence.reply.author.id === agent.session;
  const wantedText = `The saved marker is ${agent.fact}.`;
  const fact =
    evidence.reply.body.replace(answerMark, "").trim() === wantedText &&
    evidence.rendered.includes(wantedText);
  return [
    ...(destination ? [] : ["destination"]),
    ...(author ? [] : ["author"]),
    ...(fact ? [] : ["fact"]),
  ];
}

function remaining(started: number): number {
  const ms = Math.floor(caseLimitMs - (performance.now() - started));
  if (ms <= 0) throw new Error("the browser journey exceeded 240 seconds after submission began");
  return ms;
}

async function stored<T>(page: Page, path: string, started: number): Promise<T> {
  const response = await page.request.get(path, { timeout: Math.min(5_000, remaining(started)) });
  if (!response.ok()) throw new Error(`Dispatch refused GET ${path} (${response.status()})`);
  return (await response.json()) as T;
}

function markedReply(replies: Reply[]): Reply | undefined {
  const marked = replies.filter((reply) => answerMark.test(reply.body));
  if (marked.length > 1) throw new Error("Dispatch stored more than one marked answer for the same question");
  return marked[0];
}

async function mention(page: Page, agent: Agent, body: string, shots: string): Promise<Evidence> {
  const issue = issuePath(agent);
  await page.goto(`${issue}/conversation`);
  const form = page.getByRole("form", { name: "Comment composer" });
  const field = form.getByLabel("Comment");
  await field.fill("@");
  const list = page.getByRole("listbox", { name: "References" });
  const role = list.getByRole("option", { name: agent.token })
    .and(list.locator('[data-ref-kind="role"]'));
  await expect(role).toContainText("not running", { timeout: 30_000 });
  await role.click();
  await expect(field).toHaveValue(`[@${agent.token}](dispatch://role/${agent.token})`);
  await field.press("End");
  await field.pressSequentially(` ${body}`);

  const started = performance.now();
  const [response] = await Promise.all([
    page.waitForResponse((res) => res.request().method() === "POST" &&
      new URL(res.url()).pathname === `/api/v1${issue}/comments`),
    form.getByRole("button", { name: "Send", exact: true }).click(),
  ]);
  if (!response.ok()) throw new Error(`Dispatch refused the composed comment (${response.status()})`);
  const { id } = (await response.json()) as { id?: string };
  if (!id) throw new Error("Dispatch did not return the composed comment's ID");
  await expect(field).toHaveValue("");
  await page.screenshot({ path: `${shots}-sent.png`, fullPage: true });

  for (;;) {
    const { comment, replies } = await stored<{ comment: Question; replies: Reply[] }>(
      page, `/api/v1/comments/${encodeURIComponent(id)}`, started
    );
    if (comment.id !== id || !comment.body.endsWith(body)) {
      throw new Error(`the stored comment does not match the browser's question ${id}`);
    }
    const reply = markedReply(replies);
    if (reply && comment.deliveries?.some((delivery) => delivery.state === "sent")) {
      await page.reload({ timeout: remaining(started) });
      const turn = page.locator(`[data-turn="comment:${id}"]`);
      await turn.getByRole("button", { name: "Expand thread", exact: true }).click({ timeout: remaining(started) });
      const row = turn.locator(`[data-reply][data-issue-comment-result="${reply.id}"]`);
      const rendered = await row.innerText({ timeout: remaining(started) });
      remaining(started);
      const elapsedMs = performance.now() - started;
      await page.screenshot({ path: `${shots}-answer.png`, fullPage: true });
      return { issue: agent.issue, question: comment, reply, rendered, elapsedMs };
    }
    await page.waitForTimeout(Math.min(500, remaining(started)));
  }
}

async function collaborator(page: Page, agent: Agent, body: string, shots: string): Promise<Evidence> {
  await page.goto(`${issuePath(agent)}/conversation`);
  await page.getByRole("tab", { name: "Collaborators", exact: true }).click();
  await expect(page).toHaveURL(`${issuePath(agent)}/collaborators`);
  const region = page
    .getByRole("region", { name: "Legion agents" })
    .getByRole("region", { name: agent.role, exact: true });
  const nameSelector = `[data-collaborator] [data-agent-name="${agent.session}"]`;
  const name = region.locator(nameSelector);
  await expect(name).toHaveAttribute("data-agent-state", "not-running", { timeout: 30_000 });
  const row = region.getByRole("listitem").filter({ has: page.locator(nameSelector) });
  await expect(row).toHaveCount(1);
  await expect(row.locator("[data-replaced-by]")).toHaveCount(0);
  const link = name.getByRole("link");
  await expect(link).toHaveAttribute("href", `${agentPath(agent)}/live`);
  await page.screenshot({ path: `${shots}-collaborators.png`, fullPage: true });
  await link.click();
  await expect(page).toHaveURL(`${agentPath(agent)}/live`);
  const conversation = new URL(page.url()).pathname;
  const thread = page.getByTestId("agent-thread");
  await expect(thread).toBeVisible({ timeout: 30_000 });
  const renderedAnswers = thread.getByTestId("agent-dispatch-reply");
  const displayed = async () => (await renderedAnswers.allTextContents())
    .map((text) => text.replace(/^\s*Reply via Dispatch\s*/, "").trim());
  const before = await displayed();
  const composer = page.getByTestId("agent-composer");
  await composer.locator("textarea").fill(body);
  await page.screenshot({ path: `${shots}-conversation.png`, fullPage: true });

  const started = performance.now();
  await composer.getByRole("button", { name: "Send", exact: true }).click();
  await expect(thread.getByText(body, { exact: true })).toBeVisible({ timeout: Math.min(30_000, remaining(started)) });
  await page.screenshot({ path: `${shots}-sent.png`, fullPage: true });
  let reloaded = false;
  for (;;) {
    const records = await stored<{ message: Question; replies: Reply[] }[]>(
      page, `/api/v1${agentPath(agent)}/messages`, started
    );
    const matches = records.filter(({ message }) => message.body === body);
    if (matches.length > 1) throw new Error("Dispatch stored the browser's question more than once");
    const record = matches[0];
    const reply = record ? markedReply(record.replies) : undefined;
    if (record && reply && record.message.deliveries?.some((delivery) => delivery.state === "sent")) {
      const text = reply.body.replace(answerMark, "").trim();
      const rendered = await displayed();
      const displayedCount = rendered.filter((item) => item === text).length;
      const previousCount = before.filter((item) => item === text).length;
      if (text && displayedCount === previousCount + 1) {
        remaining(started);
        const elapsedMs = performance.now() - started;
        await page.screenshot({ path: `${shots}-answer.png`, fullPage: true });
        return { issue: agent.issue, conversation, question: record.message, reply, rendered: text, elapsedMs };
      }
      if (!reloaded && performance.now() - started >= 60_000) {
        await page.reload({ timeout: remaining(started) });
        reloaded = true;
      }
    }
    await page.waitForTimeout(Math.min(500, remaining(started)));
  }
}

function swapSavedMessage(tester: string, alternate: string, fixture: Fixture): string {
  const assistantWith = (content: string, agent: Agent) => {
    const rows = content.split("\n").filter(Boolean).map((line) => JSON.parse(line));
    const matches = rows.filter((row) => row.type === "message" && row.message.role === "assistant");
    if (rows[0]?.id !== agent.session || matches.length !== 1 ||
        !JSON.stringify(matches[0]).includes(agent.fact)) {
      throw new Error(`expected one saved assistant message with ${agent.fact} in ${agent.session}`);
    }
    return matches[0];
  };
  const original = assistantWith(tester, fixture.tester);
  const replacement = assistantWith(alternate, fixture.alternate);
  return tester.split("\n").map((line) => {
    if (!line || JSON.parse(line).id !== original.id) return line;
    return JSON.stringify({ ...original, message: replacement.message });
  }).join("\n");
}

async function replaceFile(path: string, text: string): Promise<void> {
  const temporary = `${path}-${randomUUID()}.tmp`;
  await writeFile(temporary, text, { flag: "wx", mode: 0o600 });
  await rename(temporary, path);
}

const [fixturePath, out] = process.argv.slice(2);
if (!fixturePath || !out || !isAbsolute(fixturePath) || !isAbsolute(out)) {
  throw new Error("usage: answer-browser-proof ABS_FIXTURE_JSON ABS_EVIDENCE_DIR");
}
const fixture = JSON.parse(await readFile(fixturePath, "utf8")) as Fixture;
const base = new URL(fixture.base);
if (!/^http:\/\/127\.0\.0\.1:[1-9][0-9]*\/$/.test(base.href)) {
  throw new Error("the browser proof accepts only a private loopback Dispatch origin");
}
for (const agent of [fixture.tester, fixture.alternate]) {
  if (!agent.issue || !agent.session || !agent.role || !agent.token || !agent.fact || !isAbsolute(agent.path)) {
    throw new Error("both agents must name an issue, stopped session, role, role token, saved fact and transcript path");
  }
}
if (!fixture.login || fixture.tester.issue !== fixture.alternate.issue ||
    fixture.tester.session === fixture.alternate.session || fixture.tester.token === fixture.alternate.token ||
    fixture.tester.path === fixture.alternate.path || fixture.tester.fact === fixture.alternate.fact) {
  throw new Error("the fixture needs two distinct routes and saved facts on the same closed issue");
}
await mkdir(out, { mode: 0o700 });
const [original, alternate] = await Promise.all([
  readFile(fixture.tester.path, "utf8"),
  readFile(fixture.alternate.path, "utf8"),
]);
const swapped = swapSavedMessage(original, alternate, fixture);
const run = randomUUID();
const verdicts: { route: Route; variant: string; rejected: string[]; elapsedMs: number }[] = [];
const browser = await chromium.launch({ headless: true });

async function exercise(route: Route, variant: string, agent: Agent, rejected: string[]): Promise<void> {
  const other = agent.session === fixture.tester.session ? fixture.alternate : fixture.tester;
  const [prior, priorOther] = await Promise.all([
    readFile(agent.path, "utf8"),
    readFile(other.path, "utf8"),
  ]);
  const shots = join(out, `${route}-${variant}`);
  const context = await browser.newContext({
    baseURL: base.origin,
    extraHTTPHeaders: { "X-Dispatch-User": fixture.login },
    viewport: { height: 1000, width: 1280 },
  });
  const page = await context.newPage();
  try {
    const body = `What marker did you record for your last finding? (browser proof ${run} ${route} ${variant})`;
    const evidence = await (route === "mention" ? mention : collaborator)(page, agent, body, shots);
    await writeFile(`${shots}.json`, `${JSON.stringify(evidence, null, 2)}\n`, { mode: 0o600 });
    if (evidence.elapsedMs < 0 || evidence.elapsedMs > caseLimitMs) {
      throw new Error(`${route}/${variant}: ${evidence.elapsedMs} ms exceeded the 240-second case limit`);
    }
    if (!evidence.question.id || !evidence.reply.id) {
      throw new Error(`${route}/${variant}: Dispatch did not identify the stored question and answer`);
    }
    if (evidence.question.author.kind !== "user" || evidence.question.author.id !== fixture.login) {
      throw new Error(`${route}/${variant}: the stored question was not authored by ${fixture.login}`);
    }
    const expectedFact = variant === "wrong-conversation" ? fixture.alternate.fact : agent.fact;
    const observed = mismatches(route, evidence, { ...agent, fact: expectedFact });
    if (observed.length) throw new Error(`${route}/${variant}: wrong ${observed.join(", ")}`);
    const [saved, savedOther] = await Promise.all([
      readFile(agent.path, "utf8"),
      readFile(other.path, "utf8"),
    ]);
    const appended = saved.slice(prior.length);
    if (!saved.startsWith(prior) || !appended.includes(body) || !appended.includes(expectedFact)) {
      throw new Error(`${route}/${variant}: the original transcript must retain its history and the new exchange`);
    }
    if (savedOther !== priorOther) {
      throw new Error(`${route}/${variant}: the other stopped session's transcript changed`);
    }
    const actual = mismatches(route, evidence, fixture.tester);
    if (actual.join() !== rejected.join()) {
      throw new Error(`${route}/${variant}: tester assertion rejected [${actual}], expected [${rejected}]`);
    }
    verdicts.push({ route, variant, rejected: actual, elapsedMs: evidence.elapsedMs });
  } catch (error) {
    await page.screenshot({ path: `${shots}-failed.png`, fullPage: true }).catch(() => undefined);
    throw error;
  } finally {
    await context.close();
  }
}

try {
  for (const route of routes) {
    await exercise(route, "positive", fixture.tester, []);
    await exercise(route, "wrong-destination", fixture.alternate, ["destination", "author", "fact"]);
  }
  const nominal = await readFile(fixture.tester.path, "utf8");
  try {
    for (const route of routes) {
      await replaceFile(fixture.tester.path, swapped);
      await exercise(route, "wrong-conversation", fixture.tester, ["fact"]);
    }
  } finally {
    await replaceFile(fixture.tester.path, nominal);
  }
  await writeFile(join(out, "verdicts.json"), `${JSON.stringify(verdicts, null, 2)}\n`, { mode: 0o600 });
} finally {
  await browser.close();
}
