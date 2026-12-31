import { asObject } from "./json.ts";
import { learningDispatchGet } from "./learning-dispatch-create.ts";
import type { Lesson } from "./learning-types.ts";

interface LearningDocument {
  id: string;
  versions: { number: number; authors: unknown; summary: unknown }[];
  issue?: string;
}

export interface ArtifactResponse {
  status: number;
  body: unknown;
}

export function artifactLocation(ref: string) {
  const match =
    /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/(?:artifact\/([A-Za-z0-9_.-]+)|(spec))$/.exec(ref);
  const key = match?.[1];
  if (!key) throw new Error("The principles document must be a live Dispatch document reference");
  const issue = key.includes("-") ? key : undefined;
  const collection = `/api/v1/${issue ? "issues" : "projects"}/${key}/artifacts`;
  return { collection, path: `${collection}/${match[2] ?? match[3]}`, issue };
}

export function readLearningDocument(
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
