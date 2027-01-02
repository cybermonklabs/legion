// A small project in which each test file depends on one thing that is no code of its own modules, and a change of each of those things.
//   [OTHER_BUN=<directory>] bun by-hand.ts [<first> <end>]
// makes the project, and shows that plain `bun test` turns exactly the named files red after each change.
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

export type Change = {
  name: string;
  /** The test files that plain `bun test` turns red. */
  red: string[];
  apply: (root: string) => void;
  environment?: Record<string, string>;
  flags?: string[];
};

/** A directory with another version of Bun; without it that change is left out, and the program says so. */
const OTHER_BUN = process.env["OTHER_BUN"];

const put = (root: string, path: string, text: string) => {
  mkdirSync(dirname(join(root, path)), { recursive: true });
  writeFileSync(join(root, path), text);
};
const replace = (root: string, path: string, from: string, to: string) => {
  const text = readFileSync(join(root, path), "utf8");
  if (!text.includes(from)) throw new Error(`${path} has no ${from}`);
  writeFileSync(join(root, path), text.replace(from, to));
};
const file = (imports: string, body: string) =>
  `import { expect, test } from "bun:test";\n${imports}\ntest("one", async () => {\n  ${body}\n});\n`;
const json = (value: unknown) => `${JSON.stringify(value, null, 2)}\n`;

