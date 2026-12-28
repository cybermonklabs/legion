/** @stack real The asks, comments, messages and documents it quotes are seeded through the server, the
 *  threads the issue page's two views draw are the reader's unread replies and records the
 *  server keeps, and the answer it sends with a quote is read back from it. */

import { randomUUID } from "node:crypto";

import type { AskOption } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProjectDocument,
  dashboardOrigin,
  editArtifact,
  getArtifactBlocks,
  getArtifact,
  getIssue,
  renameArtifact,
  getAsk,
  getIssueEvents,
  handAskOn,
  listAskFollowers,
  rejectSuggestion,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { asTester, defineRule, PROJECT, seedProject, seedSurface, selectWords } from "./ask-card";
import {
  COMMENT_QUOTE,
  COMMENT_REWRITTEN,
  DRY_RUN_QUOTE,
  DRY_RUN_REWRITTEN,
  MESSAGE_QUOTE,
  ORDER_MESSAGE,
} from "./ask-card-fixtures";
import { itemOf, waitingOf } from "./dashboard-support";
import { setModelRules } from "./fake-model-helpers";
import { describeFocus, frameAndTask } from "./focus";
import { nextFrames, scrollOffsets } from "./frames";
import { inboxPane, inboxRow, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedAskThread,
  seedMessageThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { watchLiveSockets } from "./live-socket-watch";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

const WIDE = { height: 900, width: 1440 };

const ORDER_QUESTION =
  "Which service moves first?\n\nThe **ledger** moves on Monday, and `renew` runs every 20 seconds.";
const ORDER_OPTIONS: readonly AskOption[] = [{ label: "Ledger first" }, { label: "Mirror first" }];
const ORDER_QUOTE =
  "> The **ledger** moves on Monday, and `renew` runs every 20 seconds.\n>\n> Ledger first\n\n";

const DESCRIBED_OPTIONS: readonly AskOption[] = [
  { description: "Run \\_\\_tests\\_\\_ before the move.", label: "Run it first" },
  { description: "Audit after the move.", label: "Move first" },
];
const DESCRIBED_QUOTE = "> Run it first\n>\n> Run \\_\\_tests\\_\\_ before the move.\n\n";

const FLIP_QUESTION = "R3 flip audit: go with B per the train?";
const TYPED = "Flip. One thing I can't read here:";

const LIST_REPLY =
  "Done. `--dry-run` now prints:\n\n- `skip` and the lease's id, for a lease another holder has\n- `stale` and the id, for a lease past its renewal";
const LIST_QUOTE =
  "> - `skip` and the lease's id, for a lease another holder has\n>\n> - `stale` and the id, for a lease past its renewal\n\n";

async function seedAsk(
  question: string,
  options: readonly AskOption[],
  title: string
): Promise<{ askId: string; issueKey: string }> {
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: `# ${title}\n`,
    title,
  });
  const ask = await createAsk(
    issue.key,
    { options: [...options], question, urgency: "high" },
    asTester
  );
  return { askId: ask.id, issueKey: issue.key };
}

function bar(page: Page): Locator {
  return page.locator("[data-selection-bar]");
}

async function barActions(page: Page): Promise<string[]> {
  await expect(bar(page)).toBeVisible();
  return bar(page)
    .locator("[data-selection-action]")
    .evaluateAll((actions) => actions.map((action) => action.textContent ?? ""));
}

function quoteButton(page: Page): Locator {
  return bar(page).locator('[data-selection-action="Quote reply"]');
}

async function selectAcross(from: Locator, start: string, to: Locator, end: string): Promise<void> {
  const last = await to.elementHandle();
  try {
    await from.evaluate(
      (first, words) => {
        const find = (root: Node, wanted: string, after?: { node: Node; at: number }) => {
          const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            if (
              after !== undefined &&
              node !== after.node &&
              (after.node.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING) === 0
            ) {
              continue;
            }
            const at = (node.textContent ?? "").indexOf(
              wanted,
              node === after?.node ? after.at : 0
            );
            if (at >= 0) return { at, node };
          }
          throw new Error(`no text holds ${JSON.stringify(wanted)}`);
        };
        const head = find(first, words.start);
        const tail = find(words.last ?? first, words.end, head);
        const range = document.createRange();
        range.setStart(head.node, head.at);
        range.setEnd(tail.node, tail.at + words.end.length);
        const selection = window.getSelection();
        selection?.removeAllRanges();
        selection?.addRange(range);
      },
      { end, last, start }
    );
  } finally {
    await last.dispose();
  }
}

async function dragOver(page: Page, scope: Locator, words: string, last = words): Promise<void> {
  const ends = await scope.evaluate(
    (root, wanted) => {
      const point = (text: string, start: boolean) => {
        const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
        for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
          const at = node.textContent?.indexOf(text) ?? -1;
          if (at < 0) continue;
          const range = document.createRange();
          range.setStart(node, start ? at : at + text.length - 1);
          range.setEnd(node, start ? at + 1 : at + text.length);
          const box = range.getBoundingClientRect();
          return { x: start ? box.left + 1 : box.right - 1, y: box.top + box.height / 2 };
        }
        throw new Error(`no text holds ${JSON.stringify(text)}`);
      };
      return { from: point(wanted.words, true), to: point(wanted.last, false) };
    },
    { last, words }
  );
  await page.mouse.move(ends.from.x, ends.from.y);
  await page.mouse.down();
  await page.mouse.move(ends.to.x, ends.to.y, { steps: 8 });
  await page.mouse.up();
}

async function expectQuoted(box: Locator, value: string): Promise<void> {
  await expect(box).toHaveValue(value);
  await expect(box).toBeFocused();
  await expect
    .poll(() =>
      box.evaluate((field) => {
        const area = field as HTMLTextAreaElement;
        return area.selectionStart === area.value.length && area.selectionEnd === area.value.length;
      })
    )
    .toBe(true);
}

async function releaseFocus(page: Page): Promise<void> {
  await page.evaluate(() => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) active.blur();
  });
}

const ABSENT_READS = 6;

async function expectNoneThroughout(
  what: string,
  found: () => Promise<readonly string[]>
): Promise<void> {
  let reads = 0;
  await expect
    .poll(
      async () => {
        expect(await found(), `${what}, at read ${reads + 1} of ${ABSENT_READS}`).toEqual([]);
        reads += 1;
        return reads;
      },
      { intervals: [100], message: `${what}: ${ABSENT_READS} reads`, timeout: 10_000 }
    )
    .toBe(ABSENT_READS);
}

async function expectNoQuoteReply(page: Page): Promise<void> {
  await expectNoneThroughout("the bars over the selection", () => bar(page).allTextContents());
  await page.keyboard.press("q");
  await expectNoneThroughout("the boxes holding a quote", () =>
    page
      .locator("textarea")
      .evaluateAll((boxes) =>
        boxes
          .map((box) => (box as HTMLTextAreaElement).value)
          .filter((value) => value.includes(">"))
      )
  );
}

// SLOW(>=2s): a seed, the Inbox, and one selection quoted twice, by the bar's button and by q.
test("in the Inbox the bar over an ask's question and first option offers Quote reply and Define, and both quote each shown block in Markdown", async ({
  page,
}) => {
  await seedProject();
  const { askId } = await seedAsk(ORDER_QUESTION, ORDER_OPTIONS, "Move order");
  await page.goto(`/?item=${askId}`);
  const card = inboxPane(page).locator(`[data-ask-card="${askId}"]`);
  await expect(card).toBeVisible();
  const box = card.locator("[data-ask-answer]");
  const select = () =>
    selectAcross(
      card.locator("[data-ask-question]"),
      "The ",
      card.locator("fieldset"),
      "Ledger first"
    );

  await select();
  expect(await barActions(page)).toEqual(["Quote replyq", "Defined"]);
  await quoteButton(page).click();
  await expectQuoted(box, ORDER_QUOTE);
  await expect(bar(page)).toHaveCount(0);

  await box.fill("");
  await releaseFocus(page);
  await select();
  await expect(bar(page)).toBeVisible();
  await page.keyboard.press("q");
  await expectQuoted(box, ORDER_QUOTE);
});

// SLOW(>=2s): two asks quoted in the Inbox, one answered, then its record read on its issue.
test("two options quote as two blocks, a described option's label and description apart, and a quoted __tests__ is sent and drawn as it reads", async ({
  page,
}) => {
  await seedProject();
  const order = await seedAsk(ORDER_QUESTION, ORDER_OPTIONS, "Move order");
  const audit = await seedAsk(
    "Should the audit run before the ledger moves?",
    DESCRIBED_OPTIONS,
    "Audit order"
  );

  await page.goto(`/?item=${order.askId}`);
  const orderCard = inboxPane(page).locator(`[data-ask-card="${order.askId}"]`);
  await expect(orderCard).toBeVisible();
  const orderOptions = orderCard.locator("fieldset");
  await selectAcross(orderOptions, "Ledger first", orderOptions, "Mirror first");
  await expect(bar(page)).toBeVisible();
  await page.keyboard.press("q");
  await expectQuoted(
    orderCard.locator("[data-ask-answer]"),
    "> Ledger first\n>\n> Mirror first\n\n"
  );

  await page.goto(`/?item=${audit.askId}`);
  const auditCard = inboxPane(page).locator(`[data-ask-card="${audit.askId}"]`);
  await expect(auditCard).toBeVisible();
  const auditOptions = auditCard.locator("fieldset");
  await expect(auditOptions).toContainText("Run __tests__ before the move.");
  await selectAcross(auditOptions, "Run it first", auditOptions, "before the move.");
  await expect(bar(page)).toBeVisible();
  await page.keyboard.press("q");
  const box = auditCard.locator("[data-ask-answer]");
  await expectQuoted(box, DESCRIBED_QUOTE);

  await auditCard.getByRole("radio", { name: /^Run it first/ }).check();
  await auditCard.locator("[data-ask-action]").click();
  await expect
    .poll(async () => (await getAsk(audit.askId)).ask.answer?.text ?? "")
    .toContain("> Run \\_\\_tests\\_\\_ before the move.");
  await page.goto(`/issues/${audit.issueKey}/conversation`);
  const quote = page.locator(`[data-turn="ask:${audit.askId}"] blockquote`);
  await expect(quote).toContainText("Run __tests__ before the move.");
  await expect(quote.locator("strong")).toHaveCount(0);
});

// SLOW(>=2s): an issue page, a compact card quoted twice, then an answered ask changed and quoted.
test("on an issue's page Quote reply opens a compact card's box, follows typed text, leaves Ask back as the typed line does, and quotes while an answer is changed", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Flip audit\n",
    title: "Flip audit",
  });
  const flip = await createAsk(
    issue.key,
    { options: [{ label: "Keep" }, { label: "Flip" }], question: FLIP_QUESTION, urgency: "high" },
    asTester
  );
  const shipped = await createAsk(
    issue.key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship the **mirror** on Monday?",
      urgency: "med",
    },
    asTester
  );
  await answerAsk(shipped.id, { expected_edited_at: null, selected: ["Ship"] });

  await page.goto(`/issues/${issue.key}/conversation`);
  const card = page.locator(`[data-turn] [data-ask-card="${flip.id}"]`);
  await expect(card).toBeVisible();
  const question = card.locator("[data-ask-question]");
  const box = card.locator("[data-ask-answer]");
  const answer = card.locator("[data-ask-action]");
  await expect(box).toHaveValue("");
  await expect(box).not.toBeFocused();
  await selectWords(question, "go with B per the train?");
  expect(await barActions(page)).toEqual(["Quote replyq", "Defined"]);
  await quoteButton(page).click();
  await expectQuoted(box, "> go with B per the train?\n\n");

  await box.fill(TYPED);
  await releaseFocus(page);
  await expect(answer).toHaveText("Ask back");
  await expect(answer).toBeEnabled();
  await selectWords(question, "go with B per the train?");
  await expect(bar(page)).toBeVisible();
  await page.keyboard.press("q");
  await expectQuoted(box, `${TYPED}\n\n> go with B per the train?\n\n`);
  await expect(answer).toHaveText("Ask back");
  await expect(answer).toBeEnabled();

  const changed = page.locator(`[data-turn="ask:${shipped.id}"]`);
  await changed.getByRole("button", { name: "Change answer" }).click();
  const changedCard = changed.locator(`[data-ask-card="${shipped.id}"]`);
  await releaseFocus(page);
  await selectWords(changedCard.locator("[data-ask-question]"), "mirror");
  expect(await barActions(page)).toEqual(["Quote replyq", "Defined"]);
  await page.keyboard.press("q");
  await expectQuoted(changedCard.locator("[data-ask-answer]"), "> **mirror**\n\n");
});

// SLOW(>=2s): an issue page, a drag over an ask's question, and its definition.
test("on an issue's page d defines the words of an ask's question selected with the mouse", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await seedProject();
  const { askId, issueKey } = await seedAsk(ORDER_QUESTION, ORDER_OPTIONS, "Move order");
  const meaning = "The service of record whose rows the mirror copies.";
  await setModelRules([defineRule("ledger", meaning, [])]);
  await page.goto(`/issues/${issueKey}/conversation`);
  const card = page.locator(`[data-turn] [data-ask-card="${askId}"]`);
  await expect(card).toBeVisible();
  await dragOver(page, card.locator("[data-ask-question]"), "ledger");
  expect(await barActions(page)).toEqual(["Quote replyq", "Defined"]);
  await expect(card).toBeFocused();
  await page.keyboard.press("d");
  await expect(page.locator("[data-define-popover]")).toContainText(meaning);
});

