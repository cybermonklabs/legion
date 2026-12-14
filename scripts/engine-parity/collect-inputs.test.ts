import { expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { slashInputs } from "./slash-inputs.ts";

test("the tests set unions head and base files, including removed engine answers", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-inputs-test."));
  try {
    const head = join(scratch, "head");
    const base = join(scratch, "base");
    const out = join(scratch, "out");
    for (const directory of [head, base, out]) mkdirSync(directory);
    writeFileSync(join(head, "test.go"), 'package test\nvar cases = []string{"shared", "new"}\n');
    writeFileSync(join(base, "test.go"), 'package test\nvar cases = []string{"shared", "old"}\n');
    const tree = {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: "tree" }] }],
    };
    writeFileSync(
      join(base, "engine-answers.json"),
      JSON.stringify([
        { kind: "markdown", input: "retired Markdown input", output: {} },
        { kind: "serialize", input: JSON.stringify(tree), output: "retired output" },
      ])
    );
    const patterns = join(scratch, "sources.txt");
    writeFileSync(patterns, "test.go\nengine-answers.json\n");
    const command = Bun.spawnSync(
      [
        "bun",
        join(import.meta.dir, "collect-inputs.ts"),
        "--root",
        head,
        "--base-root",
        base,
        "--out",
        out,
        "--sets",
        "tests",
        "--test-sources",
        patterns,
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(command.exitCode).toBe(0);
    const inputs = readFileSync(join(out, "tests.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { id: string; md?: string });
    const texts = inputs.map((input) => input.md);
    expect(texts.filter((text) => text === "shared")).toHaveLength(1);
    for (const text of ["new", "old", "retired Markdown input", JSON.stringify(tree)]) {
      expect(texts).toContain(text);
    }
    expect(inputs.find((input) => input.md === "old")?.id).toContain("#base");
    expect(new Set(inputs.map((input) => input.id)).size).toBe(inputs.length);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

test("a JSON test source is read value by value, and one that is not JSON fails naming its path", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-inputs-test."));
  try {
    const head = join(scratch, "head");
    const base = join(scratch, "base");
    const out = join(scratch, "out");
    for (const directory of [head, base, out]) mkdirSync(directory);
    // `gh api --paginate` writes one JSON value per page into one file, which Go's json.Decoder reads.
    writeFileSync(join(base, "runs.json"), '{"title":"first page"}\n{"title":"second {page]"}\n');
    const patterns = join(scratch, "sources.txt");
    writeFileSync(patterns, "*.json\n");
    const collect = () =>
      Bun.spawnSync(
        [
          "bun",
          join(import.meta.dir, "collect-inputs.ts"),
          "--root",
          head,
          "--base-root",
          base,
          "--out",
          out,
          "--sets",
          "tests",
          "--test-sources",
          patterns,
        ],
        { stdout: "pipe", stderr: "pipe" }
      );
    const read = collect();
    expect(read.exitCode).toBe(0);
    const texts = readFileSync(join(out, "tests.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => {
        const input: unknown = JSON.parse(line);
        return input !== null && typeof input === "object" && "md" in input ? input.md : undefined;
      });
    expect(texts).toEqual(["first page", "second {page]"]);

    writeFileSync(join(head, "broken.json"), '{"title":"cut off"');
    const refused = collect();
    expect(refused.exitCode).not.toBe(0);
    expect(refused.stderr.toString()).toContain(join(head, "broken.json"));
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

// The collector reads every inventory of the checkout, about five seconds alone, so the test takes
// more than bun's default five-second timeout.
test("inventories retain every address probe, attention projection and inherited refusal", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-archive-test."));
  try {
    const command = Bun.spawnSync(
      [
        "bun",
        join(import.meta.dir, "collect-inputs.ts"),
        "--root",
        join(import.meta.dir, "../.."),
        "--out",
        scratch,
        "--sets",
        "inventories",
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(command.exitCode).toBe(0);
    const inputs = readFileSync(join(scratch, "inventories.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
    for (const [probe, count] of [
      [16, 89],
      [17, 10],
      [18, 36],
    ]) {
      expect(inputs.filter((row) => row.source === `probe:url-${probe}`)).toHaveLength(count);
    }
    const matrix = inputs.filter((row) => row.source.startsWith("attention:"));
    expect(matrix).toHaveLength(62239);
    expect(new Set(matrix.map((row) => row.id)).size).toBe(62239);
    expect(matrix.some((row) => JSON.stringify(row.tree).includes('"type":"math_inline"'))).toBe(
      false
    );
    expect(matrix.some((row) => row.id.endsWith("named/feff-fdd0-go-regression"))).toBe(true);
    const refused = inputs.filter((row) => row.source === "inherited:projection-read-error");
    const written = inputs.filter(
      (row) => row.source === "inherited:projection-read-error-written"
    );
    expect(refused).toHaveLength(162);
    expect(written).toHaveLength(162);
    expect(refused.some((row) => JSON.stringify(row.tree).includes('"type":"math_inline"'))).toBe(
      false
    );
    expect(
      written.find(
        (row) =>
          row.id ===
          "inherited:projection-read-error-written:nested/footnote/strike:space/whole/quote/adjacent"
      )?.md
    ).toBe("> $x$[^n1]\n\n[^n1]: ~~~~&#x20;\n");
    // Whatever the shared slash file and the reader rows hold, each is an input once, and no other.
    const slash = slashInputs(join(import.meta.dir, "../.."));
    const collected = inputs.filter((row) => row.source.startsWith("probe:html-slash"));
    expect(collected.map((row) => row.id).sort()).toEqual(slash.map((input) => input.id).sort());
    for (const input of slash) {
      const row = collected.find((candidate) => candidate.id === input.id);
      expect("tree" in input ? row?.tree : row?.md).toEqual(
        "tree" in input ? input.tree : input.md
      );
    }
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
}, 60_000);

test("generated inputs run the base generators after the head removes them", () => {
  const scratch = mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "parity-generators-test."));
  try {
    const head = join(scratch, "head");
    const base = join(scratch, "base");
    const out = join(scratch, "out");
    const generators = join(base, "packages/envoy/internal/dispatch/pmdoc/gen");
    mkdirSync(head);
    mkdirSync(out);
    mkdirSync(generators, { recursive: true });
    const names = ["delimiter", "exhaustive", "indented-code", "leaf-marks", "reference", "url"];
    for (const name of names) {
      writeFileSync(
        join(generators, `${name}-corpus.ts`),
        `await Bun.write(process.argv[2], JSON.stringify({id: 1, md: ${JSON.stringify(name)}}) + "\\n");`
      );
    }
    const command = Bun.spawnSync(
      [
        "bun",
        join(import.meta.dir, "collect-inputs.ts"),
        "--root",
        head,
        "--generator-root",
        base,
        "--out",
        out,
        "--sets",
        "generated",
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    expect(command.exitCode).toBe(0);
    const inputs = readFileSync(join(out, "generated.jsonl"), "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line) as { source: string; md: string });
    expect(inputs.map((input) => input.md)).toEqual(names);
    expect(inputs.map((input) => input.source)).toEqual(names.map((name) => `gen:${name}`));
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});
