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
  const held = moveHeld() === "Meta" ? "$mod" : "Alt";
  return { down: `${held}+Shift+ArrowDown`, up: `${held}+Shift+ArrowUp` };
}

export function moveDirection(event: KeyboardEvent): -1 | 1 | undefined {
  if (!event.shiftKey || event.ctrlKey) return undefined;
  const meta = moveHeld() === "Meta";
  if (event.metaKey !== meta || event.altKey === meta) return undefined;
  if (event.key === "ArrowUp") return -1;
  return event.key === "ArrowDown" ? 1 : undefined;
}
