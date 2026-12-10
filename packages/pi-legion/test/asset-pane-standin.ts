// The stand-in of the asset row of extensions/legion-one-module-omp.test.ts: one server that is a
// Legion pane's model gateway, its Envoy listener, and the Dispatch its real `dispatch` CLI and
// AskGate call. That Dispatch holds one issue, DSP-1, with no document until the pane uploads
// brief.md; it then holds the document the upload sent, cut into one block per paragraph
// (`b-1`, `b-2`, ...), and takes a retype of one of those blocks into an ask. Each Dispatch answer
// is typed by its route's generated OpenAPI type in `@legion/contracts`, so every member the CLI
// or AskGate reads is spelled as Dispatch spells it. Every request is recorded in the order the
// server took it, with its method, query and `User-Agent`, so a case tells which client sent what,
// and when.
import { chmod, mkdir, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type {
  Artifact,
  ArtifactBlock,
  ArtifactText,
  ArtifactUploadResponse,
  AskWithTrees,
  EditArtifactResponse,
  GraphReferences,
  IssueDetails,
  MarkdownRoundTripResponse,
  Version,
  WhoamiAgent,
} from "@legion/contracts";
import {
  type Cleanup,
  deliveryFor,
  type Request,
  serveStandin,
} from "@legion/pi-shared/test/omp-harness";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { z } from "zod";

/** The checkout this module is in: packages/pi-legion/test is three directories below its root. */
export const CHECKOUT_ROOT = path.resolve(import.meta.dir, "..", "..", "..");

/** The real `dispatch` CLI's entry, which the pane runs from source (`writeDispatchShim`). */
const CLI_ENTRY = path.join(CHECKOUT_ROOT, "packages", "envoy-client", "bin", "dispatch.ts");

/** The issue the stand-in Dispatch holds, and its project. */
export const ISSUE = "DSP-1";
const PROJECT = "DSP";

/** The document the pane uploads, as Dispatch names it once stored. */
export const BRIEF = { id: "artifact-brief", name: "brief.md", slug: "brief-md" } as const;

/** The block the pane retypes into an ask, and its words: the second paragraph of the brief. */
export const RETYPED_BLOCK = "b-2";
export const RETYPED_TEXT =
  "Distinctive block text from stored brief document for AskGate retype check.";

/** The brief the pane uploads with `--content-file`: a heading, then the block it retypes. It
 *  opens no ask, so its upload brings AskGate's charter check and no rules check. */
export const BRIEF_MARKDOWN = `# Release brief\n\n${RETYPED_TEXT}\n`;

/** When the stand-in says each thing was made: a fixed time, so no answer depends on the clock. */
const MADE_AT = "2026-12-01T00:00:00Z";
/** Who the stand-in says made each thing. */
const MAKER = { id: "asset-pane-session", kind: "session" };

/** One request the stand-in took: `seq` is its place in the order the server took them. */
export interface RecordedRequest extends Request {
  readonly seq: number;
  readonly method: string;
  /** The query as the URL carried it, `?` included, or "" for none. */
  readonly query: string;
  readonly userAgent: string | null;
}

/**
 * Writes the `dispatch` the pane calls by its literal path, under `root`'s `bin/`: a shim that
 * runs the real CLI from source with this process's bun. It sets the transpiler-cache key itself,
 * since the CLI runs under the session's HOME (docs/testing.md).
 */
export async function writeDispatchShim(root: string): Promise<string> {
  const dispatch = path.join(root, "bin", "dispatch");
  await mkdir(path.dirname(dispatch), { recursive: true });
  await writeFile(
    dispatch,
    `#!/bin/sh\nexport BUN_RUNTIME_TRANSPILER_CACHE_PATH=${bunCacheOff.BUN_RUNTIME_TRANSPILER_CACHE_PATH}\nexec "${process.execPath}" "${CLI_ENTRY}" "$@"\n`
  );
  await chmod(dispatch, 0o755);
  return dispatch;
}

/** One paragraph of a stored document: its block id, type and text, and where the text is in the
 *  markdown, as string indexes. */
interface Paragraph {
  readonly id: string;
  readonly type: "heading" | "paragraph";
  readonly text: string;
  readonly start: number;
  readonly end: number;
}

/** The paragraphs of `markdown`, split at blank lines, numbered `b-1`, `b-2`, ... */
function paragraphsOf(markdown: string): Paragraph[] {
  const paragraphs: Paragraph[] = [];
  let cursor = 0;
  for (const part of markdown.split("\n\n")) {
    const text = part.trim();
    if (text === "") continue;
    const start = markdown.indexOf(text, cursor);
    cursor = start + text.length;
    paragraphs.push({
      id: `b-${paragraphs.length + 1}`,
      type: text.startsWith("#") ? "heading" : "paragraph",
      text,
      start,
      end: cursor,
    });
  }
  return paragraphs;
}

/** The blocks of `markdown` as the text route answers them: each paragraph's UTF-8 byte range. */
function blocksOf(markdown: string): ArtifactBlock[] {
  return paragraphsOf(markdown).map((paragraph) => {
    const from = Buffer.byteLength(markdown.slice(0, paragraph.start), "utf8");
    return {
      id: paragraph.id,
      type: paragraph.type,
      from,
      to: from + Buffer.byteLength(paragraph.text, "utf8"),
      token: `sha256:${paragraph.id}`,
      references: { asks: 0, comments: 0 },
    } satisfies ArtifactBlock;
  });
}

/** Version `number` of the brief. */
function version(number: number): Version {
  return { authors: [MAKER], created_at: MADE_AT, named: false, number, summary: null };
}

/** The brief as Dispatch answers it, with `versions` it holds. */
function brief(versions: Version[]): Artifact {
  return {
    created_at: MADE_AT,
    created_by: MAKER,
    id: BRIEF.id,
    issue_key: ISSUE,
    kind: "doc",
    name: BRIEF.name,
    primary: false,
    project: PROJECT,
    ref_key: `${ISSUE}/${BRIEF.slug}`,
    session_id: null,
    slug: BRIEF.slug,
    versions,
  };
}

/** DSP-1 as `GET /api/v1/issues/{key}` answers it, holding `artifacts`. */
function issue(artifacts: Artifact[]): IssueDetails {
  return {
    advances: null,
    advances_revision: 0,
    artifacts,
    assignee: null,
    blocked_by: null,
    children: null,
    claim: null,
    closed_at: null,
    components: { ids: null, inherited_from: null, mode: "inherit", reason: null, unknown: null },
    created_at: MADE_AT,
    created_by: MAKER,
    decisions_artifact_id: "",
    design_gates: null,
    due_date: null,
    external_links: null,
    holder_state: null,
    key: ISSUE,
    labels: null,
    last_seen: null,
    last_seq: 1,
    number: 1,
    open_asks: null,
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: "",
    priority: null,
    priority_from: null,
    progress: { children: null, tasks: null },
    project: PROJECT,
    rank: "a0",
    referenced_by_count: 0,
    repo: null,
    resolved_priority: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "in_progress",
    takeable_at: null,
    title: "Release soak",
    updated_at: MADE_AT,
    verification_artifact_id: "",
  };
}

/** Dispatch's refusal: its status, its code and its words, as every route answers one. */
function refusal(status: number, code: string, error: string): Response {
  return Response.json({ code, error }, { status });
}

/** The edits this stand-in takes: retypes of a block into an ask, as `dispatch doc-edit` sends them. */
const Retypes = z
  .array(z.object({ op: z.literal("retype"), block: z.string(), type: z.literal("ask") }))
  .min(1);

/**
 * Serves the pane: each Messages request through `model`, which a case scripts; the Dispatch routes
 * the pane's `dispatch ask`, `dispatch artifact --content-file`, `dispatch read --ref` and
 * `dispatch doc-edit --ref` call, and AskGate's read of the document a retype names; an
 * unavailable open-asks read, which arms no run-end self-check; and every other request as the
 * Envoy listener answers it. Each route is cited from the client that calls it
 * (`packages/envoy-client/src/dispatch-http.ts`): `ask`, `markdownRoundTrip`, `artifact`
 * (`#upload`, JSON for inline content), `getIssue`, `docReadWithBlocks` (`#liveText`), `docEdit`,
 * `getReferences` and `whoami`.
 */
export function serveAssetPane(
  cleanup: Cleanup,
  options: {
    /** The session's workspace, which the listener's answers name as its directory. */
    readonly workspace: string;
    /** The answer to one Messages request, recorded before it is asked. */
    readonly model: (request: RecordedRequest) => Response;
  }
): { readonly base: string; readonly requests: readonly RecordedRequest[] } {
  const requests: RecordedRequest[] = [];
  /** The brief's markdown and versions once the pane uploaded it. */
  let stored: { markdown: string; versions: Version[] } | undefined;
  const { base } = serveStandin(cleanup, (url, body, request) => {
    const recorded: RecordedRequest = {
      seq: requests.length,
      method: request.method,
      path: url.pathname,
      query: url.search,
      body,
      userAgent: request.headers.get("user-agent"),
    };
    requests.push(recorded);
    if (url.pathname === "/anthropic/v1/messages") return options.model(recorded);
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    // An unavailable open-asks read arms no run-end self-check.
    if (url.pathname === "/api/v1/asks/open") return new Response("unavailable", { status: 503 });
    const document = stored;
    switch (`${request.method} ${url.pathname}`) {
      // A read command reads whoami first: a token that carries no cut reads the present.
      case "GET /api/v1/whoami":
        return Response.json({
          kind: "agent",
          owner: null,
          service: null,
          session: null,
          project: null,
          scopes: [],
          cut: null,
          sign_in_required: false,
        } satisfies WhoamiAgent);
      case `POST /api/v1/issues/${ISSUE}/asks`:
        return Response.json({
          anchor: null,
          answer: null,
          artifact_id: null,
          asked_of: null,
          asked_of_at: null,
          asked_of_by: null,
          author: MAKER,
          block_id: null,
          created_at: MADE_AT,
          edited_at: null,
          id: "ask-1",
          issue_key: ISSUE,
          kind: "question",
          multiple: false,
          options: null,
          question: typeof body.question === "string" ? body.question : "",
          state: "open",
          urgency: "med",
        } satisfies AskWithTrees);
      // Inline text's stored-text check: Dispatch stores the brief as it is written.
      case "POST /api/v1/markdown/round-trip":
        return typeof body.markdown === "string"
          ? Response.json({ markdown: body.markdown } satisfies MarkdownRoundTripResponse)
          : refusal(400, "INVALID_BODY", "markdown is required");
      case `POST /api/v1/issues/${ISSUE}/artifacts`: {
        if (body.name !== BRIEF.name || typeof body.content !== "string")
          return refusal(400, "INVALID_BODY", `this stand-in stores ${BRIEF.name} from content`);
        stored = { markdown: body.content, versions: [version(1)] };
        return Response.json({
          artifact: brief(stored.versions),
          version: version(1),
        } satisfies ArtifactUploadResponse);
      }
      case `GET /api/v1/issues/${ISSUE}`:
        return Response.json(issue(document === undefined ? [] : [brief(document.versions)]));
      case `GET /api/v1/artifacts/${BRIEF.id}/text`: {
        if (document === undefined) return refusal(404, "NOT_FOUND", "artifact not found");
        return Response.json({
          markdown: document.markdown,
          version: document.versions.length,
          token: `sha256:${BRIEF.slug}-v${document.versions.length}`,
          unsettled: false,
          ...(url.searchParams.get("blocks") === "true"
            ? { blocks: blocksOf(document.markdown) }
            : {}),
        } satisfies ArtifactText);
      }
      case `POST /api/v1/artifacts/${BRIEF.id}/edits`: {
        if (document === undefined) return refusal(404, "NOT_FOUND", "artifact not found");
        const ops = Retypes.safeParse(body.ops);
        if (!ops.success)
          return refusal(
            400,
            "INVALID_EDIT",
            "this stand-in takes a retype of a block into an ask"
          );
        const paragraphs = paragraphsOf(document.markdown);
        const retyped = ops.data.flatMap((op) =>
          paragraphs.filter((paragraph) => paragraph.id === op.block)
        );
        if (retyped.length !== ops.data.length)
          return refusal(400, "BLOCK_NOT_FOUND", "a retype names no block of the document");
        // Each block becomes an ask block holding its text, written from the last one back so
        // the indexes of the ones before it still hold.
        const asks = retyped
          .toSorted((a, b) => a.start - b.start)
          .map((paragraph) => ({
            paragraph,
            ask: `:::ask{#${paragraph.id}}\n${paragraph.text}\n:::`,
          }));
        let markdown = document.markdown;
        for (const { paragraph, ask } of asks.toReversed())
          markdown = `${markdown.slice(0, paragraph.start)}${ask}${markdown.slice(paragraph.end)}`;
        const next = version(document.versions.length + 1);
        stored = { markdown, versions: [...document.versions, next] };
        return Response.json({
          applied: ops.data.length,
          changed: true,
          lost_ops: [],
          token: `sha256:${BRIEF.slug}-v${next.number}`,
          unchanged_ops: [],
          version: next,
          written: asks.map(({ ask }) => ask).join("\n\n"),
        } satisfies EditArtifactResponse);
      }
      // The graph around the brief: its node, and no edge either way.
      case "GET /api/v1/references": {
        const ref = url.searchParams.get("to") ?? url.searchParams.get("from") ?? "";
        if (document === undefined || ref !== `dispatch://${ISSUE}/artifact/${BRIEF.slug}`)
          return refusal(404, "NOT_FOUND", "node not found");
        return Response.json({
          node: {
            id: BRIEF.id,
            kind: "artifact",
            ref,
            made_at: MADE_AT,
            made_by: [MAKER],
            changed_at: MADE_AT,
            changed_by: [MAKER],
            parent: null,
            parent_version: null,
          },
          edges: [],
        } satisfies GraphReferences);
      }
    }
    // The Envoy listener: registration and any read answer with an interest, and a registration
    // is answered the consumer the listener gave the session (`deliveryFor`), as the stand-in of
    // packages/pi-envoy/extensions/askgate/askgate-omp.test.ts answers them.
    const id = typeof body.session_id === "string" ? body.session_id : "";
    return Response.json({
      session_id: id,
      machine_id: "asset-pane-machine",
      dir: options.workspace,
      topics: [],
      ...deliveryFor(url.pathname, body, id),
    });
  });
  return { base, requests };
}
