import { createProjectDocument, editArtifact, getArtifactBlocks, renameArtifact } from "./api";
import { PROJECT, seedProject, selectWords } from "./ask-card";
import { expect, test } from "./test";

const first = "First record: the **ledger** moves.";
const second = "Second record: the **ledger** moves.";
const savedMarkdown = `${first}\n\n${second}\n`;

// SLOW(>=2s): opens the saved document, writes a new version, submits a reply and follows its source.
test("W18 saved quote returns to the second matching block and normal references read its saved text @phone", async ({
  page,
}) => {
  await seedProject();
  const { artifact } = await createProjectDocument(PROJECT, {
    content: savedMarkdown,
    name: "Saved quote source.md",
  });
  const path = `/projects/${PROJECT}/documents/${artifact.slug}?version=1`;
  const address = `dispatch://${PROJECT}/artifact/${artifact.slug}`;
  const committed = await page.request.get(`/api/v1/artifacts/${artifact.id}/versions/1`);
  expect(committed.status()).toBe(200);
  expect((await committed.json()).markdown.trimEnd()).toBe(savedMarkdown.trimEnd());

  await page.goto(path);
  const version = page.getByTestId("version-view");
  const preceding = version.getByText("First record: the ledger moves.", { exact: true });
  const chosen = version.getByText("Second record: the ledger moves.", { exact: true });
  await expect(preceding).toHaveAttribute("data-block-id", "saved-block-1");
  await expect(chosen).toHaveAttribute("data-block-id", "saved-block-2");

  const blocks = (await getArtifactBlocks(artifact.id)).filter(({ type }) => type === "paragraph");
  expect(blocks).toHaveLength(2);
  const replaced = blocks[1];
  if (replaced === undefined) throw new Error("The document has no second live paragraph");
  await editArtifact(artifact.id, {
    ops: [
      { block: replaced.id, op: "delete" },
      { after: "start", markdown: "The live replacement reads **ledger** too.", op: "insert" },
    ],
  });
  const renamed = await renameArtifact(artifact.id, { name: "New display title.md" });
  expect(renamed.name).toBe("New display title.md");

  await selectWords(chosen, "ledger");
  await page
    .locator(".dispatch-action-bar:visible")
    .getByRole("button", { name: "Quote reply" })
    .click();
  const form = page.locator("[data-margin-composer]");
  const field = form.getByRole("textbox", { name: "Comment", exact: true });
  const ref = `${address}#b-saved-block-2@v1`;
  const quote = `> **ledger**\n>\n> [Source document](${ref})\n\n`;
  await expect(field).toHaveValue(quote);
  await page.keyboard.insertText("Why does this copy move?");
  const sent = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      response.url().includes(`/artifacts/${artifact.id}/comments`)
  );
  await form.getByRole("button", { name: "Send", exact: true }).click();
  const response = await sent;
  expect(response.status()).toBe(201);
  const stored = (await response.json()) as { id: string; anchor: unknown; body: string };
  expect(stored.id).toMatch(/^[0-9a-f-]+$/u);
  expect(stored).toMatchObject({
    anchor: null,
    body: `${quote}Why does this copy move?`,
  });

  const source = page
    .getByTestId(`margin-comment-${stored.id}`)
    .getByRole("link", { name: "Source document" });
  await expect(source).toHaveAttribute("href", `${path}#b-saved-block-2`);
  await source.click();
  await expect(chosen).toHaveClass(/dispatch-mark-pulse/);
  await expect(preceding).not.toHaveClass(/dispatch-mark-pulse/);

  for (const api of ["v1", "v2"]) {
    const read = (to: string) => page.request.get(`/api/${api}/references`, { params: { to } });
    const exact = await read(ref);
    expect(exact.status(), `${api} should resolve the quoted saved block`).toBe(200);
    expect(await exact.json()).toMatchObject({
      node: { block_id: "saved-block-2", pin: { ref, text: second, version: 1 } },
    });
    const other = `${address}#b-saved-block-1@v1`;
    const adjacent = await read(other);
    expect(adjacent.status()).toBe(200);
    expect(await adjacent.json()).toMatchObject({ node: { pin: { ref: other, text: first } } });
    expect((await read(`${address}#b-saved-block-99@v1`)).status()).toBe(404);
    expect((await read(`${address}#b-saved-block-2@v999`)).status()).toBe(404);
    expect((await read(`${address}#b-saved-block-2`)).status()).toBe(404);
  }
});
