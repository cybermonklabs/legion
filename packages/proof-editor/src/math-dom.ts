import type { renderFormula } from "./math-katex";

let renderer: Promise<{ renderFormula: typeof renderFormula }> | undefined;

/** Draw one formula without moving or changing its source DOM. */
export function drawFormula(
  target: HTMLElement,
  source: string,
  display: boolean,
  settled: (error?: string) => void
): () => void {
  let cancelled = false;
  target.replaceChildren();
  renderer ??= import("./math-katex");
  void renderer.then(
    ({ renderFormula }) => {
      if (cancelled) return;
      try {
        renderFormula(source, target, display);
        settled();
      } catch (error) {
        target.replaceChildren();
        settled(error instanceof Error ? error.message : "Cannot render formula.");
      }
    },
    () => {
      if (!cancelled) settled("Cannot load the math renderer.");
    }
  );
  return () => {
    cancelled = true;
  };
}

/** Run after a Markdown paint, including reconciled and streaming paints. */
export function drawMath(root: HTMLElement): () => void {
  const cancel: (() => void)[] = [];
  for (const shell of root.querySelectorAll<HTMLElement>("[data-math]")) {
    const source = shell.querySelector<HTMLElement>("[data-math-source]");
    if (!source) continue;
    // A reconciler can keep a previously drawn shell. Do not duplicate its drawing.
    shell.querySelector("[data-math-preview]")?.remove();
    shell.querySelector("[data-math-error]")?.remove();
    source.hidden = false;
    const preview = root.ownerDocument.createElement("span");
    preview.dataset.mathPreview = "";
    shell.append(preview);
    cancel.push(
      drawFormula(preview, source.textContent ?? "", shell.dataset.math === "block", (error) => {
        source.hidden = error === undefined;
        shell.dataset.mathState = error === undefined ? "ready" : "error";
        if (error !== undefined) {
          const status = root.ownerDocument.createElement("span");
          status.dataset.mathError = "";
          status.setAttribute("role", "status");
          status.textContent = error;
          shell.append(status);
        }
      })
    );
  }
  return () => {
    for (const stop of cancel) stop();
  };
}
