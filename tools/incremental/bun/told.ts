// What the plug-in, its two preloads and the marks in a module have to agree on. The preloads load this file in each test file, so it stays small.

/** The global that holds which functions ran: `[module][function] = 1`. */
export const MARKS_GLOBAL = "__incremental_ran";
/** The global that is told each value whose `stack` somebody reads. */
export const PLACES_GLOBAL = "__incremental_places";

/** `new` of these with nothing does nothing else, as long as they are the engine's own. */
export const COLLECTIONS = ["Map", "Set", "WeakMap", "WeakSet"] as const;

/** The global by which the first preload hands this to the last one. */
export const RUN = Symbol.for("incremental-bun");
/** The modules of which every byte counts, as where code reads on which line something stands; `all` where nobody can say which these are. */
export type Places = "all" | string[];

/** What the preloads know of the test file that runs: the two paths for its end, which functions ran, and which pieces of its own text it took. */
export type Run = {
  mark: string | undefined;
  unit: string;
  told: string;
  ran: Uint8Array[];
  places: Set<string>;
};

/** What the recorder notes between two test files of a process: Bun looks at the next one before any code of ours can name it. It is no unit,
 *  so that look counts for none. Nothing of the project runs there: the plug-in hands Bun each of the project's preloads after its own. */
export const BETWEEN = `between.${process.pid}`;

/** What one test file says at its end. */
export type Told = {
  /** Each module in the memory of the process that this file used, as Bun names it. */
  modules: string[];
  /** Of each module with marks: its number in the list, and the functions that ran. */
  ran: [module: number, functions: number[]][];
  /** Code of the project read where in its text it stands. */
  places: Places;
};
/** One module of the list that the plug-in writes for the preloads: where its text with marks begins and ends in the file of texts. */
export type Marked = [path: string, functions: number, begin: number, end: number];

/** The path of a file from the root, where it is below it. */
export function below(root: string, path: string): string {
  return path.startsWith(`${root}/`) ? path.slice(root.length + 1) : path;
}

/** How the engine names the unit of a test file: by its path from the root, behind the name of its set where that has one. */
export function unitOf(root: string, set: string, path: string): string {
  return `${set && `${set}:`}${below(root, path)}`;
}

/** A unit's name as it stands in the path of a mark. */
export function markName(unit: string): string {
  return [...new TextEncoder().encode(unit)]
    .map((byte) => {
      const letter = String.fromCharCode(byte);
      return /[A-Za-z0-9._-]/.test(letter)
        ? letter
        : `%${byte.toString(16).toUpperCase().padStart(2, "0")}`;
    })
    .join("");
}
