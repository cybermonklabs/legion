/** @stack real The signed-in document editor sends comments to the fixture server. */

import { createProjectDocument, editArtifact, getArtifactText, listArtifactComments } from "./api";
import { PROJECT, seedProject, selectWords } from "./ask-card";
import { expect, type Locator, test } from "./test";

const apart = "The fuel gauge is green.";
const changed = "The fuel gauge is amber.";

async function selectBetween(editor: Locator, first: string, last: string, endAtStart: boolean) {
  return editor.evaluate((root, { first, last, endAtStart }) => {
    const find = (needle: string) => {
      const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        const offset = node.textContent?.indexOf(needle) ?? -1;
        if (offset >= 0) return { node, offset };
      }
      throw new Error(`No editor text contains ${needle}`);
    };
    const from = find(first);
    const to = find(last);
    const range = document.createRange();
    range.setStart(from.node, from.offset);
    range.setEnd(to.node, to.offset + (endAtStart ? 0 : last.length));
    const selection = document.getSelection();
    if (selection === null) throw new Error("No native selection");
    selection.removeAllRanges();
    selection.addRange(range);
    document.dispatchEvent(new Event("selectionchange"));
    return { prefix: from.node.parentElement?.closest("[data-block-id]")?.getAttribute("data-block-id"), text: selection.toString() };
  }, { first, last, endAtStart });
}

for (const shape of [
  {
    name: "heading and paragraph",
    content: "# 📒 Ledger order\n\nThe **mirror** follows tomorrow.",
    first: "Ledger",
    last: "follows",
    endAtStart: false,
    selected: "> # Ledger order\n>\n> The **mirror** follows",
  },
  {
    name: "end at the start of the next paragraph",
    content: "The **ledger** moves first.\n\nThe *mirror* follows.\n\nSkip this paragraph.",
    first: "ledger",
    last: "Skip this paragraph.",
    endAtStart: true,
    selected: "> **ledger** moves first.\n>\n> The *mirror* follows.",
  },
  {
    name: "inline leaf across paragraphs",
    content: "The **ledger** moves first.  \nThen it rests.\n\nThe *mirror* follows.",
    first: "ledger",
    last: "mirror",
    endAtStart: false,
    selected: "> **ledger** moves first.\\\n> Then it rests.\n>\n> The *mirror*",
  },
  {
    name: "list items",
    content: "- **Ledger** moves.\n- The *mirror* follows.",
    first: "Ledger",
    last: "mirror",
    endAtStart: false,
    selected: "> - **Ledger** moves.\n>\n> - The *mirror*",
  },
  {
    name: "selected formatting replaced without changing the words",
    content: "# Ledger order\n\nThe **mirror** follows tomorrow.",
    first: "Ledger",
    last: "follows",
    endAtStart: false,
    selected: "> # Ledger order\n>\n> The **mirror** follows",
    formatChange: { before: "The **mirror** follows tomorrow.", after: "The *mirror* follows tomorrow." },
  },
]) {
  test(`W18 source control: ${shape.name} @phone`, async ({ page }, info) => {
    await seedProject();
    const { artifact } = await createProjectDocument(PROJECT, {
      content: `${shape.content}\n\n${apart}`,
      name: "Selecting across edited blocks.md",
    });
    const path = `/projects/${PROJECT}/documents/${artifact.slug}`;
    await page.goto(path);
    const editor = page.locator(".ProseMirror:visible");
    await expect(editor.getByText(apart, { exact: true })).toBeVisible();
    const { prefix: id, text } = await selectBetween(editor, shape.first, shape.last, shape.endAtStart);
    if (id == null) throw new Error("The first selected block has no live ID");
    expect(text).toContain(shape.first);
    if (shape.endAtStart) expect(text).not.toContain(shape.last);
    else expect(text).toContain(shape.last);

    const action = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
    await expect(action).toBeVisible();
    if (info.project.name === "iphone") await action.tap();
    else await action.click();
    const form = page.locator("[data-margin-composer]");
    const field = form.getByRole("textbox", { name: "Comment", exact: true });
    const quote = `${shape.selected}\n>\n> [Source document](dispatch://${PROJECT}/artifact/${artifact.slug}#b-${id})\n\n`;
    await expect(field).toHaveValue(quote);
    await page.keyboard.insertText("What changed in the selection?");
    const draft = `${quote}What changed in the selection?`;
    const formatChange = "formatChange" in shape ? shape.formatChange : undefined;
    const before = formatChange?.before ?? apart;
    const after = formatChange?.after ?? changed;
    await editArtifact(artifact.id, { ops: [{ find: before, op: "replace", with: after }] });
    expect((await getArtifactText(artifact.id)).markdown).toContain(after);
    if (formatChange === undefined) await expect(editor.getByText(after, { exact: true })).toBeVisible();
    else await expect(editor.locator("em", { hasText: "mirror" })).toBeVisible();
    await expect(field).toHaveValue(draft);

    const post = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname === `/api/v1/artifacts/${artifact.id}/comments`);
    await form.getByRole("button", { name: "Send", exact: true }).click();
    const response = await post;
    if (process.env.W18_VERIFY_TYPED_SOURCE === "1" && shape.name === "heading and paragraph") {
      const end = await editor.getByText("The mirror follows tomorrow.", { exact: true })
        .getAttribute("data-block-id");
      if (end === null) throw new Error("The second selected block has no live ID");
      expect(response.request().postDataJSON()).toMatchObject({
        body: draft,
        anchor: {
          artifact: artifact.id,
          source_range: {
            start: { block_id: id, offset: 3 },
            end: { block_id: end, offset: 18 },
            sha256: expect.stringMatching(/^[0-9a-f]{64}$/),
          },
        },
      });
      expect(response.request().postDataJSON().anchor).not.toHaveProperty("source_snapshot");
    }
    const stored = await response.json();
    expect(response.status(), JSON.stringify(stored)).toBe(formatChange === undefined ? 201 : 409);
    if (formatChange !== undefined) {
      expect(stored.code).toBe("ANCHOR_ORPHANED");
      expect(await listArtifactComments(artifact.id)).toEqual([]);
      await expect(field).toHaveValue(draft);
      return;
    }
    expect(stored).toMatchObject({ anchor: null, body: draft, id: expect.any(String) });
    expect(await listArtifactComments(artifact.id)).toEqual([expect.objectContaining({ id: stored.id, body: draft })]);
    const source = page.getByTestId(`margin-comment-${stored.id}`).getByRole("link", { name: "Source document", exact: true });
    await expect(source).toHaveAttribute("href", `${path}#b-${id}`);
    await source.click();
    await expect(page).toHaveURL(`${path}#b-${id}`);
    await expect(editor.locator(`[data-block-id="${id}"]`)).toHaveClass(/dispatch-mark-pulse/);
  });
}

