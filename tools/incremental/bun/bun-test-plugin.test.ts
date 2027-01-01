// The plug-in under the engine, on a small project: which test files run again after an edit, and what a run says of each.
//
//   INCREMENTAL_ENGINE=<incremental-engine> bun test ./bun-test-plugin.test.ts
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { chmodSync, mkdirSync, mkdtempSync, readdirSync, rmdirSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

const engine = process.env.INCREMENTAL_ENGINE;
if (!engine) throw new Error("INCREMENTAL_ENGINE has to name the program `incremental-engine`");

const imports = 'import { expect, test } from "bun:test";\n';
const PROJECT: Record<string, string> = {
  "package.json": '{"name":"root","private":true}',
  "app/package.json": '{"name":"app"}',
  "app/tsconfig.json": '{"compilerOptions":{"strict":true,"paths":{"@/*":["./src/*"]}}}',
  "app/bunfig.toml": '[test]\npreload = ["./test/setup.ts"]\n',
  "lib/package.json": '{"name":"lib","exports":{".":"./src/index.ts"}}',
  "lib/src/index.ts": "export function used(x: number) { return helper(x) + 1; }\nfunction helper(x: number) { return x * 10; }\nexport function unused(x: number) { return x - 1; }\n",
  "node_modules/pkg/package.json": '{"name":"pkg","main":"lib/index.js"}',
  "node_modules/pkg/lib/index.js": 'const o = require("other"); module.exports = { twice: (x) => x * 2, o };',
  "node_modules/other/package.json": '{"name":"other","main":"i.js"}',
  "node_modules/other/i.js": "module.exports = 7;",
  "app/src/a.ts": 'import { used } from "lib";\nimport { deep } from "./deep/deep";\nexport function a(x: number) { return used(x) + deep(); }\nexport function aOther() { return "other"; }\n',
  "app/src/deep/deep.ts": "export const deep = () => 5; export const shallow = () => 6;\n",
  "app/src/b.ts":
    'import { spawnSync } from "node:child_process";\nimport { readFileSync } from "node:fs";\nimport data from "./data.json";\nexport const b = () => data.value + Number(readFileSync(`${import.meta.dir}/number.txt`, "utf8"));\nexport const program = () => String(spawnSync(`${import.meta.dir}/program.sh`).stdout);\n',
  "app/src/data.json": '{"value": 3}',
  "app/src/number.txt": "4\n",
  "app/src/program.sh": "#!/bin/sh\necho said\n",
  "app/test/setup.ts": 'import { afterAll } from "bun:test";\nimport { readFileSync } from "node:fs";\nafterAll(() => { readFileSync(`${import.meta.dir}/late.txt`, "utf8"); });\nexport const fromSetup = () => 1;\n',
  "app/test/late.txt": "late\n",
  "app/test/a.test.ts": `${imports}import { a } from "../src/a";\ntest("a", () => expect(a(2)).toBe(26));\n`,
  "app/test/other.test.ts": `${imports}import { aOther } from "@/a";\ntest("other", () => expect(aOther()).toBe("other"));\n`,
  "app/test/b.test.ts": `${imports}import { b } from "../src/b";\ntest("b", () => expect(b()).toBe(7));\n`,
  "app/test/program.test.ts": `${imports}import { program } from "../src/b";\ntest("program", () => expect(program()).toBe("said\\n"));\n`,
  "app/test/package.test.ts": `${imports}import { twice, o } from "pkg";\ntest("package", () => expect(twice(o)).toBe(14));\n`,
  "app/test/list.test.ts": `${imports}import { readdirSync } from "node:fs";\ntest("list", () => expect(readdirSync(\`\${import.meta.dir}/../src\`)).not.toContain("bad.ts"));\n`,
  "app/test/variable.test.ts": `${imports}test("variable", () => expect(process.env.SOME_VARIABLE).not.toBe("bad"));\n`,
  "app/test/missing.test.ts": `${imports}test("missing", async () => { expect(await import("../src/deep/later").then(() => true, () => false)).toBe(false); });\n`,
};
const ALL = Object.keys(PROJECT)
  .filter((path) => path.endsWith(".test.ts"))
  .map((path) => path.slice("app/test/".length, -".test.ts".length))
  .sort();

class Project {
  // Not below a directory that changes while this runs: Bun lists each one above the project.
  readonly #above = mkdtempSync(join(tmpdir(), "bun-test-plugin-"));
  readonly root = join(this.#above, "project");

  constructor(files: Record<string, string>) {
    for (const dir of ["home", "scratch", "memory", "project/node_modules"]) mkdirSync(join(this.#above, dir), { recursive: true });
    symlinkSync("../lib", join(this.root, "node_modules/lib"));
    for (const [path, text] of Object.entries(files)) this.write(path, text);
  }

  write(path: string, text: string | null) {
    const at = join(this.root, path);
    if (text === null) {
      rmSync(at, { force: true });
      if (!readdirSync(dirname(at)).length) rmdirSync(dirname(at));
      return;
    }
    mkdirSync(dirname(at), { recursive: true });
    writeFileSync(at, text);
    if (path.endsWith(".sh")) chmodSync(at, 0o755);
  }

  /** Runs what has to run, and gives the names of those test files and of those that failed. */
  run(variables: Record<string, string> = {}) {
    const at = (name: string) => join(this.#above, name);
    const given = ["HOME", "TMPDIR"].flatMap((name) => ["--give", name, "--plain", name]);
    for (const name of Object.keys(variables)) given.push("--give", name);
    const plugin = ["bun", join(import.meta.dir, "bun-test-plugin.ts"), "--in", "app", "--memory", at("memory"), "--", "--parallel=2"];
    const { stdout, stderr, exitCode } = Bun.spawnSync(
      [engine!, "run", "--store", at("store"), "--root", this.root, "--watch", "--accept", "plug-in", ...given, "--", ...plugin],
      { env: { PATH: process.env.PATH, HOME: at("home"), TMPDIR: at("scratch"), ...variables } },
    );
    const said = `${stdout}\n${stderr}`;
    const named = (word: string) => [...said.matchAll(new RegExp(`^${word} +app/test/(\\S+)\\.test\\.ts:`, "gm"))].map(([, name]) => name!);
    const failed = named("failed").sort();
    return { ran: [...named("ran"), ...failed].sort(), failed, kept: named("kept").sort(), said, exitCode };
  }

  remove() {
    rmSync(this.#above, { recursive: true, force: true });
  }
}

/** An edit, the test files that it has to run, and those that it may run beside them: what a worker of Bun looked at before its first test
 *  file counts for all that it ran. `fails` are those that then fail. */
type Edit = { to: Record<string, string | null>; runs: string[]; may?: string[]; fails?: string[] };
const changed = (path: string, from: string, to: string) => {
  const before = PROJECT[path]!;
  if (!before.includes(from)) throw new Error(`${path} has no ${from}`);
  return { [path]: before.replace(from, to) };
};
const EDITS: Record<string, Edit> = {
  "a comment in a module": { to: changed("app/src/a.ts", "return used", "/* c */ return used"), runs: [] },
  "a function that only one test file runs": { to: changed("lib/src/index.ts", "x * 10", "x * 5 * 2"), runs: ["a"] },
  "a function that only one test file runs, so that it fails": { to: changed("lib/src/index.ts", "x * 10", "x * 11"), runs: ["a"], fails: ["a"] },
  "a function that nobody runs": { to: changed("lib/src/index.ts", "x - 1", "x - 2"), runs: [] },
  "another function of a module that two test files load": { to: changed("app/src/a.ts", '"other"', '"othen"'), runs: ["other"], fails: ["other"] },
  "what a module does when it loads": { to: changed("app/src/deep/deep.ts", "export", "globalThis.fromDeep = 1; export"), runs: ["a", "other"] },
  "a JSON file that a module imports": { to: { "app/src/data.json": '{"value": 4}' }, runs: ["b", "program"], fails: ["b"] },
  "a file that a test reads": { to: { "app/src/number.txt": "5\n" }, runs: ["b"], fails: ["b"] },
  "a program that a test starts": { to: changed("app/src/program.sh", "said", "says"), runs: ["program"], fails: ["program"] },
  "a file that the preload's afterAll reads": { to: { "app/test/late.txt": "later\n" }, runs: ALL },
  "what the preload's afterAll does": { to: changed("app/test/setup.ts", '"utf8");', '"utf8").trim();'), runs: ALL },
  "what the preload does when it loads": { to: changed("app/test/setup.ts", "export const", "globalThis.fromSetup = 1;\nexport const"), runs: ALL },
  "a module of a package": { to: changed("node_modules/pkg/lib/index.js", "x * 2", "x * 3"), runs: ["package"], fails: ["package"] },
  "a module of a package that a package loads": { to: { "node_modules/other/i.js": "module.exports = 8;" }, runs: ["package"], fails: ["package"] },
  "where a package leads": { to: { "node_modules/pkg/package.json": '{"name":"pkg","main":"lib/new.js"}', "node_modules/pkg/lib/new.js": "module.exports = { twice: () => 0, o: 0 };" }, runs: ["package"], fails: ["package"] },
  "a new file in a directory that a test lists": { to: { "app/src/bad.ts": "export {};" }, runs: ["list"], may: ALL, fails: ["list"] },
  "a module that was missing": { to: { "app/src/deep/later.ts": "export {};" }, runs: ["missing"], may: ["a", "other"], fails: ["missing"] },
  "a test file": { to: changed("app/test/a.test.ts", "toBe(26)", "toBe(27)"), runs: ["a"], may: ALL, fails: ["a"] },
  "a new test file": { to: { "app/test/new.test.ts": `${imports}test("new", () => {});\n` }, runs: ["new"], may: ALL },
  "where `paths` of tsconfig.json leads": {
    to: { "app/tsconfig.json": '{"compilerOptions":{"strict":true,"paths":{"@/*":["./elsewhere/*"]}}}', "app/elsewhere/a.ts": 'export const aOther = () => "elsewhere";' },
    runs: ["other"],
    may: ALL,
    fails: ["other"],
  },
  "the settings of `bun test`": { to: { "app/bunfig.toml": "[test]\n" }, runs: ALL },
};

describe("on a small project", () => {
  let project: Project;
  beforeAll(() => {
    project = new Project(PROJECT);
    const first = project.run();
    expect(first, first.said).toMatchObject({ ran: ALL, failed: [], exitCode: 0 });
  }, 60_000);
  afterAll(() => project.remove());
  const back = (to: Edit["to"]) => {
    for (const path of Object.keys(to)) project.write(path, PROJECT[path] ?? null);
  };

  test("a second run keeps everything", () => {
    expect(project.run()).toMatchObject({ ran: [], kept: ALL, exitCode: 0 });
  }, 30_000);

  test.each(Object.entries(EDITS))("%s", (_, { to, runs, may = [], fails = [] }) => {
    for (const [path, text] of Object.entries(to)) project.write(path, text);
    try {
      const { ran, failed, said, exitCode } = project.run();
      expect(ran, said).toEqual(expect.arrayContaining(runs));
      expect(ran.filter((name) => !runs.includes(name) && !may.includes(name)), said).toEqual([]);
      expect(failed, said).toEqual(fails);
      expect(exitCode === 0, said).toBe(fails.length === 0);
    } finally {
      back(to);
    }
    expect(project.run(), "everything is as it was").toMatchObject({ ran: [], kept: ALL });
  }, 60_000);

  test("a variable that a test reads", () => {
    expect(project.run({ SOME_VARIABLE: "bad" })).toMatchObject({ failed: ["variable"] });
  }, 30_000);
});

test("the files have the preloads and the variables that `bun test` gives them", () => {
  const says = 'JSON.stringify([process.env.PWD === process.cwd(), process.env.BUN_OPTIONS ?? null])';
  const started = `Bun.spawnSync([process.execPath, "-e", 'console.log(${says})']).stdout.toString().trim()`;
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/bunfig.toml": '[test]\npreload = ["./test/setup.ts"]\n',
    // What a preload makes and takes away is its test file's own, and not there at the next run.
    "app/test/setup.ts": `import { afterAll } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
const made = mkdtempSync(\`\${tmpdir()}/setup-\`);
Reflect.set(globalThis, "MADE", made);
afterAll(() => rmSync(made, { recursive: true }));
`,
    "app/test/here.test.ts": `${imports}test("here", () => { expect(${says}).toBe("[true,null]"); expect(Reflect.get(globalThis, "MADE")).toContain("setup-"); });\n`,
    "app/test/started.test.ts": `${imports}test("started", () => expect(${started}).toBe("[true,null]"));\n`,
  });
  try {
    const first = project.run();
    expect(first, first.said).toMatchObject({ ran: ["here", "started"], failed: [], exitCode: 0 });
    const second = project.run();
    expect(second, second.said).toMatchObject({ ran: [], kept: ["here", "started"], exitCode: 0 });
  } finally {
    project.remove();
  }
}, 60_000);

test("an error outside of every test fails its file, and no other", () => {
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/good.test.ts": `${imports}test("good", () => {});\n`,
    "app/test/none.test.ts": "export {};\n",
    "app/test/top.test.ts": `${imports}test("one", () => {});\nthrow new Error("top");\n`,
    "app/test/late.test.ts": 'import { afterAll, test } from "bun:test";\ntest("one", () => {});\nafterAll(() => { throw new Error("late"); });\n',
    "app/test/lost.test.ts": `${imports}import "./not-there";\ntest("one", () => {});\n`,
    "app/test/leaves.test.ts": `${imports}test("one", () => process.exit(0));\n`,
  });
  try {
    const bad = ["late", "leaves", "lost", "top"];
    expect(project.run()).toMatchObject({ ran: ["good", ...bad, "none"].sort(), failed: bad, exitCode: 1 });
    expect(project.run()).toMatchObject({ kept: ["good", "none"], failed: bad, exitCode: 1 });
    project.write("app/test/not-there.ts", "export {};\n");
    expect(project.run()).toMatchObject({ failed: bad.filter((name) => name !== "lost") });
  } finally {
    project.remove();
  }
}, 60_000);
