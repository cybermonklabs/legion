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

// An issue's events: a post its author deleted, a standing note of the daemon's (its none-note,
// the daemon's refusal to admit an issue whose repository resolves to none), and the issue's close.
// The deleted post comes ahead of the standing one, so a
// filter that read a body before it asked deleted_at would stop on it before a standing match
// could end its search.

/** A post of TYPE at SEQ, which its author deleted. */
function deletedPost(type: "comment.created" | "message.created", seq: number): Event {
  return {
    seq,
    type,
    actor: daemon,
    payload: { id: `${type}-deleted`, deleted_at: "2026-11-21T10:50:00Z", deleted_by: daemon },
  };
}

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

// The notes of a daemon before comments, each a message.created.
const deleted = deletedPost("message.created", 12);
const standing: Event = daemonActorEvent(
  project,
  11,
  `${noneNote}${outbox}`,
  undefined,
  "message.created"
);
/** The events newest first (seq 12, 11, 10), as multi-repo-acceptance.sh reads them. */
const newestFirst = [deleted, standing, closed];
/** The standing message, saying BODY. */
const says = (body: string): Event => ({ ...standing, payload: { ...standing.payload, body } });

// The notes of the daemon, each a comment.created, newer than the messages above.
const deletedComment = deletedPost("comment.created", 13);
const noneComment: Event = daemonActorEvent(project, 12, `${noneNote}${outbox}`);
const keptComment: Event = daemonActorEvent(project, 12, `${keptNote}${outbox}`);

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

  test("passes over the newest comment, deleted: the standing none-note comment is the latest note", () => {
    expect(judge("multi-repo-none-note", args, [deletedComment, noneComment, closed])).toBe(true);
  });

  test("beside a deleted comment, a kept-repository note in a comment, newer than a none-note message, is the latest note and no none-note", () => {
    expect(
      judge("multi-repo-none-note", args, [deletedComment, keptComment, standing, closed])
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

  test("finds the standing kept-repository note in a comment beside a deleted comment", () => {
    expect(judge("multi-repo-kept-note", args, [deletedComment, keptComment, closed])).toBe(true);
  });
});
