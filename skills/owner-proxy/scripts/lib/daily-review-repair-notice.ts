import {
  type NoticeTarget,
  type RepairContext,
  RepairRefused,
  type ReviewRepairReceipt,
  sameLogin,
  text,
  time,
} from "./daily-review-repair-contract.ts";
import type { ProxyEntry } from "./entry.ts";
import { field } from "./json.ts";

export async function sendRepairNotice(
  { original, correction, delivery }: RepairContext,
  target: NoticeTarget,
  repair: ReviewRepairReceipt,
  attempt: ProxyEntry | undefined,
  claim: () => Promise<ProxyEntry>
): Promise<ReviewRepairReceipt | undefined> {
  const send = !attempt;
  const started = attempt ?? (await claim());
  const detail = target.newerRun
    ? `Run ${original.item} already proceeded. It needs ${target.newerRun}.`
    : `The owner corrected the proxy's act on ${original.item}. The repair is recorded at ${repair.link}.`;
  const body =
    `${target.source === "github" ? `@${target.recipient} ` : ""}${detail}\n\n` +
    `Owner correction ${correction.link}\n\n<!-- owner-proxy-repair-notice:${started.id} -->`;
  if (send) {
    await delivery
      .request({
        source: target.source,
        path: target.path,
        authority: "session",
        key: started.id,
        body:
          target.source === "dispatch"
            ? {
                body,
                actor: { kind: "session", id: started.session },
                mentions: [{ target: target.recipient }],
                ...(target.thread && { ask_id: target.thread }),
              }
            : { body },
      })
      .catch(() => undefined);
  }
  const path =
    target.source === "github"
      ? `${target.path}?per_page=100&sort=created&direction=desc`
      : target.path;
  const rows = await delivery.request({ source: target.source, path });
  if (!Array.isArray(rows)) throw new RepairRefused("The notice list could not be read");
  for (const row of rows) {
    const id = field(row, "id");
    const at = field(row, "created_at");
    if (field(row, "body") !== body || !time(at)) continue;
    if (target.source === "dispatch") {
      const writer = field(row, "author");
      if (
        text(id) &&
        field(writer, "kind") === "session" &&
        field(writer, "id") === started.session &&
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
}
