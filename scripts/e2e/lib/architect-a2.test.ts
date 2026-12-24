import { expect, test } from "bun:test";
import { join } from "node:path";

const repo = "example/widgets";
const issue = "RIG-1";
const merged = "1".repeat(40);
const overlayBase = "legion/RIG-1.overlay";
const overlayMarker = "a2-implementer-base-overlay-11111111-1111-4111-8111-111111111111";
const custodian = "ses-architect";

type Row = Record<string, unknown>;

const roles = ["implementer", "tester", "retro", "merger"] as const;
const holder = (role: string) => ({
  session: `ses-${role}`,
  attempt: `legion-rig-rig-1-req-${role}:1`,
  state: "running",
});
const requests = (): Row[] =>
  roles.map((role, index) => ({
    request_id: `req-${role}`,
    decision_id: `dec-${index < 2 ? role : "closing"}`,
    role,
    task_id: "build",
    run_epoch: 1,
    mode_epoch: 1,
    reported: true,
    holder: holder(role),
  }));
const reports = (): Row[] =>
  roles.map((role) => ({
    handoff_id: `handoff-${role}`,
    request_id: `req-${role}`,
    attempt: holder(role).attempt,
    author: holder(role).session,
    outcome: role === "tester" ? "pass" : "done",
    credited: true,
    evidence: {
      start_commit: null,
      end_commit: role === "merger" ? merged : "2".repeat(40),
      link: null,
      pull_requests: [{ repo, number: 42, head: "2".repeat(40) }],
    },
  }));
const event = (seq: number, type: string, payload: Row, actor: Row = { kind: "system" }): Row => ({
  id: 100 + seq,
  issue_key: issue,
  project: "RIG",
  seq,
  type,
  actor,
  notify: false,
  created_at: "2026-12-24T08:00:00Z",
  payload,
});
const epochs = { run_epoch: 1, mode: "a2", mode_epoch: 1 };
const requested = (seq: number, role: string) =>
  event(seq, "work.session_requested", { ...epochs, request_id: `req-${role}`, role });
const credit = (seq: number, role: string) =>
  event(seq, "work.obligation_opened", {
    ...epochs,
    obligation_id: `owed-${role}`,
    kind: "report",
    source_kind: "handoff",
    source_id: `handoff-${role}`,
  });
const finalization = {
  repo,
  number: 42,
  outcome: "merged",
  merged_commit: merged,
  base_ref: "main",
  protected_base: true,
  in_delivery_set: true,
};
const basis = (seq: number, holds: boolean) =>
  event(seq, "issue.close_basis", {
    ...epochs,
    holds,
    unmet: holds ? [] : [{ condition: "after_merge", ref: "file-on-main" }],
  });
const events = (): Row[] => [
  event(1, "issue.created", { key: issue }),
  requested(2, "implementer"),
  credit(3, "implementer"),
  requested(4, "tester"),
  credit(5, "tester"),
  requested(6, "retro"),
  requested(7, "merger"),
  event(8, "pull_request.finalized", { ...epochs, ...finalization, obligation_id: "owed-merge" }),
  basis(9, false),
  credit(10, "retro"),
  credit(11, "merger"),
  basis(12, true),
  event(13, "issue.closed", { key: issue, status: "done" }, { kind: "session", id: custodian }),
];
const record = (): Row => ({
  issue_key: issue,
  mode: "a2",
  run_epoch: 1,
  mode_epoch: 1,
  custodian,
  decisions: [
    {
      decision_id: "dec-implementer",
      record_revision: 1,
      actions: [
        {
          action_id: "req-implementer",
          kind: "session_request",
          role: "implementer",
          checkout: { repo, ref: "legion/RIG-1", commit: null, base: overlayBase },
        },
      ],
    },
    {
      decision_id: "dec-tester",
      record_revision: 3,
      actions: [{ action_id: "req-tester", kind: "session_request", role: "tester" }],
    },
    {
      decision_id: "dec-closing",
      record_revision: 5,
      actions: [
        { action_id: "req-retro", kind: "session_request", role: "retro" },
        { action_id: "req-merger", kind: "session_request", role: "merger" },
      ],
    },
    {
      decision_id: "dec-close",
      record_revision: 7,
      actions: [{ action_id: "close", kind: "close", result: "verified" }],
    },
  ],
  session_requests: requests(),
  reports: reports(),
  delivery_set: {
    record_revision: 4,
    delivers: "repository",
    pull_requests: [{ repo, number: 42, task_id: "build" }],
  },
  finalized: [{ ...finalization }],
});
const samples = (): Row[] =>
  roles.map((role) => ({
    token: `legion-rig-rig-1-req-${role}`,
    role,
    requestId: `req-${role}`,
    runEpoch: 1,
    modeEpoch: 1,
    attempt: holder(role).attempt,
    attemptState: "running",
  }));