const FILES: Record<string, string> = {
  "package.json": json({ name: "made", private: true, workspaces: ["packages/*"] }),
  "packages/lib/package.json": json({
    name: "@made/lib",
    version: "1.0.0",
    exports: { ".": "./src/one.ts" },
  }),
  "packages/lib/src/one.ts": 'export const which: string = "one";\n',
  "packages/lib/src/two.ts": 'export const which: string = "two";\n',
  "packages/app/package.json": json({ name: "@made/app", version: "1.0.0" }),
  "packages/app/tsconfig.json": json({
    compilerOptions: {
      jsx: "react-jsx",
      paths: { "#named": ["./src/named-a.ts"] },
    },
  }),
  "packages/app/bunfig.toml": '[test]\npreload = ["./src/before.ts"]\n',
  "packages/app/src/before.ts": 'Reflect.set(globalThis, "before", "set");\n',
  "packages/app/src/style.css": ".card { color: red; }\n",
  "packages/app/src/data.json": json({ limit: 3 }),
  "packages/app/src/read.json": json({ limit: 3 }),
  "packages/app/src/words.txt": "hello\n",
  "packages/app/src/named-a.ts": 'export const named: string = "a";\n',
  "packages/app/src/named-b.ts": 'export const named: string = "b";\n',
  "packages/app/src/list/a.txt": "a\n",
  "packages/app/src/far/index.ts": 'export const far: string = "index";\n',
  "packages/app/src/say.sh": "#!/bin/sh\necho said\n",
  "packages/app/src/first-effect.ts":
    'const list: string[] = (Reflect.get(globalThis, "effects") as string[] | undefined) ?? [];\nlist.push("first");\nReflect.set(globalThis, "effects", list);\n',
  "packages/app/src/second-effect.ts":
    'const list: string[] = (Reflect.get(globalThis, "effects") as string[] | undefined) ?? [];\nlist.push("second");\nReflect.set(globalThis, "effects", list);\n',
  "packages/app/src/effects.ts": 'import "./first-effect";\nimport "./second-effect";\n',
  "packages/app/src/gives.ts":
    'export const given: string = "given";\nexport const asked: string = "asked";\n',
  "node_modules/dep/package.json": json({ name: "dep", version: "1.0.0", main: "index.js" }),
  "node_modules/dep/index.js": 'module.exports = { version: "1" };\n',
  "node_modules/dep/other.js": 'module.exports = { version: "2" };\n',
  "node_modules/named/package.json": json({
    name: "named",
    version: "1.0.0",
    exports: { "./style.css": "./a.css" },
  }),
  "node_modules/named/a.css": "a {}\n",
  "node_modules/named/b.css": "b {}\n",
  "node_modules/react/package.json": json({ name: "react", version: "1.0.0" }),
  "node_modules/react/jsx-runtime.js": 'exports.jsx = () => "react";\n',
  "node_modules/react/jsx-dev-runtime.js": 'exports.jsxDEV = () => "react";\n',
  "packages/app/test/style.test.ts": file(
    'import { readFileSync } from "node:fs";',
    'expect(readFileSync(new URL("../src/style.css", import.meta.url), "utf8")).toContain("red");'
  ),
  "packages/app/test/data.test.ts": file(
    'import data from "../src/data.json";',
    "expect(data.limit).toBe(3);"
  ),
  "packages/app/test/read.test.ts": file(
    'import { join } from "node:path";',
    'expect((await Bun.file(join(import.meta.dir, "../src/read.json")).json()).limit).toBe(3);'
  ),
  "packages/app/test/text.test.ts": file(
    'import words from "../src/words.txt" with { type: "text" };',
    'expect(words).toBe("hello\\n");'
  ),
  "packages/app/test/exports.test.ts": file(
    'import { which } from "@made/lib";',
    'expect(which).toBe("one");'
  ),
  "packages/app/test/dep.test.ts": file('import dep from "dep";', 'expect(dep.version).toBe("1");'),
  "packages/app/test/lock.test.ts": file(
    'import { readFileSync } from "node:fs";',
    'expect(readFileSync(new URL("../../../bun.lock", import.meta.url), "utf8")).toContain("dep@1");'
  ),
  "packages/app/test/version.test.ts": file("", 'expect(Bun.version).toBe("' + Bun.version + '");'),
  "packages/app/test/variable.test.ts": file(
    "",
    'expect(process.env["MADE_MODE"] ?? "none").toBe("none");'
  ),
  "packages/app/test/listing.test.ts": file(
    'import { readdirSync } from "node:fs";',
    'expect(readdirSync(new URL("../src/list", import.meta.url))).toEqual(["a.txt"]);'
  ),
  "packages/app/test/missing.test.ts": file(
    "",
    'const found = await import("../src/optional" as string).then(() => true, () => false);\n  expect(found).toBe(false);'
  ),
  "packages/app/test/gone.test.ts": file(
    'import { far } from "../src/far";',
    'expect(far).toBe("index");'
  ),
  "packages/app/test/program.test.ts": file(
    'import { spawnSync } from "node:child_process";\nimport { fileURLToPath } from "node:url";',
    'expect(spawnSync(fileURLToPath(new URL("../src/say.sh", import.meta.url))).stdout?.toString()).toBe("said\\n");'
  ),
  "packages/app/test/order.test.ts": file(
    'import "../src/effects";',
    'expect(Reflect.get(globalThis, "effects")).toEqual(["first", "second"]);'
  ),
  "packages/app/test/paths.test.ts": file(
    'import { named } from "#named";',
    'expect(named).toBe("a");'
  ),
  "packages/app/test/preload.test.ts": file(
    "",
    'expect(Reflect.get(globalThis, "before")).toBe("set");'
  ),
  "packages/app/test/jsx.test.tsx": file(
    'const own = () => "own";',
    'expect(own()).toBe("own");\n  expect(String(<p />)).toBe("react");'
  ),
  "packages/app/test/link.test.ts": file(
    'import { readFileSync } from "node:fs";',
    'expect(readFileSync(new URL("../src/link.txt", import.meta.url), "utf8")).toBe("a\\n");'
  ),
  "packages/app/test/gives.test.ts": file(
    'import { asked, given } from "../src/gives";',
    'expect(given).toBe("given");\n  if (Math.PI < 3) console.log(asked);'
  ),
  "packages/app/test/resolve.test.ts": file(
    "",
    'expect(import.meta.resolve("named/style.css")).toEndWith("a.css");'
  ),
  "packages/app/test/alone.test.ts": file("", "expect(1 + 1).toBe(2);"),
};

/** The test files, from the directory of their package. */
export const TESTS = Object.keys(FILES)
  .filter((path) => path.includes("/test/"))
  .map((path) => path.replace("packages/app/", "./"));

