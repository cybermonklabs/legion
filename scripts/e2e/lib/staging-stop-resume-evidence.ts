import {
  type DispatchEvent,
  type DispatchEventPage,
  type StagingSubject,
  isDirectUser,
  isStatusChange,
  readCommittedEvents,
  requireObservation as requireFact,
  stagingMovesFromEvents,
  timestamp as time,
} from "./staging-stop-resume-check";

type ReleaseRole = "dispatch" | "daemon" | "worker";
type ReleasePin = { source: string; imageDigest: string };
type RunningRelease = ReleasePin & { uid: string };
type ControllerRef = {
  apiVersion: string;
  kind: string;
  name: string;
  uid: string;
  controller?: boolean;
};
type KubernetesObject = {
  kind: string;
  metadata: { name: string; namespace: string; uid: string; ownerReferences: ControllerRef[] };
};
type DaemonRelease = RunningRelease & { pod: KubernetesObject; replicaSet: KubernetesObject };
type RetiredStopRefusal = { status: 404 | 405 | 410 } & (
  | { code: string; body?: never }
  | { body: string; code?: never }
);
type Actor = { kind: string; id: string; proven: boolean };
type Launch = {
  issue: string;
  task: string;
  role: string;
  attempt: string;
  binding: string;
  number: number;
  session?: string;
  generation: number;
  podUID: string;
  launcherID: string;
  imageDigest: string;
  pid: number;
  startTicks: number;
};
type Activity = {
  lastTurnStart: string;
  lastTurnEnd: string;
  lastActivityAt: string;
  background: boolean;
  stream: string;
  sequence: number;
};
type LaunchRead = { at: string; launch: Launch; running: boolean; activity?: Activity };
type ObservedLaunch = Launch & { startedAt: string };
type WorkflowLaunch = {
  number: number;
  session?: string;
  binding_id?: string;
  role_type?: string;
  ended_at?: string | null;
  scope_ended_at?: string;
};
type WorkflowLaunchRow = WorkflowLaunch & { task: string };
type UnstartedLaunch = {
  issue: string;
  task_key: string;
  attempt: string;
  launch: number;
  binding_id: string;
  session: "";
  process_generation: 0;
  process_locator: null;
};
type WorkflowSnapshot = {
  issue: string;
  project: string;
  revision: number;
  status: string;
  open: boolean;
  labeled: boolean;
  admission: { eligible: boolean; blocked_by: string[] };
  plan: { id: string } | null;
  tasks: {
    key: string;
    cancelled: boolean;
    ready: boolean;
    launch_ready?: boolean;
    closed_at?: string;
  }[];
  attempts: {
    id: string;
    task_key: string;
    launches: WorkflowLaunch[];
  }[];
};
type WorkflowRead = { at: string; workflow: WorkflowSnapshot };
type LaunchHistory = {
  readAt: string;
  workflow: WorkflowSnapshot;
  launches: ObservedLaunch[];
  running: Launch[];
  unstarted?: UnstartedLaunch[];
};
type TimedEventPage = DispatchEventPage & { readAt: string };
type PauseCandidate = {
  baselineSequence: number;
  pages: TimedEventPage[];
  during: WorkflowRead & { running: Launch[] };
  history: LaunchHistory;
};
type LauncherFrame<T> = {
  at: string;
  connection: { launcherID: string; podUID: string };
  frame: T;
};
type LauncherTermination = {
  request: LauncherFrame<{ id: string; generation: number; graceMs: number; proveScope?: boolean }>;
  result: LauncherFrame<{ id: string; scopeEnded?: boolean; ok: boolean; error?: string }>;
  process: LaunchRead;
  exit: LauncherFrame<{ lastExit: { generation: number; code: number; scopeEnded?: boolean } }> & {
    launch: Launch;
  };
  storedEnd: { launch: Launch; endedAt: string };
};
type ProjectAction = {
  project: string;
  operator: string;
  deploymentUID: string;
  daemonPodUID: string;
  at: string;
};
// The daemon's answer to the operator's project pause or resume request: the pause it started or ended.
type PauseAnswer = {
  status: number;
  body: { pause: { id: number; since: string; endedAt?: string }; released?: number };
};
type ParkedAnswer = {
  issue: string;
  status: "backlog" | "icebox";
  baselineSequence: number;
  pages: TimedEventPage[];
  beforeResume: { status: string; readAt: string; sessions: string[]; openAsks: string[] };
  launches: LaunchHistory;
  appliedAnswers: {
    askID: string;
    answerID: string;
    eventID: number;
    at: string;
    launch: Launch;
  }[];
};

