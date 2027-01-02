import { createHash } from "node:crypto";
import type {
  CommandText,
  DocumentInsert,
} from "../../../../skills/owner-proxy/scripts/lib/record-doc.ts";

interface Doc {
  id: string;
  name: string;
  markdown: string;
  version: number;
}

interface Block {
  id: string;
  type: "heading" | "paragraph" | "code_block";
  from: number;
  to: number;
}

function sha256(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

/** Dispatch's slug of a document name: `owner-proxy-record-2026-12-10.md` → `…-2026-12-10-md`. */
export function slugOf(name: string): string {
  return name
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-|-$/g, "");
}

/**
 * The top-level blocks of a document of headings, paragraphs and fenced code, with Dispatch's
 * offsets: bytes of the UTF-8 markdown, each block's end before its last line feed.
 */
export function blocksOf(docId: string, markdown: string): Block[] {
  const lines = markdown.split("\n");
  const starts: number[] = [];
  let offset = 0;
  for (const line of lines) {
    starts.push(offset);
    offset += Buffer.byteLength(line) + 1;
  }
  const end = (i: number) => (starts[i] as number) + Buffer.byteLength(lines[i] as string);
  const blocks: Omit<Block, "id">[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i] as string;
    if (line.trim() === "") {
      i += 1;
    } else if (line.startsWith("```")) {
      let close = i + 1;
      while (close < lines.length && (lines[close] as string).trim() !== "```") close += 1;
      const last = Math.min(close, lines.length - 1);
      blocks.push({ type: "code_block", from: starts[i] as number, to: end(last) });
      i = last + 1;
    } else if (line.startsWith("#")) {
      blocks.push({ type: "heading", from: starts[i] as number, to: end(i) });
      i += 1;
    } else {
      let last = i;
      while (
        last + 1 < lines.length &&
        (lines[last + 1] as string).trim() !== "" &&
        !(lines[last + 1] as string).startsWith("```") &&
        !(lines[last + 1] as string).startsWith("#")
      ) {
        last += 1;
      }
      blocks.push({ type: "paragraph", from: starts[i] as number, to: end(last) });
      i = last + 1;
    }
  }
  const bytes = Buffer.from(markdown);
  return blocks.map((block, n) => ({
    id: `${docId}-${n}-${sha256(bytes.subarray(block.from, block.to).toString()).slice(0, 8)}`,
    ...block,
  }));
}

/**
 * Dispatch's project documents, kept in memory, as `dispatch api --path`, `dispatch artifact` and
 * `dispatch doc-edit` answer for them. Every write is listed in `calls`.
 */
export class DispatchDocuments {
  readonly calls: string[] = [];
  /** The most bytes of markdown an insert may grow a document to, as Dispatch holds it. */
  maxBytes = 1_048_576;
  readonly #docs = new Map<string, Doc>();
  #made = 0;

