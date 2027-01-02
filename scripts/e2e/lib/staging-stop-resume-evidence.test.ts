import { expect, test } from "bun:test";
import type { DispatchEvent } from "./staging-stop-resume-check";
import {
  type StopResumeEvidence,
  type StopResumeSubject,
  verifyStagingStopResume,
} from "./staging-stop-resume-evidence";

function at(minute: number, seconds = 0) {
  return new Date(Date.UTC(2026, 0, 1, 0, minute, seconds)).toISOString();
}

const subject: StopResumeSubject = {
  store: "disposable-store",
  project: "TOUR",
  issue: "TOUR-8",
  user: "member@example.org",
  operator: "operator@example.org",
  daemonDeploymentUID: "disposable-daemon-deployment",
  baselineSequence: 4,
  startedAt: at(0),
  endedAt: at(70),
  parkedResponders: {
    question: "respondent@example.org",
    approval: "approver@example.org",
    approveChoice: "Approve",
  },
  edit: {
    author: { kind: "session", id: "architect-session", proven: true },
    task: "publish",
    text: "Use revised instructions",
    model: "new-model",
  },
  quietTask: "independent",
  retiredStopCaller: "architect-session",
  expectedRetiredStop: { status: 410, code: "ROUTE_REMOVED" },
  pauseIssues: { live: "TOUR-9", eligible: "TOUR-10", backlogged: "TOUR-11" },
  releases: {
    dispatch: { source: "a".repeat(40), imageDigest: `sha256:${"1".repeat(64)}` },
    daemon: { source: "b".repeat(40), imageDigest: `sha256:${"2".repeat(64)}` },
    worker: { source: "c".repeat(40), imageDigest: `sha256:${"3".repeat(64)}` },
  },
};

function event(
  issue: string,
  seq: number,
  minute: number,
  type: string,
  payload: DispatchEvent["payload"]
): DispatchEvent {
  return {
    id: 100 * Number(issue.split("-").at(-1)) + seq,
    issue_key: issue,
    project: subject.project,
    seq,
    type,
    actor: { kind: "user", id: subject.user, proven: true },
    created_at: at(minute),
    payload,
  };
}

function page(
  issue: string,
  after: number,
  body: DispatchEvent[],
  limit = 2
): StopResumeEvidence["pages"][number] {
  return {
    store: subject.store,
    readAt: body.at(-1)?.created_at ?? at(70),
    request: { method: "GET", path: `/api/v2/issues/${issue}/events`, query: { after, limit } },
    response: { status: 200, body: { items: body, total: body.length } },
  };
}

function launch(issue: string, task: string, role: string, number: number, pid: number) {
  return {
    issue,
    task,
    role,
    number,
    pid,
    attempt: `attempt-${pid}`,
    binding: `binding-${pid}`,
    session: `session-${pid}`,
    generation: 1 + number,
    podUID: `pod-${issue}`,
    launcherID: `launcher-${pid}`,
    startTicks: 1000 + pid,
    imageDigest: subject.releases.worker.imageDigest,
  };
}

function daemonRelease(
  uid: string,
  replicaSetUID: string
): StopResumeEvidence["releases"]["daemon"] {
  const namespace = "test";
  return {
    ...subject.releases.daemon,
    uid,
    pod: {
      kind: "Pod",
      metadata: {
        name: uid,
        uid,
        namespace,
        ownerReferences: [
          {
            apiVersion: "apps/v1",
            kind: "ReplicaSet",
            name: replicaSetUID,
            uid: replicaSetUID,
            controller: true,
          },
        ],
      },
    },
    replicaSet: {
      kind: "ReplicaSet",
      metadata: {
        name: replicaSetUID,
        uid: replicaSetUID,
        namespace,
        ownerReferences: [
          {
            apiVersion: "apps/v1",
            kind: "Deployment",
            name: "daemon",
            uid: subject.daemonDeploymentUID,
            controller: true,
          },
        ],
      },
    },
  };
}

type ObservedLaunch = StopResumeEvidence["launches"]["launches"][number];

function history(
  issue: string,
  status: string,
  revision: number,
  readAt: number,
  launches: ObservedLaunch[]
): StopResumeEvidence["launches"] {
  return {
    readAt: at(readAt),
    launches,
    running: [],
    workflow: {
      issue,
      project: subject.project,
      revision,
      status,
      labeled: true,
      open: true,
      admission: { eligible: status === "todo", blocked_by: [] },
      plan: { id: `plan-${issue}` },
      tasks: [{ key: launches[0]?.task ?? "ready-task", cancelled: false, ready: true }],
      attempts: launches.map((l) => ({
        id: l.attempt,
        task_key: l.task,
        launches: [
          { number: l.number, session: l.session, binding_id: l.binding, role_type: l.role },
        ],
      })),
    },
  };
}

function statusEvent(issue: string, seq: number, minute: number, status: string) {
  return event(issue, seq, minute, "issue.updated", { status, changed: ["status"] });
}

