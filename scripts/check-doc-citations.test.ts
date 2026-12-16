import { beforeAll, expect, test } from "bun:test";
import { mkdirSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { gitBinary } from "@legion/test-fixtures/version-control-tools";

// Each row writes a repository of its own and runs the check there as a process. A governed path
// is written as a string or built from parts, never as a citation, so the check that runs over
// this repository reads none of this file's fixtures as citations of its own documents.
const SCRIPT = resolve(import.meta.dir, "check-doc-citations.ts");
const ENVOY = "packages/envoy/README.md";
const INFRA = "packages/envoy/infra/README.md";
const DISPATCH_SERVER = "packages/envoy/cmd/dispatch/README.md";
const BROKER = "packages/envoy/cmd/cipherd/README.md";
const DISPATCH_WEB = "packages/dispatch/README.md";
const GITHUB = "https://github.com";

const home = temporaryDirectory("doc-citations-home");
const scratch = temporaryDirectories("doc-citations");
let git = "";
let env: Record<string, string> = {};

beforeAll(async () => {
  git = await gitBinary(home);
  const bin = join(home, "bin");
  mkdirSync(bin);
  symlinkSync(git, join(bin, "git"));
  const inherited: Record<string, string> = {};
  for (const [name, value] of Object.entries(process.env)) {
    if (value !== undefined && !name.startsWith("GIT_")) inherited[name] = value;
  }
  env = {
    ...inherited,
    ...bunCacheOff,
    ...versionControlEnvironment(join(home, "version-control")),
    PATH: `${bin}:${process.env.PATH ?? ""}`,
  };
});

function repository(files: Record<string, string>): string {
  const root = scratch("repository");
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, path)), { recursive: true });
    writeFileSync(join(root, path), text);
  }
  for (const args of [
    ["init", "-q"],
    ["add", "-A"],
  ]) {
    const result = Bun.spawnSync([git, ...args], { cwd: root, env });
    if (result.exitCode !== 0) throw new Error(`git ${args.join(" ")}: ${result.stderr}`);
  }
  return root;
}

function check(cwd: string, extra: Record<string, string> = {}) {
  const result = Bun.spawnSync([process.execPath, SCRIPT], { cwd, env: { ...env, ...extra } });
  const stdout = result.stdout.toString();
  const output = stdout + result.stderr.toString();
  return { status: result.exitCode, lines: stdout.trimEnd().split("\n"), output };
}

test("a module-relative citation of a heading the README holds passes", () => {
  const root = repository({
    [DISPATCH_SERVER]: "# Dispatch HTTP server\n\n## Tests\n",
    "packages/envoy/x/a.go": 'package x\n\n// (cmd/dispatch/README.md, "Tests")\n',
  });
  const { status, lines } = check(root);
  expect(lines).toEqual(["doc-citations: 1 citations with a section of 1 documents, 0 stale"]);
  expect(status).toBe(0);
});

