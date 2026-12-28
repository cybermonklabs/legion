/** @stack real Chromium sets its actual default font and Dispatch serves the issue and Contents. */
import { createAsk, createIssue, createProject } from "./api";
import { contentsPane, gotoIssue, outlineControl, outlineSheet } from "./issue-page";
import { expect, test } from "./test";

// SLOW(>=2s): seed an issue and open its real Outline on each side of the two width boundaries.
test("Contents stays reachable as the issue toolbar and Contents pane cross their widths", async ({ context, page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror rollout" });
  await createAsk(issue.key, { question: "Which mirror should lead the rollout?" });
  const cdp = await context.newCDPSession(page);
  const path = `/issues/${issue.key}/conversation`;

  for (const [font, width, pane] of [
    [24, 1279, false],
    [24, 1280, false],
    [24, 1535, false],
    [24, 1536, true],
    [16, 1280, true],
  ] as const) {
    await test.step(`${font}px default font at a ${width}px viewport`, async () => {
      await cdp.send("Page.setFontSizes", { fontSizes: { fixed: 13, standard: font } });
      await page.setViewportSize({ height: 900, width });
      await gotoIssue(page, path);
      await expect.poll(() => page.evaluate(() => getComputedStyle(document.documentElement).fontSize)).toBe(`${font}px`);
      const contents = contentsPane(page);
      const outline = outlineControl(page);
      if (pane) {
        await expect(contents).toBeVisible();
        await expect(outline).toHaveCount(0);
        await expect(contents.getByRole("tree", { name: "Contents" }).getByRole("treeitem").first()).toBeVisible();
      } else {
        await expect(contents).toHaveCount(0);
        await expect(outline, "the Contents pane is absent, so Outline must be reachable").toBeVisible();
        await outline.click();
        const sheet = outlineSheet(page);
        const entry = sheet.getByRole("tree", { name: "Contents" }).getByRole("treeitem").first();
        await expect(entry).toBeVisible();
        const id = await entry.getAttribute("data-contents-entry");
        if (id === null) throw new Error("Contents contains no linked entry");
        await entry.click();
        await expect(sheet).toHaveCount(0);
        await expect(page.locator(`[data-node-row][data-node-id="${id}"]`)).toBeFocused();
      }
    });
  }
});
