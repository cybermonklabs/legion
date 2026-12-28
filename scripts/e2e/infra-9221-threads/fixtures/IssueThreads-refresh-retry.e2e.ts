/** @stack real a signed-in reader keeps a Threads reply through a failed read */
import { createComment, createIssue, createProject, getComment } from "./api";
import { recordBox, recordEntry, threadRow, threadsList } from "./issue-page-threads";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): signs in and waits for the live read after two independent writes.
test("Threads Retry preserves rows, focus while reading, and the selected reply target", async ({
  browser,
}) => {
  await createProject({ key: "THRF", name: "Refreshing Threads" });
  const issue = await createIssue({ project: "THRF", title: "Recover a Threads read" });
  const root = await createComment(issue.key, { body: "The selected parent." }, { login: "bob" });
  const other = await createComment(issue.key, { body: "Another visible record." }, { login: "bob" });
  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  const release = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    const commentList = (url: URL) =>
      url.pathname === `/api/v1/issues/${issue.key}/comments` &&
      url.searchParams.get("order") === "activity";
    let situation: "good" | "unavailable" | "held" | "refused" = "good";
    await page.route(commentList, async (route) => {
      switch (situation) {
        case "unavailable":
          await route.fulfill({ status: 503, json: { code: "UNAVAILABLE", error: "Cannot read comments" } });
          return;
        case "refused":
          await route.fulfill({ status: 403, json: { code: "FORBIDDEN", error: "Cannot read comments" } });
          return;
        case "held":
          await release.promise;
          break;
      }
      await route.continue();
    });
    const response = (status: number) =>
      page.waitForResponse((read) => read.status() === status && commentList(new URL(read.url())));
    await page.goto(`/issues/${issue.key}/threads`);
    await expect(threadRow(page, other.id)).toBeVisible();
    await threadRow(page, root.id).getByRole("link").click();
    await expect(recordEntry(page, root.id)).toBeVisible();
    const box = recordBox(page, "foot");
    const reply = box.getByRole("textbox", { name: "Reply", exact: true });
    const words = "Keep these words attached to the selected parent.";
    await reply.fill(words);
    await expect(reply).toBeFocused();

    situation = "unavailable";
    const failed = response(503);
    const added = await createComment(issue.key, { body: "Arrives during refresh." }, { login: "bob" });
    await failed;
    const retry = threadsList(page).getByRole("button", { name: /^Retry(?:ing…)?$/ });
    await expect(retry).toHaveCount(1);
    await expect(threadRow(page, root.id)).toBeVisible();
    await expect(threadRow(page, other.id)).toBeVisible();
    await expect(threadRow(page, added.id)).toHaveCount(0);
    await expect(reply).toHaveValue(words);
    await expect(reply).toBeFocused();

    situation = "held";
    await retry.focus();
    const recovered = response(200);
    await page.keyboard.press("Enter");
    await expect(retry).toHaveText("Retrying…");
    await expect(retry).toBeFocused();
    await expect(retry).toHaveAttribute("aria-disabled", "true");
    release.resolve();
    await recovered;
    situation = "good";
    await expect(retry).toHaveCount(0);
    await expect(threadRow(page, added.id)).toBeVisible();
    await expect(threadsList(page).getByRole("button", { name: "Agents", exact: true })).toBeFocused();
    await expect(reply).toHaveValue(words);
    await box.getByRole("button", { name: "Send", exact: true }).click();
    await expect
      .poll(async () => (await getComment(root.id)).replies?.find((reply) => reply.body === words)?.answers)
      .toBe(root.id);

    situation = "refused";
    const refused = response(403);
    await createComment(issue.key, { body: "Triggers a refused list read." }, { login: "bob" });
    await refused;
    await expect(threadRow(page, other.id)).toHaveCount(0);
    await expect(threadRow(page, added.id)).toHaveCount(0);
  } finally {
    release.resolve();
    await context.close();
  }
});
