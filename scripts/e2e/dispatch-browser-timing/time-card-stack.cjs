// Rewrites a checkout's packages/dispatch/web/src/features/margin/card-stack.ts so that each
// card-stack pass records its time, for the timed dashboard the build Job builds for this
// measurement alone (job-build.sh puts the file back and checks its digest after that build).
// Each pass pushes {kind, ms, nested} onto window.__cardStackWork:
//   kind    "commit" (the pass after a React commit), "report" (the pass at a placement report) or
//           "card-resize" (the stack's own ResizeObserver callback, which can run a commit pass
//           inside it);
//   nested  true when the pass ran inside another timed pass, or inside a callback the timed rows
//           already time (window.__placementTimedDepth > 0), so a reader adds only the passes that
//           are not nested (placement-timing.e2e.ts).
// It knows three forms of the file: a `place` ref that both the commit and a report listener call;
// the pass inline in a layout effect with its own ResizeObserver; and a `measure` callback that a
// layout effect and a ResizeObserver call. It exits 1, changing nothing, when no form's every
// anchor is in the file exactly once.
//   node time-card-stack.cjs <path to card-stack.ts>
const fs = require("node:fs");

const path = process.argv[2];
const source = fs.readFileSync(path, "utf8");
const HELPER = `// Timed for the dispatch-browser-timing driver's timed dashboard alone (time-card-stack.cjs).
let cardPassDepth = 0;
function timeCardPass(kind: string, run: () => void): void {
  const w = window as unknown as {
    __cardStackWork?: { kind: string; ms: number; nested: boolean }[];
    __placementTimedDepth?: number;
  };
  const nested = cardPassDepth > 0 || (w.__placementTimedDepth ?? 0) > 0;
  cardPassDepth += 1;
  const start = performance.now();
  try {
    run();
  } finally {
    cardPassDepth -= 1;
    w.__cardStackWork ??= [];
    w.__cardStackWork.push({ kind, ms: performance.now() - start, nested });
  }
}

`;
const ANCHOR = "/** The room between two cards one region of the margin stacks, in pixels. */";
const RESIZE = [
  [
    "const sizes = new ResizeObserver(() => {",
    'const sizes = new ResizeObserver(() => timeCardPass("card-resize", () => {',
  ],
  [
    "      if (changed) flushSync(stack);\n    });",
    "      if (changed) flushSync(stack);\n    }));",
  ],
];
const FORMS = {
  place: [
    [
      "    place.current = placeCards;\n    place.current();\n",
      '    place.current = placeCards;\n    timeCardPass("commit", () => place.current());\n',
    ],
    [
      "listenToReports(() => place.current())",
      'listenToReports(() => timeCardPass("report", () => place.current()))',
    ],
    ...RESIZE,
  ],
  inline: [
    [
      "  useLayoutEffect(() => {\n    const next = new Map<string, number | undefined>();",
      '  useLayoutEffect(() => timeCardPass("commit", () => {\n    const next = new Map<string, number | undefined>();',
    ],
    [
      "  });\n  useLayoutEffect(() => {\n    const sizes = new ResizeObserver(",
      "  }));\n  useLayoutEffect(() => {\n    const sizes = new ResizeObserver(",
    ],
    ...RESIZE,
  ],
  measure: [
    [
      "  useLayoutEffect(() => {\n    measure();\n  }, [measure]);",
      '  useLayoutEffect(() => {\n    timeCardPass("commit", measure);\n  }, [measure]);',
    ],
    [
      "const observer = new ResizeObserver(measure);",
      'const observer = new ResizeObserver(() => timeCardPass("card-resize", measure));',
    ],
  ],
};
const count = (text, part) => text.split(part).length - 1;
if (count(source, ANCHOR) !== 1) {
  console.error(`${path}: expected exactly one ${JSON.stringify(ANCHOR)}`);
  process.exit(1);
}
const matched = Object.entries(FORMS).filter(([, edits]) =>
  edits.every(([from]) => count(source, from) === 1)
);
if (matched.length !== 1) {
  for (const [form, edits] of Object.entries(FORMS)) {
    const missing = edits.filter(([from]) => count(source, from) !== 1).map(([from]) => from);
    console.error(`${path}: the ${form} form misses ${JSON.stringify(missing)}`);
  }
  process.exit(1);
}
const [form, edits] = matched[0];
let text = source.replace(ANCHOR, () => HELPER + ANCHOR);
for (const [from, to] of edits) text = text.replace(from, () => to);
fs.writeFileSync(path, text);
console.log(`timed ${path} (${form} form)`);
