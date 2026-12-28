import { type DispatchParser, isRefusal } from "./dispatch-blocks";
import type { Json } from "./replay-values";
import { actorOf, NotAnswered, parserRefused, refusal, type WriteRequest } from "./write-route";

const MARKDOWN = new TextDecoder("utf-8", { ignoreBOM: true });

const QUERIED_FIELDS = ["name", "summary", "actor", "precondition"] as const;

export type UploadInput = {
  readonly name: string;
  readonly summary: string | null;
  readonly precondition: Json | undefined;
  readonly actor: Json;
  readonly content:
    | { readonly markdown: string }
    | { readonly bytes: Uint8Array; readonly mime: string };
  readonly kind: string;
  readonly blank: boolean;
};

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
