import { captureCommand } from "./commands.ts";
import { asObject, isStrings } from "./json.ts";
import { getLearning, scopedLearningEvent } from "./learning-daily-events.ts";
import type { DailyCitedContext } from "./learning-daily-find-check.ts";
import type { OwnerWords } from "./learning-daily-sources.ts";
import { uuid } from "./learning-daily-store-identity.ts";
import { remainingWakeMs } from "./wake-deadline.ts";

function directUser(value: unknown, owner: string) {
  const actor = asObject(value);
  return (
    actor?.kind === "user" &&
    actor.proven === true &&
    actor.act == null &&
    typeof actor.id === "string" &&
    actor.id.toLowerCase() === owner
  );
}

function location(row: Record<string, unknown>, fallback: string) {
  if (typeof row.issue_key === "string" && /^[A-Z][A-Z0-9]*-\d+$/.test(row.issue_key))
    return `dispatch://${row.issue_key}`;
  if (typeof row.artifact_id !== "string" || !uuid.test(row.artifact_id)) return;
  const project =
    typeof row.project === "string" && /^[A-Z][A-Z0-9]*$/.test(row.project)
      ? row.project
      : fallback;
  return `dispatch://${project}/artifact/${row.artifact_id}`;
}

async function relatedWord(
  hit: unknown,
  owner: string,
  project: string
): Promise<(OwnerWords & { at: string }) | undefined> {
  const { id, kind, ask: preview, author } = asObject(hit) ?? {};
  if (typeof id !== "string" || !uuid.test(id)) return;
  if (kind === "comment") {
    if (!directUser(author, owner)) return;
    const row = asObject(asObject(await getLearning(`/api/v1/comments/${id}`))?.comment);
    if (!row || row.id !== id || row.deleted_at || !directUser(row.author, owner)) return;
    const root = location(row, project);
    if (
      root &&
      typeof row.created_at === "string" &&
      typeof row.body === "string" &&
      row.body.trim()
    )
      return { project, link: `${root}/comment/${id}`, text: row.body, at: row.created_at };
  }
  if (kind !== "ask" || asObject(asObject(preview)?.answer)?.user !== owner) return;
  const row = asObject(asObject(await getLearning(`/api/v1/asks/${id}`))?.ask);
  const reply = asObject(row?.answer);
  if (
    !row ||
    row.id !== id ||
    reply?.user !== owner ||
    reply.act != null ||
    typeof reply.at !== "string"
  )
    return;
  const root = location(row, project);
  const text = typeof reply.text === "string" ? reply.text : "";
  const selected = isStrings(reply.selected) ? reply.selected : [];
  if (root && (text.trim() || selected.length)) {
    return {
      project,
      link: `${root}/ask/${id}`,
      text,
      selected,
      at: reply.at,
      context: typeof row.question === "string" ? row.question : undefined,
    };
  }
}

export function dailyCitedContext(
  owner: string,
  fallbackAt: string,
  excludedAsks: ReadonlySet<string>
) {
  const threads = new Map<string, Promise<string>>();
  async function thread(source: OwnerWords) {
    if ("specEdit" in source) return JSON.stringify(source.specEdit);
    const pinned = /^dispatch:\/\/([A-Z][A-Z0-9]*(?:-\d+)?)\/artifact\/([\da-f-]+)@v(\d+)$/i.exec(
      source.link
    );
    if (pinned && source.eventId !== undefined) {
      const [, scope, artifact, version] = pinned;
      const root = scope.includes("-")
        ? `/api/v1/issues/${scope}`
        : `/api/v1/artifacts/${artifact}`;
      const event = await scopedLearningEvent(root, source.eventId);
      const payload = asObject(event?.payload);
      if (
        event?.type !== "artifact.changes_requested" ||
        !directUser(event?.actor, owner) ||
        payload?.artifact_id !== artifact ||
        payload.version !== Number(version) ||
        payload.reason !== source.text
      )
        throw new Error(`Cannot prove the cited review ${source.link}`);
      return JSON.stringify(event);
    }
    if (!source.link.startsWith("dispatch://")) return JSON.stringify(source);
    const read = await captureCommand(["dispatch", "read", "--ref", source.link], {
      timeoutMs: Math.min(30_000, remainingWakeMs()),
    });
    if (read.code !== 0 || !read.stdout.trim())
      throw new Error(`Cannot read the cited learning record ${source.link}`);
    return read.stdout;
  }
  return async (source: OwnerWords, decision: string): Promise<DailyCitedContext> => {
    const read = threads.get(source.link) ?? thread(source);
    threads.set(source.link, read);
    const record = await read;
    const q = Array.from(decision).reduce(
      (text, point) => (text.length + point.length <= 1000 ? text + point : text),
      ""
    );
    const query = new URLSearchParams([
      ["q", q],
      ["kind", "comment"],
      ["kind", "ask"],
      ["limit", "20"],
    ]);
    const search = asObject(await getLearning(`/api/v1/search/results?${query}`));
    if (!Array.isArray(search?.results))
      throw new Error("Dispatch returned no related owner records");
    const earlier: OwnerWords[] = [];
    const later: OwnerWords[] = [];
    const at = Date.parse(source.at ?? fallbackAt);
    for (const hit of search.results) {
      const id = asObject(hit)?.id;
      if (typeof id === "string" && excludedAsks.has(id)) continue;
      const word = await relatedWord(hit, owner, source.project);
      if (!word || word.link === source.link || !Number.isFinite(Date.parse(word.at))) continue;
      (Date.parse(word.at) < at ? earlier : later).push(word);
    }
    return { record, earlier, later };
  };
}