test("W18 source control: typing q replaces a selection in a focused editor @phone", async ({ page }) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: "The ledger is ready.",
    name: "Replacing selected words.md",
  });
  await page.goto(`/projects/${PROJECT}/documents/${artifact.slug}`);
  const editor = page.locator('.ProseMirror[contenteditable="true"]:visible');
  const paragraph = editor.getByText("The ledger is ready.", { exact: true });
  await expect(paragraph).toBeVisible();
  await editor.focus();
  await selectWords(paragraph, "ledger");
  await expect(editor).toBeFocused();
  expect(await page.evaluate(() => document.getSelection()?.toString())).toBe("ledger");
  await page.keyboard.type("quick");
  await expect(editor).toHaveText("The quick is ready.");
  await expect(page.locator("[data-margin-composer]")).toBeHidden();
});

test("W18 source control: selected front matter sends an unanchored quote @phone", async ({ page }, info) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: "---\nsummary: Quick ledger\n---\n\nThe rest of the document stays.",
    name: "Front matter quote.md",
  });
  const path = `/projects/${PROJECT}/documents/${artifact.slug}`;
  await page.goto(path);
  const block = page.locator(".ProseMirror:visible pre[data-frontmatter]");
  await expect(block).toContainText("Quick ledger");
  const id = await block.getAttribute("data-block-id");
  if (id === null) throw new Error("Expected the front matter block's ID");
  await selectWords(block, "Quick ledger");
  const action = page.locator(".dispatch-action-bar:visible").getByRole("button", { name: "Quote reply" });
  await expect(action).toBeVisible();
  if (info.project.name === "iphone") await action.tap();
  else await action.click();
  const form = page.locator("[data-margin-composer]");
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const source = `dispatch://${PROJECT}/artifact/${artifact.slug}#b-${id}`;
  const quote = "> ```\n> Quick ledger\n> ```\n>\n" + `> [Source document](${source})\n\n`;
  await expect(field).toHaveValue(quote);
  await page.keyboard.insertText("When does this apply?");
  const post = page.waitForResponse((r) => r.request().method() === "POST" && new URL(r.url()).pathname === `/api/v1/artifacts/${artifact.id}/comments`);
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await post;
  const stored = await response.json();
  expect(response.status(), JSON.stringify(stored)).toBe(201);
  expect(stored).toMatchObject({ anchor: null, body: `${quote}When does this apply?`, id: expect.any(String) });
  const link = page.getByTestId(`margin-comment-${stored.id}`).getByRole("link", { name: "Source document", exact: true });
  await expect(link).toHaveAttribute("href", `${path}#b-${id}`);
  await link.click();
  await expect(page).toHaveURL(`${path}#b-${id}`);
  await expect(block).toHaveClass(/dispatch-mark-pulse/);
});
