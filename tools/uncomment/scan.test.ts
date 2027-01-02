import { expect, test } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { shellCommentRanges, stripJS } from "./scan";

const scratch = temporaryDirectories("uncomment");
const archLabel = `arch: sends id=a in="A" to="B" via="HTTP" crosses="Rows"`;
const archSpaced = "arch:  receives  id=a";
const archProse = "arch: sends this sentence is prose.";

const releaseMarker = "// kept for one " + "release: sample";
const license = "/* Copied from a dependency.\n * Copyright Example Authors\n */";

const cases = [
  {
    path: "script.ts",
    source: `#!/usr/bin/env bun
// Copyright Example Authors
// SPDX-License-Identifier: Apache-2.0
/// <reference path="./types.d.ts" />

// Unneeded prose.
/** Unneeded documentation. */
// @ts-expect-error keep on the next line
const bad: number = "wrong";
// @ts-ignore: keep the type override
const second: number = false;
// biome-ignore lint/suspicious/noExplicitAny: keep the reason
const data: any = bad;
/* eslint-disable no-alert */
alert("// string data"); // unneeded suffix
/* eslint-enable no-alert */
// eslint-disable-next-line no-debugger
debugger;
const value = /* @__PURE__ */ makeValue();
const chunk = import(/* @vite-ignore */ value);
//# sourceMappingURL=script.js.map
`,
    want: `#!/usr/bin/env bun
// Copyright Example Authors
// SPDX-License-Identifier: Apache-2.0
/// <reference path="./types.d.ts" />

// @ts-expect-error keep on the next line
const bad: number = "wrong";
// @ts-ignore: keep the type override
const second: number = false;
// biome-ignore lint/suspicious/noExplicitAny: keep the reason
const data: any = bad;
/* eslint-disable no-alert */
alert("// string data");
/* eslint-enable no-alert */
// eslint-disable-next-line no-debugger
debugger;
const value = /* @__PURE__ */ makeValue();
const chunk = import(/* @vite-ignore */ value);
//# sourceMappingURL=script.js.map
`,
  },
  {
    path: "script.jsx",
    source: [
      "const regex = /[/]/; // remove after the regex",
      `const template = \`// literal \${show(/* erase */ 1)} /* literal */\`;`,
      "const element = <div>https://example.test {/* erase */}text</div>; // erase suffix",
      "function asi() {",
      "  return /* a line",
      "  break */ 42;",
      "}",
      "const plus = 1+/**/+1;",
      "",
    ].join("\n"),
    want: [
      "const regex = /[/]/;",
      `const template = \`// literal \${show(1)} /* literal */\`;`,
      "const element = <div>https://example.test {}text</div>;",
      "function asi() {",
      "  return",
      "  42;",
      "}",
      "const plus = 1+ +1;",
      "",
    ].join("\n"),
  },
  {
    path: "checked.js",
    source: `// @ts-check
/** A description to delete. */
/** @type {number} */
let x = 4;
`,
    want: `// @ts-check
/** @type {number} */
let x = 4;
`,
  },
  {
    path: "tags.ts",
    source: `/** @import { Shape } from "./shape" */
export const first = 1;

/** Adds two numbers. */
export function add(a: number, b: number): number {
  return a + b;
}

/** @internal */
export function hidden(): number {
  return 0;
}

export interface Box {
  /** @internal */
  size: number;
  /** The box's name. */
  name: string;
}

/** @deprecated Use \`add\`. */
export function plus(a: number, b: number): number {
  return a + b;
}

/** @overload */
export function pick(value: string): string;
export function pick(value: string): string {
  return value;
}
`,
    want: `/** @import { Shape } from "./shape" */
export const first = 1;

export function add(a: number, b: number): number {
  return a + b;
}

/** @internal */
export function hidden(): number {
  return 0;
}

export interface Box {
  /** @internal */
  size: number;
  name: string;
}

/** @deprecated Use \`add\`. */
export function plus(a: number, b: number): number {
  return a + b;
}

/** @overload */
export function pick(value: string): string;
export function pick(value: string): string {
  return value;
}
`,
  },
  {
    path: "tags.js",
    source: `export const first = 1;

/** @internal */
export function hidden() {
  return 0;
}

/** Prose only. */
export const second = 2;
`,
    want: `export const first = 1;

/** @internal */
export function hidden() {
  return 0;
}

export const second = 2;
`,
  },
  {
    path: "Row.tsx",
    source: `/** Groups, in order: title, then labels. */
export function Row() {
  return <div data-layout-group="title" />;
}
`,
    want: `export function Row() {
  return <div data-layout-group="title" />;
}
`,
  },
  {
    path: "row.e2e.ts",
    source: `import { test } from "@playwright/test";

// Caret placement after a click in a cell.
test("edits a cell @webkit", async () => {});
`,
    want: `import { test } from "@playwright/test";

test("edits a cell @webkit", async () => {});
`,
  },
  {
    path: "generated.ts",
    source: "// @generated\n// Leave this alone.\nexport const a = 1;\n",
    want: "// @generated\n// Leave this alone.\nexport const a = 1;\n",
  },
  {
    path: "licensed.js",
    source: "/*! @license Apache-2.0 */\nconst x = 1; // delete",
    want: "/*! @license Apache-2.0 */\nconst x = 1;",
  },
  {
    path: "license-and-marker.ts",
    source: `${license}\n\n// Delete this.\n${releaseMarker}\nconst x = 1;\n`,
    want: `${license}\n\n${releaseMarker}\nconst x = 1;\n`,
  },
  {
    path: "split-skeleton.ts",
    source: `export const value = 1;
//carry:part src/first.ts
  //carry:part src/second.ts
// carry:part src/spaced.ts
/*carry:part src/block.ts */
//carry:parts src/typo.ts
// Remove this prose.
`,
    want: `export const value = 1;
//carry:part src/first.ts
  //carry:part src/second.ts
`,
  },
  {
    path: "packages/dispatch/web/src/drag.test.tsx",
    source: `// Unused header.

// The check reads this reason for fireEvent.
await act(() => {
  fireEvent.drop(target);
});
`,
    want: `
// The check reads this reason for fireEvent.
await act(() => {
  fireEvent.drop(target);
});
`,
  },
  {
    path: "packages/proof-editor/src/editor.ts",
    source: `// Unused header.

// This scroll follows new text, not the reader's saved place.
view.dispatch(insert().scrollIntoView());
// This helper uses the scroll position of its own box.
box["scrollTop"] = 0;
`,
    want: `
// This scroll follows new text, not the reader's saved place.
view.dispatch(insert().scrollIntoView());
// This helper uses the scroll position of its own box.
box["scrollTop"] = 0;
`,
  },
  {
    path: "sample.test.ts",
    source: `for (const name of names) {
  // Remove this prose.
  // If this test fails because it is brittle, delete it.
  test(name, () => {});
}
`,
    want: `for (const name of names) {
  // If this test fails because it is brittle, delete it.
  test(name, () => {});
}
`,
  },
  {
    path: "packages/dispatch/web/src/api/sample.ts",
    source: `export function load() {
  // Remove this prose.
  // ${archLabel}
  //${archSpaced}
  return fetch("/api/rows");
}
`,
    want: `export function load() {
  // ${archLabel}
  //${archSpaced}
  return fetch("/api/rows");
}
`,
  },
  {
    path: "packages/dispatch/web/src/api/carriage-return.ts",
    source: `const a = 1;\r// Remove this prose.\r// ${archLabel}\rconst b = 2;\r`,
    want: `const a = 1;\r// ${archLabel}\rconst b = 2;\r`,
  },
  {
    path: "packages/dispatch/web/src/api/near-miss.ts",
    source: `export function load() {
  // ${archProse}
  /// ${archLabel}
  /* ${archLabel}
     more */
  return fetch("/api/rows"); // ${archLabel}
}
`,
    want: `export function load() {
  return fetch("/api/rows");
}
`,
  },
];

