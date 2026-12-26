// scripts/e2e/answer-loop.sh runs these browser proofs of Dispatch's issue pages.
//
//   bun scripts/e2e/lib/dispatch-user-turns.ts collaborator <dispatch-url> <login> <issue> <session> <role> <body> <seconds> <shots>
//     opens <issue>'s Collaborators tab as <login>, reads every Legion agent it lists, follows the
//     link on <role>'s own <session> — the row that carries that name as its own and that no later
//     session replaced — to that agent's conversation page, sends <body> there in the mode the page
//     opens on, and waits up to <seconds> for a reply the thread did not already hold. Prints
//     {"issue","listed","picked","conversation","mode","sent","answer","waited","reloads"}: the
//     Collaborators address, every Legion agent row it drew, the row followed, the conversation
//     address it reached, the delivery mode the page offered a stopped agent, the question sent,
//     the answer read off the thread, how long it took and how many reloads it took. A step that
//     fails prints the same object with "error" and exits 1, so a run records what the page showed.
//     The screenshots are <shots>-collaborators.png, -conversation.png, -sent.png and -answer.png,
//     and -failed.png for a step that failed.
//   bun scripts/e2e/lib/dispatch-user-turns.ts mention <dispatch-url> <login> <issue> <session> <role-token> <body> <seconds> <shots>
//     selects the stopped role from the Conversation's mention picker and reads the exact
//     delivered comment, its persisted reply, and the rendered reply inside that comment's thread.
//   bun scripts/e2e/lib/dispatch-user-turns.ts a21-mention <dispatch-url> <login> <issue> <role-token> <body> [omit-role]
//     selects the implementer's role from the Conversation's mention picker and prints the submitted
//     comment response. With omit-role, hides the initially visible option and sends nothing.
//
// Playwright is resolved from packages/dispatch, the package that owns the browser suite.
import { createRequire } from "node:module";
import {
  askThroughClosedIssuePicker,
  type ClosedIssueAnswerPage,
} from "../../../packages/dispatch/e2e/closed-issue-answer";

const [command, ...args] = process.argv.slice(2);

function refuse(message: string): never {
  process.stderr.write(`dispatch-user-turns: ${message}\n`);
  process.exit(2);
}

type PageLike = ClosedIssueAnswerPage;

/** A browser page signed in as login through Dispatch's trusted identity header, for run. */
async function withSignedInPage<T>(login: string, run: (page: PageLike) => Promise<T>): Promise<T> {
  const require = createRequire(
    new URL("../../../packages/dispatch/package.json", import.meta.url)
  );
  const { chromium } = require("@playwright/test");
  const browser = await chromium.launch();
  try {
    const context = await browser.newContext({
      extraHTTPHeaders: { "X-Dispatch-User": login },
      viewport: { height: 1000, width: 1280 },
    });
    return await run(await context.newPage());
  } finally {
    await browser.close();
  }
}

/** Every message the thread shows, a person's and the session's alike, as text. */
async function threadMessages(page: PageLike): Promise<string[]> {
  return page
    .getByTestId("agent-thread")
    .locator(
      '[data-testid="agent-message-user"], [data-testid="agent-message-other"], [data-testid="agent-message-assistant"], [data-testid="agent-dispatch-reply"]'
    )
    .allTextContents();
}

/** One row of the Collaborators tab's Legion agents section, as the page drew it. */
interface ListedAgent {
  href: string | null;
  replacedBy: string | null;
  role: string;
  session: string;
  state: string;
}

/** Every Legion agent the Collaborators tab lists, in the order the page draws them: the role
 *  section it sits under, the session the row carries as its own name (`data-collaborator`, never
 *  the one its detail line names as its replacement), the running state the agents registry gave
 *  that name, the session that replaced it, and where its name links
 *  (`features/issue/CollaboratorsTab.tsx`, `features/refs/AgentName.tsx`). One DOM read, so a row
 *  that is missing is reported beside every row that is there. */
async function listedAgents(page: PageLike): Promise<ListedAgent[]> {
  return page.evaluate(
    () =>
      Array.from(
        document.querySelectorAll('section[aria-label="Legion agents"] section[aria-label]')
      ).flatMap((section) =>
        Array.from(section.querySelectorAll("li")).map((row) => {
          const name = row.querySelector("[data-collaborator] [data-agent-name]");
          return {
            href: name?.querySelector("a")?.getAttribute("href") ?? null,
            replacedBy:
              row.querySelector("[data-replaced-by]")?.getAttribute("data-replaced-by") ?? null,
            role: section.getAttribute("aria-label") ?? "",
            session: name?.getAttribute("data-agent-name") ?? "",
            state: name?.getAttribute("data-agent-state") ?? "",
          };
        })
      ),
    undefined
  );
}

