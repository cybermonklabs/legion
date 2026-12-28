/** @stack real a signed-in reader resumes a docked reply to an older Conversation comment */
import { createComment, createIssue, createProject, getComment } from "./api";
import { tenAtATime } from "./scale-seed";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): signs in, fills one page, and checks the next page after a full reload.
test("a reply to an unloaded comment can still be resumed and sent to that comment after reload", async ({
  browser,
}) => {
  await createProject({ key: "UNLOAD", name: "Unloaded reply" });
  const issue = await createIssue({ project: "UNLOAD", title: "Keep an older draft" });
  const oldest = await createComment(
    issue.key,
    { body: "The comment being answered." },
    { login: "bob" }
  );
  await tenAtATime(25, (index) =>
    createComment(issue.key, { body: `Newer root ${index}` }, { login: "bob" })
  );
  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    const older = page.getByRole("button", { name: "Load older conversations" });
    const cards = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
    const target = page.locator(`[data-turn="comment:${oldest.id}"]`);
    const composer = page.getByRole("form", { name: "Comment composer" });
    const field = composer.getByRole("textbox", { name: "Comment", exact: true });
    const words = "These unsent words belong to the older comment.";
    const openReply = async () => {
      await older.click();
      await expect(cards).toHaveCount(26);
      await target.getByRole("button", { name: "Reply", exact: true }).click();
      await expect(field).toBeFocused();
    };

    await page.goto(`/issues/${issue.key}/conversation`);
    await expect(cards).toHaveCount(25);
    await expect(target).toHaveCount(0);
    await openReply();
    await field.fill(words);
    await expect(field).toHaveValue(words);

    await page.reload();
    await expect(older).toBeVisible();
    await expect(cards).toHaveCount(25);
    await expect(target).toHaveCount(0);
    const resume = composer.getByText(/Press Reply on that comment to go on with it/);
    const convert = composer.getByRole("button", { name: "Use it here", exact: true });
    await expect(resume.or(convert).first()).toBeVisible();
    await expect(convert, "an unloaded parent must not offer Use it here").toHaveCount(0);
    await expect(resume).toBeVisible();
    await openReply();
    await expect(field).toHaveValue(words);
    await composer.getByRole("button", { name: "Send", exact: true }).click();
    await expect
      .poll(async () => {
        const read = await getComment(oldest.id);
        return read.replies?.find((reply) => reply.body === words)?.answers;
      })
      .toBe(oldest.id);
  } finally {
    await context.close();
  }
});
