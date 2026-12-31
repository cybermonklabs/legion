import { captureCommand } from "./commands.ts";
import { learningDispatchGet } from "./learning-dispatch-create.ts";
import {
  documentLessonReverted,
  documentLessonVersion,
  learningArtifact,
} from "./learning-document.ts";
import { type FileReviewJournal, publishReviewedFile } from "./learning-file-review.ts";
import type { ReviewPublisher } from "./learning-review-ask.ts";
import { ensureSnapshot } from "./learning-snapshot.ts";
import { type DirectDestination, type Lesson, renderLesson } from "./learning-types.ts";
import { readDocumentText } from "./record-doc.ts";

export { learningDispatchGet } from "./learning-dispatch-create.ts";
export {
  documentLessonReverted,
  documentLessonVersion,
  learningArtifact,
} from "./learning-document.ts";

export type DirectReceipt = {
  destination: DirectDestination;
  publishedLine: string;
  previousLine?: string;
  link: string;
  reviewAsk?: string;
  documentVersion?: number;
  ownerReverted?: true;
};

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
