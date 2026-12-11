// The two runs of the command: a write reuses a fresh stamp only for the same generator
// toolchain, otherwise runs every step and writes the stamp. A check always runs the steps
// into scratch and reports every problem it finds.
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
  assertContractsFresh,
  type FileRecord,
  fileRecord,
  type GeneratorIdentity,
  type Listing,
  listingLines,
  mergeListings,
  publishStamp,
  readStamp,
  readStampOf,
  STAMP,
  type Stamp,
  stampedEntries,
} from "../../packages/contracts/scripts/contracts-stamp";
import { caseProblems } from "./cases";
import { copyListProblems } from "./copies";
import { drift, inventory } from "./drift";
import {
  type GeneratorInputs,
  generatorInputs,
  goDirectoriesOf,
  goReadsPath,
  type Resolved,
  resolveInputs,
  tsClosure,
} from "./inputs";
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
  type PrebuiltDispatch,
  runSteps,
  stepProblems,
} from "./steps";

/** The command's entry, whose modules (tsClosure) the stamp records, and the pins of the packages
 * they import. */
const COMMAND = "scripts/contracts.ts";
const COMMAND_PINS = ["packages/contracts/package.json", "bun.lock"];

/** The files of the command itself that the stamp records beside the steps' inputs, where the
 * tree holds them. */
function commandInputs(root: string): Resolved {
  const command = isFile(root, COMMAND) ? tsClosure(root, COMMAND) : { files: [], listings: [] };
  command.files.push(...COMMAND_PINS.filter((path) => existsSync(join(root, path))));
  return command;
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
  outputs: Set<string>,
  names?: string[]
) {
  return listingLines(root, dir, recursive, names).filter(
    (line) => !outputs.has(`${dir}/${line.slice(2)}`)
  );
}

/** The sha256 of the file at `path`, an absolute path. */
function sha256Of(path: string): string {
  return createHash("sha256").update(readFileSync(path)).digest("hex");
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
    read.files.set(path, sha256Of(join(root, path)));
  };
  for (const path of files) add(path);
  for (const { dir, recursive, names } of listings) {
    if (!statSync(join(root, dir), { throwIfNoEntry: false })?.isDirectory()) continue;
    const lines = listingLines(root, dir, recursive, names);
    for (const line of lines) if (line.startsWith("f ")) add(`${dir}/${line.slice(2)}`);
    read.listings.set(dir, listingWithoutOutputs(root, dir, recursive, outputs, names));
  }
  return read;
}

/** The register as plan() is about to parse it: its directory's listing and the sha256 of each
 * file there, whatever its type in the listing. The stamp's entries of the register
 * (stampedEntries) are what that parse answers, so the register the stamp records must be this
 * one (writeContracts). */
function registerContents(root: string): InputContents {
  const read: InputContents = { files: new Map(), listings: new Map() };
  if (!statSync(join(root, REGISTER_DIR), { throwIfNoEntry: false })?.isDirectory()) return read;
  const lines = listingLines(root, REGISTER_DIR, false);
  for (const line of lines) {
    const path = `${REGISTER_DIR}/${line.slice(2)}`;
    if (isFile(root, path)) read.files.set(path, sha256Of(join(root, path)));
  }
  read.listings.set(REGISTER_DIR, lines);
  return read;
}

/** Whether the generator a run would use is the one the stamp records: the same effective Go
 * settings and executable bytes, even after a binary is replaced at the same path or a cached
 * tree is copied onto another host. */
function sameToolchain(inputs: GeneratorInputs, stamp: Stamp) {
  const generator = stamp.generator;
  return (
    generator !== undefined &&
    generator.settings === inputs.settings &&
    isDeepStrictEqual(Object.keys(generator.files).sort(), Object.keys(inputs.files).sort()) &&
    Object.entries(inputs.files).every(
      ([name, path]) => sha256Of(path) === generator.files[name]?.sha256
    )
  );
}

/** Whether the stamp may stand for a new run. Artifact readers trust a file whose key is
 * unchanged; reusing a run reads every recorded file's bytes, since a restore or a copy can keep
 * a file's size and times while its bytes change. */
function reusable(root: string, inputs: GeneratorInputs, stamp: Stamp | undefined) {
  return (
    stamp !== undefined &&
    sameToolchain(inputs, stamp) &&
    Object.entries(stamp.files).every(
      ([path, record]) => sha256Of(join(root, path)) === record.sha256
    )
  );
}

/** Writes every output into the tree, then the stamp of every input read and every output
 * written, so a later freshness check also sees an output that no longer holds what the run
 * wrote. Nothing is written when the register holds no entry, a step's inputs are wrong or a tool
 * is missing, and no stamp is written when an input changed while the steps ran, or the register
 * since the command parsed it: an input the stamp records then holds other bytes than the
 * outputs, or the stamp's entries of the register, were made from. */
