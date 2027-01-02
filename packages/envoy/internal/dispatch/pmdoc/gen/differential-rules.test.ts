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
  wrong = join(scratch, "wrong-editor");
  cpSync(right, wrong, { recursive: true, dereference: true });
  chmodSync(join(wrong, "gen"), 0o755);
  rmSync(join(wrong, "gen", "editor.js"));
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
  const { exitCode, stdout, stderr } = Bun.spawnSync(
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
    { stderr: "pipe" }
  );
  process.stderr.write(stderr);
  return { exitCode, out: stdout.toString(), said: stderr.toString() };
}

const against = (editor: string) => ["--base-build", base, "--base-editor", editor];
const shortestNew = /^NEW reading: \d+ texts?, the shortest "(.*)" \(/m;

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
  "a reader that crashes fails, with the first and the last lines that it printed",
  () => {
    const crashes = join(scratch, "crashes");
    writeFileSync(crashes, "#!/usr/bin/env bash\nprintf 'line %d\\n' {1..50}\nexit 2\n");
    chmodSync(crashes, 0o755);
    const { exitCode, said } = compare("crash", right, "--no-base", "--head-test", crashes);
    const lines = said.match(/^line \d+$/gm) ?? [];
    expect([lines[0], lines.at(-1), lines.length]).toEqual(["line 1", "line 50", 32]);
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
