export function createSiblingInputs() {
  const file = document.createElement("input"),
    text = document.createElement("input");
  file.type = "file";
  return [file, text];
}
