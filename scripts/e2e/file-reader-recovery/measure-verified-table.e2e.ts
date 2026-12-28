/** @stack real: measures real CSV draws at both original size and dimension boundaries. */
import { cpus } from "node:os";

import { TEXT_FILE_BYTES } from "../web/src/features/artifacts/file-bounds";
import { createIssue, createProject } from "./api";
import { filePage, generatedCsv, measureDraw, versionPath } from "./file-kinds";
import { expect, test } from "./test";
import { withAlice } from "./users";

// SLOW(>=2s): uploads two five-MiB files and draws each three times after the slow-frame control.
test("measure CSV boundary draws and a slow-frame control", async ({ browser }, testInfo) => {
  test.setTimeout(300_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Synthetic CSV timing" });
  const rows = await generatedCsv(testInfo, issue.key, "rows.csv", {
    bytes: TEXT_FILE_BYTES,
    columns: 1,
    rows: 100_000,
  });
  const columns = await generatedCsv(testInfo, issue.key, "columns.csv", {
    bytes: TEXT_FILE_BYTES,
    columns: 1_000,
    rows: 1,
  });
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
    await page.goto(filePage(issue.key, rows.slug));
    const control = await measureDraw(page, versionPath(rows));
    console.log(`CSV_TIMING_CONTROL slowFrame=${control}`);
    expect(control).toBeGreaterThanOrEqual(2_500);
  });
  await withAlice(browser, async (page) => {
    for (const file of [rows, columns]) {
      await page.goto(filePage(issue.key, file.slug));
      const timings: number[] = [];
      for (let i = 0; i < 3; i += 1) {
        timings.push(await measureDraw(page, versionPath(file)));
        const table = page.getByRole("table");
        await expect(table.getByRole("columnheader", { name: "c1", exact: true })).toBeVisible();
        await expect(table.getByRole("cell", { name: "1", exact: true }).first()).toBeVisible();
      }
      const sorted = [...timings].sort((a, b) => a - b);
      console.log(`CSV_TIMING ${file.name} runs=${JSON.stringify(timings)} median=${sorted[1]} cpus=${cpus().length}`);
      expect(sorted[1]).toBeLessThan(2_000);
    }
  });
});
