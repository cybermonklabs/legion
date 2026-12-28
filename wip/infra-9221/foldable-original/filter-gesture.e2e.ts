import { boxOf, seedQuestions } from "./inbox-layout-widths";
import { expect, test } from "./test";
import { centerOf, touchDrag } from "./touch";

test.use({ hasTouch: true });

for (const input of ["playwright", "session", "keyboard"] as const) {
  test(`Filter native events after a ${input} resize`, async ({ page }) => {
    const { asks: [item] } = await seedQuestions(1);
    if (item === undefined) throw new Error("Missing fixture question");
    await page.setViewportSize({ height: 768, width: 1024 });
    await page.goto(`/?item=${item}&priority=P0,P1,P2,P3,none&type=question,decision,approval,reply`);
    const divider = page.getByRole("separator", { name: "Resize the list" });
    const button = page.locator("[data-inbox-head]").getByRole("button", { name: "Filter · 9", exact: true });
    await expect(button).toBeVisible();
    await page.evaluate(() => {
      const target = (event: Event) => {
        const element = event.target;
        return element instanceof Element ? [element.tagName, element.getAttribute("aria-label"), element.getAttribute("data-control"), element.getAttribute("data-testid")] : null;
      };
      for (const name of ["pointerdown", "pointerup", "pointercancel", "gotpointercapture", "lostpointercapture", "touchstart", "touchend", "touchcancel", "mousedown", "mouseup", "click"]) {
        document.addEventListener(name, (event) => {
          console.log("FILTER_EVENT " + JSON.stringify([event.type, target(event), event instanceof MouseEvent ? [event.clientX, event.clientY, event.detail] : null, event instanceof PointerEvent ? [event.pointerId,event.pointerType, event.isPrimary] : null]));
        }, { capture: true, passive: true });
      }
    });
    page.on("console", (message) => {
      if (message.text().startsWith("FILTER_EVENT ")) console.log(input + " " + message.text());
    });
    await button.tap();
    await expect(button).toHaveAttribute("aria-expanded", "true");
    await page.keyboard.press("Escape");
    await expect(button).toHaveAttribute("aria-expanded", "false");
    if (input === "keyboard") {
      for (let i = 0; i < 9; i++) await divider.press("ArrowLeft");
    } else if (input === "session") {
      const session = await page.context().newCDPSession(page);
      const from = await centerOf(divider);
      let to = { x: from.x, y: from.y, id: 1 };
      await session.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [to] });
      for (let step = 1; step <= 12; step++) {
        to = { ...to, x: from.x - step * 25 };
        await session.send("Input.dispatchTouchEvent", { type: "touchMove", touchPoints: [to] });
      }
      await session.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await expect(divider).toHaveAttribute("aria-valuenow", "320");
      const at = { ...await centerOf(button), id: 1 };
      await session.send("Input.dispatchTouchEvent", { type: "touchStart", touchPoints: [at] });
      await session.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] });
      await session.detach();
    } else {
      const start = await centerOf(divider);
      await touchDrag(page, start, { x: start.x - 320, y: start.y }, 0);
    }
    await expect(divider).toHaveAttribute("aria-valuenow", "320");
    const rect = await boxOf(button, "Filter at the minimum");
    const hit = await button.evaluate((el) => {
      const box = el.getBoundingClientRect();
      return el.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2));
    });
    console.log("FILTER_GEOMETRY " + JSON.stringify({ input, rect, hit }));
    expect(hit).toBe(true);
    if (input !== "session") await button.tap();
    await expect(button).toHaveAttribute("aria-expanded", "true", { timeout: 2000 });
    await expect(page.getByRole("dialog", { exact: true, name: "Filter" }).getByRole("button", { name: /^Remove .* filter$/ })).toHaveCount(9);
  });
}
