export function placeEditor(host: HTMLElement, editor: HTMLElement) {
  const file = host.ownerDocument.createElement("input");
  file.type = "file";
  const hidden = document.createElement("input");
  hidden.type = "hidden";
  editor.style.top = `${host.getBoundingClientRect().top}px`;
  editor.style.zIndex = "var(--layer-popup)";
  return [file, hidden];
}
