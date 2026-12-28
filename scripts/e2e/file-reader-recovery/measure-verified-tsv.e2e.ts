/** @stack real: measures two disposable TSV uploads at the file and dimension limits. */
import { writeFile } from "node:fs/promises";
import { cpus } from "node:os";

import { TEXT_FILE_BYTES } from "../web/src/features/artifacts/file-bounds";
import { baseUrl, createIssue, createProject, uploadIssueFile } from "./api";
import { filePage, measureDraw, versionPath } from "./file-kinds";
import { expect, test, type TestInfo } from "./test";
import { withAlice } from "./users";

async function uploadTsv(
  testInfo: TestInfo,
  issue: string,
  name: string,
  rows: number,
  columns: number
) {
  const header = Array.from({ length: columns }, (_, index) => `c${index + 1}`);
  const lines = [header.join("\t")];
  for (let row = 1; row <= rows; row += 1) {
    lines.push(Array.from({ length: columns }, (_, index) => row + index).join("\t"));
  }
  const text = lines.join("\n");
  const padding = TEXT_FILE_BYTES - text.length - 1;
  expect(padding).toBeGreaterThan(0);
  const bytes = new TextEncoder().encode(`${text}${"9".repeat(padding)}\n`);
  expect(bytes.length).toBe(TEXT_FILE_BYTES);
  await writeFile(testInfo.outputPath(name), bytes);
  const { artifact } = await uploadIssueFile(issue, { name, contentType: "text/tab-separated-values", bytes });
  return { id: artifact.id, name, slug: artifact.slug, padding };
}

// SLOW(>=2s): uploads two 5 MiB files and draws each three times after a delayed draw.
test("measure TSV boundary draws and a slow-frame control", async ({ browser }, testInfo) => {
  test.setTimeout(300_000);
  if (process.env.PLAYWRIGHT_BASE_URL || new URL(baseUrl).hostname !== "127.0.0.1") {
    throw new Error("the table timing test requires the disposable loopback harness");
  }
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic TSV timing" });
  const rowLimit = await uploadTsv(testInfo, issue.key, "rows.tsv", 100_000, 2);
  const columnLimit = await uploadTsv(testInfo, issue.key, "columns.tsv", 1, 1_000);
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
    await page.goto(filePage(issue.key, rowLimit.slug));
    const control = await measureDraw(page, versionPath(rowLimit));
    console.log(`TSV_TIMING_CONTROL slowFrame=${control}`);
    expect(control).toBeGreaterThanOrEqual(2_500);
  });
  await withAlice(browser, async (page) => {
    await page.addInitScript(() => {
      const observer = new MutationObserver(() => {
        const marker = document.querySelector("[data-file-view-drawn]");
        if (marker === null) return;
        observer.disconnect();
        Reflect.set(window, "tsvDrawHadRow", marker.querySelector("[data-file-table-row]") !== null);
      });
      observer.observe(document, { attributes: true, childList: true, subtree: true });
    });
    const fixtures = [
      { file: rowLimit, rows: 100_000, columns: 2 },
      { file: columnLimit, rows: 1, columns: 1_000 },
    ];
    for (const { file, rows, columns } of fixtures) {
      await page.goto(filePage(issue.key, file.slug));
      const times: number[] = [];
      for (let draw = 0; draw < 3; draw += 1) {
        times.push(await measureDraw(page, versionPath(file)));
        expect(await page.evaluate(() => Reflect.get(window, "tsvDrawHadRow"))).toBe(true);
        const table = page.getByRole("table", { name: `${file.name} table` });
        await expect(table).toHaveAttribute("aria-rowcount", String(rows + 1));
        await expect(table.getByRole("columnheader")).toHaveCount(columns);
        await expect(table.getByRole("cell", { name: "1", exact: true }).first()).toBeVisible();
      }
      const median = [...times].sort((a, b) => a - b)[1]!;
      console.log(`TSV_TIMING ${file.name} runs=${JSON.stringify(times)} median=${median} cpus=${cpus().length}`);
      expect(median).toBeLessThan(2_000);

      const table = page.getByRole("table", { name: `${file.name} table` });
      await page.getByTestId("file-table").evaluate((box) => { box.scrollTop = box.scrollHeight; });
      const lastRow = table.getByRole("row").filter({
        has: page.getByRole("cell", { name: String(rows), exact: true }).first(),
      }).last();
      const last = lastRow.getByRole("cell").nth(columns - 1);
      await last.scrollIntoViewIfNeeded();
      await expect(last).toBeInViewport();
      expect(await last.evaluate(
        (cell, { prefix, padding }) => cell.textContent === `${prefix}${"9".repeat(padding)}`,
        { prefix: String(rows + columns - 1), padding: file.padding }
      )).toBe(true);
    }
  });
});
