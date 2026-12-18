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
  if (display) target.removeAttribute("title");
  else target.title = source;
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

const drawings = new WeakMap<HTMLElement, { source: string; display: boolean; settled: boolean }>();

/** Run after a Markdown paint, including reconciled and streaming paints. */
export function drawMath(root: HTMLElement): () => void {
  const cancel: (() => void)[] = [];
  for (const shell of root.querySelectorAll<HTMLElement>("[data-math]")) {
    const source = shell.querySelector<HTMLElement>("[data-math-source]");
    if (!source) continue;
    const text = source.textContent ?? "";
    // A display formula a compact paint lays in a line keeps its display mode: KaTeX draws a
    // display-only environment, such as `equation`, in no other.
    const display = shell.dataset.math === "block" || shell.hasAttribute("data-math-display");
    const previous = drawings.get(shell);
    if (previous?.settled && previous.source === text && previous.display === display) continue;
    const drawing = { source: text, display, settled: false };
    drawings.set(shell, drawing);
    shell.querySelector("[data-math-preview]")?.remove();
    shell.querySelector("[data-math-error]")?.remove();
    source.hidden = false;
    const preview = root.ownerDocument.createElement("span");
    preview.dataset.mathPreview = "";
    shell.append(preview);
    cancel.push(
      drawFormula(preview, text, display, (error) => {
        drawing.settled = true;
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
    // Laid in a line, a display drawing is cut piece by piece as an inline formula is
    // (`./math-katex.css`), so its preview holds the whole source as its title, as one's does.
    if (shell.dataset.math === "inline" && display) preview.title = text;
  }
  return () => {
    for (const stop of cancel) stop();
  };
}