for (const { path, source, want } of cases) {
  test(`only removes unused comments in ${path}`, () => {
    const got = stripJS(path, source);
    expect(got).toBe(want);
    expect(stripJS(path, got)).toBe(got);
  });
}

test("refuses invalid syntax before removing comments", () => {
  expect(() => stripJS("invalid.ts", "const = ; // leave alone\n")).toThrow();
});

test("scans Dispatch browser files without the harness checkers", async () => {
  const cwd = scratch();
  const path = "packages/dispatch/e2e/sample.e2e.ts";
  const source = "// @stack sample\n// Remove this prose.\nexport const sample = 1;\n";
  await Bun.write(`${cwd}/${path}`, source);

  const result = Bun.spawnSync([process.execPath, `${import.meta.dir}/scan.ts`], {
    cwd,
    stdin: Buffer.from(JSON.stringify({ scripts: [path], shell: [] })),
  });
  if (result.exitCode !== 0) throw new Error(result.stderr.toString());
  expect(JSON.parse(result.stdout.toString())).toEqual({
    scripts: { [path]: "// @stack sample\nexport const sample = 1;\n" },
    shell: {},
  });
});

test("Bash grammar finds comments around associative array keys", async () => {
  const source = `#!/usr/bin/env bash
declare -A table=([docs/naïve.md]=abc)
table[/"\${record#*/}"]=value # delete the suffix
echo "\${table[$category $item]:-}" # delete after the subscript
cat <<'DATA'
# This is data.
DATA
`;
  const bytes = Buffer.from(source);
  const found = (await shellCommentRanges(source)).map(([start, end]) =>
    bytes.subarray(start, end).toString()
  );
  expect(found).toEqual([
    "#!/usr/bin/env bash",
    "# delete the suffix",
    "# delete after the subscript",
  ]);
});

test("preserves only comments that overlap a reported clone", () => {
  const source = `// Remove the header.
const a = 1;
/* The clone starts inside this comment.
   Preserve the whole block. */
const b = 2; // Preserve this suffix.
// Remove the tail.
const c = 3;
`;
  const want = `const a = 1;
/* The clone starts inside this comment.
   Preserve the whole block. */
const b = 2; // Preserve this suffix.
const c = 3;
`;
  expect(stripJS("sample.ts", source, [[4, 5]])).toBe(want);
  expect(stripJS("sample.ts", want, [[3, 4]])).toBe(want);
});