/** Every reply the session sent through Dispatch that the thread shows, each without the
 *  `Reply via Dispatch` label the card draws above it (`features/agent-view/AgentThread.tsx`). */
async function dispatchReplies(page: PageLike): Promise<string[]> {
  const texts = await page
    .getByTestId("agent-thread")
    .locator('[data-testid="agent-dispatch-reply"]')
    .allTextContents();
  return texts.map((text) => text.replace(/^\s*Reply via Dispatch\s*/, "").trim());
}

type StoredAnswer = {
  id: string;
  author: { kind: string; id: string };
  body: string;
};

function isAnswerFrom(reply: StoredAnswer, session: string): boolean {
  return (
    reply.author.kind === "session" &&
    reply.author.id === session &&
    /<!-- legion-answer:[^ ]+ -->/.test(reply.body)
  );
}

async function conversationAnswerRecord(
  page: PageLike,
  base: string,
  session: string,
  body: string
) {
  const response = await page.request.get(
    `${base}/api/v1/agents/${encodeURIComponent(session)}/messages`
  );
  if (!response.ok())
    throw new Error(`Dispatch refused the conversation message read (${response.status()})`);
  const records = (await response.json()) as {
    message: { id: string; body: string; deliveries?: { state: string; session_id?: string }[] };
    replies: StoredAnswer[];
  }[];
  const matches = records.filter(
    ({ message }) =>
      message.body === body &&
      message.deliveries?.length === 1 &&
      message.deliveries[0]?.state === "sent" &&
      message.deliveries[0].session_id === session
  );
  if (matches.length > 1) throw new Error("Dispatch stored the browser's question more than once");
  const record = matches[0];
  const answers = record?.replies.filter((reply) => isAnswerFrom(reply, session));
  if (answers && answers.length > 1)
    throw new Error("Dispatch stored more than one answer for the browser's question");
  if (record && answers?.[0]) return { id: record.message.id, answer: answers[0] };
}

