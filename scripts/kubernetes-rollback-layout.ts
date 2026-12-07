import { posix } from "node:path";

/** The guide, from the repository's root. */
export const GUIDE = "docs/kubernetes.md";
const GUIDE_DIR = "docs";
const ROLLBACK_DIR = "docs/rollbacks/sections";
const MIGRATIONS_DIR = "docs/rollbacks";
export const CANONICAL_ROLLBACK_DIRS = [MIGRATIONS_DIR, ROLLBACK_DIR] as const;
const LEGACY_ROLLBACK_DIR = "docs/kubernetes/rollback";
const LEGACY_MIGRATIONS_DIR = "docs/kubernetes/migrations";

/** The guide after the split, each file it writes, and any occupied generated page it must refuse. */
export interface Layout {
  guide: string;
  files: Map<string, string>;
  conflicts?: Set<string>;
  removed?: ReadonlySet<string>;
}

const ROLLBACK_HEADING = /^#### (Rolling back |Rolling out and rolling back )(.*?)\s*$/;
const HEADING = /^(#{1,6})[ \t]+(.*?)[ \t]*$/;
const FENCE = /^[ \t]*(```|~~~)/;
const MIGRATION_NAME = /\b\d{14}_[A-Za-z0-9_]+/;
const MIGRATION_ENTRY = /^\d{14}_[A-Za-z0-9_]+/;
const LIST_OPENING = "The migrations recorded above this one are these.";
const LIST_END = "The `20261111225552` is the identifier of ";
const LIST_POINTER =
  "Each migration recorded above the phase entry has its entry in a file of its own in [`docs/rollbacks/`](rollbacks/README.md), named for the migration.";
const LEGACY_LIST_POINTER =
  "The migrations recorded above this one each have a file of their own in [`docs/kubernetes/migrations/`](kubernetes/migrations/), named for the migration, which says what it adds or changes and what this block does to it.";
const TRANSITION_POINTER =
  "Each migration recorded after 20261202072600_task_copies has its entry in a file of its own, [`docs/rollbacks/<migration>.md`](rollbacks/README.md), and those files, in name order, are the rest of this list.";
const LEDGER_AFTER = "The test runs no way back but the two blocks.";
const LEDGER_POINTER =
  "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/rollbacks/`](rollbacks/README.md).";
const LEGACY_LEDGER_POINTER =
  "A later release whose rollback runs a way back before the two blocks says so in its migration's file in [`docs/kubernetes/migrations/`](kubernetes/migrations/).";
const LEDGER_ENTRY =
  /^(A rollback of a store that |`\d{14}_[A-Za-z0-9_]+\.up\.sql`, of |#\d+'s release still adds )/;
/** This opening also appears in ordinary prose, so it identifies an entry only inside the ledger. */
const LEDGER_PAST = /^A rollback past /;
/** The other way a ways-back line has been written, which the ledger moves as a line after another
 * and refuses on its own. */
const OTHER_WAYS_BACK = /^On a store that #\d+'s release( or a later one)? migrated/;
/** A bold procedure title also starts a new paragraph of procedure prose. */
const BOLD_PROCEDURE_TITLE = /^\*\*.+\.\*\*$/;
const POINTER = /^This section is a file of its own: \[`[^`]+`\]\(([^)#]+)#([\p{L}\p{N}_-]+)\)\.$/u;
const LEGACY_POINTER =
  /^This section is a file of its own: \[`docs\/kubernetes\/rollback\/([\p{L}\p{N}_-]+)\.md`\]\(kubernetes\/rollback\/\1\.md\)\.$/u;

/** The initial homes that no inline migration link can identify in an unsplit guide. */
const PRIMARY_SECTION_MIGRATION: Record<string, string> = {
  "rolling-back-the-release-whose-controller-acts-on-agents-and-whose-daemon-tells-a-held-role-of-a-merge-hold":
    "20261115060739_claim_suspended_by_controller",
  "rolling-back-the-release-that-records-each-step":
    "20261117000528_outbox_kinds_with_the_step_record",
  "rolling-back-the-release-whose-owners-plan-picks-the-steps": "20261117034837_issue_plans",
  "rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open":
    "20261114064234_design_gate_basis",
  "rolling-back-idle-release": "20261120210000_issue_release_committed",
  "rolling-back-the-release-that-keeps-no-saved-workspace":
    "20261123050533_idle_release_keeps_no_workspace",
  "rolling-back-the-release-that-adds-the-request-kind-the-merge-read-kind-and-the-never-merged-column":
    "20261201223438_merged_new_work",
  "rolling-back-the-release-that-closes-an-issue-when-its-checks-pass":
    "20261201223437_done_by_checks",
  "rolling-back-the-project-pause": "20261115194357_project_pause",
};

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
  [
    "A rollback of a store that the release that closes an issue when its checks pass migrated",
    "20261201223437_done_by_checks",
  ],
];

/** The historical sections whose headings remain in the guide so existing links still work. */
export const STUBBED: ReadonlySet<string> = new Set([
  "Rolling back the upgrade",
  "Rolling back below the release that guards an issue pod's memory",
  "Rolling back below the release that guards the controller's pod's memory",
  "Rolling back below the release that ends an issue pod's grown agent",
  "Rolling back below the release that sets each session's GitHub REST budget",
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
  "Rolling back the release that tells the controller of a start that waits for its pod",
  "Rolling back the release that reads the slots",
  "Rolling back the release that continues the roles of a pod the cluster ended",
  "Rolling back the release that writes an acceptance before it records it",
  "Rolling back the release that publishes each issue's role sessions to Dispatch",
  "Rolling back the release that takes the role of a result from its session",
  "Rolling out and rolling back the release that publishes the daemon's state events",
  "Rolling back the release that releases a left session's claim",
  "Rolling back the broker release that holds a pod's grants to the daemon that enrolled it",
  "Rolling back the release that records each step",
  "Rolling back the release that rates each plan",
  "Rolling back the release that binds an admission slot to a review approval",
  "Rolling back the release that runs a task's steps in any order",
  "Rolling back the release that counts each step's models",
  "Rolling back the release that holds every worker while a merge forward is owed",
  "Rolling back the release that names the checks a merge forward waits on",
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
  "Rolling back below the release whose owner does a step",
  "Rolling back the release that tells an architect its base merged",
  "Rolling back the release that wakes a role on a followed topic",
  "Rolling back the release that adds the request kind, the merge read kind and the never-merged column",
  "Rolling back the release that closes an issue when its checks pass",
  "Rolling back the release whose deployment defines roles",
  "Rolling out and rolling back the release whose status writes name their reading",
  "Rolling back the release that reads every head of a held pod",
]);

/** The anchor GitHub gives a heading: lower case, each space a hyphen, and every character but a
 * letter, a digit, a hyphen and an underscore dropped (sectionAnchor in
 * packages/daemon/internal/textcheck/migration_entry_link_test.go). */
function anchorOf(heading: string): string {
  let anchor = "";
  for (const character of heading.toLowerCase()) {
    if (character === " ") anchor += "-";
    else if (/[\p{L}\p{N}_-]/u.test(character)) anchor += character;
  }
  return anchor;
}

/** The line of the guide that stands for a moved section, under its heading. */
function stubOf(anchor: string, path: string): string {
  return `This section is a file of its own: [\`${path}\`](${posix.relative(GUIDE_DIR, path)}#${anchor}).`;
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

/** A blank line and a fenced line both terminate prose spans in the guide. */
function blankOrFenced(line: string, inFence: boolean): boolean {
  return inFence || line.trim() === "";
}

/** Find explicit first-line links to procedures in the migration list. */
function inlineProcedureOwners(
  lines: string[],
  inFence: boolean[],
  includeLegacy: boolean = false
): Map<string, string> {
  const owners = new Map<string, string>();
  let listing = false;
  for (const [i, line] of lines.entries()) {
    if (inFence[i]) continue;
    if (
      line === LIST_OPENING ||
      line === LIST_POINTER ||
      (includeLegacy && line === LEGACY_LIST_POINTER)
    ) {
      listing = true;
      continue;
    }
    if (!listing) continue;
    if (line.startsWith(LIST_END)) break;
    const migration = MIGRATION_ENTRY.exec(line)?.[0];
    if (migration === undefined) continue;
    for (const match of line.matchAll(
      /\[(?:Rolling back |Rolling out and rolling back )[^\]]+\]\(#([\p{L}\p{N}_-]+)\)/gu
    )) {
      const anchor = match[1];
      if (anchor === undefined) continue;
      const before = owners.get(anchor);
      if (before === undefined || migration < before) owners.set(anchor, migration);
    }
  }
  return owners;
}

interface RollbackSection {
  heading: string;
  anchor: string;
  start: number;
  body: string[];
  end: number;
  last: number;
  pointer?: string;
}

/** Read every rollback section once, including the pointer that already names its destination. */
function rollbackSections(
  lines: string[],
  inFence: boolean[],
  includeLegacy: boolean = false
): RollbackSection[] {
  const sections: RollbackSection[] = [];
  const headings = new Map<string, string>();
  for (let start = 0; start < lines.length; start++) {
    const line = lines[start];
    if (line === undefined || inFence[start] === true || !ROLLBACK_HEADING.test(line)) continue;
    const heading = line.slice(5).trim();
    const anchor = anchorOf(heading);
    const first = headings.get(anchor);
    if (first !== undefined) {
      throw new Error(
        `${GUIDE} has two sections headed "${first}" and "${heading}", whose anchor #${anchor} names one destination`
      );
    }
    headings.set(anchor, heading);
    let end = start + 1;
    while (end < lines.length) {
      const line = lines[end];
      if (line === undefined) break;
      const level = inFence[end] === true ? undefined : HEADING.exec(line)?.[1]?.length;
      if (level !== undefined && level <= 4) break;
      end++;
    }
    let last = end;
    while (last > start + 1) {
      const line = lines[last - 1];
      if (line === undefined || (line.trim() !== "" && !/^<a id="[^"]*"><\/a>$/.test(line))) break;
      last--;
    }
    const body = lines.slice(start + 1, last);
    const text = body.filter((line) => line.trim() !== "");
    const onlyText = text.length === 1 ? text[0] : undefined;
    const direct = onlyText === undefined ? null : POINTER.exec(onlyText);
    const legacy = includeLegacy && onlyText !== undefined ? LEGACY_POINTER.exec(onlyText) : null;
    const directAnchor = direct?.[2];
    if (direct && directAnchor !== anchor) {
      throw new Error(`${GUIDE}'s pointer for #${anchor} names #${directAnchor}`);
    }
    const legacyAnchor = legacy?.[1];
    if (legacy && legacyAnchor !== anchor) {
      throw new Error(`${GUIDE}'s legacy pointer for #${anchor} names #${legacyAnchor}`);
    }
    const section: RollbackSection = { heading, anchor, start, body, end, last };
    const directPath = direct?.[1];
    if (directPath !== undefined)
      section.pointer = posix.normalize(posix.join(GUIDE_DIR, directPath));
    sections.push(section);
  }
  return sections;
}

function migrationAt(path: string): string | undefined {
  return path.match(
    /^(?:docs\/kubernetes\/migrations|docs\/rollbacks)\/(\d{14}_[A-Za-z0-9_]+)\.md$/
  )?.[1];
}

/** A completed migration page starts with the entry for the migration it names. */
export function assertCarryMigrationEntry(path: string, text: string): void {
  const migration = posix.dirname(path) === MIGRATIONS_DIR ? migrationAt(path) : undefined;
  if (migration !== undefined && MIGRATION_ENTRY.exec(text)?.[0] !== migration) {
    throw new Error(
      `${path}: the merge would leave a migration page without its entry. Nothing was written`
    );
  }
}

function fallbackSectionPath(
  anchor: string,
  knownMigrations: ReadonlySet<string>,
  linkedMigrations: ReadonlyMap<string, string>
): string {
  const primary = PRIMARY_SECTION_MIGRATION[anchor];
  const migration =
    primary !== undefined && knownMigrations.has(primary) ? primary : linkedMigrations.get(anchor);
  return migration === undefined
    ? `${ROLLBACK_DIR}/${anchor}.md`
    : `${MIGRATIONS_DIR}/${migration}.md`;
}

/** A guide snapshot whose rollback destinations contribute to one carry's shared map. */
interface RollbackSnapshot {
  guide: string;
  pages: ReadonlyMap<string, string | undefined>;
  includeLegacy?: boolean;
  source?: string;
}

export function isCanonicalRollbackPage(path: string): boolean {
  return markdownPageIn(path, ...CANONICAL_ROLLBACK_DIRS);
}

/** Former split pages can be removed by carry, but are never output destinations. */
export function isLegacyCarryPage(path: string): boolean {
  return markdownPageIn(path, LEGACY_MIGRATIONS_DIR, LEGACY_ROLLBACK_DIR);
}

function markdownPageIn(path: string, directory: string, second: string): boolean {
  const parent = posix.dirname(path);
  const name = posix.basename(path);
  return (
    (parent === directory || parent === second) &&
    path === `${parent}/${name}` &&
    name.length > 3 &&
    name.endsWith(".md")
  );
}

function isCanonicalDestination(path: string): boolean {
  return path !== `${MIGRATIONS_DIR}/README.md` && isCanonicalRollbackPage(path);
}

function legacyRollbackAnchor(path: string): string | undefined {
  const match = new RegExp(`^${LEGACY_ROLLBACK_DIR}/([^/]+)\\.md$`).exec(path);
  return match?.[1];
}

/**
 * Resolve one canonical destination for every section in one carry before any side is normalized.
 * A canonical pointer or a matching canonical page heading is authority; independent authorities
 * that choose different paths are refused instead of letting a fallback discard either side.
 */
export function resolveCanonicalDestinations(
  snapshots: readonly RollbackSnapshot[]
): Map<string, string> {
  const anchors = new Set<string>();
  const knownMigrations = new Set<string>();
  const linkedMigrations = new Map<string, string>();
  const authorities = new Map<string, { path: string; source: string; page: boolean }>();
  const addAuthority = (anchor: string, path: string, source: string, page: boolean) => {
    if (!isCanonicalDestination(path)) {
      throw new Error(`${GUIDE}: ${source} names ${path} as #${anchor}'s canonical destination`);
    }
    const before = authorities.get(anchor);
    if (before === undefined || before.path === path) {
      authorities.set(anchor, { path, source, page });
      return;
    }
    if (before.page && page) {
      throw new Error(`${GUIDE}: two pages, ${before.path} and ${path}, name #${anchor}`);
    }
    throw new Error(
      `${GUIDE}: canonical destinations for #${anchor} disagree: ${before.path} (${before.source}) and ${path} (${source})`
    );
  };
  for (const snapshot of snapshots) {
    const lines = snapshot.guide.split("\n");
    const inFence = fenced(lines);
    const sections = rollbackSections(lines, inFence, snapshot.includeLegacy);
    const source = snapshot.source ?? "a carry input";
    for (const section of sections) {
      anchors.add(section.anchor);
      if (section.pointer !== undefined) {
        addAuthority(section.anchor, section.pointer, `${source}'s guide`, false);
      }
    }
    for (const migration of snapshot.guide.match(/\b\d{14}_[A-Za-z0-9_]+/g) ?? []) {
      knownMigrations.add(migration);
    }
    for (const [anchor, migration] of inlineProcedureOwners(
      lines,
      inFence,
      snapshot.includeLegacy
    )) {
      const before = linkedMigrations.get(anchor);
      if (before === undefined || migration < before) linkedMigrations.set(anchor, migration);
    }
    for (const path of snapshot.pages.keys()) {
      const migration = migrationAt(path);
      if (migration !== undefined) knownMigrations.add(migration);
      const anchor = legacyRollbackAnchor(path);
      if (anchor !== undefined) anchors.add(anchor);
    }
  }
  for (const snapshot of snapshots) {
    const source = snapshot.source ?? "a carry input";
    for (const [path, text] of snapshot.pages) {
      if (text === undefined || !isCanonicalRollbackPage(path)) continue;
      for (const anchor of pageProcedures(text).keys()) {
        if (anchors.has(anchor)) addAuthority(anchor, path, `${source}'s ${path}`, true);
      }
    }
  }
  return new Map(
    [...anchors].map((anchor) => [
      anchor,
      authorities.get(anchor)?.path ??
        fallbackSectionPath(anchor, knownMigrations, linkedMigrations),
    ])
  );
}

/** Resolve the destinations for one normal split or carry-side normalization. */
function sectionDestinations(
  guide: string,
  pages: ReadonlyMap<string, string | undefined> = new Map(),
  includeLegacy: boolean = false,
  source: string = "the working tree"
): Map<string, string> {
  return resolveCanonicalDestinations([{ guide, pages, includeLegacy, source }]);
}

/** The canonical path for one legacy page, using the section destinations already resolved. */
function canonicalLegacyPath(
  path: string,
  destinations: ReadonlyMap<string, string>
): { path: string; anchor?: string } | undefined {
  const directory = path.replace(/\/$/, "");
  if (directory === LEGACY_MIGRATIONS_DIR || directory === LEGACY_ROLLBACK_DIR) {
    return { path: `${MIGRATIONS_DIR}/README.md` };
  }
  if (path.startsWith(`${LEGACY_MIGRATIONS_DIR}/`)) {
    return { path: `${MIGRATIONS_DIR}/${posix.basename(path)}` };
  }
  const anchor = legacyRollbackAnchor(path);
  if (anchor !== undefined) {
    const destination = destinations.get(anchor);
    if (destination === undefined) {
      throw new Error(`${GUIDE}: no destination for legacy rollback page ${path}`);
    }
    return { path: destination, anchor };
  }
  return undefined;
}

/** Normalize the old split only while reading a carry input. */
function normalizeLegacyGuide(guide: string, destinations: ReadonlyMap<string, string>): string {
  const lines = guide.split("\n").map((line) => {
    const legacy = LEGACY_POINTER.exec(line);
    if (legacy) {
      const anchor = legacy[1];
      if (anchor === undefined) {
        throw new Error(`${GUIDE}: legacy rollback pointer names no anchor`);
      }
      const destination = destinations.get(anchor);
      if (destination === undefined) {
        throw new Error(`${GUIDE}: no destination for legacy rollback pointer #${anchor}`);
      }
      return stubOf(anchor, destination);
    }
    if (line === LEGACY_LIST_POINTER) return LIST_POINTER;
    if (line === LEGACY_LEDGER_POINTER) return LEDGER_POINTER;
    return line;
  });
  return relinked(lines.join("\n"), GUIDE, destinations, GUIDE, destinations);
}

/**
 * Rewrite links from the file at `from` for the file at `to`. Resolve relative paths from `from`'s
 * directory. Links to moved guide sections and former split pages name their canonical pages.
 * Other links keep their spelling when `from === to`. Leave links in fenced blocks and code spans
 * unchanged.
 */
function relinked(
  text: string,
  to: string,
  moved: ReadonlyMap<string, string>,
  from: string = GUIDE,
  legacyDestinations?: ReadonlyMap<string, string>
): string {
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
    let file = path === "" ? from : posix.normalize(posix.join(posix.dirname(from), path));
    const legacy = legacyDestinations && canonicalLegacyPath(file, legacyDestinations);
    if (legacy !== undefined) {
      if (
        file.replace(/\/$/, "") === LEGACY_MIGRATIONS_DIR ||
        file.replace(/\/$/, "") === LEGACY_ROLLBACK_DIR
      ) {
        return posix.relative(fromDir, legacy.path);
      }
      file = legacy.path;
      anchor ||= legacy.anchor ?? "";
    }
    const destination = file === GUIDE && anchor !== "" ? moved.get(anchor) : undefined;
    if (destination !== undefined) {
      if (to === destination) return `#${anchor}`;
      return `${posix.relative(fromDir, destination)}#${anchor}`;
    }
    // If the page and the link target both stayed put, keep the author's link spelling.
    if (from === to && legacy === undefined) return target;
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

/**
 * The guide split, `stubbed` naming the sections whose headings it keeps. A line of a ways-back
 * line's or a list entry's form outside the ledger and the list is refused.
 */
export function splitGuide(
  guide: string,
  stubbed: ReadonlySet<string> = STUBBED,
  pages: ReadonlyMap<string, string | undefined> = new Map()
): Layout {
  const destinations = sectionDestinations(guide, pages);
  const { layout, strays } = splitGuideWithDestinations(guide, stubbed, destinations);
  if (strays.length > 0) throw new Error(`${GUIDE}: ${strayRefusal(strays)}`);
  relinkCanonicalPages(layout, pages, destinations);
  return layout;
}

/** Preserve and relink the canonical pages a normal split read before it writes the layout. */
function relinkCanonicalPages(
  layout: Layout,
  pages: ReadonlyMap<string, string | undefined>,
  destinations: ReadonlyMap<string, string>
): void {
  for (const [path, text] of pages) {
    if (text === undefined) continue;
    if (!isCanonicalRollbackPage(path)) {
      throw new Error(`${GUIDE}: normal split reads no non-canonical rollback page ${path}`);
    }
    const normalized = relinked(text, path, destinations, path, destinations);
    const generated = layout.files.get(path);
    if (generated !== undefined && generated !== normalized) {
      layout.conflicts ??= new Set();
      layout.conflicts.add(path);
    } else if (normalized !== text) {
      layout.files.set(path, normalized);
    }
  }
}

/** Why each of `strays` is refused, and the ways out, after the file it stands in. */
export function strayRefusal(strays: readonly string[]): string {
  return (
    "each of these lines reads as a ways-back line or an entry of the list of migrations, and stands " +
    `outside the ledger (the lines after "${LEDGER_AFTER}" in its paragraph) and the list (the lines ` +
    `between its pointer and "${LIST_END}…"):\n${strays.map((line) => `  ${line}\n`).join("")}` +
    `Write each in its migration's file in ${MIGRATIONS_DIR}/, or in the ledger or the list, which ` +
    "this command moves into that file, or, if it is not a ways-back line, reword its opening"
  );
}

/**
 * The guide split as splitGuide splits it, and each line of a ways-back line's or a list entry's
 * form that stands outside the ledger and the list, which this leaves in the guide where it stands:
 * the split of a guide no author edits, the merge base of a carry or the side it merges in.
 */
export function splitGuideLeavingStrays(
  guide: string,
  stubbed: ReadonlySet<string> = STUBBED,
  pages: ReadonlyMap<string, string | undefined> = new Map()
): { layout: Layout; strays: string[] } {
  return splitGuideWithDestinations(guide, stubbed, sectionDestinations(guide, pages));
}

function splitGuideWithDestinations(
  guide: string,
  stubbed: ReadonlySet<string>,
  destinations: ReadonlyMap<string, string>,
  carry = false
): { layout: Layout; strays: string[] } {
  const lines = guide.split("\n");
  const inFence = fenced(lines);
  const files = new Map<string, string>();
  const { kept, keptFence, movedSections } = liftRollbackSections(
    lines,
    inFence,
    stubbed,
    destinations
  );
  const procedures = writeMovedSections(movedSections, destinations, files);
  const { out, strays } = moveLedgerAndList(kept, keptFence, destinations, files);
  separateSharedMigrationEntries(files);
  for (const [path, procedure] of procedures) {
    const entry = files.get(path);
    if (entry === undefined && !carry) {
      throw new Error(
        `${GUIDE}: cannot move this rollback section to ${path} without its migration entry in the guide. ` +
          "Move the section to that migration page by hand, keeping its entry."
      );
    }
    files.set(path, appendProcedure(entry, procedure));
  }
  return { layout: { guide: relinked(out.join("\n"), GUIDE, destinations), files }, strays };
}

/** Lift procedure sections from the guide while retaining each historical heading and pointer. */
function liftRollbackSections(
  lines: string[],
  inFence: boolean[],
  stubbed: ReadonlySet<string>,
  destinations: ReadonlyMap<string, string>
): { kept: string[]; keptFence: boolean[]; movedSections: RollbackSection[] } {
  const sections = new Map(
    rollbackSections(lines, inFence).map((section) => [section.start, section])
  );
  const kept: string[] = [];
  const keptFence: boolean[] = [];
  const movedSections: RollbackSection[] = [];
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const fence = inFence[i];
    if (line === undefined || fence === undefined) continue;
    const section = sections.get(i);
    if (section === undefined) {
      kept.push(line);
      keptFence.push(fence);
      continue;
    }
    const path = destinations.get(section.anchor);
    if (path === undefined) throw new Error(`${GUIDE}: no destination for #${section.anchor}`);
    const text = section.body.filter((line) => line.trim() !== "");
    if (text.length === 1 && text[0] === stubOf(section.anchor, path)) {
      for (let k = i; k < section.end; k++) {
        const line = lines[k];
        const fence = inFence[k];
        if (line === undefined || fence === undefined) continue;
        kept.push(line);
        keptFence.push(fence);
      }
    } else {
      movedSections.push(section);
      const after = lines.slice(section.last, section.end);
      const rest = stubbed.has(section.heading)
        ? [line, "", stubOf(section.anchor, path), ...after]
        : after.filter((line) => line.trim() !== "");
      kept.push(...rest);
      keptFence.push(...rest.map(() => false));
    }
    i = section.end - 1;
  }
  return { kept, keptFence, movedSections };
}

function appendProcedure(text: string | undefined, procedure: string): string {
  return text === undefined ? procedure : `${text.trimEnd()}\n\n${procedure}`;
}

/** Write the lifted procedure text and collect procedures that belong after a migration entry. */
function writeMovedSections(
  sections: readonly RollbackSection[],
  destinations: ReadonlyMap<string, string>,
  files: Map<string, string>
): Map<string, string> {
  const procedures = new Map<string, string>();
  for (const section of sections) {
    const path = destinations.get(section.anchor);
    if (path === undefined) throw new Error(`${GUIDE}: no destination for #${section.anchor}`);
    const bodyFence = fenced(section.body);
    const shifted = section.body.map((line, i) => {
      const level = HEADING.exec(line)?.[1]?.length;
      return level !== undefined && level > 4 && bodyFence[i] !== true ? line.slice(3) : line;
    });
    while (shifted.length > 0) {
      const first = shifted[0];
      if (first === undefined || first.trim() !== "") break;
      shifted.shift();
    }
    const procedure = `${relinked([`# ${section.heading}`, "", ...shifted].join("\n"), path, destinations)}\n`;
    const output = posix.dirname(path) === MIGRATIONS_DIR ? procedures : files;
    output.set(path, appendProcedure(output.get(path), procedure));
  }
  return procedures;
}

/** The refusal region spans the ledger's and list's prose paragraphs, then ends at a heading
 * of level three or higher, or a bold procedure title after the list. */
function refusalRegion(
  kept: readonly string[],
  keptFence: readonly boolean[],
  ledgerAt: number,
  listAt: number,
  listEnd: number
): readonly [number, number] {
  const anchors = [ledgerAt, listAt].filter((at) => at >= 0);
  const anchorAt = anchors.length > 0 ? Math.min(...anchors) : -1;
  let start = anchorAt < 0 ? kept.length : anchorAt;
  while (start > 0 && start < kept.length) {
    const previous = kept[start - 1];
    if (previous === undefined || blankOrFenced(previous, keptFence[start - 1] === true)) break;
    start--;
  }
  let end = kept.length;
  for (let i = anchorAt + 1; anchorAt >= 0 && i < kept.length; i++) {
    const line = kept[i];
    if (line === undefined) continue;
    if (keptFence[i] === true) continue;
    const level = HEADING.exec(line)?.[1]?.length;
    if (
      (level !== undefined && level <= 3) ||
      (listEnd >= 0 && i > listEnd && BOLD_PROCEDURE_TITLE.test(line))
    ) {
      end = i;
      break;
    }
  }
  return [start, end];
}

/** Move the ledger and list entries from their two spans.
 * Continuations stay with an entry until the next entry, the pointer, or the end of its span.
 * Keep the ledger pointer immediately after its marker and the list pointer before the identifier.
 */
function moveLedgerAndList(
  kept: readonly string[],
  keptFence: readonly boolean[],
  destinations: ReadonlyMap<string, string>,
  files: Map<string, string>
): { out: string[]; strays: string[] } {
  const ledgerAt = kept.findIndex((line, i) => !keptFence[i] && line === LEDGER_AFTER);
  const listAt = kept.findIndex(
    (line, i) => !keptFence[i] && (line === LIST_OPENING || line === LIST_POINTER)
  );
  let ledgerEnd = ledgerAt;
  while (ledgerEnd >= 0 && ledgerEnd + 1 < kept.length) {
    const line = kept[ledgerEnd + 1];
    if (line === undefined || blankOrFenced(line, keptFence[ledgerEnd + 1] === true)) break;
    ledgerEnd++;
  }
  const listEnd =
    listAt < 0
      ? -1
      : kept.findIndex((line, i) => i > listAt && !keptFence[i] && line.startsWith(LIST_END));
  if (listAt >= 0 && listEnd < 0) {
    throw new Error(`${GUIDE}: the list after "${LIST_OPENING}" has no line opening "${LIST_END}"`);
  }
  const [regionStart, regionEnd] = refusalRegion(kept, keptFence, ledgerAt, listAt, listEnd);
  const out: string[] = [];
  const strays: string[] = [];
  const entries = new Map<string, string[]>();
  const ledger: Array<[string, string[]]> = [];
  let item: string[] | null = null;
  let pointerAt = -1;
  let ledgerSeen = false;
  for (const [i, line] of kept.entries()) {
    const fenced = keptFence[i] === true;
    const inLedger = ledgerAt >= 0 && i > ledgerAt && i <= ledgerEnd;
    const inList = listAt >= 0 && i > listAt && i < listEnd;
    if (fenced || !(inLedger || inList)) item = null;
    if (fenced) {
      out.push(line);
      continue;
    }
    if (i === ledgerAt) {
      out.push(line);
      pointerAt = out.length;
      continue;
    }
    if (i === listAt) {
      out.push(LIST_POINTER);
      continue;
    }
    if (inList && line === TRANSITION_POINTER) {
      item = null;
      continue;
    }
    if (inLedger && line === LEDGER_POINTER) {
      ledgerSeen = true;
      item = null;
      continue;
    }
    const name = MIGRATION_ENTRY.exec(line)?.[0];
    const waysBack = LEDGER_ENTRY.test(line);
    if ((inLedger || inList) && name) {
      const target = entries.get(name) ?? [];
      entries.set(name, target);
      target.push(line);
      item = target;
      continue;
    }
    const rollbackPast = inLedger && LEDGER_PAST.test(line);
    if (rollbackPast && !MIGRATION_NAME.test(line)) {
      item = null;
      out.push(line);
      continue;
    }
    if (inLedger && (waysBack || rollbackPast)) {
      const named =
        LEDGER_MIGRATION.find(([opening]) => line.startsWith(opening))?.[1] ??
        MIGRATION_NAME.exec(line)?.[0];
      if (!named)
        throw new Error(`${GUIDE}: a line of the later ways back names no migration: ${line}`);
      const text = [line];
      ledger.push([named, text]);
      ledgerSeen = true;
      item = text;
      continue;
    }
    if (item) {
      item.push(line);
      continue;
    }
    if (inList) {
      if (line.trim() === "") continue;
      throw new Error(
        `${GUIDE}: the list of the migrations above the phase entry opens on a line naming no migration: ${line}`
      );
    }
    if (i >= regionStart && i < regionEnd && (name || waysBack || OTHER_WAYS_BACK.test(line))) {
      strays.push(line);
    }
    out.push(line);
  }
  if (ledgerSeen) out.splice(pointerAt, 0, LEDGER_POINTER);
  const ledgerOf = new Map<string, string[]>();
  for (const [name, text] of ledger) ledgerOf.set(name, [...(ledgerOf.get(name) ?? []), ...text]);
  for (const name of new Set([...entries.keys(), ...ledgerOf.keys()])) {
    const path = `${MIGRATIONS_DIR}/${name}.md`;
    const parts = [entries.get(name), ledgerOf.get(name)].filter((part) => part !== undefined);
    files.set(
      path,
      `${relinked(parts.map((part) => part.join("\n")).join("\n\n"), path, destinations)}\n`
    );
  }
  return { out, strays };
}

/** Give each subject its own file without copying the shared rollback instructions. */
function separateSharedMigrationEntries(files: Map<string, string>): void {
  const shared = /^(\d{14}_[A-Za-z0-9_]+)((?: and \d{14}_[A-Za-z0-9_]+)+):/;
  for (const [path, text] of files) {
    if (posix.dirname(path) !== MIGRATIONS_DIR) continue;
    const match = shared.exec(text);
    if (!match) continue;
    const primary = match[1];
    const rest = match[2];
    if (primary === undefined || rest === undefined) continue;
    const links = rest.replace(/\d{14}_[A-Za-z0-9_]+/g, (name) => {
      const destination = `${MIGRATIONS_DIR}/${name}.md`;
      if (files.has(destination)) {
        throw new Error(`${path} describes ${name}, which has another entry at ${destination}`);
      }
      files.set(destination, `${name}: see the [shared rollback entry](${primary}.md).\n`);
      return `[${name}](${name}.md)`;
    });
    files.set(path, `${primary}${links}:${text.slice(match[0].length)}`);
  }
}

/** Read the top-level procedures already on a canonical page, excluding headings in code. */
function pageProcedures(text: string): Map<string, string> {
  const lines = text.split("\n");
  const inFence = fenced(lines);
  const sections = new Map<string, string>();
  let start = -1;
  let anchor = "";
  for (let i = 0; i <= lines.length; i++) {
    const line = lines[i];
    const heading =
      i === lines.length || line === undefined || inFence[i] === true
        ? null
        : /^# (.+)$/.exec(line);
    if (i < lines.length && !heading) continue;
    if (start >= 0) sections.set(anchor, lines.slice(start, i).join("\n").trimEnd());
    if (heading) {
      const title = heading[1];
      if (title === undefined) continue;
      start = i;
      anchor = anchorOf(title);
    }
  }
  return sections;
}

/** Convert one read-only snapshot into the same layout used for all three sides of the carry. */
export function normalizeRollbackLayout(
  guide: string,
  pages: ReadonlyMap<string, string | undefined>,
  rev: string,
  atCommit: boolean,
  edited: boolean,
  destinations: ReadonlyMap<string, string> = sectionDestinations(guide, pages, true, rev)
): Layout {
  const normalizedGuide = normalizeLegacyGuide(guide, destinations);
  let layout: Layout;
  try {
    const split = splitGuideWithDestinations(normalizedGuide, STUBBED, destinations, true);
    if (edited && split.strays.length > 0) {
      throw new Error(`${GUIDE}: ${strayRefusal(split.strays)}`);
    }
    layout = split.layout;
  } catch (error) {
    throw new Error(`${rev}: ${error instanceof Error ? error.message : error}`);
  }
  const files = new Map<string, string>();
  const sources = new Map<string, string>();
  const removed = new Set<string>();
  const procedures: Array<{ path: string; anchor: string; text: string; source: string }> = [];
  const put = (path: string, text: string, source: string) => {
    const before = files.get(path);
    if (before === undefined) {
      files.set(path, text);
      sources.set(path, source);
    } else if (before !== text) {
      throw new Error(
        `${rev} maps ${sources.get(path)} and ${source} to ${path} with different text`
      );
    }
  };
  for (const [path, text] of pages) {
    if (text === undefined) continue;
    const legacy = canonicalLegacyPath(path, destinations);
    const destination = legacy?.path ?? path;
    if (legacy === undefined && !isCanonicalRollbackPage(path)) {
      throw new Error(`${rev} has a carry page outside the canonical rollback layout: ${path}`);
    }
    if (!isCanonicalRollbackPage(destination)) {
      throw new Error(`${rev} maps ${path} outside the canonical rollback layout: ${destination}`);
    }
    if (legacy !== undefined) removed.add(path);
    const normalized = relinked(text, destination, destinations, path, destinations);
    if (legacy?.anchor !== undefined) {
      procedures.push({ path: destination, anchor: legacy.anchor, text: normalized, source: path });
    } else {
      put(destination, normalized, path);
    }
  }
  separateSharedMigrationEntries(files);
  const order = new Map([...destinations.keys()].map((anchor, i) => [anchor, i]));
  procedures.sort((a, b) => (order.get(a.anchor) ?? 0) - (order.get(b.anchor) ?? 0));
  for (const { path, anchor, text, source } of procedures) {
    const installed = files.get(path);
    const migration = posix.dirname(path) === MIGRATIONS_DIR;
    if (installed === undefined) {
      put(path, text, source);
      continue;
    }
    const existing = pageProcedures(installed);
    const same = existing.get(anchor);
    if (same === text.trimEnd()) continue;
    if (
      same !== undefined ||
      (!migration && ![...existing.keys()].some((other) => destinations.get(other) === path))
    ) {
      throw new Error(
        `${rev} maps ${sources.get(path)} and ${source} to ${path} with different text`
      );
    }
    if (
      migration &&
      !MIGRATION_ENTRY.test(installed) &&
      legacyRollbackAnchor(sources.get(path) ?? "") === undefined
    ) {
      throw new Error(`${rev}'s ${path} has no migration entry before its rollback section`);
    }
    files.set(path, appendProcedure(installed, text));
  }
  for (const path of layout.files.keys()) {
    if (!isCanonicalRollbackPage(path)) {
      throw new Error(`${rev} generates a page outside the canonical rollback layout: ${path}`);
    }
  }
  const clashes: string[] = [];
  for (const [path, text] of layout.files) {
    const installed = files.get(path);
    if (installed === undefined || installed === text) continue;
    if (
      posix.dirname(path) !== MIGRATIONS_DIR ||
      MIGRATION_ENTRY.exec(installed)?.[0] !== posix.basename(path, ".md") ||
      !(LEDGER_ENTRY.test(text) || LEDGER_PAST.test(text))
    ) {
      clashes.push(path);
      continue;
    }
    // A branch can retain the inline ledger after moving the migration entry to its own page.
    const lines = installed.split("\n");
    const inFence = fenced(lines);
    const heading = lines.findIndex((line, i) => !inFence[i] && HEADING.test(line));
    const entry = (heading === -1 ? installed : lines.slice(0, heading).join("\n")).trimEnd();
    const addition = text.trimEnd();
    const withLedger = `\n${entry}\n`.includes(`\n${addition}\n`)
      ? entry
      : `${entry}\n\n${addition}`;
    const procedure = heading === -1 ? "" : `\n\n${lines.slice(heading).join("\n").trimEnd()}`;
    layout.files.set(path, `${withLedger}${procedure}\n`);
  }
  if (clashes.length > 0) {
    const advice = atCommit
      ? "move the guide's text into each file by hand in the working tree and commit, without " +
        "running --carry again: at this merge commit it refuses the same way"
      : "move the guide's text into each file by hand: where that side is this branch, abort the " +
        "merge (git merge --abort), move the text and commit, then merge again and run --carry; " +
        "else move it by hand in the working tree and commit the merge";
    throw new Error(
      `${rev}'s ${GUIDE} holds the text of ${clashes.join(", ")}, which ${rev} also holds with other ` +
        `text: ${advice}`
    );
  }
  for (const [path, text] of layout.files) files.set(path, text);
  return { guide: layout.guide, files, removed };
}

/**
 * An old split can omit a preserved heading after moving its legacy page. Compare that base stub
 * as an addition from the canonical side, not a deletion from the normalized legacy side.
 */
export function guideBaseForCarry(base: Layout, ours: Layout, theirs: Layout): string {
  const lines = base.guide.split("\n");
  const inFence = fenced(lines);
  const out: string[] = [];
  const prefix = "This section is a file of its own: ";
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    if (line === undefined) continue;
    const heading = inFence[i] === true ? null : ROLLBACK_HEADING.exec(line);
    if (heading && lines[i + 1] === "" && lines[i + 2]?.startsWith(prefix)) {
      const title = `${heading[1]}${heading[2]}`;
      const legacy = `${LEGACY_ROLLBACK_DIR}/${anchorOf(title)}.md`;
      const oursKeeps = ours.guide.includes(`${line}\n`);
      const theirsKeeps = theirs.guide.includes(`${line}\n`);
      const oursDropped = ours.removed?.has(legacy) && !oursKeeps;
      const theirsDropped = theirs.removed?.has(legacy) && !theirsKeeps;
      if (STUBBED.has(title) && ((oursDropped && theirsKeeps) || (theirsDropped && oursKeeps))) {
        i += lines[i + 3] === "" ? 3 : 2;
        continue;
      }
    }
    out.push(line);
  }
  return out.join("\n");
}
