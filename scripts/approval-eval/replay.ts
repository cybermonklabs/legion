import { Buffer } from "node:buffer";
import { createHash } from "node:crypto";
import { parseArgs } from "node:util";
import type { ApprovalDocument, CaseRow } from "./build-corpus";
import {
  approvalTargetVersion,
  CannotRunError,
  CorpusError,
  newSeed,
  pickAtRandom,
  readCorpus,
  recordOf,
  stringOf,
  UsageError,
} from "./corpus-io";
import {
  type DispatchConfig,
  DispatchRefusedError,
  dispatchConfig,
  readJson,
} from "./dispatch-read";

/**
 * Builds one case of a corpus as the person saw it when they answered, and prints it.
 *
 * An approval targets its recorded active `version`, falling back to `requestedVersion` only
 * when no active version was recorded. Question links retain their named/selected version
 * distinction. `GET /api/v1/artifacts/{artifact id}/versions/{version}` answers that version's
 * own `markdown`, `size`, `sha256` and `created_at`. Measured against this server, that `size` is
 * the byte length of that `markdown` and that `sha256` is its SHA-256, so the figures printed
 * here are taken from the markdown itself and say the same thing.
 *
 * A version the route refuses is printed as the refusal with its status, and the case is marked
 * as one with no record of what the person saw: a judge that cannot be shown the document the
 * person read is not judging the same case, and the command exits 1 to say so.
 *
 * `replayCase` is the same work as a value, for the recipes that score a case to import.
 */

/** How much of a document is printed when the caller does not ask for the whole of it. */
const HEAD_LINES = 40;
/** How wide a printed label is, so the values line up. */
const LABEL = 26;

const USAGE = `usage: bun scripts/approval-eval/replay.ts --corpus <dir> --case <case id> \\
  [--print-whole]
       bun scripts/approval-eval/replay.ts --corpus <dir> --random-approval [--seed <n>] \\
  [--print-whole]

Prints one case of a corpus as the person saw it when they answered it.

Options:
  --corpus <dir>      Required. A directory holding corpus.jsonl and snapshot.json.
  --case <case id>    The case to replay, as corpus.jsonl names it.
  --random-approval   In place of --case: one approval case at random, with its seed printed.
  --seed <n>          The seed of that pick, so a printed seed picks the same case again.
  --print-whole       Print each document's markdown whole, not its first ${HEAD_LINES} lines.

Exit status: 0 when the whole case was replayed, 1 when a document version could not be read, 2
when the replay could not run.`;

interface Flags {
  corpus: string;
  caseId: string | undefined;
  randomApproval: boolean;
  seed: number | undefined;
  printWhole: boolean;
}

/** One document of an approval case, at the version the ask asked the person to approve. */
export interface ReplayedDocument {
  name: string | null;
  artifactId: string | null;
  /** The source snapshot's version; for question links, the selected historical version. */
  version: number | null;
  /** Approval: the last version handed to the reviewer. Question: the named or selected version. */
  requestedVersion: number | null;
  /** The markdown of that version, or null when it could not be read. */
  markdown: string | null;
  /** The byte length of that markdown, and its SHA-256. */
  bytes: number | null;
  sha256: string | null;
  /** When that version was written, as the version route reports it. */
  versionCreatedAt: string | null;
  named: boolean | null;
  summary: string | null;
  /** Why there is no markdown: the route's refusal, with its status. */
  refusal: string | null;
  /** An uploaded artifact is recorded but its bytes are not replayed as a document. */
  omittedKind?: "image" | "file";
  selection?: "named" | "latest-before-answer" | "latest-approved-before-cut";
}

/** One case as the person saw it: the row the build wrote, and the documents it pointed at. */
export interface ReplayedCase {
  row: CaseRow;
  documents: ReplayedDocument[];
  /** False when a document could not be read, so there is no record of what the person saw. */
  complete: boolean;
}

interface ApprovedDocumentSelection {
  documents: readonly ReplayedDocument[];
  artifactIds: readonly string[];
}

/**
 * One case as the person saw it. Approvals use the requested version; questions use a named
 * pre-answer version, or the newest version strictly before the answer when none qualifies.
 */
export async function replayCase(
  row: CaseRow,
  config?: DispatchConfig,
  source?: (path: string) => Promise<unknown>,
  approvedDocuments?: ApprovedDocumentSelection
): Promise<ReplayedCase> {
  let read = source;
  if (!read) {
    const resolved = config ?? (await dispatchConfig());
    read = (path) => readJson<unknown>(path, resolved);
  }
  const documents: ReplayedDocument[] = [];
  for (const document of row.approval?.documents ?? []) {
    documents.push(beforeAnswer(await replayDocument(document, read), row));
  }
  if (row.kind === "question")
    documents.push(...(await questionDocuments(row, read, approvedDocuments)));
  return { row, documents, complete: documents.every((one) => one.refusal === null) };
}

