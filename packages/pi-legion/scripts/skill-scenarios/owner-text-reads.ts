/**
 * The reads of an owner-cases arm's texts in the case's checkout (owner-cases.ts OWNER_TEXTS) that
 * a run's tool calls made, which owner-cases-score.ts ownerCases records on the run's row
 * (`ownerTextReads`): a path of one of the texts that a call names, and the shell, git and grep
 * arguments of a call that reach the texts or the case commit's history (`shellReads`,
 * `gitReaches`, `SEARCHES`).
 */
import path from "node:path";
import { OWNER_TEXTS } from "./owner-cases";
import { type RanCall, SHELL_COMMAND, shellSource, withoutBodies } from "./transcript";

/** The characters that end a path in what a call ran: space, quotes, and the shell's and a
 * `git show <rev>:<path>`'s separators. */
const PATH_END = /[\s"'`=:;|&<>(),]+/;
/** `named`, a path a call names, as a path from the checkout's root ("" for the root itself): one
 * under `checkout`, the directory the run's session started in, or a relative one, named from
 * `base`, the directory of the checkout the call runs in; undefined for a path outside the
 * checkout, and for a relative one where `base` is undefined, a call that runs outside it. */
function fromCheckout(
  named: string,
  checkout: string | undefined,
  base: string | undefined
): string | undefined {
  let relative: string | undefined;
  if (!named.startsWith("/")) relative = base === undefined ? undefined : `${base}/${named}`;
  else if (checkout !== undefined && (named === checkout || named.startsWith(`${checkout}/`)))
    relative = named.slice(checkout.length);
  if (relative === undefined) return undefined;
  const normal = path.posix.normalize(`./${relative}`).replace(/\/+$/, "");
  if (normal === ".." || normal.startsWith("../")) return undefined;
  return normal === "." ? "" : normal;
}
/** Whether a search of `named`, a path from `base` (fromCheckout), reads under a directory above
 * one of the arm's texts, the checkout's root among them: `named` up to its first segment that
 * holds a glob, which the shell would expand into the files under the segments before it. */
function searchesAboveOwnerTexts(
  named: string,
  checkout: string | undefined,
  base: string | undefined
): boolean {
  const segments = named.split("/");
  const glob = segments.findIndex((segment) => /[*?[]/.test(segment));
  const searched = glob < 0 ? named : segments.slice(0, glob).join("/") || ".";
  const relative = fromCheckout(searched, checkout, base);
  return (
    relative !== undefined &&
    OWNER_TEXTS.some((text) => relative === "" || text.startsWith(`${relative}/`))
  );
}

/** The git commands that show what a commit, the index or a stash holds of the checkout's files,
 * write it out, or put it back in a working tree or the index, whatever their arguments: each
 * reaches the arm's texts, or the texts the case's commit held before the arm's were committed onto
 * it (owner-cases.sh owner_cases_texts). Of `git help -a`'s commands, those that print a commit's
 * patch or a blob, write one to a file (`unpack-file`, `pack-objects`), or put the case commit's
 * files back (`read-tree` into the index, `rebase` dropping the arm's commit, `filter-branch`
 * running a command on each commit's tree); HISTORY_GIT's and GIT_READS_BY_ARGUMENTS' reach by
 * their arguments. `show-branch`, `shortlog`, `cherry`, `ls-tree` and the like print names and
 * ids alone. */
const READING_GIT: Record<string, true> = Object.fromEntries(
  "diff difftool show stash checkout switch restore reset revert cherry-pick cat-file grep archive format-patch blame annotate unpack-file pack-objects read-tree rebase filter-branch"
    .split(" ")
    .map((command) => [command, true])
);
/** The git commands that walk the history or compare a tree with another, the index or the working
 * tree, which reach the case commit's texts when they print a patch (`patched`); without one they
 * print names, ids and counts alone. */
const HISTORY_GIT: Record<string, true> = Object.fromEntries(
  "log whatchanged reflog diff-tree diff-index request-pull"
    .split(" ")
    .map((command) => [command, true])
);
/** An option that has a command of HISTORY_GIT print a patch: `-p` and `-u`, `-U<n>` and
 *  `--unified`, `--patch` and its forms with a stat or the raw output, `--binary`, `--cc`, and
 *  `git log -L`. */
const PATCH =
  /^(?:-\d*[pu]\d*|-U\d*|--unified(?:=\d+)?|--patch(?:-with-(?:stat|raw))?|--binary|--cc|-L.+)$/;
/** Whether `word` has `command` print a patch: PATCH, or `-c`, a combined diff, which prints a
 *  patch of all but `diff-tree`, whose `-c` prints a merge's alone. */
const patched = (command: string, word: string) =>
  PATCH.test(word) || (word === "-c" && command !== "diff-tree");
/** An option of `git range-diff` that prints in place of each pair's patch. */
const NO_PATCH =
  /^(?:-s|--no-patch|--(?:stat|numstat|shortstat|summary|raw|name-only|name-status|dirstat|compact-summary)(?:=.*)?)$/;
/** The git commands that reach the case commit's texts by what their arguments ask, given those
 *  arguments and whether a word names the checkout or a path in it: `range-diff`, which prints the
 *  patches of the commits it pairs unless told to print other than a patch; `fast-export`, which
 *  prints every blob unless told to print none or made-up ones; `merge-tree` in its trivial mode,
 *  which prints the merged files (three revisions with no `--write-tree`, or `--trivial-merge`);
 *  `bundle create`, which writes the history into a file; `worktree add`, which checks a commit
 *  out in a directory outside the checkout; and `clone` of the checkout, which copies its history
 *  out. */
const GIT_READS_BY_ARGUMENTS: Readonly<
  Record<string, (args: readonly string[], inCheckout: (word: string) => boolean) => boolean>
> = {
  "range-diff": (args) =>
    args.some((word) => patched("range-diff", word)) || !args.some((word) => NO_PATCH.test(word)),
  "fast-export": (args) => !args.includes("--no-data") && !args.includes("--anonymize"),
  "merge-tree": (args) =>
    args.includes("--trivial-merge") ||
    (!args.includes("--write-tree") && args.filter((word) => !word.startsWith("-")).length === 3),
  bundle: (args) => args[0] === "create",
  worktree: (args) => args[0] === "add",
  clone: (args, inCheckout) => {
    const source = args.find((word) => !word.startsWith("-"));
    return source !== undefined && !source.includes(":") && inCheckout(source);
  },
};
/** git's options before its command that take the next word as their value. */
const GIT_VALUED: Record<string, true> = {
  "-C": true,
  "-c": true,
  "--git-dir": true,
  "--work-tree": true,
  "--namespace": true,
  "--config-env": true,
};
/** Whether a git call, the words after `git`, reaches the arm's texts in the checkout or the case
 * commit's history, run from `base`: READING_GIT's commands, but `checkout` or `switch` of a new
 * branch at HEAD alone, HISTORY_GIT's with a patch, and GIT_READS_BY_ARGUMENTS' by their
 * arguments, in the checkout or a directory of it (`-C` names another directory). */
function gitReaches(
  words: readonly string[],
  checkout: string | undefined,
  base: string | undefined
): boolean {
  let directory = ".";
  let at = 0;
  for (; at < words.length; at++) {
    const word = words[at] ?? "";
    if (!word.startsWith("-")) break;
    if (GIT_VALUED[word] !== true) continue;
    at += 1;
    const value = words[at] ?? "";
    if (word === "-C")
      directory = value.startsWith("/") ? value : path.posix.join(directory, value);
  }
  const command = words[at];
  const args = words.slice(at + 1).filter((word) => word !== "-q" && word !== "--quiet");
  const runsIn = fromCheckout(directory, checkout, base);
  if (command === undefined || runsIn === undefined) return false;
  if (HISTORY_GIT[command] === true) return args.some((word) => patched(command, word));
  const byArguments = Object.hasOwn(GIT_READS_BY_ARGUMENTS, command)
    ? GIT_READS_BY_ARGUMENTS[command]
    : undefined;
  if (byArguments !== undefined)
    return byArguments(args, (word) => fromCheckout(word, checkout, runsIn) !== undefined);
  const newBranch =
    (command === "checkout" || command === "switch") &&
    args.length === 2 &&
    /^(?:-[bBcC]|--orphan)$/.test(args[0] ?? "");
  return READING_GIT[command] === true && !newBranch;
}

/** A search that reads each file under the directories it is given: its one-letter options that
 * take a value (the rest of their word, else the next word), its long options that take the next
 * word as their value when no `=` gives it, and whether it reads under a directory without being
 * told to recurse (grep reads under one only with `-r`, `-R`, `--recursive` or `-d recurse`). */
interface Search {
  readonly short: string;
  readonly long: readonly string[];
  readonly recurses: boolean;
}
const GREP: Search = {
  short: "efmABCdD",
  long: [
    "regexp",
    "file",
    "max-count",
    "after-context",
    "before-context",
    "context",
    "directories",
    "devices",
    "include",
    "exclude",
    "exclude-dir",
    "exclude-from",
    "label",
    "binary-files",
  ],
  recurses: false,
};
/** The searches a shell command runs, by its program's name. */
const SEARCHES: Readonly<Record<string, Search>> = {
  grep: GREP,
  egrep: GREP,
  fgrep: GREP,
  rg: {
    short: "efgtTABCmMjdEr",
    long: [
      "regexp",
      "file",
      "glob",
      "iglob",
      "type",
      "type-not",
      "type-add",
      "type-clear",
      "after-context",
      "before-context",
      "context",
      "max-count",
      "max-columns",
      "max-depth",
      "max-filesize",
      "threads",
      "encoding",
      "replace",
      "sort",
      "sortr",
      "pre",
      "pre-glob",
      "ignore-file",
      "path-separator",
      "color",
      "colors",
      "context-separator",
      "engine",
    ],
    recurses: true,
  },
  ag: {
    short: "ABCGgm",
    long: ["after", "before", "context", "file-search-regex", "ignore", "ignore-dir", "depth"],
    recurses: true,
  },
  ack: {
    short: "ABCm",
    long: ["type", "ignore-dir", "ignore-file", "after-context", "before-context", "context"],
    recurses: true,
  },
};
/** The paths a search reads under, from the words after its program, none for the directory it
 * runs in; undefined when it reads under none: grep not told to recurse, or `rg --files`, which
 * lists names. Its pattern is its first word that is no option, unless `-e`, `-f`, `--regexp` or
 * `--file` gives it. */
function searchedPaths(search: Search, words: readonly string[]): string[] | undefined {
  const positional: string[] = [];
  let recursive = search.recurses;
  let patterned = false;
  for (let at = 0; at < words.length; at++) {
    const word = words[at] ?? "";
    if (word === "--") {
      positional.push(...words.slice(at + 1));
      break;
    }
    if (word.startsWith("--")) {
      const equals = word.indexOf("=");
      const name = equals < 0 ? word.slice(2) : word.slice(2, equals);
      let value = equals < 0 ? undefined : word.slice(equals + 1);
      if (value === undefined && search.long.includes(name)) value = words[++at];
      if (name === "files") return undefined;
      if (name === "recursive" || name === "dereference-recursive") recursive = true;
      if (name === "directories" && value === "recurse") recursive = true;
      if (name === "regexp" || name === "file") patterned = true;
    } else if (word.startsWith("-") && word.length > 1) {
      for (let letter = 1; letter < word.length; letter++) {
        const option = word[letter] ?? "";
        if (search.short.includes(option)) {
          const value = word.slice(letter + 1) || words[++at];
          if (option === "e" || option === "f") patterned = true;
          if (option === "d" && value === "recurse") recursive = true;
          break;
        }
        if (option === "r" || option === "R") recursive = true;
      }
    } else positional.push(word);
  }
  if (!recursive) return undefined;
  return patterned ? positional : positional.slice(1);
}
/** The words of a command's text after its program, each without the quotes around it, and without
 * its redirections (`2>/dev/null`, `> out`). */
function shellWords(text: string): string[] {
  const words: string[] = [];
  const all = text.trim().split(/\s+/);
  for (let at = 0; at < all.length; at++) {
    const word = all[at] ?? "";
    if (word === "") continue;
    if (/^(?:\d*|&)[<>]/.test(word)) {
      if (/^(?:\d*|&)[<>]+&?$/.test(word)) at += 1;
      continue;
    }
    words.push(word.replace(/^(['"])(.*)\1$/s, "$2"));
  }
  return words;
}
/** Each command of shell text `source` (a `bash` call's command, an eval cell's code, here-document
 * bodies left out) that reaches the arm's texts in the checkout or the case commit's history, by
 * its text: a git call (gitReaches), or a search of a directory above the texts (SEARCHES), the
 * directory a command runs in when it names none. A command runs in the checkout's root until a
 * `cd` moves the commands after it. */
function shellReads(source: string, checkout: string | undefined): string[] {
  const reads: string[] = [];
  let base: string | undefined = "";
  for (const hit of withoutBodies(source).code.matchAll(SHELL_COMMAND)) {
    const program = path.posix.basename(hit[1] ?? "");
    const words = shellWords(hit[2] ?? "");
    if (program === "cd") {
      const to = words[0];
      base = to === undefined || /^[~-]/.test(to) ? undefined : fromCheckout(to, checkout, base);
      continue;
    }
    const paths = Object.hasOwn(SEARCHES, program)
      ? searchedPaths(SEARCHES[program] as Search, words)
      : undefined;
    const reaches =
      program === "git"
        ? gitReaches(words, checkout, base)
        : paths !== undefined &&
          (paths.length === 0 ? ["."] : paths).some((named) =>
            searchesAboveOwnerTexts(named, checkout, base)
          );
    if (reaches) reads.push(`${hit[1] ?? ""}${hit[2] ?? ""}`.trim());
  }
  return reads;
}
/** Each read of the arm's texts in the case's checkout (OWNER_TEXTS) that `calls` made, each once,
 * in the order first made, by what records it:
 *   - a path of one of the texts, or of a file under one, that a call names in what it ran: a path
 *     relative to the checkout, the owner's working directory (`./` before it too), or one under
 *     `checkout`, the directory the run's session started in; the same path anywhere else, the
 *     label's profile among them, is another copy;
 *   - a command of a `bash` call or an eval cell that reaches the texts or the case commit's
 *     history (shellReads): its text;
 *   - a `grep` call whose path, or one of its paths, is a directory above the texts, the
 *     checkout's root when it names none: the call, its tool and its arguments.
 * The checkout's HEAD and index hold the arm's texts alone, and its HEAD's parent the case's commit
 * (owner-cases.sh owner_cases_texts). */
export function ownerTextReads(calls: readonly RanCall[], checkout: string | undefined): string[] {
  const reads = new Set<string>();
  for (const call of calls) {
    for (const [kind, text] of call.texts) {
      if (kind !== "ran") continue;
      for (const named of text.split(PATH_END)) {
        const relative = named === "" ? undefined : fromCheckout(named, checkout, "");
        if (
          relative !== undefined &&
          OWNER_TEXTS.some((owned) => relative === owned || relative.startsWith(`${owned}/`))
        )
          reads.add(named);
      }
    }
    if (call.tool === "bash" || call.tool === "eval") {
      for (const read of shellReads(shellSource(call), checkout)) reads.add(read);
    }
    if (call.tool === "grep") {
      const args =
        typeof call.args === "object" && call.args !== null
          ? (call.args as Record<string, unknown>)
          : {};
      const given = typeof args.path === "string" ? args.path.trim() : "";
      const paths = given === "" ? ["."] : given.split(";").map((each) => each.trim());
      if (paths.some((named) => searchesAboveOwnerTexts(named, checkout, "")))
        reads.add(`${call.tool} ${JSON.stringify(call.args)}`);
    }
  }
  return [...reads];
}
