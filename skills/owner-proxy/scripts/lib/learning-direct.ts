import { readFile } from "node:fs/promises";
import { captureCommand } from "./commands.ts";
import { asObject } from "./json.ts";
import { updatePrinciplesFile } from "./learning-file.ts";
import { revertFileIfRequested } from "./learning-file-review.ts";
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

export { learningDispatchGet } from "./learning-review-ask.ts";

function artifactLocation(ref: string) {
  const match =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/(?:artifact\/([A-Za-z0-9_.-]+)|(spec))$/.exec(ref);
  const key = match?.[1];
  if (!key) throw new Error("The principles document must be a live Dispatch document reference");
  const issue = key.includes("-") ? key : undefined;
  const path = `/api/v1/${issue ? "issues" : "projects"}/${key}/artifacts/${match[2] ?? match[3]}`;
  return { path, issue };
}

export async function learningArtifact(ref: string): Promise<LearningDocument> {
  const { path, issue } = artifactLocation(ref);
  const result = await learningDispatchGet(path);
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

async function ensureSnapshot(
  scope: string,
  name: string,
  content: string,
  stop: () => Promise<void>
) {
  const ref = `dispatch://${scope}/artifact/${name.replace(/\.md$/, "-md")}`;
  const { path: route } = artifactLocation(ref);
  const first = await learningDispatchGet(route);
  if (first.status !== 200) {
    if (
      first.status !== 404 &&
      !String(asObject(first.body)?.error).startsWith("ARTIFACT_NOT_FOUND:")
    ) {
      throw new Error(`Cannot read the review snapshot ${ref}`);
    }
    await stop();
    await captureCommand(
      [
        "dispatch",
        "artifact",
        scope.includes("-") ? "--issue" : "--project",
        scope,
        "--name",
        name,
        "--content-file",
        "-",
      ],
      {
        stdin: content,
        timeoutMs: 30_000,
      }
    );
  }
  const document = await learningArtifact(ref);
  if (
    !(await readDocumentText(learningDispatchGet, document.id, ref)).markdown.includes(
      content.trim()
    )
  ) {
    throw new Error(`The review snapshot ${ref} did not read back`);
  }
  return { ref, id: document.id };
}

export async function publishUnverifiedReview(
  lesson: Lesson,
  stop: () => Promise<void>,
  publishReview: ReviewPublisher
): Promise<DirectReceipt> {
  const issue = /^[A-Z][A-Z0-9]*-\d+$/.test(lesson.issue) ? lesson.issue : undefined;
  if (!issue && !/^[A-Z][A-Z0-9]*$/.test(lesson.project))
    throw new Error("An unverified lesson review needs a Dispatch issue or project");
  const publishedLine = renderLesson(lesson);
  const snapshot = await ensureSnapshot(
    issue ?? lesson.project,
    `owner-proxy-lesson-${lesson.id.toLowerCase()}-unverified.md`,
    `# Unverified principle\n\n${publishedLine}`,
    stop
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
  publishReview: ReviewPublisher
): Promise<DirectReceipt> {
  const publishedLine = renderLesson(lesson);
  const previousLine = lesson.previousLine;
  if (destination.kind === "file") {
    const issue = /^[A-Z][A-Z0-9]*-\d+$/.test(lesson.issue) ? lesson.issue : undefined;
    if (!issue && !/^[A-Z][A-Z0-9]*$/.test(lesson.project))
      throw new Error("An outside-checkout file review needs a Dispatch issue or project");
    const scope = issue ?? lesson.project;
    const name = `owner-proxy-lesson-${lesson.id.toLowerCase()}`;
    const previous = await ensureSnapshot(
      scope,
      `${name}-old.md`,
      previousLine ?? "No principle line was present.",
      stop
    );
    const next = await ensureSnapshot(scope, `${name}-new.md`, publishedLine, stop);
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
    if (await revertFileIfRequested(destination.path, receipt, lesson.owner, stop))
      return { ...receipt, ownerReverted: true };
    await stop();
    await updatePrinciplesFile(destination.path, publishedLine, previousLine);
    const written = await readFile(destination.path, "utf8");
    if (await revertFileIfRequested(destination.path, receipt, lesson.owner, stop))
      return { ...receipt, ownerReverted: true };
    if (!written.split(/\r?\n/).includes(publishedLine))
      throw new Error("The principles file did not read back");
    return receipt;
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
