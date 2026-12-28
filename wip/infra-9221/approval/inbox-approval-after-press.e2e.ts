/** @stack real the document edit and the rejected review must reach Dispatch. */
import { editArtifact, getArtifact, getAsk } from "./api";
import { holdFirstRequest } from "./editor";
import { inboxPane, paneScroller } from "./inbox-pane";
import { inboxAt, seedInbox, session, WORDS_AFTER } from "./inbox-reading-pane";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): publish version five after the editor has submitted a review of four.
test("an Inbox review pressed on version four is refused after the server advances", async ({ browser }) => {
  const { approvalArtifactId, approvalAskId } = await seedInbox();
  const reader = { login: "alice" };
  const before = (await getAsk(approvalAskId, reader)).ask;
  expect(before).toMatchObject({ approval: { version: 4 }, state: "open" });
  const alice = await asUser(browser, reader.login);
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 1023, height: 800 });
    await page.goto(inboxAt(approvalAskId));
    await expect(inboxPane(page).locator('[data-rendered-document-version="4"]')).toBeVisible();
    await paneScroller(page).focus();
    await page.keyboard.press("Shift+R");
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    const reason = dialog.getByLabel("Reason");
    const draft = "Name the rollback for the mirror-first rollout.";
    await expect(reason).toBeFocused();
    await reason.fill(draft);

    const path = `/api/v1/asks/${approvalAskId}/answer`;
    const matches = new RegExp(`${path}$`);
    const held = await holdFirstRequest(page, matches, { method: "POST" });
    const submitted = page.waitForResponse(
      (response) => response.request().method() === "POST" && new URL(response.url()).pathname === path
    );
    await page.keyboard.press("Control+Enter");
    const route = await held.held;
    try {
      expect(route.request().postDataJSON()).toMatchObject({
        expected_edited_at: before.edited_at,
        text: draft,
      });
      await editArtifact(
        approvalArtifactId,
        { ops: [{ find: WORDS_AFTER, op: "replace", with: "Keep eight attempts per lease." }] },
        session
      );
      await expect.poll(async () => (await getAsk(approvalAskId, reader)).ask).toMatchObject({
        approval: { version: 5 },
        state: "open",
      });
      expect((await getAsk(approvalAskId, reader)).ask.edited_at).not.toBe(before.edited_at);
    } finally {
      await route.continue();
    }
    const refusal = await submitted;
    expect(refusal.status()).toBe(409);
    expect(await refusal.json()).toMatchObject({ code: "ASK_EDITED" });
    await expect(reason).toHaveValue(draft);
    expect((await getAsk(approvalAskId, reader)).ask).toMatchObject({
      approval: { version: 5 },
      state: "open",
    });
    expect((await getArtifact(approvalArtifactId, reader)).approval?.version).not.toBe(4);
  } finally {
    await alice.close();
  }
});