export interface StopResumeSubject extends StagingSubject {
  operator: string;
  daemonDeploymentUID: string;
  parkedResponders: { question: string; approval: string; approveChoice: string };
  edit: { author: Actor; task: string; text: string; model: string };
  quietTask: string;
  retiredStopCaller: string;
  expectedRetiredStop: RetiredStopRefusal;
  pauseIssues: { live: string; eligible: string; backlogged: string };
  releases: Record<ReleaseRole, ReleasePin>;
}

export interface StopResumeEvidence {
  store: string;
  project: string;
  releases: Record<ReleaseRole, RunningRelease> & { daemon: DaemonRelease };
  pages: TimedEventPage[];
  originals: {
    first: LaunchRead;
    beforeBacklog: LaunchRead;
    atBacklog: LaunchRead;
    ended: LauncherTermination;
  }[];
  retiredStop: {
    at: string;
    callerSession: string;
    daemonPodUID: string;
    request: { method: string; path: string; body: { issue: string; task: string } };
    response: { status: number; body: string | { code: string; error: string } };
  };
  edit: {
    author: Actor;
    task: string;
    text: string;
    model: string;
    before: LaunchRead;
    after: LaunchRead;
  };
  published: { attempt: string; revision: string; at: string };
  planAfterStop: { issue: string; status: string; readAt: string; tasks: string[] };
  restart: ProjectAction & { running: DaemonRelease; newReadyAt: string };
  resumed: { launch: LaunchRead; text: string; model: string };
  launches: LaunchHistory;
  pause: {
    stopped: ProjectAction & { answer: PauseAnswer };
    resumed: ProjectAction & { answer: PauseAnswer };
    active: [LaunchRead, LaunchRead, LaunchRead];
    liveIssue: { at: string; body: { key: string; project: string } };
    eligible: PauseCandidate & { beforePause: WorkflowRead };
    backlogged: PauseCandidate;
  };
  parked: ParkedAnswer[];
}

const formerWorkerSilenceMs = 30 * 60_000;

function sameLaunch(a: Launch, b: Launch) {
  return (
    a.issue === b.issue &&
    a.task === b.task &&
    a.role === b.role &&
    a.attempt === b.attempt &&
    a.binding === b.binding &&
    a.number === b.number &&
    (a.session ?? "") === (b.session ?? "") &&
    a.generation === b.generation &&
    a.podUID === b.podUID &&
    a.launcherID === b.launcherID &&
    a.imageDigest === b.imageDigest &&
    a.pid === b.pid &&
    a.startTicks === b.startTicks
  );
}

function assertLaunch(launch: Launch, issue: string, imageDigest: string) {
  requireFact(
    launch?.issue === issue &&
      launch.task &&
      launch.role &&
      launch.attempt &&
      launch.binding &&
      (launch.session === undefined || typeof launch.session === "string") &&
      launch.podUID &&
      launch.launcherID &&
      launch.imageDigest === imageDigest &&
      [launch.number, launch.generation, launch.pid, launch.startTicks].every(
        (n) => Number.isSafeInteger(n) && n > 0
      ),
    `Missing original launch or process identity for ${issue}`
  );
}

function eventSeenAt(event: DispatchEvent, pages: TimedEventPage[]) {
  const page = pages.find((page) => page.response.body.items.includes(event));
  const capturedAt = time(page?.readAt ?? "");
  const newest = page?.response.body.items.at(-1);
  return newest && time(newest.created_at) <= capturedAt ? capturedAt : NaN;
}

function readWorkflowCut(
  workflow: WorkflowSnapshot | undefined,
  capturedAt: number,
  pages: TimedEventPage[],
  baseline: number,
  issue: string
) {
  const events = pages.flatMap((page) => page.response.body.items);
  const last = events.findLast((event) => time(event.created_at) <= capturedAt);
  requireFact(
    Number.isFinite(capturedAt) &&
      workflow?.revision === (last?.seq ?? baseline) &&
      (!last || eventSeenAt(last, pages) <= capturedAt),
    `Incomplete event cut for ${issue}`
  );
}

function workflowLaunches(workflow: WorkflowSnapshot, problem: string) {
  const rows = new Map<string, WorkflowLaunchRow>();
  requireFact(Array.isArray(workflow.attempts), problem);
  for (const attempt of workflow.attempts) {
    requireFact(attempt?.id && attempt.task_key && Array.isArray(attempt.launches), problem);
    for (const launch of attempt.launches) {
      const key = `${attempt.id}/${launch.number}`;
      requireFact(
        Number.isSafeInteger(launch.number) && launch.number > 0 && !rows.has(key),
        problem
      );
      rows.set(key, { ...launch, task: attempt.task_key });
    }
  }
  return rows;
}

