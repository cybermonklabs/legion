import { type DirectReceipt, documentLessonReverted, learningArtifact } from "./learning-direct.ts";
import { revertFileIfRequested } from "./learning-file-review.ts";
import type { Owner, ReviewState } from "./learning-types.ts";

export async function checkDirect(
  receipt: DirectReceipt,
  owner: Owner,
  stop: () => Promise<void>
): Promise<ReviewState> {
  if (receipt.destination.kind === "file") {
    if (!receipt.reviewAsk) throw new Error("The learned file edit has no review ask");
    return (await revertFileIfRequested(
      receipt.destination.path,
      { ...receipt, reviewAsk: receipt.reviewAsk },
      owner,
      stop
    ))
      ? { state: "retired", reason: "owner_reverted_file" }
      : { state: "active" };
  }
  const { ref } = receipt.destination;
  if (receipt.documentVersion === undefined)
    throw new Error("The learned document edit has no version");
  const document = await learningArtifact(ref);
  return (await documentLessonReverted(
    document,
    ref,
    receipt.documentVersion,
    receipt.publishedLine,
    owner
  ))
    ? { state: "retired", reason: "owner_reverted_document" }
    : { state: "active" };
}
