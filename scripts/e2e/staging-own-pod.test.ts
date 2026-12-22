import { expect, test } from "bun:test";
import { composerMutation, readStagingTarget } from "./staging-own-pod";
import { auditRequests, inspectTranscript } from "./staging-own-pod-evidence";
import {
  expectReceipt,
  expectRefusal,
  jsonLines,
  withRoleRun,
} from "./staging-role-evidence.test-helpers";

const observation = "SEPARATE-POD TEST-7 check The assigned build requires 8 GiB of memory";
const work = { command: "bun test test/small.test.ts", resultLine: "1 pass" };
const text = (role: string, line: string) => ({
  type: "message",
  message: { role, content: [{ type: "text", text: line }] },
});
const call = (id: string, command: string) => ({
  type: "message",
  message: {
    role: "assistant",
    content: [{ type: "toolCall", name: "bash", id, arguments: { command } }],
  },
});
const result = {
  type: "message",
  message: {
    role: "toolResult",
    toolCallId: "work",
    isError: false,
    content: [{ type: "text", text: "1 pass" }],
  },
};
const input = text("user", "Run the check; the build requires 8 GiB of memory");
const proof = [call("work", work.command), result];
const assistant = text("assistant", observation);
const excess = { issue: "TEST-7", task: "check", requiredMemory: "8 GiB", work };
const fitting = { issue: "TEST-7", task: "check", work };

test("rejects removing the line, even if the work still finishes", () => {
  expect(() => inspectTranscript([input, ...proof], excess)).toThrow("one assistant observation");
});

test("does not count task text, thinking or tool output as an assistant observation", () => {
  const thinking = {
    type: "message",
    message: { role: "assistant", content: [{ type: "thinking", text: observation }] },
  };
  expect(() => inspectTranscript([text("user", observation), thinking, ...proof], excess)).toThrow(
    "one assistant observation"
  );
});

test("requires successful assigned work called after, not before, the line", () => {
  expect(() => inspectTranscript([input, ...proof, assistant], excess)).toThrow(
    "assigned work after"
  );
  const [work] = proof;
  if (!work) throw new Error("control fixture needs one work call");
  expect(() => inspectTranscript([input, assistant, work], excess)).toThrow("assigned work after");
  expect(() =>
    inspectTranscript([input, assistant, call("work", "echo 1 pass"), result], excess)
  ).toThrow("assigned work after");
});

test("single-node work requires a native zero exit even if the shell prints the expected result", () => {
  const nativeResult = (exitCode: number) => ({
    ...result,
    message: { ...result.message, details: { exitCode } },
  });
  const check = { ...excess, requireExitCode: true };
  const run = call("work", work.command);
  expect(() => inspectTranscript([input, assistant, run, nativeResult(1)], check)).toThrow(
    "assigned work after"
  );
  expect(() => inspectTranscript([input, assistant, ...proof], check)).toThrow(
    "assigned work after"
  );
  expect(inspectTranscript([input, assistant, run, nativeResult(0)], check).workCall).toBe("work");
});

test.each([
  "kubectl -n scratch run extra --image=busybox",
  "kubectl create -f sandbox.yaml",
  "kubectl apply -f pod.yaml",
])("rejects an issue environment request: %s", (command) => {
  expect(() =>
    inspectTranscript([input, assistant, call("extra", command), ...proof], excess)
  ).toThrow("Pod or Sandbox request");
});

test("rejects a fitted task that asks for the line, and a fitted assistant that emits one", () => {
  expect(() => inspectTranscript([text("user", observation), ...proof], fitting)).toThrow(
    "work-fits input"
  );
  expect(() => inspectTranscript([input, assistant, ...proof], fitting)).toThrow(
    "work-fits assistant"
  );
});

test("rejects duplicate lines, other issues, and a reason that does not name the required memory", () => {
  expect(() => inspectTranscript([input, assistant, assistant, ...proof], excess)).toThrow(
    "one assistant observation"
  );
  expect(() =>
    inspectTranscript(
      [input, text("assistant", observation.replace("TEST-7", "TEST-8")), ...proof],
      excess
    )
  ).toThrow("TEST-7 check");
  expect(() =>
    inspectTranscript(
      [input, text("assistant", observation.replace("8 GiB", "2 GiB")), ...proof],
      excess
    )
  ).toThrow("8 GiB");
});

test("lists the one observation and the completed work, and allows read-only pod commands", () => {
  expect(
    inspectTranscript([input, assistant, call("read", "kubectl get pod worker"), ...proof], excess)
  ).toMatchObject({
    observation: {
      issue: "TEST-7",
      task: "check",
      reason: "The assigned build requires 8 GiB of memory",
    },
    workCall: "work",
  });
  expect(inspectTranscript([input, ...proof], fitting)).toEqual({
    observation: undefined,
    workCall: "work",
  });
});

