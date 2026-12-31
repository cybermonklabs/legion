import { asObject, stringField } from "../../lib/json.ts";
import { githubReadError } from "../github/transport.ts";
import { type DeploymentReads, listEntries, positiveId } from "./api.ts";
import { unreadable } from "./candidate-gate.ts";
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
    try {
      for await (const { body, path } of api.paginate(`${endpoint}?per_page=100`)) {
        try {
          for (const entry of listEntries(body, "pull request comments")) {
            const comment = asObject(entry);
            const actor = stringField(comment?.user, "login").toLowerCase();
            const id = positiveId(comment?.id);
            if (!comment || !actor || !id || typeof comment.body !== "string") {
              output.readErrors.push(
                unreadable(endpoint, githubReadError(path, "returned an invalid comment"))
              );
              continue;
            }
            if (!comment.body || (actor !== owner && actor !== pr.author)) continue;
            const link = `${pr.link}#${fragment}${id}`;
            if (actor === pr.author) {
              output.arguments.push({
                source: link,
                id: `${fragment}/${id}`,
                field: "body",
                text: comment.body,
              });
            } else output.ownerWords.push({ link, quote: comment.body });
          }
        } catch (error) {
          output.readErrors.push(unreadable(endpoint, githubReadError(path, error)));
        }
      }
    } catch (error) {
      output.readErrors.push(unreadable(endpoint, error));
    }
  }
}
