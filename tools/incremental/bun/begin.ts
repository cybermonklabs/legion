// The first preload of a run that the plug-in starts. Bun loads each preload anew for every test file under `--parallel` and `--isolate`.
//
// It says to the recorder where a test file begins, and gives Bun the modules of the project with a mark in each function.
import { existsSync, openSync, readFileSync, readSync } from "node:fs";
import { hearAsks, hearTexts } from "./hear";
import { BETWEEN, MARKS_GLOBAL, type Marked, markName, RUN, type Run, unitOf } from "./told";

const { INCREMENTAL_BUN_OPTIONS: options } = process.env;
if (options !== undefined) giveBack(options);
const { INCREMENTAL_MARK: mark, INCREMENTAL_BUN_ROOT: root, INCREMENTAL_BUN_SCRATCH: scratch, INCREMENTAL_BUN_UMASK: umask } = process.env;
if (root && scratch) {
  // A file before this one in the process can have left these two: Bun sets everything else back.
  process.title = "bun";
  process.umask(Number(umask));
  const unit = markName(unitOf(Bun.main, root));
  if (mark) {
    existsSync(`${mark}/end/${BETWEEN}`);
    existsSync(`${mark}/begin/${unit}`);
  }
  const run: Run = { mark, unit, told: `${scratch}/told/${unit}`, ran: [], places: new Set(), asks: new Map() };
  Object.defineProperty(globalThis, RUN, { value: run });
  Object.defineProperty(globalThis, MARKS_GLOBAL, { value: run.ran });
  hearTexts((places) => {
    for (const one of [places].flat()) run.places.add(one);
  });
  const modules = giveMarked(`${scratch}/marked`, run.ran);
  hearAsks(
    (module) => modules[module]![0],
    (from, name) => void run.asks.set(`${from}\0${name}`, [from, name]),
  );
}

/** Gives the variable back that was meant for the workers of `bun test` alone. A program that `Bun.spawn` starts without naming variables gets
 *  those that Bun read first, whatever code did to them since, so it has to name them here. */
function giveBack(options: string) {
  if (options) process.env.BUN_OPTIONS = options;
  else delete process.env.BUN_OPTIONS;
  delete process.env.INCREMENTAL_BUN_OPTIONS;
  const env = { ...process.env };
  for (const name of ["spawn", "spawnSync"] as const) {
    const apply = (start: Function, self: unknown, args: unknown[]) => {
      const at = Array.isArray(args[0]) ? 1 : 0;
      const given = typeof args[at] === "object" && args[at] !== null ? args[at] : {};
      if (!Reflect.get(given, "env")) args[at] = { ...given, env };
      return Reflect.apply(start, self, args);
    };
    Reflect.set(Bun, name, new Proxy(Bun[name], { apply }));
  }
}

function giveMarked(marked: string, ran: Uint8Array[]): Marked[] {
  const { filter, modules }: { filter: string; modules: Marked[] } = JSON.parse(readFileSync(`${marked}.json`, "utf8"));
  const numbers = new Map(modules.map(([path], module) => [path, module]));
  const texts = openSync(`${marked}.texts`, "r");
  Bun.plugin({
    name: "incremental",
    setup(build) {
      build.onLoad({ filter: new RegExp(filter) }, ({ path }) => {
        const file = path.replace(/\?.*$/s, "");
        const loader = file.endsWith("tsx") ? "tsx" : file.endsWith("ts") ? "ts" : "jsx";
        const module = numbers.get(file);
        // A file that came after the plug-in looked: the recorder sees that it is read, so its content counts.
        if (module === undefined) return { contents: readFileSync(file, "utf8"), loader };
        const [, functions, begin, end] = modules[module]!;
        ran[module] ??= new Uint8Array(functions);
        const text = new Uint8Array(end - begin);
        readSync(texts, text, 0, text.length, begin);
        // Bun takes bytes from here for one character each, so it gets a string.
        return { contents: new TextDecoder().decode(text), loader };
      });
    },
  });
  return modules;
}
