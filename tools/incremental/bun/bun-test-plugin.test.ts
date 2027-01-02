// The plug-in under the engine, on a small project: which test files run again after an edit, and what a run says of each.
//
//   INCREMENTAL_ENGINE=<incremental-engine> bun test ./bun-test-plugin.test.ts
import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  constants,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmdirSync,
  rmSync,
  symlinkSync,
  truncateSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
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
  "lib/src/index.ts":
    "export function used(x: number) { return helper(x) + 1; }\nfunction helper(x: number) { return x * 10; }\nexport function unused(x: number) { return x - 1; }\n",
  "node_modules/pkg/package.json": '{"name":"pkg","main":"lib/index.js"}',
  "node_modules/pkg/lib/index.js":
    'const o = require("other"); module.exports = { twice: (x) => x * 2, o };',
  "node_modules/other/package.json": '{"name":"other","main":"i.js"}',
  "node_modules/other/i.js": "module.exports = 7;",
  "app/src/a.ts":
    'import { used } from "lib";\nimport { deep } from "./deep/deep";\nexport function a(x: number) { return used(x) + deep(); }\nexport function aOther() { return "other"; }\n',
  "app/src/deep/deep.ts": "export const deep = () => 5; export const shallow = () => 6;\n",
  "app/src/b.ts":
    'import { spawnSync } from "node:child_process";\nimport { readFileSync } from "node:fs";\nimport data from "./data.json";\nexport const b = () => data.value + Number(readFileSync(`${import.meta.dir}/number.txt`, "utf8"));\nexport const program = () => String(spawnSync(`${import.meta.dir}/program.sh`).stdout);\n',
  "app/src/data.json": '{"value": 3}',
  "app/src/number.txt": "4\n",
  "app/src/program.sh": "#!/bin/sh\necho said\n",
  "app/test/setup.ts":
    'import { afterAll } from "bun:test";\nimport { readFileSync } from "node:fs";\nafterAll(() => { readFileSync(`${import.meta.dir}/late.txt`, "utf8"); });\nexport const fromSetup = () => 1;\n',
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

  /** Where `bun test` runs, from the root. */
  in = "app";
  /** A file with the sets, from the root. It stands for all arguments of `bun test`. */
  sets: string | null = null;
  /** Arguments for `bun test` beside the number of workers. */
  flags: string[] = [];
  /** A program and its arguments that start the engine. */
  around: string[] = [];

  constructor(
    files: Record<string, string>,
    readonly workers = 2
  ) {
    for (const dir of ["home", "scratch", "memory", "project/node_modules"])
      mkdirSync(join(this.#above, dir), { recursive: true });
    symlinkSync("../lib", join(this.root, "node_modules/lib"));
    for (const [path, text] of Object.entries(files)) this.write(path, text);
  }

  write(path: string, text: string | null) {
    const at = join(this.root, path);
    if (text === null) {
      rmSync(at, { force: true });
      for (let dir = dirname(at); dir !== this.root && !readdirSync(dir).length; dir = dirname(dir))
        rmdirSync(dir);
      return;
    }
    mkdirSync(dirname(at), { recursive: true });
    writeFileSync(at, text);
    if (path.endsWith(".sh")) chmodSync(at, 0o755);
  }

  #engine(
    what: "run" | "status" | "check",
    variables: Record<string, string>,
    flags: string[] = []
  ) {
    const at = (name: string) => join(this.#above, name);
    const given = ["HOME", "TMPDIR"].flatMap((name) => ["--give", name, "--plain", name]);
    for (const name of Object.keys(variables)) given.push("--give", name);
    const plugin = ["bun", join(import.meta.dir, "bun-test-plugin.ts"), "--memory", at("memory")];
    if (this.sets) plugin.push("--sets", this.sets);
    else plugin.push("--in", this.in, "--", `--parallel=${this.workers}`, ...this.flags);
    const { stdout, stderr, exitCode } = Bun.spawnSync(
      [
        ...this.around,
        engine!,
        what,
        "--store",
        at("store"),
        "--root",
        this.root,
        ...(what === "status" ? [] : ["--watch"]),
        ...flags,
        "--accept",
        "plug-in",
        ...given,
        "--",
        ...plugin,
      ],
      { env: { PATH: process.env.PATH, HOME: at("home"), TMPDIR: at("scratch"), ...variables } }
    );
    const said = `${stdout}\n${stderr}`;
    const named = (word: string) =>
      [...said.matchAll(new RegExp(`^${word} +(\\w+:)?app/test/(\\S+)\\.test\\.ts:`, "gm"))]
        .map(([, set = "", name]) => set + name)
        .sort();
    return { said, exitCode, named };
  }

  /** Runs what has to run, and gives the names of those test files and of those that failed. */
  run(variables: Record<string, string> = {}) {
    const { said, exitCode, named } = this.#engine("run", variables);
    const failed = named("failed");
    return {
      ran: [...named("ran"), ...failed].sort(),
      failed,
      kept: named("kept"),
      said,
      exitCode,
    };
  }

  /** Runs each test file again whose result holds, and gives what the engine says of the differences. */
  check() {
    return this.#engine("check", {}, ["--rerun", "99"]);
  }

  /** Changes each file that only the plug-in read, one at a time, and gives what the engine says of the answers that changed. */
  checkBeside() {
    return this.#engine("check", {}, ["--beside", "99"]);
  }

  /** What the store holds of the newest run of a test file: each test with how it ended. */
  report(name: string): string {
    const command = [engine!, "show", "--store", join(this.#above, "store")];
    const { stdout } = Bun.spawnSync([...command, `app/test/${name}.test.ts`]);
    return JSON.parse(stdout.toString().split("\n")[0]!).outputs.report.text;
  }

  /** The test files whose results hold now, and all that the engine says. Runs nothing. */
  status() {
    const { said, named } = this.#engine("status", {});
    return { holds: named("holds"), said };
  }

  /** The test files that fail where nothing is kept. */
  failing(): string[] {
    const { stderr } = Bun.spawnSync(["bun", "test"], {
      cwd: join(this.root, "app"),
      env: { PATH: process.env.PATH, HOME: join(this.#above, "home") },
    });
    const failed = new Set<string>();
    let file = "";
    // Below this line stand the same failures once more.
    for (const line of stderr
      .toString()
      .split(/^\d+ tests? failed:$/m)[0]!
      .split("\n")) {
      file = /^test\/(\S+)\.test\.ts:$/.exec(line)?.[1] ?? file;
      if (line.startsWith("(fail)") || line.startsWith("# Unhandled error")) failed.add(file);
    }
    return [...failed].sort();
  }

  /** The test file that took longest when it ran last. */
  slowest(): string {
    const { files }: { files: Record<string, number> } = JSON.parse(
      readFileSync(join(this.#above, "memory/times.json"), "utf8")
    );
    return Object.keys(files)
      .sort((a, b) => files[b]! - files[a]!)[0]!
      .slice("test/".length, -".test.ts".length);
  }

  /** Where the modules are that Bun made and keeps for the next process. */
  get transpiled(): string {
    return join(this.#above, "memory/transpiled");
  }

  /** Ends the program whose number stands in this file of the scratch directory. */
  end(file: string) {
    Bun.spawnSync(["kill", readFileSync(join(this.#above, "scratch", file), "utf8")]);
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
  "a comment in a module": {
    to: changed("app/src/a.ts", "return used", "/* c */ return used"),
    runs: [],
  },
  "a function that only one test file runs": {
    to: changed("lib/src/index.ts", "x * 10", "x * 5 * 2"),
    runs: ["a"],
  },
  "a function that only one test file runs, so that it fails": {
    to: changed("lib/src/index.ts", "x * 10", "x * 11"),
    runs: ["a"],
    fails: ["a"],
  },
  "a function that nobody runs": { to: changed("lib/src/index.ts", "x - 1", "x - 2"), runs: [] },
  "one more import in a module that two test files load, for a function that nobody runs": {
    to: changed(
      "app/src/a.ts",
      "export function aOther",
      'import { shallow } from "@/deep/deep";\nexport const more = () => shallow();\nexport function aOther'
    ),
    runs: [],
  },
  "another function of a module that two test files load": {
    to: changed("app/src/a.ts", '"other"', '"othen"'),
    runs: ["other"],
    fails: ["other"],
  },
  "what a module does when it loads": {
    to: changed("app/src/deep/deep.ts", "export", "globalThis.fromDeep = 1; export"),
    runs: ["a", "other"],
  },
  "a JSON file that a module imports": {
    to: { "app/src/data.json": '{"value": 4}' },
    runs: ["b", "program"],
    fails: ["b"],
  },
  "a file that a test reads": { to: { "app/src/number.txt": "5\n" }, runs: ["b"], fails: ["b"] },
  "a program that a test starts": {
    to: changed("app/src/program.sh", "said", "says"),
    runs: ["program"],
    fails: ["program"],
  },
  "a file that the preload's afterAll reads": { to: { "app/test/late.txt": "later\n" }, runs: ALL },
  "what the preload's afterAll does": {
    to: changed("app/test/setup.ts", '"utf8");', '"utf8").trim();'),
    runs: ALL,
  },
  "what the preload does when it loads": {
    to: changed("app/test/setup.ts", "export const", "globalThis.fromSetup = 1;\nexport const"),
    runs: ALL,
  },
  "a module of a package": {
    to: changed("node_modules/pkg/lib/index.js", "x * 2", "x * 3"),
    runs: ["package"],
    fails: ["package"],
  },
  "a module of a package that a package loads": {
    to: { "node_modules/other/i.js": "module.exports = 8;" },
    runs: ["package"],
    fails: ["package"],
  },
  "where a package leads": {
    to: {
      "node_modules/pkg/package.json": '{"name":"pkg","main":"lib/new.js"}',
      "node_modules/pkg/lib/new.js": "module.exports = { twice: () => 0, o: 0 };",
    },
    runs: ["package"],
    fails: ["package"],
  },
  "a new file in a directory that a test lists": {
    to: { "app/src/bad.ts": "export {};" },
    runs: ["list"],
    may: ALL,
    fails: ["list"],
  },
  "a module that was missing": {
    to: { "app/src/deep/later.ts": "export {};" },
    runs: ["missing"],
    may: ["a", "other"],
    fails: ["missing"],
  },
  "a test file": {
    to: changed("app/test/a.test.ts", "toBe(26)", "toBe(27)"),
    runs: ["a"],
    may: ALL,
    fails: ["a"],
  },
  "a new test file": {
    to: { "app/test/new.test.ts": `${imports}test("new", () => {});\n` },
    runs: ["new"],
    may: ALL,
  },
  "where `paths` of tsconfig.json leads": {
    to: {
      "app/tsconfig.json": '{"compilerOptions":{"strict":true,"paths":{"@/*":["./elsewhere/*"]}}}',
      "app/elsewhere/a.ts": 'export const aOther = () => "elsewhere";',
    },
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

  test.each(Object.entries(EDITS))(
    "%s",
    (_, { to, runs, may = [], fails = [] }) => {
      for (const [path, text] of Object.entries(to)) project.write(path, text);
      try {
        const { ran, failed, said, exitCode } = project.run();
        expect(ran, said).toEqual(expect.arrayContaining(runs));
        expect(
          ran.filter((name) => !runs.includes(name) && !may.includes(name)),
          said
        ).toEqual([]);
        expect(failed, said).toEqual(fails);
        expect(exitCode === 0, said).toBe(fails.length === 0);
      } finally {
        back(to);
      }
      const again = project.run();
      expect(again, `everything is as it was\n${again.said}`).toMatchObject({ ran: [], kept: ALL });
    },
    60_000
  );

  test("a variable that a test reads", () => {
    expect(project.run({ SOME_VARIABLE: "bad" })).toMatchObject({ failed: ["variable"] });
  }, 30_000);
});

test("the files have the preloads and the variables that `bun test` gives them", () => {
  const says =
    "JSON.stringify([process.env.PWD === process.cwd(), process.env.BUN_OPTIONS ?? null])";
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

const is = (what: string) => `export const is = "${what}";\n`;
const expects = (what: string, from: string) =>
  `${imports}import { is } from "${from}";\ntest("is", () => expect(is).toBe("${what}"));\n`;
const TESTS: Record<string, string> = {
  one: expects("ts", "../src/one"),
  two: expects("tsx", "../src/two"),
  three: expects("js", "../src/three"),
  dir: expects("index.js", "../src/dir"),
  folder: expects("folder", "../src/folder"),
  alias: expects("alias", "@/alias"),
  pkg: expects("pkg", "pkg"),
  useful: expects("pkg", "../src/useful"),
  both: expects("second", "~/both"),
  tries: expects("missing", "../src/tries"),
  later: `${imports}test("is", async () => expect(await import("../src/far/later").then(() => "there", () => "missing")).toBe("missing"));\n`,
  list: `${imports}import { readdirSync } from "node:fs";\ntest("is", () => expect(readdirSync(\`\${import.meta.dir}/../src/far\`)).toEqual(["there.ts"]));\n`,
  glob: `${imports}test("is", async () => expect(await Array.fromAsync(new Bun.Glob("*").scan(\`\${import.meta.dir}/../src/far\`))).toEqual(["there.ts"]));\n`,
};
describe("nothing is kept with what the plug-in does not know of Bun", () => {
  const withProject = (
    check: (project: Project, isKept: (variables?: Record<string, string>) => boolean) => void
  ) => {
    const project = new Project({
      "package.json": "{}",
      "app/test/one.test.ts": `${imports}test("is", () => expect(typeof LIMIT).toBe("undefined"));\n`,
      "app/src/limit.ts": "export const limit = 1;\n",
    });
    try {
      check(project, (variables = {}) => {
        project.run(variables);
        const { said, kept, ran } = project.run(variables);
        expect([...kept, ...ran], said).toEqual(["one"]);
        return kept.length === 1;
      });
    } finally {
      project.remove();
    }
  };
  test("a flag", () => {
    withProject((project, isKept) => {
      expect(isKept()).toBe(true);
      project.flags = ["--timeout=60000", "--randomize", "--seed", "3"];
      expect(isKept()).toBe(true);
      for (const flags of [
        ["--define=LIMIT:undefined"],
        ["--define", "LIMIT:undefined"],
        ["--coverage"],
        ["--jsx-factory=h"],
        ["--conditions=own"],
      ]) {
        project.flags = flags;
        expect(isKept(), flags.join(" ")).toBe(false);
      }
    });
  }, 120_000);
  test("a setting or a variable", () => {
    withProject((project, isKept) => {
      for (const settings of [
        'jsx = "react"\n',
        '[define]\nLIMIT = "undefined"\n',
        "[test]\ncoverage = true\n",
      ]) {
        project.write("app/bunfig.toml", settings);
        expect(isKept(), settings).toBe(false);
      }
      project.write("app/bunfig.toml", "[test]\nrandomize = true\n");
      expect(isKept()).toBe(true);
      expect(isKept({ BUN_OPTIONS: "--define=LIMIT:undefined" })).toBe(false);
    });
  }, 120_000);
});
test("a test file runs each time where nobody can tell which modules it asks for", () => {
  const project = new Project({
    "package.json": "{}",
    "app/src/one.ts": is("one"),
    "node_modules/loader/index.js": "exports.load = (path) => require(path);",
    "app/test/made.test.ts": `${imports}const name = "one";\ntest("is", async () => expect((await import(\`../src/\${name}\`)).is).toBe("one"));\n`,
    "app/test/missing.test.ts": `${imports}const name = "two";\ntest("is", () => expect(() => require(\`../src/\${name}\`)).toThrow());\n`,
    "app/test/through.test.ts": `${imports}import { load } from "loader";\ntest("is", () => expect(load(\`\${import.meta.dir}/../src/one.ts\`).is).toBe("one"));\n`,
    "app/test/copy.test.ts": `${imports}test("is", async () => expect((await import("../src/one.ts?first")).is).toBe("one"));\n`,
    "app/test/copied.test.ts": `${imports}import { load } from "loader";\nimport { is } from "../src/one";\ntest("is", () => expect(load(\`\${import.meta.dir}/../src/one.ts?first\`).is).toBe(is));\n`,
    "app/test/plain.test.ts": `${imports}import { is } from "../src/one";\ntest("is", () => expect(is).toBe("one"));\n`,
  });
  try {
    expect(project.run()).toMatchObject({
      ran: ["copied", "copy", "made", "missing", "plain", "through"],
      failed: [],
    });
    const again = project.run();
    expect(again, again.said).toMatchObject({
      ran: ["copied", "copy", "made", "missing", "through"],
      kept: ["plain"],
    });
    expect(again.said).toContain("by a name that is made in the run");
    expect(again.said).toContain("it loaded app/src/one.ts, and no import shows that");
    expect(again.said).toContain("it loaded app/src/one.ts?first, and no import shows that");
  } finally {
    project.remove();
  }
}, 60_000);
/** Each test file twice. Bun keeps what it found for the first one in a process, so the recorder sees less for the second. */
const twice = (names: string[]) => names.flatMap((name) => [name, `${name}2`]).sort();
const WITH_PLACES: Record<string, string> = {
  "package.json": "{}",
  "app/package.json": '{"name":"app"}',
  "app/tsconfig.json": '{"extends":"./base.json"}',
  "app/base.json":
    '{"compilerOptions":{"paths":{"@/*":["./src/*"],"~/*":["./src/first/*","./src/second/*"]}}}',
  "app/src/one.ts": is("ts"),
  "app/src/two.tsx": is("tsx"),
  "app/src/three.js": is("js"),
  "app/src/dir/index.js": is("index.js"),
  "app/src/folder/index.ts": is("folder"),
  "app/src/alias.ts": is("alias"),
  "app/src/far/there.ts": is("there"),
  "app/src/first/more.ts": is("more"),
  "app/src/second/both.ts": is("second"),
  "app/src/empty/more.ts": is("more"),
  "app/src/tries.ts":
    'export const is = await import("./empty").then(() => "there", () => "missing");\n',
  "app/src/useful.ts": 'export { is } from "pkg";\n',
  "node_modules/pkg/package.json": '{"name":"pkg","main":"i.js"}',
  "node_modules/pkg/i.js": 'exports.is = "pkg";',
  ...Object.fromEntries(
    Object.entries(TESTS).flatMap(([name, text]) =>
      twice([name]).map((one) => [`app/test/${one}.test.ts`, text])
    )
  ),
};
const FAR = { "app/src/far/alias.ts": is("far") };
const SETTINGS = '{"compilerOptions":{"paths":{"@/*":["../src/far/*"]}}}';
/** Files that come and go, and the test files that end otherwise then. */
const COME_AND_GO: Record<string, { to: Edit["to"]; fails: string[] }> = {
  "one.tsx beside one.ts": { to: { "app/src/one.tsx": is("tsx") }, fails: ["one"] },
  "one.js beside one.ts": { to: { "app/src/one.js": is("js") }, fails: [] },
  "two.ts beside two.tsx": { to: { "app/src/two.ts": is("ts") }, fails: [] },
  "two.ts for two.tsx": {
    to: { "app/src/two.tsx": null, "app/src/two.ts": is("ts") },
    fails: ["two"],
  },
  "three.ts beside three.js": { to: { "app/src/three.ts": is("ts") }, fails: ["three"] },
  "a file with no ending": { to: { "app/src/one": is("none") }, fails: ["one"] },
  "index.ts beside index.js": { to: { "app/src/dir/index.ts": is("index.ts") }, fails: ["dir"] },
  "a file with the name of a folder": {
    to: { "app/src/folder.ts": is("file") },
    fails: ["folder"],
  },
  "a folder with the name of a module": { to: { "app/src/one/index.ts": is("folder") }, fails: [] },
  "package.json in a folder": {
    to: { "app/src/dir/package.json": '{"main":"./other.js"}', "app/src/dir/other.js": is("main") },
    fails: ["dir"],
  },
  "package.json on the way up that gives a package": {
    to: { "app/src/package.json": '{"name":"pkg","exports":{".":"./one.ts"}}' },
    fails: ["useful"],
  },
  "tsconfig.json on the way up": {
    to: { "app/test/tsconfig.json": SETTINGS, ...FAR },
    fails: ["alias", "both", "list", "glob"],
  },
  "jsconfig.json on the way up": {
    to: { "app/test/jsconfig.json": SETTINGS, ...FAR },
    fails: ["alias", "both", "list", "glob"],
  },
  "settings that others take over": {
    to: {
      "app/base.json":
        '{"compilerOptions":{"paths":{"@/*":["./src/far/*"],"~/*":["./src/second/*"]}}}',
      ...FAR,
    },
    fails: ["alias", "list", "glob"],
  },
  "a nearer package": {
    to: { "app/node_modules/pkg/index.js": 'exports.is = "nearer";' },
    fails: ["pkg", "useful"],
  },
  "a package beside the module that asks for it": {
    to: { "app/src/node_modules/pkg/index.js": 'exports.is = "nearest";' },
    fails: ["useful"],
  },
  "a module that was missing": {
    to: { "app/src/far/later.ts": is("later") },
    fails: ["later", "list", "glob"],
  },
  "a module at the first of two places": {
    to: { "app/src/first/both.ts": is("first") },
    fails: ["both"],
  },
  "a first index in a folder": { to: { "app/src/empty/index.ts": is("index") }, fails: ["tries"] },
  "a file that nobody asks for": { to: { "app/src/spare.ts": is("spare") }, fails: [] },
};

describe("files that come and go", () => {
  let project: Project;
  beforeAll(() => {
    project = new Project(WITH_PLACES, 1);
    expect(project.run()).toMatchObject({ ran: twice(Object.keys(TESTS)), failed: [] });
  }, 60_000);
  afterAll(() => project.remove());

  test.each(Object.entries(COME_AND_GO))(
    "%s",
    (_, { to, fails }) => {
      for (const [path, text] of Object.entries(to)) project.write(path, text);
      try {
        const failing = project.failing();
        expect(failing).toEqual(twice(fails));
        const { holds, said } = project.status();
        expect(
          holds.filter((name) => failing.includes(name)),
          said
        ).toEqual([]);
      } finally {
        for (const path of Object.keys(to)) project.write(path, WITH_PLACES[path] ?? null);
      }
      const back = project.status();
      expect(back.holds, `everything is as it was\n${back.said}`).toEqual(
        twice(Object.keys(TESTS))
      );
    },
    60_000
  );
});

test.each([
  [1, ["many", "more"], ""],
  [2, ["many", "more"], ""],
  [2, ["many", "more"], "seed = 3\n"],
  [2, ["many"], ""],
  [2, ["many"], "seed = 3\n"],
])(
  "with --parallel=%d, the tests of %j stay shuffled and give the same result when they run again, with the setting %j",
  (workers, files, seed) => {
    const tests = [..."abcdefgh"].map((name) => `test("${name}", () => expect(1).toBe(1));\n`);
    const project = new Project(
      {
        "package.json": "{}",
        "app/package.json": "{}",
        "app/bunfig.toml": `[test]\nrandomize = true\n${seed}`,
        ...Object.fromEntries(
          files.map((file) => [`app/test/${file}.test.ts`, `${imports}${tests.join("")}`])
        ),
      },
      workers
    );
    try {
      const { ran, said } = project.run();
      expect(ran).toEqual(files);
      for (const file of files) {
        const [shown = ""] = said.split(`test/${file}.test.ts:\n`)[1]!.split("\n\n");
        const order = [...shown.matchAll(/^\(pass\) (\w)/gm)].map(([, name]) => name).join("");
        expect(order).toHaveLength(tests.length);
        expect(order).not.toBe("abcdefgh");
      }
      const again = project.check();
      expect(again.said).toContain(
        `${files.length} units that hold ran again, and 0 gave something else`
      );
      expect(again.exitCode).toBe(0);
    } finally {
      project.remove();
    }
  },
  60_000
);

test.each([
  ["--config=other.toml", true],
  ["-c=other.toml", false],
])(
  "the settings that %s names are those that Bun reads",
  (flag, isRead) => {
    const project = new Project({
      "package.json": "{}",
      "app/package.json": "{}",
      "app/other.toml": '[test]\npreload = ["./test/setup.ts"]\n',
      "app/test/setup.ts": "globalThis.isSetUp = true;\nexport {};\n",
      "app/test/set.test.ts": `${imports}test("set", () => expect("isSetUp" in globalThis).toBe(${isRead}));\n`,
    });
    project.flags = [flag];
    try {
      expect(project.run()).toMatchObject({ ran: ["set"], failed: [] });
      const again = project.run();
      expect(again.kept, again.said).toEqual(isRead ? ["set"] : []);
    } finally {
      project.remove();
    }
  },
  60_000
);

test("the directory in which `bun test` runs counts", () => {
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/where.test.ts": `${imports}test("where", () => expect(process.cwd()).toEndWith("/app"));\n`,
  });
  try {
    expect(project.run()).toMatchObject({ ran: ["where"], failed: [] });
    const again = project.run();
    expect(again.kept, again.said).toEqual(["where"]);
    project.in = ".";
    expect(project.run().failed).toEqual(["where"]);
  } finally {
    project.remove();
  }
}, 60_000);

test("test files start once the engine says that no more come now, and not before", async () => {
  const project = new Project(PROJECT);
  const plugin = join(import.meta.dir, "bun-test-plugin.ts");
  project.write("bin/bun", '#!/bin/sh\n: > "$STARTED"\n');
  chmodSync(join(project.root, "bin/bun"), 0o755);
  /** Whether `bun test` starts for these test files while the engine goes on with other questions for so long. */
  const starts = async (isSaid: boolean, ms: number) => {
    const started = join(project.root, "started");
    const child = Bun.spawn([process.execPath, plugin, "--in", "app"], {
      cwd: project.root,
      env: { PATH: `${project.root}/bin:${process.env.PATH}`, STARTED: started },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "ignore",
    });
    const say = (message: unknown) => {
      child.stdin.write(`${JSON.stringify(message)}\n`);
      child.stdin.flush();
    };
    say({ answer: { questions: [{ units: null }] } });
    // Its first line says what it is, and the second one answers.
    const lines = child.stdout.getReader();
    for (let heard = 0; heard < 2; )
      heard += (await lines.read()).value?.filter((byte) => byte === 10).length ?? 2;
    say({ run: { id: 1, units: ALL.map((name) => ({ unit: `app/test/${name}.test.ts` })) } });
    if (isSaid) say({ all_out: null });
    for (const end = performance.now() + ms; performance.now() < end && !existsSync(started); ) {
      say({ answer: { questions: [] } });
      await Bun.sleep(50);
    }
    child.kill();
    await child.exited;
    const is = existsSync(started);
    rmSync(started, { force: true });
    return is;
  };
  expect({ said: await starts(true, 20_000), before: await starts(false, 2_000) }).toEqual({
    said: true,
    before: false,
  });
  project.remove();
}, 60_000);

test("what somebody changes while test files run is not taken for what an earlier one had", async () => {
  const waits =
    'while (!(await Bun.file(import.meta.dir + "/go").exists())) await Bun.sleep(50);';
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/src/used.ts": "export function used() { return 1; }\n",
    "app/src/data.json": '{ "is": 1 }\n',
    "app/test/first.test.ts": `${imports}import { used } from "../src/used";\nimport data from "../src/data.json";\ntest("first", () => expect(used() + data.is).toBe(2));\n`,
    "app/test/second.test.ts": `${imports}import data from "../src/data.json";\ntest("second", async () => { ${waits} expect(data.is).toBe(1); }, 30_000);\n`,
  });
  // The files have to be older than the run by the clock of the file system.
  await Bun.sleep(50);
  const scratch = join(project.root, "../scratch");
  const plugin = join(import.meta.dir, "bun-test-plugin.ts");
  const child = Bun.spawn(["bun", plugin, "--in", "app", "--", "--parallel=2"], {
    cwd: project.root,
    env: { PATH: process.env.PATH, TMPDIR: scratch },
    stdin: "pipe",
    stdout: "pipe",
    stderr: "ignore",
  });
  const say = (message: unknown) => {
    child.stdin.write(`${JSON.stringify(message)}\n`);
    child.stdin.flush();
  };
  const units = ["first", "second"].map((name) => ({ unit: `app/test/${name}.test.ts` }));
  say({ answer: { questions: [{ units: null }] } });
  say({ run: { id: 1, units } });
  say({ all_out: null });
  const hasFirst = () =>
    readdirSync(scratch).some((name) =>
      existsSync(join(scratch, name, "told/app%2Ftest%2Ffirst.test.ts"))
    );
  while (!hasFirst()) await Bun.sleep(50);
  // By then the plug-in has read what the first one had.
  await Bun.sleep(2_000);
  project.write("app/src/data.json", '{ "is": 2 }\n');
  project.write("app/src/used.ts", "export function used() { return 2; }\n");
  say({ answer: { questions: [{ own: ["project", ""] }] } });
  await Bun.sleep(500);
  project.write("app/test/go", "");
  let heard = "";
  for await (const bytes of child.stdout) {
    heard += new TextDecoder().decode(bytes);
    if (heard.includes('{"done":1}')) child.stdin.end();
  }
  project.remove();
  const lines = heard
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  const ran = lines.flatMap(({ ran }) => (ran ? [ran] : []));
  const changed = "somebody changed a module while the test files ran";
  expect(ran.map(({ ended, complete }) => [ended, complete])).toEqual([
    ["done", changed],
    ["done", changed],
  ]);
  const asked: unknown[] = lines.flatMap(({ shared, ran }) => (shared ?? ran)?.asked ?? []);
  const data = asked.filter((one) => JSON.stringify(one).includes("data.json"));
  expect(data.length).toBeGreaterThan(0);
  expect(data).toEqual(data.map(() => ({ file: "app/src/data.json" })));
}, 90_000);

test("a flag behind a bare `--parallel` counts", () => {
  const tests = [..."abcdefgh"].map((name) => `test("${name}", () => expect(1).toBe(1));\n`);
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/many.test.ts": `${imports}${tests.join("")}`,
  });
  project.flags = ["--parallel", "--seed=3"];
  try {
    const { ran, said } = project.run();
    expect(ran).toEqual(["many"]);
    const order = [...said.matchAll(/^\(pass\) (\w)/gm)].map(([, name]) => name).join("");
    expect(order).toHaveLength(tests.length);
    expect(order).not.toBe("abcdefgh");
    const again = project.run();
    expect(again.kept, again.said).toEqual(["many"]);
    project.flags = ["--parallel", "--seed=4"];
    expect(project.run().ran).toEqual(["many"]);
  } finally {
    project.remove();
  }
}, 60_000);

test("the result has one line for each test, named as `bun test` names it", () => {
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/names.test.ts": `import { describe, test } from "bun:test";
test("a\\n(pass) b", () => {});
test.skip("c", () => {});
test.todo("d", () => {});
describe("outer > one", () => {
  describe("inner", () => test("e", () => {}));
  test("f", () => {});
});
`,
  });
  try {
    const { ran, said } = project.run();
    expect(ran).toEqual(["names"]);
    const lines = ["a\\n(pass) b", "outer > one > f", "outer > one > inner > e"];
    expect(project.report("names").split("\n").sort()).toEqual(
      ["", ...lines.map((name) => `(pass) ${name}`), "(skip) c", "(todo) d"].sort()
    );
    expect(said).toMatch(/^\(pass\) outer > one > inner > e/m);
  } finally {
    project.remove();
  }
}, 60_000);

test("the slowest file is the second of its worker and tests stay shuffled where the project shuffles both", () => {
  const quick = Array.from({ length: 16 }, (_, i) => `quick${i}`);
  const says = (name: string, wait: number) =>
    `${imports}import "../src/all";\nconsole.log("loads ${name}", process.pid, Date.now());\nfor (const one of "abcdefgh") test(one, async () => { await Bun.sleep(${wait}); console.log("at ${name}", one); expect(1).toBe(1); });\n`;
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/bunfig.toml": "[test]\nrandomize = true\n",
    "app/src/all.ts": "globalThis.all = 1;\nexport {};\n",
    "app/test/slow.test.ts": says("slow", 300),
    ...Object.fromEntries(quick.map((name) => [`app/test/${name}.test.ts`, says(name, 25)])), // so that the second worker is up before the first is through with all of them
  });
  try {
    project.run();
    // On a busy machine it can be a quick one, which waited for its worker.
    const slowest = project.slowest();
    project.write("app/src/all.ts", "globalThis.all = 2;\nexport {};\n");
    const { ran, said } = project.run();
    expect(ran).toHaveLength(17);
    const at = [...said.matchAll(/^at (\S+) (\w)$/gm)].map(([, name, one]) => ({
      name: name!,
      one: one!,
    }));
    expect(at).toHaveLength(17 * 8);
    // Bun shows what a file says when that file is through, so the lines are in another order than the starts.
    const loads = [...said.matchAll(/^loads (\S+) (\d+) (\d+)$/gm)]
      .map(([, name, worker, at]) => ({ name, worker, at: Number(at) }))
      .sort((a, b) => a.at - b.at);
    const order = (of: string) =>
      at
        .filter(({ name }) => name === of)
        .map(({ one }) => one)
        .join("");
    expect(quick.filter((name) => order(name) !== "abcdefgh").length).toBeGreaterThan(8);
    const { worker } = loads.find(({ name }) => name === slowest)!;
    expect(
      loads.filter((one) => one.worker === worker).findIndex(({ name }) => name === slowest),
      said
    ).toBe(1);
  } finally {
    project.remove();
  }
}, 90_000);

test.each([
  ["no directory for what it writes", { TMPDIR: "nowhere" }, "nowhere"],
  ["no `bun`", { PATH: "/nowhere" }, 'not found in $PATH: "bun"'],
])(
  "the plug-in ends where there is %s, so that the engine doesn't wait for it, and leaves nothing behind",
  async (_, variables, why) => {
    const project = new Project(PROJECT);
    const scratch = join(project.root, "scratch");
    mkdirSync(scratch);
    const plugin = join(import.meta.dir, "bun-test-plugin.ts");
    const child = Bun.spawn([process.execPath, plugin, "--in", "app"], {
      cwd: project.root,
      env: { PATH: process.env.PATH, TMPDIR: scratch, ...variables },
      stdin: "pipe",
      stderr: "pipe",
      timeout: 20_000,
    });
    // The engine keeps this pipe open.
    child.stdin.write(
      '{"run":{"id":1,"units":[{"unit":"app/test/a.test.ts"}]}}\n{"all_out":null}\n'
    );
    child.stdin.flush();
    const said = await new Response(child.stderr).text();
    await child.exited;
    const left = readdirSync(scratch);
    project.remove();
    expect({ exitCode: child.exitCode, said, left }).toEqual({
      exitCode: 2,
      said: expect.stringContaining(why),
      left: [],
    });
  },
  30_000
);

test("a program that a test left behind does not hold up the run", () => {
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/leaves.test.ts": `${imports}import { writeFileSync } from "node:fs";
test("leaves", () => {
  const left = Bun.spawn(["sleep", "100"], { stdio: ["ignore", "inherit", "inherit"] });
  left.unref();
  writeFileSync(process.env.TMPDIR + "/left", String(left.pid));
});
`,
  });
  const began = performance.now();
  try {
    const { ran, failed, said } = project.run();
    expect({ ran, failed }).toEqual({ ran: ["leaves"], failed: [] });
    expect(said).toContain("(pass) leaves");
    expect(performance.now() - began).toBeLessThan(60_000);
  } finally {
    project.end("left");
    project.remove();
  }
}, 150_000);

test.each(["--bail", "--changed=HEAD", "--path-ignore-patterns=x", "--shard=1/2"])(
  "%s is refused, since it leaves out test files",
  (flag) => {
    const project = new Project(PROJECT);
    project.flags = [flag];
    const { ran, said, exitCode } = project.run();
    project.remove();
    expect({ ran, said, isWell: exitCode === 0 }).toEqual({
      ran: [],
      said: expect.stringContaining(`${flag.split("=")[0]} leaves out test files`),
      isWell: false,
    });
  },
  30_000
);

test("a file that is named by its path is a test file, whatever it is called, and no file at all is a failure", () => {
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/good.test.ts": `${imports}test("good", () => {});\n`,
    "app/test/odd.ts": `${imports}test("odd", () => expect(1).toBe(1));\n`,
    "app/test/top.ts": `${imports}test("one", () => {});\nthrow new Error("top");\n`,
  });
  const states = (...flags: string[]) => {
    project.flags = flags;
    const { said, exitCode } = project.run();
    return [exitCode, ...said.matchAll(/^(?:ran|failed|kept) +\S+(?=:)/gm)].map(String).sort();
  };
  try {
    expect(states("./test/odd.ts")).toEqual(["0", "ran       app/test/odd.ts"]);
    expect(states("./test/odd.ts")).toEqual(["0", "kept      app/test/odd.ts"]);
    expect(states("./test/top.ts", "./test/good.test.ts")).toEqual([
      "1",
      "failed    app/test/top.ts",
      "ran       app/test/good.test.ts",
    ]);
    for (const none of ["test/odd.ts", "nowhere"]) expect(states(none)).not.toContain("0");
  } finally {
    project.remove();
  }
}, 60_000);

test("a set of files that finds none ends the run, except where `bun test` is content with none", () => {
  const files = {
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/good.test.ts": `${imports}test("good", () => {});\n`,
  };
  const project = new Project({ ...files, "sets.json": "[]" });
  project.sets = "sets.json";
  const run = (...args: string[]) => {
    const sets = [
      { name: "one", in: "app", args: [] },
      { name: "none", in: "app", args: ["nowhere", ...args] },
    ];
    project.write("sets.json", JSON.stringify(sets));
    const { said, exitCode } = project.run();
    return [exitCode !== 0, said.includes("none: no test file is there")];
  };
  try {
    expect(run()).toEqual([true, true]);
    expect(run("--pass-with-no-tests")).toEqual([false, false]);
  } finally {
    project.remove();
  }
}, 60_000);

test("a test file that loads a module once more from outside the project runs each time", () => {
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/made.test.ts": `${imports}import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
test("made", async () => {
  const at = mkdtempSync(tmpdir() + "/made-");
  writeFileSync(at + "/made.ts", "export const made = 1;\\n");
  expect((await import(at + "/made.ts?1")).made).toBe(1);
  rmSync(at, { recursive: true });
});
`,
  });
  try {
    for (const _ of [1, 2]) {
      const { ran, failed, exitCode } = project.run();
      expect({ ran, failed, exitCode }).toEqual({ ran: ["made"], failed: [], exitCode: 0 });
    }
  } finally {
    project.remove();
  }
}, 60_000);

describe("several sets of one project", () => {
  // `a` is in both sets, and ends as the preload of its set says.
  const FILES: Record<string, string> = {
    "package.json": "{}",
    "app/package.json": "{}",
    "app/src/a.ts": "export const a = () => 1;\n",
    "app/test/one.ts": "globalThis.preloaded = 1;\nexport {};\n",
    "app/test/two.ts": "globalThis.preloaded = 2;\nexport {};\n",
    "app/test/a.test.ts": `${imports}import { a } from "../src/a";\ntest("a", () => { console.log("preload", globalThis.preloaded); expect(a() + globalThis.preloaded).toBeLessThan(4); });\n`,
    "app/test/b.test.ts": `${imports}test("b", () => expect(process.cwd()).toEndWith("/app"));\n`,
  };
  const one = { name: "one", in: "app", args: ["--parallel=2", "--preload", "./test/one.ts"] };
  const two = { name: "two", in: "app", args: ["--preload", "./test/two.ts", "test/a.test.ts"] };
  const sets = (...given: unknown[]) => ({ "sets.json": JSON.stringify(given) });
  const all = ["one:a", "one:b", "two:a"];
  let project: Project;
  beforeAll(() => {
    project = new Project({ ...FILES, ...sets(one, two) });
    project.sets = "sets.json";
    const first = project.run();
    expect(first, first.said).toMatchObject({ ran: all, failed: [], exitCode: 0 });
    // What one set says stands together, below its name.
    const shown = first.said.split(/^== (?=\w+: bun test in )/m).slice(1);
    expect(
      shown.map((text) => [text.slice(0, 3), [...text.matchAll(/^preload \d$/gm)].join()]).sort()
    ).toEqual([
      ["one", "preload 1"],
      ["two", "preload 2"],
    ]);
  }, 60_000);
  afterAll(() => project.remove());

  const EDITS: Record<string, Pick<Edit, "to" | "runs" | "fails">> = {
    nothing: { to: {}, runs: [] },
    "a function that the file of both sets calls": {
      to: { "app/src/a.ts": "export const a = () => 1 + 0;\n" },
      runs: ["one:a", "two:a"],
    },
    "the preload of one set": {
      to: { "app/test/two.ts": "globalThis.preloaded = 3;\nexport {};\n" },
      runs: ["two:a"],
      fails: ["two:a"],
    },
    "a flag of one set": {
      to: sets({ ...one, args: ["--timeout=4000", ...one.args] }, two),
      runs: ["one:a", "one:b"],
    },
    "the number of workers of one set": {
      to: sets({ ...one, args: ["--parallel=1", ...one.args.slice(1)] }, two),
      runs: [],
    },
    "the directory of one set": {
      to: sets({ ...one, in: ".", args: ["--preload", "./app/test/one.ts"] }, two),
      runs: ["one:a", "one:b"],
      fails: ["one:b"],
    },
    "one more set": {
      to: sets(one, two, { ...one, name: "three" }),
      runs: ["three:a", "three:b"],
    },
    "the order of the sets": { to: sets(two, one), runs: [] },
  };
  test.each(Object.entries(EDITS))(
    "%s",
    (_, { to, runs, fails = [] }) => {
      for (const [path, text] of Object.entries(to)) project.write(path, text);
      try {
        const { ran, failed, said } = project.run();
        expect({ ran, failed }, said).toEqual({ ran: runs, failed: fails });
      } finally {
        for (const [path, text] of Object.entries({ ...FILES, ...sets(one, two) }))
          if (path in to) project.write(path, text);
      }
      const again = project.run();
      expect(again, again.said).toMatchObject({ ran: [], kept: all });
    },
    60_000
  );

  test("what the plug-in says of a set names the files that this set rests on", () => {
    const { said, exitCode } = project.checkBeside();
    expect(said).toMatch(/^[1-9]\d* files were changed, /m);
    expect(said).toMatch(/^[1-9]\d* answers were compared, and 0 changed without saying/m);
    expect(exitCode, said).toBe(0);
  }, 120_000);

  test("a set that is gone takes its results out of the run", () => {
    project.write("sets.json", JSON.stringify([two]));
    const { ran, kept, said } = project.run();
    expect({ ran, kept }, said).toEqual({ ran: [], kept: ["two:a"] });
    project.write("sets.json", JSON.stringify([one, two]));
  }, 30_000);

  test.each([
    ["no list", '{"name": "one"}'],
    ["no name", '[{"in": "app", "args": []}]'],
    ["a name with a colon", '[{"name": "a:b", "in": "app", "args": []}]'],
    ["a name with a null byte", '[{"name": "a\\u0000b", "in": "app", "args": []}]'],
    ["a name twice", JSON.stringify([one, { ...two, name: "one" }])],
    ["no arguments", '[{"name": "one", "in": "app"}]'],
    ["no JSON", "["],
  ])("a file with %s is refused", (_, text) => {
    const plugin = join(import.meta.dir, "bun-test-plugin.ts");
    project.write("bad.json", text);
    const { stderr, exitCode } = Bun.spawnSync(["bun", plugin, "--sets", "bad.json"], {
      cwd: project.root,
    });
    project.write("bad.json", null);
    expect({ exitCode, said: stderr.toString() }).toEqual({
      exitCode: 2,
      said: expect.stringMatching(/^--sets bad\.json: /),
    });
  });
});

test("the engine can still write to the pipe that the plug-in wrote to", () => {
  const project = new Project(PROJECT);
  // Where a pipe doesn't block, a full one refuses the engine's lines, and the engine ends there.
  project.around = ["sh", "-c", '{ "$@" 2>&1; cat /proc/self/fdinfo/1; } | cat', "sh"];
  const { said, ran } = project.run();
  const [, flags] = /^flags:\s+(\d+)$/m.exec(said)!;
  expect({ ran, isBlocking: !(Number.parseInt(flags!, 8) & constants.O_NONBLOCK) }).toEqual({
    ran: ALL,
    isBlocking: true,
  });
  project.remove();
});

test("the arguments of `bun test` stand after `--`, which Bun takes away where it is the first argument", () => {
  const project = new Project(PROJECT);
  const isRefused = (...given: string[]) =>
    Bun.spawnSync(["bun", join(import.meta.dir, "bun-test-plugin.ts"), ...given], {
      cwd: project.root,
    })
      .stderr.toString()
      .startsWith("usage:");
  expect({
    first: isRefused("--", "app/test"),
    later: isRefused("--in", "app", "--", "test"),
    missing: isRefused("--in", "app", "test"),
    misspelt: isRefused("--im", "app", "--", "test"),
    "beside sets": isRefused("--sets", "sets.json", "--", "test"),
  }).toEqual({ first: false, later: false, missing: true, misspelt: true, "beside sets": true });
  project.remove();
}, 30_000);

test("an error outside of every test fails its file, and no other", () => {
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/good.test.ts": `${imports}test("good", () => {});\n`,
    "app/test/none.test.ts": "export {};\n",
    "app/test/top.test.ts": `${imports}test("one", () => {});\nthrow new Error("top");\n`,
    "app/test/late.test.ts":
      'import { afterAll, test } from "bun:test";\ntest("one", () => {});\nafterAll(() => { throw new Error("late"); });\n',
    "app/test/lost.test.ts": `${imports}import "./not-there";\ntest("one", () => {});\n`,
    "app/test/leaves.test.ts": `${imports}test("one", () => process.exit(0));\n`,
  });
  try {
    const bad = ["late", "leaves", "lost", "top"];
    expect(project.run()).toMatchObject({
      ran: ["good", ...bad, "none"].sort(),
      failed: bad,
      exitCode: 1,
    });
    expect(project.run()).toMatchObject({ kept: ["good", "none"], failed: bad, exitCode: 1 });
    project.write("app/test/not-there.ts", "export {};\n");
    expect(project.run()).toMatchObject({ failed: bad.filter((name) => name !== "lost") });
  } finally {
    project.remove();
  }
}, 60_000);

test("a test file that `bun test` never came to fails, also where it ends well", () => {
  const files = {
    "package.json": "{}",
    "app/package.json": "{}",
    "app/test/first.test.ts": `${imports}test("leaves", () => process.exit(0));\n`,
    "app/test/second.test.ts": `${imports}test("fails", () => expect(1).toBe(2));\n`,
  };
  const project = new Project(files, 1);
  try {
    expect(project.run()).toMatchObject({ failed: ["first", "second"], exitCode: 1 });
    project.write("app/test/first.test.ts", `${imports}test("named", () => {});\n`);
    project.write("app/test/second.test.ts", `${imports}test("other", () => {});\n`);
    // A file in which the pattern names no test came to its end all the same.
    project.flags = ["-t", "named"];
    expect(project.run()).toMatchObject({ ran: ["first", "second"], failed: [], exitCode: 0 });
  } finally {
    project.remove();
  }
}, 60_000);

test("a module so large that Bun keeps what it made of it counts as any other", () => {
  const spare = Array.from(
    { length: 2000 },
    (_, i) => `function spare${i}(x) { return x + ${i}; }\n`
  );
  const project = new Project({
    "package.json": "{}",
    "app/package.json": "{}",
    "app/src/large.ts": `export function used() { return 1; }\n${spare.join("")}`,
    "node_modules/large/index.js": `exports.two = () => 2;\n${spare.join("")}`,
    "app/test/large.test.ts": `${imports}import { two } from "large";\nimport { used } from "../src/large";\ntest("large", () => expect(used() + two()).toBe(3));\n`,
  });
  const edit = (path: string, from: string, to: string) => {
    const at = join(project.root, path);
    project.write(path, readFileSync(at, "utf8").replace(from, to));
    const { kept, failed } = project.run();
    return [...kept.map((name) => `kept ${name}`), ...failed.map((name) => `failed ${name}`)];
  };
  try {
    expect(project.run()).toMatchObject({ ran: ["large"], failed: [] });
    const made = readdirSync(project.transpiled);
    expect(made.length).toBeGreaterThanOrEqual(2);
    expect({
      nothing: edit("app/src/large.ts", "", ""),
      unused: edit("app/src/large.ts", "x + 7;", "x + 8;"),
      used: edit("app/src/large.ts", "return 1;", "return 2;"),
      back: edit("app/src/large.ts", "return 2;", "return 1;"),
      package: edit("node_modules/large/index.js", "() => 2;", "() => 3;"),
    }).toEqual({
      nothing: ["kept large"],
      unused: ["kept large"],
      used: ["failed large"],
      back: ["kept large"],
      package: ["failed large"],
    });
    // Two files without content that count as too much together: the one that was used longest ago goes.
    for (const [name, used] of [
      ["old", 1],
      ["new", Date.now() / 1000],
    ] as const) {
      const at = join(project.transpiled, name);
      writeFileSync(at, "");
      truncateSync(at, 300 * 2 ** 20);
      utimesSync(at, used, used);
    }
    project.write("app/test/large.test.ts", `${imports}test("large", () => {});\n`);
    expect(project.run()).toMatchObject({ ran: ["large"], failed: [] });
    const left = readdirSync(project.transpiled);
    expect(left).toContain("new");
    expect(left).not.toContain("old");
    expect(left).toEqual(expect.arrayContaining(made));
  } finally {
    project.remove();
  }
}, 120_000);
