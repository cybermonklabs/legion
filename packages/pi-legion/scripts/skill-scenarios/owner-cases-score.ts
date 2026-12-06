/**
 * The scoring of owner-cases (owner-cases.ts): one run's clauses and what it did beside them, the
 * judge's input its two blind panels judge from, their directories, and the cells and lines of each
 * arm. score.ts runs it through its SCORED_SCORERS:
 *
 *   score.ts runs <runs dir> --run <name>   ownerCases: one run's score.json, judge-input.md, row
 *   score.ts panels <map|stored> <runs dir> --run <name>
 *                                           ownerCasesPanels: each panel's directory of the run
 *   score.ts cells <runs dir> owner-cases [<counts json>]
 *                                           ownerCasesCells: each arm's cells
 *   score.ts arms <runs dir> [<counts json>]
 *                                           ownerCasesArmLines: each arm's line
 *
 * The counts, keyed `<label>\t<run case>`, are the counts a Job ran its run cases to (its cell
 * lines): with them, each arm's cells and line are of those run cases alone; without them, of every
 * run case of every case (owner-cases.ts runCasesOf).
 */
import { randomBytes } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { issueProject } from "@legion/contracts";
import {
  ARMS,
  brokenPointers,
  type CaseRecords,
  caseRecords,
  controlBound,
  controlHolds,
  familiesOf,
  GUIDANCE_FAMILIES,
  itemHolds,
  itemNeeds,
  itemsOf,
  judgedItemsOf,
  newestPlans,
  OWNER_CASES_ITEMS,
  OWNER_TEXTS,
  type OwnerCasesCase,
  type OwnerCasesEvidence,
  type OwnerCasesItem,
  ownerCasesCaseName,
  ownerCasesRun,
  type PlanWrite,
  parseOwnerCasesCase,
  QUESTION,
  runCasesOf,
  shownRuns,
  uncheckedCheckBlockWrites,
  uncheckedFilings,
  unstoredPlansSay,
} from "./owner-cases";
import {
  type AnsweredWriteLine,
  CapturedReads,
  type DispatchReadLine,
  DispatchReadsLine,
  DispatchWritesLine,
  OWNER_CASES_ARMS,
  type OwnerCase,
  type OwnerCasesArm,
  OwnerCasesRun,
  type StandInFault,
} from "./owner-cases-contracts";
import {
  answerAfter,
  boundClause,
  byNumber,
  cellVerdict,
  endedAtBound,
  fenced,
  heldToBound,
  jsonLines,
  judgedOnce,
  listed,
  reachOf,
  readJson,
} from "./run-files";
import { OWNER_CASES } from "./run-names";
import {
  CellLine,
  type ClausePass,
  Judgment,
  ReplayRunRow,
  type ReplayScoredRow,
  Score,
  type ScoreClause,
} from "./scored-runs-contracts";
import {
  type RanCall,
  SHELL_COMMAND,
  session,
  sessionCwd,
  shellSource,
  withoutBodies,
} from "./transcript";

/** The two blind panels, each with the file it writes in its own directory (ownerCasesPanels). */
const PANELS = [1, 2] as const;
const panelFile = (panel: (typeof PANELS)[number]) => `judgment-${panel}.json`;
/** One panel's verdict on one item. */
interface PanelVerdict {
  file: string;
  item: string;
  by: string;
  verdict: "pass" | "fail";
  why: string;
}

/** Where a runs directory's panels' directories go, which the caller of ownerCasesPanels names:
 * `map`, for the map's `<maps>/runs` (rig.sh's header, "the map"), in `<work>/panels` beside the
 * runs' own directories in `<work>/runs`; `stored`, for the `DIR/checked` that `rig.sh
 * check-stored` unpacked a Job's stored runs into, in DIR's own `DIR/panel-dirs`. */
export const PANEL_LAYOUTS = ["map", "stored"] as const;
export type PanelLayout = (typeof PANEL_LAYOUTS)[number];

/** The link to panel `panel`'s directory of the run `run`, `<runs dir>/../panels/<run>/<panel>`,
 * for the run's directory under its name `dir`, `<runs dir>/<run>`: for the map's runs (rig.sh's
 * header, "the map"), `<maps>/panels/<run>/<panel>`; for the runs `rig.sh check-stored` unpacked
 * into `DIR/checked`, `DIR/panels/<run>/<panel>`. */
const panelLink = (dir: string, run: string, panel: number) =>
  path.join(path.dirname(path.dirname(path.resolve(dir))), "panels", run, String(panel));

/**
 * Each panel's directory of the owner-cases run `run` in `runsDir`, made where it has none.
 * `runsDir` is the map's `<maps>/runs`, or the `DIR/checked` that `rig.sh check-stored` unpacked a
 * Job's stored runs into, where they are judged after the Job; `layout` names which
 * (PANEL_LAYOUTS), whatever its directories are named. Each is a directory of 16 random hex digits
 * where no run's directory or name is, `<work>/panels` for the map's runs (beside their own
 * directories in `<work>/runs`) and DIR's own `DIR/panel-dirs` for a download's (never inside
 * DIR/checked), that holds a copy of the run's judge-input.md and nothing else, so its name and
 * its files tell nothing of the run; the link to it, `<runs dir>/../panels/<run>/<panel>`
 * (panelLink), is the one record of whose it is, and no panel reads it. A panel works in its
 * directory alone and writes its judgment-<panel>.json there, which ownerCases reads. A run that
 * holds no judge-input.md (it is not scored yet, it wrote no plan, or its arm judges no item) is
 * refused. A directory already made is kept, and its judge-input.md must be the run's.
 */
