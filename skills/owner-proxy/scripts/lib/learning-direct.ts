import { captureCommand, dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import {
  attributeCommittedLearningCreate,
  type LearningDispatchCreate,
  postLearningCreate,
  savedLearningCommit,
} from "./learning-dispatch-create.ts";
import { type FileReviewJournal, publishReviewedFile } from "./learning-file-review.ts";
import { learningDispatchGet, type ReviewPublisher } from "./learning-review-ask.ts";
import { type DirectDestination, type Lesson, renderLesson } from "./learning-types.ts";
import { readDocumentText } from "./record-doc.ts";

export type DirectReceipt = {
  destination: DirectDestination;
  publishedLine: string;
  previousLine?: string;
  link: string;
  reviewAsk?: string;
  documentVersion?: number;
  ownerReverted?: true;
};

interface LearningDocument {
  id: string;
  versions: { number: number; authors: unknown; summary: unknown }[];
  issue?: string;
}

interface ArtifactResponse {
  status: number;
  body: unknown;
}

export { learningDispatchGet } from "./learning-review-ask.ts";

function artifactLocation(ref: string) {
  const match =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/(?:artifact\/([A-Za-z0-9_.-]+)|(spec))$/.exec(ref);
  const key = match?.[1];
  if (!key) throw new Error("The principles document must be a live Dispatch document reference");
  const issue = key.includes("-") ? key : undefined;
  const collection = `/api/v1/${issue ? "issues" : "projects"}/${key}/artifacts`;
  return { collection, path: `${collection}/${match[2] ?? match[3]}`, issue };
}

function readLearningDocument(
  result: ArtifactResponse,
  ref: string,
  issue?: string
): LearningDocument {
  const artifact = asObject(result.body);
  if (
    result.status !== 200 ||
    artifact?.kind !== "doc" ||
    typeof artifact.id !== "string" ||
    !Array.isArray(artifact.versions)
  ) {
    throw new Error(`Cannot read versions of ${ref} (Dispatch ${result.status})`);
  }
  const versions = artifact.versions
    .flatMap((entry: unknown) => {
      const version = asObject(entry);
      return version && typeof version.number === "number"
        ? [{ number: version.number, authors: version.authors, summary: version.summary }]
        : [];
    })
    .sort((a, b) => a.number - b.number);
  if (versions.length === 0) throw new Error(`Dispatch did not return a version of ${ref}`);
  return { id: artifact.id, versions, issue };
}

export async function learningArtifact(ref: string): Promise<LearningDocument> {
  const { path, issue } = artifactLocation(ref);
  return readLearningDocument(await learningDispatchGet(path), ref, issue);
}

export function documentLessonVersion(document: LearningDocument, lessonId: string) {
  return document.versions.find(
    (version) => version.summary === `Review owner principle ${lessonId}`
  )?.number;
}

export async function documentLessonReverted(
  document: LearningDocument,
  ref: string,
  publishedVersion: number,
  line: string,
  owner: Lesson["owner"]
) {
  const versions = document.versions;
  const published = versions.findIndex(({ number }) => number === publishedVersion);
  if (published < 0) throw new Error(`Cannot find the reviewed version of ${ref}`);
  const containsLine = async (version: number) => {
    const response = await learningDispatchGet(
      `/api/v1/artifacts/${document.id}/versions/${version}`
    );
    const markdown = asObject(response.body)?.markdown;
    if (response.status !== 200 || typeof markdown !== "string")
      throw new Error(`Cannot read ${ref}@v${version}`);
    return markdown.split(/\r?\n/).includes(line);
  };
  for (let index = published + 1; index < versions.length; index++) {
    const { authors, number } = versions[index];
    const byOwner =
      Array.isArray(authors) &&
      authors.some((value) => {
        const actor = asObject(value);
        return (
          actor?.kind === "user" &&
          typeof actor.id === "string" &&
          actor.id.toLowerCase() === owner.email.toLowerCase() &&
          !actor.act
        );
      });
    if (
      byOwner &&
      !(await containsLine(number)) &&
      (index === published + 1 || (await containsLine(versions[index - 1].number)))
    )
      return true;
  }
  return false;
}

function normalizeSnapshotMarkdown(markdown: string) {
  return markdown.replace(/\r\n?/g, "\n").trimEnd();
}

async function ensureSnapshot(
  scope: string,
  name: string,
  content: string,
  stop: () => Promise<void>,
  journal: FileReviewJournal
) {
  const slug = name.replace(/\.md$/, "-md");
  const ref = `dispatch://${scope}/artifact/${slug}`;
  const { collection, path: route, issue } = artifactLocation(ref);
  const write: LearningDispatchCreate = {
    key: dispatchCreateKey("learning-snapshot", scope, name),
    ref,
    operation: "learning_snapshot",
  };
  const readSnapshot = async (result: ArtifactResponse, requireName = false) => {
    const document = readLearningDocument(result, ref, issue);
    const artifact = asObject(result.body);
    if (
      !/^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i.test(document.id) ||
      !Array.isArray(artifact?.versions) ||
      artifact.versions.length !== document.versions.length ||
      document.versions.some(({ number }) => !Number.isSafeInteger(number) || number < 1) ||
      ((requireName || artifact?.name !== undefined) && artifact?.name !== name) ||
      (artifact?.slug !== undefined && artifact.slug !== slug) ||
      (artifact?.issue_key !== undefined && artifact.issue_key !== (issue ?? null)) ||
      (!issue && artifact?.project !== undefined && artifact.project !== scope)
    ) {
      throw new Error(`Dispatch did not return the named review snapshot ${ref}`);
    }
    const { markdown } = await readDocumentText(learningDispatchGet, document.id, ref);
    if (normalizeSnapshotMarkdown(markdown) !== normalizeSnapshotMarkdown(content)) {
      throw new Error(`The review snapshot ${ref} did not read back`);
    }
    return { ref, id: document.id };
  };
  const previous = savedLearningCommit(await journal.read(), write);
  if (!previous) {
    const first = await learningDispatchGet(route);
    if (first.status === 200) return readSnapshot(first);
    if (
      first.status !== 404 &&
      !String(asObject(first.body)?.error).startsWith("ARTIFACT_NOT_FOUND:")
    ) {
      throw new Error(`Cannot read the review snapshot ${ref}`);
    }
    await stop();
    if (
      (await postLearningCreate(collection, write, { name, content })) !== "committed_no_receipt"
    ) {
      return readSnapshot(await learningDispatchGet(route));
    }
  }
  return attributeCommittedLearningCreate(
    write,
    previous,
    async () => readSnapshot(await learningDispatchGet(route), true),
    (fields) => journal.append(fields)
  );
}

export async function publishUnverifiedReview(
  lesson: Lesson,
  stop: () => Promise<void>,
  publishReview: ReviewPublisher,
  journal: FileReviewJournal
): Promise<DirectReceipt> {
  const issue = /^[A-Z][A-Z0-9]*-\d+$/.test(lesson.issue) ? lesson.issue : undefined;
  if (!issue && !/^[A-Z][A-Z0-9]*$/.test(lesson.project))
    throw new Error("An unverified lesson review needs a Dispatch issue or project");
  const publishedLine = renderLesson(lesson);
  const snapshot = await ensureSnapshot(
    issue ?? lesson.project,
    `owner-proxy-lesson-${lesson.id.toLowerCase()}-unverified.md`,
    `# Unverified principle\n\n${publishedLine}`,
    stop,
    journal
  );
  const reviewAsk = await publishReview(
    issue ? `/api/v1/issues/${issue}/asks` : `/api/v1/artifacts/${snapshot.id}/asks`,
    issue ? `dispatch://${issue}` : snapshot.ref,
    `Does this unverified proposed principle follow from your answer?\n\n[Proposed principle](${snapshot.ref})`,
    lesson.owner,
    stop
  );
  return {
    destination: { kind: "document", ref: snapshot.ref },
    publishedLine,
    link: snapshot.ref,
    reviewAsk,
  };
}

export async function publishDirect(
  destination: DirectDestination,
  lesson: Lesson,
  stop: () => Promise<void>,
  publishReview: ReviewPublisher,
  fileJournal?: FileReviewJournal
): Promise<DirectReceipt | undefined> {
  const publishedLine = renderLesson(lesson);
  const previousLine = lesson.previousLine;
  if (destination.kind === "file") {
    if (!fileJournal) throw new Error("File publication requires a learning journal");
    const issue = /^[A-Z][A-Z0-9]*-\d+$/.test(lesson.issue) ? lesson.issue : undefined;
    if (!issue && !/^[A-Z][A-Z0-9]*$/.test(lesson.project))
      throw new Error("An outside-checkout file review needs a Dispatch issue or project");
    const scope = issue ?? lesson.project;
    const name = `owner-proxy-lesson-${lesson.id.toLowerCase()}`;
    const previous = await ensureSnapshot(
      scope,
      `${name}-old.md`,
      previousLine ?? "No principle line was present.",
      stop,
      fileJournal
    );
    const next = await ensureSnapshot(scope, `${name}-new.md`, publishedLine, stop, fileJournal);
    const reviewAsk = await publishReview(
      issue ? `/api/v1/issues/${issue}/asks` : `/api/v1/artifacts/${next.id}/asks`,
      issue ? `dispatch://${issue}` : next.ref,
      `Keep the learned principle in the principles file or restore the previous text?\n\n[Previous text](${previous.ref}) · [New text](${next.ref})`,
      lesson.owner,
      stop,
      [
        { label: "Keep", description: "Keep the new principle." },
        { label: "Revert", description: "Restore the previous text." },
      ]
    );
    if (!reviewAsk) throw new Error("The file review ask is missing");
    const receipt = { destination, publishedLine, previousLine, link: next.ref, reviewAsk };
    const outcome = await publishReviewedFile(
      { ...receipt, path: destination.path },
      lesson.owner,
      stop,
      fileJournal
    );
    if (outcome === "retired") return;
    return outcome === "owner_reverted" ? { ...receipt, ownerReverted: true } : receipt;
  }
  const { ref } = destination;
  let document = await learningArtifact(ref);
  let version = documentLessonVersion(document, lesson.id);
  if (version === undefined) {
    const current = await readDocumentText(learningDispatchGet, document.id, ref);
    if (current.markdown.split(/\r?\n/).includes(publishedLine))
      throw new Error("The principles document contains the lesson without a matching version");
    await stop();
    const op = previousLine
      ? { op: "replace", find: previousLine, with: publishedLine }
      : { op: "insert", after: "end", markdown: publishedLine };
    await captureCommand(
      [
        "dispatch",
        "doc-edit",
        "--ref",
        ref,
        "--precondition-json",
        JSON.stringify({ document: current.token }),
        "--ops-json-file",
        "-",
        "--summary",
        `Review owner principle ${lesson.id}`,
      ],
      { stdin: JSON.stringify([op]), timeoutMs: 30_000 }
    );
    document = await learningArtifact(ref);
    version = documentLessonVersion(document, lesson.id);
  }
  if (version === undefined)
    throw new Error("The principles document did not record the lesson edit");
  const ownerReverted = await documentLessonReverted(
    document,
    ref,
    version,
    publishedLine,
    lesson.owner
  );
  if (
    !ownerReverted &&
    !(await readDocumentText(learningDispatchGet, document.id, ref)).markdown
      .split(/\r?\n/)
      .includes(publishedLine)
  ) {
    throw new Error("The principles document did not read back");
  }
  const link = `${ref}@v${version}`;
  const reviewAsk = await publishReview(
    document.issue
      ? `/api/v1/issues/${document.issue}/asks`
      : `/api/v1/artifacts/${document.id}/asks`,
    document.issue ? `dispatch://${document.issue}` : ref,
    `Review the learned principle. Keep it if it reflects your answer, or restore the previous version if it does not.\n\n[Principles edit](${link})`,
    lesson.owner,
    stop,
    undefined,
    ownerReverted
  );
  return {
    destination,
    publishedLine,
    previousLine: lesson.previousLine,
    link,
    documentVersion: version,
    reviewAsk,
    ...(ownerReverted ? { ownerReverted: true } : {}),
  };
}
