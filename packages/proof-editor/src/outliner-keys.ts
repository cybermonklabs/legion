import { rowKeys } from "./row-keys";

export function isMac(): boolean {
  return navigator.userAgent.includes("Mac");
}

export function hasMod(event: KeyboardEvent): boolean {
  return isMac() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
}

function moveHeld(): "Meta" | "Alt" {
  return isMac() ? "Meta" : "Alt";
}

export function moveKeys(): { readonly up: string; readonly down: string } {
  const platform = isMac() ? 1 : 0;
  return { down: rowKeys.moveDown.keys[platform], up: rowKeys.moveUp.keys[platform] };
}

export function moveDirection(event: KeyboardEvent): -1 | 1 | undefined {
  if (!event.shiftKey || event.ctrlKey) return undefined;
  const meta = moveHeld() === "Meta";
  if (event.metaKey !== meta || event.altKey === meta) return undefined;
  if (event.key === "ArrowUp") return -1;
  return event.key === "ArrowDown" ? 1 : undefined;
}
