// What the plug-in, its two preloads and the marks in a module have to agree on. The preloads load this file in each test file, so it stays small.

/** The global that holds which functions ran: `[module][function] = 1`. */
export const MARKS_GLOBAL = "__incremental_ran";
/** The global that is told each value whose `stack` somebody reads. */
export const PLACES_GLOBAL = "__incremental_places";

/** The global that is told each name by which a module asks for another one, where only the run knows the name. */
export const ASKS_GLOBAL = "__incremental_asks";

/** The global by which the first preload hands this to the last one. */
export const RUN = Symbol.for("incremental-bun");
/** The modules of which every byte counts, as where code reads on which line something stands; `all` where nobody can say which these are. */
export type Places = "all" | string[];

/** What the preloads know of the test file that runs: the two paths for its end, which functions ran, which pieces of its own text it took, and by
 *  which names it asked for modules. */
export type Run = { mark: string | undefined; unit: string; told: string; ran: Uint8Array[]; places: Set<string>; asks: Map<string, [from: string, name: string]> };

/** What the recorder notes between two test files of a process: Bun looks at the next one before any code of ours can name it. It is no unit,
 *  so that look counts for none. Nothing of the project runs there: the plug-in hands Bun each of the project's preloads after its own. */
export const BETWEEN = `between.${process.pid}`;

/** What one test file says at its end. */
export type Told = {
  /** Each module in the memory of the process that this file used, as Bun names it. */
  modules: string[];
  /** Of each module with marks: its number in the list, and the functions that ran. */
  ran: [module: number, functions: number[]][];
  /** Code of the project read where in its text it stands, or changed what the analysis takes for the engine's own. */
  places: Places;
  /** Each name by which code asked for a module, where no import shows it, and the file from which it asked. */
  asks: [from: string, name: string][];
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
