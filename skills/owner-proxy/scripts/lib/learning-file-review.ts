import { readFile } from "node:fs/promises";
import { asObject } from "./json.ts";
import { updatePrinciplesFile } from "./learning-file.ts";
import { learningDispatchGet } from "./learning-review-ask.ts";
import type { Owner } from "./learning-types.ts";

type FileReview = { publishedLine: string; previousLine?: string; reviewAsk: string };

export async function restoreReviewedFile(
  path: string,
  { publishedLine, previousLine }: Pick<FileReview, "publishedLine" | "previousLine">,
  stop: () => Promise<void>
) {
  if (!(await readFile(path, "utf8")).split(/\r?\n/).includes(publishedLine)) return;
  await stop();
  await updatePrinciplesFile(path, publishedLine, previousLine, true);
  if ((await readFile(path, "utf8")).split(/\r?\n/).includes(publishedLine))
    throw new Error("The reverted principle remained in the file");
}

export async function revertFileIfRequested(
  path: string,
  { publishedLine, previousLine, reviewAsk }: FileReview,
  owner: Owner,
  stop: () => Promise<void>
): Promise<boolean> {
  const id = /\/ask\/([a-f0-9-]+)$/i.exec(reviewAsk)?.[1];
  if (!id) throw new Error("The file review ask reference is invalid");
  const response = await learningDispatchGet(`/api/v1/asks/${id}`);
  const ask = asObject(asObject(response.body)?.ask);
  if (response.status !== 200 || !ask) throw new Error(`Could not read file review ${reviewAsk}`);
  const answer = asObject(ask.answer);
  if (
    ask.state !== "answered" ||
    typeof answer?.user !== "string" ||
    answer.user.toLowerCase() !== owner.email.toLowerCase() ||
    answer.act ||
    !Array.isArray(answer.selected) ||
    answer.selected.length !== 1 ||
    answer.selected[0] !== "Revert"
  ) {
    return false;
  }
  await restoreReviewedFile(path, { publishedLine, previousLine }, stop);
  return true;
}
