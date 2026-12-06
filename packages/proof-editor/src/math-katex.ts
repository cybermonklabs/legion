import katex from "katex";
import "katex/dist/katex.min.css";

// Each formula gets a fresh macro scope. A formula cannot define a command for its neighbours.
export function renderFormula(source: string, target: HTMLElement, displayMode: boolean): void {
  katex.render(source, target, {
    displayMode,
    output: "htmlAndMathml",
    throwOnError: true,
    trust: false,
    strict: "error",
    maxExpand: 1000,
    macros: {},
  });
}
