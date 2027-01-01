export function isMac(): boolean {
  return navigator.userAgent.includes("Mac");
}

export function hasMod(event: KeyboardEvent): boolean {
  return isMac() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
}

/** The key held with Shift and an up or down arrow to move a block: ⌘ on a Mac, Alt elsewhere. On
 *  Linux and Windows, Control with Shift and an arrow selects words, so it is not taken. */
function moveHeld(): "Meta" | "Alt" {
  return isMac() ? "Meta" : "Alt";
}

/** The keys of moveDirection as a key map writes them (`$mod` is ⌘ on a Mac), for a host that
 *  moves its own rows. */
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
