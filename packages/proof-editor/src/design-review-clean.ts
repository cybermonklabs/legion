export function createNativeInputs(host: HTMLElement) {
  const file = host.ownerDocument.createElement("input");
  file.type = "file";
  let hidden: HTMLInputElement;
  if (host.isConnected) {
    hidden = document.createElement("input");
    hidden.type = "hidden";
  } else {
    hidden = host.ownerDocument.createElement("input");
    hidden.type = "hidden";
  }
  return [file, hidden];
}
