import { Doc, type Transaction } from "yjs";

export function createProofDoc(options?: ConstructorParameters<typeof Doc>[0]): Doc {
  const doc = new Doc(options);
  doc.on("afterTransaction", (transaction: Transaction) => {
    transaction._needFormattingCleanup = false;
  });
  return doc;
}
