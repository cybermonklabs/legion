import { afterEach, expect, test } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";

const SCRIPT = resolve(import.meta.dir, "semantic-line-breaks.ts");
const REPO_ROOT = resolve(import.meta.dir, "..");

const scratchDirectories: string[] = [];

afterEach(async () => {
  await Promise.all(
    scratchDirectories.splice(0).map((directory) => rm(directory, { recursive: true, force: true }))
  );
});

async function markdownFile(text: string) {
  const directory = await mkdtemp(join(tmpdir(), "semantic-line-breaks-"));
  scratchDirectories.push(directory);
  const path = join(directory, "doc.md");
  await writeFile(path, text);
  return path;
}

function run(args: string[]) {
  const result = Bun.spawnSync(["bun", SCRIPT, ...args], { cwd: REPO_ROOT });
  return {
    exitCode: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

async function written(text: string) {
  const path = await markdownFile(text);
  const { exitCode, stderr } = run(["--write", path]);
  return { exitCode, stderr, path, text: await readFile(path, "utf8") };
}

test("R1 finds a second sentence that starts with a lowercase identifier", async () => {
  const path = await markdownFile(
    "The sweeper evicts the room. ygo's default evicts it at once.\n"
  );
  const { exitCode, stdout } = run([path]);
  expect(stdout).toContain(`${path}:1: R1:`);
  expect(exitCode).toBe(1);
});

test("a paragraph that starts with inline HTML is checked for R2 like any other", async () => {
  const path = await markdownFile("<span>Ctrl</span> opens the menu.\n- item\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toContain(`${path}:2: R2:`);
  expect(exitCode).toBe(1);
});

test("a paragraph that opens a <kbd> element is verbatim: check reports nothing and --write leaves it", async () => {
  const text = "<kbd>Ctrl</kbd> opens the menu.\n- item\n";
  const path = await markdownFile(text);
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("the end of a list item closes a fence the item left open, so later text is checked", async () => {
  const path = await markdownFile("- item\n\n  ```\n  code\nPara one. Para two.\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toContain(`${path}:5: R1:`);
  expect(exitCode).toBe(1);
});

test("R1 skips sentences in a table row but reports the same sentences in a paragraph", async () => {
  const sentences = "The command ran. The timer stopped.";
  const table = await markdownFile(`| Step | Result |\n| --- | --- |\n| Run | ${sentences} |\n`);
  const paragraph = await markdownFile(`${sentences}\n`);
  const result = run([paragraph, table]);
  expect(result.exitCode).toBe(1);
  expect(result.stderr).toBe("");
  expect(result.stdout).toBe(`${paragraph}:1: R1: ${sentences}\n`);
});

test("--write reads a table written without leading pipes as a table, which it does not re-lay out", async () => {
  const text =
    "Parts, in order:\n\nPart | Content\n--- | ---\n`Summary` | The change in the reader's terms\n`Problem` | What goes wrong. For whom\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.stderr).toBe("");
  expect(result.exitCode).toBe(0);
});

test("--write does not join a paragraph's last line into the header row of a table below it", async () => {
  const text = "Intro one. Intro two\nhead a | head b\n--- | ---\n1 | 2\n";
  const result = await written(text);
  expect(result.text).toBe("Intro one.\nIntro two\nhead a | head b\n--- | ---\n1 | 2\n");
  expect(result.exitCode).toBe(0);
});

test("--write keeps a link reference definition's title on its own line", async () => {
  const text = '[a]: /url\n"Title one. Two"\nSee [a] here.\n';
  const result = await written(text);
  expect(result.text).toBe(text);
});

test("--write leaves the inside of a <pre> block as it is, blank lines included", async () => {
  const text = "<pre>\nline\n\nA. B\n</pre>\n";
  const result = await written(text);
  expect(result.text).toBe(text);
});

test("--write leaves a fenced block as it is when a fence line inside it is indented four spaces", async () => {
  const text = "```yaml\na: 1\n    ```\nb: x. Next one\nc: y\n```\n";
  const result = await written(text);
  expect(result.text).toBe(text);
});

test("--write leaves a code block indented with a tab as it is", async () => {
  const text = "Para.\n\n\tcode line one\n\tcode. Two\n";
  const result = await written(text);
  expect(result.text).toBe(text);
});

test("R2 finds a list item that opens with a fence and has no blank line before it", async () => {
  const path = await markdownFile("Steps:\n- ```sh\n  make\n  ```\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toContain(`${path}:2: R2:`);
  expect(exitCode).toBe(1);
});

test("an ordered marker whose number is not 1 does not interrupt a paragraph, so R2 does not apply", async () => {
  const path = await markdownFile("The release line is\n2. That is the build number.\n");
  const { stdout } = run([path]);
  expect(stdout).not.toContain("R2");
});

function sentenceLines(count: number, indent: string, word: string) {
  return Array.from({ length: count }, (_, n) => `${indent}${word} ${n + 1}.\n`).join("");
}

test("R3 does not count a nested list toward its parent: a short parent passes", async () => {
  const nested = Array.from({ length: 30 }, (_, n) => `  - Nested item ${n + 1}.\n`).join("\n");
  const path = await markdownFile(`- Parent item.\n\n${nested}`);
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
});

test("R3 does not count the blank lines R2 requires between nested items toward their parent", async () => {
  const nested = Array.from({ length: 50 }, (_, n) => `  - Child ${n + 1}.\n`).join("\n");
  const path = await markdownFile(`- Parent item.\n\n${nested}`);
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
});

test("R3 reports a nested item longer than one screen at the nested item, not its parent", async () => {
  const path = await markdownFile(
    `- Parent item.\n\n  - Nested item.\n${sentenceLines(55, "    ", "Line")}`
  );
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe(`${path}:3: R3: 56 screen rows: - Nested item.\n`);
  expect(exitCode).toBe(1);
});

test("R3 counts a parent's paragraph after its nested list toward the parent", async () => {
  const path = await markdownFile(
    `- Parent item.\n\n  - Nested item.\n\n${sentenceLines(50, "  ", "Continuation")}`
  );
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe(`${path}:1: R3: 52 screen rows: - Parent item.\n`);
  expect(exitCode).toBe(1);
});

test("R3 gives a nested item the same verdict whether a sibling follows it or nothing does", async () => {
  const parent = (extra: number, after: string) =>
    `- Parent item.\n\n  - Nested item.\n${sentenceLines(extra, "    ", "Line")}\n${after}`;
  for (const after of ["", "  - Sibling item.\n"]) {
    const fits = run([await markdownFile(parent(49, after))]);
    expect(fits.stdout).toBe("");
    expect(fits.exitCode).toBe(0);
    const path = await markdownFile(parent(50, after));
    const long = run([path]);
    expect(long.stdout).toBe(`${path}:3: R3: 51 screen rows: - Nested item.\n`);
    expect(long.exitCode).toBe(1);
  }
});

for (const [shape, text] of [
  [
    "a sentence over 160 characters with a colon in it",
    "No broker-issued token holds the OAuth scope `approve`, whatever its project scope: one acting for its person holds `person` alone, and every other holds none (`brokerTokenActor`).\n",
  ],
  [
    "a list item whose sentence breaks after a comma",
    "- A pass reads every repository it covers (`cireconcile.covered`): each project's default repository,\n  and each one an issue names as its own `repo`.\n",
  ],
  [
    "a sentence that breaks after a clause, in a paragraph of two",
    "The other mounts outside the table read no broker token,\nand they take no broker token at all.\nA read-only token names a service and no person too.\n",
  ],
] as const) {
  test(`--write leaves a file the check accepts as it is: ${shape}`, async () => {
    const path = await markdownFile(text);
    const checked = run([path]);
    expect(checked.stdout).toBe("");
    expect(checked.exitCode).toBe(0);
    const result = await written(text);
    expect(result.text).toBe(text);
    expect(result.exitCode).toBe(0);
  });
}

test("--write re-lays out only the paragraph with a fault, in a file that also holds one the check accepts", async () => {
  const text = "A sentence,\nbroken after its clause.\n\nOne. Two.\n";
  const result = await written(text);
  expect(result.text).toBe("A sentence,\nbroken after its clause.\n\nOne.\nTwo.\n");
  expect(result.exitCode).toBe(0);
});

test("--write refuses, naming the item, a re-layout that would take a list item past 50 screen rows", async () => {
  const text = `Intro one. Intro two.\n\n- An attempt notes failures of two kinds. Both are listed here whole.\n${sentenceLines(49, "  ", "Line")}`;
  const result = await written(text);
  expect(result.stderr).toBe(
    `${result.path}: refusing to write: line 3 would fail R3: 51 screen rows: - An attempt notes failures of two kinds.\n`
  );
  expect(result.exitCode).toBe(2);
  expect(result.text).toBe(text);
});

test("--write refuses, naming the line, a finding it cannot fix: two sentences in a heading", async () => {
  const text = "One. Two.\n\n# Setup. Then run it\n";
  const result = await written(text);
  expect(result.stderr).toBe(
    `${result.path}: refusing to write: line 3 would fail R1: # Setup. Then run it\n`
  );
  expect(result.exitCode).toBe(2);
  expect(result.text).toBe(text);
});

test("--write names every fault it cannot fix, each at its own line", async () => {
  const text = "# One. Two\n\nA. B.\n\n# Three. Four\n";
  const result = await written(text);
  expect(result.stderr).toBe(
    `${result.path}: refusing to write: line 1 would fail R1: # One. Two\n` +
      `${result.path}: refusing to write: line 5 would fail R1: # Three. Four\n`
  );
  expect(result.exitCode).toBe(2);
  expect(result.text).toBe(text);
});

test("--write writes the files it can after one it refuses, and exits 2", async () => {
  const refused = await markdownFile("# One. Two\n");
  const fixed = await markdownFile("One. Two.\n");
  const { exitCode, stderr } = run(["--write", refused, fixed]);
  expect(stderr).toBe(`${refused}: refusing to write: line 1 would fail R1: # One. Two\n`);
  expect(exitCode).toBe(2);
  expect(await readFile(refused, "utf8")).toBe("# One. Two\n");
  expect(await readFile(fixed, "utf8")).toBe("One.\nTwo.\n");
});

test("a path that cannot be read is named, and the files after it are still checked and written", async () => {
  const first = await markdownFile("One. Two.\n");
  const missing = join(dirname(first), "no-such-guide.md");
  const last = await markdownFile("Three. Four.\n");
  const checked = run([first, missing, last]);
  expect(checked.stdout).toBe(`${first}:1: R1: One. Two.\n${last}:1: R1: Three. Four.\n`);
  expect(checked.stderr).toContain(`${missing}: `);
  expect(checked.exitCode).toBe(2);
  const { exitCode, stderr } = run(["--write", first, missing, last]);
  expect(stderr).toContain(`${missing}: `);
  expect(exitCode).toBe(2);
  expect(await readFile(first, "utf8")).toBe("One.\nTwo.\n");
  expect(await readFile(last, "utf8")).toBe("Three.\nFour.\n");
});

for (const [shape, opening, message] of [
  ["a paragraph", "First.", "A sentence. [see lots more words around here."],
  ["a list item", "- First.", "A sentence. [see lots more words around here."],
  ["one output line", "Intro", "Intro A sentence. [see lots more words around here."],
  [
    "a wrapped clause",
    `Intro ${"word ".repeat(40)}:`,
    "A sentence. [see lots more words around here.",
  ],
] as const) {
  test(`--write locates a remaining R1 on its source line after joining ${shape}`, async () => {
    const text = `${opening}\nA sentence. [see lots more words around here. Next [a]: b`;
    const result = await written(text);
    expect(result.stderr).toBe(
      `${result.path}: refusing to write: line 2 would fail R1: ${message}\n`
    );
    expect(result.exitCode).toBe(2);
    expect(result.text).toBe(text);
  });
}

test("the check accepts what --write writes, where it re-lays out a list item near 50 screen rows", async () => {
  const text = `- An attempt notes failures. Both are listed\n  here whole.\n${sentenceLines(48, "  ", "Line")}`;
  const result = await written(text);
  expect(result.text).toBe(
    `- An attempt notes failures.\n  Both are listed here whole.\n${sentenceLines(48, "  ", "Line")}`
  );
  expect(result.exitCode).toBe(0);
  const path = await markdownFile(result.text);
  const checked = run([path]);
  expect(checked.stdout).toBe("");
  expect(checked.exitCode).toBe(0);
});

test("--write does not join a 01. item into the paragraph above it: 01. starts at 1, so it interrupts", async () => {
  const result = await written("A paragraph line. More of it\n01. An item.\n");
  expect(result.text.split("\n")).toContain("01. An item.");
  expect(result.text.split("\n")).toContain("More of it");
});

test("--write keeps a footnote definition that interrupts a paragraph on its own line", async () => {
  const result = await written("Text[^n] here. More,\nmore text\n[^n]: The note.\n");
  expect(result.text.split("\n")).toContain("[^n]: The note.");
  expect(result.text.split("\n")).toContain("More, more text");
});

test("--write keeps a hard line break and the line after it apart", async () => {
  const result = await written("One. Two  \nThree.\n");
  expect(result.text).toBe("One.\nTwo  \nThree.\n");
  expect(result.exitCode).toBe(0);
});

test("--write keeps the content of an empty list item's next line inside that item", async () => {
  const text = "Next.\n\n-\n  1.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
});

test("--write leaves an HTML block opened by a custom element named script-something as it is", async () => {
  const text = "Intro.\n\n<script-runner>\nfoo. Bar\nbaz\n";
  const result = await written(text);
  expect(result.text).toBe(text);
});

test("R1 does not end a sentence at the abbreviation incl.", async () => {
  const path = await markdownFile("Every phase worker (incl. sub-architect) resumes.\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
});

test("R1 finds a second sentence that opens with a parenthesis", async () => {
  const path = await markdownFile(
    "The model turns fail, loudly, which is right for a proof. (A call's parent is a helper.)\n"
  );
  const { exitCode, stdout } = run([path]);
  expect(stdout).toContain(`${path}:1: R1:`);
  expect(exitCode).toBe(1);
});

test("--write cuts before a second sentence that opens with a parenthesis", async () => {
  const result = await written(
    "The model turns fail, loudly, which is right for a proof. (A call's parent is a helper.)\n"
  );
  expect(result.text).toBe(
    "The model turns fail, loudly, which is right for a proof.\n(A call's parent is a helper.)\n"
  );
  expect(result.exitCode).toBe(0);
});

test("R1 reads a parenthesis that opens with a backtick after a sentence end as a sentence start", async () => {
  const path = await markdownFile("The gate runs first. (`make check` runs it.)\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toContain(`${path}:1: R1:`);
  expect(exitCode).toBe(1);
});

test("R1 reads no sentence start at a parenthesis in the middle of a sentence", async () => {
  const path = await markdownFile("Run the tests, see (Foo) for why, and then merge.\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
});

test("R1 reads no sentence start at a parenthesis after an abbreviation", async () => {
  const text = "Name a limit, e.g. (Memory) or (CPU), for each pod.\n";
  const path = await markdownFile(text);
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
  expect((await written(text)).text).toBe(text);
});

test("R1 reads no sentence start at a parenthesis that opens with a lowercase word", async () => {
  const path = await markdownFile("The pod restarts. (or not, if it is pinned.)\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
});

test("--write refuses, writing nothing, a re-layout that would change how the file renders", async () => {
  const text = "- a\n  - -\n";
  const path = await markdownFile(text);
  const result = Bun.spawnSync(["bun", SCRIPT, "--write", path], { cwd: REPO_ROOT });
  expect(result.stderr.toString()).toContain(`${path}: refusing to write: the block at line 1`);
  expect(result.exitCode).toBe(2);
  expect(await readFile(path, "utf8")).toBe(text);
});

test("--write names the faults left in a file whose re-layout it refuses for its rendering", async () => {
  const text = "- a\n  - -\n\n# One. Two\n";
  const result = await written(text);
  expect(result.stderr).toBe(
    `${result.path}: refusing to write: the block at line 1 would render differently (a list became a list)\n` +
      `${result.path}: refusing to write: line 4 would fail R1: # One. Two\n`
  );
  expect(result.exitCode).toBe(2);
  expect(result.text).toBe(text);
});

test("--write leaves YAML front matter as it is", async () => {
  const text = "---\nname: example\ndescription: Bar. Baz\n---\n\n# Title\n";
  const result = await written(text);
  expect(result.text).toBe(text);
});

test("--write does not join a task marker with the text on the next line", async () => {
  const result = await written("- [x]\n  done. Next one\n");
  expect(result.text).toBe("- [x]\n  done.\n  Next one\n");
});

test("--write keeps the spaces of a code span that a line break follows", async () => {
  const result = await written("Run `foo   bar \nbaz` now. Then stop.\n");
  expect(result.text).toBe("Run `foo   bar \nbaz` now.\nThen stop.\n");
});

test("--write keeps the line break inside inline <pre> HTML", async () => {
  const text = "Output follows <pre>line one. Line two\nline three</pre> in the doc.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write keeps the line break inside inline <code> HTML, which GitHub shows", async () => {
  const text = "Type <code>a\nb</code> now. Then go.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write does not cut inside an inline HTML attribute value that holds a >", async () => {
  const result = await written(
    'Hover <abbr title="a>b. Second line of the tip">here</abbr> to see it. Then go.\n'
  );
  expect(result.text).toBe(
    'Hover <abbr title="a>b. Second line of the tip">here</abbr> to see it.\nThen go.\n'
  );
  expect(result.exitCode).toBe(0);
});

test("--write does not join the lines of an inline HTML attribute value that holds a >", async () => {
  const result = await written('Hover <abbr title="x>y\nz">here</abbr> now. Then go.\n');
  expect(result.text).toBe('Hover <abbr title="x>y\nz">here</abbr> now.\nThen go.\n');
  expect(result.exitCode).toBe(0);
});

test("a multi-line setext heading underlined with = is not checked for R1 or re-laid out", async () => {
  const text = "Setup. Then run\nthe tool\n===\n";
  const path = await markdownFile(text);
  const checked = run([path]);
  expect(checked.stdout).toBe("");
  expect(checked.exitCode).toBe(0);
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("a setext heading underlined with - is left as it is, while a rule after a blank line is not one", async () => {
  const text = "Setup. Then run\nthe tool\n---\n\nOne. Two\n\n---\n";
  const path = await markdownFile(text);
  const checked = run([path]);
  expect(checked.stdout).toBe(`${path}:5: R1: One. Two\n`);
  expect(checked.exitCode).toBe(1);
  const result = await written(text);
  expect(result.text).toBe("Setup. Then run\nthe tool\n---\n\nOne.\nTwo\n\n---\n");
  expect(result.exitCode).toBe(0);
});

test("front matter whose opener has trailing spaces is front matter to check and --write", async () => {
  const text = "--- \ntitle: One. Two\ntags: x\n---\n\nBody. More.\n";
  const path = await markdownFile(text);
  const checked = run([path]);
  expect(checked.stdout).toBe(`${path}:6: R1: Body. More.\n`);
  expect(checked.exitCode).toBe(1);
  const result = await written(text);
  expect(result.text).toBe("--- \ntitle: One. Two\ntags: x\n---\n\nBody.\nMore.\n");
  expect(result.exitCode).toBe(0);
});

test("front matter closed by ... is front matter to check and --write", async () => {
  const text = "---\ntitle: One. Two\ndescription: x\n...\n\nBody. More.\n";
  const path = await markdownFile(text);
  const checked = run([path]);
  expect(checked.stdout).toBe(`${path}:6: R1: Body. More.\n`);
  expect(checked.exitCode).toBe(1);
  const result = await written(text);
  expect(result.text).toBe("---\ntitle: One. Two\ndescription: x\n...\n\nBody.\nMore.\n");
  expect(result.exitCode).toBe(0);
});

test("a second --write changes nothing when a paragraph holds a tag alone on its line", async () => {
  const once = await written("Intro line. More:\n<tag>\nvalue\n</tag>\nMore text here.\n");
  expect(once.text).toBe("Intro line.\nMore:\n<tag>\nvalue\n</tag>\nMore text here.\n");
  expect(once.exitCode).toBe(0);
  const twice = await written(once.text);
  expect(twice.text).toBe(once.text);
});

test("--write refuses a join inside a code span that it misreads as a link destination", async () => {
  const text = "See [a](b `c d) e \nf` g. Then more.\n";
  const result = await written(text);
  expect(result.stderr).toContain(`${result.path}: refusing to write: the block at line 1`);
  expect(result.exitCode).toBe(2);
  expect(result.text).toBe(text);
});

test("--write reads a < that opens no valid tag as text, so a code span after it stays masked", async () => {
  const result = await written('See <K, V="x > `code" > here \nand` then more. Next one.\n');
  expect(result.text).toBe('See <K, V="x > `code" > here \nand` then more.\nNext one.\n');
  expect(result.exitCode).toBe(0);
});

test("--write reads a < that opens no valid tag as text, so a <code> element after it stays masked", async () => {
  const text = 'See <K, V="x > <code>a" > here \nand</code> then more. Next one.\n';
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("a second --write changes nothing when a paragraph holds a line of only :", async () => {
  const once = await written("Intro one. Intro two\n:\nmore text\n");
  expect(once.text).toBe("Intro one.\nIntro two\n:\nmore text\n");
  expect(once.exitCode).toBe(0);
  const twice = await written(once.text);
  expect(twice.exitCode).toBe(0);
  expect(twice.text).toBe(once.text);
});

test("a second --write changes nothing when a paragraph holds a line of only -=", async () => {
  const once = await written("Intro one. Intro two\n-=\nmore text\n");
  expect(once.text).toBe("Intro one.\nIntro two\n-=\nmore text\n");
  expect(once.exitCode).toBe(0);
  const twice = await written(once.text);
  expect(twice.exitCode).toBe(0);
  expect(twice.text).toBe(once.text);
});

test("a second --write leaves a re-layout the check accepts, though re-laying out its paragraph again would join a line", async () => {
  const once = await written("Intro text\n[see. Next [a]: b\n");
  expect(once.text).toBe("Intro text\n[see.\nNext [a]: b\n");
  expect(once.exitCode).toBe(0);
  const twice = await written(once.text);
  expect(twice.text).toBe(once.text);
  expect(twice.exitCode).toBe(0);
});

test("--write leaves a <pre> element on a blockquote's lazy line as it is", async () => {
  const text = "> Quote <pre>\nline one. Line two\nline three</pre>\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write leaves a <pre> element in a footnote definition's text as it is", async () => {
  const text = "[^1]: Run <pre>\nline one. Line two\nline three</pre>\n\nText[^1].\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write leaves a <code> element that runs past an escaped close tag as it is", async () => {
  const text = "Use <code>a \\</code> b\nc</code> here. Then go.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write leaves a paragraph byte for byte when a nested <pre> closes before the outer one", async () => {
  const text = "Use <pre>a <pre>b</pre> c. Then more text\nd</pre> here.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write leaves a paragraph byte for byte when a nested <code> closes before the outer one", async () => {
  const text = "Use <code>a <code>b</code> c\nd</code> here. Then go.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write leaves the lines after a <pre> opened inside emphasis byte for byte", async () => {
  const text = "> Quote *x <pre>y*\nline one. Line two\nline three</pre>\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write leaves every block after an unclosed <pre> byte for byte, to the end of the file", async () => {
  const text = "Use <pre>x\n\nNext b. Then c\nd.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("--write leaves the block after the one that closes a <pre> as it is: close tags are not read", async () => {
  const text = "Use <pre>a\nb</pre> here.\n\nNext one. Then two.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("a <code> named inside a code span opens no element, so later blocks are still checked", async () => {
  const path = await markdownFile("Use `<code>` for code.\n\nLater one. Later two.\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toContain(`${path}:3: R1:`);
  expect(exitCode).toBe(1);
});

test("a <code> named inside a code span opens no element, so --write re-lays out later blocks", async () => {
  const result = await written("Use `<code>` for code.\n\nLater one. Later two.\n");
  expect(result.text).toBe("Use `<code>` for code.\n\nLater one.\nLater two.\n");
});

test("a </pre> inside an HTML comment closes no <pre>, so the next paragraph stays as it is", async () => {
  const text = "<pre>\n<!-- </pre> -->\n\nThis one starts on one line. It ends\non the next.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("a </pre> inside an attribute value closes no <pre>, so the next paragraph stays as it is", async () => {
  const text =
    'Intro <pre> then <span title="</pre>">x</span>\n\nThis one starts on one line. It ends\non the next.\n';
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("an inner </pre> keeps the outer <pre> open into later paragraphs", async () => {
  const text = "Use <pre>a <pre>b</pre>\n\nNext x. Then y.\n\nz</pre>\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

test("a <pre> in backticks inside an HTML block counts, so --write leaves the next block as it is", async () => {
  const text = "<span>\n`<pre>`\n</span>\n\nNext x. Then y.\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
});

for (const [shape, text] of [
  ["inside a processing instruction", "Use <?a > <pre> ?> b\n\nNext x. Then y.\n"],
  ["inside CDATA", "Use <![CDATA[ > <pre> ]]> b\n\nNext x. Then y.\n"],
  ["after a comment's --!>", "Use <!-- x --!> <pre> --> b\n\nNext x. Then y.\n"],
  ["in a tag with no space between attributes", '<span>\nx <pre class="a"b>\n\nNext x. Then y.\n'],
  ["in a tag with a quote in an unquoted value", '<span>\nx <pre a=b"c>\n\nNext x. Then y.\n'],
  ["before a malformed comment", "<pre>\n<!-x </pre>\n\nNext x. Then y.\n"],
  ["before an unclosed processing instruction", "<pre>\n<?x </pre>\n\nNext x. Then y.\n"],
  ["before an unclosed tag", "<pre>\n<span a=1 </pre>\n\nNext x. Then y.\n"],
] as const) {
  test(`--write leaves the rest of the file as it is after a <pre> ${shape}`, async () => {
    const result = await written(text);
    expect(result.text).toBe(text);
    expect(result.exitCode).toBe(0);
  });
}

test("the guard refuses a re-layout after a <pre> only micromark reads, in a blockquote", async () => {
  const text = '> <pre a=b"c>\n\nNext x. Then y.\n';
  const path = await markdownFile(text);
  const result = Bun.spawnSync(["bun", SCRIPT, "--write", path], { cwd: REPO_ROOT });
  expect(result.stderr.toString()).toContain(`${path}: refusing to write: the block at line 3`);
  expect(result.exitCode).toBe(2);
  expect(await readFile(path, "utf8")).toBe(text);
});

for (const [text, expected] of [
  [
    'Some words here. More words\n<source "x"> *a* more words.\n',
    'Some words here.\nMore words\n<source "x"> *a* more words.\n',
  ],
  [
    'Intro words. More words\n<source "x"> <code "y">alpha\nbeta gamma</code> tail.\n',
    'Intro words.\nMore words\n<source "x"> <code "y">alpha\nbeta gamma</code> tail.\n',
  ],
] as const) {
  test(`--write leaves a line that starts with <source as it is: ${JSON.stringify(text)}`, async () => {
    const result = await written(text);
    expect(result.text).toBe(expected);
    expect(result.exitCode).toBe(0);
  });
}

for (const name of ["pre", "code", "tt", "kbd", "samp", "textarea", "script", "style"]) {
  for (const spelled of [name.toUpperCase(), name.charAt(0).toUpperCase() + name.slice(1)]) {
    test(`<${spelled}> opens a verbatim element`, async () => {
      const text = `Use <${spelled}>one. Two\nthree</${spelled}> here.\n`;
      const result = await written(text);
      expect(result.text).toBe(text);
      expect(result.exitCode).toBe(0);
    });
  }
}

for (const name of ["prefix", "codex"]) {
  test(`<${name}> is no verbatim element, so --write re-lays out its paragraph`, async () => {
    const result = await written(`Use <${name}>one. Two\nthree</${name}> here.\n`);
    expect(result.text).toBe(`Use <${name}>one.\nTwo three</${name}> here.\n`);
    expect(result.exitCode).toBe(0);
  });
}

for (const [what, text] of [
  ["a form feed after <source", "Some words. More words.\n<source\fsrc=x> more words.\n"],
  ["a carriage return with no line feed", "Some words. More words.\n<source\rmore words.\n"],
  ["a vertical tab", "Some words. More words.\n<source\vsrc=x> more words.\n"],
  ["CRLF line endings", "Some words. More words.\nSome text. More text\r\nhere.\r\n"],
] as const) {
  test(`--write refuses a file that holds ${what}`, async () => {
    const path = await markdownFile(text);
    const result = Bun.spawnSync(["bun", SCRIPT, "--write", path], { cwd: REPO_ROOT });
    expect(result.stderr.toString()).toContain(`${path}: refusing to write: line 2 holds`);
    expect(result.exitCode).toBe(2);
    expect(await readFile(path, "utf8")).toBe(text);
  });
}

test("check mode reads <source followed by a form feed as an HTML block start", async () => {
  const path = await markdownFile("Some words here. More words\n<source\fsrc=x> one. Two.\n");
  const { stdout } = run([path]);
  expect(stdout).not.toContain(`${path}:2:`);
});

test("--write refuses a file that is not valid UTF-8, leaving its bytes as they are", async () => {
  const path = await markdownFile("");
  const bytes = Buffer.concat([
    Buffer.from("Some words. More words.\nCaf"),
    Buffer.from([0xe9]),
    Buffer.from(" words here. More words follow.\n"),
  ]);
  await writeFile(path, bytes);
  const result = Bun.spawnSync(["bun", SCRIPT, "--write", path], { cwd: REPO_ROOT });
  expect(result.stderr.toString()).toContain(
    `${path}: refusing to write: the file is not valid UTF-8`
  );
  expect(result.exitCode).toBe(2);
  expect(Buffer.compare(await readFile(path), bytes)).toBe(0);
});

test("--write keeps a byte order mark", async () => {
  const result = await written("\uFEFFSome words. More words.\n");
  expect(result.text).toBe("\uFEFFSome words.\nMore words.\n");
  expect(result.exitCode).toBe(0);
});

function verbatimWarning(path: string, line: number, tag: string) {
  return `${path}:${line}: warning: ${tag} opens a verbatim element; from this block to the end of the file, R1 and R2 are not checked and --write changes nothing\n`;
}

test("check warns at the verbatim tag's own line in a multi-line paragraph and keeps exit 0", async () => {
  const path = await markdownFile("A first line\nsecond line\nthird line has <PRE>x</PRE> here.\n");
  const { exitCode, stdout, stderr } = run([path]);
  expect(stdout).toBe("");
  expect(stderr).toBe(verbatimWarning(path, 3, "<pre>"));
  expect(exitCode).toBe(0);
});

test("check warns about a verbatim tag after a finding and keeps exit 1", async () => {
  const path = await markdownFile(
    "One sentence. Two sentences.\n\nIntro line\nwith <code>x</code>.\n"
  );
  const { exitCode, stdout, stderr } = run([path]);
  expect(stdout).toContain(`${path}:1: R1:`);
  expect(stderr).toBe(verbatimWarning(path, 4, "<code>"));
  expect(exitCode).toBe(1);
});

test("--write warns on a file it changes and on a file it leaves unchanged", async () => {
  const changed = await markdownFile("One sentence. Two sentences.\n\n<kbd>Ctrl</kbd> opens it.\n");
  const unchanged = await markdownFile("One sentence.\n\n<kbd>Ctrl</kbd> opens it.\n");
  const { exitCode, stderr } = run(["--write", changed, unchanged]);
  expect(stderr).toBe(
    verbatimWarning(changed, 3, "<kbd>") + verbatimWarning(unchanged, 3, "<kbd>")
  );
  expect(exitCode).toBe(0);
  expect(await readFile(changed, "utf8")).toBe(
    "One sentence.\nTwo sentences.\n\n<kbd>Ctrl</kbd> opens it.\n"
  );
});

test("a <code> in a code span or a fenced block warns nothing", async () => {
  const span = await markdownFile("Write `<code>` here.\n");
  const fenced = await markdownFile("```html\n<code>x</code>\n```\n");
  for (const args of [
    [span, fenced],
    ["--write", span, fenced],
  ]) {
    const { exitCode, stderr } = run(args);
    expect(stderr).toBe("");
    expect(exitCode).toBe(0);
  }
});

test("no rule reads a leading byte order mark as part of line 1", async () => {
  const text = "\uFEFF<source src=x> Some words.\n- one. two\n- three\n";
  const result = await written(text);
  expect(result.text).toBe(text);
  expect(result.exitCode).toBe(0);
  const path = await markdownFile("\uFEFF```\nOne. Two.\n```\n");
  const { exitCode, stdout } = run([path]);
  expect(stdout).toBe("");
  expect(exitCode).toBe(0);
});

test("--write refuses a file that starts with two byte order marks, leaving it as it is", async () => {
  const text = "\uFEFF\uFEFF| a | b |\n|---|---|\n| 1 | 2 |\n2. item\n";
  const path = await markdownFile(text);
  const result = Bun.spawnSync(["bun", SCRIPT, "--write", path], { cwd: REPO_ROOT });
  expect(result.stderr.toString()).toContain(`${path}: refusing to write: line 1 holds`);
  expect(result.exitCode).toBe(2);
  expect(await readFile(path, "utf8")).toBe(text);
});

test("--write adds no byte order mark to a file whose first character shares its first byte", async () => {
  const result = await written("\uFF01Some words. More words.\n");
  expect(result.text).toBe("\uFF01Some words.\nMore words.\n");
  expect(result.exitCode).toBe(0);
});

const PIPE_BUFFER = 64 * 1024;
const SLOW_READER = `{ dd bs=1 count=${PIPE_BUFFER} 2>/dev/null; cat; }`;
const FIRST_LINE_READER = "head -n 1";
// Each pipe row is one process run. Its guard is at least twice the slowest reading:
// 2.9 s, with twelve copies of these rows running at once on a 16-CPU pod.
const PIPE_ROW_GUARD_MS = 10_000;

function throughPipe(stream: "stdout" | "stderr", reader: string, args: string[]) {
  const swap = stream === "stdout" ? "" : "3>&1 1>&2 2>&3 ";
  const pipeline = `bun "$@" ${swap}| ${reader}; exit "\${PIPESTATUS[0]}"`;
  const result = Bun.spawnSync(["bash", "-c", pipeline, "bash", SCRIPT, ...args], {
    cwd: REPO_ROOT,
  });
  return {
    exitCode: result.exitCode,
    piped: result.stdout.toString(),
    other: result.stderr.toString(),
  };
}

async function twoSentenceLines(count: number) {
  const lines = Array.from(
    { length: count },
    (_, n) => `Sentence ${n + 1} opens here. Sentence ${n + 1} closes here.`
  );
  const path = await markdownFile(lines.map((line) => `${line}\n`).join("\n"));
  return { path, findings: lines.map((line, n) => `${path}:${2 * n + 1}: R1: ${line}\n`) };
}

async function twoSentenceHeadings(count: number) {
  const headings = Array.from(
    { length: count },
    (_, n) => `# Heading ${n + 1} opens. Heading ${n + 1} closes`
  );
  const text = headings.map((heading) => `${heading}\n`).join("\n");
  const path = await markdownFile(text);
  const refusals = headings.map(
    (heading, n) => `${path}: refusing to write: line ${2 * n + 1} would fail R1: ${heading}\n`
  );
  return { path, text, refusals };
}

test("check prints every finding to a pipe whose reader takes its first 64 KiB one byte at a time, and exits 1", async () => {
  const { path, findings } = await twoSentenceLines(3000);
  const expected = findings.join("");
  expect(expected.length).toBeGreaterThan(4 * PIPE_BUFFER);
  const { exitCode, piped, other } = throughPipe("stdout", SLOW_READER, [path]);
  expect(other).toBe("");
  expect(piped.length).toBe(expected.length);
  expect(piped).toBe(expected);
  expect(exitCode).toBe(1);
}, PIPE_ROW_GUARD_MS);

test("--write names every refusal to a pipe whose reader takes its first 64 KiB one byte at a time, and exits 2", async () => {
  const { path, text, refusals } = await twoSentenceHeadings(3000);
  const expected = refusals.join("");
  expect(expected.length).toBeGreaterThan(4 * PIPE_BUFFER);
  const { exitCode, piped, other } = throughPipe("stderr", SLOW_READER, ["--write", path]);
  expect(other).toBe("");
  expect(piped.length).toBe(expected.length);
  expect(piped).toBe(expected);
  expect(exitCode).toBe(2);
  expect(await readFile(path, "utf8")).toBe(text);
}, PIPE_ROW_GUARD_MS);

test("check exits 2 for an unreadable file when the reader of its findings stops after one line", async () => {
  const { path, findings } = await twoSentenceLines(3000);
  const missing = join(dirname(path), "no-such-guide.md");
  const { exitCode, piped, other } = throughPipe("stdout", FIRST_LINE_READER, [missing, path]);
  expect(piped).toBe(findings[0] ?? "");
  expect(other).toStartWith(`${missing}: `);
  expect(other.trimEnd().split("\n")).toHaveLength(1);
  expect(exitCode).toBe(2);
}, PIPE_ROW_GUARD_MS);

test("--write exits 2 when the reader of its refusals stops after one line", async () => {
  const { path, text, refusals } = await twoSentenceHeadings(3000);
  const { exitCode, piped, other } = throughPipe("stderr", FIRST_LINE_READER, ["--write", path]);
  expect(piped).toBe(refusals[0] ?? "");
  expect(other).toBe("");
  expect(exitCode).toBe(2);
  expect(await readFile(path, "utf8")).toBe(text);
}, PIPE_ROW_GUARD_MS);

for (const [shape, args] of [
  ["no argument", () => []],
  ["--write and no file", () => ["--write"]],
  ["a file and an option", (path: string) => [path, "--check"]],
  ["--write, a file and an option", (path: string) => ["--write", path, "--check"]],
] as const) {
  test(`${shape} prints the usage, checks and writes nothing, and exits 2`, async () => {
    const text = "One sentence. Two sentences.\n";
    const path = await markdownFile(text);
    const { exitCode, stdout, stderr } = run(args(path));
    expect(stderr).toStartWith("usage: ");
    expect(stdout).toBe("");
    expect(exitCode).toBe(2);
    expect(await readFile(path, "utf8")).toBe(text);
  });
}
