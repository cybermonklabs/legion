import { expect, test } from "bun:test";
import * as Y from "yjs";

import { documentClients, ofAnotherHistory } from "../src/parking";
import { browserDoc, paragraphText, serverWith, typeInto } from "./pending-fixture";

function edited(clientId: number, base: Y.Doc, change: (doc: Y.Doc) => void): Y.Doc {
  const doc = browserDoc(clientId, base);
  change(doc);
  return doc;
}

const server = serverWith("shared", 100);
const rewritten = serverWith("shared", 200);

const CASES: { name: string; doc: Y.Doc; copy: Y.Doc; another: boolean }[] = [
  {
    another: false,
    copy: edited(8, server, (doc) => typeInto(doc, " edited")),
    doc: browserDoc(7, server),
    name: "a clone with an edit",
  },
  {
    another: false,
    copy: edited(8, server, (doc) => paragraphText(doc).delete(0, "shared".length)),
    doc: browserDoc(7, server),
    name: "a clone whose shared text was deleted",
  },
  {
    another: true,
    copy: edited(8, server, (doc) => typeInto(doc, " edited")),
    doc: browserDoc(7, rewritten),
    name: "the same text written into a new document",
  },
  {
    another: true,
    copy: edited(7, server, (doc) => typeInto(doc, " edited")),
    doc: edited(7, rewritten, (doc) => typeInto(doc, " typed here")),
    name: "a copy that shares only the document's own client",
  },
  {
    another: false,
    copy: edited(8, server, (doc) => typeInto(doc, " edited")),
    doc: new Y.Doc(),
    name: "an empty document",
  },
  {
    another: false,
    copy: edited(8, server, (doc) => typeInto(doc, " edited")),
    doc: serverWith("typed here", 7),
    name: "a document that holds only its own client",
  },
  {
    another: false,
    copy: new Y.Doc(),
    doc: browserDoc(7, server),
    name: "an empty copy",
  },
];

test.each(CASES)("$name: of another history is $another", ({ another, copy, doc }) => {
  expect(ofAnotherHistory(documentClients(doc), Y.encodeStateAsUpdate(copy))).toBe(another);
});
