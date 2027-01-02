import { askPath, type DispatchAskTarget, matchingAsk } from "./dispatch-ask.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject, field, stringField } from "./json.ts";
import { UnreadableJudgeFact } from "./judge-read-failures.ts";
import { timestampMicros } from "./timestamp.ts";

type Evidence = { link: string; text: string };
type EvidenceRead = (path: string, asOf?: string) => Promise<unknown>;
const commentId = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;

export async function readDispatchThread(
  work: Pick<DispatchAskTarget, "id" | "issue"> & { item: string; arrived: string },
  owner: string,
  asOf: string,
  read: EvidenceRead
): Promise<Evidence[]> {
  const cutoff = timestampMicros(asOf);
  const arrived = timestampMicros(work.arrived);
  if (cutoff === undefined || arrived === undefined)
    throw new UnreadableJudgeFact(`Cannot establish the thread cutoff for ${work.item}`);
  if (cutoff < arrived) return [];
  const path = `${askPath(work.id)}?include=thread`;
  const ask = matchingAsk(await read(path, asOf), work.id, path);
  const opened = timestampMicros(stringField(ask, "created_at"));
  const replies = field(field(ask, "thread"), "replies");
  if (
    ask.issue_key !== (work.issue ?? null) ||
    opened === undefined ||
    (replies !== null && !Array.isArray(replies))
  )
    throw new UnreadableJudgeFact(`Cannot read the item's own reply thread at ${path}`);
  const evidence: Evidence[] = [];
  for (const reply of replies ?? []) {
    const actor = asObject(field(reply, "author"));
    if (
      actor?.kind !== "user" ||
      stringField(actor, "id").toLowerCase() !== owner.toLowerCase() ||
      actor.act != null ||
      field(reply, "deleted_at") != null
    )
      continue;
    const at = timestampMicros(stringField(reply, "created_at"));
    if (at !== undefined && at < opened) continue;
    const id = stringField(reply, "id");
    const body = stringField(reply, "body");
    if (
      !commentId.test(id) ||
      !body.trim() ||
      at === undefined ||
      at > cutoff ||
      field(reply, "ask_id") !== work.id
    )
      throw new UnreadableJudgeFact(
        `Cannot read an owner reply bound to the item's thread at ${path}`
      );
    evidence.push({ link: `${work.item}/comment/${id}`, text: body });
  }
  return evidence;
}

function reviewId(value: unknown) {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? String(value) : "";
}

export function manualCoverStoppedAt(
  { kind, project }: { kind: string; project: string },
  records: readonly ProxyEntry[]
): string | undefined {
  let earliest: { at: string; time: bigint } | undefined;
  for (const record of records) {
    if (
      record.type !== "cover_cutoff" ||
      record.actor !== "manual_cover" ||
      record.kind !== kind ||
      (record.project !== undefined
        ? record.project !== project
        : Array.isArray(record.retained_projects) && record.retained_projects.includes(project))
    ) {
      continue;
    }
    const time = timestampMicros(record.at);
    if (time !== undefined && (!earliest || time < earliest.time))
      earliest = { at: record.at, time };
  }
  return earliest?.at;
}

export async function readGitHubJudgementReviews(
  item: string,
  owner: string,
  asOf: string,
  proxyReviewIds: readonly string[],
  read: EvidenceRead,
  coverStoppedAt?: string
): Promise<Evidence[]> {
  const url = URL.parse(item);
  const pull = /^\/([A-Za-z0-9._-]+)\/([A-Za-z0-9._-]+)\/pull\/([1-9]\d*)$/.exec(
    url?.pathname ?? ""
  );
  const cutoff = timestampMicros(asOf);
  const coverCutoff = timestampMicros(coverStoppedAt ?? "");
  if (url?.origin !== "https://github.com" || !pull || cutoff === undefined)
    throw new UnreadableJudgeFact(`Cannot establish the GitHub review source for ${item}`);
  const [, organization, repo, number] = pull;
  const target = `repos/${organization}/${repo}/pulls/${number}`;
  const proxy = new Set(proxyReviewIds);
  const evidence: Evidence[] = [];
  for (const kind of ["reviews", "comments"] as const) {
    const readReview = kind === "reviews";
    const seen = new Set<string>();
    for (let page = 1; ; page++) {
      const path = `${target}/${kind}?per_page=100&page=${page}`;
      const rows = await read(path);
      if (!Array.isArray(rows) || rows.length > 100)
        throw new UnreadableJudgeFact(`Cannot read the GitHub ${kind} list at ${path}`);
      for (const row of rows) {
        const id = reviewId(field(row, "id"));
        if (!id || seen.has(id))
          throw new UnreadableJudgeFact(`Unreadable GitHub review identity at ${path}`);
        seen.add(id);
        if (
          stringField(field(row, "user"), "login").toLowerCase() !== owner.toLowerCase() ||
          proxy.has(readReview ? id : reviewId(field(row, "pull_request_review_id")))
        )
          continue;
        const kindState = readReview ? stringField(row, "state") : "";
        if (readReview && !["APPROVED", "CHANGES_REQUESTED", "COMMENTED"].includes(kindState))
          continue;
        const at = timestampMicros(stringField(row, readReview ? "submitted_at" : "created_at"));
        if (at === undefined)
          throw new UnreadableJudgeFact(`Unreadable owner review time at ${path}`);
        if (coverCutoff === undefined || at <= coverCutoff || at > cutoff) continue;
        const changed = readReview ? at : timestampMicros(stringField(row, "updated_at"));
        if (changed === undefined || changed > cutoff)
          throw new UnreadableJudgeFact(
            `GitHub did not return the owner comment at the verdict cutoff at ${path}`
          );
        const link = stringField(row, "html_url");
        const body = stringField(row, "body");
        const subject = readReview ? kindState : stringField(row, "path");
        if (!link.startsWith(`${item}#`) || (!readReview && (!body.trim() || !subject)))
          throw new UnreadableJudgeFact(`Cannot bind the owner review wording at ${path}`);
        evidence.push({ link, text: [subject, body].filter(Boolean).join("\n") });
      }
      if (rows.length < 100) break;
    }
  }
  return evidence;
}
