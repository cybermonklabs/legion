// The last preload of a run that the plug-in starts. Its `afterAll` is the last of a test file: it says to the recorder that the file ended,
// and then to the plug-in which modules the file had and which functions ran. A module that an earlier file of the process loaded comes from
// the memory of the process, so the recorder does not see that this file used it too.
import { afterAll } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import type { Told } from "./told";

type Run = { end: string; told: string; ran: Uint8Array[]; places: boolean };
const run: Run | undefined = Reflect.get(globalThis, Symbol.for("incremental-bun"));
if (run) {
  afterAll(() => {
    const ran: Told["ran"] = [];
    run.ran.forEach((marks, module) => {
      const functions: number[] = [];
      for (let at = marks.indexOf(1); at >= 0; at = marks.indexOf(1, at + 1)) functions.push(at);
      ran.push([module, functions]);
    });
    const said: Told = { modules: Object.keys(require.cache), ran, places: run.places };
    existsSync(run.end);
    // After the end: what this writes belongs to no test file.
    writeFileSync(run.told, JSON.stringify(said));
  });
}
