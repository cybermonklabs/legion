// The two runs of the command: a write, which runs every step into the tree and then writes the
// stamp of what it read, and a check, which runs them into a scratch directory and reports every
// problem it finds.
import { createHash } from "node:crypto";
import { existsSync, mkdtempSync, readFileSync, realpathSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import {
  isFile,
  loadRegister,
  PRODUCTION_REGISTER,
  REGISTER_DIR,
  type RegisterDirs,
  type Step,
} from "../../packages/contracts/scripts/contracts-register";
import {
  type Listing,
  listingLines,
  publishStamp,
  readStampOf,
} from "../../packages/contracts/scripts/contracts-stamp";
import { caseProblems } from "./cases";
import { copyListProblems } from "./copies";
import { drift, inventory } from "./drift";
import { goDirectoriesOf, resolveInputs, tsClosure } from "./inputs";
import { formatProblems, type Problem } from "./problems";
import { checkRegister, NO_ENTRY } from "./register-check";
import { replayProblems } from "./replay";
import { reportProblems } from "./report";
import { type CopyScan, copyScan } from "./scan";
import { sourcePathProblems } from "./sources";
import {
  collectSteps,
  missingTools,
  orderSteps,
  type PlannedStep,
  runSteps,
  stepProblems,
} from "./steps";

/** The command's entry, whose modules (tsClosure) the stamp records, and the pins of the packages
 * they import. */
const COMMAND = "scripts/contracts.ts";
const COMMAND_PINS = ["packages/contracts/package.json", "bun.lock"];

/** The files of the command itself that the stamp records beside the steps' inputs, where the
 * tree holds them. */
function commandFiles(root: string): string[] {
  return [
    ...(isFile(root, COMMAND) ? tsClosure(root, COMMAND) : []),
    ...COMMAND_PINS.filter((path) => existsSync(join(root, path))),
  ];
}

function plan(root: string, dirs: RegisterDirs) {
  const entries = loadRegister(root, dirs);
  const { steps, problems } = collectSteps(entries);
  problems.push(...stepProblems(root, steps));
  return { entries, steps, problems };
}

function requireTools(steps: Step[]) {
  const missing = missingTools(steps);
  if (missing.length > 0) {
    throw new Error(
      `no ${missing.map((tool) => `\`${tool}\``).join(", ")} on PATH; the steps run them, so no step ran`
    );
  }
}

/** What the files and directory listings a write may read hold before its steps run: the sha256
 * of each file, and each directory's listing without the outputs a step writes. The files are each
 * register file, the command's own modules, every input the TypeScript and path reads name, each
 * file a go:embed pattern names, and every file in the listings of each Go package and embedded
 * directory the Go compiles read, which the stamp records (goDirectories). */
interface InputContents {
  files: Map<string, string>;
  listings: Map<string, string[]>;
}

function listingWithoutOutputs(
  root: string,
  dir: string,
  recursive: boolean,
  outputs: Set<string>
) {
  return listingLines(root, dir, recursive).filter(
    (line) => !outputs.has(`${dir}/${line.slice(2)}`)
  );
}

function inputContents(
  root: string,
  files: Iterable<string>,
  listings: Listing[],
  outputs: Set<string>
): InputContents {
  const read: InputContents = { files: new Map(), listings: new Map() };
  const add = (path: string) => {
    if (outputs.has(path) || read.files.has(path) || !isFile(root, path)) return;
    read.files.set(
      path,
      createHash("sha256")
        .update(readFileSync(join(root, path)))
        .digest("hex")
    );
  };
  for (const path of files) add(path);
  for (const { dir, recursive } of listings) {
    if (!statSync(join(root, dir), { throwIfNoEntry: false })?.isDirectory()) continue;
    const lines = listingLines(root, dir, recursive);
    for (const line of lines) if (line.startsWith("f ")) add(`${dir}/${line.slice(2)}`);
    read.listings.set(dir, listingWithoutOutputs(root, dir, recursive, outputs));
  }
  return read;
}

/** Writes every output into the tree, then the stamp of every input read and every output
 * written, so a later freshness check also sees an output that no longer holds what the run
 * wrote. Nothing is written when the register holds no entry, a step's inputs are wrong or a tool
 * is missing, and no stamp is written when an input changed while the steps ran: an input the
 * stamp records then holds other bytes than the outputs were made from. */
export function writeContracts(rootArg: string): string {
  const root = realpathSync(rootArg);
  const { entries, steps, problems } = plan(root, PRODUCTION_REGISTER);
  if (problems.length > 0) throw new Error(formatProblems(problems));
  if (entries.length === 0) throw new Error(NO_ENTRY);
  requireTools(steps);
  const outputs = new Set(steps.flatMap((step) => step.outputs.map((output) => output.path)));
  const command = commandFiles(root);
  const before = resolveInputs(root, steps, { go: false });
  const goDirectories = goDirectoriesOf(root, steps);
  // A directory listed both by itself and every level down is read every level down, as the
  // stamp's listings merge it below.
  const watched = new Map<string, Listing>([
    [REGISTER_DIR, { dir: REGISTER_DIR, recursive: false }],
  ]);
  const embedFiles: string[] = [];
  for (const directories of goDirectories.values()) {
    for (const { dir, recursive } of directories.listings) {
      watched.set(dir, { dir, recursive: (watched.get(dir)?.recursive ?? false) || recursive });
    }
    embedFiles.push(...directories.embedFiles);
  }
  const readBefore = inputContents(
    root,
    [
      ...entries.map((entry) => entry.file),
      ...command,
      ...[...before.values()].flatMap(({ files }) => files),
      ...embedFiles,
    ],
    [...watched.values()],
    outputs
  );
  runSteps(orderSteps(entries, steps, before, goDirectories), root, root, { overlay: false });
  const resolved = resolveInputs(root, steps, { go: true });
  const files = new Set<string>([
    ...entries.map((entry) => entry.file),
    ...command,
    ...[...outputs].filter((path) => isFile(root, path)),
  ]);
  const listings = new Map<string, Listing>([
    [REGISTER_DIR, { dir: REGISTER_DIR, recursive: false }],
  ]);
  for (const { files: read, listings: listed } of resolved.values()) {
    for (const file of read) files.add(file);
    for (const listing of listed) {
      const seen = listings.get(listing.dir);
      listings.set(listing.dir, {
        dir: listing.dir,
        recursive: (seen?.recursive ?? false) || listing.recursive,
      });
    }
  }
  // The stamp is read first and compared after, so an input that changes between the two reads
  // is either in the stamp, and compared, or seen by the next freshness check.
  const stamp = readStampOf(root, [...files], [...listings.values()]);
  const changed: string[] = [];
  for (const [path, record] of Object.entries(stamp.files)) {
    if (outputs.has(path)) continue;
    const earlier = readBefore.files.get(path);
    if (earlier === undefined) changed.push(`${path} (added)`);
    else if (earlier !== record.sha256) changed.push(path);
  }
  for (const [dir, { recursive }] of Object.entries(stamp.listings)) {
    const earlier = readBefore.listings.get(dir) ?? [];
    if (!isDeepStrictEqual(earlier, listingWithoutOutputs(root, dir, recursive, outputs))) {
      changed.push(`listing of ${dir}`);
    }
  }
  if (changed.length > 0) {
    throw new Error(
      `an input changed while the command ran, so the outputs may come from its earlier bytes and no stamp was written: ${changed.join(", ")}. Run \`bun run contracts\` again.`
    );
  }
  return publishStamp(root, stamp);
}

