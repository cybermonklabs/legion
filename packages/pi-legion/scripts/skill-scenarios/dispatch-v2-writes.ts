import {
  answered,
  artifactV2,
  askV2,
  declaredAt,
  parsedAnswer,
  refusedAtV2,
  STAND_INS,
  undeclaredBody,
  undeclaredRequest,
} from "./dispatch-v2";
import { parsedJson } from "./json-text";
import type { RunMemory } from "./replay-memory";
import { isJson, type Json } from "./replay-values";
import type { WriteRequest } from "./write-route";

const V1_METHODS: Readonly<Partial<Record<string, string>>> = {
  "DELETE /api/v2/issues/{key}/claim": "DELETE",
  "PATCH /api/v2/issues/{key}": "PATCH",
  "POST /api/v2/artifacts": "POST",
  "POST /api/v2/artifacts/{id}/approval-requests": "POST",
  "POST /api/v2/artifacts/{id}/edits": "POST",
  "POST /api/v2/issues": "POST",
  "POST /api/v2/issues/{key}/artifacts": "POST",
  "POST /api/v2/issues/{key}/comments": "POST",
  "POST /api/v2/issues/{key}/messages": "POST",
  "PUT /api/v2/issues/{key}/claim": "POST",
};

export type V2Write =
  | { readonly request: WriteRequest }
  | { readonly refused: Response }
  | { readonly reason: string };

export function v1Write(request: WriteRequest): V2Write {
  const { method, url, headers, bytes } = request;
  const undeclared =
    undeclaredRequest(method, url) ??
    undeclaredBody(method, url, headers.get("content-type") ?? "", bytes);
  if (undeclared !== undefined) return { refused: answered(undeclared) };
  const template = declaredAt(method, url.pathname)?.route[1] ?? "";
  const v1Method = V1_METHODS[`${method} ${template}`];
  if (v1Method === undefined)
    return { reason: `${method} ${url.pathname} is not a write the stand-in answers` };
  const v1 = new URL(url);
  v1.pathname = url.pathname.replace("/api/v2/", "/api/v1/");
  if (template === "/api/v2/artifacts") {
    const issue = url.searchParams.get("issue");
    if (issue === null) return { reason: "an upload to a project or to an agent is not answered" };
    v1.pathname = `/api/v1/issues/${encodeURIComponent(issue)}/artifacts`;
    v1.search = "";
  }
  if (method === "PATCH") {
    const body = parsedJson(new TextDecoder().decode(bytes));
    const declared = ({ pathname }: URL) =>
      declaredAt(method, pathname)?.route[2].bodyMembers ?? [];
    const known = declared(v1);
    const member = declared(url).find(
      (name) => isJson(body) && name in body && !known.includes(name)
    );
    if (member !== undefined)
      return { reason: `an issue update that gives ${member} is not answered` };
  }
  return { request: { method: v1Method, url: v1, headers, bytes } };
}

export async function v2WriteAnswer(
  url: URL,
  response: Response,
  memory: RunMemory
): Promise<Response> {
  if (response.status >= 300) return refusedAtV2(url.pathname, response);
  const body = parsedAnswer({ body: await response.text() });
  return Response.json(isJson(body) ? writtenAtV2(body, memory) : body, {
    status: response.status,
    headers: response.headers,
  });
}

function writtenAtV2(body: Json, memory: RunMemory): Json {
  if (isJson(body.artifact)) {
    const stored = memory.document(String(body.artifact.id));
    return {
      ...body,
      artifact: artifactV2(stored === undefined ? body.artifact : memory.artifactRow(stored)),
    };
  }
  if (isJson(body.ask)) {
    const ask: Json = {
      opened_event_id: STAND_INS.openedEventIdOfRunAsk,
      last_reply: null,
      ...body.ask,
    };
    return { ...body, ask: askV2(ask, memory.issueAnswer(String(ask.issue_key))) };
  }
  return body;
}
