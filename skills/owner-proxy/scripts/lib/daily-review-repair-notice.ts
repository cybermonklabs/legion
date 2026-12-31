import {
  type NoticeTarget,
  type RepairContext,
  RepairRefused,
  type ReviewRepairDelivery,
  type ReviewRepairReceipt,
  type ReviewRepairRequest,
  sameLogin,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import { replayRepairWrite } from "./daily-review-repair-journal.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";

export async function sendRepairNotice(
  { original, correction, delivery }: RepairContext,
  target: NoticeTarget,
  repair: ReviewRepairReceipt,
  attempt: ProxyEntry | undefined,
  checkpoint: {
    committed: boolean;
    claim: (request: (entry: ProxyEntry) => ReviewRepairRequest) => Promise<ProxyEntry>;
    beforeSend: () => Promise<void>;
  }
): Promise<ReviewRepairReceipt | undefined> {
  const detail = target.newerRun
    ? `Run ${original.item} already proceeded. It needs ${target.newerRun}.`
    : `The owner corrected the proxy's act on ${original.item}. The repair is recorded at ${repair.link}.`;
  const marker = (id: string) => `<!-- owner-proxy-repair-notice:${id} -->`;
  const noticeBody = (id: string) =>
    `${target.source === "github" ? `@${target.recipient} ` : ""}${detail}\n\n` +
    `Owner correction ${correction.link}\n\n${marker(id)}`;
  const request = (entry: ProxyEntry): ReviewRepairRequest => {
    const body = noticeBody(entry.id);
    return {
      source: target.source,
      path: target.path,
      authority: "session",
      key: entry.id,
      body:
        target.source === "dispatch"
          ? {
              body,
              actor: { kind: "session", id: entry.session },
              mentions: [{ target: target.recipient }],
              ...(target.thread && { ask_id: target.thread }),
            }
          : { body },
    };
  };
  const started = attempt ?? (await checkpoint.claim(request));
  const read = () =>
    readNotice(delivery, target, started.session, noticeBody(started.id), marker(started.id));
  if (attempt) {
    const receipt = await read();
    if (receipt !== undefined) return receipt ?? undefined;
    if (checkpoint.committed) return;
  }
  const expected = request(started);
  const write = attempt ? replayRepairWrite(started, expected) : expected;
  if (!write) return;
  await checkpoint.beforeSend();
  await delivery.request(write).catch((error: unknown) => {
    if (error instanceof RepairRefused) throw error;
  });
  return (await read()) ?? undefined;
}

async function readNotice(
  delivery: ReviewRepairDelivery,
  target: NoticeTarget,
  session: string,
  body: string,
  marker: string
): Promise<ReviewRepairReceipt | null | undefined> {
  const path =
    target.source === "github"
      ? `${target.path}?per_page=100&sort=created&direction=desc`
      : target.path;
  const rows = await delivery.request({ source: target.source, path });
  if (!Array.isArray(rows)) throw new Error("The notice list could not be read");
  let invalidProof = false;
  for (const row of rows) {
    const id = field(row, "id");
    const at = field(row, "created_at");
    const content = field(row, "body");
    if (typeof content === "string" && !content.includes(marker)) continue;
    invalidProof = true;
    if (content !== body || !time(at)) continue;
    if (target.source === "dispatch") {
      const writer = field(row, "author");
      if (
        text(id) &&
        field(writer, "kind") === "session" &&
        field(writer, "id") === session &&
        !field(row, "deleted_at") &&
        (!target.thread || field(row, "ask_id") === target.thread) &&
        (!target.artifactId ||
          (field(row, "issue_key") === null && field(row, "artifact_id") === target.artifactId))
      ) {
        return { id, link: `${target.link}/comment/${id}`, at };
      }
    } else {
      const link = field(row, "html_url");
      const author = field(field(row, "user"), "login");
      if (
        typeof id === "number" &&
        link === `${target.link}#issuecomment-${id}` &&
        text(author) &&
        !sameLogin(author, target.recipient)
      )
        return { id: String(id), link, at };
    }
  }
  if (invalidProof) return null;
}