// SLOW(>=2s): the Conversation tab and the spec, each with a thread opened by a quote.
test("a comment on the Conversation tab and one in a document's margin quote into their thread's reply box, and offer no Define", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Lease mirror\n\nThe mirror keeps one lease per shard.\n",
    title: "Lease mirror",
  });
  const timeline = await createComment(
    issue.key,
    { body: "Of last week's 412 refused leases, 9 went through on a retry." },
    asTester
  );
  const margin = await createComment(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "one lease per shard" },
      body: "A retry wins back **very little**.",
    },
    asTester
  );

  await page.goto(`/issues/${issue.key}/conversation`);
  const turn = page.locator(`[data-turn="comment:${timeline.id}"]`);
  await turn.getByRole("button", { name: "Expand thread" }).click();
  const thread = turn.locator(`[data-margin-item="${timeline.id}"]`);
  await expect(thread.getByRole("textbox", { name: "Reply" })).toBeVisible();
  await releaseFocus(page);
  await selectWords(thread.locator(".dispatch-markdown").first(), "9 went through on a retry.");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(
    thread.getByRole("textbox", { name: "Reply" }),
    "> 9 went through on a retry.\n\n"
  );

  page.on("dialog", (dialog) => void dialog.accept());
  await page.goto(`/issues/${issue.key}/spec`);
  const card = page
    .getByRole("complementary", { name: "Review margin" })
    .locator(`[data-margin-item="${margin.id}"]`);
  await card.getByRole("button", { name: "A retry wins back very little." }).click();
  await expect(card).toHaveAttribute("aria-expanded", "true");
  await expect(card.getByRole("textbox", { name: "Reply" })).toBeVisible();
  const body = card.locator(".dispatch-markdown").filter({ hasText: "A retry wins back" });
  await expect(body).toBeVisible();
  await releaseFocus(page);
  await selectAcross(body, "A retry", body, ".");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(
    card.getByRole("textbox", { name: "Reply" }),
    "> A retry wins back **very little**.\n\n"
  );
});

// SLOW(>=2s): two asks with replies in their threads, each quoted from the Conversation tab.
test("a reply under an answered ask quotes into its thread's reply box, and a reply in an open ask's thread into the ask's answer box with no Define", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Dry run\n",
    title: "Dry run",
  });
  const answered = await seedAskThread(
    issue.key,
    "What should `--dry-run` print for a lease the tool leaves alone?",
    LIST_REPLY
  );
  const open = await createAsk(
    issue.key,
    {
      options: [{ label: "Ship" }, { label: "Hold" }],
      question: "Ship `--dry-run` on Monday?",
      urgency: "med",
    },
    asTester
  );
  await createComment(
    issue.key,
    { ask_id: open.id, body: "The tool holds **one lease** per shard." },
    asTester
  );

  await page.goto(`/issues/${issue.key}/conversation`);
  const answeredTurn = page.locator(`[data-turn="ask:${answered}"]`);
  const answeredThread = answeredTurn.locator("[data-ask-thread]");
  await expect(answeredThread).toContainText("for a lease past its renewal");
  await selectAcross(answeredThread, "skip", answeredThread, "renewal");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(answeredTurn.getByRole("textbox", { name: "Reply" }), LIST_QUOTE);

  const openTurn = page.locator(`[data-turn="ask:${open.id}"]`);
  const openThread = openTurn.locator("[data-ask-thread]");
  await expect(openThread).toContainText("one lease");
  await releaseFocus(page);
  await selectAcross(openThread, "The tool holds", openThread, "per shard.");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(
    openTurn.locator("[data-ask-answer]"),
    "> The tool holds **one lease** per shard.\n\n"
  );
});

// SLOW(>=2s): an answered ask with a reply, quoted from the Conversation tab.
test("a mouse drag over a reply under an answered ask and q quote it into the thread's reply box, which takes the focus", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Dry run\n",
    title: "Dry run",
  });
  const answered = await seedAskThread(
    issue.key,
    "What should `--dry-run` print for a lease the tool leaves alone?",
    LIST_REPLY
  );

  await page.goto(`/issues/${issue.key}/conversation`);
  const answeredTurn = page.locator(`[data-turn="ask:${answered}"]`);
  const answeredThread = answeredTurn.locator("[data-ask-thread]");
  await expect(answeredThread).toContainText("for a lease past its renewal");
  await dragOver(page, answeredThread, "skip", "renewal");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  const pressed = await describeFocus(page);
  await page.keyboard.press("q");
  const box = answeredTurn.getByRole("textbox", { name: "Reply" });
  await expect(box).toHaveValue(LIST_QUOTE);
  await expect(box, `the drag left the focus on ${pressed}`).toBeFocused();
  await expectQuoted(box, LIST_QUOTE);
});

const RECOVERY_QUESTION = "Does the ledger recover without moving the reader?";
const RECOVERY_WORDS = "ledger recover";
const RECOVERY_QUOTE = "> ledger recover\n\n";
const CACHED_REPLY = "This settled reply is cached before the background read fails.";
const RECOVERY_RETRY = "Replies unavailable — retry";

interface QuoteRecoverySeed {
  readonly askId: string;
  readonly issueKey: string;
}

async function seedQuoteRecovery(): Promise<QuoteRecoverySeed> {
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Quote recovery\n",
    title: "Quote recovery",
  });
  const askId = await seedAskThread(issue.key, RECOVERY_QUESTION, CACHED_REPLY);
  const saved = await getAsk(askId);
  expect(saved.ask, "SETUP: the real server must hold an answered target ask").toMatchObject({
    id: askId,
    state: "answered",
  });
  expect(saved.replies, "SETUP: the real server must hold the target's cached reply").toEqual([
    expect.objectContaining({ body: CACHED_REPLY }),
  ]);
  return { askId, issueKey: issue.key };
}

async function deferAskQuote(
  page: Page,
  seed: QuoteRecoverySeed,
  recoveryReleased: Promise<void>,
  activateRetry: (retry: Locator) => Promise<void> = (retry) => retry.click()
) {
  const targetPath = `/api/v1/asks/${seed.askId}`;
  const asksPath = `/api/v1/issues/${seed.issueKey}/asks`;
  const followerId = `e2e-quote-recovery-${randomUUID()}`;
  let phase: "pass" | "fail" | "hold" = "pass";
  let failedReads = 0;
  let heldReads = 0;
  let recoveryStatus: number | undefined;
  let recoveryBody: unknown;
  let asksReads = 0;
  page.on("request", (request) => {
    if (request.method() === "GET" && new URL(request.url()).pathname === asksPath) asksReads += 1;
  });
  await page.route(
    (url) => url.pathname === targetPath,
    async (route) => {
      if (route.request().method() !== "GET" || phase === "pass") {
        await route.fallback();
        return;
      }
      if (phase === "fail") {
        failedReads += 1;
        await route.fulfill({
          contentType: "application/json",
          json: { code: "THREAD_UNAVAILABLE", error: "Temporary target thread read failure" },
          status: 503,
        });
        return;
      }
      const response = await route.fetch();
      recoveryStatus = response.status();
      recoveryBody = await response.json();
      heldReads += 1;
      await recoveryReleased;
      await route.fulfill({ response });
    }
  );

  const sockets = watchLiveSockets(page);
  await page.goto(`/issues/${seed.issueKey}/conversation`);
  const turn = page.locator(`[data-turn="ask:${seed.askId}"]`);
  const record = turn.locator(`[data-ask-record="${seed.askId}"]`);
  const reply = turn.getByRole("textbox", { exact: true, includeHidden: true, name: "Reply" });
  const retry = turn.getByRole("button", { exact: true, name: RECOVERY_RETRY });
  await expect(record, "SETUP: the answered ask's settled record must be visible").toBeVisible();
  await expect(
    record,
    "SETUP: the settled record must contain the original question"
  ).toContainText(RECOVERY_QUESTION);
  await expect(
    turn.locator("[data-ask-thread]"),
    "SETUP: successful Conversation data must already render the target's cached reply"
  ).toContainText(CACHED_REPLY);
  await expect(
    turn.getByRole("button", { exact: true, name: "Write a reply" }),
    "SETUP: the real Conversation reply disclosure must start collapsed"
  ).toHaveAttribute("aria-expanded", "false");
  await expect(reply, "SETUP: no Reply textarea may be mounted before the quote").toHaveCount(0);
  await expect
    .poll(() => sockets.received.includes("events_start"), {
      message: "SETUP: the real live event feed must start before the follower write",
    })
    .toBe(true);
  const asksBefore = await settledValue(
    "SETUP: the Conversation asks read count settles",
    async () => asksReads
  );
  const followers = await listAskFollowers(seed.askId);
  expect(
    (followers.followers ?? []).some((row) => row.session_id === followerId),
    "SETUP: the new follower must not already follow the target ask"
  ).toBe(false);

  phase = "fail";
  const followed = await page.request.put(`${targetPath}/followers/${followerId}`, {
    data: {},
    headers: { Origin: dashboardOrigin },
  });
  expect(
    followed.status(),
    "SETUP: alice's person-authenticated request must add the new follower"
  ).toBe(204);
  expect(
    (await getIssueEvents(seed.issueKey)).some(
      (event) =>
        event.type === "ask.follower_added" &&
        event.actor.kind === "user" &&
        event.actor.id === "alice" &&
        event.payload.ask_id === seed.askId &&
        event.payload.session_id === followerId
    ),
    "SETUP: the server must record the actual target follower-change event"
  ).toBe(true);
  await expect(
    retry,
    "SETUP: background target-read failure must reach the real Replies unavailable — retry UI"
  ).toBeVisible({ timeout: 20_000 });
  expect(
    failedReads,
    "SETUP: the follower event must actually fetch the failed target GET"
  ).toBeGreaterThan(0);
  expect(asksReads, "SETUP: the follower event must not reseed Conversation's asks list").toBe(
    asksBefore
  );
  await expect(
    record,
    "SETUP: the settled record must survive beside the thread error"
  ).toBeVisible();
  await expect(reply, "SETUP: the error UI must keep the Reply textarea unmounted").toHaveCount(0);

  await record.scrollIntoViewIfNeeded();
  await record.getByText(RECOVERY_QUESTION, { exact: true }).click();
  await selectWords(record, RECOVERY_WORDS);
  const selectionBar = page.locator("[data-selection-bar]");
  await expect(
    selectionBar,
    "SETUP: selecting the real settled record must offer Quote reply"
  ).toBeVisible();
  await expect(
    selectionBar.locator("[data-selection-action]"),
    "SETUP: the settled record must offer the real Quote reply/q action, not Define"
  ).toHaveText(["Quote replyq"]);
  await page.keyboard.press("q");
  await nextFrames(page);
  await frameAndTask(page);
  await expect(
    reply,
    "SETUP: real Quote reply must remain deferred while the cached thread stays in error"
  ).toHaveCount(0);

  phase = "hold";
  await retry.focus();
  await activateRetry(retry);
  await expect
    .poll(() => heldReads, { message: "SETUP: real Retry must request a recoverable target GET" })
    .toBe(1);
  expect(
    recoveryStatus,
    "SETUP: the held recovery must be the actual server's successful GET"
  ).toBe(200);
  expect(
    recoveryBody,
    "SETUP: recovery must retain the answered ask and its actual reply"
  ).toMatchObject({
    ask: { id: seed.askId, state: "answered" },
    replies: [expect.objectContaining({ body: CACHED_REPLY })],
  });
  await nextFrames(page);
  await frameAndTask(page);
  await expect(
    retry,
    "SETUP: cached-data Retry must retain the thread error until recovery"
  ).toBeVisible();
  await expect(
    reply,
    "SETUP: Reply textarea must still be absent while the successful Retry response is held"
  ).toHaveCount(0);
  return { reply, retry };
}

const quoteRecoveryCases = [
  { kind: "stable", title: "keeps an outside control focused" },
  { kind: "removed", title: "keeps body focused after another session removes a control" },
  { kind: "stays", title: "reader stays beside the deferred quote" },
] as const;

