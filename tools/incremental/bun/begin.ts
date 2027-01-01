// The first preload of a run that the plug-in starts. Bun loads each preload anew for every test file under `--parallel` and `--isolate`.
//
// It says to the recorder where a test file begins, and gives Bun the modules of the project with a mark in each function.
import { existsSync, openSync, readFileSync, readSync } from "node:fs";
import { MARKS_GLOBAL, type Marked, markName, PLACES_GLOBAL, unitOf } from "./told";

const { INCREMENTAL_MARK: mark, INCREMENTAL_BUN_ROOT: root, INCREMENTAL_BUN_TOLD: told, INCREMENTAL_BUN_MARKS: marks, INCREMENTAL_BUN_UMASK: umask } = process.env;
if (mark && root && told) {
  // A file before this one in the process can have left these two: Bun sets everything else back.
  process.title = "bun";
  if (umask) process.umask(Number(umask));
  const unit = markName(unitOf(Bun.main, root));
  existsSync(`${mark}/begin/${unit}`);
  const ran: Uint8Array[] = [];
  const run = { end: `${mark}/end/${unit}`, told: `${told}/${unit}`, ran, places: false };
  Object.defineProperty(globalThis, Symbol.for("incremental-bun"), { value: run });
  Object.defineProperty(globalThis, MARKS_GLOBAL, { value: ran });
  Object.defineProperty(globalThis, PLACES_GLOBAL, {
    value: (of: unknown) => {
      if (typeof of === "object" && of !== null && "stack" in of && typeof of.stack === "string") run.places = true;
      return of;
    },
  });
  if (marks) giveMarked(marks, ran);
}

function giveMarked(marks: string, ran: Uint8Array[]) {
  const { filter, modules }: { filter: string; modules: Marked[] } = JSON.parse(readFileSync(`${marks}.json`, "utf8"));
  const numbers = new Map(modules.map(([path], module) => [path, module]));
  const texts = openSync(`${marks}.texts`, "r");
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
}
