import { decisionComments, withoutAskBlocks } from "./decision-read-evidence.ts";
import type { DispatchAskTarget } from "./dispatch-ask.ts";
import { asObject, field, stringField } from "./json.ts";
import type { DispatchItem, JudgeFacts } from "./judge-packet.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { timestampMicros } from "./timestamp.ts";

type Read = (path: string, cut?: string) => Promise<unknown>;
const artifactId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

export async function readDispatchRows(path: string, key: string, read: Read, cut?: string) {
  const [resource, query] = path.split("?");
  const expected = new URLSearchParams(query);
  expected.sort();
  const fail = () => new UnreadableJudgeFact(`Dispatch returned an unreadable list at ${path}`);
  const cutoff = timestampMicros(cut);
  if (cut !== undefined && cutoff === undefined) throw fail();
  const rows = new Map<string | number, Record<string, unknown>>();
  const cursors = new Set<string>();
  let pagePath = path;
  for (;;) {
    const page = asObject(await read(pagePath, cut));
    const { items, total, next } = page ?? {};
    if (
      !Array.isArray(items) ||
      typeof total !== "number" ||
      !Number.isSafeInteger(total) ||
      total < items.length
    )
      throw fail();
    for (const value of items) {
      const row = asObject(value);
      const id = row?.[key];
      if (
        !row ||
        !((typeof id === "string" && id) || (typeof id === "number" && Number.isSafeInteger(id))) ||
        rows.has(id)
      )
        throw fail();
      rows.set(id, row);
    }
    if (next === null) {
      if (rows.size < total || (cut !== undefined && rows.size !== total)) throw fail();
      return [...rows.values()];
    }
    if (
      typeof next !== "string" ||
      !next.startsWith(`${resource}?`) ||
      /[#\s]/.test(next) ||
      items.length === 0
    )
      throw fail();
    const filters = new URLSearchParams(next.slice(resource.length + 1));
    const [cursor, ...duplicateCursors] = filters.getAll("page_token");
    const times = filters.getAll("as_of");
    if (
      !cursor ||
      duplicateCursors.length ||
      cursors.has(cursor) ||
      (cut === undefined
        ? times.length !== 0
        : times.length !== 1 || timestampMicros(times[0]) !== cutoff)
    )
      throw fail();
    cursors.add(cursor);
    filters.delete("page_token");
    filters.delete("as_of");
    filters.delete("limit");
    filters.sort();
    if (filters.toString() !== expected.toString()) throw fail();
    const continuation = new URLSearchParams(next.slice(resource.length + 1));
    continuation.delete("as_of");
    pagePath = `${resource}?${continuation}`;
  }
}

export function artifactSlugPath(project: string, issue: string | null, slug: string): string {
  const query = issue
    ? new URLSearchParams({ issue })
    : new URLSearchParams({ project, issue: "none" });
  query.set("slug", slug);
  return `/api/v2/artifacts?${query}`;
}

export async function readArtifactBySlug(
  project: string,
  issue: string | null,
  slug: string,
  read: Read,
  cut?: string
) {
  const path = artifactSlugPath(project, issue, slug);
  const rows = await readDispatchRows(path, "id", read, cut);
  if (
    rows.some(
      (row) =>
        row.project !== project ||
        row.issue_key !== issue ||
        row.session_id != null ||
        (row.slug !== slug && row.name !== slug)
    )
  )
    throw new UnreadableJudgeFact(
      `Dispatch returned a document outside the requested scope at ${path}`
    );
  const exact = rows.filter((row) => row.slug === slug);
  const matches = exact.length ? exact : rows;
  return matches.length === 1 ? matches[0] : undefined;
}

export async function readDispatchItemComments(
  scope: { issue?: string; artifact?: string },
  read: Read,
  cut?: string
) {
  const { issue, artifact } = scope;
  if (!issue && !artifact) throw new UnreadableJudgeFact("The comments have no Dispatch scope");
  const query = new URLSearchParams(issue ? { issue } : { artifact: artifact ?? "" });
  const path = `/api/v2/comments?${query}`;
  const rows = await readDispatchRows(path, "id", read, cut);
  const outsideScope = () =>
    new UnreadableJudgeFact(`Dispatch returned a comment outside the requested scope at ${path}`);
  if (issue) {
    const unbound = rows.filter((row) => row.issue_key !== issue);
    if (unbound.length) {
      const documents = new Map<string, unknown>();
      for (const row of unbound) {
        const id = stringField(row, "artifact_id");
        if (row.issue_key !== null || !artifactId.test(id)) throw outsideScope();
        if (documents.has(id)) continue;
        const metadata = await read(`/api/v2/artifacts/${id}`, cut);
        if (field(metadata, "id") !== id) throw outsideScope();
        documents.set(id, metadata);
      }
      const checked = await decisionComments(
        { items: unbound },
        issue,
        undefined,
        async () => undefined,
        async (id) => documents.get(id)
      );
      const items = field(checked, "items");
      if (!Array.isArray(items) || items.some((item) => field(item, "withheld") === true))
        throw outsideScope();
    }
  } else if (rows.some((row) => row.artifact_id !== artifact || row.issue_key !== null)) {
    throw outsideScope();
  }
  if (rows.some((row) => typeof row.body !== "string"))
    throw new UnreadableJudgeFact(`Dispatch returned an unreadable comment at ${path}`);
  return rows;
}

export function outsideAskThread(rows: readonly Record<string, unknown>[], askId: string) {
  const visible = new Set<string>();
  const replies = new Map<string, string[]>();
  for (const row of rows) {
    const id = stringField(row, "id");
    if (row.ask_id === askId || stringField(row.reply_block, "node").startsWith(`ask/${askId}#`))
      continue;
    if (row.reply_to == null) {
      visible.add(id);
      continue;
    }
    const parent = stringField(row, "reply_to");
    if (!parent) continue;
    const children = replies.get(parent);
    if (children) children.push(id);
    else replies.set(parent, [id]);
  }
  for (const id of visible) {
    for (const child of replies.get(id) ?? []) visible.add(child);
  }
  return rows.filter((row) => visible.has(stringField(row, "id")));
}

export function dispatchItemRoot(
  item: Pick<DispatchAskTarget, "issue" | "project" | "artifact">,
  resolvedArtifact = item.artifact ?? ""
): { link: string; path?: string } {
  return item.issue
    ? { link: `dispatch://${item.issue}`, path: `/api/v2/issues/${item.issue}` }
    : {
        link: `dispatch://${item.project}/artifact/${item.artifact}`,
        ...(artifactId.test(resolvedArtifact) && { path: `/api/v2/artifacts/${resolvedArtifact}` }),
      };
}

async function readDocument(
  document: DispatchItem["documents"][number],
  owner: string,
  cut: string | undefined,
  read: Read
) {
  const path = `/api/v2/artifacts/${document.artifact_id}/versions/${document.version}`;
  const value = await read(path, cut);
  const text = field(value, "markdown");
  const version = field(value, "number");
  if (version !== undefined && version !== document.version)
    throw new Error(`Dispatch returned a different version of ${document.name}`);
  if (version === undefined || typeof text !== "string" || !text.trim()) {
    throw new UnreadableJudgeFact(`Cannot read ${document.name} at version ${document.version}`);
  }
  const link = `dispatch://${owner}/artifact/${document.artifact_id}@v${document.version}`;
  return { link, text: withoutAskBlocks(text) };
}

export async function readDispatchEvidence(
  work: DispatchItem,
  owner: string,
  read: Read,
  evidence: JudgeFacts["evidence"],
  ask: Record<string, unknown>
): Promise<void> {
  const expectedArtifact = stringField(ask, "artifact_id");
  const root = dispatchItemRoot(work, expectedArtifact);
  if (!root.path)
    throw new UnreadableJudgeFact(`Dispatch returned no matching item for ${root.link}`);
  const parent = await read(root.path, work.evidence_at);
  const artifact = stringField(parent, "id");
  if (
    work.issue
      ? field(parent, "key") !== work.issue
      : !artifact ||
        artifact !== expectedArtifact ||
        (artifact !== work.artifact && field(parent, "slug") !== work.artifact) ||
        field(parent, "project") !== work.project ||
        field(parent, "issue_key") !== null
  ) {
    throw new UnreadableJudgeFact(`Dispatch returned no matching item for ${root.link}`);
  }
  const fields = Object.fromEntries(
    (work.issue
      ? ["title", "status", "parent", "labels", "primary_artifact_id", "resolved_repo"]
      : ["name", "project", "slug", "ref_key"]
    ).map((key) => [key, field(parent, key)])
  );
  if (Object.values(fields).every((value) => value == null))
    throw new UnreadableJudgeFact(`Dispatch returned no readable facts for ${root.link}`);
  evidence.push({ link: root.link, text: JSON.stringify(fields) });
  const documents = [...work.documents];
  if (!work.issue && documents.length === 0) {
    const anchor = field(field(ask, "anchor"), "version");
    const version = anchor ?? field(parent, "latest_version");
    if (typeof version !== "number" || !Number.isSafeInteger(version) || version < 1)
      throw new UnreadableJudgeFact("The project document has no readable version");
    documents.push({ artifact_id: artifact, name: stringField(parent, "name"), version });
  }
  const documentCut = work.kind === "approvals" ? work.arrived : work.evidence_at;
  for (const document of documents) {
    evidence.push(await readDocument(document, work.issue ?? work.project, documentCut, read));
  }
  const result = await readDispatchItemComments(
    { issue: work.issue, artifact },
    read,
    work.evidence_at
  );
  for (const comment of outsideAskThread(result, work.id)) {
    if (stringField(field(comment, "author"), "id").toLowerCase() !== owner.toLowerCase()) continue;
    const text = stringField(comment, "body");
    const id = stringField(comment, "id");
    if (id && text) evidence.push({ link: `${root.link}/comment/${id}`, text });
  }
}