for (const variant of quoteRecoveryCases) {
  // SLOW(>=2s): a real live invalidation exhausts read retries before a successful Retry is held.
  test(`cached ask quote recovery ${variant.title} @webkit`, async ({ page }, testInfo) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    const seed = await seedQuoteRecovery();
    let siblingId: string | undefined;
    if (variant.kind === "removed") {
      const sibling = await createAsk(
        seed.issueKey,
        {
          options: [{ label: "Ship" }, { label: "Hold" }],
          question: "Can the other session finish this sibling question?",
        },
        asSession()
      );
      siblingId = sibling.id;
      await handAskOn(sibling.id, "bob");
    }
    const recovery = Promise.withResolvers<void>();
    try {
      const target = await deferAskQuote(page, seed, recovery.promise);
      const outside = page.getByRole("textbox", { exact: true, name: "Comment" });
      if (variant.kind === "stable") {
        await expect(
          outside,
          "SETUP: the stable outside Comment control must be visible"
        ).toBeVisible();
        await outside.focus();
        await expect(
          outside,
          "SETUP: the reader must move focus outside the deferred quote"
        ).toBeFocused();
      }
      if (variant.kind === "removed") {
        if (siblingId === undefined) throw new Error("SETUP: no real sibling ask was seeded");
        const sibling = page.locator(`[data-turn="ask:${siblingId}"]`);
        const control = sibling.getByRole("radio", {
          exact: true,
          includeHidden: true,
          name: "Ship",
        });
        await expect(control, "SETUP: the real sibling's outside control must exist").toBeVisible();
        await control.focus();
        await expect(
          control,
          "SETUP: the reader must focus the sibling's removable control"
        ).toBeFocused();
        await answerAsk(
          siblingId,
          { expected_edited_at: null, selected: ["Ship"] },
          { login: "bob" }
        );
        expect(
          (await getAsk(siblingId)).ask.answer?.user,
          "SETUP: a different real session must answer the sibling"
        ).toBe("bob");
        await expect(
          control,
          "SETUP: the live sibling answer must remove the focused control"
        ).toHaveCount(0);
        await nextFrames(page);
        await frameAndTask(page);
        await expect(
          page.locator("body"),
          "SETUP: actual control removal must leave body focus before recovery"
        ).toBeFocused();
        await expect(
          target.retry,
          "SETUP: the target must stay in its cached error through sibling removal"
        ).toBeVisible();
        await expect(
          target.reply,
          "SETUP: sibling removal must not consume the target quote early"
        ).toHaveCount(0);
      }
      if (variant.kind === "stays") {
        await expect(
          target.retry,
          "SETUP: the reader-stays counterpart must keep Retry focused"
        ).toBeFocused();
      }
      await nextFrames(page);
      await frameAndTask(page);
      const offsets = await scrollOffsets(page);
      const before = await settledValue(
        "SETUP: every scroll offset settles before recovery",
        offsets
      );
      const focusBefore = await describeFocus(page);
      recovery.resolve();

      await expect(
        target.reply,
        "CONSUMER: recovery must mount the actual visible Reply textarea"
      ).toBeVisible();
      await expect(
        target.reply,
        "CONSUMER: the real quoted words must enter the actual visible draft, not remain unconsumed"
      ).toHaveValue(RECOVERY_QUOTE);
      await nextFrames(page);
      await frameAndTask(page);
      const after = await settledValue(
        "CONSUMER: every scroll offset settles after quote intake",
        offsets
      );
      await testInfo.attach("quote-recovery-observation", {
        body: JSON.stringify({
          after,
          before,
          focusAfter: await describeFocus(page),
          focusBefore,
          variant: variant.kind,
        }),
        contentType: "application/json",
      });
      if (variant.kind === "stable") {
        await expect
          .soft(
            outside,
            "CONSUMER: deferred quote recovery must not steal the reader's outside focus"
          )
          .toBeFocused();
      }
      if (variant.kind === "removed") {
        await expect
          .soft(
            page.locator("body"),
            "CONSUMER: deferred quote recovery must preserve body focus after real control removal"
          )
          .toBeFocused();
      }
      if (variant.kind === "stays") {
        await expect(
          target.reply,
          "COUNTERPART: a reader who stays must receive quote focus"
        ).toBeFocused();
        expect(
          await target.reply.evaluate((node) => {
            const field = node as HTMLTextAreaElement;
            return [field.selectionStart, field.selectionEnd];
          }),
          "COUNTERPART: quote intake must place the actual draft's caret after the quote"
        ).toEqual([RECOVERY_QUOTE.length, RECOVERY_QUOTE.length]);
      } else {
        expect
          .soft(
            after,
            "CONSUMER: deferred quote recovery must leave every recorded scroll offset unchanged"
          )
          .toEqual(before);
      }
    } finally {
      recovery.resolve();
    }
  });
}

test.describe(() => {
  test.use({ hasTouch: true });

  // SLOW(>=2s): a real live invalidation exhausts read retries before a successful Retry is held.
  test("cached ask quote recovery reader taps Retry and keeps the deferred quote landing @webkit", async ({
    page,
  }) => {
    await page.setViewportSize(WIDE);
    const seed = await seedQuoteRecovery();
    const recovery = Promise.withResolvers<void>();
    try {
      const target = await deferAskQuote(page, seed, recovery.promise, async (retry) => {
        await retry.evaluate((button) => {
          button.addEventListener(
            "touchstart",
            (event) => button.setAttribute("data-quote-retry-touch", String(event.isTrusted)),
            { capture: true, once: true }
          );
        });
        await retry.tap();
        await expect(
          retry,
          "SETUP: the real Retry must receive a trusted touchstart"
        ).toHaveAttribute("data-quote-retry-touch", "true");
      });
      await expect(
        target.retry,
        "SETUP: the reader who tapped Retry must keep Retry focused"
      ).toBeFocused();
      await nextFrames(page);
      await frameAndTask(page);
      recovery.resolve();

      await expect(
        target.reply,
        "CONSUMER: recovery must mount the actual visible Reply textarea"
      ).toBeVisible();
      await expect(
        target.reply,
        "CONSUMER: the real quoted words must enter the actual visible draft, not remain unconsumed"
      ).toHaveValue(RECOVERY_QUOTE);
      await nextFrames(page);
      await frameAndTask(page);
      await expect(
        target.reply,
        "COUNTERPART: a reader who taps Retry and stays must receive quote focus"
      ).toBeFocused();
      expect(
        await target.reply.evaluate((node) => {
          const field = node as HTMLTextAreaElement;
          return [field.selectionStart, field.selectionEnd];
        }),
        "COUNTERPART: quote intake must place the actual draft's caret after the quote"
      ).toEqual([RECOVERY_QUOTE.length, RECOVERY_QUOTE.length]);
    } finally {
      recovery.resolve();
    }
  });
});

// SLOW(>=2s): a project document opened in the Inbox's column at its block, and a quote.
test("a comment drawn under its block in a document quotes into its thread's reply box", async ({
  page,
}) => {
  await seedProject();
  const document = await createProjectDocument(PROJECT, {
    content: "# Mirror runbook\n\nThe mirror replays the ledger on a cold start.\n",
    name: "mirror-runbook.md",
  });
  const root = await createArtifactComment(document.artifact.id, {
    anchor: { artifact: document.artifact.slug, quote: "replays the ledger" },
    body: "How far back does a cold start replay?",
  });
  await createArtifactComment(
    document.artifact.id,
    { body: "One hour, then it **gives up**.", reply_to: root.id },
    asSession()
  );

  await page.goto("/");
  await selectRow(page, replyRowId(root.id));
  const pane = inboxPane(page);
  const thread = pane
    .locator(`[data-dispatch-thread-anchor="${root.anchor?.block_id ?? ""}"]`)
    .locator("[data-inbox-thread-body]");
  const reply = thread.locator(".dispatch-markdown").filter({ hasText: "One hour" });
  await expect(reply).toBeVisible();
  await selectAcross(reply, "One hour", reply, ".");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(
    thread.getByRole("textbox", { name: "Reply" }),
    "> One hour, then it **gives up**.\n\n"
  );
});

// SLOW(>=2s): three pages - the Conversation tab, the Agents page and the Inbox - each quoted once.
test("a message on the Conversation tab and on the Agents page sets the composer to reply to it with the quote, and one read in the Inbox quotes into its thread's reply box", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await setLiveSessions([THREAD_SESSION]);
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Rollout\n",
    title: "Rollout",
  });
  const message = await createMessage(
    issue.key,
    { body: "The mirror can move on any day.\n\nThe ledger follows on **Thursday**." },
    asSession()
  );
  const conversation = await seedMessageThread(
    issue.key,
    "Where is the nightly build?",
    "It moved to the `north` runner."
  );
  await seedAgentThread({
    body: "Which checks have you read?",
    replies: ["Both hold: the mirror keeps **one lease per shard**."],
  });

  await page.goto(`/issues/${issue.key}/conversation`);
  const turn = page.locator(`[data-turn="message:${message.id}"]`);
  const body = turn.locator(".dispatch-markdown").first();
  await expect(body).toContainText("The ledger follows on Thursday.");
  await selectAcross(body, "The ledger", body, ".");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  const docked = page
    .getByRole("form", { name: "Comment composer" })
    .filter({ has: page.getByRole("textbox", { exact: true, name: "Comment" }) });
  await expectQuoted(
    docked.getByRole("textbox", { exact: true, name: "Comment" }),
    "> The ledger follows on **Thursday**.\n\n"
  );
  await expect(docked).toContainText("Replying to");

  await page.goto("/agents");
  const row = page.locator(`[data-agent-row="${THREAD_SESSION.session_id}"]`);
  await row.locator("[data-agent-toggle]").click();
  const reply = row.locator(".dispatch-markdown").filter({ hasText: "Both hold" });
  await expect(reply).toBeVisible();
  await releaseFocus(page);
  await selectAcross(reply, "Both hold", reply, ".");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  const composer = row.locator("[data-agent-composer]");
  await expectQuoted(
    composer.locator("textarea"),
    "> Both hold: the mirror keeps **one lease per shard**.\n\n"
  );
  await expect(composer).toContainText("Replying to");

  await page.goto("/");
  await selectRow(page, replyRowId(conversation));
  const thread = inboxPane(page).locator('[data-inbox-thread-body="message"]');
  const answer = thread.locator(".dispatch-markdown").filter({ hasText: "It moved" });
  await expect(answer).toBeVisible();
  await selectAcross(answer, "It moved", answer, "runner.");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(thread.locator("textarea"), "> It moved to the `north` runner.\n\n");
});

// SLOW(>=2s): an agent thread opened in the Inbox's column, and a quote into its composer.
test("an agent thread read in the Inbox quotes into its composer", async ({ page }) => {
  await page.setViewportSize(WIDE);
  await setLiveSessions([THREAD_SESSION]);
  const agentThread = await seedAgentThread({
    body: "Which checks have you read?",
    replies: ["Both hold: the mirror keeps **one lease per shard**."],
  });
  await page.goto("/");
  await selectRow(page, agentRowId(agentThread));
  const thread = inboxPane(page).locator('[data-inbox-thread-body="agent"]');
  const reply = thread
    .locator("[data-inbox-thread-turn] .dispatch-markdown")
    .filter({ hasText: "Both hold" });
  await expect(reply).toBeVisible();
  await selectAcross(reply, "Both hold", reply, ".");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(
    thread.locator("[data-inbox-agent-composer] textarea"),
    "> Both hold: the mirror keeps **one lease per shard**.\n\n"
  );
});

async function seedIssuePageThreads() {
  await setLiveSessions([THREAD_SESSION]);
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Lease mirror\n",
    title: "Lease mirror",
  });
  const comment = await createComment(issue.key, { body: "Is the flip audit done?" });
  const commentReply = await createComment(
    issue.key,
    { body: COMMENT_REWRITTEN, reply_to: comment.id },
    asSession()
  );
  const message = await createMessage(issue.key, { body: "When can the ledger move?" });
  const messageReply = await createMessage(
    issue.key,
    { body: ORDER_MESSAGE.body, in_reply_to: message.id },
    asSession()
  );
  const ask = await createAsk(
    issue.key,
    {
      options: DRY_RUN_REWRITTEN.options.map((option) => ({ ...option })),
      question: DRY_RUN_REWRITTEN.question,
      urgency: "high",
    },
    asTester
  );
  return { ask: ask.id, comment, commentReply, issueKey: issue.key, message, messageReply };
}

async function quoteComment(page: Page, entry: Locator, box: Locator): Promise<void> {
  await expect(entry).toContainText("so a retry wins back very little");
  await releaseFocus(page);
  await selectAcross(entry, "Of last week's", entry, "very little.");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(box, COMMENT_QUOTE);
}

async function quoteMessage(page: Page, entry: Locator, box: Locator): Promise<void> {
  await expect(entry).toContainText("the mirror goes first");
  await releaseFocus(page);
  await selectAcross(entry, "The mirror can move", entry, "on Thursday.");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  await expectQuoted(box, MESSAGE_QUOTE);
}

async function quoteQuestion(page: Page, body: Locator): Promise<void> {
  const question = body.locator("[data-ask-question]");
  await expect(question).toContainText("only out of date for a week");
  await releaseFocus(page);
  await selectAcross(question, "The R3 audit decides", question, "out of date for a week.");
  expect(await barActions(page)).toEqual(["Quote replyq", "Defined"]);
  await page.keyboard.press("q");
  await expectQuoted(body.locator("[data-ask-answer]"), DRY_RUN_QUOTE);
}

// SLOW(>=2s): an issue's Dashboard tab, and three quotes into three boxes of its waiting list.
test("on the Dashboard tab a thread item's comment quotes into its reply box, its message into the composer that replies to it, and an open question into its answer box", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  const seeded = await seedIssuePageThreads();
  await page.goto(`/issues/${seeded.issueKey}/dashboard`);
  const waiting = waitingOf(page.locator("#issue-dashboard-panel"));

  const commentItem = itemOf(waiting, { id: seeded.comment.id, kind: "thread" });
  await quoteComment(
    page,
    commentItem.locator(`[data-thread-entry="${seeded.commentReply.id}"]`),
    commentItem.locator("textarea")
  );

  const messageItem = itemOf(waiting, { id: seeded.message.id, kind: "thread" });
  await quoteMessage(
    page,
    messageItem.locator(`[data-thread-entry="${seeded.messageReply.id}"]`),
    messageItem.locator("textarea")
  );

  await quoteQuestion(
    page,
    itemOf(waiting, { id: seeded.ask, kind: "question" }).locator("[data-ask-body]")
  );
});

