// Converts the Kubernetes rollback guide to its canonical layout.
//
// Each migration entry above the phase entry becomes
// docs/rollbacks/<migration>.md. A rollback procedure goes after its owning migration's entry,
// or in docs/rollbacks/sections/<heading-anchor>.md when no above-phase daemon migration owns it.
// The guide retains each heading and a link to that destination.
//
// `--carry` normalizes the inline guide, the temporary docs/kubernetes/{migrations,rollback}/
// split, and the canonical layout at each side of a three-way merge before it merges them. It
// refuses different content for one canonical destination and removes the temporary split paths
// from a clean carry.
import { spawnSync } from "node:child_process";
import { mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join, posix, resolve } from "node:path";
import { parseArgs } from "node:util";

/** The guide, from the repository's root. */
export const GUIDE = "docs/kubernetes.md";
const GUIDE_DIR = "docs";
const ROLLBACK_DIR = "docs/rollbacks/sections";
const MIGRATIONS_DIR = "docs/rollbacks";
const LEGACY_ROLLBACK_DIR = "docs/kubernetes/rollback";
const LEGACY_MIGRATIONS_DIR = "docs/kubernetes/migrations";

/** The guide after the split, and each file the split writes, by its path from the root. */
export interface Layout {
  guide: string;
  files: Map<string, string>;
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

/** The first above-phase daemon migration of each release whose procedure has a migration home. */
const SECTION_MIGRATION: Record<string, string> = {
  "rolling-back-the-release-whose-look-report-gives-its-look-id":
    "20261127171352_production_check_look_id",
  "rolling-back-the-release-that-keeps-the-commit-a-reviewer-last-read":
    "20261116234034_phase_reviewed_head",
  "rolling-back-the-release-that-removes-the-project-merge-holds":
    "20261129041016_drop_merge_holds",
  "rolling-back-the-release-whose-controller-acts-on-agents-and-whose-daemon-tells-a-held-role-of-a-merge-hold":
    "20261115060739_claim_suspended_by_controller",
  "rolling-back-the-release-that-merges-a-conflicting-head-forward-in-its-phase":
    "20261119003157_conflict_reads_and_merge_forward",
  "rolling-back-the-release-that-gives-up-on-intake-messages": "20261120144241_intake_failures",
  "rolling-back-the-release-that-publishes-each-issues-role-sessions-to-dispatch":
    "20261116165926_role_holders_publish",
  "rolling-out-and-rolling-back-the-release-that-publishes-the-daemons-state-events":
    "20261126163320_state_events",
  "rolling-back-the-release-that-releases-a-left-sessions-claim": "20261127193428_claim_left",
  "rolling-back-below-the-release-whose-owner-does-a-step": "20261128211638_step_owner_told",
  "rolling-back-the-release-that-records-each-step":
    "20261117000528_outbox_kinds_with_the_step_record",
  "rolling-back-the-release-that-rates-each-plan":
    "20261117023932_outbox_kinds_with_the_plan_record",
  "rolling-back-the-release-whose-owners-plan-picks-the-steps": "20261117034837_issue_plans",
  "rolling-back-the-release-that-counts-each-steps-models": "20261125171320_launch_model_totals",
  "rolling-back-the-release-that-holds-a-parents-start-while-a-child-of-it-is-open":
    "20261114064234_design_gate_basis",
  "rolling-back-idle-release": "20261120210000_issue_release_committed",
  "rolling-back-the-release-that-keeps-no-saved-workspace":
    "20261123050533_idle_release_keeps_no_workspace",
  "rolling-back-the-release-whose-experiment-sets-how-each-issue-is-done":
    "20261123165139_experiment_assignment_plan",
  "rolling-back-the-release-that-adds-the-request-kind-the-merge-read-kind-and-the-never-merged-column":
    "20261201223438_merged_new_work",
  "rolling-back-the-release-that-closes-an-issue-when-its-checks-pass":
    "20261201223437_done_by_checks",
  "rolling-back-the-release-whose-deployment-defines-roles": "20261130141605_deployment_roles",
  "rolling-back-the-release-that-lets-the-owning-architects-status-stand":
    "20261120012547_set_back_observed_seq",
  "rolling-back-the-release-that-tells-a-holder-of-an-approved-new-version":
    "20261119203047_design_news",
  "rolling-back-the-release-that-fences-each-value-of-the-copy-of-dispatchs-issues":
    "20261120055717_dispatch_issue_value_sequences",
  "rolling-back-the-release-that-runs-a-closed-issues-retro-after-its-close":
    "20261126164240_run_retros",
  "rolling-back-the-release-whose-design-gate-follows-dispatchs-approval-verdict":
    "20261127204213_design_gate_verdict",
  "rolling-back-the-project-pause": "20261115194357_project_pause",
  "rolling-back-the-release-that-tells-the-merger-of-a-merge-queue-removal":
    "20261114031356_merge_queue_removal",
  "rolling-back-the-release-whose-update-round-ends-at-its-bound":
    "20261113110610_drop_claim_update_answer_marks",
  "rolling-back-the-release-that-reads-every-head-of-a-held-pod":
    "20261129151407_pod_replacement_pause_hold",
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

/** The canonical page that holds the section named by `anchor`. */
function sectionPath(anchor: string, knownMigrations?: ReadonlySet<string>): string {
  const migration = SECTION_MIGRATION[anchor];
  return migration === undefined ||
    (knownMigrations !== undefined && !knownMigrations.has(migration))
    ? `${ROLLBACK_DIR}/${anchor}.md`
    : `${MIGRATIONS_DIR}/${migration}.md`;
}

/** The line of the guide that stands for a moved section, under its heading. */
function stubOf(anchor: string, path: string = sectionPath(anchor)): string {
  return `This section is a file of its own: [\`${path}\`](${posix.relative(GUIDE_DIR, path)}#${anchor}).`;
}

/** The line written by the temporary old split. */
function legacyStubOf(anchor: string): string {
  const path = `${LEGACY_ROLLBACK_DIR}/${anchor}.md`;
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
function relinked(
  text: string,
  to: string,
  moved: ReadonlyMap<string, string>,
  from: string = GUIDE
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
    const directory = file.replace(/\/$/, "");
    if (directory === LEGACY_MIGRATIONS_DIR || directory === LEGACY_ROLLBACK_DIR) {
      return posix.relative(fromDir, `${MIGRATIONS_DIR}/README.md`);
    }
    if (file.startsWith(`${LEGACY_ROLLBACK_DIR}/`)) {
      anchor ||= file.slice(LEGACY_ROLLBACK_DIR.length + 1, -3);
      file = sectionPath(anchor);
    } else if (file.startsWith(`${LEGACY_MIGRATIONS_DIR}/`)) {
      file = `${MIGRATIONS_DIR}/${posix.basename(file)}`;
    }
    const destination = file === GUIDE && anchor !== "" ? moved.get(anchor) : undefined;
    if (destination !== undefined) {
      if (to === destination) return `#${anchor}`;
      return `${posix.relative(fromDir, destination)}#${anchor}`;
    }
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
 * the split writes (see the header of this file). A line of a ways-back line's or a list entry's
 * form outside the ledger and the list (splitGuideLeavingStrays) is refused, every such line named
 * in the one refusal with its ways out: the split of the guide an author edits.
 */
export function splitGuide(
  guide: string,
  stubbed: ReadonlySet<string> = STUBBED,
  externalMigrations: ReadonlySet<string> = new Set()
): Layout {
  const { layout, strays } = splitGuideLeavingStrays(guide, stubbed, externalMigrations);
  if (strays.length > 0) throw new Error(`${GUIDE}: ${strayRefusal(strays)}`);
  return layout;
}

/** Why each of `strays` is refused, and the ways out, after the file it stands in. */
function strayRefusal(strays: readonly string[]): string {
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
function splitGuideLeavingStrays(
  guide: string,
  stubbed: ReadonlySet<string> = STUBBED,
  externalMigrations: ReadonlySet<string> = new Set()
): { layout: Layout; strays: string[] } {
  const lines = guide.split("\n");
  const inFence = fenced(lines);
  const files = new Map<string, string>();
  const procedures = new Map<string, string>();
  const sections: Section[] = [];
  const knownMigrations = new Set([
    ...(guide.match(/\b\d{14}_[A-Za-z0-9_]+/g) ?? []),
    ...externalMigrations,
  ]);
  // The canonical destination of each section the guide holds in a file.
  const moved = new Map<string, string>();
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
    const path = sectionPath(anchor, knownMigrations);
    moved.set(anchor, path);
    if (text.length === 1 && text[0] === stubOf(anchor, path)) {
      for (let k = i; k < end; k++) {
        kept.push(lines[k]);
        keptFence.push(inFence[k]);
      }
    } else if (text.length === 1 && text[0] === legacyStubOf(anchor)) {
      const rest = [lines[i], "", stubOf(anchor, path), ...lines.slice(last, end)];
      kept.push(...rest);
      keptFence.push(...rest.map(() => false));
    } else {
      sections.push({ heading, body });
      // A kept heading stands over its one line; the blank lines and anchors before the next
      // heading follow it. A section with no heading kept leaves only the anchors.
      const after = lines.slice(last, end);
      const rest = stubbed.has(heading)
        ? [lines[i], "", stubOf(anchor, path), ...after]
        : after.filter((line) => line.trim() !== "");
      kept.push(...rest);
      keptFence.push(...rest.map(() => false));
    }
    i = end - 1;
  }
  for (const { heading, body } of sections) {
    const anchor = anchorOf(heading);
    const path = moved.get(anchor);
    if (path === undefined) throw new Error(`${GUIDE}: no destination for #${anchor}`);
    const bodyFence = fenced(body);
    const shifted = body.map((line, k) => {
      const deeper = HEADING.exec(line);
      return deeper && deeper[1].length > 4 && !bodyFence[k] ? line.slice(3) : line;
    });
    while (shifted.length > 0 && shifted[0].trim() === "") shifted.shift();
    const procedure = `${relinked([`# ${heading}`, "", ...shifted].join("\n"), path, moved)}\n`;
    if (posix.dirname(path) === MIGRATIONS_DIR) {
      if (procedures.has(path)) throw new Error(`${GUIDE}: two rollback sections map to ${path}`);
      procedures.set(path, procedure);
    } else files.set(path, procedure);
  }
  // Pass 2: the migration list and the ledger of later ways back. Lines move from two spans: the
  // ledger, the lines of its paragraph after "The test runs no way back but the two blocks.", and
  // the list, the lines after its opening or its pointer up to the line "The `20261111225552` is the
  // identifier of …". In either span a line that opens on a migration's name, or in the ledger one
  // that reads as a ways-back line, moves to its migration's file with the lines after it up to the
  // next such line, a pointer or the span's end; so a line written into the split guide the old way
  // moves, on either side of the pointer. A line of either form, or the other ways-back form ("On a
  // store that #N's release migrated, …") standing on its own, anywhere else from the ledger's
  // paragraph to the end of its section (the next heading of level 3 or above) is refused, naming
  // it: it would stay in the guide unseen, or take the prose after it into a file. Each pointer
  // stays in the guide, once: the ledger's right after that sentence, where a ways-back line or the
  // pointer itself was met.
  const ledgerAt = kept.findIndex((line, i) => !keptFence[i] && line === LEDGER_AFTER);
  const listAt = kept.findIndex(
    (line, i) =>
      !keptFence[i] &&
      (line === LIST_OPENING || line === LIST_POINTER || line === LEGACY_LIST_POINTER)
  );
  const blank = (i: number) => kept[i].trim() === "" || keptFence[i];
  let ledgerEnd = ledgerAt;
  if (ledgerAt >= 0) while (ledgerEnd + 1 < kept.length && !blank(ledgerEnd + 1)) ledgerEnd++;
  const listEnd =
    listAt < 0
      ? -1
      : kept.findIndex((line, i) => i > listAt && !keptFence[i] && line.startsWith(LIST_END));
  if (listAt >= 0 && listEnd < 0) {
    throw new Error(`${GUIDE}: the list after "${LIST_OPENING}" has no line opening "${LIST_END}"`);
  }
  // The region the refusal reads: from the start of the paragraph of the ledger's sentence, or of
  // the list's opening where that comes first, to the end of their section.
  const anchors = [ledgerAt, listAt].filter((at) => at >= 0);
  const anchorAt = anchors.length > 0 ? Math.min(...anchors) : -1;
  let regionStart = anchorAt < 0 ? kept.length : anchorAt;
  while (regionStart > 0 && regionStart < kept.length && !blank(regionStart - 1)) regionStart--;
  let regionEnd = kept.length;
  for (let i = anchorAt + 1; anchorAt >= 0 && i < kept.length; i++) {
    const level = keptFence[i] ? undefined : HEADING.exec(kept[i])?.[1].length;
    if (
      (level !== undefined && level <= 3) ||
      (listEnd >= 0 && i > listEnd && /^\*\*.+\.\*\*$/.test(kept[i]))
    ) {
      regionEnd = i;
      break;
    }
  }
  const out: string[] = [];
  // Each line of a ways-back line's or a list entry's form outside the ledger and the list.
  const strays: string[] = [];
  const entries = new Map<string, string[]>();
  const ledger: Array<[string, string[]]> = [];
  let item: string[] | null = null;
  let pointerAt = -1;
  let ledgerSeen = false;
  for (let i = 0; i < kept.length; i++) {
    const line = kept[i];
    const inLedger = ledgerAt >= 0 && i > ledgerAt && i <= ledgerEnd;
    const inList = listAt >= 0 && i > listAt && i < listEnd;
    if (keptFence[i] || !(inLedger || inList)) item = null;
    if (keptFence[i]) {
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
    if (inLedger && (line === LEDGER_POINTER || line === LEGACY_LEDGER_POINTER)) {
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
      // This is an order between procedures, not an entry about one migration.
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
      `${relinked(parts.map((part) => part.join("\n")).join("\n\n"), path, moved)}\n`
    );
  }
  separateSharedMigrationEntries(files);
  for (const [path, procedure] of procedures) {
    const entry = files.get(path);
    if (entry === undefined) {
      throw new Error(`${GUIDE}: ${path} has a rollback section but no migration entry`);
    }
    files.set(path, `${entry.trimEnd()}\n\n${procedure}`);
  }
  return { layout: { guide: relinked(out.join("\n"), GUIDE, moved), files }, strays };
}

/** Give each subject its own file without copying the shared rollback instructions. */
function separateSharedMigrationEntries(files: Map<string, string>): void {
  const shared = /^(\d{14}_[A-Za-z0-9_]+)((?: and \d{14}_[A-Za-z0-9_]+)+):/;
  for (const [path, text] of files) {
    if (posix.dirname(path) !== MIGRATIONS_DIR) continue;
    const match = shared.exec(text);
    if (!match) continue;
    const [, primary, rest] = match;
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

/** `path` at `rev` in the repository at `root`, or undefined where `rev` holds no such file. */
function shown(root: string, rev: string, path: string): string | undefined {
  const result = spawnSync("git", ["-C", root, "show", `${rev}:${path}`], {
    encoding: "utf8",
    maxBuffer: 1 << 28,
  });
  return result.status === 0 ? result.stdout : undefined;
}

/** `ours` and `theirs` merged over `base` (git merge-file), an absent file as undefined, and
 * whether a conflict is left in it; `labels` name the two sides in a conflict's markers. */
function merged(
  labels: readonly [string, string],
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
      ["merge-file", "-p", "-L", labels[0], "-L", "the merge base", "-L", labels[1], ...files],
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
 * The canonical layout at `rev`: inline guide content, temporary split pages and canonical pages
 * become one set of canonical paths. Conflicting sources for one destination are refused.
 * `edited` identifies the branch side where stray migration-shaped guide lines are refused.
 */
function layoutAt(root: string, rev: string, atCommit: boolean, edited: boolean): Layout {
  const guide = shown(root, rev, GUIDE);
  if (guide === undefined) throw new Error(`${rev} holds no ${GUIDE}`);
  const listed = spawnSync(
    "git",
    ["-C", root, "ls-tree", "-r", "--name-only", rev, "--", "docs/kubernetes/", "docs/rollbacks/"],
    { encoding: "utf8" }
  );
  if (listed.status !== 0) throw new Error(`git ls-tree ${rev}: ${listed.stderr}`);
  const paths = listed.stdout.split("\n").filter(Boolean);
  const migrationAt = (path: string) => {
    const match = path.match(
      /^(?:docs\/kubernetes\/migrations|docs\/rollbacks)\/(\d{14}_[A-Za-z0-9_]+)\.md$/
    );
    return match?.[1];
  };
  const externalMigrations = new Set(
    paths.map(migrationAt).filter((migration): migration is string => migration !== undefined)
  );
  const moved = new Map<string, string>();
  for (const line of guide.split("\n")) {
    if (!ROLLBACK_HEADING.test(line)) continue;
    const anchor = anchorOf(line.slice(5).trim());
    moved.set(anchor, sectionPath(anchor, externalMigrations));
  }
  let layout: Layout;
  try {
    layout = edited
      ? splitGuide(guide, STUBBED, externalMigrations)
      : splitGuideLeavingStrays(guide, STUBBED, externalMigrations).layout;
  } catch (error) {
    throw new Error(`${rev}: ${error instanceof Error ? error.message : error}`);
  }
  const files = new Map<string, string>();
  const sources = new Map<string, string>();
  const removed = new Set<string>();
  const procedures: Array<[string, string]> = [];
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
  for (const path of paths) {
    const text = shown(root, rev, path);
    if (text === undefined) continue;
    if (path.startsWith(`${LEGACY_MIGRATIONS_DIR}/`)) {
      removed.add(path);
      const destination = `${MIGRATIONS_DIR}/${posix.basename(path)}`;
      put(destination, relinked(text, destination, moved, path), path);
      continue;
    }
    if (path.startsWith(`${LEGACY_ROLLBACK_DIR}/`)) {
      removed.add(path);
      const anchor = path.slice(LEGACY_ROLLBACK_DIR.length + 1, -3);
      const destination = sectionPath(anchor, externalMigrations);
      const procedure = relinked(text, destination, moved, path);
      if (posix.dirname(destination) === MIGRATIONS_DIR) procedures.push([destination, procedure]);
      else put(destination, procedure, path);
      continue;
    }
    put(path, relinked(text, path, moved, path), path);
  }
  separateSharedMigrationEntries(files);
  for (const [path, procedure] of procedures) {
    const entry = files.get(path);
    if (entry === undefined) {
      throw new Error(`${rev}'s ${path} has a rollback section but no migration entry`);
    }
    if (entry.includes(procedure.trimEnd())) continue;
    if (!MIGRATION_ENTRY.test(entry)) {
      throw new Error(`${rev}'s ${path} has no migration entry before its rollback section`);
    }
    files.set(path, `${entry.trimEnd()}\n\n${procedure}`);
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
    const heading = lines.findIndex((line, i) => !inFence[i] && line.startsWith("# "));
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
/** Whether `rev` names a commit in the repository at `root`. */
function exists(root: string, rev: string): boolean {
  return (
    spawnSync("git", ["-C", root, "rev-parse", "-q", "--verify", `${rev}^{commit}`]).status === 0
  );
}

/** An earlier split may have moved a procedure without retaining its guide heading. */
function guideBaseForCarry(base: Layout, ours: Layout, theirs: Layout): string {
  const lines = base.guide.split("\n");
  const inFence = fenced(lines);
  const out: string[] = [];
  const prefix = "This section is a file of its own: ";
  for (let i = 0; i < lines.length; i++) {
    const heading = inFence[i] ? null : ROLLBACK_HEADING.exec(lines[i]);
    if (heading && lines[i + 1] === "" && lines[i + 2]?.startsWith(prefix)) {
      const title = `${heading[1]}${heading[2]}`;
      const legacy = `${LEGACY_ROLLBACK_DIR}/${anchorOf(title)}.md`;
      const oursKeeps = ours.guide.includes(`${lines[i]}\n`);
      const theirsKeeps = theirs.guide.includes(`${lines[i]}\n`);
      if (
        (!oursKeeps && ours.removed?.has(legacy) && theirsKeeps) ||
        (!theirsKeeps && theirs.removed?.has(legacy) && oursKeeps)
      ) {
        // Compare the other side's retained stub as an addition, not a deletion on this side.
        i += lines[i + 3] === "" ? 3 : 2;
        continue;
      }
    }
    out.push(lines[i]);
  }
  return out.join("\n");
}

/** The carry over the split (see the header of this file), in the repository at `root`: over the
 * merge that is open, or else over the merge commit at HEAD. */
async function carry(root: string): Promise<boolean> {
  let sides: readonly [string, string] = ["HEAD", "MERGE_HEAD"];
  const atCommit = !exists(root, "MERGE_HEAD");
  if (atCommit) {
    if (!exists(root, "HEAD^2") || exists(root, "HEAD^3")) {
      throw new Error(
        "no merge is open and HEAD is no merge commit of two parents: --carry runs while a merge " +
          "of main is open, or at the merge commit it made"
      );
    }
    sides = ["HEAD^1", "HEAD^2"];
  }
  const found = spawnSync("git", ["-C", root, "merge-base", "--all", ...sides], {
    encoding: "utf8",
  });
  const bases = found.stdout.split("\n").filter(Boolean);
  if (found.status !== 0 || bases.length !== 1) {
    throw new Error(
      `${sides[0]} and ${sides[1]} have ${bases.length} merge bases (${bases.join(", ") || found.stderr.trim()}), ` +
        "and the carry merges over one: carry the guide by hand"
    );
  }
  if (atCommit) {
    // The carry merges the two parents again, so a merge commit's own edits, an edit amended into it
    // or a conflict resolved by hand, would be lost: where HEAD differs from git's own merge of its
    // parents in the guide or its files, it refuses, naming each file.
    const { tree } = mergeTree(root, sides);
    const differ = spawnSync(
      "git",
      [
        "-C",
        root,
        "diff",
        "--name-only",
        tree,
        "HEAD",
        "--",
        GUIDE,
        "docs/kubernetes/",
        "docs/rollbacks/",
      ],
      { encoding: "utf8" }
    );
    if (differ.status !== 0) throw new Error(`git diff ${tree} HEAD: ${differ.stderr.trim()}`);
    const own = differ.stdout.split("\n").filter(Boolean);
    if (own.length > 0) {
      throw new Error(
        `the merge commit HEAD holds edits of its own in ${own.join(", ")}: there it differs from ` +
          "git's own merge of its parents (git merge-tree --write-tree HEAD^1 HEAD^2), as an edit " +
          "amended into it or a conflict resolved by hand does, and the carry, which merges the two " +
          "parents again, would drop them. Nothing was written: move the guide's text into its files " +
          "by hand in the working tree and commit"
      );
    }
  }
  // Only the branch's side is the author's to edit: on the merge base and on the side merged in, a
  // line of a ways-back line's or a list entry's form outside the ledger and the list stays where it
  // stands, and what the merge leaves of it in the working tree is named below.
  const [base, ours, theirs] = [bases[0], ...sides].map((rev, i) =>
    layoutAt(root, rev, atCommit, i === 1)
  );
  const paths = new Set([
    GUIDE,
    ...base.files.keys(),
    ...ours.files.keys(),
    ...theirs.files.keys(),
    ...(base.removed ?? []),
    ...(ours.removed ?? []),
    ...(theirs.removed ?? []),
  ]);
  refuseLocalCarryEdits(root, paths, atCommit);
  let clean = true;
  const guideBase = guideBaseForCarry(base, ours, theirs);
  for (const path of paths) {
    const of = (layout: Layout) =>
      layout.removed?.has(path)
        ? undefined
        : path === GUIDE
          ? layout.guide
          : layout.files.get(path);
    const baseText = path === GUIDE ? guideBase : of(base);
    const oursText = of(ours);
    const theirsText = of(theirs);
    const { text, conflict } = merged(sides, baseText, oursText, theirsText);
    if (text === undefined) {
      await rm(join(root, path), { force: true });
      continue;
    }
    await mkdir(dirname(join(root, path)), { recursive: true });
    await writeFile(join(root, path), text);
    if (conflict) {
      stageConflict(root, path, [baseText, oursText, theirsText]);
      clean = false;
      const after =
        path === GUIDE
          ? "; once it is resolved, `bun test scripts/semantic-line-breaks.guides.test.ts` names any line " +
            "of a ways-back line's or a list entry's form left in it outside the ledger and the list"
          : "";
      process.stderr.write(
        `kubernetes-guide-entries.ts: ${path}: a conflict is left in it${after}\n`
      );
    } else if (path === GUIDE) {
      // The working tree is the author's to edit, so what the merge leaves there is named.
      const { strays } = splitGuideLeavingStrays(text);
      if (strays.length > 0) {
        clean = false;
        process.stderr.write(
          `kubernetes-guide-entries.ts: ${GUIDE}: the merge left lines in it that it would refuse: ` +
            `${strayRefusal(strays)}; then git add ${GUIDE}\n`
        );
      }
    }
  }
  return clean;
}

/** A normal commit must not take the old index entry while the carry leaves markers. */
function stageConflict(
  root: string,
  path: string,
  versions: readonly (string | undefined)[]
): void {
  let remove = "";
  const entries: string[] = [];
  for (const [index, text] of versions.entries()) {
    if (text === undefined) continue;
    const blob = spawnSync("git", ["-C", root, "hash-object", "-w", "--stdin"], {
      input: text,
      encoding: "utf8",
    });
    if (blob.status !== 0) throw new Error(`git hash-object ${path}: ${blob.stderr}`);
    const oid = blob.stdout.trim();
    if (remove === "") remove = `0 ${"0".repeat(oid.length)}\t${path}\0`;
    entries.push(`100644 ${oid} ${index + 1}\t${path}\0`);
  }
  const update = spawnSync("git", ["-C", root, "update-index", "-z", "--index-info"], {
    input: remove + entries.join(""),
    encoding: "utf8",
  });
  if (update.status !== 0) throw new Error(`git update-index ${path}: ${update.stderr}`);
}

/** Read Git's merge result tree, including the blobs it writes when there are conflicts. */
function mergeTree(root: string, sides: readonly [string, string]) {
  const result = spawnSync(
    "git",
    ["-C", root, "merge-tree", "--write-tree", "--no-messages", ...sides],
    { encoding: "utf8" }
  );
  const tree = result.stdout.split("\n")[0]?.trim() ?? "";
  if ((result.status !== 0 && result.status !== 1) || !/^[0-9a-f]{40,64}$/.test(tree)) {
    throw new Error(`git merge-tree --write-tree ${sides.join(" ")}: ${result.stderr.trim()}`);
  }
  return { tree, conflicted: result.status === 1 };
}

/** Compare local edits with Git's actual merge result, not either parent. */
function refuseLocalCarryEdits(root: string, paths: ReadonlySet<string>, atCommit: boolean): void {
  const pathspec = [...paths].map((path) => `:(literal)${path}`);
  const untracked = spawnSync(
    "git",
    ["-C", root, "ls-files", "--others", "-z", "--", ...pathspec],
    {
      encoding: "utf8",
    }
  );
  if (untracked.status !== 0) throw new Error(`git ls-files: ${untracked.stderr}`);
  const dirty = new Set(untracked.stdout.split("\0").filter(Boolean));
  let expected = "HEAD";
  if (!atCommit) {
    const auto = spawnSync("git", ["-C", root, "rev-parse", "--verify", "AUTO_MERGE^{tree}"], {
      encoding: "utf8",
    });
    if (auto.status === 0) {
      expected = auto.stdout.trim();
    } else {
      const { tree, conflicted } = mergeTree(root, ["HEAD", "MERGE_HEAD"]);
      if (conflicted) {
        throw new Error(
          "Git did not save its conflict tree in AUTO_MERGE; resolve the guide by hand"
        );
      }
      expected = tree;
    }
  }
  const diff = ["diff", "--no-ext-diff", "--no-renames", "--name-only", "-z"];
  for (const flags of [[], ["--cached", "--diff-filter=ACDMRT"]]) {
    const result = spawnSync("git", ["-C", root, ...diff, ...flags, expected, "--", ...pathspec], {
      encoding: "utf8",
    });
    if (result.status !== 0) throw new Error(`git diff ${expected}: ${result.stderr}`);
    for (const path of result.stdout.split("\0").filter(Boolean)) dirty.add(path);
  }
  if (dirty.size > 0) {
    throw new Error(
      `the working tree already holds local edits in ${[...dirty].join(", ")}: ` +
        "save those edits before running --carry; nothing was written"
    );
  }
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
        "text, so nothing was written. Where a merge of main left this file's old sections in it, as a " +
        "merge that did not stop can, run --carry: at the merge commit it made, or while the merge is " +
        "open; else move the text into each file by hand"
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
