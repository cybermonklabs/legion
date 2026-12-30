import { asObject } from "./json.ts";
import { type DirectReceipt, learningArtifact, learningDispatchGet } from "./learning-direct.ts";
import { revertFileIfRequested } from "./learning-file-review.ts";
import type { Owner, ReviewState } from "./learning-types.ts";
import { readDocumentText } from "./record-doc.ts";

export async function checkDirect(
  receipt: DirectReceipt,
  owner: Owner,
  stop: () => Promise<void>
): Promise<ReviewState> {
  if (receipt.destination.kind === "file") {
    return (await revertFileIfRequested(receipt.destination.path, receipt, owner, stop))
      ? { state: "retired", reason: "owner_reverted_file" }
      : { state: "active" };
  }
  const { ref } = receipt.destination;
  const document = await learningArtifact(ref);
  const current = await readDocumentText(learningDispatchGet, document.id, ref);
  if (current.markdown.split(/\r?\n/).includes(receipt.publishedLine)) return { state: "active" };
  if (receipt.documentVersion === undefined)
    throw new Error("The learned document edit has no version");
  let hadLine = true;
  for (const version of document.versions.filter(
    (entry) => entry.number > (receipt.documentVersion ?? Infinity)
  )) {
    const response = await learningDispatchGet(
      `/api/v1/artifacts/${document.id}/versions/${version.number}`
    );
    const markdown = asObject(response.body)?.markdown;
    if (response.status !== 200 || typeof markdown !== "string")
      throw new Error(`Cannot read ${ref}@v${version.number}`);
    const stillPresent = markdown.split(/\r?\n/).includes(receipt.publishedLine);
    if (
      hadLine &&
      !stillPresent &&
      Array.isArray(version.authors) &&
      version.authors.some((value) => {
        const actor = asObject(value);
        return actor?.kind === "user" && actor.id === owner.email && !actor.act;
      })
    )
      return { state: "retired", reason: "owner_reverted_document" };
    hadLine = stillPresent;
  }
  return { state: "active" };
}
