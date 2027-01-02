// The changes of by-hand.ts under the engine: after each one, which test files run and which are kept.
//   INCREMENTAL_ENGINE=<incremental-engine> [OTHER_BUN=<directory>] bun by-hand-kept.ts [<control>]
// A kept file that plain `bun test` turns red is a result that is kept wrongly. Without a control there may be none; with one (controls.ts)
// there have to be three at least. Plain `bun test` says which files are red: run by-hand.ts first.
import { mkdirSync, mkdtempSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { CHANGES, type Change, make, TESTS } from "./by-hand";
import { copyPlugin } from "./controls";

const engine = process.env.INCREMENTAL_ENGINE;
if (!engine) throw new Error("INCREMENTAL_ENGINE has to name the program `incremental-engine`");
const [control] = process.argv.slice(2);
const home = mkdtempSync(join(tmpdir(), "by-hand-kept-"));
const root = join(home, "project");
for (const dir of ["home", "scratch", "plugin", "project"]) mkdirSync(join(home, dir));
const plugin = copyPlugin(join(home, "plugin"), control);
const all = TESTS.map((path) => path.replace(/^\.\/test\/|\.test\.tsx?$/g, "")).sort();

function run(change?: Change) {
  const env = {
    PATH: process.env.PATH ?? "",
    HOME: join(home, "home"),
    TMPDIR: join(home, "scratch"),
    ...change?.environment,
  };
  const given = ["HOME", "TMPDIR"].flatMap((name) => ["--give", name, "--plain", name]);
  const { stdout, stderr } = Bun.spawnSync(
    [
      engine!,
      "run",
      "--store",
      join(home, "store"),
      "--root",
      root,
      "--watch",
      "--accept",
      "plug-in",
      ...given,
      "--give",
      "MADE_MODE",
      "--",
      "bun",
      plugin,
      "--in",
      "packages/app",
      "--memory",
      join(home, "memory"),
      "--",
      "--parallel=4",
    ],
    { env }
  );
  const text = `${stdout}\n${stderr}`;
  const named = (word: string) =>
    [...text.matchAll(new RegExp(`^${word} +packages/app/test/(\\S+)\\.test\\.tsx?:`, "gm"))]
      .map(([, name]) => name!)
      .sort();
  return { ran: named("ran"), failed: named("failed"), kept: named("kept"), text };
}
/** The project as it was made, at the same place. */
function remake() {
  for (const name of readdirSync(root)) rmSync(join(root, name), { recursive: true, force: true });
  make(root);
}

remake();
const first = run();
if (first.ran.join() !== all.join())
  throw new Error(`not every file ran and passed at first:\n${first.text}`);
remake();
const again = run();
if (again.kept.join() !== all.join())
  throw new Error(`made anew, not every file was kept:\n${again.text}`);

let wrong = 0;
let other = 0;
let broken = 0;
for (const change of CHANGES) {
  remake();
  change.apply(root);
  const { ran, failed, kept, text } = run(change);
  const bad = change.red.filter((name) => kept.includes(name));
  wrong += bad.length;
  if (bad.length) broken++;
  // What ran has to end as in plain `bun test`, and each file has to be named once.
  const isOther =
    !bad.length &&
    (failed.join() !== change.red.join() ||
      [...ran, ...failed, ...kept].sort().join() !== all.join());
  if (isOther) other++;
  console.log(
    `${bad.length ? "KEPT WRONGLY" : isOther ? "OTHERWISE" : "right"}  ${change.name}: ${bad.length ? `${bad.join()} is red and was kept` : `red ${failed.join() || "nothing"}`}; ran ${ran.length + failed.length}, kept ${kept.length}`
  );
  if (isOther) console.log(text);
}
rmSync(home, { recursive: true, force: true });
console.log(
  `${control ? `control ${control}` : "the whole plug-in"}: ${CHANGES.length} changes, ${wrong} results kept wrongly in ${broken} changes, ${other} changes with another end`
);
process.exit(control ? (wrong >= 3 ? 0 : 1) : wrong || other ? 1 : 0);
