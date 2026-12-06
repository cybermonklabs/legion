import { expect, test } from "bun:test";
import { blockPointers } from "./block-pointers";

test("blockPointers reads each canonical reference of a block[] attribute of a typed block's opening line", () => {
  const markdown = [
    ':::check{#c-unit serves="dispatch://DEMO-20/spec#b-r-one dispatch://DEMO-20/artifact/notes#b-n@v3" ci_check="dispatch://DEMO-20/spec#b-r-string"}',
    "Run the unit test.",
    ":::",
    ':::plan_task{#t-one serves="dispatch://DEMO/artifact/guide#b-g" needs="dispatch://DEMO-21/artifact/plan-md#b-t-two" steps="dispatch://DEMO-20/spec#b-r-steps"}',
    "Do the work.",
    ":::",
    '- :::check{#c-listed serves="dispatch://DEMO-20/spec#b-r-listed"}',
  ].join("\n");
  expect(blockPointers(markdown)).toEqual([
    { issue: "DEMO-20", document: "spec", block: "r-one" },
    { issue: "DEMO-20", document: "notes", block: "n", pin: "3" },
    { project: "DEMO", document: "guide", block: "g" },
    { issue: "DEMO-21", document: "plan-md", block: "t-two" },
    { issue: "DEMO-20", document: "spec", block: "r-listed" },
  ]);
});

test("blockPointers ignores attributes not of kind block[], untyped blocks and words that are no canonical reference", () => {
  const markdown = [
    // `run`, `ci_check` and `negative_control` are strings; a requirement declares no attribute.
    ':::check{#c-strings run="dispatch://DEMO-20/spec#b-run" ci_check="dispatch://DEMO-20/spec#b-ci" negative_control="dispatch://DEMO-20/spec#b-nc"}',
    ':::requirement{#r-one serves="dispatch://DEMO-20/spec#b-requirement"}',
    ':::unknown{#u-one serves="dispatch://DEMO-20/spec#b-unknown"}',
    "dispatch://DEMO-20/spec#b-prose in a paragraph",
    // An issue's primary document is `<ISSUE>/spec`, never `artifact/spec`, and a word must be
    // one whole reference.
    ':::check{#c-loose serves="dispatch://DEMO-20/artifact/spec#b-x see:dispatch://DEMO-20/spec#b-y dispatch://DEMO-20/spec#b-z."}',
  ].join("\n");
  expect(blockPointers(markdown)).toEqual([]);
});

test("blockPointers skips fenced code and the front matter, and reads quoted lines", () => {
  const pointer = (block: string) =>
    `:::check{#c-${block} serves="dispatch://DEMO-20/spec#b-${block}"}`;
  const markdown = [
    "---",
    pointer("front-matter"),
    "---",
    "```markdown",
    pointer("backticks"),
    "~~~",
    pointer("still-backticks"),
    "````",
    "~~~",
    pointer("tildes"),
    "~~~",
    "```inline`code",
    pointer("after-inline-code"),
    `> ${pointer("quoted")}`,
    "> ```",
    `> ${pointer("quoted-fence")}`,
    pointer("after-the-quote"),
    "- ```",
    `  ${pointer("listed-fence")}`,
    "  ```",
    pointer("last"),
  ].join("\n");
  expect(blockPointers(markdown).map(({ block }) => block)).toEqual([
    "after-inline-code",
    "quoted",
    "after-the-quote",
    "last",
  ]);
});
