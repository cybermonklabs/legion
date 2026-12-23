import { describe, expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { daemonActorEvent, noneNote } from "./multi-repo-acceptance-harness.ts";
import { runJq } from "./run-jq.ts";

interface Event {
  seq: number;
  type: string;
  actor: { kind: string; id: string };
  payload: Record<string, unknown>;
}

function judge(name: string, args: Record<string, string>, events: readonly Event[]): unknown {
  const program = fileURLToPath(new URL(`./${name}.jq`, import.meta.url));
  const argv = Object.entries(args).flatMap(([key, value]) => ["--arg", key, value]);
  return JSON.parse(runJq([...argv, "-f", program], JSON.stringify(events)));
}

const project = "ACME";
const daemon = { kind: "session", id: `legion-daemon:${project}` };
const outbox = "\n\n<!-- legion-outbox: x -->";

const deleted: Event = {
  seq: 12,
  type: "message.created",
  actor: daemon,
  payload: { id: "m-deleted", deleted_at: "2026-11-21T10:50:00Z", deleted_by: daemon },
};
const standing: Event = daemonActorEvent(project, 11, `${noneNote}${outbox}`);
const closed: Event = {
  seq: 10,
  type: "issue.closed",
  actor: daemon,
  payload: { status: "done" },
};
const newestFirst = [deleted, standing, closed];
const says = (body: string): Event => ({ ...standing, payload: { ...standing.payload, body } });

const keptNote =
  "Legion did not move this issue off acme/smoke-t: the implement App is not installed on acme/smoke-x. Install it on acme/smoke-x, or set another repository (the issue header's Repository picker, or dispatch issue-update --repo owner/name). Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on acme/smoke-x.";

describe("multi-repo-none-note.jq (multi-repo-acceptance.sh's negative no-repo)", () => {
  const args = { actor: daemon.id, none: noneNote };

  test("passes over the newest message, deleted: the standing none-note is the latest note", () => {
    expect(judge("multi-repo-none-note", args, newestFirst)).toBe(true);
  });

  test("beside the deleted message, a standing kept-repository note as the latest is no none-note", () => {
    expect(
      judge("multi-repo-none-note", args, [deleted, says(`${keptNote}${outbox}`), closed])
    ).toBe(false);
  });
});

describe("multi-repo-kept-note.jq (multi-repo-acceptance.sh's negative repo-edit)", () => {
  const args = {
    actor: daemon.id,
    opening: "Legion did not move this issue off acme/smoke-t: ",
    lead: " Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on ",
    x: "acme/smoke-x",
  };

  test("passes over the deleted message: no standing message is the kept-repository note", () => {
    expect(judge("multi-repo-kept-note", args, newestFirst)).toBe(false);
  });

  test("finds the standing kept-repository note beside the deleted message", () => {
    expect(
      judge("multi-repo-kept-note", args, [deleted, says(`${keptNote}${outbox}`), closed])
    ).toBe(true);
  });
});