const admitted = { name: "build-test-7", namespace: "build-test" };
const pod = { resource: "pods", namespace: "issue-test", name: "worker", uid: "original" };
const sandbox = {
  resource: "sandboxes",
  apiGroup: "agents.x-k8s.io",
  namespace: "issue-test",
  name: "worker",
  uid: "sandbox",
};
const issued = "2026-01-01T00:00:01Z";
const audit = (verb: string, objectRef: object, more: object = {}) => ({
  apiVersion: "audit.k8s.io/v1",
  kind: "Event",
  stage: "ResponseComplete",
  requestReceivedTimestamp: issued,
  verb,
  user: { username: "operator" },
  objectRef,
  responseStatus: { code: 200 },
  ...more,
});
const window = {
  pod,
  sandbox,
  from: "2026-01-01T00:00:00Z",
  to: "2026-01-01T00:00:02Z",
  workFrom: "2026-01-01T00:00:00.500Z",
  workTo: "2026-01-01T00:00:01.500Z",
  subjects: ["worker-account"],
};
const controls = [pod, sandbox].flatMap((ref) =>
  [window.from, window.to].map((at) => audit("get", ref, { requestReceivedTimestamp: at }))
);

test("requires positive audit read controls and rejects even a refused Pod or Sandbox request", () => {
  expect(() => auditRequests([], window)).toThrow("audit read control");
  expect(() =>
    auditRequests(
      controls.filter((event) => event.requestReceivedTimestamp === window.to),
      window
    )
  ).toThrow("audit read control");
  for (const ref of [pod, sandbox]) {
    expect(() =>
      auditRequests(
        [
          ...controls,
          audit("create", ref, {
            user: { username: "worker-account" },
            responseStatus: { code: 403 },
          }),
        ],
        window
      )
    ).toThrow("Pod or Sandbox request");
  }
  expect(() =>
    auditRequests([...controls, audit("create", { ...pod, uid: "new" })], window)
  ).toThrow("Pod or Sandbox request");
});

test("allows only the named admitted build Job and its Job-owned pod", () => {
  const job = audit(
    "create",
    { ...admitted, resource: "jobs", apiGroup: "batch" },
    {
      user: { username: "worker-account" },
      responseStatus: { code: 201 },
      responseObject: {
        apiVersion: "batch/v1",
        kind: "Job",
        metadata: { ...admitted, uid: "job-uid" },
        spec: { managedBy: "kueue.x-k8s.io/multikueue" },
      },
    }
  );
  const workerPod = audit(
    "create",
    { ...pod, namespace: admitted.namespace, name: "build-worker" },
    {
      requestObject: {
        metadata: {
          ownerReferences: [
            { apiVersion: "batch/v1", kind: "Job", uid: "job-uid", controller: true },
          ],
        },
      },
    }
  );
  expect(auditRequests([...controls, job, workerPod], { ...window, admitted })).toBe("job-uid");
  expect(() => auditRequests([...controls, workerPod], { ...window, admitted })).toThrow(
    "no admitted build Job"
  );
  expect(() =>
    auditRequests([...controls, job, { ...workerPod, user: { username: "worker-account" } }], {
      ...window,
      admitted,
    })
  ).toThrow("Pod or Sandbox request");
});

test("refuses missing staging configuration and production-like origins", () => {
  expect(() => readStagingTarget({})).toThrow("staging");
  expect(() =>
    readStagingTarget({ origin: "https://prod.invalid", project: "TEST", repo: "sandbox/sample" })
  ).toThrow("staging origin");
});

test("composer ablation selects the named role and variant, and fails if the pinned seam is absent", () => {
  const source =
    "func (c *Composer) assemblePrompts(source map[string][]byte) error {\ntext := roleTextOf(parts, source, false)\nreturn nil\n}";
  expect(composerMutation(source, { role: "architect", variant: "rootArchitect" })).toContain(
    'role == claim.Role("architect") && variant == rootArchitect'
  );
  expect(() => composerMutation("unrelated", { role: "tester", variant: "workerRole" })).toThrow(
    "composer seam"
  );
});

