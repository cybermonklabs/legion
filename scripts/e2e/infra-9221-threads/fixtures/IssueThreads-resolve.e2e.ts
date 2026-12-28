/** @stack real a signed-in reader resolves a Threads comment and sees proposals in Conversation */
import { createComment, createIssue, createProject, getComment } from "./api";
import { openedRecord, recordEntry } from "./issue-page-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): signs in and reads the normal server after resolving and reopening the root.
test("a Threads comment resolves and reopens on the same record @phone", async ({ browser }, run) => {
  await createProject({ key: "THACT", name: "Threads comment actions" });
  const issue = await createIssue({ project: "THACT", title: "Resolve and reopen a Threads comment" });
  const root = await createComment(issue.key, { body: "The comment to resolve." });
  const viewport = run.project.name === "iphone" ? { width: 390, height: 844 } : { width: 1440, height: 900 };
  const context = await asUser(browser, "alice", { viewport });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/threads/${root.id}`);
    const card = recordEntry(page, root.id);
    await expect(card).toContainText("The comment to resolve.");
    const resolve = card.getByRole("button", { name: "Resolve", exact: true });
    const reopen = card.getByRole("button", { name: "Reopen", exact: true });
    await expect(resolve, "the selected Threads comment offers Resolve").toBeVisible();
    await resolve.click();
    await expect(reopen).toBeVisible();
    await expect(card.getByText(/Resolved by alice/)).toBeVisible();
    await expect.poll(async () => (await getComment(root.id)).comment.resolved).toBe(true);
    await expect(page).toHaveURL(new RegExp(`/threads/${root.id}$`));
    await reopen.click();
    await expect(resolve).toBeVisible();
    await expect.poll(async () => (await getComment(root.id)).comment.resolved).toBe(false);
    await expect(card.getByText(/Resolved by alice/)).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): signs in and follows both routes to read the same proposed change.
test("an issue proposal keeps its action on the Conversation turn", async ({ browser }) => {
  await createProject({ key: "THPROP", name: "Conversation proposals" });
  const issue = await createIssue({ project: "THPROP", title: "Read a proposal", spec: "The quick brown fox" });
  const proposal = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "fox" },
    body: "Replace the animal.",
    suggestion: { replace_with: "cat" },
  });
  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/threads/${proposal.id}`);
    await expect(recordEntry(page, proposal.id)).toContainText("Replace the animal.");
    await expect(openedRecord(page).getByRole("button", { name: /^(Accept suggestion|Reject suggestion|Resolve)$/ })).toHaveCount(0);
    await page.goto(`/issues/${issue.key}/conversation`);
    const turn = page.locator(`[data-turn="comment:${proposal.id}"]`);
    await expect(turn).toContainText("Replace the animal.");
    await expect(turn.getByRole("button", { name: "Accept suggestion", exact: true })).toBeVisible();
    await expect(turn.getByRole("button", { name: "Reject suggestion", exact: true })).toBeVisible();
  } finally {
    await context.close();
  }
});
