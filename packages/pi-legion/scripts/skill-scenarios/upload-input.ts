/**
 * An upload's fields, as the Dispatch replay stand-in's upload route (replay-writes.ts `#upload`)
 * reads them from the request (`uploadInput`): from its JSON body (`dispatch artifact --content`,
 * `--content-file`) or its multipart form (`--path`), with the kind of what it carries.
 */
import { goBlankPattern, goTrimSpace } from "@legion/contracts/go-blank";
import type { DispatchParser } from "./dispatch-blocks";
import { parsedJson } from "./json-text";
import { isJson, type Json, text } from "./replay-values";
import {
  actorOf,
  jsonBody,
  NotAnswered,
  refusal,
  UNKNOWN_ACTOR,
  type WriteRequest,
} from "./write-route";

/** The leading bytes of a picture Dispatch stores as an image (PNG, JPEG, GIF, WebP). */
function isPicture(bytes: Uint8Array): boolean {
  const starts = (...prefix: number[]) => prefix.every((byte, index) => bytes[index] === byte);
  return (
    starts(0x89, 0x50, 0x4e, 0x47) ||
    starts(0xff, 0xd8, 0xff) ||
    starts(0x47, 0x49, 0x46, 0x38) ||
    (starts(0x52, 0x49, 0x46, 0x46) && String.fromCharCode(...bytes.subarray(8, 12)) === "WEBP")
  );
}

/** The fields of a multipart upload Dispatch reads with http.Request.FormValue
 *  (api/artifacts.go multipartArtifactUpload, multipartJSONField), which takes a value the URL's
 *  query names ahead of the form's own. */
const QUERIED_FIELDS = ["name", "summary", "actor", "precondition"] as const;

/** An upload's fields, from its JSON body or its multipart form (`uploadInput`). */
export type UploadInput = {
  readonly name: string;
  /** The summary Dispatch stores with the version, null where it stores none: where the upload
   *  names none or one that is blank once trimmed (api/artifacts.go uploadArtifact). */
  readonly summary: string | null;
  readonly precondition: unknown;
  readonly actor: Json;
  readonly content:
    | { readonly markdown: string }
    | { readonly bytes: Uint8Array; readonly mime: string };
  readonly kind: string;
  readonly blank: boolean;
};

/** An upload's fields, from its JSON body or multipart form (replay-writes.ts `#upload`); a
 *  multipart upload whose query names a field Dispatch reads ahead of the form's (QUERIED_FIELDS)
 *  is not answered (NotAnswered), since its fields are not the form's alone. */
export async function uploadInput(
  request: WriteRequest,
  parser: DispatchParser
): Promise<UploadInput> {
  const type = request.headers.get("content-type") ?? "";
  if (type.startsWith("multipart/form-data")) {
    const queried = QUERIED_FIELDS.find((name) => request.url.searchParams.has(name));
    if (queried !== undefined)
      throw new NotAnswered(
        `a multipart upload whose query names ${queried}, which Dispatch's form reads ahead of the form's own field`
      );
    const form = await new Response(request.bytes, {
      headers: { "content-type": type },
    }).formData();
    const file = form.get("file");
    const field = (name: string) => {
      const value = form.get(name);
      return typeof value === "string" ? value : undefined;
    };
    const actor = parsedJson(field("actor") ?? "");
    const precondition = field("precondition");
    if (!(file instanceof Blob))
      throw refusal(400, "ARTIFACT_INPUT", "a multipart upload carries its file in the part file");
    const bytes = new Uint8Array(await file.arrayBuffer());
    const mime = file.type || "application/octet-stream";
    const markdown = mime.startsWith("text/markdown");
    const decoded = markdown ? new TextDecoder().decode(bytes) : undefined;
    return {
      name: goTrimSpace(field("name") ?? ""),
      summary: goTrimSpace(field("summary") ?? "") || null,
      precondition: precondition === undefined ? undefined : parsedJson(precondition),
      actor: isJson(actor) ? actor : UNKNOWN_ACTOR,
      content: decoded === undefined ? { bytes, mime } : { markdown: decoded },
      kind: markdown ? "doc" : isPicture(bytes) ? "image" : "file",
      blank: false,
    };
  }
  const body = jsonBody(parser, "POST /api/v1/issues/{key}/artifacts", request.bytes);
  const content = text(body.content);
  return {
    name: goTrimSpace(text(body.name) ?? ""),
    summary: goTrimSpace(text(body.summary) ?? "") || null,
    precondition: body.precondition ?? undefined,
    actor: actorOf(body),
    content: { markdown: content ?? "" },
    kind: "doc",
    blank: content === undefined || goBlankPattern.test(content),
  };
}