// SLOW(>=2s): the new issue page's Threads, three records opened and quoted from.
test("on the new issue page's opened thread record a comment and a message quote into the box at its foot, and an open question into its answer box", async ({
  page,
}) => {
  await page.setViewportSize(WIDE);
  await withIssuePage(page.context(), "alice");
  const seeded = await seedIssuePageThreads();
  const record = (id: string) => page.locator(`[data-thread-record="${id}"]`);

  await page.goto(`/issues/${seeded.issueKey}/threads/${seeded.comment.id}`);
  await quoteComment(
    page,
    record(seeded.comment.id).locator(`[data-thread-entry="${seeded.commentReply.id}"]`),
    record(seeded.comment.id).locator('[data-thread-box="foot"] textarea')
  );

  page.on("dialog", (dialog) => void dialog.accept());
  await page.goto(`/issues/${seeded.issueKey}/threads/${seeded.message.id}`);
  await quoteMessage(
    page,
    record(seeded.message.id).locator(`[data-thread-entry="${seeded.messageReply.id}"]`),
    record(seeded.message.id).locator('[data-thread-box="foot"] textarea')
  );

  await page.goto(`/issues/${seeded.issueKey}/threads/${seeded.ask}`);
  await quoteQuestion(
    page,
    record(seeded.ask).locator(`[data-thread-entry="${seeded.ask}"] [data-ask-body]`)
  );
});

test("a decided suggestion's thread takes no Quote reply", async ({ page }) => {
  await page.setViewportSize(WIDE);
  await seedProject();
  const issue = await createIssue({
    assignee: "alice",
    force: true,
    project: PROJECT,
    spec: "# Order\n\nThe quick brown fox moves first.\n",
    title: "Order",
  });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "fox" },
    body: "Suggested replacement.",
    suggestion: { replace_with: "cat" },
  });
  await rejectSuggestion(suggestion.id, { login: "bob" });
  const open = await createComment(
    issue.key,
    { body: "The fox moves first because the cat waits on it." },
    asTester
  );

  await page.goto(`/issues/${issue.key}/conversation`);
  const openTurn = page.locator(`[data-turn="comment:${open.id}"]`);
  await openTurn.getByRole("button", { name: "Expand thread" }).click();
  const openThread = openTurn.locator(`[data-margin-item="${open.id}"]`);
  await expect(openThread.getByRole("textbox", { name: "Reply" })).toBeVisible();
  await releaseFocus(page);
  await selectWords(openThread.locator(".dispatch-markdown").first(), "the cat waits on it.");
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.evaluate(() => window.getSelection()?.removeAllRanges());
  await expect(bar(page)).toHaveCount(0);

  const turn = page.locator(`[data-turn="comment:${suggestion.id}"]`);
  await turn.getByRole("button", { name: "Expand thread" }).click();
  const thread = turn.locator(`[data-margin-item="${suggestion.id}"]`);
  await expect(thread.getByText(/^Rejected by bob/)).toBeVisible();
  await releaseFocus(page);
  await selectWords(thread.getByRole("insertion"), "cat");
  await expectNoQuoteReply(page);
});

for (const surface of [
  "Spec",
  "Plan",
  "project document",
  "saved Spec",
  "saved Spec in outline",
] as const) {
  test(`document Quote reply opens the composer from ${surface} @phone`, async ({
    context,
    page,
  }, testInfo) => {
    await seedProject();
    const writesPlan = surface === "Plan";
    const outline = writesPlan || surface === "saved Spec in outline";
    const saved = surface.startsWith("saved Spec");
    if (outline) await withIssuePage(context, "alice");
    const content = "The **ledger** moves first.";
    const issue = await createIssue({
      project: PROJECT,
      spec: writesPlan ? ":::requirement{#target}\nTrack the move.\n:::\n" : content,
      title: "Move order",
    });
    const projectDocument =
      surface === "project document"
        ? (await createProjectDocument(PROJECT, { content, name: "Move order.md" })).artifact
        : undefined;
    const plan = writesPlan
      ? (
          await createIssueArtifact(issue.key, {
            content: `:::plan_task{#quote-task serves="dispatch://${issue.key}/spec#b-target"}\n${content}\n:::\n`,
            name: "plan.md",
          })
        ).artifact
      : undefined;
    const path =
      projectDocument !== undefined
        ? `/projects/${PROJECT}/documents/${projectDocument.slug}`
        : plan !== undefined
          ? `/issues/${issue.key}/artifacts/${plan.slug}#b-quote-task`
          : saved
            ? `/issues/${issue.key}/artifacts/spec?v=1`
            : `/issues/${issue.key}/spec`;
    await page.goto(path);
    if (plan !== undefined) {
      await page.locator('[data-node-row][data-node-type="plan_task"]:visible').press("Enter");
    }
    const editor = page.locator(".ProseMirror:visible");
    const paragraph = editor.locator("p", { hasText: "The ledger moves first." });
    await expect(paragraph).toBeVisible();
    const button = page
      .locator(".dispatch-action-bar:visible")
      .getByRole("button", { name: /Quote reply/ });
    if (surface === "Spec") {
      await selectAcross(
        page.getByText("Move order", { exact: true }).first(),
        "Move order",
        paragraph,
        "ledger"
      );
      await expect(button).toBeHidden();
      await page.keyboard.press("q");
      await expect(page).toHaveURL(new RegExp(`${path}$`));
    }
    await selectWords(paragraph, "ledger");
    await expect(button).toBeVisible({ timeout: 5_000 });
    const block = await paragraph.getAttribute("data-block-id");
    if (testInfo.project.name === "iphone" || surface !== "Spec") await button.click();
    else await page.keyboard.press("q");
    const form =
      projectDocument !== undefined
        ? page.locator("[data-margin-composer]")
        : outline
          ? page.locator("[data-composer-write]")
          : page.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    if (projectDocument === undefined) {
      expect(block).not.toBeNull();
      const source = plan === undefined ? "spec" : `artifact/${plan.slug}`;
      const pin = saved ? "@v1" : "";
      await expectQuoted(
        field,
        `> **ledger**\n>\n> [Source document](dispatch://${issue.key}/${source}#b-${plan === undefined ? block : "quote-task"}${pin})\n\n`
      );
      if (saved) {
        const reference = `dispatch://${issue.key}/spec#b-${block}@v1`;
        await field.press("End");
        await page.keyboard.insertText("Why does the ledger move first?");
        await form.getByRole("button", { name: "Send", exact: true }).click();
        const link = page.locator(
          `a:is([data-dispatch-ref="${reference}"], [data-dispatch-href="${reference}"])`
        );
        await expect(link).toHaveAttribute("href", `${path}#b-${block}`);
        await link.click();
        await expect(page).toHaveURL(`${path}#b-${block}`);
        const landed = page.getByTestId("version-view").locator(`[data-block-id="${block}"]`);
        await expect(landed).toHaveClass(/dispatch-mark-pulse/);
        await expect(landed).toContainText("The ledger moves first.");
      }
    } else {
      if (block === null) throw new Error("Expected a live project block ID");
      const reference = `dispatch://${PROJECT}/artifact/${projectDocument.slug}#b-${block}`;
      const quote = `> **ledger**\n>\n> [Source document](${reference})\n\n`;
      await expect(field).toBeFocused();
      await page.keyboard.insertText("What moves next?");
      const sent = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          response.url().includes(`/artifacts/${projectDocument.id}/`)
      );
      await form.getByRole("button", { name: "Send", exact: true }).click();
      const response = await sent;
      expect(response.status()).toBe(201);
      expect(response.request().postDataJSON()).toMatchObject({
        anchor: {
          artifact: projectDocument.id,
          block_range: { block_id: block, from: 4, quote: "ledger", to: 10 },
        },
      });
      const link = page.getByRole("link", { name: "Source document", exact: true });
      await expect(link).toHaveAttribute("href", `${path}#b-${block}`);
      expect(await response.json()).toMatchObject({ body: `${quote}What moves next?` });
      await link.click();
      await expect(page).toHaveURL(`${path}#b-${block}`);
      await expect(paragraph).toHaveClass(/dispatch-mark-pulse/);
    }
  });
}

test("a live project quote keeps selected words across paragraphs and links to the first block @phone", async ({
  page,
}, testInfo) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: "The **ledger** moves first.\n\nThe *mirror* follows it tomorrow.",
    name: "Order.md",
  });
  const path = `/projects/${PROJECT}/documents/${artifact.slug}`;
  await page.goto(path);
  const first = page.locator(".ProseMirror p", { hasText: "The ledger moves first." });
  const second = page.locator(".ProseMirror p", { hasText: "The mirror follows it tomorrow." });
  await expect(first).toBeVisible();
  await expect(second).toBeVisible();
  const block = await first.getAttribute("data-block-id");
  if (block === null) throw new Error("Expected the first live project block ID");
  await selectAcross(first, "ledger", second, "follows");
  const button = page
    .locator(".dispatch-action-bar:visible")
    .getByRole("button", { name: "Quote reply" });
  await expect(button).toBeVisible();
  if (testInfo.project.name === "iphone") await page.keyboard.press("q");
  else await button.click();
  const form = page.locator("[data-margin-composer]");
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}`;
  const quote = `> **ledger** moves first.\n>\n> The *mirror* follows\n>\n> [Source document](${reference})\n\n`;
  await expectQuoted(field, quote);
  await page.keyboard.insertText("What determines the order?");
  const sent = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname.endsWith(`/artifacts/${artifact.id}/comments`)
  );
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await sent;
  expect(response.status()).toBe(201);
  expect(await response.json()).toMatchObject({
    anchor: null,
    body: `${quote}What determines the order?`,
  });
  const link = page.getByRole("link", { name: "Source document", exact: true });
  await expect(link).toHaveAttribute("href", `${path}#b-${block}`);
  const href = await link.getAttribute("href");
  if (href === null) throw new Error("Expected the live source address");
  await link.click();
  await expect(page).toHaveURL(`${path}#b-${block}`);
  await expect(first).toHaveClass(/dispatch-mark-pulse/);
  await test.step("the unpinned source address opens the current block after Send", async () => {
    await editArtifact(artifact.id, {
      ops: [{ find: "moves first", op: "replace", with: "waits for the mirror" }],
    });
    await page.goto(href);
    const current = page.locator(`.ProseMirror p[data-block-id="${block}"]`);
    await expect(page).toHaveURL(`${path}#b-${block}`);
    await expect(current).toContainText("The ledger waits for the mirror.");
    await expect(current).toHaveClass(/dispatch-mark-pulse/);
  });
});

for (const change of [
  "first block replaced",
  "last block edited",
  "paragraph inserted",
  "source edited while offline",
] as const) {
  test(`a live project quote refuses Send after its cross-paragraph source has a ${change}`, async ({
    page,
  }) => {
    await seedProject();
    const offline = change === "source edited while offline";
    const { artifact } = await createProjectDocument(PROJECT, {
      content: "The **ledger** moves first.\n\nThe *mirror* follows tomorrow.",
      name: "Project order.md",
    });
    await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
    const first = page.locator(".ProseMirror p", { hasText: "The ledger moves first." });
    const second = page.locator(".ProseMirror p", { hasText: "The mirror follows tomorrow." });
    const block = await first.getAttribute("data-block-id");
    if (block === null) throw new Error("Expected the original first block ID");
    await selectAcross(first, "ledger", second, "follows");
    await page
      .locator(".dispatch-action-bar:visible")
      .getByRole("button", { name: "Quote reply" })
      .click();
    const form = page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const quote = `> **ledger** moves first.\n>\n> The *mirror* follows\n>\n> [Source document](dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block})\n\n`;
    const reply = "Why this order?";
    await expectQuoted(field, quote);
    await page.keyboard.insertText(reply);
    if (offline) {
      await page.context().setOffline(true);
      expect(await page.evaluate(() => navigator.onLine)).toBe(false);
    }
    await editArtifact(artifact.id, {
      ops:
        change === "first block replaced"
          ? [
              { block, op: "delete" },
              { after: "start", markdown: "The **ledger** moves first.", op: "insert" },
            ]
          : change === "last block edited" || offline
            ? [{ find: "follows", op: "replace", with: "waits" }]
            : [{ after: `block:${block}`, markdown: "An intervening paragraph.", op: "insert" }],
    });
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname.endsWith(`/artifacts/${artifact.id}/comments`)
    );
    const send = form.getByRole("button", { name: "Send", exact: true });
    if (offline) {
      const disconnected = page.waitForEvent("requestfailed", {
        predicate: (request) =>
          request.method() === "POST" &&
          new URL(request.url()).pathname.endsWith(`/artifacts/${artifact.id}/comments`),
      });
      try {
        await send.click();
        expect((await disconnected).failure()?.errorText).toContain("ERR_INTERNET_DISCONNECTED");
        await expect(field).toHaveValue(quote + reply);
      } finally {
        await page.context().setOffline(false);
      }
    } else {
      await send.click();
    }
    const response = await sent;
    expect(response.status()).toBe(409);
    expect(await response.json()).toMatchObject({ code: "ANCHOR_ORPHANED" });
    await expect(field).toHaveValue(quote + reply);
  });
}

