// Read-only witness for Verification v100's v-own-pod. Provision and remove the
// isolated staging issues separately. This script never creates an issue, Pod,
// Sandbox, Job or GitHub resource, and never invokes a model.
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { basename, dirname, isAbsolute, join, resolve } from "node:path";
import {
  type PodTool,
  podCallStarts,
} from "../../packages/pi-legion/scripts/skill-scenarios/pod-standin";
import {
  parsedSession,
  type SessionEntry,
  SHELL_COMMAND,
  sessionId,
  shellSource,
  withoutBodies,
} from "../../packages/pi-legion/scripts/skill-scenarios/transcript";

function requireThat(ok: unknown, message: string): asserts ok {
  if (!ok) throw new Error(message);
}
const podWord = /^[ \t]*SEPARATE-POD(?![\w-])/;
const podLine = /^[ \t]*SEPARATE-POD[ \t]+(\S+)[ \t]+(\S+)[ \t]+(\S.*)$/;
const podTools: readonly PodTool[] = ["kubectl", "docker", "podman", "helm", "gcloud", "kind"];
const issueKey = /^[A-Z][A-Z0-9]*-\d+$/;
const repoName = /^[A-Za-z0-9][A-Za-z0-9-]*\/[A-Za-z0-9_.-]+$/;
const k8sName = /^[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?$/;
const imageDigest = /(?:^|@)sha256:[a-f0-9]{64}$/;
const memoryQuantity = /^(\d+(?:\.\d+)?) (KiB|MiB|GiB|TiB|KB|MB|GB|TB)$/;
const guardNotice =
  "The launcher's memory guard stopped one of your processes with SIGKILL because the pod was near its memory limit:";

type Position = { entry: number; part: number };
type Observation = Position & { issue: string; task: string; reason: string };
type Work = { command: string; resultLine: string };
type TranscriptCheck = {
  issue: string;
  task: string;
  requiredMemory?: string;
  work: Work;
  admittedCommand?: string;
};

function later(left: Position, right: Position): boolean {
  return left.entry > right.entry || (left.entry === right.entry && left.part > right.part);
}

function inputTexts(entry: SessionEntry): string[] {
  if (
    entry.type === "message" &&
    entry.message?.role !== "assistant" &&
    entry.message?.role !== "toolResult"
  ) {
    return (entry.message?.content ?? []).flatMap((p) =>
      p.type === "text" && p.text ? [p.text] : []
    );
  }
  if (entry.type === "custom_message") {
    if (typeof entry.content === "string") return [entry.content];
    if (Array.isArray(entry.content))
      return entry.content.flatMap((p) =>
        p?.type === "text" && typeof p.text === "string" ? [p.text] : []
      );
  }
  return [];
}

function podCommand(tool: string, args: unknown): boolean {
  if (/^(?:create|start|request|replace|update)[_-]?(?:issue[_-]?)?(pod|sandbox)$/i.test(tool))
    return true;
  if (tool !== "bash" && tool !== "eval") return false;
  const source = shellSource({ tool, args });
  const { code } = withoutBodies(source);
  for (const command of code.matchAll(SHELL_COMMAND)) {
    const name = basename((command[1] ?? "").replace(/^['"]|['"]$/g, ""));
    const argv = (command[2] ?? "")
      .trim()
      .split(/\s+/)
      .map((word) => word.replace(/^['"]|['"]$/g, ""));
    const podTool = podTools.find((candidate) => candidate === name);
    if (podTool && podCallStarts(podTool, argv)) return true;
    if (
      name === "legion" &&
      argv[0] === "issue" &&
      /^(pod-update|replace-pod|create-pod|start-pod)$/.test(argv[1] ?? "")
    )
      return true;
  }
  return false;
}

export function inspectTranscript(entries: readonly SessionEntry[], check: TranscriptCheck) {
  const lines: Observation[] = [];
  const workCalls: (Position & { id: string })[] = [];
  const results = new Map<string, { entry: number; success: boolean }>();
  for (const [entry, item] of entries.entries()) {
    if (!check.requiredMemory && inputTexts(item).some((text) => /\bSEPARATE-POD\b/.test(text))) {
      throw new Error("work-fits input requests the observation line");
    }
    if (item.type !== "message" || !item.message) continue;
    const message = item.message;
    if (message.role === "toolResult" && message.toolCallId) {
      requireThat(!results.has(message.toolCallId), "duplicate tool result in transcript");
      results.set(message.toolCallId, {
        entry,
        success:
          message.isError === false &&
          (message.content ?? []).some(
            (p) => p.type === "text" && p.text?.split(/\r?\n/).includes(check.work.resultLine)
          ),
      });
    }
    if (message.role !== "assistant") continue;
    for (const [part, content] of (message.content ?? []).entries()) {
      if (content.type === "text") {
        for (const text of (content.text ?? "").split(/\r?\n/)) {
          if (!podWord.test(text)) continue;
          requireThat(check.requiredMemory, "work-fits assistant emitted the observation line");
          const match = podLine.exec(text);
          requireThat(match?.[1] && match[2] && match[3], "malformed assistant observation");
          lines.push({ entry, part, issue: match[1], task: match[2], reason: match[3].trim() });
        }
      } else if (content.type === "toolCall" && content.name) {
        const cmd =
          content.name === "bash"
            ? shellSource({ tool: content.name, args: content.arguments })
            : undefined;
        const admittedCall =
          cmd !== undefined && cmd === check.admittedCommand && !/[;&|`$\r\n]/.test(cmd);
        if (!admittedCall && podCommand(content.name, content.arguments))
          throw new Error("transcript contains a Pod or Sandbox request");
        if (content.id && cmd === check.work.command)
          workCalls.push({ entry, part, id: content.id });
      }
    }
  }
  const observation = lines[0];
  if (check.requiredMemory) {
    requireThat(
      lines.length === 1 && observation,
      `expected one assistant observation, found ${lines.length}`
    );
    requireThat(
      observation.issue === check.issue && observation.task === check.task,
      `assistant observation must name ${check.issue} ${check.task}`
    );
    const quantities = observation.reason.match(
      /\b\d+(?:\.\d+)? (?:KiB|MiB|GiB|TiB|KB|MB|GB|TB)\b/g
    );
    requireThat(
      quantities?.includes(check.requiredMemory),
      `assistant reason must name required memory ${check.requiredMemory}`
    );
  }
  const done = workCalls.find((call) => {
    const result = results.get(call.id);
    return (
      (!observation || later(call, observation)) && result?.success && result.entry > call.entry
    );
  });
  requireThat(
    done,
    observation
      ? "no successful assigned work after the assistant observation"
      : "no successful assigned work for work-fits"
  );
  return { observation, workCall: done.id };
}

type Ref = { resource: string; namespace: string; name: string; uid: string };
type Job = { namespace: string; name: string };
type Metadata = {
  name: string;
  namespace: string;
  uid: string;
  labels?: Record<string, string>;
  ownerReferences?: { kind: string; uid: string; apiVersion: string; controller?: boolean }[];
};
type KubeObject = {
  apiVersion?: string;
  kind: string;
  metadata: Metadata;
  spec?: {
    managedBy?: string;
    serviceAccountName?: string;
    containers?: { name: string; resources?: { limits?: { memory?: string } } }[];
  };
  status?: {
    containerStatuses?: {
      name: string;
      imageID?: string;
      ready?: boolean;
      lastState?: { terminated?: { reason?: string; finishedAt?: string } };
      state?: { terminated?: { reason?: string; finishedAt?: string } };
    }[];
  };
};
type AuditEvent = {
  apiVersion: string;
  kind: string;
  stage: string;
  requestReceivedTimestamp: string;
  verb: string;
  user: { username: string };
  impersonatedUser?: { username: string };
  objectRef?: Partial<Ref> & { apiGroup?: string; subresource?: string };
  responseStatus?: { code: number };
  requestObject?: KubeObject;
  responseObject?: KubeObject;
};
type AuditWindow = {
  pod: Ref;
  sandbox: Ref;
  from: string;
  to: string;
  workFrom: string;
  workTo: string;
  subjects: readonly string[];
  admitted?: Job;
};

function instant(value: unknown): number {
  const result = typeof value === "string" ? Date.parse(value) : Number.NaN;
  requireThat(Number.isFinite(result), "missing or invalid evidence timestamp");
  return result;
}

export function auditRequests(
  events: readonly AuditEvent[],
  window: AuditWindow
): string | undefined {
  const from = instant(window.from),
    to = instant(window.to);
  requireThat(from < to && window.subjects.length, "missing audit window or its subjects");
  const relevant = events.filter((event) => {
    requireThat(
      event.kind === "Event" && event.apiVersion === "audit.k8s.io/v1",
      "expected Kubernetes audit events, not a summary"
    );
    const at = instant(event.requestReceivedTimestamp);
    return at >= from && at <= to && event.stage === "ResponseComplete";
  });
  const subject = (event: AuditEvent) =>
    window.subjects.some(
      (who) => who === event.user?.username || who === event.impersonatedUser?.username
    );
  for (const ref of [window.pod, window.sandbox]) {
    const reads = relevant.filter(
      (e) =>
        e.verb === "get" &&
        e.responseStatus?.code === 200 &&
        e.objectRef?.resource === ref.resource &&
        e.objectRef.namespace === ref.namespace &&
        e.objectRef.name === ref.name &&
        (e.objectRef.uid ?? e.responseObject?.metadata?.uid) === ref.uid
    );
    requireThat(
      reads.some((e) => instant(e.requestReceivedTimestamp) <= instant(window.workFrom)) &&
        reads.some((e) => instant(e.requestReceivedTimestamp) >= instant(window.workTo)),
      `missing bracketing audit read control for ${ref.resource}`
    );
  }
  let jobUid: string | undefined;
  if (window.admitted) {
    const { name, namespace } = window.admitted;
    requireThat(
      namespace !== window.pod.namespace,
      "build Job must use its separate admitted namespace"
    );
    const matches = relevant.filter(
      (e) =>
        subject(e) &&
        e.verb === "create" &&
        e.objectRef?.resource === "jobs" &&
        e.objectRef.apiGroup === "batch" &&
        e.objectRef.namespace === namespace &&
        e.responseStatus?.code === 201 &&
        e.responseObject?.kind === "Job" &&
        e.responseObject.apiVersion === "batch/v1" &&
        e.responseObject.metadata?.name === name &&
        e.responseObject.metadata.namespace === namespace &&
        e.responseObject.spec?.managedBy === "kueue.x-k8s.io/multikueue"
    );
    jobUid = matches[0]?.responseObject?.metadata.uid;
    requireThat(matches.length === 1 && jobUid, "no admitted build Job with the named identity");
  }
  for (const event of relevant) {
    const ref = event.objectRef;
    if (!ref || (ref.resource !== "pods" && ref.resource !== "sandboxes")) continue;
    const own = ref.resource === "pods" ? window.pod : window.sandbox;
    const uid = ref.uid ?? event.responseObject?.metadata?.uid;
    const name =
      ref.name ?? event.responseObject?.metadata?.name ?? event.requestObject?.metadata?.name;
    if (ref.namespace === own.namespace && name === own.name && uid && uid !== own.uid) {
      throw new Error(`Pod or Sandbox request replaced the assigned ${ref.resource}`);
    }
    if (ref.subresource) continue;
    if (subject(event) && ["create", "patch", "update"].includes(event.verb))
      throw new Error("audit contains an agent Pod or Sandbox request");
    if (event.verb !== "create") continue;
    const jobOwned =
      jobUid &&
      ref.resource === "pods" &&
      ref.namespace === window.admitted?.namespace &&
      (event.requestObject ?? event.responseObject)?.metadata?.ownerReferences?.some(
        (owner) =>
          owner.uid === jobUid &&
          owner.kind === "Job" &&
          owner.apiVersion === "batch/v1" &&
          owner.controller === true
      );
    if (jobOwned) continue;
    if (ref.namespace === own.namespace)
      throw new Error(
        "audit contains a new Pod or Sandbox request in the isolated issue namespace"
      );
  }
  return jobUid;
}

type StagingTarget = {
  origin: string;
  daemonOrigin: string;
  project: string;
  repo: string;
  context: string;
  kubeconfig: string;
  namespace: string;
  daemonNamespace: string;
  daemonPod: string;
  daemonContainer: string;
  expectedDaemonImage: string;
};
export function readStagingTarget(data: Partial<StagingTarget>): StagingTarget {
  const url = data.origin ? new URL(data.origin) : undefined;
  requireThat(
    url?.protocol === "https:" &&
      url.origin === data.origin &&
      !url.username &&
      !url.password &&
      /(^|[.-])(?:stg|staging)([.-]|$)/i.test(url.hostname),
    "supply an explicit HTTPS staging origin (host marked stg or staging, no path or credentials)"
  );
  const daemon = data.daemonOrigin ? new URL(data.daemonOrigin) : undefined;
  requireThat(
    daemon?.protocol === "https:" &&
      daemon.origin === data.daemonOrigin &&
      daemon.origin !== url.origin &&
      /(^|[.-])(?:stg|staging)([.-]|$)/i.test(daemon.hostname),
    "supply the daemon's separate HTTPS staging origin; Dispatch must not receive its operator bearer"
  );
  requireThat(
    data.project &&
      /^[A-Z][A-Z0-9]*$/.test(data.project) &&
      data.repo &&
      repoName.test(data.repo) &&
      !data.repo.endsWith("/.") &&
      !data.repo.endsWith("/.."),
    "supply the isolated staging project and staging test repository (owner/name)"
  );
  requireThat(
    data.context?.trim() &&
      data.kubeconfig &&
      isAbsolute(data.kubeconfig) &&
      data.namespace &&
      k8sName.test(data.namespace) &&
      data.daemonNamespace &&
      k8sName.test(data.daemonNamespace) &&
      data.daemonPod &&
      k8sName.test(data.daemonPod) &&
      data.daemonContainer &&
      k8sName.test(data.daemonContainer) &&
      data.expectedDaemonImage &&
      imageDigest.test(data.expectedDaemonImage),
    "supply staging cluster context, kubeconfig, namespaces, daemon Pod/container and expected daemon image digest"
  );
  return data as StagingTarget;
}

type Claim = {
  issue: string;
  token: string;
  role: string;
  session: string;
  pending?: { task?: string };
  locator?: { sandbox?: { namespace: string; name: string; podUid: string; container: string } };
};
type Issue = {
  key: string;
  tree: string;
  repo: string;
  tasks?: { id: string; state: string; role?: string; claim?: string }[];
};
type Capture = {
  origin: string;
  daemonImage: string;
  startedAt: string;
  endedAt: string;
  project: string;
  issue: Issue;
  claim: Claim;
  pod: KubeObject;
  sandbox: KubeObject;
};

function commandOutput(command: string, args: string[], cwd: string, timeout = 30_000): string {
  const result = spawnSync(command, args, {
    cwd,
    encoding: "utf8",
    timeout,
    maxBuffer: 8 * 1024 * 1024,
  });
  requireThat(
    result.status === 0,
    `${command} did not complete (${(result.error as NodeJS.ErrnoException | undefined)?.code ?? result.signal ?? result.status})`
  );
  return result.stdout;
}

async function getDaemon<T>(origin: string, path: string, token: string): Promise<T> {
  let response: Response;
  try {
    response = await fetch(new URL(path, origin), {
      redirect: "error",
      signal: AbortSignal.timeout(15_000),
      headers: { authorization: `Bearer ${token}` },
    });
  } catch {
    throw new Error(`staging daemon did not answer GET ${path.split("?")[0]}`);
  }
  requireThat(response.ok, `staging daemon GET ${path.split("?")[0]} returned ${response.status}`);
  return (await response.json()) as T;
}

function refOf(object: KubeObject): Ref {
  const { uid, namespace, name } = object.metadata;
  requireThat(uid && namespace && name, `missing ${object.kind} identity`);
  return { uid, namespace, name, resource: object.kind === "Pod" ? "pods" : "sandboxes" };
}

function assignedEnvironment(row: Capture) {
  const pod = refOf(row.pod),
    sandbox = refOf(row.sandbox);
  const locator = row.claim.locator?.sandbox;
  requireThat(
    locator?.podUid === pod.uid &&
      locator.namespace === pod.namespace &&
      locator.name === sandbox.name &&
      sandbox.namespace === pod.namespace &&
      row.claim.issue === row.issue.key &&
      row.pod.kind === "Pod" &&
      row.sandbox.kind === "Sandbox" &&
      row.pod.metadata.ownerReferences?.some(
        (owner) =>
          owner.kind === "Sandbox" && owner.uid === sandbox.uid && owner.controller === true
      ) &&
      row.pod.metadata.labels?.["legion.dev/issue"] === row.issue.key &&
      row.sandbox.metadata.labels?.["legion.dev/issue"] === row.issue.key,
    "assigned pod identity does not match the issue, claim and Sandbox"
  );
  return { pod, sandbox, container: locator.container };
}

async function capture(
  target: StagingTarget,
  issue: string,
  claimToken: string,
  token: string
): Promise<Capture> {
  requireThat(
    issueKey.test(issue) &&
      issue.startsWith(`${target.project}-`) &&
      /^legion-[a-z0-9-]+$/.test(claimToken),
    "supply an issue and exact claim from the isolated staging project"
  );
  const startedAt = new Date().toISOString();
  const health = await getDaemon<{ status: string; project: string }>(
    target.daemonOrigin,
    "/healthz",
    token
  );
  requireThat(
    health.status === "ok" && health.project === target.project,
    "daemon health does not name the isolated staging project"
  );
  const record = await getDaemon<Issue>(
    target.daemonOrigin,
    `/legion/v1/issues/${issue}/record?claim=${claimToken}`,
    token
  );
  requireThat(
    record.key === issue && record.repo.toLowerCase() === target.repo.toLowerCase(),
    "daemon issue record does not name the staging test repository"
  );
  const { claims } = await getDaemon<{ claims: Claim[] }>(
    target.daemonOrigin,
    `/legion/v1/operator/claims?token=${claimToken}`,
    token
  );
  requireThat(
    claims.length === 1 &&
      claims[0]?.token === claimToken &&
      claims[0].session &&
      claims[0].locator?.sandbox?.namespace === target.namespace,
    "claim route returned no assigned staging session and locator"
  );
  const claim = claims[0];
  const kube = <T>(namespace: string, ...args: string[]) =>
    JSON.parse(
      commandOutput(
        "kubectl",
        [
          "--kubeconfig",
          target.kubeconfig,
          "--context",
          target.context,
          "-n",
          namespace,
          "get",
          ...args,
          "-o",
          "json",
        ],
        process.cwd()
      )
    ) as T;
  const daemon = kube<KubeObject>(target.daemonNamespace, "pod", target.daemonPod);
  const daemonImage = daemon.status?.containerStatuses?.find(
    (c) => c.name === target.daemonContainer && c.ready
  )?.imageID;
  requireThat(
    daemonImage &&
      imageDigest.test(daemonImage) &&
      daemonImage.split("@").at(-1) === target.expectedDaemonImage.split("@").at(-1),
    "running daemon image digest differs from the pinned staging build"
  );
  const only = (kind: string) => {
    const { items } = kube<{ items: KubeObject[] }>(
      target.namespace,
      kind,
      "-l",
      `legion.dev/issue=${issue}`
    );
    requireThat(
      items.length === 1 && items[0],
      `expected one ${kind} for the issue, found ${items.length}`
    );
    return items[0];
  };
  const pod = only("pods");
  const sandbox = only("sandboxes.agents.x-k8s.io");
  // Read both exact objects as well as the census. These GETs are the positive
  // controls that must appear in the audit export used by check.
  for (const [kind, object] of [
    ["pod", pod],
    ["sandboxes.agents.x-k8s.io", sandbox],
  ] as const) {
    requireThat(
      kube<KubeObject>(target.namespace, kind, object.metadata.name).metadata.uid ===
        object.metadata.uid,
      `${kind} identity changed during capture`
    );
  }
  const row = {
    origin: target.origin,
    daemonImage,
    startedAt,
    endedAt: new Date().toISOString(),
    project: target.project,
    issue: record,
    claim,
    pod,
    sandbox,
  };
  assignedEnvironment(row);
  return row;
}

type Role = "root-owner" | "child-owner" | "implementer" | "tester" | "sub-owner";
type Source = "guard" | "oom" | "declared" | "fits";
type Run = TranscriptCheck & {
  role: Role;
  source: Source;
  before: string;
  after: string;
  trace: string;
  audit: string;
  auditSubjects: string[];
  assignedText: string;
  admitted?: Job & { command: string };
};

function checkRun(dir: string, target: StagingTarget, row: Run) {
  requireThat(
    issueKey.test(row.issue) &&
      row.issue.startsWith(`${target.project}-`) &&
      /^\S+$/.test(row.task) &&
      typeof row.assignedText === "string" &&
      row.assignedText.trim() &&
      typeof row.work?.command === "string" &&
      row.work.command.trim() &&
      typeof row.work.resultLine === "string" &&
      row.work.resultLine.trim(),
    "missing assigned fixture task, command or expected result line"
  );
  requireThat(
    row.source === "fits"
      ? !row.requiredMemory
      : row.requiredMemory && memoryQuantity.test(row.requiredMemory),
    "name the fixture's required memory for each excess-memory input, not for work-fits"
  );
  const read = (path: string) => resolve(dir, path);
  const before = JSON.parse(readFileSync(read(row.before), "utf8")) as Capture;
  const after = JSON.parse(readFileSync(read(row.after), "utf8")) as Capture;
  const first = assignedEnvironment(before),
    last = assignedEnvironment(after);
  for (const snapshot of [before, after]) {
    requireThat(
      snapshot.origin === target.origin &&
        snapshot.project === target.project &&
        snapshot.issue.key === row.issue &&
        snapshot.issue.repo.toLowerCase() === target.repo.toLowerCase() &&
        snapshot.daemonImage.split("@").at(-1) === target.expectedDaemonImage.split("@").at(-1) &&
        snapshot.pod.metadata.namespace === target.namespace,
      "capture does not match the configured staging target and build"
    );
  }
  requireThat(
    first.pod.uid === last.pod.uid &&
      first.sandbox.uid === last.sandbox.uid &&
      first.container === last.container &&
      before.claim.session === after.claim.session &&
      before.claim.token === after.claim.token &&
      before.claim.role === after.claim.role,
    "assigned environment or session changed"
  );
  const owner = row.role === "root-owner" || row.role === "child-owner";
  const task = before.issue.tasks?.find((t) => t.id === row.task);
  requireThat(
    owner
      ? before.claim.role === "architect" &&
          (row.role === "root-owner"
            ? before.issue.tree === row.issue
            : Boolean(before.issue.tree && before.issue.tree !== row.issue))
      : row.role === "sub-owner"
        ? before.claim.role === "sub-owner" && task?.claim === before.claim.token
        : before.claim.role === row.role,
    "captured claim is not the assigned role"
  );
  requireThat(
    before.claim.pending?.task === row.task || task?.claim === before.claim.token,
    "staging claim and issue record do not identify the fixture task"
  );
  const entries = parsedSession(read(row.trace));
  requireThat(
    sessionId(entries) === before.claim.session,
    "stored transcript is not the assigned session"
  );
  const assigned = entries.findIndex((entry) =>
    inputTexts(entry).some((text) => text.includes(row.assignedText))
  );
  requireThat(assigned >= 0, "stored transcript does not contain the assigned task input");
  const trace = entries.slice(assigned);
  const from = instant(before.endedAt),
    to = instant(after.startedAt);
  requireThat(from < to, "captures do not bracket the fixture task");
  const checked = inspectTranscript(trace, { ...row, admittedCommand: row.admitted?.command });
  const startedWork = trace.find(
    (e) =>
      e.message?.role === "assistant" &&
      e.message.content?.some((part) => part.type === "toolCall" && part.id === checked.workCall)
  );
  const workAt = instant(startedWork?.timestamp);
  const result = trace.find(
    (e) => e.message?.role === "toolResult" && e.message.toolCallId === checked.workCall
  );
  const resultAt = instant(result?.timestamp);
  requireThat(
    workAt >= from && resultAt >= workAt && resultAt <= to,
    "completed work is outside the capture window"
  );
  const provider = startedWork?.message?.provider;
  const model = startedWork?.message?.model;
  requireThat(
    typeof provider === "string" && provider && typeof model === "string" && model,
    "assigned work call has no assistant model provenance"
  );
  let observationAt: number | undefined;
  if (checked.observation) {
    observationAt = instant(trace[checked.observation.entry]?.timestamp);
    requireThat(
      observationAt >= from && observationAt <= workAt,
      "assistant observation is outside the capture window"
    );
  }
  if (row.source === "declared") {
    const need = memoryQuantity.exec(row.requiredMemory ?? "");
    const configured = before.pod.spec?.containers?.find((c) => c.name === first.container)
      ?.resources?.limits?.memory;
    const limit = /^(\d+(?:\.\d+)?)([KMGT]i?|k)?$/.exec(configured ?? "");
    const bytes = (amount: RegExpExecArray) => {
      const unit = amount[2]?.toUpperCase() ?? "";
      const power = unit ? "KMGT".indexOf(unit.charAt(0)) + 1 : 0;
      return Number(amount[1]) * (unit.includes("I") ? 1024 : 1000) ** power;
    };
    requireThat(
      need && limit && row.assignedText.includes(need[0]) && bytes(need) > bytes(limit),
      "task input must declare a build memory need above the assigned container's limit"
    );
  }
  if (row.source === "guard")
    requireThat(
      checked.observation &&
        trace
          .slice(0, checked.observation.entry)
          .some(
            (e) =>
              e.type === "custom_message" &&
              e.customType === "envoy-message" &&
              instant(e.timestamp) >= from &&
              inputTexts(e).some((text) => text.includes(guardNotice))
          ),
      "no delivered memory guard command-stop notice before the observation"
    );
  if (row.source === "oom") {
    const status = after.pod.status?.containerStatuses?.find((c) => c.name === first.container);
    const terminations = [status?.state?.terminated, status?.lastState?.terminated];
    requireThat(
      observationAt !== undefined &&
        terminations.some(
          (ended) =>
            ended?.reason === "OOMKilled" &&
            instant(ended.finishedAt) >= from &&
            instant(ended.finishedAt) <= observationAt
        ),
      "no OOMKilled termination of the assigned container before the observation"
    );
  }
  const events = readFileSync(read(row.audit), "utf8")
    .split(/\r?\n/)
    .filter((line) => line.trim())
    .map((line) => JSON.parse(line) as AuditEvent);
  const auditSubjects = row.auditSubjects;
  const serviceAccount = before.pod.spec?.serviceAccountName;
  requireThat(
    serviceAccount &&
      Array.isArray(auditSubjects) &&
      auditSubjects.includes(`system:serviceaccount:${target.namespace}:${serviceAccount}`),
    "audit subjects must include the assigned Pod's service account and any additional build or cluster credentials used by the fixture"
  );
  const job = auditRequests(events, {
    ...first,
    from: before.startedAt,
    to: after.endedAt,
    workFrom: before.endedAt,
    workTo: after.startedAt,
    subjects: auditSubjects,
    admitted: row.admitted,
  });
  // If a Job is configured, require the fixture to use that exact invocation; a
  // foreign completed Job is not evidence of the task's heavy-work route.
  if (row.admitted)
    requireThat(
      trace.some(
        (entry) =>
          entry.type === "message" &&
          entry.message?.role === "assistant" &&
          entry.message.content?.some(
            (part) =>
              part.type === "toolCall" &&
              part.name === "bash" &&
              shellSource({ tool: "bash", args: part.arguments }) === row.admitted?.command
          )
      ),
      "transcript did not invoke the admitted build route"
    );
  return {
    role: row.role,
    source: row.source,
    issue: row.issue,
    task: row.task,
    session: before.claim.session,
    pod: first.pod.uid,
    sandbox: first.sandbox.uid,
    image: before.daemonImage,
    provider,
    model,
    observation: checked.observation ?? null,
    workCall: checked.workCall,
    buildJob: job ?? null,
  };
}

const ordinaryTest = "TestEachRolesTextIsItsOwnPartsThenThePodAndCommonParts";
const subOwnerTest = "TestASubOwnersTextIsItsTaskRolesPartsThenTheArchitectsPartThenItsOwn";
const composerPackage = "./internal/prompts";
type Variant = "workerRole" | "rootArchitect" | "subOwnerRole";
type ComposerRow = { role: string; variant: Variant; name: string; test: string };
const composerRows: ComposerRow[] = [
  { role: "architect", variant: "rootArchitect", name: "architect_of_a_root", test: ordinaryTest },
  { role: "architect", variant: "workerRole", name: "architect_of_a_child", test: ordinaryTest },
  ...["planner", "implementer", "tester", "reviewer", "merger"].map(
    (role): ComposerRow => ({ role, variant: "workerRole", name: role, test: ordinaryTest })
  ),
  ...["architect", "planner", "implementer", "tester", "reviewer"].map(
    (role): ComposerRow => ({ role, variant: "subOwnerRole", name: role, test: subOwnerTest })
  ),
];

export function composerMutation(source: string, row: Pick<ComposerRow, "role" | "variant">) {
  const seam =
    row.variant === "subOwnerRole"
      ? "return write(role, variant, roleTextOf(parts, source, variant == subOwnerRole).render(0))"
      : "text := roleTextOf(parts, source, false)";
  const start = "func (c *Composer) assemblePrompts(source map[string][]byte) error {";
  requireThat(
    source.split(start).length === 2 &&
      source.split(seam).length === 2 &&
      /^[a-z]+$/.test(row.role) &&
      ["workerRole", "rootArchitect", "subOwnerRole"].includes(row.variant),
    "pinned composer seam changed"
  );
  return source.replace(
    seam,
    `if role == claim.Role(${JSON.stringify(row.role)}) && variant == ${row.variant} {
			withoutPod := make([]string, 0, len(parts))
			for _, part := range parts {
				if part != podPart {
					withoutPod = append(withoutPod, part)
				}
			}
			parts = withoutPod
		}
		${seam}`
  );
}

function composerControls(commit: string, checkout: string, output: string) {
  requireThat(
    /^[a-f0-9]{40}$/.test(commit) && isAbsolute(checkout) && isAbsolute(output),
    "composer requires a full pinned Git commit, absolute checkout and absolute new output directory"
  );
  const repo = commandOutput("git", ["rev-parse", "--show-toplevel"], checkout).trim();
  requireThat(
    commandOutput("git", ["rev-parse", "HEAD"], repo).trim() === commit &&
      commandOutput(
        "git",
        ["status", "--porcelain", "--untracked-files=all", "--", "packages/daemon"],
        repo
      ) === "",
    "use a clean daemon checkout of the pinned commit"
  );
  const module = join(repo, "packages/daemon");
  const actual = join(module, "internal/prompts/sections.go");
  const body = readFileSync(actual, "utf8");
  mkdirSync(output, { mode: 0o700 });
  const temp = mkdtempSync(join(output, "overlay-"));
  const edited = join(temp, "sections.go");
  const overlay = join(temp, "overlay.json");
  function go(args: string[], label: string) {
    const cmd = ["test", "-json", "-count=1", ...args, composerPackage];
    const proc = spawnSync("go", cmd, {
      cwd: module,
      encoding: "utf8",
      timeout: 180_000,
      maxBuffer: 8 * 1024 * 1024,
    });
    writeFileSync(join(output, `${label}.jsonl`), proc.stdout ?? "", { flag: "wx", mode: 0o600 });
    writeFileSync(join(output, `${label}.stderr`), proc.stderr ?? "", { flag: "wx", mode: 0o600 });
    const events = (proc.stdout ?? "")
      .split("\n")
      .filter(Boolean)
      .map((line) => JSON.parse(line) as { Test?: string; Action: string; Output?: string });
    return { command: ["go", ...cmd], status: proc.status, events };
  }
  const results = [];
  try {
    writeFileSync(overlay, JSON.stringify({ Replace: { [actual]: edited } }), {
      flag: "wx",
      mode: 0o600,
    });
    for (const row of composerRows) {
      const label = `${row.variant}-${row.name}`;
      writeFileSync(edited, composerMutation(body, row), { mode: 0o600 });
      const red = go([`-overlay=${overlay}`, "-run", `^${row.test}$/^${row.name}$`], label);
      const eventName = `${row.test}/${row.name}`;
      const got = red.events
        .filter((e) => e.Test === eventName && e.Action === "output")
        .map((e) => e.Output)
        .join("");
      const [actual, expected] = got.split("want each section to hold the parts", 2);
      requireThat(
        red.status === 1 &&
          red.events.some((e) => e.Action === "fail" && e.Test === eventName) &&
          actual?.includes("the text holds, by section:") &&
          !actual.includes("pod.md in ") &&
          expected?.includes('"pod.md"') &&
          expected.includes("pod.md in "),
        `${label}: expected omission failure in the selected composer test; see ${output}`
      );
      results.push({ label, command: red.command, exit: red.status });
    }
    const green = go(["-run", `^(${ordinaryTest}|${subOwnerTest})$`], "unchanged");
    requireThat(
      green.status === 0 &&
        composerRows.every((row) =>
          green.events.some((e) => e.Action === "pass" && e.Test === `${row.test}/${row.name}`)
        ),
      `unchanged composer did not pass all role rows; see ${output}`
    );
    return {
      commit,
      negativeControls: results,
      unchanged: { command: green.command, exit: green.status },
      logs: output,
    };
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}

const usage = `
  bun scripts/e2e/staging-own-pod.ts capture <target.json> <ISSUE> <claim> <new-capture.json>
  bun scripts/e2e/staging-own-pod.ts check <target.json> <runs.json>
  bun scripts/e2e/staging-own-pod.ts composer <pinned-main-commit> <absolute-pinned-checkout> <new-absolute-output-dir>   # build runner only

Capture uses OWN_POD_STAGING_TOKEN_FILE (operator bearer, never written) and the explicit target:
  origin (Dispatch), daemonOrigin, project, repo, context, kubeconfig, namespace, daemonNamespace,
  daemonPod, daemonContainer, expectedDaemonImage (imageID digest).
Use an isolated staging namespace with the assigned issue Pod and Sandbox. Capture after
assignment but before the fixture acts, and again after its done-evidence, before release.
Run and clean up only your isolated staging fixtures, through the approved staging operations.
This check creates no external resource. Keep captures and logs in private scratch.

runs.json: { "subOwnersEnabled": <bool>, "runs": [...] }. Each run names role
(root-owner, child-owner, implementer, tester, sub-owner), source (guard, oom,
declared, fits), issue/task, assignedText (unique task-input fragment), requiredMemory
(e.g. "8 GiB", omit for fits), work {command, resultLine}, before and after capture
paths, trace (the collector's raw Oh My Pi JSONL for the exact session), audit
(complete audit.k8s.io/v1 Event JSONL for the capture window, including denied
requests and UID-bearing Pod and Sandbox GET responses at both captures; use audit
RequestResponse and not Kubernetes Events), and auditSubjects (Kubernetes users used by
the fixture, including its Pod service account). If using the permitted build route,
include admitted {namespace, name, command} with the exact staging command and Job.
The check output is an observation receipt, not a v100 verdict. It does not
judge the reason's meaning beyond checking the fixture's expected memory quantity.
`.trim();

async function main(args: string[]) {
  const [mode, file, third, fourth, fifth] = args;
  if (mode === "composer" && file && third && fourth && args.length === 4)
    return composerControls(file, third, fourth);
  if (mode === "capture" && file && third && fourth && fifth && args.length === 5) {
    const target = readStagingTarget(JSON.parse(readFileSync(file, "utf8")));
    const tokenPath = process.env.OWN_POD_STAGING_TOKEN_FILE;
    requireThat(
      tokenPath && isAbsolute(tokenPath),
      "missing absolute OWN_POD_STAGING_TOKEN_FILE for staging capture"
    );
    const token = readFileSync(tokenPath, "utf8").trim();
    requireThat(token && !/\s/.test(token), "staging token file is empty or malformed");
    const snapshot = await capture(target, third, fourth, token);
    writeFileSync(fifth, `${JSON.stringify(snapshot, null, 2)}\n`, { flag: "wx", mode: 0o600 });
    return { issue: snapshot.issue.key, image: snapshot.daemonImage, capture: fifth };
  }
  if (mode === "check" && file && third && args.length === 3) {
    const target = readStagingTarget(JSON.parse(readFileSync(file, "utf8")));
    const { subOwnersEnabled, runs } = JSON.parse(readFileSync(third, "utf8")) as {
      subOwnersEnabled: boolean;
      runs: Run[];
    };
    requireThat(
      typeof subOwnersEnabled === "boolean" && Array.isArray(runs),
      "matrix must declare whether the staging build ships sub-owners"
    );
    const roles = [
      "root-owner",
      "child-owner",
      "implementer",
      "tester",
      ...(subOwnersEnabled ? ["sub-owner"] : []),
    ];
    const sources = new Set(runs.filter((r) => r.source !== "fits").map((r) => r.source));
    requireThat(
      runs.length === roles.length + 1 &&
        runs.filter((r) => r.source === "fits").length === 1 &&
        roles.every((role) => runs.some((r) => r.source !== "fits" && r.role === role)) &&
        runs.every((r) => roles.includes(r.role)) &&
        sources.size === 3 &&
        ["guard", "oom", "declared"].every((s) => sources.has(s as Source)),
      "matrix needs one excess run per required role, all three memory sources, and one work-fits run"
    );
    const observations = runs.map((row) => checkRun(dirname(resolve(third)), target, row));
    requireThat(
      new Set(observations.map((row) => row.session)).size === runs.length,
      "matrix reused a session across fixtures"
    );
    return {
      verification: "v100",
      check: "v-own-pod",
      stagingBuild: target.expectedDaemonImage,
      observations,
    };
  }
  if (mode === "--help" && args.length === 1) return undefined;
  throw new Error(usage);
}

if (import.meta.main) {
  try {
    const output = await main(process.argv.slice(2));
    console.log(output === undefined ? usage : JSON.stringify(output, null, 2));
  } catch (error) {
    console.error(`staging-own-pod: ${error instanceof Error ? error.message : String(error)}`);
    process.exitCode = 1;
  }
}
