import { readFile } from "node:fs/promises";
import { captureCommand, type DispatchGet, dispatchApiAnswer } from "./commands.ts";
import { asObject } from "./json.ts";
import { updatePrinciplesFile } from "./learning-file.ts";
import { type DirectDestination, type Lesson, type Owner, renderLesson } from "./learning-types.ts";
import { readDocumentText } from "./record-doc.ts";

export type DirectReceipt = {
  destination: DirectDestination;
  publishedLine: string;
  previousLine?: string;
  link: string;
  reviewAsk: string;
  documentVersion?: number;
};

export const learningDispatchGet: DispatchGet = async (path) => {
  const result = await captureCommand(["dispatch", "api", "--path", path], { timeoutMs: 30_000 });
  return dispatchApiAnswer(result.code, result.stdout, result.stderr);
};

function artifactLocation(ref: string) {
  const match =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/(?:artifact\/([A-Za-z0-9_.-]+)|(spec))$/.exec(ref);
  const key = match?.[1];
  if (!key) throw new Error("The principles document must be a live Dispatch document reference");
  const issue = key.includes("-") ? key : undefined;
  const path = `/api/v1/${issue ? "issues" : "projects"}/${key}/artifacts/${match[2] ?? match[3]}`;
  return { path, issue };
}

export async function learningArtifact(ref: string) {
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

async function ensureSnapshot(
  issue: string,
  name: string,
  content: string,
  stop: () => Promise<void>
) {
  const ref = `dispatch://${issue}/artifact/${name.replace(/\.md$/, "-md")}`;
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
      ["dispatch", "artifact", "--issue", issue, "--name", name, "--content-file", "-"],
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
  return ref;
}

async function ensureReviewAsk(
  parent: string,
  ref: string,
  question: string,
  owner: Owner,
  stop: () => Promise<void>,
  options?: { label: string; description: string }[]
) {
  const read = async () => {
    const response = await learningDispatchGet(`${parent}/asks?state=all`);
    const asks = asObject(response.body)?.asks ?? response.body;
    if (response.status !== 200 || !Array.isArray(asks))
      throw new Error(`Cannot read prior review asks for ${ref}`);
    return asks
      .map(asObject)
      .find(
        (ask) =>
          ask?.question === question &&
          String(ask.asked_of ?? ask.waiting_on_person ?? "").toLowerCase() ===
            owner.email.toLowerCase()
      );
  };
  let found = await read();
  if (!found) {
    await stop();
    await captureCommand(
      ["dispatch", "api", "--method", "POST", "--path", `${parent}/asks`, "--body-file", "-"],
      {
        stdin: JSON.stringify({ asked_of: owner.email, question, options }),
        timeoutMs: 30_000,
      }
    );
    found = await read();
  }
  if (typeof found?.id !== "string")
    throw new Error(`The owner review ask for ${ref} did not read back`);
  return `${ref}/ask/${found.id}`;
}

export async function publishDirect(
  destination: DirectDestination,
  lesson: Lesson,
  stop: () => Promise<void>
): Promise<DirectReceipt> {
  const publishedLine = renderLesson(lesson);
  const previousLine = lesson.previousLine;
  if (destination.kind === "file") {
    if (!/^[A-Z][A-Z0-9]*-\d+$/.test(lesson.issue))
      throw new Error("An outside-checkout file review needs a Dispatch issue");
    const name = `owner-proxy-lesson-${lesson.id.toLowerCase()}`;
    const previous = await ensureSnapshot(
      lesson.issue,
      `${name}-old.md`,
      previousLine ?? "No principle line was present.",
      stop
    );
    const link = await ensureSnapshot(lesson.issue, `${name}-new.md`, publishedLine, stop);
    await stop();
    await updatePrinciplesFile(destination.path, publishedLine, previousLine);
    if (!(await readFile(destination.path, "utf8")).split(/\r?\n/).includes(publishedLine))
      throw new Error("The principles file did not read back");
    const reviewAsk = await ensureReviewAsk(
      `/api/v1/issues/${lesson.issue}`,
      `dispatch://${lesson.issue}`,
      `Keep the learned principle in the principles file or restore the previous text?\n\n[Previous text](${previous}) · [New text](${link})`,
      lesson.owner,
      stop,
      [
        { label: "Keep", description: "Keep the new principle." },
        { label: "Revert", description: "Restore the previous text." },
      ]
    );
    return { destination, publishedLine, previousLine, link, reviewAsk };
  }
  const { ref } = destination;
  const before = await learningArtifact(ref);
  const doc = await readDocumentText(learningDispatchGet, before.id, ref);
  if (!doc.markdown.split(/\r?\n/).includes(publishedLine)) {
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
        JSON.stringify({ document: doc.token }),
        "--ops-json-file",
        "-",
        "--summary",
        `Review owner principle ${lesson.id}`,
      ],
      { stdin: JSON.stringify([op]), timeoutMs: 30_000 }
    );
  }
  return finishDocumentReview(destination, lesson, publishedLine, stop);
}

async function finishDocumentReview(
  destination: Extract<DirectDestination, { kind: "document" }>,
  lesson: Lesson,
  publishedLine: string,
  stop: () => Promise<void>
): Promise<DirectReceipt> {
  const { ref } = destination;
  const doc = await learningArtifact(ref);
  const version = doc.versions.findLast(
    (value) => value.summary === `Review owner principle ${lesson.id}`
  )?.number;
  if (
    version === undefined ||
    !(await readDocumentText(learningDispatchGet, doc.id, ref)).markdown
      .split(/\r?\n/)
      .includes(publishedLine)
  ) {
    throw new Error("The principles document did not read back");
  }
  const link = `${ref}@v${version}`;
  const reviewAsk = await ensureReviewAsk(
    doc.issue ? `/api/v1/issues/${doc.issue}` : `/api/v1/artifacts/${doc.id}`,
    doc.issue ? `dispatch://${doc.issue}` : ref,
    `Review the learned principle. Keep it if it reflects your answer, or restore the previous version if it does not.\n\n[Principles edit](${link})`,
    lesson.owner,
    stop
  );
  return {
    destination,
    publishedLine,
    previousLine: lesson.previousLine,
    link,
    documentVersion: version,
    reviewAsk,
  };
}