/** Every problem `contracts:check` reports over the register `dirs` names, the production
 * register unless a test names the fixture register. The register is checked before any step
 * runs, so a step that fails is named beside every register problem rather than hiding them; then
 * the steps run into a scratch directory, whose emitted documents the source paths are checked
 * against (sourcePathProblems), the report reads (reportProblems) and the copy scan matches
 * (copyScan, whose result `scan` is handed), and whose outputs are compared with the tree's. The
 * overlay is off only to show what it changes. */
export async function checkContracts(
  rootArg: string,
  options: { overlay?: boolean; register?: RegisterDirs; scan?: (scan: CopyScan) => void } = {}
): Promise<Problem[]> {
  const root = realpathSync(rootArg);
  const dirs = options.register ?? PRODUCTION_REGISTER;
  const { entries, steps, problems } = plan(root, dirs);
  if (problems.length > 0) return problems;
  requireTools(steps);
  const resolved = resolveInputs(root, steps, { go: false });
  const registered = [
    ...checkRegister(root, entries, resolved),
    ...caseProblems(root, entries, dirs),
    ...replayProblems(root, entries, dirs),
  ];
  const out = mkdtempSync(join(tmpdir(), "contracts-check-"));
  try {
    let ordered: PlannedStep[];
    try {
      ordered = orderSteps(entries, steps, resolved, goDirectoriesOf(root, steps));
      runSteps(ordered, root, out, { overlay: options.overlay ?? true });
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      return [...registered, { kind: "step", message }];
    }
    const scanned = copyScan(root, out, entries);
    const listed = copyListProblems(root, entries, dirs, scanned.scan);
    scanned.scan.listLines = listed.lines;
    options.scan?.(scanned.scan);
    return [
      ...registered,
      ...sourcePathProblems(root, out, entries),
      ...reportProblems(root, out, entries),
      ...inventory(root, out, ordered, entries),
      ...drift(root, out, entries),
      ...scanned.problems,
      ...listed.problems,
    ];
  } finally {
    rmSync(out, { force: true, recursive: true });
  }
}