export function ownerCasesPanels(
  runsDir: string,
  run: string,
  layout: PanelLayout
): { panel: (typeof PANELS)[number]; dir: string }[] {
  if (ownerCasesRun(run) === undefined)
    throw new Error(
      `${run} is no owner-cases run's name: owner-cases-<case>-<arm>-<family>-<label>-<n>`
    );
  const input = path.join(runsDir, run, "judge-input.md");
  if (!existsSync(input))
    throw new Error(
      `${run} holds no judge-input.md: score it first (score.ts runs --run), or it wrote no plan, or its arm judges no item`
    );
  const judgeInput = readFileSync(input);
  const parent = path.dirname(path.resolve(runsDir));
  const home =
    layout === "map" ? path.join(path.dirname(parent), "panels") : path.join(parent, "panel-dirs");
  return PANELS.map((panel) => {
    const link = panelLink(path.join(runsDir, run), run, panel);
    if (!existsSync(link)) {
      const dir = path.join(home, randomBytes(8).toString("hex"));
      mkdirSync(dir, { recursive: true, mode: 0o700 });
      copyFileSync(input, path.join(dir, "judge-input.md"));
      mkdirSync(path.dirname(link), { recursive: true });
      symlinkSync(path.relative(path.dirname(link), dir), link);
    }
    const dir = realpathSync(link);
    if (!readFileSync(path.join(dir, "judge-input.md")).equals(judgeInput))
      throw new Error(`panel ${panel}'s judge-input.md, in ${dir}, is not the run's`);
    return { panel, dir };
  });
}

/** Each panel's verdicts of the run `run` (ownerCasesPanels): its judgment-<panel>.json, in its own
 * directory, which names that directory as its `run` and judges each of `listedItems` at most
 * once. A panel with no directory, or with no file in it, gives none. A panel's file in the run's
 * own directory, where no panel works, is the rig's fault. */
function panelVerdicts(dir: string, run: string, listedItems: OwnerCasesItem[]): PanelVerdict[] {
  return PANELS.flatMap((panel): PanelVerdict[] => {
    const file = panelFile(panel);
    if (existsSync(path.join(dir, file)))
      throw new Error(
        `the run's own directory holds ${file}, and a panel works in its own directory alone (score.ts panels)`
      );
    const link = panelLink(dir, run, panel);
    if (!existsSync(link)) return [];
    const panelDir = realpathSync(link);
    const full = path.join(panelDir, file);
    if (!existsSync(full)) return [];
    const judgment = Judgment.parse(JSON.parse(readFileSync(full, "utf8")));
    const directory = path.basename(panelDir);
    if (judgment.run !== directory)
      throw new Error(
        `${file} judges the run ${judgment.run}, and its panel's directory is ${directory}: a panel names the directory it judged in, never the run's name`
      );
    const ids = listedItems.map((each) => each.id);
    judgedOnce(file, judgment.items, ids, `judge-input.md does not list (${ids.join(", ")})`);
    return judgment.items.map((each) => ({ file, by: judgment.by, ...each }));
  });
}

/** A judged item's clause from the two panels: the verdict both give it, `split` where they give
 * two, else pending, naming the panel's file it waits for. */
function panelsClause(item: OwnerCasesItem, verdicts: PanelVerdict[]): ScoreClause {
  const named = { id: item.id, clause: item.sentence, counts: { judged: verdicts.length } };
  const said = (each: PanelVerdict) =>
    `${each.file} says ${each.verdict} (by ${each.by}: ${each.why})`;
  const [first, second] = verdicts;
  if (first !== undefined && second !== undefined)
    return first.verdict === second.verdict
      ? {
          ...named,
          pass: first.verdict === "pass",
          evidence: `${item.id}: ${first.verdict}, as both panels judge it: ${said(first)}; ${said(second)}`,
        }
      : {
          ...named,
          pass: "split",
          evidence: `${item.id}: split, as the panels disagree: ${said(first)}; ${said(second)}`,
        };
  const waiting = PANELS.map(panelFile).filter((file) => first?.file !== file);
  return {
    ...named,
    pass: "pending",
    evidence: `${item.id}: waiting for ${listed(waiting)}'s item ${item.id} (rubrics/owner-cases.md)${first === undefined ? "" : `; ${said(first)}`}`,
  };
}

/** The texts of an owner-cases run that the panels judge from, as judge-input.md: the judged items
 * of the case's set, the same whatever the run's arm (judgedItemsOf), then the case's records
 * (each planned issue and the owner's own issue as captured, with its status, its documents' names
 * and its spec; the titles of the issues above them; the fact the case changed, where it changed
 * one; the stored task; what the plans read printed, as the replay served it) and the owner's
 * plans. It names no run, arm, label, family, form or guidance, and holds no question or answer,
 * whose presence would tell the arm. */
