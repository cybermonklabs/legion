import { expect } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";

export function focusedName(control: Element, name: string): string | undefined {
  return document.activeElement === control ? name : document.activeElement?.tagName;
}

export async function pressHeld(
  user: UserEvent,
  pressed: HTMLElement,
  {
    name,
    press = "{Enter}",
    sent,
    start = pressed,
  }: { name: string; press?: string; sent: () => number; start?: HTMLElement }
): Promise<void> {
  const takesText =
    pressed.matches("textarea, input") && !pressed.matches('[type="checkbox"], [type="radio"]');
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    act(() => start.focus());
    await user.keyboard(press);
    await waitFor(() => expect(sent()).toBe(1));
    if (start !== pressed) act(() => pressed.focus());
    expect(focusedName(pressed, name) ?? "nothing").toBe(name);
    expect(pressed.getAttribute("aria-disabled")).toBe("true");

    await user.keyboard(press);
    if (!takesText) await user.click(pressed);
    expect(sent()).toBe(1);
    expect(focusedName(pressed, name) ?? "nothing").toBe(name);
  } finally {
    stopFocusFixup();
  }
}

export async function tabComesBackTo(user: UserEvent, control: HTMLElement): Promise<boolean> {
  act(() => control.focus());
  if (document.activeElement !== control) throw new Error("The control did not take the focus");
  await user.tab();
  if (document.activeElement === control) throw new Error("Tab did not leave the control");
  await user.tab({ shift: true });
  return document.activeElement === control;
}

export function heldNotDisabled(
  control: Element & { readonly disabled: boolean },
  name: string
): boolean {
  if (control.disabled) throw new Error(`${name} is disabled, not held`);
  return control.getAttribute("aria-disabled") === "true";
}
