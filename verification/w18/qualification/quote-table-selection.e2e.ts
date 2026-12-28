/** @stack real The signed-in document editor sends the selected table cells to the fixture server. */

import { createProjectDocument, editArtifact, getArtifactText, listArtifactComments } from "./api";
import { PROJECT, seedProject, selectWords } from "./ask-card";
import { expect, test } from "./test";

test("W18 table selection: Quote reply preserves all four selected cells and leaves out the third column @phone", async ({ page }, info) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: "| Ledger | Mirror | Outside header |\n| --- | --- | --- |\n| **Audit** | *Review* | Outside cell stays. |\n\nText after the table.",
    name: "Quote selected table cells.md",
  });
  const path = `/projects/${PROJECT}/documents/${artifact.slug}`;
  await page.goto(path);
  const editor = page.locator('.ProseMirror[contenteditable="true"]:visible');
  const origin = editor.getByRole("columnheader", { name: "Ledger", exact: true });
  const end = editor.getByRole("cell", { name: "Review", exact: true });
  await expect(origin).toBeVisible();
  await expect(end).toBeVisible();
  const source = origin.locator("p");
  const id = await source.getAttribute("data-block-id");
  if (id === null) throw new Error("Expected the first selected paragraph's block ID");
  const firstCell = await origin.getAttribute("data-block-id");
  const lastCell = await end.getAttribute("data-block-id");
  if (firstCell === null || lastCell === null) throw new Error("Expected both corner cell IDs");

  const action = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
  await selectWords(origin, "Ledg");
  expect(await page.evaluate(() => document.getSelection()?.toString())).toBe("Ledg");
  await expect(editor.locator(".selectedCell")).toHaveCount(0);
  await expect(action).toBeVisible();

  const start = await origin.boundingBox();
  const stop = await end.boundingBox();
  if (start === null || stop === null) throw new Error("Expected visible cell rectangles");
  await page.mouse.move(start.x + start.width / 2, start.y + start.height / 2);
  await page.mouse.down();
  await page.mouse.move(stop.x + stop.width / 2, stop.y + stop.height / 2, { steps: 10 });
  await page.mouse.up();
  await expect(editor.locator(".selectedCell")).toHaveText(["Ledger", "Mirror", "Audit", "Review"]);
  await expect(action).toBeVisible();
  if (info.project.name === "iphone") await action.tap();
  else await action.click();

  const form = page.locator("[data-margin-composer]");
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const reference = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${id}`;
  const quote = `> Ledger\n>\n> Mirror\n>\n> **Audit**\n>\n> *Review*\n>\n> [Source document](${reference})\n\n`;
  await expect(field).toHaveValue(quote);
  await page.keyboard.insertText("Why are these cells related?");
  const draft = `${quote}Why are these cells related?`;
  await editArtifact(artifact.id, { ops: [{ find: "Outside cell stays.", op: "replace", with: "Outside cell changed." }] });
  expect((await getArtifactText(artifact.id)).markdown).toContain("Outside cell changed.");
  await expect(editor.getByText("Outside cell changed.", { exact: true })).toBeVisible();
  await expect(field).toHaveValue(draft);

  const post = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname === `/api/v1/artifacts/${artifact.id}/comments`);
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await post;
  expect(response.request().postDataJSON()).toMatchObject({
    body: draft,
    anchor: {
      artifact: artifact.id,
      source_range: {
        start: { block_id: firstCell, offset: 0 },
        end: { block_id: lastCell, offset: 0 },
        table_cells: true,
        sha256: expect.stringMatching(/^[0-9a-f]{64}$/),
      },
    },
  });
  const stored = await response.json();
  expect(response.status(), JSON.stringify(stored)).toBe(201);
  expect(stored).toMatchObject({ anchor: null, body: draft, id: expect.any(String) });
  expect(await listArtifactComments(artifact.id)).toEqual([expect.objectContaining({ id: stored.id, body: draft })]);
  const link = page.getByTestId(`margin-comment-${stored.id}`).getByRole("link", { name: "Source document", exact: true });
  await expect(link).toHaveAttribute("href", `${path}#b-${id}`);
  await link.click();
  await expect(page).toHaveURL(`${path}#b-${id}`);
  await expect(source).toHaveClass(/dispatch-mark-pulse/);
});