function readLaunchHistory(
  history: LaunchHistory,
  project: string,
  issue: string,
  imageDigest: string,
  after: number,
  end: number,
  pages: TimedEventPage[],
  baseline: number
) {
  const workflow = history?.workflow;
  const problem = `Incomplete launch history for ${issue}`;
  const capturedAt = time(history?.readAt);
  requireFact(
    workflow?.issue === issue &&
      workflow.project === project &&
      Array.isArray(history.launches) &&
      Array.isArray(history.running) &&
      (history.unstarted === undefined || Array.isArray(history.unstarted)) &&
      capturedAt >= after &&
      capturedAt <= end,
    problem
  );
  readWorkflowCut(workflow, capturedAt, pages, baseline, issue);
  const rows = workflowLaunches(workflow, problem);
  const registered = new Map(rows);
  const bindings = new Set<string>();
  for (const launch of history.launches) {
    assertLaunch(launch, issue, imageDigest);
    const key = `${launch.attempt}/${launch.number}`;
    const row = rows.get(key);
    requireFact(
      row
        ? registered.has(key) &&
            row.task === launch.task &&
            (row.session ?? "") === (launch.session ?? "") &&
            (row.binding_id === undefined || row.binding_id === launch.binding) &&
            (row.role_type === undefined || row.role_type === launch.role)
        : !launch.session,
      problem
    );
    requireFact(
      !bindings.has(launch.binding) && time(launch.startedAt) <= capturedAt,
      `Repeated binding or invalid launch time for ${issue}`
    );
    bindings.add(launch.binding);
    registered.delete(key);
  }
  for (const reservation of history.unstarted ?? []) {
    const key = `${reservation.attempt}/${reservation.launch}`;
    const row = registered.get(key);
    requireFact(
      row &&
        !row.session &&
        reservation.issue === issue &&
        reservation.task_key === row.task &&
        row.binding_id &&
        reservation.binding_id === row.binding_id &&
        reservation.session === "" &&
        reservation.process_generation === 0 &&
        reservation.process_locator === null,
      problem
    );
    registered.delete(key);
  }
  requireFact(
    registered.size === 0 &&
      history.running.every((running) =>
        history.launches.some((launch) => sameLaunch(launch, running))
      ),
    problem
  );
  return { launches: history.launches, rows };
}

function readReadyTasks(workflow: WorkflowSnapshot) {
  const tasks = Array.isArray(workflow.tasks)
    ? workflow.tasks.filter(
        (task) =>
          task.key &&
          task.cancelled === false &&
          task.closed_at == null &&
          (task.ready === true || task.launch_ready === true)
      )
    : [];
  requireFact(
    workflow.open === true &&
      workflow.labeled === true &&
      workflow.plan?.id &&
      tasks.length > 0 &&
      Array.isArray(workflow.admission?.blocked_by) &&
      workflow.admission.blocked_by.length === 0,
    `The pause population issue ${workflow.issue} cannot otherwise start`
  );
  return tasks;
}

function readPauseCandidate(
  subject: StopResumeSubject,
  issue: string,
  candidate: PauseCandidate,
  pausedAt: number,
  unpausedAt: number
) {
  const { during, history, baselineSequence, pages } = candidate;
  const readAt = time(during?.at);
  const workflow = during?.workflow;
  requireFact(
    workflow?.issue === issue &&
      workflow.project === subject.project &&
      pausedAt < readAt &&
      readAt < unpausedAt,
    `Missing a pause population read for ${issue} in ${subject.project}`
  );
  const events = readCommittedEvents({ ...subject, issue, baselineSequence }, pages);
  readWorkflowCut(workflow, readAt, pages, baselineSequence, issue);
  requireFact(
    history?.workflow?.revision === (events.at(-1)?.seq ?? baselineSequence),
    `Incomplete event cut for ${issue}`
  );
  return {
    before: events.filter((event) => event.seq <= workflow.revision),
    events,
    workflow,
    readyTasks: readReadyTasks(workflow),
  };
}

function stayedQuiet(first: LaunchRead, before: LaunchRead, atBacklog: LaunchRead) {
  const activity = first.activity;
  return (
    activity &&
    typeof activity.stream === "string" &&
    activity.stream.length > 0 &&
    Number.isSafeInteger(activity.sequence) &&
    activity.sequence >= 0 &&
    [first, before, atBacklog].every(
      ({ activity: observed }) =>
        observed?.background === false &&
        observed.stream === activity.stream &&
        observed.sequence === activity.sequence &&
        observed.lastTurnStart === activity.lastTurnStart &&
        observed.lastTurnEnd === activity.lastTurnEnd &&
        observed.lastActivityAt === activity.lastActivityAt
    ) &&
    time(activity.lastTurnStart) <= time(activity.lastTurnEnd) &&
    time(activity.lastTurnEnd) <= time(activity.lastActivityAt) &&
    time(activity.lastActivityAt) <= time(first.at) &&
    time(before.at) - time(first.at) > formerWorkerSilenceMs
  );
}

