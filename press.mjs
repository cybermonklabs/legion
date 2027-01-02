// Production's Done, read only: the plan and the rating of rows of the first pages, pressed, against the server's answer; and the labels of the rows named in KEYS. ENGINE, WIDTHS, KEYS. It prints no text of a plan or a rating.
import { end, open, origin, picture, read } from "./rigp.mjs";
const ROW = "tr[data-issue-row]"; const E = process.env.ENGINE ?? "chromium"; const say = (t) => console.log(`@@ ${E} ${t}`); const flat = (t) => t.replace(/\s+/g, " ").trim();
const reach = async (page, key) => { for (let y = 0; y < 5600; y += 300) { await page.evaluate(([row, top]) => { let b = document.querySelector(row).closest("table").parentElement; while (b && !(/auto|scroll/.test(getComputedStyle(b).overflowY) && b.scrollHeight > b.clientHeight + 1)) b = b.parentElement; (b ?? document.scrollingElement).scrollTop = top; }, [ROW, y]); await page.waitForTimeout(120); if (await page.locator(`${ROW}[data-issue-row="${key}"]`).count()) return; } throw new Error(`${key} is on no part of the page`); };
for (const width of (process.env.WIDTHS ?? "1440,390").split(",").map(Number)) {
  const { context, errors, page } = await open(width); await page.goto(`${origin}/projects/INFRA/issues?view=done`); await page.locator(ROW).first().waitFor({ timeout: 45_000 }); await page.waitForTimeout(2500);
  const { items } = JSON.parse(await read("/api/v2/issues?include=plan_facts&limit=50&offset=0&sort=-closed_at&status=done&project=INFRA")); const drawn = new Set(await page.locator(ROW).evaluateAll((all) => all.map((r) => r.dataset.issueRow)));
  const at = items.filter((i) => drawn.has(i.key)); const many = [...at].sort((a, b) => (b.plan_facts.ratings?.length ?? 0) - (a.plan_facts.ratings?.length ?? 0)).slice(0, 3).filter((i) => i.plan_facts.ratings?.length);
  const more = at.filter((i) => (i.plan_facts.plans?.length ?? 0) > 1 && i.plan_facts.plans.length < 30 && !many.includes(i)).slice(0, 2);
  for (const issue of [...many, ...more]) for (const what of ["plan", "rating"]) {
    const facts = issue.plan_facts; const has = what === "plan" ? facts.plans?.length : facts.ratings?.length; if (!has) continue;
    await reach(page, issue.key); const button = page.getByRole("button", { name: `The ${what} of ${issue.key}` }).first(); await button.scrollIntoViewIfNeeded(); const url = page.url(); if (width < 600) await button.tap(); else await button.click(); await page.waitForTimeout(600);
    const panel = page.getByRole("dialog").or(page.locator("[popover]:popover-open")).first(); const shown = await panel.count(); const text = shown ? flat(await panel.innerText()) : ""; const box = shown ? await panel.boundingBox() : null;
    const wanted = what === "plan" ? facts.plans.flatMap((p) => [`run ${p.generation}`, ...(p.tasks ?? []).map((t) => t.id)]) : facts.ratings.flatMap((r) => [`${r.rating}/5`, flat(r.reason ?? "")]); const lost = wanted.filter((w) => !text.includes(w));
    say(`${width} ${issue.key} ${what}: ${has} in the answer; the panel ${shown ? `shows ${text.length} letters, ${wanted.length - lost.length} of ${wanted.length} parts` : "DID NOT OPEN"}; inside the window ${box ? box.x >= 0 && box.x + box.width <= width && box.y >= 0 && box.y + box.height <= page.viewportSize().height + 1 : "-"}; address the same ${url === page.url()}`); if (issue === many[0]) await picture(page, `press-${what}-${E}-${width}`);
    await page.keyboard.press("Escape"); await page.waitForTimeout(250); const left = await page.getByRole("dialog").count(); if (left) say(`   Escape leaves ${left} panel(s) open`);
  }
  for (const key of (process.env.KEYS ?? "").split(",").filter(Boolean)) {
    await page.goto(`${origin}/projects/INFRA/issues?view=done`); await page.locator(ROW).first().waitFor({ timeout: 45_000 }); await page.getByPlaceholder("Search issues").fill(key); const row = page.locator(`${ROW}[data-issue-row="${key}"]`); await row.waitFor({ timeout: 45_000 }); await page.waitForTimeout(1200); const cell = row.locator("td, th").last(); await cell.scrollIntoViewIfNeeded();
    const seen = () => cell.evaluate((c) => ({ text: c.innerText.replace(/\s+/g, " ").trim(), title: c.querySelector("[title]")?.title, h: Math.round(c.closest("tr").getBoundingClientRect().height), buttons: [...c.querySelectorAll("button")].map((b) => b.getAttribute("aria-label")) })); say(`${width} labels of ${key}: ${JSON.stringify(await seen())}`); await picture(page, `labels-${E}-${width}-${key}`); const b = cell.locator("button").first(); if (await b.count()) { if (width < 600) await b.tap(); else await b.click(); await page.waitForTimeout(700); say(`${width} after the press: ${JSON.stringify(await seen())}`); await picture(page, `labels-open-${E}-${width}-${key}`); }
  }
  say(`${width}: page errors ${errors.length}`); await context.close();
}
await end();