test("a saved project quote links to the saved block without anchoring to its live replacement @phone", async ({
  page,
}) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: "The **ledger** moves first.\n\nThe other paragraph stays.",
    name: "Order.md",
  });
  const [original] = await getArtifactBlocks(artifact.id);
  if (original === undefined) throw new Error("Expected the selected live block");
  const path = `/projects/${PROJECT}/documents/${artifact.slug}?version=1`;
  await page.goto(path);
  const paragraph = page.getByTestId("version-view").getByText("The ledger moves first.");
  await expect(paragraph).toBeVisible();
  const block = await paragraph.getAttribute("data-block-id");
  if (block === null) throw new Error("Expected a saved block address");
  await editArtifact(artifact.id, {
    ops: [
      { block: original.id, op: "delete" },
      { after: "end", markdown: "The **ledger** moves first.", op: "insert" },
    ],
  });
  const replacement = (await getArtifactBlocks(artifact.id))
    .filter((item) => item.type === "paragraph")
    .at(-1);
  if (replacement === undefined) throw new Error("Expected a replacement paragraph");
  expect(replacement.id).not.toBe(original.id);
  await selectWords(paragraph, "ledger");
  await page
    .locator(".dispatch-action-bar:visible")
    .getByRole("button", { name: "Quote reply" })
    .click();
  const form = page.locator("[data-margin-composer]");
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}@v1`;
  await expectQuoted(field, `> **ledger**\n>\n> [Source document](${reference})\n\n`);
  await page.keyboard.insertText("Why did it move first?");
  const sent = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      response.url().includes(`/artifacts/${artifact.id}/comments`)
  );
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await sent;
  expect(response.ok()).toBe(true);
  expect(await response.json()).toMatchObject({
    anchor: null,
    body: expect.stringContaining(reference),
  });
  const link = page.getByRole("link", { name: "Source document" });
  await expect(link).toHaveAttribute("href", `${path}#b-${block}`);
  await link.click();
  await expect(paragraph).toHaveClass(/dispatch-mark-pulse/);
});

for (const mode of ["live", "saved", "live across an empty paragraph"] as const) {
  const emptyBetween = mode === "live across an empty paragraph";
  const title = emptyBetween
    ? "a live project quote from an editor child boundary spans an empty paragraph"
    : `a ${mode} project quote from an editor child boundary links to its first selected block`;
  test(`${title} @phone`, async ({ page }) => {
    await seedProject();
    const preceding = "This preceding paragraph is outside the quote.";
    const { artifact } = await createProjectDocument(PROJECT, {
      content: `${preceding}\n\nThe **ledger** moves first.\n\nThe *mirror* follows tomorrow.`,
      name: "Project quote boundary.md",
    });
    const path = `/projects/${PROJECT}/documents/${artifact.slug}${mode === "saved" ? "?version=1" : ""}`;
    await page.goto(path);
    const editor = page.locator(".ProseMirror:visible", { hasText: preceding });
    const first = editor.getByText("The ledger moves first.", { exact: true });
    await expect(first).toBeVisible();
    if (emptyBetween) {
      await editor.getByText("The mirror follows tomorrow.", { exact: true }).click();
      await page.keyboard.press("Home");
      await page.keyboard.press("Enter");
      await expect(editor.locator("p").nth(2)).toHaveText("");
    }
    const block = await first.getAttribute("data-block-id");
    if (block === null) throw new Error("Expected the first selected block ID");
    const selected = await editor.evaluate(
      (root, { block, emptyBetween }) => {
        const start = root.querySelector(`[data-block-id="${block}"]`);
        const next = start?.nextElementSibling;
        if (emptyBetween && (next?.tagName !== "P" || next.textContent !== "")) {
          throw new Error("Expected an empty paragraph between the selected blocks");
        }
        const end = (emptyBetween ? next?.nextElementSibling : next)?.lastChild;
        if (start === null || end == null || end.nodeType !== Node.TEXT_NODE) {
          throw new Error("Expected adjacent source paragraphs with selectable text");
        }
        const boundary = Array.from(root.childNodes).indexOf(start);
        const endWord = end.textContent?.indexOf("follows") ?? -1;
        if (boundary <= 0 || endWord < 0) throw new Error("Expected a preceding unselected block");
        const document = root.ownerDocument;
        const selection = document.getSelection();
        if (selection === null) throw new Error("Expected a browser selection");
        const atBoundary = (range: Range) =>
          range.startContainer === root && range.startOffset === boundary;
        const select = () => {
          const range = document.createRange();
          range.setStart(root, boundary);
          range.setEnd(end, endWord + "follows".length);
          selection.removeAllRanges();
          selection.addRange(range);
          const actual = selection.getRangeAt(0);
          return { atChildBoundary: atBoundary(actual), text: actual.toString() };
        };
        const initial = select();
        const beforeQuote = (event: MouseEvent) => {
          if (
            !(event.target instanceof Element) ||
            event.target.closest('.dispatch-action-bar button[aria-keyshortcuts="q"]') === null
          ) {
            return;
          }
          document.removeEventListener("click", beforeQuote, true);
          const wasAtChildBoundary =
            selection.rangeCount === 1 && atBoundary(selection.getRangeAt(0));
          // Preserve the editor-root representation of the same selected words through the click.
          console.log(`editor-root-quote:${JSON.stringify({ ...select(), wasAtChildBoundary })}`);
        };
        document.addEventListener("click", beforeQuote, true);
        return initial;
      },
      { block, emptyBetween }
    );
    expect(selected.atChildBoundary).toBe(true);
    expect(selected.text).toMatch(/^The ledger moves first\.\s*The mirror follows$/);
    const boundaryAtClick = page.waitForEvent("console", {
      predicate: (message) => message.text().startsWith("editor-root-quote:"),
    });
    await page
      .locator(".dispatch-action-bar:visible")
      .getByRole("button", { name: "Quote reply" })
      .click();
    const actionSelection = JSON.parse(
      (await boundaryAtClick).text().slice("editor-root-quote:".length)
    );
    expect(actionSelection).toMatchObject(selected);
    const form = page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    await expect(field).toBeFocused();
    const draft = await field.inputValue();
    expect(draft).toMatch(/^> The \*\*ledger\*\* moves first\.\n>\n> The \*mirror\* follows\n/);
    expect(draft).not.toContain(preceding);
    const reply = "What determines the order?";
    await page.keyboard.insertText(reply);
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname.endsWith(`/artifacts/${artifact.id}/comments`)
    );
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const response = await sent;
    expect(response.status()).toBe(201);
    expect(await response.json()).toMatchObject({ anchor: null, body: draft + reply });
    const link = page.getByRole("link", { name: "Source document", exact: true });
    const href = await link.getAttribute("href");
    if (href === null) throw new Error("Expected the returned source link");
    console.log(
      JSON.stringify({
        boundaryQuote: mode,
        block,
        href,
        status: response.status(),
        actionSelection,
      })
    );
    await link.click();
    await editArtifact(artifact.id, {
      ops: [{ find: "moves first", op: "replace", with: "waits for the mirror" }],
    });
    await page.goto(href);
    await expect(page).toHaveURL(`${path}#b-${block}`);
    const landed = editor.locator(`[data-block-id="${block}"]`);
    await expect(landed).toHaveClass(/dispatch-mark-pulse/);
    await expect(landed).toHaveText(
      mode === "saved" ? "The ledger moves first." : "The ledger waits for the mirror."
    );
    await expect(editor.getByText(preceding)).toBeVisible();
  });
}

for (const boundary of ["start", "end", "both", "both with empty paragraphs"] as const) {
  test(`a live project quote from a single block anchors at the editor boundary (${boundary}) @phone`, async ({
    page,
  }) => {
    await seedProject();
    const { artifact } = await createProjectDocument(PROJECT, {
      content: "Unselected before.\n\nThe **ledger** moves first.\n\nUnselected after.",
      name: "Single quote boundary.md",
    });
    const path = `/projects/${PROJECT}/documents/${artifact.slug}`;
    await page.goto(path);
    const editor = page.locator(".ProseMirror:visible", { hasText: "Unselected before." });
    const paragraph = editor.getByText("The ledger moves first.", { exact: true });
    await expect(paragraph).toBeVisible();
    if (boundary === "both with empty paragraphs") {
      await paragraph.click();
      await page.keyboard.press("Home");
      await page.keyboard.press("Enter");
      await page.keyboard.press("End");
      await page.keyboard.press("Enter");
      await expect(editor.locator("p").nth(1)).toHaveText("");
      await expect(editor.locator("p").nth(3)).toHaveText("");
    }
    const block = await paragraph.getAttribute("data-block-id");
    if (block === null) throw new Error("Expected the selected block ID");
    const selection = await editor.evaluate(
      (root, { block, boundary }) => {
        const paragraph = root.querySelector(`[data-block-id="${block}"]`);
        const word = paragraph?.querySelector("strong")?.firstChild;
        if (paragraph === null || word == null) throw new Error("Expected the selected text");
        const index = Array.from(root.childNodes).indexOf(paragraph);
        if (index <= 0 || index >= root.childNodes.length - 1) {
          throw new Error("Expected unselected paragraphs on both sides");
        }
        const includesEmpty = boundary === "both with empty paragraphs";
        const startIndex = index - (includesEmpty ? 1 : 0);
        const endIndex = index + (includesEmpty ? 2 : 1);
        const document = root.ownerDocument;
        const selection = document.getSelection();
        if (selection === null) throw new Error("Expected a browser selection");
        const select = () => {
          const range = document.createRange();
          range.setStart(boundary === "end" ? word : root, boundary === "end" ? 0 : startIndex);
          range.setEnd(
            boundary === "start" ? word : root,
            boundary === "start" ? "ledger".length : endIndex
          );
          selection.removeAllRanges();
          selection.addRange(range);
          const actual = selection.getRangeAt(0);
          return {
            startsAtRoot: actual.startContainer === root && actual.startOffset === startIndex,
            endsAtRoot: actual.endContainer === root && actual.endOffset === endIndex,
            text: actual.toString(),
          };
        };
        const initial = select();
        const beforeQuote = (event: MouseEvent) => {
          if (
            !(event.target instanceof Element) ||
            event.target.closest('.dispatch-action-bar button[aria-keyshortcuts="q"]') === null
          ) {
            return;
          }
          document.removeEventListener("click", beforeQuote, true);
          console.log(`single-block-quote:${JSON.stringify(select())}`);
        };
        document.addEventListener("click", beforeQuote, true);
        return initial;
      },
      { block, boundary }
    );
    expect(selection).toEqual({
      startsAtRoot: boundary !== "end",
      endsAtRoot: boundary !== "start",
      text:
        boundary === "start"
          ? "The ledger"
          : boundary === "end"
            ? "ledger moves first."
            : "The ledger moves first.",
    });
    const atClick = page.waitForEvent("console", {
      predicate: (message) => message.text().startsWith("single-block-quote:"),
    });
    await page
      .locator(".dispatch-action-bar:visible")
      .getByRole("button", { name: "Quote reply" })
      .click();
    expect(JSON.parse((await atClick).text().slice("single-block-quote:".length))).toEqual(
      selection
    );
    const form = page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const markdown = selection.text.replace("ledger", "**ledger**");
    const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}`;
    const quote = `> ${markdown}\n>\n> [Source document](${reference})\n\n`;
    const reply = "What moves next?";
    await expectQuoted(field, quote);
    await page.keyboard.insertText(reply);
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname.endsWith(`/artifacts/${artifact.id}/comments`)
    );
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const response = await sent;
    expect(response.status()).toBe(201);
    const stored = await response.json();
    expect(stored.body).toBe(quote + reply);
    const from = boundary === "end" ? 4 : 0;
    const expected = {
      block_id: block,
      from,
      to: from + selection.text.length,
      quote: selection.text,
    };
    const submitted = response.request().postDataJSON();
    console.log(
      JSON.stringify({
        singleBoundary: boundary,
        submitted: submitted.anchor,
        stored: stored.anchor,
      })
    );
    expect(submitted.anchor).toMatchObject({ artifact: artifact.id, block_range: expected });
    expect(stored.anchor).toMatchObject({ block_id: block, quote: selection.text });
    expect(stored.anchor.mark_id).toEqual(expect.any(String));
    const mark = paragraph.locator(`[data-id="${stored.anchor.mark_id}"]`);
    await expect.poll(async () => (await mark.allTextContents()).join("")).toBe(selection.text);
    const link = page.getByRole("link", { name: "Source document", exact: true });
    await expect(link).toHaveAttribute("href", `${path}#b-${block}`);
    await link.click();
    await expect(paragraph).toHaveClass(/dispatch-mark-pulse/);
  });
}

