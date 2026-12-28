import type { MessageDeliveryMode } from "../../../packages/contracts/src/dispatch-api-limits";

const MODE_LABELS: Record<MessageDeliveryMode, string> = {
  aside: "Aside",
  btw: "BTW",
  steer: "Send",
};

interface Option {
  click(): Promise<void>;
}

export interface DeliveryModePicker {
  evaluate(fn: (node: Element) => boolean): Promise<boolean>;
  selectOption(value: string): Promise<unknown>;
  click(): Promise<void>;
  locator(selector: string): {
    getByRole(role: "option", options: { exact: true; name: string }): Option;
  };
}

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
