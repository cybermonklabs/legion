// Moves the entries that each release used to add to docs/kubernetes.md into files of their own,
// so two pull requests that each add one touch no line in common:
//
// - each section that says how to roll a release back (a `####` heading opening "Rolling back " or
//   "Rolling out and rolling back ") becomes docs/kubernetes/rollback/<its anchor>.md, whose `#`
//   heading is the section's;
// - each entry of the list of the store migrations recorded above the phase entry (the lines after
//   "The migrations recorded above this one are these.") becomes docs/kubernetes/migrations/<the
//   migration it opens on>.md;
// - each line of the later releases' ways back that run before the contract 146 block and the phase
//   entry's (the lines after "The test runs no way back but the two blocks.") joins the file of the
//   migration it is about, after that migration's entry.
//
// A section in STUBBED, the sections the split of 2026-11-30 moved, keeps its heading in the guide
// over one line that names its file, so every link and every citation that names the guide and
// the section still reaches it. A section added after that has a file and no heading in the guide.
// Every link of the moved text is rewritten for the file it moves to, and every link of the guide
// to a moved section names that section's file. A guide with nothing to move is left as it is, so a
// second run changes nothing.
//
// `bun scripts/kubernetes-guide-entries.ts [--root <dir>]` splits <dir>/docs/kubernetes.md and
// writes the guide and each file under <dir>, the repository's root by default, naming each file it
// writes.
//
// `--carry` carries a branch that wrote into the old guide over the split. Merge main into the
// branch; git merges a branch that changed only text the split leaves with no conflict, and needs
// nothing more. Where the merge stops on the guide, run this while the merge is open: it takes the
// layout at the merge base of HEAD and MERGE_HEAD, at HEAD and at MERGE_HEAD, each the files of
// docs/kubernetes/ with that commit's guide split over them, and merges each file three ways, the
// merge base as the base, so the branch's edits land in the files the split moved them to beside
// every edit of main's, before the split or after it. It writes each file, names each one a conflict
// is left in and then exits 1, and otherwise exits 0; then `git add docs/kubernetes.md
// docs/kubernetes` and commit the merge. It refuses a merge with more than one merge base.
//
// Neither mode writes over a file that holds other text than the split gives it: the plain mode
// refuses, naming each such file, before it writes anything, and so does --carry where one side's
// guide and files disagree. Two rollback sections of one anchor are refused too, since both would
// be one file.
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, posix, resolve } from "node:path";
import { parseArgs } from "node:util";

/** The guide, from the repository's root. */
export const GUIDE = "docs/kubernetes.md";
const GUIDE_DIR = "docs";
const ROLLBACK_DIR = "docs/kubernetes/rollback";
const MIGRATIONS_DIR = "docs/kubernetes/migrations";

/** The guide after the split, and each file the split writes, by its path from the root. */
export interface Layout {
  guide: string;
  files: Map<string, string>;
}