for (const change of ["shifted", "replaced", "edited"] as const) {
  test(`a live project quote verifies its block on Send after the text ${change}`, async ({
    page,
  }) => {
    await seedProject();
    const selected = "The **ledger** moves second.";
    const { artifact } = await createProjectDocument(PROJECT, {
      content: `Another paragraph stays.\n\n${selected}`,
      name: "Order.md",
    });
    await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
    const paragraph = page.locator(".ProseMirror").getByText("The ledger moves second.");
    await expect(paragraph).toBeVisible();
    const block = await paragraph.getAttribute("data-block-id");
    if (block === null) throw new Error("Expected a live block ID");
    await selectWords(paragraph, "ledger");
    await page
      .locator(".dispatch-action-bar:visible")
      .getByRole("button", { name: "Quote reply" })
      .click();
    const form = page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}`;
    const quote = `> **ledger**\n>\n> [Source document](${reference})\n\n`;
    const reply = "Why second?";
    await expectQuoted(field, quote);
    await page.keyboard.insertText(reply);
    await editArtifact(artifact.id, {
      ops:
        change === "shifted"
          ? [{ after: "start", markdown: "The ledger moves first.", op: "insert" }]
          : change === "replaced"
            ? [
                { block, op: "delete" },
                { after: "end", markdown: selected, op: "insert" },
              ]
            : [{ find: "The", op: "replace", with: "The new" }],
    });
    const sent = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        response.url().includes(`/artifacts/${artifact.id}/comments`)
    );
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const response = await sent;
    if (change === "shifted") {
      expect(response.ok()).toBe(true);
      expect(await response.json()).toMatchObject({ anchor: { block_id: block, quote: "ledger" } });
    } else {
      expect(response.ok()).toBe(false);
      await expect(field).toHaveValue(quote + reply);
    }
  });
}

for (const surface of ["Verification tab", "Inbox approval reader"] as const) {
  test(`document Quote reply opens the composer from the ${surface} @phone`, async ({
    page,
  }, testInfo) => {
    await seedProject();
    const content = "The **ledger** confirms the write.";
    const issue = await createIssue({
      assignee: "alice",
      project: PROJECT,
      spec: content,
      title: "Confirm the write",
    });
    let source: string;
    if (surface === "Verification tab") {
      const { artifact } = await createIssueArtifact(issue.key, {
        content,
        name: "verification.md",
      });
      await page.goto(`/issues/${issue.key}/verification`);
      source = `artifact/${artifact.slug}`;
    } else {
      const { ask } = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, asTester));
      await page.goto(`/?item=${ask.id}`);
      source = "spec";
    }
    const editor =
      surface === "Inbox approval reader"
        ? page.getByRole("region", { name: "Document version 1", exact: true })
        : page;
    const paragraph = editor.locator(".ProseMirror:visible p", {
      hasText: "The ledger confirms the write.",
    });
    await expect(paragraph).toBeVisible();
    const block = await paragraph.getAttribute("data-block-id");
    if (block === null) throw new Error("Expected a document block address");
    await selectWords(paragraph, "ledger");
    const button = page
      .locator(".dispatch-action-bar:visible")
      .getByRole("button", { name: "Quote reply" });
    await expect(button).toBeVisible();
    if (testInfo.project.name === "iphone") await button.click();
    else await page.keyboard.press("q");
    const field = page
      .getByRole("form", { name: "Comment composer" })
      .getByRole("textbox", { name: "Comment" });
    const pin = surface === "Inbox approval reader" ? "@v1" : "";
    await expectQuoted(
      field,
      `> **ledger**\n>\n> [Source document](dispatch://${issue.key}/${source}#b-${block}${pin})\n\n`
    );
  });
}

test("embedded decision controls do not quote with the button or q", async ({ page }) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  const path = `/issues/${seeded.issueKey}/spec`;
  await page.goto(path);
  const frame = page.locator('[data-proof-block-type="ask"]');
  const option = frame.locator(`[data-ask-card="${seeded.askId}"] fieldset`);
  await expect(option).toContainText("Run it first");
  await selectWords(option, "Run it first");
  await expect
    .soft(page.locator(".dispatch-action-bar").getByRole("button", { name: "Quote reply" }))
    .toBeHidden();
  await page.keyboard.press("q");
  await expect(page).toHaveURL(new RegExp(`${path}$`));
});

test("authored decision text quotes into the issue composer", async ({ page }) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  await page.goto(`/issues/${seeded.issueKey}/spec`);
  const content = page.locator('[data-proof-block-type="ask"] [data-proof-block-content]');
  await expect(content).toContainText("flip audit");
  await selectWords(content, "flip audit");
  const button = page
    .locator(".dispatch-action-bar:visible")
    .getByRole("button", { name: "Quote reply" });
  await expect(button).toBeVisible();
  await page.keyboard.press("q");
  const field = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("textbox", { name: "Comment" });
  await expectQuoted(
    field,
    `> flip audit\n>\n> [Source document](dispatch://${seeded.issueKey}/spec#b-flip-order)\n\n`
  );
});

// SLOW(>=2s): the phone Inbox, a touch selection's settling time, and one quote.
test("on a phone the bar stands at the foot of the screen, and its Quote reply quotes as on a desktop @phone @phone-only", async ({
  page,
}) => {
  await seedProject();
  const { askId } = await seedAsk(ORDER_QUESTION, ORDER_OPTIONS, "Move order");
  await page.goto(`/?item=${askId}`);
  const card = page.locator(`[data-ask-card="${askId}"]`);
  await expect(card).toBeVisible();
  await card.locator("[data-ask-question]").scrollIntoViewIfNeeded();
  await selectAcross(
    card.locator("[data-ask-question]"),
    "The ",
    card.locator("fieldset"),
    "Ledger first"
  );
  expect(await barActions(page)).toEqual(["Quote replyq", "Defined"]);
  const screen = page.viewportSize();
  if (screen === null) throw new Error("the page has no viewport size");
  await expect(async () => {
    const placed = await bar(page).boundingBox();
    if (placed === null) throw new Error("the bar has no box");
    expect(Math.abs(screen.height - 12 - (placed.y + placed.height))).toBeLessThanOrEqual(1);
    expect(Math.abs(placed.x + placed.width / 2 - screen.width / 2)).toBeLessThanOrEqual(1);
  }).toPass({ timeout: 5_000 });
  await quoteButton(page).tap();
  await expectQuoted(card.locator("[data-ask-answer]"), ORDER_QUOTE);
});

function helpKey(help: Locator, scope: string, label: string): Locator {
  return help
    .getByRole("region", { name: scope })
    .locator("li")
    .filter({ has: help.page().getByText(label, { exact: true }) })
    .locator("kbd");
}

// SLOW(>=2s): the help opened twice, on the Inbox and on an issue page.
test("the shortcut help lists q on the ask card and on the page", async ({ page }) => {
  await seedProject();
  const { askId, issueKey } = await seedAsk(ORDER_QUESTION, ORDER_OPTIONS, "Move order");
  await page.goto(`/?item=${askId}`);
  const card = inboxPane(page).locator(`[data-ask-card="${askId}"]`);
  await selectWords(card.locator("[data-ask-question]"), "ledger");
  await inboxRow(page, askId).focus();
  await page.keyboard.press("Shift+Slash");
  const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
  await expect(help).toBeVisible();
  await expect(helpKey(help, "Ask card", "Quote selected words in your answer")).toHaveText("q");
  await expect(helpKey(help, "Inbox", "Quote selected words in a reply")).toHaveText("q");
  await page.keyboard.press("Escape");
  await expect(help).toHaveCount(0);

  await page.goto(`/issues/${issueKey}`);
  await expect(page.getByTestId("issue-header")).toBeVisible();
  await page.keyboard.press("Shift+Slash");
  await expect(help).toBeVisible();
  await expect(helpKey(help, "Issue", "Quote selected words in a reply")).toHaveText("q");
});

for (const surface of ["Plan", "Verification"] as const) {
  test(`saved source links focus the quoted ${surface} block @phone`, async ({ context, page }, testInfo) => {
    await seedProject();
    await withIssuePage(context, "alice");
    const issue = await createIssue({ project: PROJECT, title: "Saved source link", spec: "Ship the ledger." });
    const content = `The **ledger** records the ${surface.toLowerCase()} in this version.`;
    const { artifact } = await createIssueArtifact(issue.key, { content, name: `${surface.toLowerCase()}.md` });
    const path = `/issues/${issue.key}/artifacts/${artifact.slug}?v=1`;
    await page.goto(path);
    const saved = page.getByTestId("version-view");
    const paragraph = saved.locator(".ProseMirror p", { hasText: "The ledger records" });
    await expect(paragraph).toBeVisible();
    const block = await paragraph.getAttribute("data-block-id");
    if (block === null) throw new Error("Expected a version block address");
    await selectWords(paragraph, "ledger");
    const button = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
    await expect(button).toBeVisible();
    if (testInfo.project.name === "iphone") await button.click();
    else await page.keyboard.press("q");
    const form = page.locator("[data-composer-write]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const reference = `dispatch://${issue.key}/artifact/${artifact.slug}#b-${block}@v1`;
    await expectQuoted(field, `> **ledger**\n>\n> [Source document](${reference})\n\n`);
    await page.keyboard.insertText(`Why this ${surface.toLowerCase()}?`);
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const link = page.locator(`a:is([data-dispatch-ref="${reference}"], [data-dispatch-href="${reference}"])`);
    await expect(link).toHaveAttribute("href", `${path}#b-${block}`);
    await link.click();
    await expect(page).toHaveURL(`${path}#b-${block}`);
    await expect(paragraph).toHaveClass(/dispatch-mark-pulse/);
  });
}

for (const surface of ["live Spec", "live Plan", "live Verification", "Inbox approval reader"] as const) {
  test(`a submitted quote returns from ${surface} after an issue title edit @phone`, async ({
    context,
    page,
  }, testInfo) => {
    await seedProject();
    const writesPlan = surface === "live Plan";
    const verifies = surface === "live Verification";
    const fromInbox = surface === "Inbox approval reader";
    const content = "The **ledger** records the original words.";
    const issue = await createIssue({
      assignee: "alice",
      project: PROJECT,
      spec: writesPlan ? ":::requirement{#target}\nTrack the move.\n:::\n" : content,
      title: "Move order before the edit",
    });
    await page.goto(`/issues/${issue.key}/spec`);
    const header = page.getByTestId("issue-header");
    await header.getByRole("button", { name: "Edit title", exact: true }).click();
    const titleInput = page.getByRole("textbox", { name: "Issue title", exact: true });
    const newTitle = "Move order after the edit";
    await titleInput.fill(newTitle);
    await titleInput.selectText();
    await expect(page.getByRole("button", { name: "Quote reply", exact: true })).toBeHidden();
    const titleWrite = page.waitForResponse((response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname.endsWith(`/issues/${issue.key}`)
    );
    await titleInput.press("Enter");
    const persistedTitle = await titleWrite;
    expect(persistedTitle.status()).toBe(200);
    expect(await persistedTitle.json()).toMatchObject({ title: newTitle });
    const heading = header.getByRole("heading", { name: newTitle, exact: true });
    await expect(heading).toBeVisible();
    expect((await getIssue(issue.key)).title).toBe(newTitle);
    await selectWords(heading, "after the edit");
    await expectNoQuoteReply(page);

    let entry = `/issues/${issue.key}/spec`;
    let returnPath = entry;
    let source = "spec";
    if (writesPlan) {
      await withIssuePage(context, "alice");
      const { artifact } = await createIssueArtifact(issue.key, {
        content: `:::plan_task{#quote-task serves="dispatch://${issue.key}/spec#b-target"}\n${content}\n:::\n`,
        name: "plan.md",
      });
      source = `artifact/${artifact.slug}`;
      returnPath = `/issues/${issue.key}/artifacts/${artifact.slug}`;
      entry = `${returnPath}#b-quote-task`;
    } else if (verifies) {
      const { artifact } = await createIssueArtifact(issue.key, { content, name: "verification.md" });
      source = `artifact/${artifact.slug}`;
      entry = `/issues/${issue.key}/verification`;
      returnPath = `/issues/${issue.key}/artifacts/${artifact.slug}`;
    } else if (fromInbox) {
      const { ask } = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, asTester));
      entry = `/?item=${ask.id}`;
      const detail = await getIssue(issue.key);
      const primary = detail.artifacts?.find((artifact) => artifact.id === issue.primary_artifact_id);
      if (primary === undefined) throw new Error("Expected the approved Spec artifact");
      returnPath = `/issues/${issue.key}/artifacts/${primary.slug}?v=1`;
    }
    await page.goto(entry);
    if (writesPlan) {
      await page.locator('[data-node-row][data-node-type="plan_task"]:visible').press("Enter");
    }
    const scope = fromInbox ? page.getByRole("region", { name: "Document version 1", exact: true }) : page;
    const original = scope.locator(".ProseMirror:visible p", { hasText: "The ledger records the original words." });
    await expect(original).toBeVisible();
    const block = writesPlan ? "quote-task" : await original.getAttribute("data-block-id");
    if (block === null) throw new Error("Expected a document block ID");
    await selectWords(original, "ledger");
    const button = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
    await expect(button).toBeVisible();
    if (testInfo.project.name === "iphone") await button.click();
    else await page.keyboard.press("q");
    const form = writesPlan ? page.locator("[data-composer-write]") : page.getByRole("form", { name: "Comment composer" });
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const reference = `dispatch://${issue.key}/${source}#b-${block}${fromInbox ? "@v1" : ""}`;
    const text = "Which words should we keep?";
    const quote = `> **ledger**\n>\n> [Source document](${reference})\n\n`;
    await expectQuoted(field, quote);
    await page.keyboard.insertText(text);
    const sent = page.waitForResponse((response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname.endsWith(`/issues/${issue.key}/comments`)
    );
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const reply = await sent;
    expect(reply.status()).toBe(201);
    expect(await reply.json()).toMatchObject({ body: quote + text });
    const link = page.locator(`a:is([data-dispatch-ref="${reference}"], [data-dispatch-href="${reference}"])`);
    const href = `${returnPath}#b-${block}`;
    await expect(link).toHaveAttribute("href", href);
    await link.click();
    await expect(page).toHaveURL(href);
    if (writesPlan) {
      await expect(page.locator('[data-node-row][data-node-id$="#b-quote-task"]:visible')).toContainText("The ledger records the original words.");
    } else {
      const landed = page.locator(`.ProseMirror:visible [data-block-id="${block}"]`);
      await expect(landed).toHaveClass(/dispatch-mark-pulse/);
      await expect(landed).toContainText("The ledger records the original words.");
    }
    console.log(JSON.stringify({ profile: testInfo.project.name, surface, title: newTitle, status: reply.status(), reference, href, returned: true }));
  });
}

test("a renamed saved project document keeps the submitted block link @phone", async ({ page }, testInfo) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: "The **ledger** belongs to this saved block.", name: "Original source.md",
  });
  const renamed = "Renamed source.md";
  await renameArtifact(artifact.id, { name: renamed });
  expect((await getArtifact(artifact.id)).name).toBe(renamed);
  const path = `/projects/${PROJECT}/documents/${artifact.slug}?version=1`;
  await page.goto(path);
  const paragraph = page.getByTestId("version-view").locator(".ProseMirror p", { hasText: "The ledger belongs" });
  await expect(paragraph).toBeVisible();
  const block = await paragraph.getAttribute("data-block-id");
  if (block === null) throw new Error("Expected a saved project block ID");
  await selectWords(paragraph, "ledger");
  const button = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
  await expect(button).toBeVisible();
  await button.click();
  const form = page.locator("[data-margin-composer]");
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}@v1`;
  const quote = `> **ledger**\n>\n> [Source document](${reference})\n\n`;
  const text = "This reply concerns the saved words.";
  await expectQuoted(field, quote);
  await page.keyboard.insertText(text);
  const sent = page.waitForResponse((response) =>
    response.request().method() === "POST" &&
    new URL(response.url()).pathname.endsWith(`/artifacts/${artifact.id}/comments`)
  );
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const reply = await sent;
  expect(reply.status()).toBe(201);
  expect(await reply.json()).toMatchObject({ anchor: null, body: quote + text });
  const link = page.getByRole("link", { name: "Source document", exact: true });
  const href = `${path}#b-${block}`;
  await expect(link).toHaveAttribute("href", href);
  await link.click();
  await expect(page).toHaveURL(href);
  await expect(paragraph).toHaveClass(/dispatch-mark-pulse/);
  console.log(JSON.stringify({ profile: testInfo.project.name, surface: "saved project", title: renamed, status: reply.status(), reference, href, returned: true }));
});

