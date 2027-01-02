import { afterAll, beforeAll, expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
  cpSync,
  mkdirSync,
  mkdtempSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

function built(name: string): string {
  const path = process.env[name];
  if (!path) throw new Error(`${name} is unset: bazel test :differential_rules names the build`);
  return join(process.env.TEST_SRCDIR ?? "/", path);
}

const limit = 30_000;

let scratch: string;
let right: string;
let wrong: string;
let headless: string;
let adds: string;
let base: string;
let heading: string;

beforeAll(() => {
  scratch = mkdtempSync(join(tmpdir(), "differential-rules-"));
  heading = join(scratch, "heading.jsonl");
  writeFileSync(heading, `${JSON.stringify({ id: "heading", md: "## h\n" })}\n`);
  right = built("PMDOC_RULES_EDITOR");
  base = join(scratch, "base");
  mkdirSync(base);
  writeFileSync(join(base, "state"), "base\n");
  copyFileSync(built("PMDOC_RULES_TEST"), join(base, "pmdoc.test"));
  chmodSync(join(base, "pmdoc.test"), 0o755);
  const copied = (name: string, ...replaced: string[]) => {
    const copy = join(scratch, name);
    cpSync(right, copy, { recursive: true, dereference: true });
    chmodSync(join(copy, "gen"), 0o755);
    for (const file of replaced) rmSync(join(copy, "gen", file));
    return copy;
  };
  headless = copied("headless", "writer.js");
  copyFileSync(join(right, "gen", "headless-writer.js"), join(headless, "gen", "writer.js"));
  adds = copied("page-adds-a-letter", "page-writer.js", "writer.js");
  copyFileSync(join(right, "gen", "headless-writer.js"), join(adds, "gen", "writer.js"));
  writeFileSync(
    join(adds, "gen", "page-writer.js"),
    `import { createWriter as whole } from ${JSON.stringify(join(right, "gen", "page-writer.js"))};
export async function createWriter(blockSchema) {
  const write = await whole(blockSchema);
  return async (doc) => (await write(doc)) + "x";
}
`
  );
  wrong = copied("wrong-editor", "editor.js");
  writeFileSync(
    join(wrong, "gen", "editor.js"),
    `import { readFileSync, writeFileSync } from "node:fs";
const args = process.argv.slice(2);
const { exitCode } = Bun.spawnSync([process.execPath, ${JSON.stringify(join(right, "gen", "editor.js"))}, ...args], { stderr: "inherit" });
if (exitCode !== 0) process.exit(exitCode);
const out = args.filter((arg) => !arg.startsWith("--"))[1];
const read = readFileSync(out, "utf8").replaceAll(/"level":[2-6]/g, '"level":1');
writeFileSync(out, read.replaceAll('"blockId":"ask-1"', '"blockId":"ask-2"'));
`
  );
});

afterAll(() => rmSync(scratch, { recursive: true, force: true }));

function compare(name: string, headEditor: string, ...args: string[]) {
  const { exitCode, stdout } = Bun.spawnSync(
    [
      "bash",
      join(import.meta.dir, "differential.sh"),
      "--head-test",
      join(base, "pmdoc.test"),
      "--head-editor",
      headEditor,
      "--only-new-texts",
      "--generated",
      "12",
      "--corpus",
      heading,
      "--out",
      join(scratch, name),
      ...args,
    ],
    { stderr: "inherit" }
  );
  return { exitCode, out: stdout.toString() };
}

function changed(name: string, run: string[], out: string, change: string): string {
  const program = join(scratch, name);
  writeFileSync(
    program,
    `#!/usr/bin/env bun
import { readFileSync, writeFileSync } from "node:fs";
const args = process.argv.slice(2);
const { exitCode } = Bun.spawnSync([...${JSON.stringify(run)}, ...args], { stdio: ["inherit", "inherit", "inherit"] });
if (exitCode !== 0) process.exit(exitCode);
const out = ${out};
const without = (node) => ({ ...node, content: node.content?.filter(({ type, content }) => type !== "paragraph" || !/^\\[x\\]: /.test(content?.[0]?.text ?? "")).map(without) });
const change = ${change};
const rows = readFileSync(out, "utf8").split("\\n").filter(Boolean);
writeFileSync(out, rows.map((row) => JSON.stringify(change(JSON.parse(row))) + "\\n").join(""));
`
  );
  chmodSync(program, 0o755);
  return program;
}

const changedServer = (name: string, change: string) =>
  changed(name, [join(base, "pmdoc.test")], "process.env.PMDOC_DIFF_OUT", change);

const against = (editor: string) => ["--base-build", base, "--base-editor", editor];
const formsAlone = (headTest = join(base, "pmdoc.test")) => [
  ...["--head-test", headTest, "--generated", "400"],
  ...against(right),
];
const shortestNew = /^NEW reading: \d+ texts?, the shortest "(.*)" \(/m;

test(
  "a writer that loses a backslash fails on new texts alone",
  () => {
    const loses = join(scratch, "loses-a-backslash.js");
    writeFileSync(
      loses,
      `import { createWriter as whole } from ${JSON.stringify(join(headless, "gen", "writer.js"))};
export async function createWriter(blockSchema) {
  const write = await whole(blockSchema);
  return (doc) => write(doc).replace("\\\\", "");
}
`
    );
    const { exitCode, out } = compare(
      "backslash",
      headless,
      "--head-writer",
      loses,
      "--generated",
      "60",
      ...against(headless)
    );
    expect(out).toMatch(/^NEW (editor's text|refused for the editor's text): /m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "the page's writer writes a document after one that leaves its page broken",
  async () => {
    const { createWriter } = await import(join(right, "gen", "page-writer.js"));
    const blocks = await Bun.file(join(right, "schema", "blocks.json")).json();
    const write = await createWriter(blocks);
    const rule = { type: "doc", content: [{ type: "hr" }] };
    const words = [{ type: "text", text: "a" }];
    const paragraph = { type: "doc", content: [{ type: "paragraph", content: words }] };
    expect([await write(rule), await write(paragraph)]).toEqual(["***\n", "a\n"]);
  },
  limit
);

test(
  "a change to the page's own editor alone fails",
  () => {
    const { exitCode, out } = compare("page", adds, ...against(headless));
    expect(out).toMatch(/^NEW page's own text: /m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "a fault that the base's editor does not have fails, and its shortest text is printed",
  () => {
    const { exitCode, out } = compare("new", wrong, ...against(right));
    expect(out.match(shortestNew)?.[1]).toMatch(/#|-|=/);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "a fault that the base has too passes, and its text is printed as held",
  () => {
    const { exitCode, out } = compare("held", wrong, ...against(wrong));
    expect(out).toMatch(/^HELD reading: /m);
    expect(out).not.toMatch(/^(NEW|FOUND) /m);
    expect(exitCode).toBe(0);
  },
  limit
);

test(
  "with no base a fault fails only where --fail-on-main asks for it",
  () => {
    const passes = compare("main", wrong, "--no-base");
    expect(passes.out).toMatch(/^FOUND reading: /m);
    expect(passes.exitCode).toBe(0);
    expect(compare("main-fails", wrong, "--no-base", "--fail-on-main").exitCode).toBe(1);
  },
  limit
);

test(
  "a server's reader that drops a link definition that nothing uses fails on new texts alone",
  () => {
    const drops = changedServer(
      "server-drops-a-definition",
      "(row) => ({ ...row, stored: row.stored && without(row.stored) })"
    );
    const { exitCode, out } = compare("server-drops", right, ...formsAlone(drops));
    expect(out).toMatch(/^NEW reading: .*, the shortest ".*\[x\]: \w/m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "a server's writer that writes nested empty bullets as a rule fails on new texts alone",
  () => {
    const rules = changedServer(
      "server-writes-a-rule",
      "(row) => ({ ...row, render: row.render?.replace(/^(.*)- *\\n.* {2}- *$/m, '$1- - -') })"
    );
    const { exitCode, out } = compare("server-rule", right, ...formsAlone(rules));
    expect(out).toMatch(/^NEW server's text: .*, the shortest ".*-\\n.* {2}-\\n/m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "an editor's reader that drops a link definition that nothing uses fails on new texts alone",
  () => {
    const drops = join(scratch, "editor-drops-a-definition");
    cpSync(right, drops, { recursive: true, dereference: true });
    chmodSync(join(drops, "gen"), 0o755);
    rmSync(join(drops, "gen", "editor.js"));
    const program = changed(
      "editor-drops.js",
      [process.execPath, join(right, "gen", "editor.js")],
      'args.filter((arg) => !arg.startsWith("--"))[1]',
      "(row) => (row.md?.pm ? { ...row, md: { ...row.md, pm: without(row.md.pm) } } : row)"
    );
    copyFileSync(program, join(drops, "gen", "editor.js"));
    const { exitCode, out } = compare("editor-drops", drops, ...formsAlone());
    expect(out).toMatch(/^NEW reading: .*, the shortest ".*\[x\]: \w/m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "a text that Dispatch refuses for the content of its ask counts as refused, and the ask's id counts",
  () => {
    const texts = join(scratch, "asks.jsonl");
    const ask = (content: string) => `:::ask{#ask-1 urgency="med"}\n${content}\n:::\n`;
    writeFileSync(
      texts,
      [ask("Which transport?\n\n- REST\n- gRPC"), ask("- REST\n- gRPC: Adds st\n\nreaming")]
        .map((md, index) => `${JSON.stringify({ id: String(index), md })}\n`)
        .join("")
    );
    const only = ["--generated", "0", "--corpus", texts];
    const asks = (name: string, editor: string) =>
      compare(name, editor, "--no-base", "--fail-on-main", ...only);
    const { exitCode, out } = asks("asks", right);
    expect(out).toContain("judged 3 texts, of which the server stores 2\n");
    expect(exitCode).toBe(0);
    expect(asks("asks-of-another-id", wrong).out).toContain("FOUND reading: 2 texts");
  },
  limit
);

const losesItsDefinition = (md: string) => md.replace(/^([ >]*)\[x\]: \S$/m, "$1");
const readsAsRule = (md: string) => md.replace(/^- ?\n {2}- ?\n {4}[-*] ?$/m, "- - -");

function serverThat(name: string, reads: (md: string) => string, writes: (md: string) => string) {
  const path = join(scratch, name);
  writeFileSync(
    `${path}.ts`,
    `import { readFileSync, writeFileSync } from "node:fs";
const reads = ${reads};
const writes = ${writes};
const { PMDOC_DIFF_CORPUS: corpus = "", PMDOC_DIFF_ENGINE: engine = "", PMDOC_DIFF_OUT: out = "" } = process.env;
const rows = (path) => readFileSync(path, "utf8").split("\\n").filter(Boolean).map((line) => JSON.parse(line));
const save = (path, all) => writeFileSync(path, all.map((row) => JSON.stringify(row) + "\\n").join(""));
function dump(texts, engine, out) {
  save(out + ".texts", texts.map((text) => ({ ...text, md: reads(text.md) })));
  const env = { ...process.env, PMDOC_DIFF_CORPUS: out + ".texts", PMDOC_DIFF_ENGINE: engine, PMDOC_DIFF_OUT: out };
  const { exitCode } = Bun.spawnSync([${JSON.stringify(join(base, "pmdoc.test"))}, ...process.argv.slice(2)], { env, stdout: "inherit", stderr: "inherit" });
  if (exitCode !== 0) process.exit(exitCode);
  return rows(out);
}
const answers = dump(rows(corpus), engine, out);
const changed = answers.filter(({ render }) => render && writes(render) !== render);
if (changed.length > 0) {
  save(out + ".none", changed.map(({ id }) => ({ id, md: null })));
  const again = dump(changed.map(({ id, render }) => ({ id, md: writes(render) })), out + ".none", out + ".again");
  for (const [index, row] of changed.entries()) {
    row.render = writes(row.render);
    row.render_stored = again[index].stored;
  }
  save(out, answers);
}
`
  );
  writeFileSync(path, `#!/usr/bin/env bash\nexec bun "${path}.ts" "$@"\n`);
  chmodSync(path, 0o755);
  return path;
}

const asItIs = (md: string) => md;

test(
  "a server that drops a definition that nothing uses fails on new texts alone",
  () => {
    const drops = serverThat("drops-a-definition", losesItsDefinition, asItIs);
    const { exitCode, out } = compare(
      "server-drops",
      right,
      ...["--head-test", drops, "--generated", "64"],
      ...against(right)
    );
    expect(out).toMatch(/^NEW reading: \d+ texts?, the shortest ".*\[x\]: /m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "a server that writes nested empty bullets as a rule fails on new texts alone",
  () => {
    const writes = serverThat("writes-a-rule", asItIs, readsAsRule);
    const { exitCode, out } = compare(
      "server-writes",
      right,
      ...["--head-test", writes, "--generated", "208"],
      ...against(right)
    );
    expect(out).toMatch(/^NEW server's text: \d+ texts?, the shortest ".*-\\n {2}-\\n {4}[-*]/m);
    expect(exitCode).toBe(1);
  },
  limit
);

test(
  "an editor that drops a definition that nothing uses fails on new texts alone",
  () => {
    const drops = join(scratch, "editor-drops-a-definition");
    cpSync(right, drops, { recursive: true, dereference: true });
    chmodSync(join(drops, "gen"), 0o755);
    rmSync(join(drops, "gen", "editor.js"));
    writeFileSync(
      join(drops, "gen", "editor.js"),
      `import { readFileSync, writeFileSync } from "node:fs";
const reads = ${losesItsDefinition};
const args = process.argv.slice(2);
const [texts, out] = args.filter((arg) => !arg.startsWith("--"));
const rows = readFileSync(texts, "utf8").split("\\n").filter(Boolean).map((line) => JSON.parse(line));
const changed = rows.map((row) => ({ ...row, md: row.md && reads(row.md), render: row.render && reads(row.render) }));
writeFileSync(out + ".texts", changed.map((row) => JSON.stringify(row) + "\\n").join(""));
const own = args.map((arg) => (arg === texts ? out + ".texts" : arg));
process.exit(Bun.spawnSync([process.execPath, ${JSON.stringify(join(right, "gen", "editor.js"))}, ...own], { stderr: "inherit" }).exitCode);
`
    );
    const { exitCode, out } = compare(
      "editor-drops",
      drops,
      ...["--generated", "64"],
      ...against(right)
    );
    expect(out).toMatch(/^NEW reading: \d+ texts?, the shortest ".*\[x\]: /m);
    expect(exitCode).toBe(1);
  },
  limit
);