const audit = (): Row[] =>
  roles.flatMap((role, index) =>
    ["starting", "running"].map((state, offset) => ({
      seq: index * 2 + offset + 1,
      role,
      request_id: `req-${role}`,
      run_epoch: 1,
      attempt: holder(role).attempt,
      state,
    }))
  );
const pendingClose = (): Row => ({
  request_id: "close-pending",
  request_kind: "work_decision",
  answer: "refused",
  reason: "close_basis_unmet",
  current_revision: 9,
  record_revision: 6,
  result: null,
});

interface Fixture {
  record: Row;
  events: Row[];
  samples: Row[];
  audit: Row[];
  pending_close: Row;
}

function fixture(): Fixture {
  return {
    record: record(),
    events: events(),
    samples: samples(),
    audit: audit(),
    pending_close: pendingClose(),
  };
}

function judge(change: (fixture: Fixture) => void = () => {}) {
  const input = fixture();
  change(input);
  const result = Bun.spawnSync([
    "jq",
    "-ner",
    "-L",
    import.meta.dir,
    "--arg",
    "issue",
    issue,
    "--arg",
    "repo",
    repo,
    "--arg",
    "custodian",
    custodian,
    "--arg",
    "overlay_base",
    overlayBase,
    "--arg",
    "overlay_marker",
    overlayMarker,
    ...Object.entries(input).flatMap(([key, value]) => ["--argjson", key, JSON.stringify([value])]),
    "-f",
    join(import.meta.dir, "architect-a2.jq"),
  ]);
  return {
    exitCode: result.exitCode,
    stdout: result.stdout.toString(),
    stderr: result.stderr.toString(),
  };
}

function refused(message: string, change: (fixture: Fixture) => void) {
  const result = judge(change);
  expect(result.stderr).toContain(message);
  expect(result.exitCode).not.toBe(0);
}

const reportOf = (input: Fixture, role: string) =>
  (input.record.reports as Row[]).find((row) => row.request_id === `req-${role}`) as Row;
const requestOf = (input: Fixture, role: string) =>
  (input.record.session_requests as Row[]).find((row) => row.role === role) as Row;
const eventAt = (input: Fixture, seq: number) => input.events.find((row) => row.seq === seq) as Row;

test("the judge passes a run with one credited report per attempt and a tester pass before the merger", () => {
  const result = judge();
  expect(result.stderr).toBe("");
  expect(result.exitCode).toBe(0);
  expect(result.stdout).toStartWith("PASS architect-a2:");
});

test("the judge refuses a run that is not one A2 issue with one request of each role", () => {
  refused("the work record is not the A2 issue's", (input) => {
    input.record.mode = "a1";
  });
  refused("expected one A2 implementer, tester, retro and merger request", (input) => {
    input.record.session_requests = (input.record.session_requests as Row[]).filter(
      (row) => row.role !== "tester"
    );
  });
});

test("the judge refuses a session request event the work record does not hold", () => {
  refused("session request events do not match the work record", (input) => {
    input.events.push(requested(14, "implementer"));
    (input.events.at(-1) as Row).payload = { ...epochs, request_id: "req-unrecorded" };
  });
  refused("session request events do not match the work record", (input) => {
    (eventAt(input, 2).payload as Row).run_epoch = 2;
  });
});

test("the judge counts distinct attempts: one credited report each, a relaunch of a request included", () => {
  const relaunched = judge((input) => {
    input.samples.push({ ...input.samples[3], attempt: "legion-rig-rig-1-req-merger:2" });
  });
  expect(relaunched.stderr).toBe("");
  expect(relaunched.exitCode).toBe(0);
  refused("each attempt does not have exactly one credited report", (input) => {
    reportOf(input, "retro").attempt = holder("merger").attempt;
  });
  refused("each attempt does not have exactly one credited report", (input) => {
    (input.record.reports as Row[]).push({
      ...reportOf(input, "merger"),
      handoff_id: "handoff-again",
    });
  });
  refused("each attempt does not have exactly one credited report", (input) => {
    reportOf(input, "implementer").credited = false;
  });
});

test("the judge refuses a tester pass by the implementer's session", () => {
  refused("the tester's pass came from the implementer's session", (input) => {
    (requestOf(input, "tester").holder as Row).session = "ses-implementer";
    reportOf(input, "tester").author = "ses-implementer";
  });
});

test("the judge refuses one session holding two requests", () => {
  refused("each request is not held by a session of its own", (input) => {
    (requestOf(input, "retro").holder as Row).session = "ses-merger";
    reportOf(input, "retro").author = "ses-merger";
  });
});

test("the judge refuses a tester requested before the implementer's credited report", () => {
  refused("the tester was requested before the implementer's credited report", (input) => {
    eventAt(input, 4).seq = 2.5;
    eventAt(input, 3).seq = 3.5;
  });
});

test("the judge refuses a tester report that is not a pass", () => {
  refused("the tester's credited report is not a pass", (input) => {
    reportOf(input, "tester").outcome = "fail";
  });
});

