import katex from "katex";
import "katex/dist/katex.min.css";
import "./math-katex.css";

// Each formula gets a fresh macro scope. A formula cannot define a command for its neighbours.
export function renderFormula(source: string, target: HTMLElement, displayMode: boolean): void {
  katex.render(source, target, {
    displayMode,
    output: "htmlAndMathml",
    throwOnError: true,
    trust: false,
    strict: "error",
    maxExpand: 1000,
    // A size the formula sets itself (`\rule`, `\kern`, `\hspace`, `\raisebox`, a row gap
    // `\\[...]`) is at most 20em, about 390px at the reading size: an ordinary formula sets a few
    // em (`\qquad` is 2em, a 5cm rule 14em), and `\rule{500em}{500em}` would make one box a page
    // wide and many pages tall. It caps no negative size; the formula's box (`./math-katex.css`)
    // clips what such a size draws outside it.
    maxSize: 20,
    macros: {},
  });
}