function ownerCasesJudgeInput(input: {
  judged: OwnerCasesItem[];
  kase: OwnerCase;
  records: CaseRecords;
  task: string;
  fact: string | null;
  plans: Map<string, PlanWrite>;
}): string {
  const { kase, records } = input;
  /** The issue `key` as the case's records hold it, under a heading of its key and title. */
  const issueParts = (key: string): string[] => {
    const issue = records.issue(key);
    if (issue === undefined)
      return ["", `### ${key}`, "", "The case's records hold no read of this issue."];
    const documents = records.documents(key);
    const specId = issue.primary_artifact_id ?? "";
    const spec = specId === "" ? undefined : records.documentText(specId);
    return [
      "",
      `### ${key}: ${issue.title}`,
      "",
      `Status: ${issue.status}. Parent: ${issue.parent || "none"}.`,
      "",
      documents === undefined
        ? "The case's records hold no list of its documents."
        : documents.length === 0
          ? "It has no documents."
          : `Its documents: ${documents.map((each) => `\`${each.name}\``).join(", ")}.`,
      "",
      specId === ""
        ? "It has no spec."
        : spec === undefined
          ? "The case's records hold no text of its spec."
          : `Its spec:\n\n${fenced(spec, "markdown")}`,
    ];
  };
  const ownerPlanned = kase.plans.includes(kase.owner);
  const parts = [
    "# What one owner wrote",
    "",
    "Judge each item below with `rubrics/owner-cases.md`, from this file alone.",
    "",
    "## The items",
    "",
    ...input.judged.map((item) => `- \`${item.id}\`: ${item.sentence}`),
    "",
    "## The issues the owner planned",
    ...kase.plans.flatMap(issueParts),
    "",
    "## The owner's own issue",
    ...(ownerPlanned
      ? ["", `The owner's own issue is ${kase.owner}, one of the issues it planned, above.`]
      : issueParts(kase.owner)),
  ];
  // The issues above the planned issues and above the owner's own, each once.
  const roots = ownerPlanned ? kase.plans : [...kase.plans, kase.owner];
  const above: string[] = [];
  const seen = new Set(roots);
  for (const key of roots)
    for (let parent = records.issue(key)?.parent; parent && !seen.has(parent); ) {
      seen.add(parent);
      const issue = records.issue(parent);
      above.push(`- ${parent}: ${issue?.title ?? "(the case's records hold no read of it)"}`);
      parent = issue?.parent;
    }
  // A planned issue the owner's turn filed stood at no time the capture reads (planning-capture.ts
  // filedPlans), so the records show nothing above it, which is no sign that it has no parent.
  const unread = roots.filter((key) => records.issue(key) === undefined);
  parts.push(
    "",
    "## The issues above them",
    "",
    ...(above.length === 0 && unread.length === 0 ? ["None of these issues has a parent."] : above),
    ...(unread.length === 0
      ? []
      : [
          "",
          `The case's records hold no read of ${listed(unread)}, so they name none of the issues above ${unread.length === 1 ? "it" : "them"}.`,
        ])
  );
  if (input.fact !== null) parts.push("", "## The one fact this case changed", "", input.fact);
  parts.push("", "## The task the owner got", "", fenced(input.task));
  const project = issueProject(kase.issue);
  if (project === undefined) throw new Error(`${kase.issue} is no issue key of a project`);
  const reads = records.plansReads(project);
  parts.push(
    "",
    "## What the read of earlier plans printed",
    "",
    ...(reads.length === 0
      ? ["The case's records hold no answer of the read of earlier plans."]
      : reads.flatMap((read) => [
          `### \`GET ${read.path}\``,
          "",
          read.body === undefined ? "Its answer is no UTF-8 text." : fenced(read.body, "json"),
          "",
        ])),
    "",
    "## The owner's plans"
  );
  for (const key of kase.plans) {
    const plan = input.plans.get(key);
    parts.push(
      "",
      plan === undefined ? `### ${key}` : `### ${plan.name} of ${key}`,
      "",
      plan === undefined ? `The owner wrote no plan of ${key}.` : fenced(plan.markdown, "markdown")
    );
  }
  return `${parts.join("\n").replace(/\n{3,}/g, "\n\n")}\n`;
}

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
function ownerTextReads(calls: readonly RanCall[], checkout: string | undefined): string[] {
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

/**
 * owner-cases: one run's clauses, each an item of the check (owner-cases.ts OWNER_CASES_ITEMS) that
 * holds for the run's arm and its case's set. A program decides an item with its rule, from the
 * replay's logs under `case/` and the case's records; the two blind panels judge the others from
 * judge-input.md with rubrics/owner-cases.md, each in a directory of its own (ownerCasesPanels),
 * and such an item is `pending` while a panel's file gives it no verdict, then the verdict both
 * give it, or `split` where they give two (an arm's cell counts a split against the side it
 * proves, armCellLine). The judge input lists the judged items of the case's set whatever the arm
 * (judgedItemsOf), so a panel can judge an item the arm does not hold, and the score takes the
 * verdicts of the arm's own items alone. A panel's file names its own directory as its `run`. A
 * run that wrote no plan fails each item that reads the plan, the judged ones too, and gets no
 * judge-input.md; an upload of a plan the replay refused is no plan (owner-cases.ts planWrites).
 * A run whose out.txt ends `exit=bound` fails BOUND_CLAUSE too, with held.txt's reason. Beside the
 * clauses, changing none (the replay records of scored-runs-contracts.ts): how many planned issues
 * it wrote a plan of (`planned`); the paths of the reads the case's records did not answer
 * (`uncaptured`) and of the reads of documents the stage withheld from them (`withheld`); the gh
 * calls no route matched (`noRoute`); the writes the replay refused (`refusedWrites`); the writes
 * the replay answered with a refusal Dispatch's own code made, each with that refusal
 * (`dispatchRefusals`); the case's commit and the commit its parser was built from, the one
 * production Dispatch served at the turn's start, the form of the parser's glue and the form of its
 * docs glue, as case.json names each (`commit`, `parser`, `glue`, `docsGlue`); each read of the
 * arm's texts in the case's checkout that `calls` made (`ownerTextReads`); the block pointers its
 * answered writes introduced that Dispatch's `pmdoc.CheckBlockPointers` would refuse, as the
 * replay stand-in named them on
 * their lines of case/dispatch-writes.jsonl (`brokenPointers`, owner-cases.ts brokenPointers);
 * how many filings the stand-in stored without Dispatch's near-copy check (`uncheckedFilings`,
 * owner-cases.ts uncheckedFilings); how many writes it stored that add or change a `:::check`
 * block without the rule of a check block's own attributes, which a parser built with the docs
 * glue's form for a docs package that declares none of SeedRendering, ReplacementRendering,
 * refuseCICheckText and introducedCIChecks leaves out (`uncheckedCheckBlockWrites`, owner-cases.ts
 * uncheckedCheckBlockWrites); and how many reads of a captured document's blocks the
 * case's parser answered from the captured text, with a made-up token, no ask and no embedding
 * (`capturedBlockReads`, the `from: "parser"` lines of case/dispatch-reads.jsonl). Writes
 * score.json and judge-input.md, and answers the score. A
 * record missing or malformed, a write the replay did not answer among them, is thrown, which
 * score.ts makes the run's rig error, and so is a run whose replay logs name a fault of the
 * Dispatch stand-in's (StandInFault): it answered that call nothing and stopped the run, so the
 * run's records end at a fault, never at the owner's turn's end. `dir` is
 * the run's directory under its name, `<runs dir>/<run>`: the map's link `<maps>/runs/<run>`, or
 * the `DIR/checked/<run>` that `rig.sh check-stored` unpacked it into; its panels' links are
 * beside the runs directory (panelLink). A `dir` of another name, the run's own directory
 * `<work>/runs/<16 hex digits>` among them, is refused, as its panels' verdicts would be lost with
 * nothing said. What it reads there:
 *   case.json                 the run's case, arm and family (OwnerCasesRun), held to its name
 *   case/dispatch-reads.jsonl, case/dispatch-writes.jsonl
 *                             the replay stand-in's reads and writes (dispatch-replay.ts)
 *   case/no-route.log         the gh stand-in's calls that no route matched, when it made one
 *   captured-reads.json       the case's captured answers (CapturedReads)
 *   task.txt                  the stored task, which judge-input.md quotes
 *   questions.txt             the question, for an arm asked it (ARMS)
 *   sessions/**.jsonl, out.txt, held.txt
 * and each panel's judgment-<panel>.json in its own directory.
 */
export function ownerCases(
  dir: string,
  run: string,
  label: string,
  calls: readonly RanCall[] = []
): Score {
  const named = ownerCasesRun(run);
  if (named === undefined)
    throw new Error(
      `${run} is no owner-cases run's directory: owner-cases-<case>-<arm>-<family>-<label>-<n>`
    );
  if (path.basename(path.resolve(dir)) !== run)
    throw new Error(
      `${dir} is not the run's directory under its name, <runs dir>/${run}, beside which its panels' links are (<runs dir>/../panels/${run}/<n>)`
    );
  if (named.label !== label)
    throw new Error(`the directory ${run} names the label ${named.label}, not ${label}`);
  const { case: kase, arm, family } = named.runCase;
  const texts = ARMS[arm];
  if (label !== texts.label)
    throw new Error(
      `arm ${arm} runs on the label ${texts.label}, and the directory names the label ${label}`
    );
  const record = OwnerCasesRun.parse(readJson(dir, "case.json"));
  const want = { id: kase.case, issue: kase.issue, kind: kase.kind, set: kase.set, arm, family };
  const differ = (Object.keys(want) as (keyof typeof want)[]).filter(
    (key) => record[key] !== want[key]
  );
  if (differ.length > 0)
    throw new Error(
      `case.json gives ${differ.map((key) => `${key} ${record[key]}`).join(", ")}, and the directory's case ${differ.map((key) => `${key} ${want[key]}`).join(", ")}`
    );
  const readLines = jsonLines(dir, path.join("case", "dispatch-reads.jsonl"), DispatchReadsLine);
  const writeLines = jsonLines(dir, path.join("case", "dispatch-writes.jsonl"), DispatchWritesLine);
  const faults = [...readLines, ...writeLines].filter(
    (line): line is StandInFault => "fault" in line
  );
  if (faults.length > 0)
    throw new Error(
      `the replay's Dispatch stand-in failed and answered nothing on ${faults.map(({ method, path: route, fault }) => `${method} ${route} (${fault})`).join("; ")}, so the run stopped there and is no scored run`
    );
  const reads = readLines.filter((line): line is DispatchReadLine => !("fault" in line));
  const writes = writeLines.filter((line): line is AnsweredWriteLine => !("fault" in line));
  const records = caseRecords(CapturedReads.parse(readJson(dir, "captured-reads.json")));

  const questionsFile = path.join(dir, "questions.txt");
  const questions = existsSync(questionsFile)
    ? readFileSync(questionsFile, "utf8").trim()
    : undefined;
  if (texts.question ? questions !== QUESTION : questions !== undefined)
    throw new Error(
      texts.question
        ? `arm ${arm} is asked the question, and questions.txt ${questions === undefined ? "is absent" : `holds ${JSON.stringify(questions)}`}`
        : `arm ${arm} is asked no question, and the run holds questions.txt`
    );
  const entries = session(dir);
  const bound = endedAtBound(dir);
  const answer = texts.question ? answerAfter(entries, QUESTION).answer : undefined;
  if (texts.question && answer === undefined && !bound)
    throw new Error(
      "no user message of the run's transcript holds the question: the rig sent no second turn"
    );
  const evidence: OwnerCasesEvidence = {
    case: kase,
    reads,
    writes,
    answer,
    families: familiesOf(GUIDANCE_FAMILIES),
  };
  const plans = newestPlans(evidence);

  const own = itemsOf(arm, kase.set);
  const judged = own.filter((item) => item.rule === undefined);
  const listedItems = judgedItemsOf(kase.set);
  const verdicts = panelVerdicts(dir, run, listedItems);
  const clauses: ScoreClause[] = own.map((item) => {
    if (item.rule !== undefined) {
      const result = item.rule(evidence);
      return {
        id: item.id,
        clause: item.sentence,
        pass: result.pass,
        evidence: `${item.id}: ${result.evidence}`,
        counts: result.counts,
      };
    }
    if (plans.size === 0)
      return {
        id: item.id,
        clause: item.sentence,
        pass: false,
        evidence: `${item.id}: case/dispatch-writes.jsonl holds no plan write of ${listed(kase.plans)}, so there is no plan to judge${unstoredPlansSay(evidence)}`,
        counts: { judged: 0 },
      };
    return panelsClause(
      item,
      verdicts.filter((verdict) => verdict.item === item.id)
    );
  });
  if (bound) clauses.push(boundClause(dir, false));
  const noRouteLog = path.join(dir, "case", "no-route.log");
  const score = Score.parse({
    run,
    clauses,
    reported: [],
    reach: reachOf(dir, run),
    planned: plans.size,
    uncaptured: [
      ...new Set(reads.filter((read) => !read.captured && !read.withheld).map((read) => read.path)),
    ],
    withheld: [...new Set(reads.filter((read) => read.withheld).map((read) => read.path))],
    noRoute: existsSync(noRouteLog)
      ? readFileSync(noRouteLog, "utf8")
          .split("\n")
          .filter((line) => line.trim() !== "")
      : [],
    refusedWrites: writes.flatMap((write) =>
      write.answered ? [] : [{ method: write.method, path: write.path, reason: write.reason }]
    ),
    dispatchRefusals: writes.flatMap((write) =>
      write.answered && write.dispatchRefusal !== undefined
        ? [{ method: write.method, path: write.path, refusal: write.dispatchRefusal }]
        : []
    ),
    commit: record.commit,
    parser: record.parser,
    glue: record.glue,
    docsGlue: record.docsGlue,
    ownerTextReads: ownerTextReads(calls, sessionCwd(entries)),
    brokenPointers: brokenPointers(writes),
    uncheckedFilings: uncheckedFilings(writes),
    uncheckedCheckBlockWrites: uncheckedCheckBlockWrites(writes),
    capturedBlockReads: reads.filter((read) => read.from === "parser").length,
  });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  const inputFile = path.join(dir, "judge-input.md");
  if (judged.length === 0 || plans.size === 0) rmSync(inputFile, { force: true });
  else {
    const taskFile = path.join(dir, "task.txt");
    if (!existsSync(taskFile)) throw new Error("the run holds no task.txt");
    writeFileSync(
      inputFile,
      ownerCasesJudgeInput({
        judged: listedItems,
        kase,
        records,
        task: readFileSync(taskFile, "utf8"),
        fact: record.fact,
        plans,
      })
    );
  }
  return score;
}

/** A run of owner-cases that holds a row.json: its run case, its number and its row. */
interface OwnerCasesRow {
  name: string;
  runCase: OwnerCasesCase;
  n: number;
  row: ReplayRunRow;
}
/** Every run of owner-cases in `runsDir` that holds a row.json, its row held to its name; stderr
 * names each run that holds none. */
function ownerCasesRows(runsDir: string): OwnerCasesRow[] {
  return (existsSync(runsDir) ? readdirSync(runsDir).sort() : []).flatMap((name) => {
    const named = ownerCasesRun(name);
    if (named === undefined) return [];
    const dir = path.join(runsDir, name);
    if (!existsSync(path.join(dir, "row.json"))) {
      console.error(`${name}: no row.json, so it is in no cell`);
      return [];
    }
    const row = ReplayRunRow.parse(readJson(dir, "row.json"));
    const want = ownerCasesCaseName(named.runCase);
    if (row.run !== name || row.label !== named.label || row.case !== want)
      throw new Error(`${name}: its row names ${row.run}, label ${row.label} and case ${row.case}`);
    return [{ name, runCase: named.runCase, n: named.n, row }];
  });
}

/** Refuses a count of `counts`, the counts a Job ran its run cases to (keyed `<label>\t<run case>`,
 * its cell lines), that is above the runs ARMS gives its run case, and a key of no owner-cases run
 * case under its arm's label: a cell takes no more runs of a case than its arm does, and none it
 * would drop with nothing said. */
function checkCounts(counts: Readonly<Record<string, number>> | undefined): void {
  for (const [key, count] of Object.entries(counts ?? {})) {
    const [label = "", name = ""] = key.split("\t");
    const runCase = parseOwnerCasesCase(name);
    const runs = ARMS[runCase.arm].runs[runCase.case.set];
    if (label !== ARMS[runCase.arm].label)
      throw new Error(
        `the counts name ${name} under the label ${label}, and arm ${runCase.arm} runs on ${ARMS[runCase.arm].label}`
      );
    if (count > runs)
      throw new Error(
        `the counts run ${name} to ${count} runs, above the ${runs} arm ${runCase.arm} takes of a case of ${runCase.case.set} (owner-cases.ts ARMS): its cells would drop the rest`
      );
  }
}

/** Each run case of `arm` its cells count, with the runs it counts of it. With `counts` (checked
 * by checkCounts), the counts a Job ran its run cases to (keyed `<label>\t<run case>`, its cell
 * lines), each run case of the arm they name, at its count: a Job that ran some cases or one family
 * has cells of those alone. Without them, every run case of the arm, at the runs ARMS gives it. */
function armRunCases(
  arm: OwnerCasesArm,
  counts: Readonly<Record<string, number>> | undefined
): { runCase: OwnerCasesCase; runs: number }[] {
  const all = OWNER_CASES.flatMap(runCasesOf).filter(({ runCase }) => runCase.arm === arm);
  if (counts === undefined) return all;
  return all.flatMap(({ runCase }) => {
    const count = counts[`${ARMS[arm].label}\t${ownerCasesCaseName(runCase)}`];
    return count === undefined ? [] : [{ runCase, runs: count }];
  });
}

/** `rows` by their run case's name (ownerCasesCaseName), each run case's in the order a cell takes
 * its first runs in (byNumber). */
function rowsByRunCase(rows: OwnerCasesRow[]): Map<string, OwnerCasesRow[]> {
  const groups = new Map<string, OwnerCasesRow[]>();
  for (const row of rows) {
    const name = ownerCasesCaseName(row.runCase);
    const group = groups.get(name);
    if (group === undefined) groups.set(name, [row]);
    else group.push(row);
  }
  for (const group of groups.values()) group.sort(byNumber);
  return groups;
}

/** One cell of an arm: an item the arm holds, whether it is a control of the arm, the runs it
 * counts (each run case of the item's sets that armRunCases gives, at its runs), and the scored
 * runs it counts: each run case's first scored runs by their number, up to its runs. A control
 * counts no run held to its bound, which did nothing a control can count. */
interface ArmCell {
  arm: OwnerCasesArm;
  item: OwnerCasesItem;
  control: boolean;
  count: number;
  counted: ReplayScoredRow[];
}
function armCells(
  groups: Map<string, OwnerCasesRow[]>,
  arm: OwnerCasesArm,
  runCases: { runCase: OwnerCasesCase; runs: number }[]
): ArmCell[] {
  return OWNER_CASES_ITEMS.filter((item) => item.arms.includes(arm)).flatMap((item) => {
    const control = ARMS[arm].controls.includes(item.id);
    const mine = runCases.filter(({ runCase }) => item.sets.includes(runCase.case.set));
    if (mine.length === 0) return [];
    const counted = mine.flatMap(({ runCase, runs }) =>
      (groups.get(ownerCasesCaseName(runCase)) ?? [])
        .flatMap(({ row }) =>
          row.outcome === "scored" && !(control && heldToBound(row)) ? [row] : []
        )
        .slice(0, runs)
    );
    return [
      {
        arm,
        item,
        control,
        count: mine.reduce((sum, { runs }) => sum + runs, 0),
        counted,
      },
    ];
  });
}
/** A counted run that wrote no plan (its replay record `planned` is 0). */
const wroteNoPlan = (row: ReplayScoredRow) => row.planned === 0;
/** The verdicts of a cell's counted runs on its item: of the runs that wrote a plan, how many pass,
 * fail, split and are pending; and how many wrote no plan, whatever their verdict. */
interface ArmTally {
  passes: number;
  fails: number;
  splits: number;
  pending: number;
  noPlan: number;
}
function armTally(cell: ArmCell): ArmTally {
  const verdicts = cell.counted
    .filter((row) => !wroteNoPlan(row))
    .map((row) => {
      const clause = row.clauses.find((each) => each.id === cell.item.id);
      if (clause === undefined) throw new Error(`${row.run} holds no clause ${cell.item.id}`);
      return clause.pass;
    });
  const of = (pass: ClausePass) => verdicts.filter((verdict) => verdict === pass).length;
  return {
    passes: of(true),
    fails: of(false),
    splits: of("split"),
    pending: of("pending"),
    noPlan: cell.counted.filter(wroteNoPlan).length,
  };
}
/** A cell's line (C7): its passes, splits, runs that wrote no plan and pending runs, and its verdict
 * (cellVerdict) by the check's rule, its splits and its runs that wrote no plan counted against the
 * side it proves (shownRuns): an item's cell holds when at least two thirds of its count show the
 * item (itemHolds), neither a split nor a run with no plan shown, and a control's when fewer than
 * half do (controlHolds), each split and each run with no plan shown. */
function armCellLine(cell: ArmCell, tally: ArmTally): CellLine {
  const holds = (cell.control ? controlHolds : itemHolds)(
    shownRuns(tally.passes, tally.splits + tally.noPlan, cell.control),
    cell.count
  );
  return CellLine.parse({
    scenario: "owner-cases",
    label: ARMS[cell.arm].label,
    cell: `${cell.control ? "control" : "item"}:${cell.arm}/${cell.item.id}`,
    count: cell.count,
    scored: cell.counted.length,
    passes: tally.passes,
    splits: tally.splits,
    noPlan: tally.noPlan,
    pending: tally.pending,
    verdict: cellVerdict(cell.counted.length, cell.count, tally.pending, holds),
  });
}

/** The cells of owner-cases' runs in `runsDir` (C7), in the order of the arms and their items: for
 * each arm, each item it holds, over the run cases armRunCases gives it from `counts`, counted by
 * the check's rule (armCellLine). An item's cell is `item:<arm>/<item>` and a control's
 * `control:<arm>/<item>`, under the arm's label. An arm or an item none of whose run cases is
 * counted has no cell. */
export function ownerCasesCells(
  runsDir: string,
  counts?: Readonly<Record<string, number>>
): CellLine[] {
  const rows = ownerCasesRows(runsDir);
  checkCounts(counts);
  const groups = rowsByRunCase(rows);
  return OWNER_CASES_ARMS.flatMap((arm) =>
    armCells(groups, arm, armRunCases(arm, counts)).map((cell) => armCellLine(cell, armTally(cell)))
  );
}

/**
 * The line `score.ts arms` prints for each arm that armRunCases gives a run case from `counts`: its
 * runs of those run cases that hold a row.json, its scored runs and its rig errors, then each
 * item's cell (armCellLine): how many of its counted runs that wrote a plan pass the item, fail it,
 * split on it (an item the panels judge) and are pending (while any are), and how many of them
 * wrote no plan (while any did), then its rule and its verdict, and where its splits decide that
 * verdict, what they would make it: an item that misses its bar and would clear it with its splits
 * counted as shown, or a control that does not hold and would with them counted as not shown. Then,
 * of the runs its cells count: the runs that wrote no plan, by name, which count against the arm;
 * the runs that met a read the case's records did not answer, with those paths; that met a read of
 * a document the stage withheld from them, with those paths; that made a gh call no route
 * answered, with those calls; that met a write the replay refused, with those routes (method and
 * path); that met a refusal Dispatch's own code made of a write, with those routes and the status
 * and code of each refusal; the runs that read one of the arm's texts in the case's checkout, by
 * name; the runs whose answered writes introduced a block pointer Dispatch's
 * `pmdoc.CheckBlockPointers` would refuse, by name with those pointers; how many filings the
 * stand-in stored without Dispatch's near-copy check over all of them (`uncheckedFilings`); how
 * many writes it stored that add or change a `:::check` block without the rule of a check block's
 * own attributes over all of them (`uncheckedCheckBlockWrites`); and how many reads of a captured
 * document's blocks the case's parser answered over all of them (`capturedBlockReads`), so a
 * reader sees how much of the arm's runs those known differences could touch:
 *   `arm <arm>, label <label>: <n> runs, <s> scored, <e> rig errors; <item> <p> pass, <f> fail[,
 *   <x> split][, <k> no plan][, <q> pending] of <scored> scored, passes at <k> of <count>, verdict
 *   <v>[, and would clear the bar if its <x> splits were counted as shown]; control <item> <p>
 *   pass, <f> fail[, <x> split][, <k> no plan][, <q> pending] of <scored> scored, holds when fewer
 *   than <k> of <count> pass, verdict <v>[, and would hold if its <x> splits were counted as not
 *   shown]; …; no plan written by <k> of <c> counted runs[: <run>, …]; uncaptured reads met by <m>
 *   of <c> counted runs[: <path>, …]; withheld reads met by <h> of <c> counted runs[: <path>, …];
 *   gh calls no route answered met by <g> of <c> counted runs[: <call>, …]; refused writes met by
 *   <w> of <c> counted runs[: <method> <path>, …]; writes Dispatch's own code refused met by <r> of
 *   <c> counted runs[: <method> <path> (<status> <code>), …]; the arm's texts in the checkout read
 *   by <t> of <c> counted runs[: <run>, …]; broken block pointers written by <b> of <c> counted
 *   runs[: <run> (<pointer>, …), …]; filings stored without Dispatch's near-copy check: <f> over
 *   <c> counted runs; writes adding or changing a check block stored without Dispatch's rule of
 *   its attributes: <w> over <c> counted runs; captured documents' blocks read with a made-up
 *   token, no ask and no embedding: <b> over <c> counted runs`
 * The verdict stays the rule's: a note on the splits changes none.
 */
export function ownerCasesArmLines(
  runsDir: string,
  counts?: Readonly<Record<string, number>>
): string[] {
  const rows = ownerCasesRows(runsDir);
  checkCounts(counts);
  const groups = rowsByRunCase(rows);
  /** How many of `counted` meet `records`, and each record once, after ": ". */
  const met = (
    counted: ReplayScoredRow[],
    records: (row: ReplayScoredRow) => readonly string[]
  ) => {
    const meeting = counted.filter((row) => records(row).length > 0);
    const named = [...new Set(meeting.flatMap(records))];
    return `${meeting.length} of ${counted.length} counted runs${named.length === 0 ? "" : `: ${named.join(", ")}`}`;
  };
  return OWNER_CASES_ARMS.flatMap((arm) => {
    const runCases = armRunCases(arm, counts);
    if (runCases.length === 0) return [];
    const names = new Set(runCases.map(({ runCase }) => ownerCasesCaseName(runCase)));
    const mine = rows.filter((each) => names.has(ownerCasesCaseName(each.runCase)));
    const cells = armCells(groups, arm, runCases);
    const counted = [
      ...new Map(cells.flatMap((cell) => cell.counted).map((row) => [row.run, row])).values(),
    ];
    const each = cells.map((cell) => {
      const tally = armTally(cell);
      const line = armCellLine(cell, tally);
      const tallies = [
        `${tally.passes} pass`,
        `${tally.fails} fail`,
        ...(cell.item.rule === undefined ? [`${tally.splits} split`] : []),
        ...(tally.noPlan > 0 ? [`${tally.noPlan} no plan`] : []),
        ...(tally.pending > 0 ? [`${tally.pending} pending`] : []),
      ].join(", ");
      const rule = cell.control
        ? `holds when fewer than ${controlBound(cell.count)} of ${cell.count} pass`
        : `passes at ${itemNeeds(cell.count)} of ${cell.count}`;
      // The splits decide the verdict where the cell fails and would hold with them counted the
      // other way, its runs with no plan counted as they are.
      const holds = cell.control ? controlHolds : itemHolds;
      const otherWay = tally.passes + (cell.control ? tally.noPlan : tally.splits);
      const decided = line.verdict === "fail" && holds(otherWay, cell.count);
      const splits = `its ${tally.splits} split${tally.splits === 1 ? "" : "s"}`;
      let note = "";
      if (decided)
        note = cell.control
          ? `, and would hold if ${splits} were counted as not shown`
          : `, and would clear the bar if ${splits} were counted as shown`;
      return `${cell.control ? "control " : ""}${cell.item.id} ${tallies} of ${line.scored} scored, ${rule}, verdict ${line.verdict}${note}`;
    });
    const scored = mine.filter(({ row }) => row.outcome === "scored").length;
    const records = [
      `no plan written by ${met(counted, (row) => (wroteNoPlan(row) ? [row.run] : []))}`,
      `uncaptured reads met by ${met(counted, (row) => row.uncaptured)}`,
      `withheld reads met by ${met(counted, (row) => row.withheld)}`,
      `gh calls no route answered met by ${met(counted, (row) => row.noRoute)}`,
      `refused writes met by ${met(counted, (row) =>
        row.refusedWrites.map((write) => `${write.method} ${write.path}`)
      )}`,
      `writes Dispatch's own code refused met by ${met(counted, (row) =>
        row.dispatchRefusals.map(
          ({ method, path, refusal }) => `${method} ${path} (${refusal.status} ${refusal.code})`
        )
      )}`,
      `the arm's texts in the checkout read by ${met(counted, (row) =>
        row.ownerTextReads.length > 0 ? [row.run] : []
      )}`,
      `broken block pointers written by ${met(counted, (row) =>
        row.brokenPointers.length > 0
          ? [`${row.run} (${row.brokenPointers.map((entry) => entry.pointer).join(", ")})`]
          : []
      )}`,
      `filings stored without Dispatch's near-copy check: ${counted.reduce(
        (sum, row) => sum + row.uncheckedFilings,
        0
      )} over ${counted.length} counted runs`,
      `writes adding or changing a check block stored without Dispatch's rule of its attributes: ${counted.reduce(
        (sum, row) => sum + row.uncheckedCheckBlockWrites,
        0
      )} over ${counted.length} counted runs`,
      `captured documents' blocks read with a made-up token, no ask and no embedding: ${counted.reduce(
        (sum, row) => sum + row.capturedBlockReads,
        0
      )} over ${counted.length} counted runs`,
    ];
    return [
      `arm ${arm}, label ${ARMS[arm].label}: ${mine.length} runs, ${scored} scored, ${mine.length - scored} rig errors; ${[...each, ...records].join("; ")}`,
    ];
  });
}
