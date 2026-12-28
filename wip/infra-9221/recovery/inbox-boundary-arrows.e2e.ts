/** @stack real Geometry and focus come from the served Inbox and seeded Dispatch asks. */
import { inboxList, inboxPane, inboxRow, paneScroller, readingView } from "./inbox-pane";
import { openInbox, seedQuestions } from "./inbox-layout-widths";
import { expect, test } from "./test";

for (const width of [1023, 1024]) {
  // SLOW(>=2s): seed real Inbox rows, cross the pane's focus boundary and use the list arrows.
  test(`Inbox list arrows stay on the exact rows after leaving the reader at ${width} px`, async ({ page }) => {
    const { asks } = await seedQuestions(2, (index) => `Can keyboard probe ${index + 1} resume?`);
    await openInbox(page, width, asks.length);
    const rows = inboxList(page).locator("[data-inbox-row]");
    const order = await rows.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-inbox-row")));
    expect(new Set(order)).toEqual(new Set(asks));
    const [first, second] = order;
    if (!first || !second) throw new Error("Both seeded asks must have visible rows");
    const divider = page.getByTestId("inbox-pane-divider");
    const narrow = width === 1023;
    if (!narrow) await expect(divider).toBeVisible();
    const initialWidth = narrow ? "" : (await divider.getAttribute("aria-valuenow")) ?? "";
    if (narrow) {
      await expect(divider).toHaveCount(0);
      await expect(inboxPane(page)).toBeHidden();
    } else {
      expect(initialWidth).not.toBe("");
      await expect(inboxPane(page)).toBeVisible();
    }

    const firstRow = inboxRow(page, first);
    const secondRow = inboxRow(page, second);
    await firstRow.focus();
    await expect(firstRow).toBeFocused();
    await page.keyboard.press("ArrowDown");
    await expect(secondRow).toBeFocused();
    if (narrow) {
      await expect(readingView(page)).toHaveCount(0);
      await page.keyboard.press("Enter");
      await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", second);
      await expect(paneScroller(page)).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(readingView(page)).toHaveCount(0);
      await expect(inboxList(page)).toBeVisible();
    } else {
      await expect(secondRow).toHaveAttribute("data-inbox-selected", "true");
      await expect(inboxPane(page).locator(`[data-ask-card="${second}"]`)).toBeVisible();
      await page.keyboard.press("l");
      await expect(paneScroller(page)).toBeFocused();
      await page.keyboard.press("Escape");
    }
    await expect(secondRow).toBeFocused();
    for (const [key, id] of [["ArrowUp", first], ["ArrowDown", second]] as const) {
      await page.keyboard.press(key);
      const row = inboxRow(page, id);
      await expect(row, `${key} after returning from the reader`).toBeFocused();
      await expect(inboxList(page)).toBeVisible();
      if (narrow) {
        await expect(readingView(page)).toHaveCount(0);
        await expect(divider).toHaveCount(0);
      } else {
        await expect(row).toHaveAttribute("data-inbox-selected", "true");
        await expect(inboxPane(page).locator(`[data-ask-card="${id}"]`)).toBeVisible();
        await expect(divider).not.toBeFocused();
        await expect(divider).toHaveAttribute("aria-valuenow", initialWidth);
      }
    }
  });
}