async function collaborator(): Promise<void> {
  const [base, login, issue, session, role, body, seconds, shots] = args;
  if (!base || !login || !issue || !session || !role || !body || !seconds || !shots) {
    refuse(
      "usage: collaborator <dispatch-url> <login> <issue> <session> <role> <body> <seconds> <shots>"
    );
  }
  const limit = Number(seconds);
  if (!Number.isFinite(limit) || limit <= 0) {
    refuse(`seconds must be a positive number of seconds, not ${seconds}`);
  }
  const conversation = `/agents/${encodeURIComponent(session)}/live`;
  const seen: Record<string, unknown> = {
    issue: `/issues/${encodeURIComponent(issue)}/collaborators`,
    sent: body,
  };
  try {
    await withSignedInPage(login, async (page) => {
      try {
        await page.goto(`${base}${seen.issue as string}`);
        // The tab is the page's own, so the list it draws is the issue's record of who worked it;
        // its region renders only once the collaborators read has answered.
        await page.getByRole("tab", { name: "Collaborators" }).waitFor({ timeout: 30_000 });
        await page.getByRole("region", { name: "Legion agents" }).waitFor({ timeout: 30_000 });
        await page.screenshot({ fullPage: true, path: `${shots}-collaborators.png` });
        const listed = await listedAgents(page);
        seen.listed = listed;
        const picked = listed.filter(
          (agent) => agent.session === session && agent.role === role && agent.replacedBy === null
        );
        if (picked.length !== 1) {
          throw new Error(
            `the Collaborators view lists ${picked.length} rows for ${role} ${session} that no later session replaced, want 1`
          );
        }
        seen.picked = picked[0];
        if (picked[0]?.href !== conversation) {
          throw new Error(
            `${role} ${session}'s name links to ${picked[0]?.href ?? "nothing"}, not its conversation ${conversation}`
          );
        }
        // The link is followed as a reader follows it: the row's own name under Legion agents,
        // never the detail line's name for the session that replaced a row.
        await page
          .getByRole("region", { name: "Legion agents" })
          .locator(`[data-collaborator] [data-agent-name="${session}"]`)
          .locator("a")
          .click();
        await page.getByTestId("agent-thread").waitFor({ timeout: 30_000 });
        const reached = new URL(page.url()).pathname;
        if (reached !== conversation) {
          throw new Error(
            `the link led to ${reached}, not the agent's conversation ${conversation}`
          );
        }
        seen.conversation = reached;
        await page.screenshot({ fullPage: true, path: `${shots}-conversation.png` });
        // The mode is the page's own: a session the listener no longer lists advertises nothing,
        // and the composer offers a stopped agent Aside alone (`AgentConversationPage.tsx`,
        // deliveryModes). The person sends in the mode they are given.
        const picker = page.getByRole("combobox", { name: "Delivery mode" });
        await picker.waitFor({ timeout: 30_000 });
        await page.waitForTimeout(2_000);
        seen.mode = {
          options: await picker.evaluate((select) => {
            if (!(select instanceof HTMLSelectElement)) {
              throw new Error("the delivery mode control is not a select");
            }
            return Array.from(select.options, (option) => option.textContent ?? "");
          }),
          picked: await picker.inputValue(),
        };
        // The thread already holds the replies to every message this agent was sent before, the
        // closed issue's own thread among them, so the answer is the reply that was not there.
        const before = await dispatchReplies(page);
        seen.repliesBefore = before.length;
        const composer = page.getByTestId("agent-composer");
        await composer.locator("textarea").fill(body);
        await composer.getByRole("button", { name: "Send" }).click();
        const sentBy = Date.now() + 30_000;
        while (!(await threadMessages(page)).some((text) => text.includes(body))) {
          if (Date.now() > sentBy) throw new Error(`the thread never showed "${body}"`);
          await page.waitForTimeout(500);
        }
        await page.screenshot({ fullPage: true, path: `${shots}-sent.png` });
        // The page keeps itself current from Dispatch's live events; a reload every minute is the
        // belt to that brace, and the count says which of the two the answer arrived on.
        const started = Date.now();
        const deadline = started + limit * 1_000;
        let reloads = 0;
        for (;;) {
          const latest = await dispatchReplies(page);
          const answer = latest.find(
            (text) =>
              text.length > 0 &&
              latest.filter((reply) => reply === text).length >
                before.filter((reply) => reply === text).length
          );
          const record =
            answer === undefined
              ? undefined
              : await conversationAnswerRecord(page, base, session, body);
          if (answer !== undefined && record) {
            seen.message = record.id;
            seen.storedAnswer = record.answer.body;
            seen.session = session;
            seen.answer = answer;
            seen.waited = Math.round((Date.now() - started) / 1_000);
            seen.reloads = reloads;
            await page.screenshot({ fullPage: true, path: `${shots}-answer.png` });
            return;
          }
          if (Date.now() > deadline) {
            seen.waited = Math.round((Date.now() - started) / 1_000);
            seen.reloads = reloads;
            throw new Error(
              `no reply from ${session} on its conversation page within ${limit} s of the question`
            );
          }
          await page.waitForTimeout(2_000);
          if (Date.now() - started > (reloads + 1) * 60_000) {
            reloads += 1;
            await page.reload();
            await page.getByTestId("agent-thread").waitFor({ timeout: 30_000 });
          }
        }
      } catch (error) {
        await page
          .screenshot({ fullPage: true, path: `${shots}-failed.png` })
          .catch(() => undefined);
        throw error;
      }
    });
  } catch (error) {
    seen.error = error instanceof Error ? error.message : String(error);
    process.stdout.write(`${JSON.stringify(seen)}\n`);
    process.stderr.write(`dispatch-user-turns: collaborator: ${seen.error as string}\n`);
    process.exit(1);
  }
  process.stdout.write(`${JSON.stringify(seen)}\n`);
}

