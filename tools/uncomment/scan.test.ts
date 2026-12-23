import { expect, test } from "bun:test";
import { shellCommentRanges, stripJS } from "./scan";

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
    path: "fixture-annotations.ts",
    source: `// Unused comment.
const label = "example"; // fixture-secret: public fixture metadata.
// fixture-secret-next-line: public fixture metadata.
const other = "example";
`,
    want: `const label = "example"; // fixture-secret: public fixture metadata.
// fixture-secret-next-line: public fixture metadata.
const other = "example";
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

test("keeps JSX comments that separate explicit text children", () => {
  const jsx = `export const line = (
  <span>
    <Recipient /> ·{" "}
    {/* Biome uses this boundary to keep the explicit space separate. */}
    {state}
  </span>
);
`;
  const changed = stripJS("delivery.tsx", `// Remove this heading.\n${jsx}`);
  expect(changed).toBe(jsx);
  expect(stripJS("delivery.tsx", changed)).toBe(changed);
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
  expect(stripJS("sample.ts", source, [], [[4, 5]])).toBe(want);
  expect(stripJS("sample.ts", want, [], [[3, 4]])).toBe(want);
});