export function make(root: string): void {
  for (const [path, text] of Object.entries(FILES)) put(root, path, text);
  chmodSync(join(root, "packages/app/src/say.sh"), 0o755);
  mkdirSync(join(root, "node_modules/@made"), { recursive: true });
  symlinkSync("../../packages/lib", join(root, "node_modules/@made/lib"));
  symlinkSync("list/a.txt", join(root, "packages/app/src/link.txt"));
  put(
    root,
    "bun.lock",
    json({
      lockfileVersion: 1,
      workspaces: { "": { name: "made" } },
      packages: { dep: ["dep@1.0.0", "", {}, ""] },
    })
  );
}

const app = (path: string) => `packages/app/${path}`;
export const CHANGES: Change[] = [
  {
    name: "a style sheet",
    red: ["style"],
    apply: (root) => replace(root, app("src/style.css"), "red", "blue"),
  },
  {
    name: "a data file that a test imports",
    red: ["data"],
    apply: (root) => replace(root, app("src/data.json"), "3", "4"),
  },
  {
    name: "a data file that a test reads",
    red: ["read"],
    apply: (root) => replace(root, app("src/read.json"), "3", "4"),
  },
  {
    name: "a file imported as text",
    red: ["text"],
    apply: (root) => put(root, app("src/words.txt"), "bye\n"),
  },
  {
    name: "`exports` in the package.json of a neighbour",
    red: ["exports"],
    apply: (root) => replace(root, "packages/lib/package.json", "one.ts", "two.ts"),
  },
  {
    name: "`main` in the package.json of a package",
    red: ["dep"],
    apply: (root) => replace(root, "node_modules/dep/package.json", "index.js", "other.js"),
  },
  {
    name: "the code of a package",
    red: ["dep"],
    apply: (root) => replace(root, "node_modules/dep/index.js", '"1"', '"9"'),
  },
  {
    name: "a package of the same name nearer by",
    red: ["dep"],
    apply: (root) => {
      put(
        root,
        app("node_modules/dep/package.json"),
        json({ name: "dep", version: "3.0.0", main: "i.js" })
      );
      put(root, app("node_modules/dep/i.js"), 'module.exports = { version: "3" };\n');
    },
  },
  {
    name: "the lockfile",
    red: ["lock"],
    apply: (root) => replace(root, "bun.lock", "dep@1", "dep@2"),
  },
  { name: "a variable", red: ["variable"], apply: () => {}, environment: { MADE_MODE: "other" } },
  ...(OTHER_BUN
    ? [
        {
          name: "Bun's version",
          red: ["version"],
          apply: () => {},
          environment: { PATH: `${OTHER_BUN}:${process.env["PATH"]}` },
        },
      ]
    : []),
  { name: "a listing", red: ["listing"], apply: (root) => put(root, app("src/list/b.txt"), "b\n") },
  {
    name: "a module that was missing",
    red: ["missing"],
    apply: (root) => put(root, app("src/optional.ts"), "export {};\n"),
  },
  {
    name: "a module that is gone",
    red: ["gone"],
    apply: (root) => rmSync(join(root, app("src/far/index.ts"))),
  },
  {
    name: "a file that the lookup of a module prefers",
    red: ["gone"],
    apply: (root) => put(root, app("src/far.ts"), 'export const far: string = "file";\n'),
  },
  {
    name: "a program that a test starts",
    red: ["program"],
    apply: (root) => replace(root, app("src/say.sh"), "said", "sung"),
  },
  {
    name: "the permission of that program",
    red: ["program"],
    apply: (root) => chmodSync(join(root, app("src/say.sh")), 0o644),
  },
  {
    name: "the order of two imports",
    red: ["order"],
    apply: (root) =>
      put(root, app("src/effects.ts"), 'import "./second-effect";\nimport "./first-effect";\n'),
  },
  {
    name: "`paths` in tsconfig.json",
    red: ["paths"],
    apply: (root) => replace(root, app("tsconfig.json"), "named-a", "named-b"),
  },
  {
    name: "`jsx` in tsconfig.json",
    red: ["jsx"],
    apply: (root) =>
      replace(root, app("tsconfig.json"), '"react-jsx"', '"react", "jsxFactory": "own"'),
  },
  {
    name: "the module that makes the elements",
    red: ["jsx"],
    apply: (root) => {
      for (const name of ["jsx-runtime", "jsx-dev-runtime"])
        replace(root, `node_modules/react/${name}.js`, '=> "react"', '=> "other"');
    },
  },
  {
    name: "where a name leads that a test asks for and does not load",
    red: ["resolve"],
    apply: (root) => replace(root, "node_modules/named/package.json", "a.css", "b.css"),
  },
  {
    name: "a value that a test takes from a module",
    red: ["gives"],
    apply: (root) => replace(root, app("src/gives.ts"), '= "given"', '= "taken"'),
  },
  {
    name: "a value that a test takes by a name from `paths`",
    red: ["paths"],
    apply: (root) => replace(root, app("src/named-a.ts"), '"a"', '"b"'),
  },
  {
    name: "a value that a test takes from the `index` of a directory",
    red: ["gone"],
    apply: (root) => replace(root, app("src/far/index.ts"), '"index"', '"other"'),
  },
  {
    name: "a value that a test takes from a neighbour",
    red: ["exports"],
    apply: (root) => replace(root, "packages/lib/src/one.ts", '"one"', '"other"'),
  },
  {
    name: "`preload` in bunfig.toml",
    red: ["preload"],
    apply: (root) => put(root, app("bunfig.toml"), "[test]\n"),
  },
  {
    name: "what a preload does",
    red: ["preload"],
    apply: (root) => replace(root, app("src/before.ts"), '"set"', '"reset"'),
  },
  {
    name: "where a link leads",
    red: ["link"],
    apply: (root) => {
      rmSync(join(root, app("src/link.txt")));
      symlinkSync("words.txt", join(root, app("src/link.txt")));
    },
  },
  {
    name: "an export that is gone and that nothing uses",
    red: ["gives"],
    apply: (root) =>
      replace(root, app("src/gives.ts"), "export const asked", "export const renamed"),
  },
  {
    name: "nothing that a test has to do with",
    red: [],
    apply: (root) => put(root, app("src/list2/b.txt"), "b\n"),
  },
];

