export function createControls(box: HTMLElement) {
  const doc = box.ownerDocument;
  const button = doc.createElement("button");
  const text = document.createElement("input");
  text.type = "text";
  const file = box.ownerDocument.createElement("input");
  file.type = "file";
  const hidden = document.createElement("input");
  hidden.type = "hidden";
  const widget = document.createElement("div");
  widget.role = "menu";
  const foreign = { createElement: (entry: string) => entry };
  return [button, text, file, hidden, widget, foreign.createElement("button")];
}
