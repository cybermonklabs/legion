/**
 * An upload's fields, as the Dispatch replay stand-in's upload route (replay-writes.ts `#upload`)
 * reads them from the request (`uploadInput`): from its JSON body (`dispatch artifact --content`,
 * `--content-file`) or its multipart form (`--path`), with the kind of what it carries.
 */
import { type DispatchParser, isRefusal } from "./dispatch-blocks";
import type { Json } from "./replay-values";
import { actorOf, NotAnswered, parserRefused, refusal, type WriteRequest } from "./write-route";

/** A Markdown upload's text as Go's string of its bytes holds it, a leading U+FEFF kept. */
const MARKDOWN = new TextDecoder("utf-8", { ignoreBOM: true });

/** The fields a served multipart reader may read with http.Request.FormValue
 *  (api/artifacts.go multipartArtifactUpload, multipartJSONField), which takes a value the URL's
 *  query names ahead of the form's own. Only a reader declaring uploadPrecondition reads it. */
const QUERIED_FIELDS = ["name", "summary", "actor", "precondition"] as const;

/** An upload's fields, from its JSON body or its multipart form (`uploadInput`). */
export type UploadInput = {
  readonly name: string;
  /** The summary Dispatch stores with the version, null where it stores none: where the upload
   *  names none or one that is blank once trimmed (api/artifacts.go uploadArtifact). */
  readonly summary: string | null;
  /** The precondition the served reader decoded, undefined where the upload names none or the
   *  served input declares none (`declares.uploadPrecondition`). */
  readonly precondition: Json | undefined;
  readonly actor: Json;
  readonly content:
    | { readonly markdown: string }
    | { readonly bytes: Uint8Array; readonly mime: string };
  /** What Dispatch's own artifactKind stores the upload as: `doc`, `image` or `file`. */
  readonly kind: string;
  readonly blank: boolean;
};

/** An upload's fields as the upload route reads them before it stores the upload (replay-writes.ts
 *  `#upload`): by Dispatch's own reader (dispatch-blocks.ts `readUpload`), whose refusal is the
 *  route's, then its name, refused where it is blank, its size, refused past the route's blob
 *  bound, its content type, refused where Go does not parse it, and the text artifactKind then
 *  reads (api/artifacts.go storeUpload): a markdown document's text or a file's or an image's
 *  declared type, refused by Dispatch's own refusal before its bytes become Markdown. A multipart
 *  upload whose query names a field Dispatch reads ahead of the form's (QUERIED_FIELDS) is not
 *  answered (NotAnswered), since its fields are not the form's alone; nor is an upload whose text
 *  the parser's commit refuses in its upload handler by no function of its own
 *  (DOCUMENT_TEXT_GLUE). */
export async function uploadInput(
  request: WriteRequest,
  parser: DispatchParser
): Promise<UploadInput> {
  const takesPrecondition = parser.build.declares.uploadPrecondition;
  const type = request.headers.get("content-type") ?? "";
  const read = parser.readUpload(type, request.bytes, request.url.search.slice(1));
  if (read.multipart) {
    const queried = QUERIED_FIELDS.find(
      (name) => (name !== "precondition" || takesPrecondition) && request.url.searchParams.has(name)
    );
    if (queried !== undefined)
      throw new NotAnswered(
        `a multipart upload whose query names ${queried}, which Dispatch's form reads ahead of the form's own field`
      );
  }
  const input = read.upload;
  if (isRefusal(input)) throw parserRefused(input);
  if (input.name === "") throw refusal(400, "INVALID_ARTIFACT", "artifact name is required");
  if (input.sizeRefusal !== null) throw parserRefused(input.sizeRefusal);
  if (input.stored === null)
    throw refusal(400, "INVALID_ARTIFACT", "invalid artifact content type");
  if (input.handlerRefusesText)
    throw new NotAnswered(
      `the upload of ${input.name} holds text that the Dispatch the case's parser was built from refuses in its upload handler, by no function the parser can call`
    );
  if (input.textRefusal !== null) throw parserRefused(input.textRefusal);
  const bytes = Buffer.from(input.content ?? "", "base64");
  const { kind, type: mime } = input.stored;
  return {
    name: input.name,
    summary: input.summary || null,
    precondition: takesPrecondition ? (input.precondition ?? undefined) : undefined,
    actor: actorOf(input),
    content: kind === "doc" ? { markdown: MARKDOWN.decode(bytes) } : { bytes, mime },
    kind,
    blank: input.blank,
  };
}
