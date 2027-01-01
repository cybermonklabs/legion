// What the plug-in, its two preloads and the marks in a module have to agree on. The preloads load this file in each test file, so it stays small.

/** The global that holds which functions ran: `[module][function] = 1`. */
export const MARKS_GLOBAL = "__incremental_ran";
/** The global that is told each value whose `stack` somebody reads. */
export const PLACES_GLOBAL = "__incremental_places";

/** What one test file says at its end. */
export type Told = {
  /** Each module in the memory of the process that this file used, as Bun names it. */
  modules: string[];
  /** Of each module with marks: its number in the list, and the functions that ran. */
  ran: [module: number, functions: number[]][];
  /** Code of the project read where in its text it stands. */
  places: boolean;
};
/** One module of the list that the plug-in writes for the preloads: where its text with marks begins and ends in the file of texts. */
export type Marked = [path: string, functions: number, begin: number, end: number];

/** The path of a test file from the root, as the engine names its unit. */
export function unitOf(path: string, root: string): string {
  return path.startsWith(`${root}/`) ? path.slice(root.length + 1) : path;
}

/** A unit's name as it stands in the path of a mark. */
export function markName(unit: string): string {
  return [...new TextEncoder().encode(unit)]
    .map((byte) => {
      const letter = String.fromCharCode(byte);
      return /[A-Za-z0-9._-]/.test(letter) ? letter : `%${byte.toString(16).toUpperCase().padStart(2, "0")}`;
    })
    .join("");
}
