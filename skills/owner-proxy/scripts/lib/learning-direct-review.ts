import { readFile } from "node:fs/promises";
import { asObject } from "./json.ts";
import { type DirectReceipt, learningArtifact, learningDispatchGet } from "./learning-direct.ts";
import { updatePrinciplesFile } from "./learning-file.ts";
import type { Owner, ReviewState } from "./learning-types.ts";
import { readDocumentText } from "./record-doc.ts";

export async function checkDirect(
  receipt: DirectReceipt,
  owner: Owner,
  stop: () => Promise<void>
): Promise<ReviewState> {
  if (receipt.destination.kind === "file") {
    const id = /\/ask\/([a-f0-9-]+)$/i.exec(receipt.reviewAsk)?.[1];
    if (!id) throw new Error("The file review ask reference is invalid");
    const response = await learningDispatchGet(`/api/v1/asks/${id}`);
    const ask = asObject(asObject(response.body)?.ask);
    if (response.status !== 200 || !ask)
      throw new Error(`Could not read file review ${receipt.reviewAsk}`);
    const answer = asObject(ask.answer);
    if (
      ask.state !== "answered" ||
      answer?.user !== owner.email ||
      answer.act ||
      !Array.isArray(answer.selected)
    )
      return { state: "active" };
    if (answer.selected.length !== 1 || answer.selected[0] !== "Revert") return { state: "active" };
    await stop();
    await updatePrinciplesFile(
      receipt.destination.path,
      receipt.publishedLine,
      receipt.previousLine,
      true
    );
    if (
      (await readFile(receipt.destination.path, "utf8"))
        .split(/\r?\n/)
        .includes(receipt.publishedLine)
    ) {
      throw new Error("The reverted principle remained in the file");
    }
    return { state: "retired", reason: "owner_reverted_file" };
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