export function writeContracts(rootArg: string): string {
  const root = realpathSync(rootArg);
  const parsed = registerContents(root);
  const { entries, steps, problems } = plan(root, PRODUCTION_REGISTER);
  if (problems.length > 0) throw new Error(formatProblems(problems, ""));
  if (entries.length === 0) throw new Error(NO_ENTRY);
  requireTools(steps);
  const identity = generatorInputs(root, steps);
  try {
    assertContractsFresh(root);
    if (reusable(root, identity, readStamp(root))) return join(root, STAMP);
  } catch {
    // A missing, old, unreadable or stale stamp, or a recorded file gone, requires the full write.
  }
  const outputs = new Set(steps.flatMap((step) => step.outputs.map((output) => output.path)));
  const command = commandInputs(root);
  const before = resolveInputs(root, steps, { go: false });
  const goDirectories = goDirectoriesOf(root, steps);
  const toolFiles = new Map<string, FileRecord>();
  const generator: GeneratorIdentity = {
    settings: identity.settings,
    files: Object.fromEntries(
      Object.entries(identity.files).map(([name, path]) => {
        const record = toolFiles.get(path) ?? fileRecord("/", path);
        toolFiles.set(path, record);
        return [name, record];
      })
    ),
  };
  const watched = mergeListings([
    { dir: REGISTER_DIR, recursive: false },
    ...command.listings,
    ...[...before.values()].flatMap(({ listings }) => listings),
    ...[...goDirectories.values()].flatMap(({ listings }) => listings),
  ]);
  const readBefore = inputContents(
    root,
    [
      ...entries.map((entry) => entry.file),
      ...command.files,
      ...[...before.values()].flatMap(({ files }) => files),
      ...[...goDirectories.values()].flatMap(({ embedFiles, moduleFiles }) => [
        ...embedFiles,
        ...moduleFiles,
      ]),
    ],
    watched,
    outputs
  );
  const dispatch = process.env.CONTRACTS_DISPATCH_BIN;
  let prebuiltDispatch: PrebuiltDispatch | undefined;
  if (dispatch && statSync(dispatch, { throwIfNoEntry: false })?.isFile()) {
    const directories = [...goDirectories.values()];
    const beforeOutputs = new Map(
      [...outputs]
        .filter((path) => directories.some((dirs) => goReadsPath(dirs, path)))
        .map((path) => [path, isFile(root, path) ? sha256Of(join(root, path)) : undefined])
    );
    prebuiltDispatch = {
      binary: dispatch,
      untouched(step, written) {
        const dirs = goDirectories.get(step.id);
        return (
          dirs !== undefined &&
          written.every((path) => {
            if (!goReadsPath(dirs, path)) return true;
            const earlier = beforeOutputs.get(path);
            return (
              earlier !== undefined && isFile(root, path) && sha256Of(join(root, path)) === earlier
            );
          })
        );
      },
    };
  }
  runSteps(orderSteps(entries, steps, before, goDirectories), root, root, {
    overlay: false,
    prebuiltDispatch,
  });
  const resolved = resolveInputs(root, steps, { go: true, ignored: true });
  const files = new Set<string>([
    ...entries.map((entry) => entry.file),
    ...command.files,
    ...[...outputs].filter((path) => isFile(root, path)),
  ]);
  const listings = mergeListings([
    { dir: REGISTER_DIR, recursive: false },
    ...command.listings,
    ...[...resolved.values()].flatMap(({ listings }) => listings),
  ]);
  for (const { files: read } of resolved.values()) {
    for (const file of read) files.add(file);
  }
  // The stamp is read first and compared after, so an input that changes between the two reads
  // is either in the stamp, and compared, or seen by the next freshness check.
  const stamp = readStampOf(root, [...files], listings, stampedEntries(entries), generator);
  const changed = new Set<string>();
  for (const [path, record] of Object.entries(stamp.files)) {
    if (outputs.has(path)) continue;
    // A register file is compared with the bytes plan() parsed, which stamp.register comes from.
    const earlier = parsed.files.get(path) ?? readBefore.files.get(path);
    if (earlier === undefined) changed.add(`${path} (added)`);
    else if (earlier !== record.sha256) changed.add(path);
  }
  if (
    !isDeepStrictEqual(parsed.listings.get(REGISTER_DIR), listingLines(root, REGISTER_DIR, false))
  ) {
    changed.add(`listing of ${REGISTER_DIR}`);
  }
  for (const [dir, { recursive, names }] of Object.entries(stamp.listings)) {
    const earlier = readBefore.listings.get(dir) ?? [];
    if (!isDeepStrictEqual(earlier, listingWithoutOutputs(root, dir, recursive, outputs, names))) {
      changed.add(`listing of ${dir}`);
    }
  }
  if (!sameToolchain(generatorInputs(root, steps), stamp)) changed.add("generator toolchain");
  if (changed.size > 0) {
    throw new Error(
      `an input changed while the command ran, so the outputs may come from its earlier bytes and no stamp was written: ${[...changed].join(", ")}. Run \`bun run contracts\` again.`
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
