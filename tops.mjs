// Done's titles in hard rows: text lines seen, the title's first line, the parent's key and the counts whole, and a picture of the densest rows. LABEL, ENGINE.
import { readFileSync } from "node:fs";
import { end, open, origin, picture, ROW } from "./rig2.mjs";
const whole = JSON.parse(readFileSync(`${process.env.DATA}/0d68e8d51e80e63fa20f`, "utf8"));
const kind = (i) => `${i.parent ? "parent" : ""}${i.progress?.children ? "+children" : ""}${i.progress?.tasks ? "+tasks" : ""}${i.open_asks ? "+asks" : ""}` || "neither";
const groups = new Map(); for (const i of whole) { const k = kind(i); if (!groups.has(k)) groups.set(k, []); groups.get(k).push(i); }
console.log("kinds of done issues:", [...groups].map(([k, l]) => `${k} ${l.length}`).join(", "));
const rows = [...groups.values()].flatMap((l) => [...l.slice(0, 4), ...[...l].sort((a, b) => b.title.length - a.title.length).slice(0, 3), ...[...l].sort((a, b) => a.title.length - b.title.length).slice(0, 2)]).filter((x, i, a) => a.indexOf(x) === i);
for (const width of [1440, 820, 390]) {
  const { context, errors, page } = await open(width, process.env.CLOCK);
  await page.route(/\/api\/v1\/issues\?project=INFRA&status=done$/, (route) => route.fulfill({ json: rows }));
  await page.goto(`${origin}/projects/INFRA/issues?view=done&sort=title`);
  await page.locator(ROW).first().waitFor({ timeout: 40_000 }); await page.waitForTimeout(2500);
  const seen = new Map();
  const read = () => page.evaluate((row) => [...document.querySelectorAll(row)].map((tr) => {
    const a = tr.querySelector("[data-issue-link]"); const clip = a.closest("[title]").getBoundingClientRect(); const r = document.createRange(); r.selectNodeContents(a);
    const q = [...r.getClientRects()].filter((x) => x.width > 2 && x.bottom <= clip.bottom + 2); const tops = [...new Set(q.map((x) => Math.round(x.top - clip.top)))];
    const extras = [...a.closest("[title]").querySelectorAll("a:not([data-issue-link]), [data-testid^=issue-progress-]")].map((n) => { const b = n.getBoundingClientRect(); const over = q.some((x) => x.left < b.right - 1 && x.right > b.left + 1 && x.top < b.bottom - 3 && x.bottom > b.top + 3); return `${n.textContent.trim()}${b.bottom > clip.bottom + 1 || b.top < clip.top - 1 ? " CUT" : ""}${b.right > clip.right + 1 || b.left < clip.left - 1 ? " OUTSIDE" : ""}${over ? " OVERLAP" : ""}`; });
    return { key: tr.dataset.issueRow, h: Math.round(tr.getBoundingClientRect().height), tops, extras };
  }), ROW);
  for (let y = 0; y < 9000; y += 350) { for (const r of await read()) seen.set(r.key, r); if (!(await page.evaluate(([row, top]) => { let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; b.scrollTop = top; return b.scrollTop >= top - 1; }, [ROW, y]))) break; await page.waitForTimeout(120); }
  for (const r of await read()) seen.set(r.key, r);
  const all = [...seen.values()]; const bad = all.filter((r) => !r.tops.includes(0) && !r.tops.includes(1) && !r.tops.includes(2));
  console.log(`@@ ${process.env.LABEL} ${width}: ${all.length} of ${rows.length} rows; heights ${[...new Set(all.map((r) => r.h))]}; no title on the first line ${bad.length}; one line of title ${all.filter((r) => r.tops.length === 1).length}; ${["CUT", "OUTSIDE", "OVERLAP"].map((w) => `${w} ${all.filter((r) => r.extras.some((e) => e.includes(w))).length} ${all.filter((r) => r.extras.some((e) => e.includes(w))).slice(0, 3).map((r) => r.key)}`).join("; ")}; errors ${errors.length}`);
  seen.size && (await page.evaluate((row) => { let b = document.querySelector(row).closest("table").parentElement; while (!/auto|scroll/.test(getComputedStyle(b).overflowY)) b = b.parentElement; b.scrollTop = 0; }, ROW)); await page.waitForTimeout(500);
  await picture(page, `tops-${process.env.LABEL}-${width}`);
  await context.close();
}
await end();
