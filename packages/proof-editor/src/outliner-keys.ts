export function isMac(): boolean {
  return navigator.userAgent.includes("Mac");
}

export function hasMod(event: KeyboardEvent): boolean {
  return isMac() ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
}

export function moveDirection(event: KeyboardEvent): -1 | 1 | undefined {
  if (!event.shiftKey || event.ctrlKey) return undefined;
  if (isMac() ? !event.metaKey || event.altKey : !event.altKey || event.metaKey) return undefined;
  if (event.key === "ArrowUp") return -1;
  return event.key === "ArrowDown" ? 1 : undefined;
}
