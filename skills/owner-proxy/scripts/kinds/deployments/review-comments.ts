import { stringField } from "../../lib/json.ts";
import { type DeploymentReads, positiveId } from "./api.ts";
import type { ReviewEvidence } from "./reviews.ts";

export async function pullComments(
  api: DeploymentReads,
  pr: { number: number; link: string; author: string },
  output: ReviewEvidence
): Promise<void> {
  const owner = api.config.owner.github.toLowerCase();
  for (const [endpoint, fragment] of [
    [`/issues/${pr.number}/comments`, "issuecomment"],
    [`/pulls/${pr.number}/comments`, "discussion_r"],
  ] as const) {
    for (const comment of await api.pages(`${endpoint}?per_page=100`)) {
      const actor = stringField(comment.user, "login").toLowerCase();
      const body = stringField(comment, "body");
      if (!body || (actor !== owner && actor !== pr.author)) continue;
      const id = positiveId(comment.id);
      if (!id)
        throw new Error(`GitHub returned an unidentified comment on pull request ${pr.number}`);
      const link = `${pr.link}#${fragment}${id}`;
      if (actor === pr.author)
        output.arguments.push({ source: link, id: `${fragment}/${id}`, field: "body", text: body });
      else output.ownerWords.push({ link, quote: body });
    }
  }
}
