/** @stack real A project document draws the editable table used by the selection probe. */

import { createProjectDocument } from "./api";
import { PROJECT, seedProject } from "./ask-card";
import { frameAndTask } from "./focus";
import { expect, test } from "./test";

test("W18 table observation: drag across four authored cells", async ({ page }) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: "| Ledger | Mirror |\n| --- | --- |\n| Audit | Review |\n\nText after the table.",
    name: "Table selection.md",
  });
  await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
  const editor = page.locator('.ProseMirror[contenteditable="true"]:visible');
  const origin = editor.getByRole("columnheader", { name: "Ledger", exact: true });
  const end = editor.getByRole("cell", { name: "Review", exact: true });
  await expect(origin).toBeVisible();
  await expect(end).toBeVisible();
  const start = await origin.boundingBox();
  const stop = await end.boundingBox();
  if (start === null || stop === null) throw new Error("Expected visible cell rectangles");
  await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
  await page.mouse.down();
  await page.mouse.move(stop.x + stop.width / 2, stop.y + stop.height / 2, { steps: 10 });
  await page.mouse.up();
  await expect(editor.locator(".selectedCell")).toHaveText(["Ledger", "Mirror", "Audit", "Review"]);
  await frameAndTask(page);
  const native = await page.evaluate(() => document.getSelection()?.toString());
  const action = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
  const offered = await action.isVisible();
  let draft: string | null = null;
  if (offered) {
    await action.click();
    draft = await page.locator("[data-margin-composer]").getByRole("textbox", { name: "Comment", exact: true }).inputValue();
  }
  console.log(JSON.stringify({ probe: "table-selection", native, offered, draft }));
});
