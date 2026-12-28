/** @stack real Resize the served Inbox on an explicitly opened real ask. */
import { nextFrames } from "./frames";
import { HEIGHT, openInbox, seedQuestions } from "./inbox-layout-widths";
import { inboxPane, selectRow } from "./inbox-pane";
import { expect, test } from "./test";

for (const [from, to] of [[1440, 390], [1023, 1024], [390, 1440], [1440, 1024]] as const) {
  test(`idle Inbox Snooze keeps focus from ${from} to ${to} px`, async ({ page }) => {
    const { asks } = await seedQuestions(2, (index) => `Can checkpoint ${index + 1} resume?`);
    const id = asks[1];
    if (id === undefined) throw new Error("The Inbox needs two seeded questions");
    await openInbox(page, from, asks.length);
    await selectRow(page, id);
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(id);

    const pane = inboxPane(page);
    const wrapped = page.locator("[data-inbox-reading-row]").filter({ has: pane });
    const readerMore = wrapped.locator("[data-inbox-reading-bar]")
      .getByRole("button", { exact: true, name: "More" });
    if (await readerMore.isVisible()) await readerMore.click();
    const actions = pane.getByRole("button", { exact: true, name: "Inbox actions" });
    if (await actions.isVisible()) await actions.click();
    const snooze = pane.locator("[data-inbox-snooze]")
      .or(wrapped.locator("[data-inbox-more-menu] [data-inbox-snooze]"));
    await expect(snooze).toBeVisible();
    await expect(snooze).toBeEnabled();
    await snooze.focus();
    await expect(snooze).toBeFocused();
    const original = await snooze.elementHandle();

    const snoozes: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname.endsWith(`/asks/${id}/snooze`)) {
        snoozes.push(request.method());
      }
    });
    await page.setViewportSize({ width: to, height: HEIGHT });
    await nextFrames(page);
    await expect(pane).toBeVisible();
    await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(id);
    const focus = await original.evaluate((button) => ({
      connected: button.isConnected,
      kept: button === document.activeElement,
      active: document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.tagName,
    }));
    console.log("IDLE_SNOOZE_FOLD", JSON.stringify({ from, to, id, ...focus, snoozes }));
    expect(snoozes).toEqual([]);
    expect(focus, `the same idle Snooze button should keep focus after ${from}→${to}`).toMatchObject({
      connected: true,
      kept: true,
    });
  });
}
