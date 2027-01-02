import { type DocumentJSON, documentFromJSON } from "./document-json.js";
import type { Counts } from "./markdown-counts.js";
import type { ServerText } from "./server-text.js";
import {
  type ChangedStretch,
  type Inside,
  readStretch,
  type StoredStretch,
  writeStretches,
} from "./stretch.js";

export interface SentStretch {
  readonly line: DocumentJSON;
  readonly markdown: string;
  readonly inside: Inside;
  readonly footnotes?: readonly string[];
  readonly sent: string;
}

export interface UploadStretchesRequest {
  readonly op: "upload stretches";
  readonly paragraphs: readonly (readonly SentStretch[])[];
}

export interface UploadedStretch {
  readonly line: unknown;
  readonly markdown: string;
  readonly counts: { readonly before: Counts; readonly after: Counts };
}

export interface UploadStretchesAnswer {
  readonly paragraphs: readonly (readonly UploadedStretch[] | null)[];
}

function uploadParagraph(
  text: ServerText,
  stretches: readonly SentStretch[]
): readonly UploadedStretch[] | null {
  const changed: ChangedStretch[] = [];
  for (const { line, markdown, inside, footnotes, sent } of stretches) {
    const own = documentFromJSON(text.editor.schema, line);
    const stored: StoredStretch = { line: own, markdown, inside, footnotes };
    const words = readStretch(text, stored, sent);
    if (words === undefined) return null;
    changed.push({ stored, words });
  }
  const written = writeStretches(text, changed);
  if (written === undefined) return null;
  return written.map(({ line, markdown }, at) => ({
    line: line.toJSON(),
    markdown,
    counts: {
      before: text.countsOf(changed[at].stored.markdown, "inside"),
      after: text.countsOf(markdown, "inside"),
    },
  }));
}

export function uploadStretches(
  text: ServerText,
  { paragraphs }: UploadStretchesRequest
): UploadStretchesAnswer {
  return { paragraphs: paragraphs.map((stretches) => uploadParagraph(text, stretches)) };
}
