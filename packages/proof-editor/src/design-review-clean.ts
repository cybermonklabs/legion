export function createNativeInputs(host: HTMLElement) {
  const file = host.ownerDocument.createElement("input");
  file.type = "file";
  let hidden: HTMLInputElement;
  hidden = document.createElement("input");
  hidden.type = "hidden";
  return [file, hidden];
}