async function mention(): Promise<void> {
  const [base, login, issue, session, token, body, seconds, shots] = args;
  if (!base || !login || !issue || !session || !token || !body || !seconds || !shots) {
    refuse(
      "usage: mention <dispatch-url> <login> <issue> <session> <role-token> <body> <seconds> <shots>"
    );
  }
  const limit = Number(seconds);
  if (!Number.isFinite(limit) || limit <= 0) refuse("seconds must be positive");
  const seen: Record<string, unknown> = { issue, session, target: `role:${token}`, sent: body };
  try {
    await withSignedInPage(login, async (page) => {
      try {
        const id = await askThroughClosedIssuePicker(page, base, issue, token, body);
        seen.comment = id;
        await page.screenshot({ path: `${shots}-sent.png`, fullPage: true });
        const deadline = Date.now() + limit * 1_000;
        const readThread = `${base}/api/v1/comments/${encodeURIComponent(id)}`;
        for (;;) {
          const response = await page.request.get(readThread, { timeout: 5_000 });
          if (!response.ok())
            throw new Error(`Dispatch refused the stored thread read (${response.status()})`);
          const thread = (await response.json()) as {
            comment: {
              id: string;
              deliveries?: { target: string; session_id: string; state: string }[];
            };
            replies: {
              id: string;
              author: { kind: string; id: string };
              answers?: string;
              reply_to?: string;
              body: string;
            }[];
          };
          const deliveries = thread.comment.deliveries ?? [];
          const answers = thread.replies.filter(
            (reply) => (reply.answers ?? reply.reply_to) === id && isAnswerFrom(reply, session)
          );
          if (
            thread.comment.id === id &&
            deliveries.length === 1 &&
            deliveries[0]?.target === `role:${token}` &&
            deliveries[0].state === "sent" &&
            deliveries[0].session_id === session &&
            answers.length === 1 &&
            answers[0]
          ) {
            const answer = answers[0];
            seen.delivery = deliveries[0];
            seen.reply = answer.id;
            seen.storedAnswer = answer.body;
            // Reload the same Conversation and expand the exact stored question, then locate
            // the rendered reply by its stored ID rather than by text elsewhere on the page.
            await page.reload();
            const card = page.locator(`[data-turn="comment:${id}"]`);
            await card.getByRole("button", { exact: true, name: "Expand thread" }).click();
            const rendered = card.locator(`[data-reply][data-issue-comment-result="${answer.id}"]`);
            await rendered.waitFor({ timeout: 30_000 });
            seen.answer = await rendered.innerText();
            await page.screenshot({ path: `${shots}-answer.png`, fullPage: true });
            return;
          }
          if (Date.now() > deadline)
            throw new Error(
              `no delivered mention and marked reply from session ${session} for comment ${id}`
            );
          await page.waitForTimeout(1_000);
        }
      } catch (error) {
        await page
          .screenshot({ path: `${shots}-failed.png`, fullPage: true })
          .catch(() => undefined);
        throw error;
      }
    });
  } catch (error) {
    seen.error = error instanceof Error ? error.message : String(error);
    process.exitCode = 1;
  }
  process.stdout.write(`${JSON.stringify(seen)}\n`);
}

async function a21Mention(): Promise<void> {
  const [base, login, issue, token, body, omit] = args;
  if (!base || !login || !issue || !token || !body || !/^[a-z\d-]+$/u.test(token)) {
    refuse("usage: a21-mention <dispatch-url> <login> <issue> <role-token> <body> [omit-role]");
  }
  const issuePath = `/issues/${encodeURIComponent(issue)}`;
  await withSignedInPage(login, async (page) => {
    await page.goto(`${base}${issuePath}/conversation`);
    const form = page.getByRole("form", { name: "Comment composer" });
    const field = form.getByLabel("Comment");
    await field.fill("@");
    const list = page.getByRole("listbox", { name: "References" });
    await list.waitFor({ timeout: 30_000 });
    const option = `#ref-picker-role-${token}`;
    const role = list.getByRole("option", { name: token }).and(list.locator(option));
    await role.waitFor({ timeout: 30_000 });
    if (omit === "omit-role") {
      await page.addStyleTag({ content: `${option} { display: none !important; }` });
      await role.waitFor({ state: "hidden", timeout: 3_000 });
      if ((await field.inputValue()) !== "@") {
        throw new Error("hiding the implementer's role changed the draft");
      }
      process.stdout.write('{"missing":true}\n');
      return;
    }
    await role.click();
    const picked = `[@${token}](dispatch://role/${token})`;
    if ((await field.inputValue()) !== picked) {
      throw new Error("the picker did not insert the implementer's role reference");
    }
    await field.press("End");
    await field.pressSequentially(` ${body}`);
    const [response] = await Promise.all([
      page.waitForResponse(
        (result) =>
          new URL(result.url()).pathname === `/api/v1${issuePath}/comments` &&
          result.request().method() === "POST",
        { timeout: 30_000 }
      ),
      form.getByRole("button", { exact: true, name: "Send" }).click(),
    ]);
    if (!response.ok()) throw new Error("Dispatch did not accept the browser comment");
    process.stdout.write(`${JSON.stringify(await response.json())}\n`);
  });
}

if (import.meta.main) {
  if (command === "collaborator") await collaborator();
  else if (command === "mention") await mention();
  else if (command === "a21-mention") await a21Mention();
  else
    refuse(`unknown command ${command ?? "(none)"}: expected collaborator, mention or a21-mention`);
}