for (const owner of ["issue", "project"] as const) {
  test(`Quote reply sends from the live anchored ${owner} Inbox document @phone`, async ({ page }, testInfo) => {
    await seedProject();
    const content = "The mirror replays the **ledger** on a cold start.";
    const target = owner === "issue"
      ? { kind: "issue" as const, issue: await createIssue({ assignee: "alice", project: PROJECT, spec: content, title: "Mirror runbook" }) }
      : { kind: "project" as const, artifact: (await createProjectDocument(PROJECT, { content, name: "Mirror runbook.md" })).artifact };
    const root = target.kind === "issue"
      ? await createComment(target.issue.key, { anchor: { artifact: "spec", quote: "cold start" }, body: "How far back does a cold start replay?" })
      : await createArtifactComment(target.artifact.id, { anchor: { artifact: target.artifact.slug, quote: "cold start" }, body: "How far back does a cold start replay?" });
    const block = root.anchor?.block_id;
    if (!block) throw new Error("Expected the server's live block ID");
    if (target.kind === "issue") {
      await createComment(target.issue.key, { body: "One hour.", reply_to: root.id }, asSession());
    } else {
      await createArtifactComment(target.artifact.id, { body: "One hour.", reply_to: root.id }, asSession());
    }
    await page.goto("/");
    await selectRow(page, replyRowId(root.id));
    const anchor = inboxPane(page).locator(`[data-dispatch-thread-anchor="${block}"]`);
    const original = anchor.locator(`[data-block-id="${block}"]`);
    await expect(original).toContainText("The mirror replays the ledger on a cold start.");
    await expect(anchor.locator("[data-inbox-thread-body]")).toContainText("One hour.");
    await selectWords(original, "ledger");
    const send = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
    await expect(send).toBeVisible();
    if (testInfo.project.name === "iphone") await send.click();
    else await page.keyboard.press("q");
    const form = target.kind === "issue"
      ? page.getByRole("form", { name: "Comment composer" })
      : page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const reference = target.kind === "issue"
      ? `dispatch://${target.issue.key}/spec#b-${block}`
      : `dispatch://${PROJECT}/artifact/${target.artifact.slug}#b-${block}`;
    const prefix = `> **ledger**\n>\n> [Source document](${reference})\n\n`;
    await expectQuoted(field, prefix);
    const replyText = "This quote comes from the live document.";
    await page.keyboard.insertText(replyText);
    const writePath = target.kind === "issue" ? `/issues/${target.issue.key}/comments` : `/artifacts/${target.artifact.id}/comments`;
    const posting = page.waitForResponse((response) => response.request().method() === "POST" && new URL(response.url()).pathname.endsWith(writePath));
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const result = await posting;
    expect(result.status()).toBe(201);
    const comment = await result.json();
    expect(comment).toMatchObject({ body: prefix + replyText });
    if (target.kind === "issue") {
      const link = page.locator(`a:is([data-dispatch-ref="${reference}"], [data-dispatch-href="${reference}"])`);
      const href = `/issues/${target.issue.key}/spec#b-${block}`;
      await expect(link).toHaveAttribute("href", href);
      await link.click();
      await expect(page).toHaveURL(href);
      const landed = page.locator(`.ProseMirror:visible [data-block-id="${block}"]`);
      await expect(landed).toHaveClass(/dispatch-mark-pulse/);
      await expect(landed).toContainText("The mirror replays the ledger on a cold start.");
      console.log(JSON.stringify({ profile: testInfo.project.name, surface: "live anchored issue Inbox", status: result.status(), reference, href, returned: true }));
    } else {
      expect(comment).toMatchObject({ anchor: { block_id: block, quote: "ledger" } });
      const mark = comment.anchor?.mark_id;
      if (!mark) throw new Error("Expected the persisted live range mark");
      const landed = page.locator(`.ProseMirror:visible [data-block-id="${block}"] [data-id="${mark}"]`);
      await expect(landed).toHaveText("ledger");
      const href = `/projects/${PROJECT}/documents/${target.artifact.slug}#b-${block}`;
      const link = page.getByRole("link", { name: "Source document", exact: true });
      await expect(link).toHaveAttribute("href", href);
      await link.click();
      await expect(page).toHaveURL(href);
      await expect(page.locator(`.ProseMirror:visible [data-block-id="${block}"]`)).toHaveClass(/dispatch-mark-pulse/);
      console.log(JSON.stringify({ profile: testInfo.project.name, surface: "live anchored project Inbox", status: result.status(), block, mark, quote: "ledger", reference, href, returned: true }));
    }
  });
}

import { getMessage as readBackMessage } from "./api";

const literalWords = "Run __tests__ before ledger";
const quotedWords = "> Run \\_\\_tests\\_\\_ before **ledger**";
const passageBody = "Discard this prefix. Run \\_\\_tests\\_\\_ before **ledger**. Discard this suffix.";

async function chosenWords(page: Page, origin: Locator) {
  await expect(origin).toContainText(literalWords);
  await selectAcross(origin, "Run __tests__", origin, "ledger");
  const picked = await page.evaluate(() => {
    const sel = document.getSelection();
    if (sel?.rangeCount !== 1) throw new Error("Missing single selection");
    return sel.getRangeAt(0).toString();
  });
  expect(picked).toBe(literalWords);
  return picked;
}

for (const saved of [false, true]) {
  test(`W18 literal selection goes to its ${saved ? "saved" : "live"} project document @phone`, async ({ page }, info) => {
    await seedProject();
    const { artifact } = await createProjectDocument(PROJECT, {
      content: `Keep the first paragraph.\n\n${passageBody}\n\nLeave the tail intact.`,
      name: "Literal quotation.md",
    });
    const path = `/projects/${PROJECT}/documents/${artifact.slug}${saved ? "?version=1" : ""}`;
    await page.goto(path);
    const origin = page.locator(".ProseMirror:visible p", { hasText: "Discard this prefix." });
    await expect(origin).toBeVisible();
    const block = await origin.getAttribute("data-block-id");
    if (!block) throw new Error("Missing source block");
    const selected = await chosenWords(page, origin);
    const button = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
    console.log(JSON.stringify({ phase: "before-action", selected, saved, block, surface: path }));
    await expect(button, "W18 missing document Quote reply after literal selection").toBeVisible({timeout: 5000});
    expect(await page.evaluate(() => document.getSelection()?.getRangeAt(0).toString())).toBe(selected);
    if (info.project.name === "iphone") await button.tap();
    else await page.keyboard.press("q");
    const form = page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}${saved ? "@v1" : ""}`;
    const quote = `${quotedWords}\n>\n> [Source document](${reference})\n\n`;
    await expectQuoted(field, quote);
    const reply = "Which test should run first?";
    await page.keyboard.insertText(reply);
    const route = `/api/v1/artifacts/${artifact.id}/comments`;
    const post = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname === route);
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const response = await post;
    expect(response.status()).toBe(201);
    const submitted = response.request().postDataJSON();
    const stored = await response.json();
    expect(submitted.body).toBe(quote + reply);
    expect(stored.body).toBe(quote + reply);
    if (saved) {
      expect(submitted.anchor ?? null).toBeNull();
      expect(stored.anchor).toBeNull();
    } else {
      const start = "Discard this prefix. ".length;
      expect(submitted.anchor).toMatchObject({artifact: artifact.id, block_range: {
        block_id: block, from: start, to: start + selected.length, quote: selected,
      }});
      expect(stored.anchor).toMatchObject({block_id: block, quote: selected});
      const mark = origin.locator(`[data-id="${stored.anchor.mark_id}"]`);
      await expect.poll(async () => (await mark.allTextContents()).join("")).toBe(selected);
    }
    const card = page.getByTestId(`margin-comment-${stored.id}`);
    await expect(card).toBeVisible();
    if ((await card.getAttribute("aria-expanded")) === "false") {
      await card.locator(":scope > button[aria-expanded=false]").press("Enter");
    }
    await expect(card).toHaveAttribute("aria-expanded", "true");
    const quoted = card.locator("blockquote").filter({
      has: page.getByRole("link", { name: "Source document", exact: true }),
    });
    const source = quoted.getByRole("link", { name: "Source document", exact: true });
    await expect(source).toHaveAttribute("href", `${path}#b-${block}`);
    await expect(quoted).toContainText(literalWords);
    await expect(quoted.locator("strong")).toHaveText(["ledger"]);
    await source.click();
    await expect(page).toHaveURL(`${path}#b-${block}`);
    await expect(origin).toHaveClass(/dispatch-mark-pulse/);
    console.log(JSON.stringify({phase: "accepted", profile: info.project.name, selected, route, saved, reference, block, payload: submitted, stored: stored.id, landed: page.url()}));
  });
}

test("W18 exact message parent survives a second message with identical selected words", async ({page}) => {
  await page.setViewportSize(WIDE);
  await setLiveSessions([THREAD_SESSION]);
  await seedProject();
  const issue = await createIssue({assignee: "alice", force: true, project: PROJECT, spec: "# Ledger", title: "Message origin"});
  const original = await createMessage(issue.key, { body: passageBody }, asSession());
  const other = await createMessage(issue.key, { body: `Other paragraph. ${passageBody}` }, asSession());
  await page.goto(`/issues/${issue.key}/conversation`);
  const card = (id: string) => page.locator(`[data-turn="message:${id}"] .dispatch-markdown`).first();
  await expect(card(other.id)).toContainText(literalWords);
  const selected = await chosenWords(page, card(original.id));
  expect(await barActions(page)).toEqual(["Quote replyq"]);
  await page.keyboard.press("q");
  const form = page.getByRole("form", { name: "Comment composer" }).filter({ has: page.getByRole("textbox", { name: "Comment", exact: true }) });
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  await expectQuoted(field, quotedWords + "\n\n");
  const reply = "I mean the first message.";
  await page.keyboard.insertText(reply);
  const route = `/api/v1/issues/${issue.key}/messages`;
  const post = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname === route);
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await post;
  expect(response.status()).toBe(201);
  const body = quotedWords + "\n\n" + reply;
  const posted = response.request().postDataJSON();
  expect(posted).toMatchObject({ body, in_reply_to: original.id });
  const stored = await response.json();
  expect(stored).toMatchObject({ body, in_reply_to: original.id });
  const first = await readBackMessage(issue.key, original.id);
  const second = await readBackMessage(issue.key, other.id);
  expect((first.replies ?? []).map(row => row.id)).toEqual([stored.id]);
  expect(second.replies ?? []).toEqual([]);
  console.log(JSON.stringify({phase:"message", selected, route, posted, original: original.id, other: other.id, stored: stored.id}));
});

test("W18 decision prose sends to the owning issue rather than the embedded question", async ({page}) => {
  await seedProject();
  const seeded = await seedSurface("decision block");
  await page.goto(`/issues/${seeded.issueKey}/spec`);
  const content = page.locator('[data-proof-block-type="ask"] [data-proof-block-content]');
  await expect(content).toContainText("flip audit");
  await selectWords(content, "flip audit");
  const selected = await page.evaluate(() => document.getSelection()?.getRangeAt(0).toString());
  expect(selected).toBe("flip audit");
  await page.locator(".dispatch-action-bar:visible").getByRole("button", {name:"Quote reply"}).click();
  const form = page.getByRole("form", { name: "Comment composer" });
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const reference = `dispatch://${seeded.issueKey}/spec#b-flip-order`;
  const quote = `> flip audit\n>\n> [Source document](${reference})\n\n`;
  await expectQuoted(field, quote);
  const reply = "When does this change?";
  await page.keyboard.insertText(reply);
  const route = `/api/v1/issues/${seeded.issueKey}/comments`;
  const pending = page.waitForResponse(r => r.request().method() === "POST" && new URL(r.url()).pathname === route);
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await pending;
  expect(response.status()).toBe(201);
  const submitted = response.request().postDataJSON();
  expect(submitted.ask_id ?? null).toBeNull();
  expect(submitted.reply_to ?? null).toBeNull();
  expect(submitted.body).toBe(quote + reply);
  const stored = await response.json();
  expect(stored.body).toBe(quote + reply);
  const link = page.locator(`a:is([data-dispatch-ref="${reference}"], [data-dispatch-href="${reference}"])`);
  const url = `/issues/${seeded.issueKey}/spec#b-flip-order`;
  await expect(link).toHaveAttribute("href", url);
  await link.click();
  await expect(page).toHaveURL(url);
  await expect(content).toContainText(selected);
  console.log(JSON.stringify({phase:"decision", selected, route, submitted, stored:stored.id, landed:page.url()}));
});

