/** @stack real A live project document and its anchored Inbox reply use the server's real editor paths. */

import { createArtifactComment, createProjectDocument } from "./api";
import { PROJECT, seedProject, selectWords } from "./ask-card";
import { frameAndTask } from "./focus";
import { inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { expect, type Page, test } from "./test";

const source = "The **ledger** waits for the *mirror*.";

async function expectBarStaysHidden(page: Page): Promise<void> {
  const bars = page.locator(".dispatch-action-bar:visible");
  await frameAndTask(page);
  let reads = 0;
  await expect
    .poll(
      async () => {
        expect(await bars.allTextContents(), `editor toolbar at read ${reads + 1}`).toEqual([]);
        reads += 1;
        return reads;
      },
      { intervals: [100], timeout: 5_000 }
    )
    .toBe(6);
}

for (const clear of ["while editing", "after Quote reply"] as const) {
  test(`W18 follow-up: editable toolbar closes ${clear} @phone`, async ({ page }, info) => {
    await seedProject();
    const { artifact } = await createProjectDocument(PROJECT, {
      content: source,
      name: "Editable selection.md",
    });
    const path = `/projects/${PROJECT}/documents/${artifact.slug}`;
    await page.goto(path);
    const editor = page.locator('.ProseMirror[contenteditable="true"]:visible');
    const paragraph = editor.getByText("The ledger waits for the mirror.", { exact: true });
    await expect(paragraph).toBeVisible();
    await editor.focus();
    await selectWords(paragraph, "ledger");
    await expect(editor).toBeFocused();
    const bar = page.locator(".dispatch-action-bar:visible");
    const quote = bar.getByRole("button", { name: "Quote reply" });
    await expect(bar.getByRole("button", { name: "Comment", exact: true })).toBeVisible();
    await expect(quote).toBeVisible();
    const field = page
      .locator("[data-margin-composer]")
      .getByRole("textbox", { name: "Comment", exact: true });

    if (clear === "after Quote reply") {
      const block = await paragraph.getAttribute("data-block-id");
      if (block === null) throw new Error("Expected a live block ID");
      if (info.project.name === "iphone") await quote.tap();
      else await page.keyboard.press("q");
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(
        `> **ledger**\n>\n> [Source document](dispatch://${PROJECT}/artifact/${artifact.slug}#b-${block})\n\n`
      );
      await expectBarStaysHidden(page);
      return;
    }

    expect(
      await editor.evaluate((root) => {
        const selection = root.ownerDocument.getSelection();
        if (selection?.toString() !== "ledger") throw new Error("Expected selected editor words");
        selection.removeAllRanges();
        return { focused: root.ownerDocument.activeElement === root, ranges: selection.rangeCount };
      })
    ).toEqual({ focused: true, ranges: 0 });
    await expectBarStaysHidden(page);
    await expect(field).toBeHidden();

    await selectWords(paragraph, "mirror");
    await expect(quote).toBeVisible();
    const modifier = await page.evaluate(() => (navigator.userAgent.includes("Mac") ? "Meta" : "Control"));
    await page.keyboard.press(`${modifier}+Alt+m`);
    await expect(field).toBeFocused();
    await expect(paragraph.locator("[data-id]").filter({ hasText: /^mirror$/ })).toBeVisible();
  });
}

test("W18 follow-up: text inside the anchored thread uses its thread toolbar @phone", async ({
  page,
}) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: source,
    name: "Selection inside an anchored thread.md",
  });
  const root = await createArtifactComment(artifact.id, {
    anchor: { artifact: artifact.slug, quote: "ledger" },
    body: "When does it start?",
  });
  const block = root.anchor?.block_id;
  if (!block) throw new Error("Expected an anchored live block ID");
  await createArtifactComment(
    artifact.id,
    { body: "One hour.", reply_to: root.id },
    asSession()
  );
  await page.goto("/");
  await selectRow(page, replyRowId(root.id));
  const pane = inboxPane(page);
  const slot = pane.locator(`.ProseMirror [data-dispatch-thread-slot="${block}"]`);
  const reply = slot.locator(".dispatch-markdown").filter({ hasText: /^One hour\.$/ });
  await expect(slot).toHaveAttribute("contenteditable", "false");
  await expect(reply).toBeVisible();
  await selectWords(reply, "One hour.");
  expect(await page.evaluate(() => document.getSelection()?.toString())).toBe("One hour.");

  const documentQuote = pane
    .locator(".dispatch-action-bar")
    .getByRole("button", { name: "Quote reply" });
  const threadQuote = page.locator('[data-selection-bar] [data-selection-action="Quote reply"]');
  await expect(threadQuote).toBeVisible();
  await expect(documentQuote).toBeHidden();
  await threadQuote.click();
  await expect(slot.getByRole("textbox", { name: "Reply" })).toHaveValue("> One hour.\n\n");
  await expect(page.locator("[data-margin-composer]")).toBeHidden();
});