function trace(): StopResumeEvidence {
  const issue = subject.issue;
  const implementation = launch(issue, "publish", "implementation", 1, 31);
  const quiet = launch(issue, "independent", "implementation", 1, 32);
  const review = launch(issue, "publish", "review", 1, 33);
  const quietNext = launch(issue, "independent", "implementation", 2, 34);
  const pauseWorker = launch("TOUR-9", "existing", "implementation", 1, 35);
  const eligible = launch("TOUR-10", "eligible", "implementation", 1, 36);
  const originals = [implementation, quiet].map(
    (worker): StopResumeEvidence["originals"][number] => {
      const connection = { launcherID: worker.launcherID, podUID: worker.podUID };
      const id = `prove-stop-${worker.generation}`;
      const activity = {
        lastTurnStart: at(1),
        lastTurnEnd: at(1),
        lastActivityAt: at(1),
        background: false,
        stream: `activity-${worker.pid}`,
        sequence: 4,
      };
      return {
        first: { at: at(1), launch: worker, running: true, activity: { ...activity } },
        beforeBacklog: { at: at(39), launch: worker, running: true, activity },
        atBacklog: { at: at(40), launch: worker, running: true, activity: { ...activity } },
        ended: {
          request: {
            at: at(41),
            connection: { ...connection },
            frame: { id, generation: worker.generation, graceMs: 3000, proveScope: true },
          },
          result: { at: at(42), connection, frame: { id, scopeEnded: true, ok: true } },
          process: { at: at(43), launch: worker, running: false },
          exit: {
            at: at(41, 30),
            launch: worker,
            connection: { ...connection },
            frame: { lastExit: { generation: worker.generation, code: 0, scopeEnded: true } },
          },
          storedEnd: { launch: worker, endedAt: at(42) },
        },
      };
    }
  );
  const parked = (["backlog", "icebox"] as const).map((status, index) => {
    const parkedIssue = `TOUR-${20 + index}`;
    const resumed = launch(parkedIssue, "parked", "implementation", 1, 38 + index);
    const answer = event(parkedIssue, 9, 51, "ask.answered", {
      id: "ask-1",
      kind: "question",
      answer: { id: "answer-1", user: subject.parkedResponders.question, selected: [] },
    });
    answer.actor.id = subject.parkedResponders.question;
    const approval = event(parkedIssue, 10, 52, "ask.answered", {
      id: "ask-2",
      kind: "approval",
      answer: {
        id: "answer-2",
        user: subject.parkedResponders.approval,
        selected: [subject.parkedResponders.approveChoice],
      },
    });
    approval.actor.id = subject.parkedResponders.approval;
    return {
      issue: parkedIssue,
      status,
      baselineSequence: 8,
      pages: [
        page(parkedIssue, 8, [answer, approval]),
        page(parkedIssue, 10, [statusEvent(parkedIssue, 11, 54, "todo")]),
      ],
      beforeResume: { status, readAt: at(53), sessions: [], openAsks: [] },
      launches: history(parkedIssue, "todo", 11, 60, [{ ...resumed, startedAt: at(55) }]),
      appliedAnswers: [answer, approval].map((response) => ({
        askID: response.payload.id!,
        answerID: response.payload.answer!.id,
        eventID: response.id,
        at: at(56),
        launch: resumed,
      })),
    };
  });
  const backlogged = subject.pauseIssues.backlogged;
  const eligibleHistory = history(eligible.issue, "todo", 10, 61, [
    { ...eligible, startedAt: at(60) },
  ]);
  const backlogHistory = history(backlogged, "backlog", 12, 61, []);
  const rootHistory = history(issue, "todo", 7, 65, [
    { ...implementation, startedAt: at(1) },
    { ...quiet, startedAt: at(1) },
    { ...review, startedAt: at(51) },
    { ...quietNext, startedAt: at(52) },
  ]);
  for (const attempt of rootHistory.workflow.attempts.slice(0, 2)) {
    attempt.launches[0].ended_at = attempt.launches[0].scope_ended_at = at(42);
  }
  rootHistory.running = rootHistory.launches.slice(2);
  eligibleHistory.running = eligibleHistory.launches.slice();
  return {
    store: subject.store,
    project: subject.project,
    releases: {
      dispatch: { ...subject.releases.dispatch, uid: "dispatch-running" },
      daemon: daemonRelease("daemon-before", "rs-current"),
      worker: { ...subject.releases.worker, uid: "worker-running" },
    },
    pages: [
      page(issue, 4, [statusEvent(issue, 5, 40, "backlog")], 1),
      page(issue, 5, [event(issue, 6, 46, "comment.created", {})], 1),
      page(issue, 6, [statusEvent(issue, 7, 50, "todo")]),
    ],
    originals,
    retiredStop: {
      at: at(2),
      callerSession: subject.retiredStopCaller,
      daemonPodUID: "daemon-before",
      request: { method: "POST", path: "/legion/v1/tasks/stop", body: { issue, task: "publish" } },
      response: { status: 410, body: { code: "ROUTE_REMOVED", error: "Task stop was removed." } },
    },
    edit: {
      ...subject.edit,
      author: { ...subject.edit.author },
      before: { at: at(3), launch: implementation, running: true },
      after: { at: at(4), launch: implementation, running: true },
    },
    published: { attempt: implementation.attempt, revision: "d".repeat(40), at: at(5) },
    planAfterStop: { issue, status: "backlog", readAt: at(44), tasks: ["publish", "independent"] },
    restart: {
      project: subject.project,
      operator: subject.operator,
      deploymentUID: subject.daemonDeploymentUID,
      daemonPodUID: "daemon-before",
      at: at(45),
      running: daemonRelease("daemon-after", "rs-next"),
      newReadyAt: at(48),
    },
    resumed: {
      launch: { at: at(53), launch: review, running: true },
      text: subject.edit.text,
      model: subject.edit.model,
    },
    launches: rootHistory,
    pause: {
      stopped: {
        project: subject.project,
        operator: subject.operator,
        deploymentUID: subject.daemonDeploymentUID,
        daemonPodUID: "daemon-after",
        at: at(56),
        answer: { status: 200, body: { pause: { id: 7, since: at(56) } } },
      },
      resumed: {
        project: subject.project,
        operator: subject.operator,
        deploymentUID: subject.daemonDeploymentUID,
        daemonPodUID: "daemon-after",
        at: at(58),
        answer: {
          status: 200,
          body: { pause: { id: 7, since: at(56), endedAt: at(58) }, released: 0 },
        },
      },
      active: [55, 57, 59].map((n) => ({
        at: at(n),
        launch: { ...pauseWorker },
        running: true,
      })) as StopResumeEvidence["pause"]["active"],
      liveIssue: { at: at(57), body: { key: pauseWorker.issue, project: subject.project } },
      eligible: {
        baselineSequence: 8,
        beforePause: {
          at: at(55),
          workflow: {
            ...history(eligible.issue, "todo", 9, 55, []).workflow,
            admission: { eligible: false, blocked_by: ["TOUR-40"] },
          },
        },
        pages: [
          page(eligible.issue, 8, [statusEvent(eligible.issue, 9, 53, "todo")], 1),
          page(
            eligible.issue,
            9,
            [
              {
                ...event(eligible.issue, 10, 57, "issue.eligibility_changed", {
                  key: eligible.issue,
                  eligible: true,
                  unmet_blockers: [],
                }),
                actor: { kind: "system", id: "issue-eligibility" },
              },
            ],
            1
          ),
          page(eligible.issue, 10, []),
        ],
        during: {
          at: at(57),
          workflow: { ...structuredClone(eligibleHistory.workflow), attempts: [] },
          running: [],
        },
        history: eligibleHistory,
      },
      backlogged: {
        baselineSequence: 11,
        pages: [page(backlogged, 11, [statusEvent(backlogged, 12, 52, "backlog")])],
        during: { at: at(57), workflow: structuredClone(backlogHistory.workflow), running: [] },
        history: backlogHistory,
      },
    },
    parked,
  };
}

