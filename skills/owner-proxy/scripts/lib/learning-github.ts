import { asObject } from "./json.ts";
import {
  defaultBranch,
  fileEndpoint,
  github,
  githubFile,
  githubList,
  githubWrite,
  repository,
} from "./learning-github-api.ts";
import {
  findLearningPull,
  type GitHubReceipt,
  type LearningPull,
  learningBranch,
  learningMarker,
  ownerLogin,
  readGitHubPull,
  readLearningPullFile,
} from "./learning-github-review.ts";
import {
  type GitHubDestination,
  type Lesson,
  renderLesson,
  replacePrinciple,
} from "./learning-types.ts";
import { learningWebLink } from "./learning-web-link.ts";

export { checkGitHub, type GitHubReceipt } from "./learning-github-review.ts";

export class UnpublishedOnClosedPull extends Error {
  constructor(readonly number: number) {
    super(`Learning pull request ${number} closed before the new principle was visible`);
  }
}

export function githubLessonLine(lesson: Pick<Lesson, "line" | "answerLinks">) {
  return renderLesson({ ...lesson, answerLinks: lesson.answerLinks.map(learningWebLink) });
}

type LessonContent = Pick<Lesson, "line" | "answerLinks" | "answerLink" | "previousLine">;

function publicationLines(lesson: LessonContent) {
  const answerLinks = lesson.answerLink ? [lesson.answerLink] : lesson.answerLinks;
  const retainedLinks = lesson.answerLink
    ? lesson.answerLinks.filter(
        (link) =>
          link === lesson.answerLink ||
          lesson.previousLine?.includes(`[Owner answer](${learningWebLink(link)})`)
      )
    : lesson.answerLinks;
  return {
    answerLinks,
    retainedLinks,
    withPrevious: githubLessonLine({ line: lesson.line, answerLinks: retainedLinks }),
    ownLine: githubLessonLine({ line: lesson.line, answerLinks }),
  };
}

export async function readPublishedGitHubLesson(
  destination: GitHubDestination,
  pull: LearningPull,
  lesson: LessonContent
): Promise<GitHubReceipt | undefined> {
  const { answerLinks, retainedLinks, ownLine, withPrevious } = publicationLines(lesson);
  const file = await readLearningPullFile(destination, pull);
  const lines = file?.text.split(/\r?\n/) ?? [];
  const exact = lines.includes(withPrevious)
    ? withPrevious
    : lines.includes(ownLine)
      ? ownLine
      : undefined;
  if (!exact) return;
  return {
    destination,
    number: pull.number,
    link: `https://github.com/${destination.repo}/pull/${pull.number}`,
    publishedLine: exact,
    answerLinks: exact === withPrevious ? retainedLinks : answerLinks,
  };
}

export async function publishGitHub(
  destination: GitHubDestination,
  lesson: Lesson,
  stop: () => Promise<void>
): Promise<GitHubReceipt> {
  const root = repository(destination.repo);
  const branch = learningBranch(lesson.id);
  const { answerLinks, retainedLinks, withPrevious, ownLine } = publicationLines(lesson);
  let pull = await findLearningPull(destination.repo, lesson.id, lesson.owner);
  const refresh = () =>
    pull
      ? readGitHubPull(destination.repo, pull.number)
      : findLearningPull(destination.repo, lesson.id, lesson.owner);
  const verify = async (review: LearningPull): Promise<GitHubReceipt> => {
    const receipt = await readPublishedGitHubLesson(destination, review, lesson);
    if (receipt) return receipt;
    if (review.state === "closed") throw new UnpublishedOnClosedPull(review.number);
    throw new Error("The proposed principle did not read back from its GitHub pull request head");
  };
  if (pull?.state === "closed") return verify(pull);
  const guardOpenPull = async () => {
    await stop();
    pull = await refresh();
    if (pull?.state === "closed") throw new UnpublishedOnClosedPull(pull.number);
  };
  try {
    const base = await defaultBranch(destination.repo);
    const refPath = `${root}/git/ref/heads/${encodeURIComponent(branch)}`;
    if (!(await github(refPath, true))) {
      const baseRef = asObject(await github(`${root}/git/ref/heads/${encodeURIComponent(base)}`));
      const sha = asObject(baseRef?.object)?.sha;
      if (typeof sha !== "string")
        throw new Error("GitHub did not return the learning branch base");
      try {
        await githubWrite(
          `${root}/git/refs`,
          "POST",
          { ref: `refs/heads/${branch}`, sha },
          guardOpenPull
        );
      } catch (error) {
        if (!(await github(refPath, true))) throw error;
      }
    }
    const file = await githubFile(destination, branch, destination.path === "ARCHITECTURE.md");
    const text = file?.text ?? "# Architecture\n\n## Design principles\n";
    const lines = text.split(/\r?\n/);
    const previous =
      lesson.previousLine && lines.includes(lesson.previousLine) ? lesson.previousLine : undefined;
    const publishedLine = previous || lines.includes(withPrevious) ? withPrevious : ownLine;
    const next = replacePrinciple(text, publishedLine, previous);
    if (next !== text) {
      await githubWrite(
        fileEndpoint(destination),
        "PUT",
        {
          branch,
          sha: file?.sha,
          message: "Record an owner principle",
          content: Buffer.from(next).toString("base64"),
        },
        guardOpenPull
      );
    }
    if (!pull) {
      const readback = await githubFile(destination, branch);
      if (!readback?.text.split(/\r?\n/).includes(publishedLine))
        throw new Error("The proposed principle did not read back from its GitHub branch");
      const links = publishedLine === withPrevious ? retainedLinks : answerLinks;
      const body = `${learningMarker(lesson.id)}\n\nReview the proposed principle in \`${destination.path}\`.\n\n${links.map(learningWebLink).join("\n")}`;
      try {
        await githubWrite(
          `${root}/pulls`,
          "POST",
          { head: branch, base, title: "Review an owner principle", body },
          stop
        );
      } catch (error) {
        pull = await refresh();
        if (!pull) throw error;
      }
    }
    pull = await refresh();
    if (!pull) throw new Error("The learning pull request did not read back");
    const receipt = await verify(pull);
    if (pull.state === "closed") return receipt;
    const prPath = `${root}/pulls/${receipt.number}`;
    const requested = asObject(await github(`${prPath}/requested_reviewers`))?.users;
    if (!Array.isArray(requested))
      throw new Error("Could not read the learning pull request's requested reviewers");
    const head = asObject(pull.head)?.sha;
    const reviewed = (await githubList(`${prPath}/reviews`)).some(
      (review) =>
        typeof head === "string" &&
        review.commit_id === head &&
        (review.state === "APPROVED" ||
          review.state === "CHANGES_REQUESTED" ||
          review.state === "COMMENTED") &&
        ownerLogin(review.user, lesson.owner)
    );
    if (!reviewed && !requested.some((user) => ownerLogin(user, lesson.owner))) {
      await githubWrite(
        `${prPath}/requested_reviewers`,
        "POST",
        { reviewers: [lesson.owner.github] },
        guardOpenPull
      );
      const check = asObject(await github(`${prPath}/requested_reviewers`))?.users;
      if (!Array.isArray(check) || !check.some((user) => ownerLogin(user, lesson.owner))) {
        throw new Error("The owner review request did not read back");
      }
    }
    return receipt;
  } catch (error) {
    pull = await refresh();
    if (pull?.state === "closed") return verify(pull);
    throw error;
  }
}
