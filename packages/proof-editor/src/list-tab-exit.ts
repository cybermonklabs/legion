/** The keys that lead out of a text whose Tab is typing, as `armsListTabExit` hears them. */
export const WAY_OUT_OF_A_TEXT = "Control+M, then Tab";

const armed = new WeakMap<HTMLElement, () => void>();
const nativeTabs = new WeakSet<Event>();

export function cancelListTabExit(target: HTMLElement | null): void {
  if (target !== null) armed.get(target)?.();
}

/** Hears Control+M by the letter, and by the key's place only on a layout without Latin letters, so
 *  that a layout which puts M elsewhere keeps its own M. */
export function armsListTabExit(
  event: Pick<KeyboardEvent, "altKey" | "code" | "ctrlKey" | "key" | "metaKey" | "shiftKey">
): boolean {
  const key = event.key.toLowerCase();
  return (
    event.ctrlKey &&
    !event.altKey &&
    !event.metaKey &&
    !event.shiftKey &&
    (key === "m" || (event.code === "KeyM" && !/^[ -~]$/.test(key)))
  );
}

export function armListTabExit(target: HTMLElement): void {
  cancelListTabExit(target);
  const document = target.ownerDocument;
  const window = document.defaultView;
  const cancel = () => {
    document.removeEventListener("keydown", nextKey, true);
    target.removeEventListener("blur", cancel);
    window?.removeEventListener("blur", cancel);
    armed.delete(target);
  };
  const nextKey = (event: KeyboardEvent) => {
    if (
      event.key === "Shift" ||
      event.key === "Control" ||
      event.key === "Alt" ||
      event.key === "Meta" ||
      event.key === "AltGraph"
    )
      return;
    cancel();
    if (
      event.key === "Tab" &&
      !event.altKey &&
      !event.ctrlKey &&
      !event.metaKey &&
      !event.isComposing &&
      event.keyCode !== 229 &&
      target.isConnected &&
      document.activeElement === target
    )
      nativeTabs.add(event);
  };
  armed.set(target, cancel);
  document.addEventListener("keydown", nextKey, true);
  target.addEventListener("blur", cancel);
  window?.addEventListener("blur", cancel);
}

export function isListTabExit(event: Event): boolean {
  return nativeTabs.has(event);
}
