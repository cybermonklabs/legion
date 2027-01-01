import { type DispatchGet, Unreadable } from "./command-answers.ts";
import { readMarkedEntries } from "./entry-format.ts";
import { field, stringField } from "./json.ts";
import { JudgeReadHttpAnswer, requireDispatchReadAnswer } from "./judge-read-failures.ts";

export interface CommandText {
  ok: boolean;
  text: string;
}

export interface DocumentInsert {
  project: string;
  slug: string;
  after: string;
  markdown: string;
  token: string;
}

export interface RecordDeps {
  dispatchGet: DispatchGet;
  dispatchArtifact: (project: string, name: string, content: string) => Promise<CommandText>;
  dispatchDocEdit: (insert: DocumentInsert) => Promise<CommandText>;
}

type RecordAppend =
  | { ok: true; sends: number }
  | { ok: false; sends: number; reason: string; full: boolean };

interface DayRecordCodec<T> {
  section: string;
  parse: (value: unknown) => T;
  render: (entry: T) => string;
}

interface Block {
  id: string;
  type: string;
  from: number;
  to: number;
}

export interface RecordDocument {
  artifactId?: string;
  markdown: string;
  token: string;
  blocks: Block[];
}

export const RECORD_PREFIX = "owner-proxy-record-";

const MAX_SENDS = 3;
const TOO_LARGE = /^CAP_EXCEEDED: document too large to store\b/;

export function recordDay(at: string): string {
  return at.slice(0, 10);
}

export function recordName(day: string): string {
  return `${RECORD_PREFIX}${day}.md`;
}

export function recordSlug(day: string): string {
  return `${RECORD_PREFIX}${day}-md`;
}

function isBlock(value: unknown): value is Block {
  return (
    typeof field(value, "id") === "string" &&
    typeof field(value, "type") === "string" &&
    typeof field(value, "from") === "number" &&
    typeof field(value, "to") === "number"
  );
}

async function readArtifact(
  get: DispatchGet,
  path: string,
  name: string
): Promise<{ body: unknown } | null> {
  let answer: Awaited<ReturnType<DispatchGet>>;
  try {
    answer = await get(path);
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    throw new Unreadable(`${name} cannot be read: ${path} failed: ${why}`);
  }
  try {
    return { body: requireDispatchReadAnswer(path, answer) };
  } catch (cause) {
    const error = stringField(answer.body, "error");
    if (
      cause instanceof JudgeReadHttpAnswer &&
      cause.status === 404 &&
      error.startsWith("ARTIFACT_NOT_FOUND:")
    ) {
      return null;
    }
    throw new Unreadable(
      `${name} cannot be read: ${path} answered ${answer.status}${error === "" ? "" : `: ${error}`}`,
      { cause }
    );
  }
}

export async function readRecordDocument(
  get: DispatchGet,
  project: string,
  slug: string,
  name: string
): Promise<RecordDocument | null> {
  const metaPath = `/api/v1/projects/${project}/artifacts/${slug}`;
  const meta = await readArtifact(get, metaPath, name);
  if (meta === null) return null;
  const id = stringField(meta.body, "id");
  if (id === "" || field(meta.body, "kind") !== "doc") {
    throw new Unreadable(`${name} cannot be read: ${metaPath} answered no document`);
  }
  return readDocumentText(get, id, name);
}

export async function readDocumentText(
  get: DispatchGet,
  id: string,
  name: string
): Promise<RecordDocument> {
  const textPath = `/api/v1/artifacts/${id}/text?blocks=true`;
  const text = (await readArtifact(get, textPath, name))?.body;
  const markdown = field(text, "markdown");
  const token = field(text, "token");
  const blocks = field(text, "blocks");
  if (
    typeof markdown !== "string" ||
    typeof token !== "string" ||
    !Array.isArray(blocks) ||
    !blocks.every(isBlock)
  ) {
    throw new Unreadable(
      `${name} cannot be read: ${textPath} answered no markdown, token and blocks`
    );
  }
  return { markdown, token, blocks, artifactId: id };
}

