import { describe, expect, test } from "bun:test";
import { fileURLToPath } from "node:url";
import { runJq } from "./run-jq.ts";

// stage4b-report-posted.jq, run as stage4b-sandbox-tree.sh's report_posted runs it over the report
// issue's events, oldest first (lib/workflow.sh's dispatch_events, which pages through
// ?after=<seq>). Dispatch lets a message's author delete it (dispatch://INFRA-1523): an event read
// then gives its message.created with deleted_at set and no body. The filter takes such a message
// as not posted, so the proof neither stops on its missing body nor counts it, and still finds a
// standing message that matches.

interface Event {
  seq: number;
  type: string;
  actor: { kind: string; id: string };
  payload: Record<string, unknown>;
}

/**
 * Runs lib/stage4b-report-posted.jq over EVENTS with ARGS as its `--arg` pairs, as the script does,
 * and returns its answer. The script adds -e, which only turns a false answer into exit 1; without
 * it, a non-zero exit is a jq error, which runJq throws.
 */
function judge(args: Record<string, string>, events: readonly Event[]): unknown {
  const program = fileURLToPath(new URL("./stage4b-report-posted.jq", import.meta.url));
  const argv = Object.entries(args).flatMap(([key, value]) => ["--arg", key, value]);
  return JSON.parse(runJq([...argv, "-f", program], JSON.stringify(events)));
}

// The controller posts the report as its own session ($controller_session, the daemon state's
// controllerLocator.sessionId), so the fixture's two messages are the controller's.
const controller = { kind: "session", id: "019aa2c4-5d3e-7f10-8b6a-2c9e4f1d7a35" };
const args = { s: controller.id, tree: "LEGSMOKE-41" };

// The issue's events: a message its author deleted, a standing message that is no report, and the
// issue's close. The deleted message takes the lowest seq, so it comes ahead of the standing one,
// and a filter that read a body before it asked deleted_at would stop on it before a standing match
// could end its search.
const deleted: Event = {
  seq: 10,
  type: "message.created",
  actor: controller,
  payload: { id: "m-deleted", deleted_at: "2026-11-21T10:50:00Z", deleted_by: controller },
};
const says = (body: string): Event => ({
  seq: 11,
  type: "message.created",
  actor: controller,
  payload: { body },
});
const closed: Event = {
  seq: 12,
  type: "issue.closed",
  actor: controller,
  payload: { status: "done" },
};

describe("stage4b-report-posted.jq (stage4b-sandbox-tree.sh's report_posted)", () => {
  test("passes over the deleted message: no standing message is the report", () => {
    expect(judge(args, [deleted, says("A note that is no report."), closed])).toBe(false);
  });

  test("finds the controller's standing report naming the tree and the free slots beside the deleted message", () => {
    const report = says(
      "Daily report for LEGSMOKE: LEGSMOKE-41 is implementing; 2 of 4 slots free."
    );
    expect(judge(args, [deleted, report, closed])).toBe(true);
  });
});