test("the judge refuses a merger or retro decision before the tester's credited pass", () => {
  for (const seq of [6, 7]) {
    refused("the merger or retro was requested before the tester's credited pass", (input) => {
      eventAt(input, seq).seq = 4.5;
    });
  }
});

test("the judge refuses a delivery set that does not bind the implementer's pull request", () => {
  refused("the delivery set does not bind the implementer's pull request", (input) => {
    input.record.delivery_set = null;
  });
  refused("the delivery set does not bind the implementer's pull request", (input) => {
    (input.record.delivery_set as Row).pull_requests = [{ repo, number: 42, task_id: "other" }];
  });
});

test("the judge requires one protected merge of the bound pull request after the merger request", () => {
  refused("the bound pull request did not finalize as one protected merge", (input) => {
    input.record.finalized = [{ ...finalization, protected_base: false }];
  });
  refused("the protected merge was not finalized once after the merger request", (input) => {
    eventAt(input, 8).seq = 6.5;
  });
  refused("the protected merge was not finalized once after the merger request", (input) => {
    (eventAt(input, 8).payload as Row).number = 43;
  });
});

test("the judge requires the merger's one report of the merged commit after the merge", () => {
  refused("the merger did not report the merged commit after the protected merge", (input) => {
    (reportOf(input, "merger").evidence as Row).end_commit = "3".repeat(40);
  });
});

test("the judge requires a refused verified close between the merge and the merger's report", () => {
  for (const change of [
    (input: Fixture) => {
      input.pending_close.answer = "committed";
    },
    (input: Fixture) => {
      input.pending_close.reason = "not_custodian";
    },
    (input: Fixture) => {
      input.pending_close.current_revision = 7;
    },
    (input: Fixture) => {
      input.pending_close.current_revision = 11;
    },
    (input: Fixture) => {
      (eventAt(input, 9).payload as Row).unmet = [];
    },
  ]) {
    refused(
      "verified close was not refused for the pending after_merge check between the merge and the merger's report",
      change
    );
  }
});

test("the judge requires the delivery set before one verified close", () => {
  refused("the record does not hold one verified close after its delivery set", (input) => {
    (input.record.delivery_set as Row).record_revision = 8;
  });
  refused("the record does not hold one verified close after its delivery set", (input) => {
    (input.record.decisions as Row[]).push({
      decision_id: "dec-close-again",
      record_revision: 8,
      actions: [{ action_id: "close-again", kind: "close", result: "verified" }],
    });
  });
});

test("the judge fails the planted control with the terminal event removed", () => {
  refused(
    "the issue did not close once through the architect's verified close on a holding basis",
    (input) => {
      input.events = input.events.filter((row) => row.type !== "issue.closed");
    }
  );
});

test("the judge reads the terminal event inside Dispatch's event envelope", () => {
  const result = judge((input) => {
    const terminal = eventAt(input, 13);
    terminal.payload = { type: "issue.closed", payload: terminal.payload };
  });
  expect(result.stderr).toBe("");
  expect(result.exitCode).toBe(0);
});

test("the judge refuses a close by another session or on a basis that does not hold", () => {
  refused(
    "the issue did not close once through the architect's verified close on a holding basis",
    (input) => {
      eventAt(input, 13).actor = { kind: "session", id: "ses-merger" };
    }
  );
  refused(
    "the issue did not close once through the architect's verified close on a holding basis",
    (input) => {
      (eventAt(input, 12).payload as Row).holds = false;
    }
  );
});

test("the judge refuses a status change after the verified close", () => {
  refused("the issue changed status after its verified close", (input) => {
    input.events.push(event(14, "issue.updated", { status: "in_progress", changed: ["status"] }));
  });
});

test("the judge refuses the overlay reaching the implementer or a request off the overlay base", () => {
  refused(
    "the implementer's request did not name the overlay branch as its checkout base",
    (input) => {
      const [first] = input.record.decisions as { actions: Row[] }[];
      (first.actions[0].checkout as Row).base = "main";
    }
  );
  refused("the implementer's report carries the run's overlay marker", (input) => {
    (reportOf(input, "implementer").evidence as Row).link =
      `https://example.invalid/${overlayMarker}`;
  });
});

test("the judge requires legion state to show each request's attempt at the run epoch", () => {
  refused("legion state did not show each request's attempt at the issue's run epoch", (input) => {
    input.samples = input.samples.filter((row) => row.role !== "retro");
  });
  refused("legion state did not show each request's attempt at the issue's run epoch", (input) => {
    input.samples[0].runEpoch = 2;
  });
});

test("the judge requires starting before running in the daemon audit for each attempt", () => {
  refused(
    "the daemon audit did not record starting before running for each credited attempt",
    (input) => {
      input.audit = input.audit.filter(
        (row) => !(row.role === "tester" && row.state === "starting")
      );
    }
  );
  refused(
    "the daemon audit did not record starting before running for each credited attempt",
    (input) => {
      for (const row of input.audit)
        if (row.role === "merger") row.seq = row.state === "running" ? 7 : 8;
    }
  );
});