test("a citation of a section the README lost fails, naming the citing line", () => {
  const root = repository({
    [DISPATCH_SERVER]: "# Dispatch HTTP server\n\n## Tests\n",
    "packages/envoy/x/a.go": [
      "package x",
      "",
      '// (cmd/dispatch/README.md, "Gone")',
      "// the rule is the one cmd/dispatch/README.md,",
      '// "Gone too", states',
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `packages/envoy/x/a.go:3: cites "Gone" of ${DISPATCH_SERVER}, which holds no such section`,
    `packages/envoy/x/a.go:4: cites "Gone too" of ${DISPATCH_SERVER}, which holds no such section`,
    "doc-citations: 2 citations with a section of 1 documents, 2 stale",
  ]);
  expect(status).toBe(1);
});

test("a bare README.md names the nearest one above, and a ./ or ../ path its own", () => {
  const root = repository({
    [ENVOY]: "# envoy\n\n## Development\n",
    [INFRA]: "# envoy-infra\n\n## aws:Dispatch\n",
    "packages/envoy/infra/aws/dispatch.go": [
      "package aws",
      "",
      '// (README.md, "aws:Dispatch")',
      '// (README.md, "Development")',
      '// (../../README.md, "Development")',
      '// (./README.md, "Gone"): no README.md is beside this file',
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `packages/envoy/infra/aws/dispatch.go:4: cites "Development" of ${INFRA}, which holds no such section`,
    "doc-citations: 3 citations with a section of 2 documents, 1 stale",
  ]);
  expect(status).toBe(1);
});

test("an anchor carries GitHub's suffix on a repeat and is read whole", () => {
  const root = repository({
    [INFRA]: "# envoy-infra\n\n## gcp:Dispatch\n\n### Inputs\n\n## aws:Dispatch\n\n### Inputs\n",
    "packages/envoy/infra/gcp/dispatch.go": [
      "package gcp",
      "",
      "// README.md#inputs-1 lists them.",
      "// README.md#inputs-2 lists none.",
      "// README.md#gcpdispatch says what it deploys.",
      "// See README.md#inputs-1.",
      "// README.md#gcpdispatch.nowhere names no heading.",
      "",
    ].join("\n"),
    "docs/guide.md": [
      "[inputs](../packages/envoy/infra/README.md#inputs-1)",
      "[deploys](../packages/envoy/infra/README.md#gcpdispatch.)",
      "[elsewhere](../packages/envoy/infra/README.md#gcpdispatch,nowhere)",
      "[angle](<../packages/envoy/infra/README.md#gcpdispatch.>)",
      "[spaced]( ../packages/envoy/infra/README.md#gcpdispatch.)",
      "[ref]: ../packages/envoy/infra/README.md#gcpdispatch.",
      '[titled](../packages/envoy/infra/README.md#inputs-1 "The inputs of the component")',
      "[parens](<../packages/envoy/infra/README.md#gcpdispatch)nowhere>)",
      "[spaces](<../packages/envoy/infra/README.md#gcpdispatch nowhere>)",
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `docs/guide.md:2: cites #gcpdispatch. of ${INFRA}, which holds no such section`,
    `docs/guide.md:3: cites #gcpdispatch,nowhere of ${INFRA}, which holds no such section`,
    `docs/guide.md:4: cites #gcpdispatch. of ${INFRA}, which holds no such section`,
    `docs/guide.md:5: cites #gcpdispatch. of ${INFRA}, which holds no such section`,
    `docs/guide.md:6: cites #gcpdispatch. of ${INFRA}, which holds no such section`,
    `docs/guide.md:8: cites #gcpdispatch)nowhere of ${INFRA}, which holds no such section`,
    `docs/guide.md:9: cites #gcpdispatch nowhere of ${INFRA}, which holds no such section`,
    `packages/envoy/infra/gcp/dispatch.go:4: cites #inputs-2 of ${INFRA}, which holds no such section`,
    `packages/envoy/infra/gcp/dispatch.go:7: cites #gcpdispatch.nowhere of ${INFRA}, which holds no such section`,
    "doc-citations: 14 citations with a section of 1 documents, 9 stale",
  ]);
  expect(status).toBe(1);
});

test("a paragraph's or list item's leading bold label is a section", () => {
  const root = repository({
    [BROKER]: [
      "# broker",
      "",
      "**Restoring a lost hold row.** No route clears it.",
      "",
      "- **Request bodies.**",
      "  A new member is additive.",
      "",
      "A line with **A buried label** inside it.",
      "",
      "The first line of a paragraph.",
      "**Not a label.** The second line of the same paragraph.",
      "",
    ].join("\n"),
    "packages/envoy/cmd/cipherd/hold.go": [
      "package main",
      "",
      '// (README.md, "Restoring a lost hold row")',
      '// (README.md, "Request bodies.")',
      '// (README.md, "A buried label")',
      '// (README.md, "Not a label")',
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `packages/envoy/cmd/cipherd/hold.go:5: cites "A buried label" of ${BROKER}, which holds no such section`,
    `packages/envoy/cmd/cipherd/hold.go:6: cites "Not a label" of ${BROKER}, which holds no such section`,
    "doc-citations: 4 citations with a section of 1 documents, 2 stale",
  ]);
  expect(status).toBe(1);
});

test("backticks and inline HTML in a heading do not count", () => {
  const root = repository({
    [INFRA]: [
      "# envoy-infra",
      "",
      "## `envoy-infra buckets`",
      "",
      "### The `merge-window` check run",
      "",
      "### The <code>merge-group</code> cancel",
      "",
    ].join("\n"),
    "packages/envoy/infra/buckets.go": [
      "package infra",
      "",
      '// (README.md, "envoy-infra buckets")',
      "// README.md#envoy-infra-buckets",
      '// (README.md, "The `merge-window` check run")',
      '// (README.md, "The merge-group cancel")',
      "// README.md#the-merge-group-cancel",
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual(["doc-citations: 5 citations with a section of 1 documents, 0 stale"]);
  expect(status).toBe(0);
});

test("a heading inside a code fence or YAML front matter is no section", () => {
  const root = repository({
    [ENVOY]: "---\nname: Metadata\n---\n\n# envoy\n\n```sh\n## Not a heading\n```\n\n## Development\n",
    "packages/envoy/x.go": [
      "package envoy",
      "",
      '// (README.md, "Development")',
      '// (README.md, "Not a heading")',
      '// (README.md, "name: Metadata")',
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `packages/envoy/x.go:4: cites "Not a heading" of ${ENVOY}, which holds no such section`,
    `packages/envoy/x.go:5: cites "name: Metadata" of ${ENVOY}, which holds no such section`,
    "doc-citations: 3 citations with a section of 1 documents, 2 stale",
  ]);
  expect(status).toBe(1);
});

test("history paths, changelog fragments, migrations and JSON are not read", () => {
  const stale = `see ${ENVOY}, "Gone"\n`;
  const root = repository({
    [ENVOY]: "# envoy\n\n## Development\n",
    "packages/envoy/x.go": 'package envoy\n\n// (README.md, "Development")\n',
    "docs/plans/a-plan.md": stale,
    "docs/solutions/a-solution.md": stale,
    "docs/superpowers/a-note.md": stale,
    "docs/research/a-study.md": stale,
    ".github/ci-notes/a-job.md": stale,
    "packages/envoy/.changes/unreleased/a-fragment.yaml": `body: ${stale}`,
    "packages/envoy/CHANGELOG.md": stale,
    "packages/envoy/internal/dispatch/store/migrations/20260101000000_a.up.sql": `-- ${stale}`,
    "packages/envoy/x/answer.json": `${JSON.stringify({ note: stale })}\n`,
  });
  const { status, lines } = check(root);
  expect(lines).toEqual(["doc-citations: 1 citations with a section of 1 documents, 0 stale"]);
  expect(status).toBe(0);
});

test("a URL pinned to another ref is not read, and one at main is", () => {
  const root = repository({
    [ENVOY]: "# envoy\n\n## Development\n",
    "docs/guide.md": [
      `[a](${GITHUB}/cybermonklabs/legion/blob/0ba29150/${ENVOY}#gone)`,
      `[b](${GITHUB}/cybermonklabs/legion/blob/main/${ENVOY}#gone-at-main)`,
      `[c](${GITHUB}/someone/else/blob/main/${ENVOY}#gone-elsewhere)`,
      `[d](${GITHUB}/cybermonklabs/legion/blob/main/${ENVOY}#development)`,
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `docs/guide.md:2: cites #gone-at-main of ${ENVOY}, which holds no such section`,
    "doc-citations: 2 citations with a section of 1 documents, 1 stale",
  ]);
  expect(status).toBe(1);
});

test("a path that ends a string literal is no citation", () => {
  const root = repository({
    [ENVOY]: "# envoy\n\n## Development\n",
    "packages/envoy/x/names.ts": [
      'const names = ["README.md", "timestamp"];',
      "const path = 'README.md';",
      '// (README.md, "Development")',
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual(["doc-citations: 1 citations with a section of 1 documents, 0 stale"]);
  expect(status).toBe(0);
});

test("a Go string's escaped quotes still give the section", () => {
  const root = repository({
    [INFRA]: "# envoy-infra\n\n**Rotating the hold signing key.** Step 1.\n",
    "packages/envoy/internal/cipher/api/hold.go": [
      "package api",
      "",
      'const a = "it stays listed (infra/README.md, \\"Rotating the hold signing key\\", step 4)"',
      'const b = "see (infra/README.md, \\"Rotating the hold key\\")"',
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `packages/envoy/internal/cipher/api/hold.go:4: cites "Rotating the hold key" of ${INFRA}, which holds no such section`,
    "doc-citations: 2 citations with a section of 1 documents, 1 stale",
  ]);
  expect(status).toBe(1);
});

test("a moved section's heading back in packages/dispatch/README.md fails", () => {
  const root = repository({
    [DISPATCH_WEB]: "# Dispatch web app\n\n## Projects\n\n## Development\n",
    "packages/dispatch/x.ts": '// (README.md, "Development")\n',
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `${DISPATCH_WEB}:3: heading "Projects" names a section that moved out`,
    "doc-citations: 1 citations with a section of 1 documents, 1 stale",
  ]);
  expect(status).toBe(1);
});

test("a governed document's own anchor links and link definitions are checked", () => {
  const root = repository({
    [ENVOY]: [
      "# envoy",
      "",
      "## Here",
      "",
      "## Café",
      "",
      "See [here](#here) and [there](#nowhere).",
      "",
      "Also [café](#caf%C3%A9) and [ref].",
      "",
      "[ref]: #nowhere-by-reference",
      "",
      "```md",
      "[an example](#example)",
      "```",
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `${ENVOY}:7: cites #nowhere of ${ENVOY}, which holds no such section`,
    `${ENVOY}:11: cites #nowhere-by-reference of ${ENVOY}, which holds no such section`,
    "doc-citations: 4 citations with a section of 1 documents, 2 stale",
  ]);
  expect(status).toBe(1);
});

test("a possessive path names its section, and every section a path names is read", () => {
  const root = repository({
    [DISPATCH_SERVER]: "# Dispatch HTTP server\n\n## Tests\n\n## Builds\n",
    "packages/envoy/x/a.go": [
      "package x",
      "",
      `// the measurement cmd/dispatch/README.md's "Gone" gives`,
      '// (cmd/dispatch/README.md, "Tests", "Gone two")',
      '// cmd/dispatch/README.md, "Tests" and "Builds", says so',
      '// `cmd/dispatch/README.md`\'s "Builds" too',
      '// ([Tests](../cmd/dispatch/README.md#tests), "Gone three")',
      '// ([Tests](<../cmd/dispatch/README.md#tests> "The tests"), "Gone four")',
      "",
    ].join("\n"),
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    `packages/envoy/x/a.go:3: cites "Gone" of ${DISPATCH_SERVER}, which holds no such section`,
    `packages/envoy/x/a.go:4: cites "Gone two" of ${DISPATCH_SERVER}, which holds no such section`,
    `packages/envoy/x/a.go:7: cites "Gone three" of ${DISPATCH_SERVER}, which holds no such section`,
    `packages/envoy/x/a.go:8: cites "Gone four" of ${DISPATCH_SERVER}, which holds no such section`,
    "doc-citations: 10 citations with a section of 1 documents, 4 stale",
  ]);
  expect(status).toBe(1);
});

test("no citation found is UNKNOWN, exit 2", () => {
  const root = repository({
    [ENVOY]: "# envoy\n\n## Development\n",
    "packages/envoy/x.go": "package envoy\n\n// README.md says how to run it.\n",
  });
  const { status, lines } = check(root);
  expect(lines).toEqual([
    "doc-citations: UNKNOWN: no citation with a section of any governed document was found",
  ]);
  expect(status).toBe(2);
});

test("outside a git repository the check is UNKNOWN, exit 2, naming the git command", () => {
  const outside = scratch("outside");
  const { status, output } = check(outside, { GIT_CEILING_DIRECTORIES: dirname(outside) });
  expect(output).toContain("doc-citations: UNKNOWN: git rev-parse --show-toplevel exited 128");
  expect(status).toBe(2);
});