for (const shape of ["range", "snapshot"] as const) {
  test(`W14 existing block filter releases a ${shape} Quote reply on another block`, async ({ page }) => {
    await seedProject();
    const { artifact } = await createProjectDocument(PROJECT, {
      content: `Old reference here.\n\n${passageBody}\n\nThe *mirror* follows it tomorrow.`, name:"Filtered quote.md",
    });
    const old = await createArtifactComment(artifact.id,{anchor:{artifact: artifact.slug, quote:"Old reference"},body:"First note."});
    await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
    const first = page.locator(".ProseMirror:visible p",{hasText:"Old reference here."});
    const blockId = await first.getAttribute("data-block-id");
    expect(blockId).toBeTruthy();
    await page.locator(`[data-block-references="${blockId}"]`).click();
    const filter = page.getByRole("button", { name:"Clear filter", exact:true });
    await expect(filter).toBeVisible();
    await expect(page.getByTestId(`margin-comment-${old.id}`)).toBeVisible();
    const second = page.locator(".ProseMirror:visible p",{hasText:"Discard this prefix."});
    const selectedBlock = await second.getAttribute("data-block-id");
    expect(selectedBlock).not.toBe(blockId);
    if (shape === "range") await chosenWords(page, second);
    else await selectAcross(second,"ledger", page.locator(".ProseMirror:visible p", {hasText:"The mirror follows"}),"follows");
    const selected = await page.evaluate(() => document.getSelection()?.toString());
    expect(selected).toContain("ledger");
    await page.locator(".dispatch-action-bar:visible").getByRole("button",{name:"Quote reply"}).click();
    const form = page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox",{name:"Comment",exact:true});
    await expect(field).toHaveValue(/Source document/);
    await page.keyboard.insertText("Check this source first.");
    const typed = await field.inputValue();
    const post = page.waitForResponse(response => response.request().method()==="POST" && new URL(response.url()).pathname.endsWith(`/artifacts/${artifact.id}/comments`));
    await form.getByRole("button", {name:"Send",exact:true}).click();
    const response = await post;
    expect(response.status()).toBe(201);
    const after = await response.json();
    const sent = response.request().postDataJSON();
    expect(sent.body).toBe(typed);
    expect(after.body).toBe(typed);
    if (shape === "range") {
      expect(sent.anchor.block_range).toMatchObject({block_id:selectedBlock,quote:selected});
      expect(after.anchor).toMatchObject({block_id:selectedBlock,quote:selected});
    } else {
      expect(sent.anchor.source_snapshot.length).toBeGreaterThan(0);
      expect(after.anchor).toBeNull();
    }
    await expect(filter).toHaveCount(0);
    await expect(page.getByTestId(`margin-comment-${after.id}`)).toBeVisible();
  });
}

for (const variant of ["range", "snapshot"] as const) {
  test(`W14 refused ${variant} retains the actual source after a browser reload`,async ({page}) => {
    await seedProject();
    const {artifact}=await createProjectDocument(PROJECT,{content:`The **ledger** moves first.\n\nThe *mirror* follows tomorrow.`, name:"Retain me.md"});
    await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
    const first=page.locator(".ProseMirror p",{hasText:"The ledger moves first."});
    const block=await first.getAttribute("data-block-id");
    if(!block) throw new Error("Missing source block");
    if(variant === "range") await selectWords(first,"ledger");
    else await selectAcross(first,"ledger",page.locator(".ProseMirror p",{hasText:"The mirror follows tomorrow."}),"follows");
    await page.locator(".dispatch-action-bar:visible").getByRole("button",{name:"Quote reply"}).click();
    const form=page.locator("[data-margin-composer]");
    const field=form.getByRole("textbox",{name:"Comment",exact:true});
    await expect(field).toHaveValue(/Source document/);
    await page.keyboard.insertText("Why this order?");
    const typed=await field.inputValue();
    const endpoint=`/artifacts/${artifact.id}/comments`;
    const attempts:string[]=[];
    page.on("request",r=>{if(r.method()==="POST" && new URL(r.url()).pathname.endsWith(endpoint)) attempts.push(r.headers()["idempotency-key"]);});
    await editArtifact(artifact.id,{ops:[{find:"ledger", op:"replace",with:"vault"}]});
    const sent=page.waitForResponse(r=>r.request().method()==="POST" && new URL(r.url()).pathname.endsWith(endpoint));
    await form.getByRole("button",{name:"Send",exact:true}).click();
    const response=await sent;
    expect(response.status()).toBe(409);
    expect((await response.json()).code).toBe("ANCHOR_ORPHANED");
    const anchor=response.request().postDataJSON().anchor;
    if(variant==="range") expect(anchor.block_range).toMatchObject({block_id:block,quote:"ledger"});
    else expect(anchor.source_snapshot.length).toBeGreaterThan(0);
    const key=attempts[0];
    expect(key).toBeTruthy();
    await expect(field).toHaveValue(typed);
    await page.reload();
    await expect(field).toHaveValue(typed);
    const restored=await page.evaluate((k)=>JSON.parse(sessionStorage.getItem(`dispatch.write:${k}`)??"null"),key);
    expect(restored.key).toBe(key);
    expect(restored.detail.request.anchor).toMatchObject(anchor);
    expect(attempts).toEqual([key]);
  });
}

for (const surface of ["live", "saved", "stale"] as const) {
  test(`W18 compact touch Send on a ${surface} project selection @phone @phone-only`, async ({ page }) => {
    await seedProject();
    const { artifact } = await createProjectDocument(PROJECT, {
      name: "Compact quote.md",
      content: "Keep this first.\n\nThe **ledger** moves first.",
    });
    const live = `/projects/${PROJECT}/documents/${artifact.slug}`;
    const source = surface === "saved" ? `${live}?version=1` : live;
    await page.goto(source);
    const text = page.locator(".ProseMirror:visible p", { hasText: "The ledger moves first." });
    await expect(text).toBeVisible();
    const block = await text.getAttribute("data-block-id");
    if (!block) throw new Error("Missing selected block");
    await selectWords(text, "ledger");
    const action = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
    await expect(action).toBeVisible();
    const selected = await page.evaluate(() => document.getSelection()?.getRangeAt(0).toString());
    expect(selected).toBe("ledger");
    await action.tap();
    const panel = page.getByRole("dialog", { name: "Review panel" });
    const compose = panel.locator("[data-margin-composer]");
    const field = compose.getByRole("textbox", { name: "Comment", exact: true });
    const ref = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}${surface === "saved" ? "@v1" : ""}`;
    const quoted = `> **ledger**\n>\n> [Source document](${ref})\n\n`;
    const own = "Which ledger did you mean?";
    await expectQuoted(field, quoted);
    await page.keyboard.insertText(own);
    await expect(field).toHaveValue(quoted + own);
    const endpoint = `/api/v1/artifacts/${artifact.id}/comments`;
    const attempts: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "POST" && new URL(request.url()).pathname === endpoint) {
        attempts.push(request.headers()["idempotency-key"] ?? "");
      }
    });
    if (surface !== "live") {
      await editArtifact(artifact.id, { ops: [{ op: "replace", find: "ledger", with: "vault" }] });
    }
    const submitted = page.waitForResponse((response) =>
      response.request().method() === "POST" && new URL(response.url()).pathname === endpoint
    );
    await compose.getByRole("button", { name: "Send", exact: true }).tap();
    const accepted = await submitted;
    const request = accepted.request().postDataJSON();
    expect(request.body).toBe(quoted + own);
    if (surface === "saved") expect(request.anchor ?? null).toBeNull();
    else expect(request.anchor).toMatchObject({ artifact: artifact.id, block_range: { block_id: block, from: 4, to: 10, quote: selected } });
    const stored = await accepted.json();
    expect(attempts).toHaveLength(1);
    expect(attempts[0]).toBeTruthy();
    const key = attempts[0];
    if (surface === "stale") {
      expect(accepted.status()).toBe(409);
      expect(stored.code).toBe("ANCHOR_ORPHANED");
      await expect(field).toHaveValue(quoted + own);
      await page.reload();
      await expect(field).toHaveValue(quoted + own);
      expect(attempts).toEqual([key]);
      console.log(JSON.stringify({ surface, selected, endpoint, request, refusal: stored.code, attempts }));
      return;
    }
    expect(accepted.status()).toBe(201);
    expect(stored.body).toBe(quoted + own);
    if (surface === "saved") expect(stored.anchor).toBeNull();
    else expect(stored.anchor).toMatchObject({ block_id: block, quote: selected });
    const card = panel.getByTestId(`margin-comment-${stored.id}`);
    await expect(card, "Send must leave the saved comment visible in the compact review panel").toBeVisible();
    if ((await card.getAttribute("aria-expanded")) === "false") {
      await card.locator(":scope > button[aria-expanded=false]").press("Enter");
    }
    await expect(card).toContainText(own);
    const link = card.getByRole("link", { name: "Source document", exact: true });
    const destination = `${source}#b-${block}`;
    await expect(link).toHaveAttribute("href", destination);
    await link.click();
    await expect(page).toHaveURL(destination);
    await expect(text).toHaveClass(/dispatch-mark-pulse/);
    if (surface === "saved") {
      await page.goto(live);
      const changed = page.locator(".ProseMirror:visible p", { hasText: "The vault moves first." });
      await expect(changed).toBeVisible();
      await page.goBack();
      await expect(page).toHaveURL(destination);
      await expect(text).toHaveAttribute("data-block-id", block);
      await page.goForward();
      await expect(page).toHaveURL(live);
      await expect(changed).toBeVisible();
    }
    expect(attempts).toEqual([key]);
    console.log(JSON.stringify({ surface, selected, endpoint, request, stored: stored.id, destination, attempts }));
  });
}

test("W18 Forward reveals a live quoted block a second time without remounting the editor", async ({ page }) => {
  await page.setViewportSize(WIDE);
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    name: "Repeat return.md",
    content: "Leave this unselected.\n\nThe **ledger** moves first.",
  });
  const path = `/projects/${PROJECT}/documents/${artifact.slug}`;
  await page.goto(path);
  const paragraph = page.locator(".ProseMirror:visible p", { hasText: "The ledger moves first." });
  await expect(paragraph).toBeVisible();
  const block = await paragraph.getAttribute("data-block-id");
  if (!block) throw new Error("Expected a live block identity");
  const target = `${path}#b-${block}`;
  const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block}`;
  await selectWords(paragraph, "ledger");
  await page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" }).click();
  const form = page.locator("[data-margin-composer]");
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const prefix = `> **ledger**\n>\n> [Source document](${reference})\n\n`;
  await expectQuoted(field, prefix);
  const reply = "Return to the same source.";
  await page.keyboard.insertText(reply);
  const endpoint = `/api/v1/artifacts/${artifact.id}/comments`;
  const posts: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === endpoint) {
      posts.push(request.postDataJSON().body);
    }
  });
  const sent = page.waitForResponse((response) =>
    response.request().method() === "POST" && new URL(response.url()).pathname === endpoint
  );
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await sent;
  expect(response.status()).toBe(201);
  const stored = await response.json();
  expect(stored).toMatchObject({ body: prefix + reply, anchor: { block_id: block, quote: "ledger" } });
  const card = page.getByTestId(`margin-comment-${stored.id}`);
  await expect(card).toBeVisible();
  if ((await card.getAttribute("aria-expanded")) === "false") {
    await card.locator(":scope > button[aria-expanded=false]").press("Enter");
  }
  const source = card.getByRole("link", { name: "Source document", exact: true });
  await expect(source).toHaveAttribute("href", target);
  await expect(page).toHaveURL(path);
  await expect(paragraph).not.toHaveClass(/dispatch-mark-pulse/);
  await source.click();
  await expect(page).toHaveURL(target);
  await expect(paragraph).toHaveClass(/dispatch-mark-pulse/);
  await expect(paragraph).not.toHaveClass(/dispatch-mark-pulse/);
  const editor = page.locator(".ProseMirror:visible").filter({ hasText: "Leave this unselected." });
  const mounted = await editor.elementHandle();
  try {
    await page.goBack();
    await expect(page).toHaveURL(path);
    await expect(paragraph).toHaveAttribute("data-block-id", block);
    expect(await editor.evaluate((node, old) => node === old, mounted)).toBe(true);
    await expect(paragraph).not.toHaveClass(/dispatch-mark-pulse/);
    await page.goForward();
    await expect(page).toHaveURL(target);
    expect(await editor.evaluate((node, old) => node === old, mounted)).toBe(true);
    expect(posts).toEqual([prefix + reply]);
    console.log(JSON.stringify({ phase: "repeat-live-source", block, target, comment: stored.id, posts: posts.length }));
    await expect(paragraph, "Forward must reveal the same quoted live block again").toHaveClass(/dispatch-mark-pulse/);
  } finally {
    await mounted.dispose();
  }
});
