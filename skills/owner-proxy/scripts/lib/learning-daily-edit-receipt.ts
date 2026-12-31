import { dispatchCreateKey } from "./commands.ts";
import { asObject } from "./json.ts";
import { type DailyEdit, readSpecText } from "./learning-daily-documents.ts";
import { getLearning } from "./learning-daily-events.ts";
import { learningWriter } from "./learning-dispatch-create.ts";

export interface EditReceipt {
  version: number;
  block: string;
}

export function ownerHasRecentSpecEdit(versions: unknown, version: number | null, owner: string) {
  const latest = Array.isArray(versions)
    ? versions.map(asObject).find((point) => point?.number === version)
    : undefined;
  const updated = typeof latest?.created_at === "string" ? Date.parse(latest.created_at) : NaN;
  const elapsed = Date.now() - updated;
  return (
    elapsed >= 0 &&
    elapsed < 180_000 &&
    Array.isArray(latest?.authors) &&
    latest.authors
      .map(asObject)
      .some((author) => author?.kind === "user" && author.id === owner && author.act == null)
  );
}

export async function readWrittenSpecEdit(
  edit: DailyEdit,
  revision: Record<string, unknown>,
  summary: string,
  sessions: readonly string[],
  number?: unknown
): Promise<EditReceipt | undefined> {
  const root = `/api/v1/artifacts/${edit.artifact}`;
  const invalid = `Dispatch did not prove the written version of ${edit.artifact}`;
  function attributable(point: Record<string, unknown> | null) {
    const authors = point?.authors;
    return (
      point?.summary === summary &&
      Array.isArray(authors) &&
      authors.length === 1 &&
      sessions.some((writer) => learningWriter(authors[0], writer))
    );
  }
  if (number == null) {
    const meta = asObject(await getLearning(root));
    if (
      meta?.id !== edit.artifact ||
      meta.project !== edit.project ||
      !Array.isArray(meta.versions) ||
      typeof revision.version !== "number"
    )
      throw new Error(invalid);
    const versions = meta.versions.map(asObject);
    const baseline = versions.findIndex((point) => point?.number === revision.version);
    if (baseline < 0) throw new Error(invalid);
    const later = versions.slice(baseline + 1);
    const base = revision.version;
    if (
      later.some(
        (point, i) =>
          point?.number !== base + i + 1 ||
          (point.summary !== null && typeof point.summary !== "string")
      )
    )
      throw new Error(invalid);
    const matched = later.filter((point) => point?.summary === summary);
    if (matched.length === 0) return;
    if (matched.length !== 1 || !attributable(matched[0])) throw new Error(invalid);
    number = matched[0]?.number;
  }
  if (
    typeof number !== "number" ||
    !Number.isSafeInteger(number) ||
    number < 1 ||
    (typeof revision.version === "number" && number <= revision.version)
  )
    throw new Error(invalid);
  const immutable = asObject(await getLearning(`${root}/versions/${number}`));
  if (
    immutable?.number !== number ||
    !attributable(immutable) ||
    typeof immutable.created_at !== "string" ||
    !Number.isFinite(Date.parse(immutable.created_at)) ||
    typeof immutable.markdown !== "string" ||
    dispatchCreateKey("learning-markdown", immutable.markdown.trimEnd()) !== revision.expected
  )
    throw new Error(invalid);
  const historical = await readSpecText(edit.artifact, number, immutable);
  if (
    historical.version !== number ||
    dispatchCreateKey("learning-markdown", historical.markdown.trimEnd()) !== revision.expected
  )
    throw new Error(invalid);
  if (edit.text === "") {
    if (edit.block && !historical.paragraphs.has(edit.block))
      return { version: number, block: edit.block };
    throw new Error(invalid);
  }
  const matches = [...historical.paragraphs].filter(([, text]) => text === edit.text);
  const block = matches[0]?.[0];
  if (
    matches.length !== 1 ||
    !block ||
    (edit.block !== null && block !== edit.block) ||
    (Array.isArray(revision.block_ids) && revision.block_ids.includes(block))
  )
    throw new Error(invalid);
  return { version: number, block };
}