const ROLLBACK_HEADING = /^#### (Rolling back |Rolling out and rolling back )(.*?)\s*$/;
const HEADING = /^(#{1,6})[ \t]+(.*?)[ \t]*$/;
const FENCE = /^[ \t]*(```|~~~)/;
const MIGRATION_NAME = /\b\d{14}_[A-Za-z0-9_]+/;
const MIGRATION_ENTRY = /^\d{14}_[A-Za-z0-9_]+/;
const LIST_OPENING = "The migrations recorded above this one are these.";
const LIST_END = "The `20261111225552` is the identifier of ";
const LIST_POINTER =
  "The migrations recorded above this one each have a file of their own in [`docs/kubernetes/migrations/`](kubernetes/migrations/), named for the migration, which says what it adds or changes and what this block does to it.";
const LEDGER_AFTER = "The test runs no way back but the two blocks.";
const LEDGER_POINTER =
  "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/kubernetes/migrations/`](kubernetes/migrations/).";
const LEDGER_ENTRY =
  /^(A rollback of a store that |`\d{14}_[A-Za-z0-9_]+\.up\.sql`, of |#\d+'s release still adds )/;

/** The ledger lines that name no migration first, or name another first, and the migration each
 * is about. Every other line is about the first migration it names. */
const LEDGER_MIGRATION: Array<[string, string]> = [
  ["A rollback of a store that #5285's release migrated", "20261125023100_pod_replacements"],
  [
    "A rollback of a store that the release that counts each step's models migrated",
    "20261125171320_launch_model_totals",
  ],
  ["#4194's release still adds one statement", "20261126001514_pod_release_give_ups"],
  [
    "A rollback of a store that the release that runs a closed issue's retro after its close migrated",
    "20261126164240_run_retros",
  ],
];

/** The sections the split of 2026-11-30 moved, whose headings the guide keeps. */
export const STUBBED: ReadonlySet<string> = new Set([
  "Rolling back the upgrade",
  "Rolling back below the release that guards an issue pod's memory",
  "Rolling back below the release that guards the controller's pod's memory",
  "Rolling back this release",
  "Rolling back the release whose check report names its check",
  "Rolling back the release whose look report gives its look id",
  "Rolling back the release whose cap counts issues",
  "Rolling back the release that keeps a slot to the merge",
  "Rolling back the release that keeps the commit a reviewer last read",
  "Rolling back the release that tells the merger of a merge-queue removal",
  "Rolling back the release that asks the merger to merge the base forward",
  "Rolling back the release that removes the project merge holds",
  "Rolling back the release whose controller acts on agents and whose daemon tells a held role of a merge hold",
  "Rolling back the release that reads a claim again after the store refuses its write",
  "Rolling back the release that merges a conflicting head forward in its phase",
  "Rolling back the release that gives up on intake messages",
  "Rolling back the release that publishes each issue's role sessions to Dispatch",
  "Rolling back the release that takes the role of a result from its session",
  "Rolling out and rolling back the release that publishes the daemon's state events",
  "Rolling back the release that releases a left session's claim",
  "Rolling back the broker release that holds a pod's grants to the daemon that enrolled it",
  "Rolling back the release that records each step",
  "Rolling back the release that rates each plan",
  "Rolling back the release that runs a task's steps in any order",
  "Rolling back the release that counts each step's models",
  "Rolling back the release that holds every worker while a merge forward is owed",
  "Rolling back the release whose owner's plan picks the steps",
  "Rolling back the release that records each task's needs",
  "Rolling back the release whose experiment sets how each issue is done",
  "Rolling back the release that names the variant on each step record",
  "Rolling back the release that lets the owning architect's status stand",
  "Rolling back the release that tells a holder of an approved new version",
  "Rolling back the release whose update round ends at its bound",
  "Rolling back the release that names what nothing starts",
  "Rolling back the release that names undelivered hook prompts on the issue",
  "Rolling back the release that frees the slot past review",
  "Rolling back the release that fences each value of the copy of Dispatch's issues",
  "Rolling back the release that runs a closed issue's retro after its close",
  "Rolling back the release that holds a parent's start while a child of it is open",
  "Rolling back the release whose design gate follows Dispatch's approval verdict",
  "Rolling back below the release that trims an issue pod's volume",
  "Rolling back idle release",
  "Rolling back the release that keeps no saved workspace",
  "Rolling back the project pause",
]);

/** The anchor GitHub gives a heading: lower case, each space a hyphen, and every character but a
 * letter, a digit, a hyphen and an underscore dropped (sectionAnchor in
 * packages/daemon/internal/textcheck/migration_entry_link_test.go). */
export function anchorOf(heading: string): string {
  let anchor = "";
  for (const character of heading.toLowerCase()) {
    if (character === " ") anchor += "-";
    else if (/[\p{L}\p{N}_-]/u.test(character)) anchor += character;
  }
  return anchor;
}

/** The line of the guide that stands for a moved section, under its heading. */
function stubOf(anchor: string): string {
  const path = `${ROLLBACK_DIR}/${anchor}.md`;
  return `This section is a file of its own: [\`${path}\`](${posix.relative(GUIDE_DIR, path)}).`;
}

/** Whether each line stands inside a fenced block, the fence lines included. */
function fenced(lines: string[]): boolean[] {
  let open: string | null = null;
  return lines.map((line) => {
    const fence = FENCE.exec(line)?.[1];
    if (open === null) {
      if (fence) open = fence;
      return fence !== undefined;
    }
    if (fence === open) open = null;
    return true;
  });
}

/**
 * `text`, read where the guide stood, with each link rewritten for a file at `to` (a path from the
 * root): a link to a moved section names that section's file, a link to another section of the
 * guide names the guide, and a relative path is resolved from the guide's directory. A link inside
 * a fenced block or a code span is left as it is.
 */
function relinked(text: string, to: string, moved: ReadonlySet<string>): string {
  const lines = text.split("\n");
  const inFence = fenced(lines);
  const fromDir = posix.dirname(to);
  const rewrite = (target: string) => {
    if (/^[a-z][a-z0-9+.-]*:/i.test(target)) return target;
    let path: string;
    let anchor = "";
    const hash = target.indexOf("#");
    if (hash >= 0) {
      anchor = target.slice(hash + 1);
      path = target.slice(0, hash);
    } else path = target;
    const file = path === "" ? GUIDE : posix.normalize(posix.join(GUIDE_DIR, path));
    if (file === GUIDE && moved.has(anchor))
      return posix.relative(fromDir, `${ROLLBACK_DIR}/${anchor}.md`);
    if (to === GUIDE) return target;
    if (file === to) return anchor === "" ? target : `#${anchor}`;
    const relative = posix.relative(fromDir, file) + (path.endsWith("/") ? "/" : "");
    return anchor === "" ? relative : `${relative}#${anchor}`;
  };
  return lines
    .map((line, i) => {
      if (inFence[i]) return line;
      // Even pieces stand outside code spans.
      return line
        .split(/(`+[^`]*`+)/)
        .map((piece, j) =>
          j % 2 === 1 ? piece : piece.replace(/\]\(([^)\s]+)\)/g, (_, t) => `](${rewrite(t)})`)
        )
        .join("");
    })
    .join("\n");
}

/** A moved section: its heading's words and the lines under the heading. */
interface Section {
  heading: string;
  body: string[];
}

/**
 * The guide split, `stubbed` naming the sections whose headings it keeps: the guide and every file
 * the split writes (see the header of this file).
 */
export function splitGuide(guide: string, stubbed: ReadonlySet<string> = STUBBED): Layout {
  const lines = guide.split("\n");
  const inFence = fenced(lines);
  const files = new Map<string, string>();
  const sections: Section[] = [];
  // The anchor of each section the guide holds in a file: moved now, or before.
  const moved = new Set<string>();
  // The heading of each rollback section met so far, by its anchor.
  const headingOf = new Map<string, string>();
  const kept: string[] = [];
  const keptFence: boolean[] = [];
  // Pass 1: lift each rollback section with a body out of the guide.
  for (let i = 0; i < lines.length; i++) {
    const opens = inFence[i] ? null : ROLLBACK_HEADING.exec(lines[i]);
    if (!opens) {
      kept.push(lines[i]);
      keptFence.push(inFence[i]);
      continue;
    }
    const heading = lines[i].slice(5).trim();
    let end = i + 1;
    while (end < lines.length) {
      const level = inFence[end] ? null : HEADING.exec(lines[end])?.[1].length;
      if (level !== undefined && level !== null && level <= 4) break;
      end++;
    }
    // The blank lines and HTML anchors before the next heading stay with the guide.
    let last = end;
    while (
      last > i + 1 &&
      (lines[last - 1].trim() === "" || /^<a id="[^"]*"><\/a>$/.test(lines[last - 1]))
    )
      last--;
    const body = lines.slice(i + 1, last);
    const text = body.filter((line) => line.trim() !== "");
    const anchor = anchorOf(heading);
    // Two sections of one anchor would be one file, the second written over the first, and a link
    // to the anchor reaches the first alone: refused, naming both.
    const first = headingOf.get(anchor);
    if (first !== undefined) {
      throw new Error(
        `${GUIDE} has two sections headed "${first}" and "${heading}", whose anchor #${anchor} names ` +
          `one file, ${ROLLBACK_DIR}/${anchor}.md: give one of them another heading`
      );
    }
    headingOf.set(anchor, heading);
    moved.add(anchor);
    if (text.length === 1 && text[0] === stubOf(anchor)) {
      for (let k = i; k < end; k++) {
        kept.push(lines[k]);
        keptFence.push(inFence[k]);
      }
    } else {
      sections.push({ heading, body });
      // A kept heading stands over its one line; the blank lines and anchors before the next
      // heading follow it. A section with no heading kept leaves only the anchors.
      const after = lines.slice(last, end);
      const rest = stubbed.has(heading)
        ? [lines[i], "", stubOf(anchor), ...after]
        : after.filter((line) => line.trim() !== "");
      kept.push(...rest);
      keptFence.push(...rest.map(() => false));
    }
    i = end - 1;
  }
  for (const { heading, body } of sections) {
    const path = `${ROLLBACK_DIR}/${anchorOf(heading)}.md`;
    const bodyFence = fenced(body);
    const shifted = body.map((line, k) => {
      const deeper = HEADING.exec(line);
      return deeper && deeper[1].length > 4 && !bodyFence[k] ? line.slice(3) : line;
    });
    while (shifted.length > 0 && shifted[0].trim() === "") shifted.shift();
    files.set(path, `${relinked([`# ${heading}`, "", ...shifted].join("\n"), path, moved)}\n`);
  }
  // Pass 2: the migration list and the ledger of later ways back, each line of the guide.
  const out: string[] = [];
  const entries = new Map<string, string[]>();
  const ledger: Array<[string, string[]]> = [];
  for (let i = 0; i < kept.length; i++) {
    const line = kept[i];
    if (keptFence[i]) {
      out.push(line);
      continue;
    }
    if (line === LIST_OPENING) {
      let end = i + 1;
      while (end < kept.length && !kept[end].startsWith(LIST_END)) end++;
      if (end === kept.length)
        throw new Error(
          `${GUIDE}: the list after "${LIST_OPENING}" has no line opening "${LIST_END}"`
        );
      let current: string[] | null = null;
      for (const entry of kept.slice(i + 1, end)) {
        const name = MIGRATION_ENTRY.exec(entry)?.[0];
        if (name) {
          current = entries.get(name) ?? [];
          entries.set(name, current);
        } else if (!current) {
          throw new Error(
            `${GUIDE}: the list of the migrations above the phase entry opens on a line naming no migration: ${entry}`
          );
        }
        current.push(entry);
      }
      out.push(LIST_POINTER);
      i = end - 1;
      continue;
    }
    if (line === LEDGER_AFTER && LEDGER_ENTRY.test(kept[i + 1] ?? "")) {
      out.push(line, LEDGER_POINTER);
      let k = i + 1;
      while (k < kept.length && kept[k].trim() !== "") {
        if (LEDGER_ENTRY.test(kept[k])) {
          const named =
            LEDGER_MIGRATION.find(([opening]) => kept[k].startsWith(opening))?.[1] ??
            MIGRATION_NAME.exec(kept[k])?.[0];
          if (!named)
            throw new Error(
              `${GUIDE}: a line of the later ways back names no migration: ${kept[k]}`
            );
          ledger.push([named, [kept[k]]]);
        } else ledger[ledger.length - 1][1].push(kept[k]);
        k++;
      }
      i = k - 1;
      continue;
    }
    out.push(line);
  }
  const ledgerOf = new Map<string, string[]>();
  for (const [name, text] of ledger) ledgerOf.set(name, [...(ledgerOf.get(name) ?? []), ...text]);
  for (const name of new Set([...entries.keys(), ...ledgerOf.keys()])) {
    const path = `${MIGRATIONS_DIR}/${name}.md`;
    const parts = [entries.get(name), ledgerOf.get(name)].filter((part) => part !== undefined);
    files.set(
      path,
      `${relinked(parts.map((part) => part.join("\n")).join("\n\n"), path, moved)}\n`
    );
  }
  return { guide: relinked(out.join("\n"), GUIDE, moved), files };
}

/** `path` at `rev` in the repository at `root`, or undefined where `rev` holds no such file. */
function shown(root: string, rev: string, path: string): string | undefined {
  const result = spawnSync("git", ["-C", root, "show", `${rev}:${path}`], {
    encoding: "utf8",
    maxBuffer: 1 << 28,
  });
  return result.status === 0 ? result.stdout : undefined;
}

/** `ours` and `theirs` merged over `base` (git merge-file), an absent file as undefined, and
 * whether a conflict is left in it. */
function merged(
  base?: string,
  ours?: string,
  theirs?: string
): { text?: string; conflict: boolean } {
  if (ours === theirs || theirs === base) return { text: ours, conflict: false };
  if (ours === base) return { text: theirs, conflict: false };
  const directory = mkdtempSync(join(tmpdir(), "kubernetes-guide-carry-"));
  try {
    const files = ["ours", "base", "theirs"].map((side) => join(directory, side));
    for (const [i, text] of [ours, base, theirs].entries()) writeFileSync(files[i], text ?? "");
    const result = spawnSync(
      "git",
      ["merge-file", "-p", "-L", "HEAD", "-L", "the merge base", "-L", "MERGE_HEAD", ...files],
      { encoding: "utf8", maxBuffer: 1 << 28 }
    );
    if (result.status === null || result.status < 0)
      throw new Error(`git merge-file: ${result.stderr}`);
    return { text: result.stdout, conflict: result.status > 0 };
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
}

/**
 * The layout at `rev` in the repository at `root`: the files of docs/kubernetes/ that `rev` holds,
 * with the guide at `rev` split over them, so a commit before the split and one after it read
 * alike. A file the split gives that `rev` already holds with other text is refused, naming it,
 * since either text would be lost.
 */
function layoutAt(root: string, rev: string): Layout {
  const guide = shown(root, rev, GUIDE);
  if (guide === undefined) throw new Error(`${rev} holds no ${GUIDE}`);
  const layout = splitGuide(guide);
  const listed = spawnSync(
    "git",
    ["-C", root, "ls-tree", "-r", "--name-only", rev, "--", "docs/kubernetes/"],
    { encoding: "utf8" }
  );
  if (listed.status !== 0) throw new Error(`git ls-tree ${rev}: ${listed.stderr}`);
  const files = new Map<string, string>();
  for (const path of listed.stdout.split("\n").filter(Boolean)) {
    const text = shown(root, rev, path);
    if (text !== undefined) files.set(path, text);
  }
  const clashes = [...layout.files]
    .filter(([path, text]) => files.has(path) && files.get(path) !== text)
    .map(([path]) => path);
  if (clashes.length > 0) {
    throw new Error(
      `${rev}'s ${GUIDE} holds the text of ${clashes.join(", ")}, which ${rev} also holds with other ` +
        "text: move the guide's text into each file by hand on that side, then run --carry again"
    );
  }
  for (const [path, text] of layout.files) files.set(path, text);
  return { guide: layout.guide, files };
}

/** The carry over the split (see the header of this file), in the repository at `root`. */
async function carry(root: string): Promise<boolean> {
  if (shown(root, "MERGE_HEAD", GUIDE) === undefined) {
    throw new Error("--carry runs while a merge is open: git merge <main> first");
  }
  const found = spawnSync("git", ["-C", root, "merge-base", "--all", "HEAD", "MERGE_HEAD"], {
    encoding: "utf8",
  });
  const bases = found.stdout.split("\n").filter(Boolean);
  if (found.status !== 0 || bases.length !== 1) {
    throw new Error(
      `HEAD and MERGE_HEAD have ${bases.length} merge bases (${bases.join(", ") || found.stderr.trim()}), ` +
        "and the carry merges over one: carry the guide by hand"
    );
  }
  const [base, ours, theirs] = [bases[0], "HEAD", "MERGE_HEAD"].map((rev) => layoutAt(root, rev));
  const paths = new Set([
    GUIDE,
    ...base.files.keys(),
    ...ours.files.keys(),
    ...theirs.files.keys(),
  ]);
  let clean = true;
  for (const path of paths) {
    const of = (layout: Layout) => (path === GUIDE ? layout.guide : layout.files.get(path));
    const { text, conflict } = merged(of(base), of(ours), of(theirs));
    if (text === undefined) {
      await rm(join(root, path), { force: true });
      continue;
    }
    await mkdir(dirname(join(root, path)), { recursive: true });
    await writeFile(join(root, path), text);
    if (conflict) {
      clean = false;
      process.stderr.write(`kubernetes-guide-entries.ts: ${path}: a conflict is left in it\n`);
    }
  }
  return clean;
}

/** The text of the file at `path`, or undefined where there is none. */
async function held(path: string): Promise<string | undefined> {
  try {
    return await readFile(path, "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

async function main() {
  const { values } = parseArgs({
    options: { root: { type: "string" }, carry: { type: "boolean", default: false } },
    strict: true,
    allowPositionals: false,
  });
  const root = resolve(values.root ?? join(import.meta.dir, ".."));
  if (values.carry) {
    if (!(await carry(root))) process.exit(1);
    return;
  }
  const layout = splitGuide(await readFile(join(root, GUIDE), "utf8"));
  // Every file is checked before any is written, so a refusal leaves the tree as it was.
  const clashes: string[] = [];
  for (const [path, text] of layout.files) {
    const before = await held(join(root, path));
    if (before !== undefined && before !== text) clashes.push(path);
  }
  if (clashes.length > 0) {
    throw new Error(
      `${GUIDE} holds the text of ${clashes.join(", ")}, and each of those files already holds other ` +
        "text, so nothing was written. Where a merge of main kept this file's old sections, redo the " +
        "merge (git merge --abort, then git merge again) and run --carry while it is open; else move " +
        "the text into each file by hand"
    );
  }
  for (const [path, text] of [[GUIDE, layout.guide] as const, ...layout.files]) {
    await mkdir(dirname(join(root, path)), { recursive: true });
    await writeFile(join(root, path), text);
    process.stdout.write(`${path}\n`);
  }
}

if (import.meta.main) {
  main().catch((error) => {
    process.stderr.write(
      `kubernetes-guide-entries.ts: ${error instanceof Error ? error.message : error}\n`
    );
    process.exit(1);
  });
}
