/** @stack real: measures rendering of the unchanged one-MiB Markdown fixture. */
import { readFile } from "node:fs/promises";
import { cpus } from "node:os";

import { MARKDOWN_FORMATTED_BYTES } from "../web/src/features/artifacts/file-bounds";
import { createIssue, createProject } from "./api";
import { filePage, generatedText, measureDraw, versionPath } from "./file-kinds";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

async function requireFormattedParagraph(page: Page, expected: string) {
  const painted = page.locator("[data-file-view-drawn] .dispatch-markdown");
  await expect(painted).toHaveCount(1);
  await expect(painted.locator(":scope > p")).toHaveCount(1);
  await expect(painted.locator("pre")).toHaveCount(0);
  const text = await painted.locator(":scope > p").textContent();
  expect(text === expected, `formatted paragraph length ${text?.length}, want ${expected.length}`).toBe(true);
}

// SLOW(>=2s): cold navigation, a deliberate slow frame, and three exact-boundary draws.
test("measure formatted Markdown draw and a slow-frame control", async ({ browser }, testInfo) => {
  test.setTimeout(300_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic Markdown timing" });
  const file = await generatedText(testInfo, issue.key, "bound.md", MARKDOWN_FORMATTED_BYTES);
  const input = await readFile(testInfo.outputPath("bound.md"));
  expect(input.length).toBe(1_048_576);
  const source = input.toString("utf8");
  const expected = source.replaceAll("\n", " ").trimEnd();
  expect(source.split("\n")).toHaveLength(16_913);
  expect(source).not.toContain("\n\n");
  await withAlice(browser, async (page) => {
    await page.addInitScript(() => {
      const observer = new MutationObserver(() => {
        if (document.querySelector("[data-file-view-drawn]") === null) return;
        observer.disconnect();
        requestAnimationFrame(() => {
          const end = performance.now() + 2_500;
          while (performance.now() < end) {
            /* deliberate timing control */
          }
        });
      });
      observer.observe(document, { attributes: true, childList: true, subtree: true });
    });
    await page.goto(filePage(issue.key, file.slug));
    const control = await measureDraw(page, versionPath(file));
    console.log(`MARKDOWN_TIMING_CONTROL slowFrame=${control}`);
    expect(control).toBeGreaterThanOrEqual(2_500);
    await requireFormattedParagraph(page, expected);
  });
  await withAlice(browser, async (page) => {
    await page.goto(filePage(issue.key, file.slug));
    const timings: number[] = [];
    for (let i = 0; i < 3; i += 1) {
      timings.push(await measureDraw(page, versionPath(file)));
      await requireFormattedParagraph(page, expected);
    }
    const sorted = [...timings].sort((a, b) => a - b);
    console.log(`MARKDOWN_TIMING runs=${JSON.stringify(timings)} median=${sorted[1]} cpus=${cpus().length}`);
    expect(sorted[1]).toBeLessThan(2_000);
  });
});