export function recordSectionPlacement(
  doc: RecordDocument,
  section: string,
  rendered: string,
  day?: string
): Pick<DocumentInsert, "after" | "markdown"> {
  const bytes = Buffer.from(doc.markdown);
  const heading = (block: Block) =>
    block.type === "heading" ? bytes.subarray(block.from, block.to).toString().trim() : "";
  const top: Block[] = [];
  for (const block of doc.blocks) {
    const last = top.at(-1);
    if (!last || block.from >= last.to) top.push(block);
  }

  const sectionHeading = `## ${section}`;
  let start = 0;
  let end = top.length;
  if (day !== undefined) {
    start = top.findIndex((block) => heading(block) === `# ${day}`);
    if (start === -1) {
      return { after: "end", markdown: `# ${day}\n\n${sectionHeading}\n\n${rendered}` };
    }
    const next = top.findIndex((block, index) => index > start && /^#\s/.test(heading(block)));
    if (next !== -1) end = next;
  }

  const blocks = top.slice(start, end);
  const index = blocks.findIndex((block) => heading(block) === sectionHeading);
  if (index === -1) {
    const last = blocks.at(-1);
    return {
      after: day === undefined || !last ? "end" : `block:${last.id}`,
      markdown: `${sectionHeading}\n\n${rendered}`,
    };
  }
  const next = blocks.findIndex((block, i) => i > index && /^#{1,2}\s/.test(heading(block)));
  const last = blocks.at(next === -1 ? -1 : next - 1);
  return { after: last ? `block:${last.id}` : "end", markdown: rendered };
}

export async function appendDayRecord<T extends { at: string }>(
  deps: RecordDeps,
  project: string,
  entry: T,
  { section, parse, render }: DayRecordCodec<T>
): Promise<RecordAppend> {
  const canonical = parse(entry);
  const wanted = JSON.stringify(canonical);
  const rendered = render(canonical);
  const day = recordDay(canonical.at);
  const name = recordName(day);
  const slug = recordSlug(day);
  const read = () =>
    readRecordDocument(deps.dispatchGet, project, slug, `${name} of project ${project}`);
  const contains = (doc: RecordDocument) =>
    readMarkedEntries(doc.markdown, section, parse).entries.some(
      (e) => JSON.stringify(e) === wanted
    );
  let sends = 0;
  let created: CommandText | null = null;
  let refused = "";
  const failed = (reason: string, full = false): RecordAppend => ({
    ok: false,
    sends,
    full,
    reason,
  });
  for (;;) {
    let doc: RecordDocument | null;
    try {
      doc = await read();
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      return failed(error.message);
    }
    if (doc === null) {
      if (created !== null) {
        const why = created.ok ? "it was made, yet no read finds it" : created.text.split("\n")[0];
        return failed(`${name} cannot be made: ${why}`);
      }
      created = await deps.dispatchArtifact(
        project,
        name,
        `# Owner proxy record ${day}\n\n## ${section}\n`
      );
      continue;
    }
    if (contains(doc)) return { ok: true, sends };
    if (sends === MAX_SENDS) return failed(`${sends} sends were refused, the last: ${refused}`);
    sends += 1;
    const answer = await deps.dispatchDocEdit({
      project,
      slug,
      ...recordSectionPlacement(doc, section, rendered),
      token: doc.token,
    });
    if (answer.ok) {
      let after: RecordDocument | null;
      try {
        after = await read();
      } catch (error) {
        if (!(error instanceof Unreadable)) throw error;
        return failed(`the send was accepted, but the read back failed: ${error.message}`);
      }
      if (after !== null && contains(after)) return { ok: true, sends };
      return failed("the send was accepted, but the entry does not read back");
    }
    const tooLarge = answer.text.split("\n").find((line) => TOO_LARGE.test(line.trim()));
    if (tooLarge !== undefined) return failed(`${name} is full: ${tooLarge.trim()}`, true);
    refused = answer.text.split("\n")[0] as string;
  }
}
