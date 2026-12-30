import { type DirectReceipt, documentLessonReverted, learningArtifact } from "./learning-direct.ts";
import type { Owner, ReviewState } from "./learning-types.ts";

export async function checkDirect(receipt: DirectReceipt, owner: Owner): Promise<ReviewState> {
  if (receipt.destination.kind !== "document")
    throw new Error("File reviews must use the file transaction");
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