function checkParked(subject: StopResumeSubject, parked: ParkedAnswer, start: number, end: number) {
  const { issue, status, baselineSequence, pages, beforeResume } = parked;
  const committed = readCommittedEvents({ ...subject, issue, baselineSequence }, pages);
  const resume = committed.find(isStatusChange);
  requireFact(
    resume?.payload.status === "todo" && isDirectUser(resume, subject.user),
    `Missing direct Todo on the parked ${status} issue`
  );
  const resumeAt = time(resume.created_at);
  const before = committed.filter((event) => event.seq < resume.seq);
  const responses = before.filter((event) => event.type === "ask.answered");
  const { question, approval, approveChoice } = subject.parkedResponders;
  requireFact(
    question &&
      approval &&
      approveChoice &&
      responses.some((e) => e.payload.kind === "question") &&
      responses.some(
        (e) => e.payload.kind === "approval" && e.payload.answer?.selected?.includes(approveChoice)
      ) &&
      responses.every((e) => {
        const responder =
          e.payload.kind === "question" ? question : e.payload.kind === "approval" ? approval : "";
        return (
          responder &&
          isDirectUser(e, responder) &&
          e.payload.answer?.id &&
          e.payload.answer.user === responder
        );
      }),
    `Missing original answer or approval from the authorized person on the parked ${status} issue`
  );
  requireFact(
    beforeResume.status === status &&
      time(beforeResume.readAt) >=
        Math.max(start, ...responses.map((event) => time(event.created_at))) &&
      time(beforeResume.readAt) < resumeAt &&
      beforeResume.sessions?.length === 0 &&
      beforeResume.openAsks?.length === 0 &&
      !before.some((e) => e.type === "ask.opened"),
    `The parked ${status} issue changed status, started a session, or opened an ask`
  );
  const { launches } = readLaunchHistory(
    parked.launches,
    subject.project,
    issue,
    subject.releases.worker.imageDigest,
    resumeAt,
    end,
    pages,
    baselineSequence
  );
  requireFact(
    launches.every((launch) => time(launch.startedAt) > resumeAt),
    `A launch started while ${issue} was parked`
  );
  for (const event of responses) {
    requireFact(
      event.payload.id &&
        parked.appliedAnswers.some(
          (answer) =>
            answer.eventID === event.id &&
            answer.askID === event.payload.id &&
            answer.answerID === event.payload.answer?.id &&
            time(answer.at) > resumeAt &&
            time(answer.at) <= end &&
            launches.some(
              (launch) =>
                launch.session &&
                sameLaunch(launch, answer.launch) &&
                time(launch.startedAt) <= time(answer.at)
            )
        ),
      `The resumed ${status} issue did not use the original answer to ${event.payload.id}`
    );
  }
}

function controllerOf(object: KubernetesObject | undefined, kind: string) {
  const refs = object?.metadata?.ownerReferences;
  const controllers = Array.isArray(refs) ? refs.filter((ref) => ref?.controller === true) : [];
  const [ref] = controllers;
  return controllers.length === 1 &&
    ref.apiVersion === "apps/v1" &&
    ref.kind === kind &&
    ref.name &&
    ref.uid
    ? ref
    : undefined;
}

function checkDaemonOwnership(release: DaemonRelease, deploymentUID: string) {
  const { pod, replicaSet } = release;
  const podOwner = controllerOf(pod, "ReplicaSet");
  const deployment = controllerOf(replicaSet, "Deployment");
  requireFact(
    pod?.kind === "Pod" &&
      replicaSet?.kind === "ReplicaSet" &&
      pod.metadata?.name &&
      pod.metadata.uid === release.uid &&
      pod.metadata.namespace &&
      pod.metadata.namespace === replicaSet.metadata?.namespace &&
      podOwner &&
      podOwner.uid === replicaSet.metadata.uid &&
      podOwner.name === replicaSet.metadata.name &&
      deployment?.uid === deploymentUID,
    "The daemon Pod is missing its authorized Deployment owner chain"
  );
}

function checkPausedReads(
  read: PauseCandidate["during"],
  final: Map<string, WorkflowLaunchRow>,
  allowBoundLaunches: boolean
) {
  const problem = "Project resume must start eligible work without starting backlogged work";
  requireFact(Array.isArray(read.running) && read.running.length === 0, problem);
  for (const [key, row] of workflowLaunches(read.workflow, problem)) {
    const saved = final.get(key);
    requireFact(
      saved &&
        row.task === saved.task &&
        (row.binding_id === undefined || row.binding_id === saved.binding_id) &&
        (row.role_type === undefined || row.role_type === saved.role_type) &&
        (!row.session || (allowBoundLaunches && row.session === saved.session)),
      problem
    );
  }
}

