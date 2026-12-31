import type { Page } from "@playwright/test";

export type DeliveryMode = "steer" | "aside";

const LABELS: Record<DeliveryMode, string> = { steer: "Send", aside: "Aside" };

/** Sets the composer's delivery mode, on a page whose control is the app's own list and on an older page whose control is a native select. */
export async function pickDeliveryMode(page: Page, mode: DeliveryMode): Promise<void> {
  const control = page.getByRole("combobox", { name: "Delivery mode" });
  if ((await control.evaluate((element) => element.tagName)) === "SELECT") {
    await control.selectOption(mode);
    return;
  }
  await control.click();
  await page.getByRole("option", { exact: true, name: LABELS[mode] }).click();
}