function beforeAnswer(document: ReplayedDocument, row: CaseRow): ReplayedDocument {
  if (
    !document.omittedKind &&
    !document.refusal &&
    (!document.versionCreatedAt ||
      !Number.isFinite(Date.parse(document.versionCreatedAt)) ||
      Date.parse(document.versionCreatedAt) >= Date.parse(row.answeredAt))
  ) {
    document.refusal = `${row.kind === "approval" ? "Approval" : "Question"} ${row.caseId}: document is not strictly before the answer`;
    document.markdown = null;
  }
  return document;
}

async function questionDocuments(
  row: CaseRow,
  read: (path: string) => Promise<unknown>,
  approvedDocuments?: ApprovedDocumentSelection
): Promise<ReplayedDocument[]> {
  const paths = new Map<string, { path: string; named: number | null }>();
  const add = (path: string, named: number | null = null) =>
    paths.set(`${path}@${named ?? "latest"}`, { path, named });
  if (row.questionArtifactId)
    add(`/api/v1/artifacts/${encodeURIComponent(row.questionArtifactId)}`);
  for (const match of (row.question ?? "").matchAll(
    /dispatch:\/\/([A-Z][A-Z0-9]+-\d+)\/(?:artifact\/([^\s)\]<>"'`\\&{}]+)|(spec)\b(?:@v\d+)?(?:#[^\s)\]<>"'`\\&{}]+)?)/g
  )) {
    const link = match[0].replace(/[.,;:]+$/, "");
    const pin = /@v(\d+)(?:#|$)/.exec(link) ?? /@v(\d+)$/.exec(link);
    const named = pin ? Number(pin[1]) : null;
    if (match[2])
      add(
        `/api/v1/issues/${match[1]}/artifacts/${encodeURIComponent(
          match[2]
            .split("#")[0]
            .replace(/[.,;:]+$/, "")
            .replace(/@v\d+$/, "")
        )}`,
        named
      );
    else {
      const artifacts = await read(`/api/v1/issues/${match[1]}/artifacts`);
      const primary = (Array.isArray(artifacts) ? artifacts : [])
        .map(recordOf)
        .find(
          (artifact) => artifact?.primary === true || /^spec(?:\.md)?$/.test(String(artifact?.name))
        );
      if (!primary || !stringOf(primary.id))
        throw new Error(`Question ${row.caseId}: no primary document for ${match[0]}`);
      add(`/api/v1/artifacts/${encodeURIComponent(String(primary.id))}`, named);
    }
  }
  const documents = [...(approvedDocuments?.documents ?? [])];
  const seen = new Set(approvedDocuments?.artifactIds ?? []);
  const metadata = new Map<string, Record<string, unknown> | null>();
  for (const { path, named } of paths.values()) {
    if (!metadata.has(path)) metadata.set(path, recordOf(await read(path)));
    const artifact = metadata.get(path);
    const id = stringOf(artifact?.id);
    if (!id) throw new Error(`Question ${row.caseId}: no artifact at ${path}`);
    const versions = (Array.isArray(artifact?.versions) ? artifact.versions : []).map(recordOf);
    const before = versions.filter(
      (version) =>
        typeof version?.number === "number" &&
        typeof version.created_at === "string" &&
        Date.parse(version.created_at) < Date.parse(row.answeredAt)
    );
    before.sort(
      (left, right) =>
        Date.parse(String(right?.created_at)) - Date.parse(String(left?.created_at)) ||
        Number(right?.number) - Number(left?.number)
    );
    const pinned = named === null ? undefined : before.find((version) => version?.number === named);
    const version = pinned?.number ?? before[0]?.number;
    const identity = approvedDocuments
      ? id
      : artifact?.kind === "image" || artifact?.kind === "file"
        ? id
        : `${id}:${version}:${named}`;
    if (seen.has(identity)) continue;
    seen.add(identity);
    const document = await replayDocument(
      {
        artifactId: id,
        name: stringOf(artifact?.name),
        version: typeof version === "number" ? version : null,
        requestedVersion: typeof version === "number" ? version : null,
      },
      read,
      artifact
    );
    document.requestedVersion = named ?? document.requestedVersion;
    if (!document.omittedKind) document.selection = pinned ? "named" : "latest-before-answer";
    documents.push(beforeAnswer(document, row));
  }
  return documents;
}

/** One document version as its route answered it: its record and markdown, or why none. */
export type VersionRead =
  | { path: string; markdown: string; version: Record<string, unknown> }
  | { path: string; refusal: string };

/**
 * One document version, `GET /api/v1/artifacts/{id}/versions/{version}`: the version's own record
 * and its markdown, or, where the route refuses the read or answers no markdown, why there is
 * none. Every reader of a version in this directory reads it here (`replayCase`).
 */
export async function readVersion(
  artifactId: string,
  version: number,
  config: DispatchConfig
): Promise<VersionRead> {
  return readVersionWith(artifactId, version, (path) => readJson<unknown>(path, config));
}

export async function readVersionWith(
  artifactId: string,
  version: number,
  read: (path: string) => Promise<unknown>
): Promise<VersionRead> {
  const path = `/api/v1/artifacts/${encodeURIComponent(artifactId)}/versions/${version}`;
  let body: unknown;
  try {
    body = await read(path);
  } catch (error) {
    if (!(error instanceof DispatchRefusedError)) throw error;
    return { path, refusal: `${error.status} on GET ${path}` };
  }
  const record = recordOf(body);
  const markdown = stringOf(record?.markdown);
  if (record === null || markdown === null) {
    return { path, refusal: `GET ${path} answered no markdown` };
  }
  return { path, markdown, version: record };
}

export async function replayDocument(
  document: ApprovalDocument,
  source: (path: string) => Promise<unknown>,
  artifact?: Record<string, unknown> | null
): Promise<ReplayedDocument> {
  const target = approvalTargetVersion(document);
  const unread: ReplayedDocument = {
    name: document.name,
    artifactId: document.artifactId,
    version: document.version,
    requestedVersion: document.requestedVersion,
    markdown: null,
    bytes: null,
    sha256: null,
    versionCreatedAt: null,
    named: null,
    summary: null,
    refusal: null,
  };
  let metadata = artifact;
  if (!metadata && document.artifactId !== null) {
    const path = `/api/v1/artifacts/${encodeURIComponent(document.artifactId)}`;
    try {
      metadata = recordOf(await source(path));
    } catch (error) {
      if (error instanceof DispatchRefusedError)
        return { ...unread, refusal: `${error.status} on GET ${path}` };
      throw error;
    }
  }
  if (metadata?.kind === "image" || metadata?.kind === "file")
    return {
      ...unread,
      name: document.name ?? stringOf(metadata.name),
      omittedKind: metadata.kind,
    };
  if (document.artifactId === null || target === null) {
    return { ...unread, refusal: "the case names no artifact and version for this document" };
  }
  const read = await readVersionWith(document.artifactId, target, source);
  if ("refusal" in read) return { ...unread, refusal: read.refusal };
  const { markdown, version } = read;
  return {
    ...unread,
    markdown,
    bytes: Buffer.byteLength(markdown, "utf8"),
    sha256: createHash("sha256").update(markdown, "utf8").digest("hex"),
    versionCreatedAt: stringOf(version.created_at),
    named: typeof version.named === "boolean" ? version.named : null,
    summary: stringOf(version.summary),
  };
}

function readFlags(argv: readonly string[]): Flags {
  let values: {
    corpus?: string;
    case?: string;
    "random-approval"?: boolean;
    seed?: string;
    "print-whole"?: boolean;
  };
  try {
    ({ values } = parseArgs({
      args: [...argv],
      options: {
        corpus: { type: "string" },
        case: { type: "string" },
        "random-approval": { type: "boolean" },
        seed: { type: "string" },
        "print-whole": { type: "boolean" },
      },
      strict: true,
      allowPositionals: false,
    }));
  } catch {
    // parseArgs names what it refused, so its message is never repeated.
    throw new UsageError(USAGE);
  }
  const corpus = values.corpus?.trim();
  const caseId = values.case?.trim();
  const randomApproval = values["random-approval"] === true;
  if (!corpus) throw new UsageError(USAGE);
  if (!caseId === !randomApproval) {
    throw new UsageError(`name either --case or --random-approval, and not both\n\n${USAGE}`);
  }
  let seed: number | undefined;
  if (values.seed !== undefined) {
    seed = Number(values.seed.trim());
    if (!Number.isSafeInteger(seed) || seed < 0) {
      throw new UsageError(`--seed takes a whole number, zero or above\n\n${USAGE}`);
    }
  }
  return {
    corpus,
    caseId,
    randomApproval,
    seed,
    printWhole: values["print-whole"] === true,
  };
}

function field(label: string, value: string | number | boolean | null): string {
  const shown = value === null ? "none" : String(value);
  return `  ${label.padEnd(LABEL)}${shown}`;
}

function documentLines(
  document: ReplayedDocument,
  at: number,
  of: number,
  printWhole: boolean
): string[] {
  const lines = [
    "",
    `document ${at} of ${of}: ${document.name ?? "unnamed"}`,
    field("artifact", document.artifactId),
    field(document.selection ? "replayed version" : "version when asked", document.version),
    field("requested version", document.requestedVersion),
    field("version selection", document.selection ?? null),
  ];
  if (document.omittedKind) {
    lines.push(
      field(
        "omitted",
        `${document.name ?? "unnamed"}: ${document.omittedKind} artifact, not included`
      )
    );
    return lines;
  }
  if (document.refusal !== null || document.markdown === null) {
    lines.push(field("refused", document.refusal ?? "the version could not be read"));
    lines.push("  no record of what the person saw for this document");
    return lines;
  }
  lines.push(field("version written", document.versionCreatedAt));
  lines.push(field("named version", document.named));
  lines.push(field("version summary", document.summary));
  lines.push(field("bytes", document.bytes));
  lines.push(field("sha256", document.sha256));
  const markdown = document.markdown.split("\n");
  const shown = printWhole ? markdown : markdown.slice(0, HEAD_LINES);
  lines.push(
    printWhole
      ? `  markdown (${markdown.length} lines, whole):`
      : `  markdown (first ${shown.length} of ${markdown.length} lines):`
  );
  for (const line of shown) lines.push(`  | ${line}`);
  if (shown.length < markdown.length) {
    lines.push(`  | ... ${markdown.length - shown.length} more lines`);
  }
  return lines;
}

function caseLines(replayed: ReplayedCase, printWhole: boolean): string[] {
  const row = replayed.row;
  const confounds = row.confounds;
  const lines = [
    `case ${row.caseId}`,
    field("ask", row.askId),
    field("kind", row.kind),
    field("issue", row.issueKey === null ? null : `${row.issueKey} (project ${row.project})`),
    field("urgency", row.urgency),
    field("more than one option", row.multiple),
    field("ask created", row.askCreatedAt),
    field("answered", row.answeredAt),
    field("answer event", `${row.eventId} recorded ${row.eventCreatedAt}`),
    field("verdict", row.verdict),
    field("selected", row.selected.length === 0 ? null : row.selected.join(", ")),
    field("documents", replayed.documents.length),
    "",
    "question",
    `  ${row.question ?? "none"}`,
  ];
  if (row.options.length > 0) {
    lines.push("", "options");
    for (const option of row.options) {
      const description = option.description === null ? "" : `: ${option.description}`;
      lines.push(`  - ${option.label ?? "unnamed"} [${option.id ?? "no id"}]${description}`);
    }
  }
  lines.push("", "the person's words");
  lines.push(row.hasWords && row.words !== null ? `  ${row.words}` : "  none");
  replayed.documents.forEach((document, index) => {
    lines.push(...documentLines(document, index + 1, replayed.documents.length, printWhole));
  });
  lines.push("", "confounds (what the words alone must not be judged beside)");
  lines.push(field("version", confounds.version));
  lines.push(field("answers that day before", confounds.answersThatDayBefore));
  lines.push(field("hour utc", confounds.hourUtc));
  lines.push(field("hour pacific", confounds.hourPacific));
  lines.push(field("changes already asked", confounds.changesAlreadyRequested));
  lines.push(field("prior cases on document", confounds.priorCasesOnDocument));
  lines.push(field("case kind", confounds.caseKind));
  if (!replayed.complete) {
    const unread = replayed.documents.filter((document) => document.refusal !== null).length;
    lines.push(
      "",
      `no record of what the person saw: ${unread} of ${replayed.documents.length} documents` +
        " could not be read at the version the ask asked about"
    );
  }
  return lines;
}

async function replay(flags: Flags): Promise<number> {
  const corpus = await readCorpus(flags.corpus);
  let row: CaseRow | undefined;
  if (flags.caseId !== undefined) {
    row = corpus.byCaseId.get(flags.caseId);
    if (row === undefined) {
      throw new UsageError(`${corpus.directory} holds no case ${flags.caseId}`);
    }
  } else {
    const approvals = corpus.rows.filter((one) => one.kind === "approval");
    const seed = flags.seed ?? newSeed();
    row = pickAtRandom(approvals, seed);
    if (row === undefined) throw new CorpusError(`${corpus.directory} holds no approval case`);
    console.log(`seed ${seed} (--seed ${seed} picks this case again)`);
  }
  const replayed = await replayCase(row);
  console.log(caseLines(replayed, flags.printWhole).join("\n"));
  return replayed.complete ? 0 : 1;
}

async function main(argv: readonly string[]): Promise<number> {
  let flags: Flags;
  try {
    flags = readFlags(argv);
  } catch (error) {
    if (!(error instanceof UsageError)) throw error;
    console.error(error.message);
    return 2;
  }
  try {
    return await replay(flags);
  } catch (error) {
    if (error instanceof CannotRunError) {
      console.error(`${error.name}: ${error.message}`);
      return 2;
    }
    throw error;
  }
}

// Only when run: a recipe that imports `replayCase` must not run a command.
if (import.meta.main) process.exit(await main(Bun.argv.slice(2)));