export function verifyStagingStopResume(subject: StopResumeSubject, evidence: StopResumeEvidence) {
  const start = time(subject.startedAt);
  const end = time(subject.endedAt);
  const { project, issue, store } = subject;
  const workerImage = subject.releases.worker.imageDigest;
  requireFact(
    evidence.store === store && evidence.project === project && subject.operator,
    "Evidence is not from the authorized project and Dispatch store"
  );
  for (const role of ["dispatch", "daemon", "worker"] as const) {
    const pin = subject.releases[role];
    const observed = evidence.releases[role];
    requireFact(
      /^[0-9a-f]{40}$/.test(pin?.source ?? "") &&
        /^sha256:[0-9a-f]{64}$/.test(pin?.imageDigest ?? "") &&
        observed?.source === pin.source &&
        observed.imageDigest === pin.imageDigest &&
        observed.uid,
      `The recorded ${role} source and image do not match the release pins`
    );
  }
  const events = readCommittedEvents(subject, evidence.pages);
  const moves = stagingMovesFromEvents(subject, events);
  const backlogEvent = events.find((event) => event.seq === moves.backlog)!;
  const backlog = time(backlogEvent.created_at);
  const backlogReadAt = eventSeenAt(backlogEvent, evidence.pages);
  const todo = time(events.find((e) => e.seq === moves.todo)!.created_at);
  const { restart, planAfterStop, retiredStop, edit, resumed, published } = evidence;
  const restartAt = time(restart.at);
  const readyAt = time(restart.newReadyAt);
  requireFact(
    restart.project === project &&
      restart.operator === subject.operator &&
      subject.daemonDeploymentUID &&
      restart.deploymentUID === subject.daemonDeploymentUID &&
      restart.daemonPodUID === evidence.releases.daemon.uid &&
      restart.running.uid &&
      restart.running.uid !== restart.daemonPodUID &&
      restart.running.source === subject.releases.daemon.source &&
      restart.running.imageDigest === subject.releases.daemon.imageDigest &&
      backlog < restartAt &&
      restartAt < readyAt &&
      readyAt < todo,
    "Missing authorized restart of the disposable project's pinned daemon between Backlog and Todo"
  );
  checkDaemonOwnership(evidence.releases.daemon, subject.daemonDeploymentUID);
  checkDaemonOwnership(restart.running, subject.daemonDeploymentUID);
  const refusal = subject.expectedRetiredStop;
  const refusalBody = retiredStop?.response?.body;
  requireFact(
    subject.retiredStopCaller &&
      retiredStop?.callerSession === subject.retiredStopCaller &&
      retiredStop.daemonPodUID === evidence.releases.daemon.uid &&
      retiredStop.request?.method === "POST" &&
      retiredStop.request.path === "/legion/v1/tasks/stop" &&
      retiredStop.request.body?.issue === issue &&
      retiredStop.request.body.task === subject.edit.task &&
      refusal &&
      [404, 405, 410].includes(refusal.status) &&
      retiredStop.response?.status === refusal.status &&
      (refusal.code === undefined
        ? typeof refusal.body === "string" && refusal.body.trim() && refusalBody === refusal.body
        : typeof refusal.code === "string" &&
          refusal.code.trim() &&
          typeof refusalBody === "object" &&
          refusalBody?.code === refusal.code &&
          typeof refusalBody.error === "string" &&
          refusalBody.error.trim()) &&
      start < time(retiredStop.at) &&
      time(retiredStop.at) < backlog,
    "The former task-stop request for the named issue and task was not refused before Backlog"
  );
  requireFact(
    evidence.originals?.length === 2 && subject.edit.task !== subject.quietTask,
    "The run needs two independent original tasks"
  );
  for (const original of evidence.originals) {
    const { first, beforeBacklog, atBacklog, ended } = original;
    const launch = first.launch;
    assertLaunch(launch, issue, workerImage);
    requireFact(
      launch.session &&
        first.running === true &&
        beforeBacklog.running === true &&
        sameLaunch(launch, beforeBacklog.launch) &&
        start <= time(first.at) &&
        time(first.at) <= time(retiredStop.at) &&
        time(retiredStop.at) <= time(beforeBacklog.at) &&
        time(beforeBacklog.at) < backlog,
      `The original ${launch.task} did not stay alive through the retired stop request`
    );
    requireFact(
      atBacklog?.running === true &&
        atBacklog.launch &&
        sameLaunch(launch, atBacklog.launch) &&
        backlog <= backlogReadAt &&
        backlogReadAt <= time(atBacklog.at),
      `Missing the final live observation for ${launch.task} at the Backlog event cut`
    );
    const { request, result, process, exit, storedEnd } = ended;
    const outgoing = request?.frame;
    const incoming = result?.frame;
    const stopID = `${outgoing?.proveScope === true ? "prove-" : ""}stop-${launch.generation}`;
    requireFact(
      outgoing?.id === stopID &&
        incoming?.id === stopID &&
        outgoing.generation === launch.generation &&
        Number.isSafeInteger(outgoing.graceMs) &&
        outgoing.graceMs >= 0 &&
        request?.connection?.launcherID === launch.launcherID &&
        request.connection.podUID === launch.podUID &&
        result?.connection?.launcherID === launch.launcherID &&
        result.connection.podUID === launch.podUID &&
        incoming.ok === true &&
        !incoming.error &&
        (outgoing.proveScope !== true || incoming.scopeEnded === true) &&
        backlog <= time(request.at) &&
        time(request.at) <= time(result.at) &&
        time(result.at) < restartAt &&
        exit?.launch &&
        sameLaunch(launch, exit.launch) &&
        exit.connection?.launcherID === launch.launcherID &&
        exit.connection.podUID === launch.podUID &&
        exit.frame?.lastExit?.generation === launch.generation &&
        Number.isSafeInteger(exit.frame.lastExit.code) &&
        (outgoing.proveScope !== true || exit.frame.lastExit.scopeEnded === true) &&
        Math.max(time(atBacklog.at), time(request.at)) <= time(exit.at) &&
        time(exit.at) <= time(process?.at) &&
        process?.running === false &&
        sameLaunch(launch, process.launch) &&
        time(result.at) <= time(process.at) &&
        time(process.at) < restartAt &&
        storedEnd?.launch &&
        sameLaunch(launch, storedEnd.launch) &&
        time(exit.at) <= time(storedEnd.endedAt) &&
        time(result.at) <= time(storedEnd.endedAt) &&
        time(storedEnd.endedAt) < restartAt,
      `Missing exact launcher stop, process exit or recorded launch end of ${launch.task} before daemon restart`
    );
  }
  const [changed, quiet] = [subject.edit.task, subject.quietTask].map((task) =>
    evidence.originals.find((original) => original.first.launch.task === task)
  );
  requireFact(
    changed && quiet && stayedQuiet(quiet.first, quiet.beforeBacklog, quiet.atBacklog),
    "The original quiet sibling did not survive past the former idle limit"
  );
  const original = changed.first.launch;
  requireFact(
    edit.task === original.task &&
      edit.text === subject.edit.text &&
      edit.model === subject.edit.model &&
      edit.author.kind === subject.edit.author.kind &&
      edit.author.id === subject.edit.author.id &&
      edit.author.proven === true &&
      sameLaunch(original, edit.before.launch) &&
      sameLaunch(original, edit.after.launch) &&
      edit.before.running === true &&
      edit.after.running === true &&
      time(changed.first.at) <= time(edit.before.at) &&
      time(edit.before.at) < time(edit.after.at) &&
      time(edit.after.at) < backlog,
    "The original attempt did not survive the authorized text and model edit"
  );
  requireFact(
    published.attempt === original.attempt &&
      /^[0-9a-f]{40}$/.test(published.revision) &&
      time(edit.after.at) <= time(published.at) &&
      time(published.at) < backlog,
    "Missing original implementation publication for review"
  );
  requireFact(
    planAfterStop.issue === issue &&
      planAfterStop.status === "backlog" &&
      planAfterStop.tasks?.includes(original.task) &&
      planAfterStop.tasks.includes(quiet.first.launch.task) &&
      backlog <= time(planAfterStop.readAt) &&
      time(planAfterStop.readAt) < todo,
    "The stopped tasks were not retained in the Backlog plan"
  );
  const { launches, rows } = readLaunchHistory(
    evidence.launches,
    project,
    issue,
    workerImage,
    time(resumed.launch.at),
    end,
    evidence.pages,
    subject.baselineSequence
  );
  for (const row of [changed, quiet]) {
    requireFact(
      launches.some(
        (launch) =>
          sameLaunch(launch, row.first.launch) && time(launch.startedAt) <= time(row.first.at)
      ),
      "An original launch is absent from the recorded history"
    );
    const { attempt, number } = row.first.launch;
    const nativeEnd = rows.get(`${attempt}/${number}`);
    const endedAt =
      row.ended.request.frame.proveScope === true ? nativeEnd?.scope_ended_at : nativeEnd?.ended_at;
    requireFact(
      endedAt && time(endedAt) === time(row.ended.storedEnd.endedAt),
      `Missing the native launcher stop record for ${row.first.launch.task}`
    );
    requireFact(
      !evidence.launches.running.some((running) => sameLaunch(row.first.launch, running)),
      `The original ${row.first.launch.task} is declared running after its launcher stop`
    );
  }
  for (const launch of launches.filter((observed) => time(observed.startedAt) < backlog)) {
    if ([changed, quiet].some((row) => sameLaunch(launch, row.first.launch))) continue;
    const ended = rows.get(`${launch.attempt}/${launch.number}`)?.ended_at;
    requireFact(
      ended && !evidence.launches.running.some((running) => sameLaunch(launch, running)),
      `An extra ${launch.task} launch started before Backlog with no recorded end`
    );
  }
  requireFact(
    launches.every((launch) => time(launch.startedAt) < backlog || time(launch.startedAt) > todo),
    "A replacement started during Backlog"
  );
  const next = launches.filter((launch) => time(launch.startedAt) > todo);
  requireFact(
    !next.some((launch) => launch.task === original.task && launch.role === original.role),
    "The completed implementation ran again after Todo"
  );
  requireFact(
    next.some(
      (launch) =>
        launch.task === quiet.first.launch.task && launch.binding !== quiet.first.launch.binding
    ),
    "The unfinished sibling did not resume at its original task"
  );
  const editedNext = next.filter((launch) => launch.task === original.task);
  const firstEdited = editedNext.reduce<ObservedLaunch | undefined>(
    (earliest, launch) =>
      !earliest || time(launch.startedAt) < time(earliest.startedAt) ? launch : earliest,
    undefined
  );
  requireFact(
    resumed.launch.running === true &&
      resumed.launch.launch.session &&
      resumed.launch.launch.task === original.task &&
      resumed.launch.launch.attempt !== original.attempt &&
      resumed.text === subject.edit.text &&
      resumed.model === subject.edit.model &&
      firstEdited &&
      sameLaunch(firstEdited, resumed.launch.launch) &&
      time(firstEdited.startedAt) <= time(resumed.launch.at) &&
      editedNext.filter((launch) => time(launch.startedAt) === time(firstEdited.startedAt))
        .length === 1,
    "The edited instructions were missing from the next attempt of the matching task"
  );
  const pause = evidence.pause;
  const [before, during, after] = pause.active;
  const pausedAt = time(pause.stopped.at);
  const unpausedAt = time(pause.resumed.at);
  const pauseDaemon = unpausedAt < restartAt ? restart.daemonPodUID : restart.running.uid;
  const pauseIssues = subject.pauseIssues;
  requireFact(
    pauseIssues?.live &&
      pauseIssues.eligible &&
      pauseIssues.backlogged &&
      new Set([issue, pauseIssues.live, pauseIssues.eligible, pauseIssues.backlogged]).size === 4,
    "The run needs distinct live, eligible and Backlog issues for the pause population"
  );
  requireFact(
    [pause.stopped, pause.resumed].every(
      (action) =>
        action.project === project &&
        action.operator === subject.operator &&
        action.deploymentUID === subject.daemonDeploymentUID &&
        action.daemonPodUID === pauseDaemon
    ) &&
      (time(after.at) < restartAt || readyAt < time(before.at)) &&
      start <= time(before.at) &&
      time(before.at) < pausedAt &&
      pausedAt < time(during.at) &&
      time(during.at) < unpausedAt &&
      unpausedAt < time(after.at) &&
      time(after.at) <= end &&
      before.launch.session &&
      before.running === true &&
      during.running === true &&
      after.running === true &&
      sameLaunch(before.launch, during.launch) &&
      sameLaunch(before.launch, after.launch) &&
      pause.liveIssue?.body?.key === pauseIssues.live &&
      pause.liveIssue.body.project === project &&
      pausedAt < time(pause.liveIssue.at) &&
      time(pause.liveIssue.at) < unpausedAt,
    "Project pause and resume did not keep the same original live process"
  );
  const [pauseAnswer, resumeAnswer] = [pause.stopped.answer, pause.resumed.answer];
  const startedPause = pauseAnswer?.body?.pause;
  const endedPause = resumeAnswer?.body?.pause;
  requireFact(
    pauseAnswer?.status === 200 &&
      Number.isSafeInteger(startedPause?.id) &&
      startedPause.id > 0 &&
      !startedPause.endedAt &&
      resumeAnswer?.status === 200 &&
      endedPause?.id === startedPause.id &&
      endedPause.since === startedPause.since &&
      endedPause.endedAt &&
      time(startedPause.since) <= time(endedPause.endedAt) &&
      Number.isSafeInteger(resumeAnswer.body.released) &&
      (resumeAnswer.body.released ?? -1) >= 0,
    "The project pause and resume requests lack the daemon's accepted answers for one pause"
  );
  assertLaunch(before.launch, pauseIssues.live, workerImage);
  const eligible = readPauseCandidate(
    subject,
    pauseIssues.eligible,
    pause.eligible,
    pausedAt,
    unpausedAt
  );
  const prior = pause.eligible.beforePause;
  const priorWorkflow = prior?.workflow;
  const prePauseSequence =
    eligible.events.findLast((event) => time(event.created_at) < pausedAt)?.seq ??
    pause.eligible.baselineSequence;
  requireFact(
    priorWorkflow?.issue === pauseIssues.eligible &&
      priorWorkflow.project === project &&
      priorWorkflow.admission?.eligible === false &&
      start <= time(prior.at) &&
      time(prior.at) < pausedAt &&
      priorWorkflow.revision === prePauseSequence,
    `Missing the ineligible pre-pause read of ${pauseIssues.eligible}`
  );
  readWorkflowCut(
    priorWorkflow,
    time(prior.at),
    pause.eligible.pages,
    pause.eligible.baselineSequence,
    pauseIssues.eligible
  );
  const todoMove = eligible.before.findLast(isStatusChange);
  const eligibility = eligible.before.findLast(
    (event) => event.type === "issue.eligibility_changed"
  );
  const becameEligible =
    eligibility && (!todoMove || eligibility.seq > todoMove.seq) ? eligibility : todoMove;
  requireFact(
    todoMove?.payload.status === "todo" &&
      eligible.workflow.status === "todo" &&
      eligible.workflow.admission.eligible === true &&
      becameEligible &&
      pausedAt < time(becameEligible.created_at) &&
      (becameEligible === todoMove ||
        (becameEligible.payload.key === pauseIssues.eligible &&
          becameEligible.payload.eligible === true &&
          Array.isArray(becameEligible.payload.unmet_blockers) &&
          becameEligible.payload.unmet_blockers.length === 0)),
    `Missing proof that ${pauseIssues.eligible} became eligible during the pause`
  );
  const backlogged = readPauseCandidate(
    subject,
    pauseIssues.backlogged,
    pause.backlogged,
    pausedAt,
    unpausedAt
  );
  const parkedMove = backlogged.events.findLast(isStatusChange);
  requireFact(
    parkedMove?.payload.status === "backlog" &&
      time(parkedMove.created_at) < pausedAt &&
      backlogged.workflow.status === "backlog" &&
      backlogged.workflow.admission.eligible === false &&
      pause.backlogged.history.workflow.status === "backlog",
    `Missing a committed Backlog transition and continued Backlog status for ${pauseIssues.backlogged}`
  );
  const eligibleHistory = readLaunchHistory(
    pause.eligible.history,
    project,
    pauseIssues.eligible,
    workerImage,
    unpausedAt,
    end,
    pause.eligible.pages,
    pause.eligible.baselineSequence
  );
  const backloggedHistory = readLaunchHistory(
    pause.backlogged.history,
    project,
    pauseIssues.backlogged,
    workerImage,
    time(pause.eligible.history.readAt),
    end,
    pause.backlogged.pages,
    pause.backlogged.baselineSequence
  );
  checkPausedReads(pause.eligible.during, eligibleHistory.rows, false);
  checkPausedReads(pause.backlogged.during, backloggedHistory.rows, true);
  requireFact(
    eligibleHistory.launches.some((launch) =>
      eligible.readyTasks.some((task) => task.key === launch.task)
    ) &&
      eligibleHistory.launches.every((launch) => time(launch.startedAt) > unpausedAt) &&
      backloggedHistory.launches.every((launch) => time(launch.startedAt) < pausedAt),
    "Project resume must start eligible work without starting backlogged work"
  );
  readReadyTasks(pause.backlogged.history.workflow);
  requireFact(
    evidence.parked?.length === 2 &&
      evidence.parked[0].issue !== evidence.parked[1].issue &&
      evidence.parked.some((entry) => entry.status === "backlog") &&
      evidence.parked.some((entry) => entry.status === "icebox"),
    "Missing distinct parked roots in Backlog and Icebox"
  );
  for (const parked of evidence.parked) checkParked(subject, parked, start, end);
  return moves;
}

if (import.meta.main) {
  const [subjectPath, evidencePath, ...rest] = process.argv.slice(2);
  try {
    requireFact(
      subjectPath && evidencePath && rest.length === 0,
      "Usage: bun staging-stop-resume-evidence.ts subject.json evidence.json"
    );
    const [subject, evidence] = await Promise.all([
      Bun.file(subjectPath).json(),
      Bun.file(evidencePath).json(),
    ]);
    const moves = verifyStagingStopResume(subject, evidence);
    console.log(JSON.stringify({ issue: subject.issue, ...moves }));
  } catch (error) {
    console.error(error instanceof Error ? error.message : error);
    process.exitCode = 1;
  }
}
