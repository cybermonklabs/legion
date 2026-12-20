import { describe, expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { daemonActorEvent, noneNote } from "./multi-repo-acceptance-harness.ts";
import { runJq } from "./run-jq.ts";

// The jq filters the end-to-end proofs judge a posted note with, each run as its script runs it
// over an issue's events, newest first (multi-repo-acceptance.sh's dispatch_events_raw,
// GET /api/v1/issues/<KEY>/events?order=desc). The daemon posts its note as a comment, and a daemon
// before comments posted it as a message; each filter finds a standing note of either kind.
// Dispatch lets a post's author delete it: an event read then gives its created event with
// deleted_at set and no body. Each filter takes such a post as not posted, so a proof neither stops
// on its missing body nor counts it, and still finds a standing note that matches.

interface Event {
  seq: number;
  type: string;
  actor: { kind: string; id: string };
  payload: Record<string, unknown>;
}

/**
 * Runs lib/NAME.jq over EVENTS with ARGS as its `--arg` pairs, as its script does, and returns its
 * answer. A script that reads the exit status adds -e, which only turns a false answer into exit 1;
 * without it, a non-zero exit is a jq error, which runJq throws.
 */
function judge(name: string, args: Record<string, string>, events: readonly Event[]): unknown {
  const program = fileURLToPath(new URL(`./${name}.jq`, import.meta.url));
  const argv = Object.entries(args).flatMap(([key, value]) => ["--arg", key, value]);
  return JSON.parse(runJq([...argv, "-f", program], JSON.stringify(events)));
}

const project = "ACME";
const daemon = { kind: "session", id: `legion-daemon:${project}` };
const outbox = "\n\n<!-- legion-outbox: x -->";

// An issue's events: a message its author deleted, a standing note of the daemon's (its none-note,
// the daemon's refusal to admit an issue whose repository resolves to none), and the issue's close.
// The deleted message comes ahead of the standing one, so a
// filter that read a body before it asked deleted_at would stop on it before a standing match
// could end its search.
const deleted: Event = {
  seq: 12,
  type: "message.created",
  actor: daemon,
  payload: { id: "m-deleted", deleted_at: "2026-11-21T10:50:00Z", deleted_by: daemon },
};
const closed: Event = {
  seq: 10,
  type: "issue.closed",
  actor: daemon,
  payload: { status: "done" },
};

// multi-repo-acceptance.sh's note for a repository edit the daemon cannot apply yet
// (noteRepositoryChangeWaits): the baseline's repository kept, and Dispatch's spelling of the one
// it waits on, on which a role App is not installed.
const keptNote =
  "Legion did not move this issue off acme/smoke-t: the implement App is not installed on acme/smoke-x. Install it on acme/smoke-x, or set another repository (the issue header's Repository picker, or dispatch issue-update --repo owner/name). Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on acme/smoke-x.";

for (const kind of ["comment.created", "message.created"] as const) {
  const standing: Event = daemonActorEvent(project, 11, `${noneNote}${outbox}`, undefined, kind);
  /** The events newest first (seq 12, 11, 10), as multi-repo-acceptance.sh reads them. */
  const newestFirst = [deleted, standing, closed];
  /** The standing note, saying BODY. */
  const says = (body: string): Event => ({ ...standing, payload: { ...standing.payload, body } });

  describe(`multi-repo-none-note.jq (multi-repo-acceptance.sh's negative no-repo), a note posted as ${kind}`, () => {
    const args = { actor: daemon.id, none: noneNote };

    test("passes over the newest post, deleted: the standing none-note is the latest note", () => {
      expect(judge("multi-repo-none-note", args, newestFirst)).toBe(true);
    });

    test("beside the deleted post, a standing kept-repository note as the latest is no none-note", () => {
      expect(
        judge("multi-repo-none-note", args, [deleted, says(`${keptNote}${outbox}`), closed])
      ).toBe(false);
    });
  });

  describe(`multi-repo-kept-note.jq (multi-repo-acceptance.sh's negative repo-edit), a note posted as ${kind}`, () => {
    const args = {
      actor: daemon.id,
      opening: "Legion did not move this issue off acme/smoke-t: ",
      lead: " Legion moves the issue at its next event or at Legion's next boot, once both Legion Apps are installed on ",
      x: "acme/smoke-x",
    };

    test("passes over the deleted post: no standing post is the kept-repository note", () => {
      expect(judge("multi-repo-kept-note", args, newestFirst)).toBe(false);
    });

    test("finds the standing kept-repository note beside the deleted post", () => {
      expect(
        judge("multi-repo-kept-note", args, [deleted, says(`${keptNote}${outbox}`), closed])
      ).toBe(true);
    });
  });
}
