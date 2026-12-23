import type { MessageDeliveryMode } from "../../../packages/contracts/src/dispatch-api-limits";

const MODE_LABELS: Record<MessageDeliveryMode, string> = {
  aside: "Aside",
  btw: "BTW",
  steer: "Send",
};

interface Option {
  click(): Promise<void>;
}

/** The composer's "Delivery mode" control, as Playwright's `Locator` and a driver's own narrower
 *  locator type both give it. */
export interface DeliveryModePicker {
  evaluate(fn: (node: Element) => boolean): Promise<boolean>;
  selectOption(value: string): Promise<unknown>;
  click(): Promise<void>;
  locator(selector: string): {
    getByRole(role: "option", options: { exact: true; name: string }): Option;
  };
}

/** Chooses `mode` as a person does. A merge base's web, which `--older-dispatch` drives, draws a
 *  native select; the head's draws a list that opens from its trigger and names each option by
 *  its label (`MODE_LABELS` in `packages/dispatch/web/src/features/conversation/delivery.ts`). */
export async function pickDeliveryMode(
  picker: DeliveryModePicker,
  mode: MessageDeliveryMode
): Promise<void> {
  if (await picker.evaluate((node) => node instanceof HTMLSelectElement)) {
    await picker.selectOption(mode);
    return;
  }
  await picker.click();
  await picker
    .locator("xpath=id(./@aria-controls)")
    .getByRole("option", { exact: true, name: MODE_LABELS[mode] })
    .click();
}