  #doc(project: string, slug: string): Doc | undefined {
    return this.#docs.get(`${project}/${slug}`);
  }

  /** Makes a document, or writes its next version, as another writer would. */
  put(project: string, name: string, markdown: string): void {
    const known = this.#doc(project, slugOf(name));
    if (known !== undefined) {
      known.markdown = markdown;
      known.version += 1;
      return;
    }
    this.#made += 1;
    const id = `0193a000-0000-7000-8000-${String(this.#made).padStart(12, "0")}`;
    this.#docs.set(`${project}/${slugOf(name)}`, { id, name, markdown, version: 1 });
  }

  markdown(project: string, slug: string): string | undefined {
    return this.#doc(project, slug)?.markdown;
  }

  version(project: string, slug: string): number | undefined {
    return this.#doc(project, slug)?.version;
  }

  /** The answer of `dispatch api --path` for a read of a document, or undefined for another path. */
  answer(path: string): { status: number; body: unknown } | undefined {
    const url = new URL(path, "http://dispatch.example");
    if (url.pathname === "/api/v2/artifacts") {
      const issue = url.searchParams.get("issue");
      const project = url.searchParams.get("project");
      const slug = url.searchParams.get("slug");
      const owner = issue === "none" ? project : issue;
      if (!owner || (issue === "none" ? !project : project !== null)) return undefined;
      const items = [...this.#docs.entries()].flatMap(([key, doc]) => {
        const [docOwner, docSlug] = key.split("/");
        if (docOwner !== owner || (slug !== null && docSlug !== slug)) return [];
        return [
          {
            id: doc.id,
            name: doc.name,
            slug: docSlug,
            kind: "doc",
            project: owner.split("-")[0],
            issue_key: issue === "none" ? null : issue,
            session_id: null,
          },
        ];
      });
      return { status: 200, body: { items, total: items.length, next: null } };
    }
    const text = /^\/api\/v2\/artifacts\/([^/?]+)$/.exec(url.pathname);
    if (text === null || url.searchParams.get("include") !== "text,blocks") return undefined;
    const entry = [...this.#docs.entries()].find(([, d]) => d.id === text[1]);
    if (entry === undefined) {
      return { status: 404, body: { error: "ARTIFACT_NOT_FOUND: artifact not found" } };
    }
    const [key, doc] = entry;
    const [owner, slug] = key.split("/");
    return {
      status: 200,
      body: {
        id: doc.id,
        kind: "doc",
        project: owner?.split("-")[0],
        issue_key: owner?.includes("-") ? owner : null,
        session_id: null,
        slug,
        markdown: doc.markdown,
        token: `sha256:${sha256(doc.markdown)}`,
        version: doc.version,
        unsettled: false,
        blocks: blocksOf(doc.id, doc.markdown).map((b) => ({
          ...b,
          references: { comments: 0, asks: 0 },
        })),
      },
    };
  }

  /** `dispatch artifact --project <P> --name <name> --content <text>`, without `--force`. */
  artifact = async (project: string, name: string, content: string): Promise<CommandText> => {
    this.calls.push(`dispatch artifact --project ${project} --name ${name}`);
    const known = this.#doc(project, slugOf(name));
    if (known !== undefined) {
      return {
        ok: false,
        text: `dispatch artifact was not called: 1 problem\n- project ${project} already holds ${name} (slug ${slugOf(name)}, kind doc) at version ${known.version}, which another writer wrote. An upload under the name of a document the owner already holds is refused.`,
      };
    }
    this.put(project, name, content.endsWith("\n") ? content : `${content}\n`);
    return { ok: true, text: `Uploaded ${name} as version 1, a document (kind doc)` };
  };

  /** `dispatch doc-edit --project <P> --artifact <slug>` with one insert and a document token. */
  docEdit = async (edit: DocumentInsert): Promise<CommandText> => {
    this.calls.push(
      `dispatch doc-edit --project ${edit.project} --artifact ${edit.slug} insert after ${edit.after}`
    );
    const doc = this.#doc(edit.project, edit.slug);
    if (doc === undefined) {
      return { ok: false, text: `ARTIFACT_NOT_FOUND: document "${edit.slug}" not found by slug` };
    }
    if (edit.token !== `sha256:${sha256(doc.markdown)}`) {
      return {
        ok: false,
        text: "PRECONDITION_FAILED: the document changed since that read; read it again with dispatch doc-read",
      };
    }
    const placed = this.#inserted(doc, edit.after, edit.markdown);
    if (placed === null) {
      return { ok: false, text: `TARGET_NOT_FOUND: no block ${edit.after}` };
    }
    const [before, after] = [Buffer.byteLength(doc.markdown), Buffer.byteLength(placed)];
    if (after > this.maxBytes && after > before) {
      // As `dispatch doc-edit` prints Dispatch's 413 CAP_EXCEEDED (ErrDocumentTooLarge).
      return {
        ok: false,
        text: `CAP_EXCEEDED: document too large to store: a markdown document is at most ${this.maxBytes} bytes, and this change would make the document's markdown ${after} bytes (it was ${before}); shorten the change, or split the document`,
      };
    }
    doc.markdown = placed;
    doc.version += 1;
    return { ok: true, text: `Applied 1 ops (version ${doc.version})` };
  };

  docEditBatch = async (
    edit: Omit<DocumentInsert, "after" | "markdown"> & {
      inserts: readonly Pick<DocumentInsert, "after" | "markdown">[];
    },
    afterFirst?: () => void
  ): Promise<CommandText> => {
    const doc = this.#doc(edit.project, edit.slug);
    if (!doc) throw new Error(`missing document ${edit.slug}`);
    const guarded = () => edit.token === `sha256:${sha256(doc.markdown)}`;
    const stale = { ok: false, text: "PRECONDITION_FAILED: the document changed" };
    if (!guarded()) return stale;
    const draft = { ...doc };
    const offsets = new Map(
      blocksOf(draft.id, draft.markdown).map(({ id, to }) => [`block:${id}`, to])
    );
    offsets.set("end", Buffer.byteLength(draft.markdown));
    const inserts = [...edit.inserts].sort(
      (left, right) => (offsets.get(right.after) ?? -1) - (offsets.get(left.after) ?? -1)
    );
    for (const [index, { after, markdown }] of inserts.entries()) {
      const placed = this.#inserted(draft, after, markdown);
      if (placed === null) throw new Error(`missing placement ${after}`);
      draft.markdown = placed;
      if (index === 0) afterFirst?.();
    }
    if (!guarded()) return stale;
    doc.markdown = draft.markdown;
    doc.version += 1;
    return { ok: true, text: `Applied ${inserts.length} ops (version ${doc.version})` };
  };

  /** Inserts after a block or at the end, unguarded, as another writer would. */
  insert(project: string, slug: string, after: string, markdown: string): void {
    const doc = this.#doc(project, slug);
    const placed = doc === undefined ? null : this.#inserted(doc, after, markdown);
    if (doc === undefined || placed === null) throw new Error(`no ${after} in ${slug}`);
    doc.markdown = placed;
    doc.version += 1;
  }

  /** The id of the block whose text starts with `start`, for a test that anchors on it. */
  blockId(project: string, slug: string, start: string): string {
    const doc = this.#doc(project, slug);
    const bytes = Buffer.from(doc?.markdown ?? "");
    const block = blocksOf(doc?.id ?? "", doc?.markdown ?? "").find((b) =>
      bytes.subarray(b.from, b.to).toString().startsWith(start)
    );
    if (block === undefined) throw new Error(`no block starting ${start} in ${slug}`);
    return block.id;
  }

  #inserted(doc: Doc, after: string, markdown: string): string | null {
    const bytes = Buffer.from(doc.markdown);
    let cut = bytes.length;
    if (after !== "end") {
      const block = blocksOf(doc.id, doc.markdown).find((b) => `block:${b.id}` === after);
      if (block === undefined) return null;
      cut = block.to;
    }
    const before = bytes.subarray(0, cut).toString().trimEnd();
    const rest = bytes.subarray(cut).toString().replace(/^\n+/, "");
    return `${before}\n\n${markdown.trim()}\n${rest === "" ? "" : `\n${rest}`}`;
  }
}