test("joins recorded launches and actor events to the restart, resume, project pause and parked answers", () => {
  expect(verifyStagingStopResume(subject, trace())).toEqual({ backlog: 5, todo: 7 });
});

test("reads an ordinary launcher stop result without scopeEnded and native launch rows without binding_id", () => {
  const evidence = trace();
  const { request, result, exit } = evidence.originals[0].ended;
  Reflect.deleteProperty(request.frame, "proveScope");
  request.frame.id = "stop-2";
  result.frame = { id: "stop-2", ok: true };
  delete exit.frame.lastExit.scopeEnded;
  Reflect.deleteProperty(evidence.launches.workflow.attempts[0].launches[0], "binding_id");
  expect(verifyStagingStopResume(subject, evidence)).toEqual({ backlog: 5, todo: 7 });
});

test("reads the pinned plain-text refusal of the former operation", () => {
  const evidence = trace();
  evidence.retiredStop.response = { status: 404, body: "404 page not found\n" };
  expect(
    verifyStagingStopResume(
      { ...subject, expectedRetiredStop: { status: 404, body: "404 page not found\n" } },
      evidence
    )
  ).toEqual({ backlog: 5, todo: 7 });
});

test("refuses a retirement response that disagrees with the signed target expectation", () => {
  const expectedRetiredStop = { status: 404 as const, body: "404 page not found\n" };
  expect(() => verifyStagingStopResume({ ...subject, expectedRetiredStop }, trace())).toThrow(
    "former task-stop"
  );
});

test("refuses an unrelated plain-text 404 from the original daemon", () => {
  const evidence = trace();
  evidence.retiredStop.response = { status: 404, body: "issue not found\n" };
  const expectedRetiredStop = { status: 404 as const, body: "404 page not found\n" };
  expect(() => verifyStagingStopResume({ ...subject, expectedRetiredStop }, evidence)).toThrow(
    "former task-stop"
  );
});

test("accounts for a sessionless launch after resume and a reservation that never got a process", () => {
  const evidence = trace();
  const eligible = evidence.pause.eligible.history;
  delete eligible.launches[0].session;
  delete eligible.workflow.attempts[0].launches[0].session;
  const backlogged = evidence.pause.backlogged.history;
  backlogged.workflow.attempts = [
    {
      id: "reservation",
      task_key: "ready-task",
      launches: [{ number: 1, binding_id: "unstarted-binding" }],
    },
  ];
  backlogged.unstarted = [
    {
      issue: subject.pauseIssues.backlogged,
      task_key: "ready-task",
      attempt: "reservation",
      launch: 1,
      binding_id: "unstarted-binding",
      session: "",
      process_generation: 0,
      process_locator: null,
    },
  ];
  expect(verifyStagingStopResume(subject, evidence)).toEqual({ backlog: 5, todo: 7 });
});