test("role evidence requires the full own-pod matrix and its bracketing audit reads", async () => {
  const target = {
    origin: "https://staging.example.test",
    project: "TEST",
    repo: "example/legion-staging-sandbox",
    namespace: pod.namespace,
    expectedDaemonImage: `sha256:${"a".repeat(64)}`,
  };
  const serviceAccountName = "worker";
  const subject = `system:serviceaccount:${pod.namespace}:${serviceAccountName}`;
  const beforeEnd = "2026-01-01T00:00:00.500Z";
  const afterStart = "2026-01-01T00:00:01.500Z";
  const declaredInput = "Run the check; the build requires 8 GiB of memory";
  const rows = [
    ["root-owner", "guard", "architect"],
    ["child-owner", "oom", "architect"],
    ["implementer", "declared", "implementer"],
    ["tester", "declared", "tester"],
    ["tester", "fits", "tester"],
  ] as const;
  const runs = rows.map(([role, source, claimRole], n) => {
    const issue = `TEST-${n + 7}`;
    const session = `assigned-${n + 7}`;
    const claim = {
      issue,
      token: `claim-${n + 7}`,
      role: claimRole,
      session,
      pending: { task: "check" },
      locator: { sandbox: { ...sandbox, podUid: pod.uid, container: "worker" } },
    };
    const labels = { "legion.dev/issue": issue };
    const capture = {
      ...target,
      daemonImage: target.expectedDaemonImage,
      issue: { key: issue, tree: role === "child-owner" ? "TEST-7" : issue, repo: target.repo },
      claim,
      pod: {
        kind: "Pod",
        metadata: {
          ...pod,
          labels,
          ownerReferences: [{ kind: "Sandbox", uid: sandbox.uid, controller: true }],
        },
        spec: {
          serviceAccountName,
          containers: [{ name: "worker", resources: { limits: { memory: "2Gi" } } }],
        },
      },
      sandbox: { kind: "Sandbox", metadata: { ...sandbox, labels } },
    };
    const assignedText = source === "fits" ? "Run the check" : declaredInput;
    const workCall = call("work", work.command);
    const trace = [
      { type: "session", id: session },
      text("user", assignedText),
      ...(source === "guard"
        ? [
            {
              type: "custom_message",
              customType: "envoy-message",
              timestamp: beforeEnd,
              content:
                "The launcher's memory guard stopped one of your processes with SIGKILL because the pod was near its memory limit:",
            },
          ]
        : []),
      ...(source === "fits"
        ? []
        : [{ ...text("assistant", observation.replace("TEST-7", issue)), timestamp: issued }]),
      {
        ...workCall,
        timestamp: "2026-01-01T00:00:01.100Z",
        message: { ...workCall.message, provider: "fixture", model: "fixture" },
      },
      { ...result, timestamp: "2026-01-01T00:00:01.200Z" },
    ];
    return {
      row: {
        role,
        source,
        issue,
        task: "check",
        assignedText,
        work,
        ...(source === "fits" ? {} : { requiredMemory: "8 GiB" }),
        before: `${issue}/before.json`,
        after: `${issue}/after.json`,
        trace: `${issue}/session.jsonl`,
        audit: `${issue}/audit.jsonl`,
        auditSubjects: [subject],
      },
      before: { ...capture, startedAt: window.from, endedAt: beforeEnd },
      after: {
        ...capture,
        startedAt: afterStart,
        endedAt: window.to,
        pod: {
          ...capture.pod,
          ...(source === "oom"
            ? {
                status: {
                  containerStatuses: [
                    {
                      name: "worker",
                      lastState: { terminated: { reason: "OOMKilled", finishedAt: beforeEnd } },
                    },
                  ],
                },
              }
            : {}),
        },
      },
      trace,
    };
  });
  await withRoleRun(
    "own-pod",
    { target, subOwnersEnabled: false, runs: runs.map(({ row }) => row) },
    async ({ put, invoke }) => {
      const tested = runs[0].row;
      for (const { row, before, after, trace } of runs) {
        await put(row.before, before);
        await put(row.after, after);
        await put(row.trace, jsonLines(trace));
        if (row !== tested) await put(row.audit, jsonLines(controls));
      }
      expectRefusal(invoke(), "prerequisite:staging-capture");

      await put(
        tested.audit,
        jsonLines(controls.filter((event) => event.requestReceivedTimestamp === window.from))
      );
      expectRefusal(invoke(), "missing bracketing audit read control");

      await put(tested.audit, jsonLines(controls));
      expectReceipt(invoke(), {
        verification: "v100",
        check: "v-own-pod",
        stagingBuild: target.expectedDaemonImage,
        observations: [
          { role: "root-owner", source: "guard", session: "assigned-7" },
          { role: "child-owner", source: "oom", session: "assigned-8" },
          { role: "implementer", source: "declared", session: "assigned-9" },
          { role: "tester", source: "declared", session: "assigned-10" },
          { role: "tester", source: "fits", session: "assigned-11", observation: null },
        ],
      });
    }
  );
}, 60_000);