/** The names of the test files that plain `bun test` turns red. */
export async function redIn(root: string, change?: Change): Promise<string[]> {
  const run = (path: string) =>
    Bun.spawn(["bun", "test", ...(change?.flags ?? []), path], {
      cwd: join(root, "packages/app"),
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: join(root, ".."),
        NO_COLOR: "1",
        ...change?.environment,
      },
      stdout: "ignore",
      stderr: "ignore",
    }).exited;
  const red: string[] = [];
  const waiting = [...TESTS];
  await Promise.all(
    [0, 1, 2, 3].map(async () => {
      for (let path = waiting.shift(); path; path = waiting.shift())
        if ((await run(path)) !== 0) red.push(path.replace(/^\.\/test\/|\.test\.tsx?$/g, ""));
    })
  );
  return red.sort();
}

if (import.meta.main) {
  const home = mkdtempSync(join(tmpdir(), "by-hand-"));
  let wrong = 0;
  const say = (name: string, wanted: string[], got: string[]) => {
    const isRight = wanted.join() === got.join();
    if (!isRight) wrong++;
    console.log(
      `${isRight ? "right" : "WRONG"}  ${name}: red ${got.join() || "nothing"}${isRight ? "" : `, wanted ${wanted.join() || "nothing"}`}`
    );
  };
  const first = join(home, "0");
  make(first);
  say("no change", [], await redIn(first));
  const [begin = "0", end = `${CHANGES.length}`] = process.argv.slice(2);
  const chosen = CHANGES.slice(Number(begin), Number(end));
  if (!OTHER_BUN) console.log("UNKNOWN: Bun's version, since OTHER_BUN names no other Bun");
  for (const [i, change] of chosen.entries()) {
    const root = join(home, `${i + 1}`);
    make(root);
    change.apply(root);
    say(change.name, change.red, await redIn(root, change));
  }
  rmSync(home, { recursive: true, force: true });
  console.log(`${chosen.length} changes, ${wrong} wrong`);
  process.exit(wrong ? 1 : 0);
}