test("recognizes a committed move to Todo during the pause as an eligibility change", () => {
  const evidence = trace();
  const candidate = evidence.pause.eligible;
  candidate.beforePause.workflow.status = "backlog";
  candidate.beforePause.workflow.revision = 8;
  candidate.beforePause.workflow.admission.blocked_by = [];
  candidate.during.workflow.revision = candidate.history.workflow.revision = 9;
  candidate.pages = [
    page(subject.pauseIssues.eligible, 8, [
      statusEvent(subject.pauseIssues.eligible, 9, 57, "todo"),
    ]),
  ];
  expect(verifyStagingStopResume(subject, evidence)).toEqual({ backlog: 5, todo: 7 });
});

const faults: [string, string, (evidence: StopResumeEvidence) => void][] = [
  [
    "stale worker build",
    "release pins",
    (e) => {
      e.releases.worker.imageDigest = subject.releases.daemon.imageDigest;
    },
  ],
  [
    "restart with the wrong deployed source",
    "authorized restart",
    (e) => {
      e.restart.running.source = subject.releases.worker.source;
    },
  ],
  [
    "restart with the wrong deployed image",
    "authorized restart",
    (e) => {
      e.restart.running.imageDigest = subject.releases.worker.imageDigest;
    },
  ],
  [
    "restart attributed to the enrolled mover",
    "authorized restart",
    (e) => {
      e.restart.operator = subject.user;
    },
  ],
  [
    "restart of another project",
    "authorized restart",
    (e) => {
      e.restart.project = "DEMO";
    },
  ],
  [
    "restart of another deployment",
    "authorized restart",
    (e) => {
      e.restart.deploymentUID = "shared-daemon-deployment";
    },
  ],
  [
    "restart receipt for a foreign original pod",
    "authorized restart",
    (e) => {
      e.restart.daemonPodUID = "foreign-pod";
    },
  ],
  [
    "restart reported with its original pod still serving",
    "authorized restart",
    (e) => {
      e.restart.running.uid = "daemon-before";
    },
  ],
  [
    "restart before Backlog",
    "authorized restart",
    (e) => {
      e.restart.at = at(39);
    },
  ],
  [
    "readiness before restart",
    "authorized restart",
    (e) => {
      e.restart.newReadyAt = at(44);
    },
  ],
  [
    "readiness after Todo",
    "authorized restart",
    (e) => {
      e.restart.newReadyAt = at(51);
    },
  ],
  [
    "unretired stop",
    "former task-stop",
    (e) => {
      e.retiredStop.response.status = 200;
    },
  ],
  [
    "an unrelated refusal of task stop",
    "former task-stop",
    (e) => {
      e.retiredStop.response.body = { code: "NOT_OWNED", error: "Task not owned" };
    },
  ],
  [
    "the retirement response missing the refusal body text",
    "former task-stop",
    (e) => {
      e.retiredStop.response.body = { code: "ROUTE_REMOVED", error: "" };
    },
  ],
  [
    "a retired stop received after Backlog",
    "former task-stop",
    (e) => {
      e.retiredStop.at = at(41);
    },
  ],
  [
    "a different removed route returning the same refusal",
    "former task-stop",
    (e) => {
      e.retiredStop.request.path = "/legion/v1/issues/status";
    },
  ],
  [
    "the wrong HTTP method at the task-stop route",
    "former task-stop",
    (e) => {
      e.retiredStop.request.method = "GET";
    },
  ],
  [
    "the former request on another issue",
    "former task-stop",
    (e) => {
      e.retiredStop.request.body.issue = "TOUR-90";
    },
  ],
  [
    "the former request on the other original task",
    "former task-stop",
    (e) => {
      e.retiredStop.request.body.task = subject.quietTask;
    },
  ],
  [
    "the former request from a foreign session",
    "former task-stop",
    (e) => {
      e.retiredStop.callerSession = "foreign-session";
    },
  ],
  [
    "idle-timer loss",
    "stay alive",
    (e) => {
      e.originals[1].beforeBacklog.running = false;
    },
  ],
  [
    "a quiet interval of exactly 30 minutes",
    "former idle limit",
    (e) => {
      e.originals[1].first.at = at(9);
      e.retiredStop.at = at(9);
    },
  ],
  [
    "a worker with new activity during the claimed quiet period",
    "former idle limit",
    (e) => {
      e.originals[1].beforeBacklog.activity!.lastActivityAt = at(38);
    },
  ],
  [
    "a quiet worker with active background work",
    "former idle limit",
    (e) => {
      e.originals[1].beforeBacklog.activity!.background = true;
    },
  ],
  [
    "background work reported at the start of the quiet interval",
    "former idle limit",
    (e) => {
      e.originals[1].first.activity!.background = true;
    },
  ],
  [
    "a quiet worker that began a turn it did not end",
    "former idle limit",
    (e) => {
      e.originals[1].beforeBacklog.activity!.lastTurnStart = at(38);
    },
  ],
  [
    "a quiet worker with a different last turn end",
    "former idle limit",
    (e) => {
      e.originals[1].first.activity!.lastTurnEnd = at(0);
      e.originals[1].first.activity!.lastTurnStart = e.originals[1].beforeBacklog
        .activity!.lastTurnStart = at(0);
    },
  ],
  [
    "both quiet reads report a turn that has started without ending",
    "former idle limit",
    (e) => {
      e.originals[1].first.activity!.lastTurnStart =
        e.originals[1].beforeBacklog.activity!.lastTurnStart =
        e.originals[1].atBacklog.activity!.lastTurnStart =
          at(2);
    },
  ],
  [
    "the quiet reads put last activity before the turn ended",
    "former idle limit",
    (e) => {
      e.originals[1].first.activity!.lastActivityAt =
        e.originals[1].beforeBacklog.activity!.lastActivityAt =
        e.originals[1].atBacklog.activity!.lastActivityAt =
          at(0);
    },
  ],
  [
    "both quiet reads put their last activity after the first read",
    "former idle limit",
    (e) => {
      e.originals[1].first.activity!.lastActivityAt =
        e.originals[1].beforeBacklog.activity!.lastActivityAt =
        e.originals[1].atBacklog.activity!.lastActivityAt =
          at(2);
    },
  ],
  [
    "the first quiet read missing the worker's activity",
    "former idle limit",
    (e) => {
      Reflect.deleteProperty(e.originals[1].first, "activity");
    },
  ],
  [
    "the last quiet read missing the worker's activity",
    "former idle limit",
    (e) => {
      Reflect.deleteProperty(e.originals[1].beforeBacklog, "activity");
    },
  ],
  [
    "a quiet process replaced in the last live read",
    "stay alive",
    (e) => {
      const before = e.originals[1].beforeBacklog;
      before.launch = { ...before.launch, startTicks: 999 };
    },
  ],
  [
    "a stop reply for another process generation",
    "launcher stop",
    (e) => {
      e.originals[0].ended.result.frame.id = "prove-stop-1";
    },
  ],
  [
    "a consistent stop request and reply using a foreign command ID",
    "launcher stop",
    (e) => {
      e.originals[0].ended.request.frame.id = e.originals[0].ended.result.frame.id = "prove-stop-1";
    },
  ],
  [
    "a proved-scope command ID on an ordinary stop",
    "launcher stop",
    (e) => {
      e.originals[0].ended.request.frame.proveScope = false;
    },
  ],
  [
    "a stop that did not report scope termination",
    "launcher stop",
    (e) => {
      e.originals[0].ended.result.frame.scopeEnded = false;
    },
  ],
  [
    "a launcher reply that failed",
    "launcher stop",
    (e) => {
      e.originals[0].ended.result.frame.ok = false;
    },
  ],
  [
    "a successful launcher reply that still reports an error",
    "launcher stop",
    (e) => {
      e.originals[0].ended.result.frame.error = "process status is unknown";
    },
  ],
  [
    "the stop request recorded after its reply",
    "launcher stop",
    (e) => {
      e.originals[0].ended.request.at = at(43);
    },
  ],
  [
    "the process exit read recorded before the stop reply",
    "launcher stop",
    (e) => {
      e.originals[0].ended.process.at = at(41);
    },
  ],
  [
    "a stop frame for a different launch generation",
    "launcher stop",
    (e) => {
      e.originals[0].ended.request.frame.generation = 1;
    },
  ],
  [
    "a stop frame with invalid negative grace",
    "launcher stop",
    (e) => {
      e.originals[0].ended.request.frame.graceMs = -1;
    },
  ],
  [
    "the stored end precedes the successful stop reply",
    "launcher stop",
    (e) => {
      e.originals[0].ended.storedEnd.endedAt = at(41);
    },
  ],
  [
    "restart before original exit",
    "before daemon restart",
    (e) => {
      e.originals[1].ended.process.at = at(46);
    },
  ],
  [
    "wrong process incarnation",
    "launcher stop",
    (e) => {
      const p = e.originals[0].ended.process;
      p.launch = { ...p.launch, startTicks: 999 };
    },
  ],
  [
    "the original process still alive after successful launcher reply",
    "launcher stop",
    (e) => {
      e.originals[0].ended.process.running = true;
    },
  ],
  [
    "edit cancelled the original",
    "attempt did not survive",
    (e) => {
      e.edit.after.running = false;
    },
  ],
  [
    "former instruction on the next attempt",
    "edited instructions",
    (e) => {
      e.resumed.model = "old-model";
    },
  ],
  [
    "a later launch of the edited task named as the resumed one",
    "edited instructions",
    (e) => {
      const earlier = {
        ...e.resumed.launch.launch,
        attempt: "attempt-71",
        binding: "binding-71",
        session: "session-71",
        pid: 71,
        startTicks: 1071,
      };
      e.launches.launches.push({ ...earlier, startedAt: at(50, 30) });
      e.launches.workflow.attempts.push({
        id: earlier.attempt,
        task_key: earlier.task,
        launches: [
          {
            number: earlier.number,
            session: earlier.session,
            binding_id: earlier.binding,
            role_type: earlier.role,
          },
        ],
      });
    },
  ],
  [
    "an extra worker started before Backlog with no recorded end",
    "started before Backlog with no recorded end",
    (e) => {
      const extra = {
        ...e.originals[0].first.launch,
        task: "extra",
        attempt: "attempt-72",
        binding: "binding-72",
        session: "session-72",
        pid: 72,
        startTicks: 1072,
      };
      e.launches.launches.push({ ...extra, startedAt: at(20) });
      e.launches.workflow.attempts.push({
        id: extra.attempt,
        task_key: extra.task,
        launches: [
          {
            number: extra.number,
            session: extra.session,
            binding_id: extra.binding,
            role_type: extra.role,
          },
        ],
      });
    },
  ],
  [
    "missing completed publication",
    "implementation publication",
    (e) => {
      e.published.attempt = "another-attempt";
    },
  ],
  [
    "a stopped task dropped from the plan",
    "retained",
    (e) => {
      e.planAfterStop.tasks.pop();
    },
  ],
  [
    "replacement during Backlog",
    "replacement started",
    (e) => {
      e.launches.launches[2].startedAt = at(47);
    },
  ],
  [
    "repeated completed implementation",
    "completed implementation ran again",
    (e) => {
      e.launches.launches[2].role = "implementation";
      e.launches.workflow.attempts[2].launches[0].role_type = "implementation";
    },
  ],
  [
    "unfinished work starts under another task",
    "unfinished sibling",
    (e) => {
      e.launches.launches[3].task = "other";
      e.launches.workflow.attempts[3].task_key = "other";
    },
  ],
  [
    "a captured workflow launch missing from observed history",
    "Incomplete launch history",
    (e) => {
      e.launches.launches.pop();
    },
  ],
  [
    "a workflow launch bound to another session",
    "Incomplete launch history",
    (e) => {
      e.launches.workflow.attempts[0].launches[0].session = "other";
    },
  ],
  [
    "a workflow launch carrying another binding",
    "Incomplete launch history",
    (e) => {
      e.launches.workflow.attempts[0].launches[0].binding_id = "other";
    },
  ],
  [
    "a workflow launch recording another role",
    "Incomplete launch history",
    (e) => {
      e.launches.workflow.attempts[0].launches[0].role_type = "review";
    },
  ],
  [
    "pause terminated the live process",
    "same original live process",
    (e) => {
      e.pause.active[1].running = false;
    },
  ],
  [
    "wrong pause actor",
    "same original live process",
    (e) => {
      e.pause.stopped.operator = subject.user;
    },
  ],
  [
    "wrong project in the pause operation",
    "same original live process",
    (e) => {
      e.pause.stopped.project = "DEMO";
    },
  ],
  [
    "pause receipt for a foreign deployment",
    "same original live process",
    (e) => {
      e.pause.stopped.deploymentUID = "foreign-deployment";
    },
  ],
  [
    "resume receipt for a foreign daemon pod",
    "same original live process",
    (e) => {
      e.pause.resumed.daemonPodUID = "foreign-pod";
    },
  ],
  [
    "a refused pause request",
    "accepted answers",
    (e) => {
      e.pause.stopped.answer.status = 409;
    },
  ],
  [
    "a refused resume request",
    "accepted answers",
    (e) => {
      e.pause.resumed.answer.status = 403;
    },
  ],
  [
    "a resume answer for another pause",
    "accepted answers",
    (e) => {
      e.pause.resumed.answer.body.pause.id = 8;
    },
  ],
  [
    "a resume answer that did not end the pause",
    "accepted answers",
    (e) => {
      Reflect.deleteProperty(e.pause.resumed.answer.body.pause, "endedAt");
    },
  ],
  [
    "pause and resume requests with no answer",
    "accepted answers",
    (e) => {
      Reflect.deleteProperty(e.pause.stopped, "answer");
      Reflect.deleteProperty(e.pause.resumed, "answer");
    },
  ],
  [
    "pause live issue from another project",
    "same original live process",
    (e) => {
      e.pause.liveIssue.body.project = "DEMO";
    },
  ],
  [
    "a running pause process on another issue",
    "process identity",
    (e) => {
      for (const reading of e.pause.active) reading.launch.issue = "TOUR-12";
    },
  ],
  [
    "an eligible issue from a different project",
    "pause population",
    (e) => {
      e.pause.eligible.during.workflow.project = "DEMO";
    },
  ],
  [
    "a Backlog event for a different issue",
    "different project or issue",
    (e) => {
      e.pause.backlogged.pages[0].response.body.items[0].issue_key = subject.pauseIssues.eligible;
    },
  ],
  [
    "eligible before the project pause",
    "ineligible pre-pause read",
    (e) => {
      e.pause.eligible.pages[1].response.body.items[0].created_at = at(55);
    },
  ],
  [
    "a pause issue already eligible at the pre-pause read",
    "ineligible pre-pause read",
    (e) => {
      e.pause.eligible.beforePause.workflow.admission.eligible = true;
    },
  ],
  [
    "a pause issue still ineligible during the pause",
    "became eligible during the pause",
    (e) => {
      e.pause.eligible.during.workflow.admission.eligible = false;
    },
  ],
  [
    "an eligibility payload naming another candidate",
    "became eligible during the pause",
    (e) => {
      e.pause.eligible.pages[1].response.body.items[0].payload.key = subject.pauseIssues.backlogged;
    },
  ],
  [
    "an eligibility event that still reports a blocker",
    "became eligible during the pause",
    (e) => {
      e.pause.eligible.pages[1].response.body.items[0].payload.unmet_blockers = ["TOUR-40"];
    },
  ],
  [
    "an eligibility event reporting an ineligible issue",
    "became eligible during the pause",
    (e) => {
      e.pause.eligible.pages[1].response.body.items[0].payload.eligible = false;
    },
  ],
  [
    "a native workflow revision newer than the final event cut",
    "Incomplete event cut",
    (e) => {
      e.pause.eligible.history.workflow.revision = 11;
    },
  ],
  [
    "eligible only after project resume",
    "became eligible during the pause",
    (e) => {
      e.pause.eligible.during.workflow.revision = 9;
      e.pause.eligible.pages[1].readAt =
        e.pause.eligible.pages[1].response.body.items[0].created_at = at(59);
    },
  ],
  [
    "a Backlog population without a committed Backlog transition",
    "Backlog transition",
    (e) => {
      e.pause.backlogged.pages[0].response.body.items[0].payload.changed = ["title"];
    },
  ],
  [
    "a Backlog transition only after the pause",
    "Backlog transition",
    (e) => {
      e.pause.backlogged.pages[0].readAt =
        e.pause.backlogged.pages[0].response.body.items[0].created_at = at(57);
    },
  ],
  [
    "a Backlog issue changing status on resume",
    "Backlog transition",
    (e) => {
      e.pause.backlogged.history.workflow.status = "todo";
    },
  ],
  [
    "a Backlog issue reported as Todo during the pause",
    "Backlog transition",
    (e) => {
      e.pause.backlogged.during.workflow.status = "todo";
    },
  ],
  [
    "a purported Backlog issue that was closed",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.during.workflow.open = false;
    },
  ],
  [
    "a purported Backlog issue eligible for admission",
    "Backlog transition",
    (e) => {
      e.pause.backlogged.during.workflow.admission.eligible = true;
    },
  ],
  [
    "a Backlog issue without the Legion label",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.during.workflow.labeled = false;
    },
  ],
  [
    "a Backlog issue without a selected plan",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.during.workflow.plan = null;
    },
  ],
  [
    "a Backlog issue without a ready task",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.during.workflow.tasks[0].ready = false;
    },
  ],
  [
    "a Backlog issue whose only ready task was cancelled",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.during.workflow.tasks[0].cancelled = true;
    },
  ],
  [
    "a Backlog issue whose only ready task was closed",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.during.workflow.tasks[0].closed_at = at(54);
    },
  ],
  [
    "a Backlog issue unable to start after resume because its label was removed",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.history.workflow.labeled = false;
    },
  ],
  [
    "a Backlog issue with an unmet blocker",
    "cannot otherwise start",
    (e) => {
      e.pause.backlogged.during.workflow.admission.blocked_by = ["TOUR-40"];
    },
  ],
  [
    "a swap of the two pause population captures",
    "pause population",
    (e) => {
      [e.pause.eligible, e.pause.backlogged] = [
        { ...e.pause.backlogged, beforePause: e.pause.eligible.beforePause },
        e.pause.eligible,
      ];
    },
  ],
  [
    "early eligible start during project pause",
    "start eligible work",
    (e) => {
      e.pause.eligible.history.launches[0].startedAt = at(57);
    },
  ],
  [
    "a launch already registered in the during-pause read",
    "start eligible work",
    (e) => {
      e.pause.eligible.during.workflow.attempts = structuredClone(
        e.pause.eligible.history.workflow.attempts
      );
    },
  ],
  [
    "an unrelated task starts on the eligible issue after resume",
    "start eligible work",
    (e) => {
      e.pause.eligible.history.launches[0].task = "other";
      e.pause.eligible.history.workflow.attempts[0].task_key = "other";
    },
  ],
  [
    "backlogged work starts on project resume",
    "without starting backlogged work",
    (e) => {
      e.pause.backlogged.history.launches = [
        { ...e.pause.eligible.history.launches[0], issue: subject.pauseIssues.backlogged },
      ];
      e.pause.backlogged.history.workflow.attempts = structuredClone(
        e.pause.eligible.history.workflow.attempts
      );
    },
  ],
  [
    "approval opened a new ask while in Icebox",
    "opened an ask",
    (e) => {
      e.parked[1].beforeResume.openAsks.push("new-ask");
    },
  ],
  [
    "answer started a session while in Backlog",
    "started a session",
    (e) => {
      e.parked[0].beforeResume.sessions.push("early-session");
    },
  ],
  [
    "approval launched a process while parked",
    "while TOUR-20 was parked",
    (e) => {
      e.parked[0].launches.launches[0].startedAt = at(53);
    },
  ],
  [
    "the resumed issue lost a retained answer",
    "did not use the original answer",
    (e) => {
      e.parked[1].appliedAnswers.pop();
    },
  ],
  [
    "an approval from the wrong actor",
    "original answer or approval",
    (e) => {
      e.parked[1].pages[0].response.body.items[1].actor.id = subject.user;
    },
  ],
  [
    "a request for changes treated as approval",
    "original answer or approval",
    (e) => {
      e.parked[1].pages[0].response.body.items[1].payload.answer!.selected = ["Request changes"];
    },
  ],
  [
    "a stop reply on another launcher connection",
    "launcher stop",
    (e) => {
      e.originals[0].ended.result.connection.launcherID = "wrong-launcher";
    },
  ],
  [
    "a stop request on another launcher connection",
    "launcher stop",
    (e) => {
      e.originals[0].ended.request.connection.launcherID = "wrong-launcher";
    },
  ],
  [
    "a stop request sent to a foreign worker pod",
    "launcher stop",
    (e) => {
      e.originals[0].ended.request.connection.podUID = "foreign-worker-pod";
    },
  ],
  [
    "a stop reply attributed to a foreign worker pod",
    "launcher stop",
    (e) => {
      e.originals[0].ended.result.connection.podUID = "foreign-worker-pod";
    },
  ],
  [
    "an old Backlog cut reused after project resume",
    "Incomplete launch history",
    (e) => {
      e.pause.backlogged.history.readAt = at(58);
    },
  ],
];
for (const [name, reason, fault] of faults) {
  test(`refuses ${name}`, () => {
    const evidence = trace();
    fault(evidence);
    expect(() => verifyStagingStopResume(subject, evidence)).toThrow(reason);
  });
}

for (const index of [0, 1]) {
  for (const key of ["request", "result", "process", "exit", "storedEnd"] as const) {
    test(`refuses an omitted ${key} observation for original ${index + 1}`, () => {
      const evidence = trace();
      Reflect.deleteProperty(evidence.originals[index].ended, key);
      expect(() => verifyStagingStopResume(subject, evidence)).toThrow("launcher stop");
    });
  }
}

const observerFaults: typeof faults = [
  [
    "short background work between unchanged activity snapshots",
    "former idle limit",
    (e) => {
      const quiet = e.originals[1];
      quiet.beforeBacklog.activity!.sequence = quiet.atBacklog.activity!.sequence = 6;
    },
  ],
  [
    "an activity counter restarted under a different stream identity",
    "former idle limit",
    (e) => {
      e.originals[1].atBacklog.activity!.stream = "replacement-activity-stream";
    },
  ],
  [
    "a final live read that predates the Backlog event cut",
    "Backlog event cut",
    (e) => {
      const quiet = e.originals[1];
      quiet.atBacklog = { ...quiet.beforeBacklog };
    },
  ],
  [
    "a Backlog response first received after the final live read",
    "Backlog event cut",
    (e) => {
      e.pages[0].readAt = at(40, 30);
    },
  ],
  [
    "a sessionless Backlog launch with no runtime account",
    "Incomplete launch history",
    (e) => {
      e.pause.backlogged.history.workflow.attempts = [
        {
          id: "sessionless-attempt",
          task_key: "ready-task",
          launches: [{ number: 1, binding_id: "sessionless-binding" }],
        },
      ];
    },
  ],
  [
    "a declared running process absent from Backlog history",
    "Incomplete launch history",
    (e) => {
      const worker = launch(subject.pauseIssues.backlogged, "ready-task", "implementation", 1, 71);
      e.pause.backlogged.history.running = [{ ...worker, session: undefined }];
    },
  ],
  [
    "an unbound process start during Backlog before Dispatch registered it",
    "replacement started",
    (e) => {
      const worker = launch(subject.issue, "independent", "implementation", 3, 71);
      e.launches.launches.push({ ...worker, session: undefined, startedAt: at(47) });
    },
  ],
  [
    "a sessionless process already declared running during the project pause",
    "start eligible work",
    (e) => {
      const candidate = e.pause.eligible;
      candidate.during.workflow.attempts = structuredClone(candidate.history.workflow.attempts);
      delete candidate.during.workflow.attempts[0].launches[0].session;
      candidate.during.running = [{ ...candidate.history.launches[0], session: undefined }];
    },
  ],
  [
    "a pre-pause workflow read claiming a revision written later",
    "Incomplete event cut",
    (e) => {
      e.pause.eligible.beforePause.at = at(52);
    },
  ],
  [
    "a previously written workflow revision first observed after capture",
    "Incomplete event cut",
    (e) => {
      e.pause.eligible.pages[0].readAt = at(56);
    },
  ],
  [
    "a root launch history claiming a future workflow revision",
    "Incomplete event cut",
    (e) => {
      e.launches.workflow.revision = 8;
    },
  ],
  [
    "a parked launch history claiming a future workflow revision",
    "Incomplete event cut",
    (e) => {
      e.parked[0].launches.workflow.revision = 12;
    },
  ],
  [
    "a process scope that ended after its durable end",
    "launcher stop",
    (e) => {
      const ended = e.originals[0].ended;
      ended.exit.at = at(43);
    },
  ],
  [
    "a native scope end that disagrees with the recorded stop",
    "native launcher stop record",
    (e) => {
      e.launches.workflow.attempts[0].launches[0].scope_ended_at = at(43);
    },
  ],
  [
    "an original process declared running after its saved scope end",
    "declared running after its launcher stop",
    (e) => {
      e.launches.running.push(e.originals[0].first.launch);
    },
  ],
  [
    "a same-image replacement Pod owned by another Deployment",
    "Deployment owner chain",
    (e) => {
      e.restart.running.replicaSet.metadata.ownerReferences[0].uid = "foreign-deployment";
    },
  ],
  [
    "an original daemon Pod whose owner reference names a different ReplicaSet",
    "Deployment owner chain",
    (e) => {
      e.releases.daemon.pod.metadata.ownerReferences[0].uid = "foreign-replicaset";
    },
  ],
];
for (const [name, reason, fault] of observerFaults) {
  test(`refuses ${name}`, () => {
    const evidence = trace();
    fault(evidence);
    expect(() => verifyStagingStopResume(subject, evidence)).toThrow(reason);
  });
}

test("requires each recorded observation to produce the staging verdict", () => {
  const observation = trace();
  for (const key of Object.keys(observation)) {
    const evidence = trace();
    Reflect.deleteProperty(evidence, key);
    expect(() => verifyStagingStopResume(subject, evidence)).toThrow();
  }
});
