import { parseArgs } from "node:util";
import { z } from "zod";
import {
  DISPATCH_TOOL_DEADLINE_MS,
  DispatchClient,
  DispatchWriteLandedError,
} from "../../packages/envoy-client/src/dispatch-http";
import {
  type Category,
  checkBuild,
  type DispatchConfig,
  EXIT_CODE,
  errorCategory,
  ISSUE_KEY,
  overallVerdict,
  readCommandLine,
  readJson,
  runScript,
  UsageError,
  type Verdict,
} from "./production-check-runtime.ts";

const PROJECT_KEY = /^[A-Z][A-Z0-9]*$/;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const OTHER = "other";

const SPEC = "spec.md";
const VERIFICATION = "verification.md";
const NOTES = "notes.md";
const DOCUMENT_NAMES: readonly string[] = [SPEC, VERIFICATION, NOTES];

const ASSERTIONS = 3;

export const WRITTEN = {
  title: "Scratch issue of the INFRA-3096 production check of the moved approval request report",
  spec: "# Design\n\nThe design, as it stands.\n",
  verification: "# Verification\n\nOne check.\n",
  notes: "# Notes\n\nOne note.\n",
  summary: "The INFRA-3096 production check asks for approval of its own scratch documents.",
  sentence: "One more check the person has not seen.",
  note: "One more note.",
  reason:
    "The INFRA-3096 production check of the moved approval request report made this scratch " +
    "issue, and its run is over, so it closes it again.",
} as const;

const CLI_LINE: readonly string[] = ["moved the open approval request", "Not yours to hand back?"];

const USAGE = {
  arguments: "unknown option, missing option value or stray argument",
  project: "--project takes the key of the project the check writes its scratch issue in",
} as const;

const CreatedIssue = z.looseObject({
  key: z.string(),
  primary_artifact_id: z.string(),
  created: z.boolean(),
});

const Uploaded = z.looseObject({
  artifact: z.looseObject({ id: z.string() }),
  version: z.looseObject({ number: z.int().min(1) }),
});

const OpenedRequest = z.looseObject({
  ask: z.looseObject({ id: z.string() }).nullable(),
  version: z.int().min(1),
});

const MovedDocument = z.looseObject({
  name: z.string(),
  requested_version: z.int().min(1),
  version: z.int().min(1),
});

const MovedReport = z.looseObject({
  ask_id: z.string(),
  issue: z.string().optional(),
  project: z.string().optional(),
  documents: z.array(MovedDocument).nullable(),
});

const EditAnswer = z.looseObject({
  version: z.looseObject({ number: z.int().min(1) }).nullable(),
  advice: z.looseObject({ moved_approval_request: MovedReport.optional() }).optional(),
});

const IssueStatus = z.looseObject({ status: z.string() });

const ListedIssue = z.looseObject({
  key: z.string(),
  title: z.string(),
  status: z.string(),
  created_at: z.string(),
  primary_artifact_id: z.string(),
});

const ListedArtifact = z.looseObject({
  id: z.string(),
  name: z.string(),
  versions: z.array(z.looseObject({ number: z.int().min(1) })).nullable(),
});

const ListedAsk = z.looseObject({
  id: z.string(),
  kind: z.string(),
  approval: z.looseObject({ artifact_id: z.string(), requested_version: z.int().min(1) }).nullish(),
});

interface Options {
  readonly project: string;
}

export interface ExpectedMove {
  readonly askID: string;
  readonly issueKey: string;
  readonly name: string;
  readonly requestedVersion: number;
  readonly version: number;
}

interface Judgement {
  readonly verdict: "pass" | "fail";
  readonly line: string;
}

export interface DispatchWrites {
  healthz(): Promise<unknown>;
  createIssue(project: string): Promise<unknown>;
  setStatus(key: string, status: string): Promise<unknown>;
  upload(key: string, name: string, content: string): Promise<unknown>;
  requestApproval(artifactID: string): Promise<unknown>;
  edit(artifactID: string, sentence: string): Promise<unknown>;
  close(key: string): Promise<unknown>;
  listIssues(project: string): Promise<unknown>;
  readIssue(key: string): Promise<unknown>;
  listArtifacts(key: string): Promise<unknown>;
  openAsks(key: string): Promise<unknown>;
  docEditCommand(key: string, artifactID: string, sentence: string): Promise<CommandRun>;
}

export interface CommandRun {
  readonly code: number | null;
  readonly line: boolean;
}

interface Scratch {
  readonly key: string;
  readonly documents?: ScratchDocuments;
}

interface ScratchDocuments {
  readonly spec: string;
  readonly verification: string;
  readonly notes: string;
  readonly verificationVersion: number;
}

type Out = (line: string) => void;

function readFlags(argv: readonly string[]) {
  try {
    return parseArgs({ args: [...argv], options: { project: { type: "string" } }, strict: true })
      .values;
  } catch {
    throw new UsageError(USAGE.arguments);
  }
}

export function parseArguments(argv: readonly string[]): Options {
  const project = readFlags(argv).project;
  if (project === undefined || !PROJECT_KEY.test(project)) throw new UsageError(USAGE.project);
  return { project };
}

function documentName(name: string): string {
  return DOCUMENT_NAMES.includes(name) ? name : OTHER;
}

export function judgeMoved(answer: unknown, expected: ExpectedMove): Judgement {
  const report = EditAnswer.parse(answer).advice?.moved_approval_request;
  if (report === undefined) return { verdict: "fail", line: "moved report=none fail" };
  const ask = report.ask_id === expected.askID ? expected.askID : OTHER;
  const place =
    report.issue === expected.issueKey && (report.project === undefined || report.project === "")
      ? expected.issueKey
      : OTHER;
  const documents = report.documents ?? [];
  const printed =
    documents.length === 0
      ? "none"
      : documents
          .map(
            (document) =>
              `${documentName(document.name)}:${document.requested_version}/${document.version}`
          )
          .join(",");
  const moved = documents.some(
    (document) =>
      document.name === expected.name &&
      document.requested_version === expected.requestedVersion &&
      document.version === expected.version
  );
  const verdict = ask !== OTHER && place !== OTHER && moved ? "pass" : "fail";
  return {
    verdict,
    line: `moved ask=${ask} issue=${place} documents=${printed} ${verdict}`,
  };
}

export function judgeControl(answer: unknown, name: string): Judgement {
  const present = EditAnswer.parse(answer).advice?.moved_approval_request !== undefined;
  const verdict = present ? "fail" : "pass";
  return {
    verdict,
    line: `control document=${documentName(name)} report=${present ? "present" : "none"} ${verdict}`,
  };
}

async function written(
  step: string,
  write: () => Promise<unknown>,
  readBack: () => Promise<unknown>,
  out: Out
): Promise<unknown> {
  try {
    return await write();
  } catch (error) {
    if (!(error instanceof DispatchWriteLandedError)) throw error;
    const made = await readBack();
    if (made === undefined) throw error;
    out(`${step} landed: read back`);
    return made;
  }
}

function madeIssue(listed: unknown): unknown {
  const newest = z
    .array(ListedIssue)
    .parse(listed)
    .filter((issue) => issue.title === WRITTEN.title && issue.status !== "done")
    .reduce<z.infer<typeof ListedIssue> | undefined>(
      (found, issue) =>
        found === undefined || Date.parse(issue.created_at) > Date.parse(found.created_at)
          ? issue
          : found,
      undefined
    );
  return (
    newest && { key: newest.key, primary_artifact_id: newest.primary_artifact_id, created: true }
  );
}

function madeUpload(listed: unknown, name: string): unknown {
  const document = z
    .array(ListedArtifact)
    .parse(listed)
    .find((artifact) => artifact.name === name);
  const number = Math.max(0, ...(document?.versions ?? []).map((version) => version.number));
  return document && number > 0
    ? { artifact: { id: document.id }, version: { number } }
    : undefined;
}

function madeRequest(listed: unknown, spec: string): unknown {
  const ask = z
    .array(ListedAsk)
    .parse(listed)
    .find((open) => open.kind === "approval" && open.approval?.artifact_id === spec);
  return ask?.approval
    ? { ask: { id: ask.id }, version: ask.approval.requested_version }
    : undefined;
}

async function makeScratch(
  project: string,
  writes: DispatchWrites,
  out: Out
): Promise<Scratch | undefined> {
  let key: string;
  let spec: string;
  try {
    const created = CreatedIssue.parse(
      await written(
        "scratch",
        () => writes.createIssue(project),
        async () => madeIssue(await writes.listIssues(project)),
        out
      )
    );
    if (
      !created.created ||
      !ISSUE_KEY.test(created.key) ||
      !created.key.startsWith(`${project}-`)
    ) {
      out("scratch unavailable: refused");
      return undefined;
    }
    key = created.key;
    spec = created.primary_artifact_id;
  } catch (error) {
    out(`scratch unavailable: ${errorCategory(error)}`);
    return undefined;
  }
  const upload = async (name: string, content: string) =>
    Uploaded.parse(
      await written(
        "upload",
        () => writes.upload(key, name, content),
        async () => madeUpload(await writes.listArtifacts(key), name),
        out
      )
    );
  try {
    const status = IssueStatus.parse(
      await written(
        "status",
        () => writes.setStatus(key, "in_progress"),
        () => writes.readIssue(key),
        out
      )
    ).status;
    if (status !== "in_progress") {
      out(`status issue=${key} status=${OTHER} fail`);
      return { key };
    }
    const verification = await upload(VERIFICATION, WRITTEN.verification);
    const notes = await upload(NOTES, WRITTEN.notes);
    out(`scratch issue=${key} documents=${SPEC},${VERIFICATION},${NOTES} pass`);
    return {
      key,
      documents: {
        spec,
        verification: verification.artifact.id,
        notes: notes.artifact.id,
        verificationVersion: verification.version.number,
      },
    };
  } catch (error) {
    out(`scratch unavailable: ${errorCategory(error)}`);
    return { key };
  }
}

async function openRequest(
  scratch: Scratch & { documents: ScratchDocuments },
  writes: DispatchWrites,
  out: Out
): Promise<string | undefined> {
  const { spec } = scratch.documents;
  try {
    const opened = OpenedRequest.parse(
      await written(
        "request",
        () => writes.requestApproval(spec),
        async () => madeRequest(await writes.openAsks(scratch.key), spec),
        out
      )
    );
    const ask = opened.ask;
    if (ask === null || !UUID.test(ask.id)) {
      out("request unavailable: refused");
      return undefined;
    }
    out(`request ask=${ask.id} include-verification=yes pass`);
    return ask.id;
  } catch (error) {
    out(`request unavailable: ${errorCategory(error)}`);
    return undefined;
  }
}

async function checkMoved(
  scratch: Scratch & { documents: ScratchDocuments },
  askID: string,
  writes: DispatchWrites,
  out: Out
): Promise<Verdict> {
  try {
    const answer = await writes.edit(scratch.documents.verification, WRITTEN.sentence);
    const stored = EditAnswer.parse(answer).version;
    if (stored === null) {
      out("moved unavailable: refused");
      return "unavailable";
    }
    const judgement = judgeMoved(answer, {
      askID,
      issueKey: scratch.key,
      name: VERIFICATION,
      requestedVersion: scratch.documents.verificationVersion,
      version: stored.number,
    });
    out(judgement.line);
    return judgement.verdict;
  } catch (error) {
    out(`moved unavailable: ${errorCategory(error)}`);
    return "unavailable";
  }
}

async function observeCommand(
  scratch: Scratch & { documents: ScratchDocuments },
  writes: DispatchWrites,
  out: Out
): Promise<void> {
  const run = await writes.docEditCommand(
    scratch.key,
    scratch.documents.verification,
    WRITTEN.sentence
  );
  out(`observed cli-line=${run.line ? "yes" : "no"} exit=${run.code ?? "none"}`);
}

async function checkControl(
  documents: ScratchDocuments,
  writes: DispatchWrites,
  out: Out
): Promise<Verdict> {
  try {
    const judgement = judgeControl(await writes.edit(documents.notes, WRITTEN.note), NOTES);
    out(judgement.line);
    return judgement.verdict;
  } catch (error) {
    out(`control unavailable: ${errorCategory(error)}`);
    return "unavailable";
  }
}

async function closeScratch(key: string, writes: DispatchWrites, out: Out): Promise<Verdict> {
  try {
    const closed = IssueStatus.parse(
      await written(
        "close",
        () => writes.close(key),
        () => writes.readIssue(key),
        out
      )
    );
    const done = closed.status === "done";
    out(`close issue=${key} status=${done ? "done" : OTHER} ${done ? "pass" : "fail"}`);
    return done ? "pass" : "fail";
  } catch (error) {
    out(`close issue=${key} unavailable: ${errorCategory(error)}`);
    return "unavailable";
  }
}

export async function runCheck(
  options: Options,
  writes: DispatchWrites,
  out: Out
): Promise<number> {
  const assertions: Verdict[] = [];
  let blocked = (await checkBuild(writes, out)) === "unavailable";
  let scratch: Scratch | undefined;
  try {
    scratch = await makeScratch(options.project, writes, out);
    const documents = scratch?.documents;
    if (scratch === undefined || documents === undefined) {
      blocked = true;
    } else {
      const opened = { ...scratch, documents };
      const askID = await openRequest(opened, writes, out);
      if (askID === undefined) {
        blocked = true;
      } else {
        assertions.push(await checkMoved(opened, askID, writes, out));
        await observeCommand(opened, writes, out);
        assertions.push(await checkControl(documents, writes, out));
      }
    }
  } finally {
    if (scratch !== undefined) assertions.push(await closeScratch(scratch.key, writes, out));
  }
  const result: Verdict = blocked ? "unavailable" : overallVerdict(assertions);
  const code = EXIT_CODE[result];
  out(`result ${result} exit=${code}`);
  const passed = assertions.filter((verdict) => verdict === "pass").length;
  out(
    passed === ASSERTIONS
      ? `all ${ASSERTIONS} assertions passed`
      : `assertions passed ${passed} of ${ASSERTIONS}`
  );
  return code;
}

async function runDocEditCommand(
  key: string,
  artifactID: string,
  sentence: string
): Promise<CommandRun> {
  try {
    const child = Bun.spawn(
      [
        "dispatch",
        "doc-edit",
        "--issue",
        key,
        "--artifact",
        artifactID,
        "--ops-json",
        JSON.stringify([{ op: "insert", markdown: sentence, after: "end" }]),
      ],
      {
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
        timeout: DISPATCH_TOOL_DEADLINE_MS,
        killSignal: "SIGKILL",
      }
    );
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    const printed = `${stdout}\n${stderr}`;
    return { code, line: CLI_LINE.every((part) => printed.includes(part)) };
  } catch {
    return { code: null, line: false };
  }
}

export function liveDispatch(config: DispatchConfig): DispatchWrites {
  const actor = { kind: "session", id: process.env.DISPATCH_SESSION_ID || "unknown" };
  const client = () => new DispatchClient(config.url, config.credential);
  const insert = (sentence: string) => ({
    actor,
    ops: [{ op: "insert", markdown: sentence, after: "end" }],
  });
  return {
    healthz: () =>
      readJson(`${config.url}/healthz`, {}, (status) => status === 200 || status === 503),
    createIssue: (project) =>
      client().issue({
        actor,
        project,
        title: WRITTEN.title,
        spec: WRITTEN.spec,
        force: true,
      }),
    setStatus: (key, status) => client().updateIssue(key, { actor, status }),
    upload: (key, name, content) => client().artifact(key, { actor, name, content }),
    requestApproval: (artifactID) =>
      client().requestApproval(artifactID, {
        actor,
        summary: WRITTEN.summary,
        include_verification: true,
      }),
    edit: (artifactID, sentence) => client().docEdit(artifactID, insert(sentence)),
    close: async (key) => {
      await client()
        .comment(key, { actor, body: WRITTEN.reason })
        .catch(() => undefined);
      return client().updateIssue(key, { actor, status: "done" });
    },
    listIssues: (project) => client().listAllIssues({ project }),
    readIssue: (key) => client().getIssue(key),
    listArtifacts: (key) => client().listIssueArtifacts(key),
    openAsks: (key) => client().listIssueAsks(key, "open"),
    docEditCommand: runDocEditCommand,
  };
}

async function main(argv: readonly string[]): Promise<number> {
  const prelude = await readCommandLine(argv, parseArguments, "config" satisfies Category);
  if (!prelude.ready) return prelude.code;
  return runCheck(prelude.options, liveDispatch(prelude.config), (line) => {
    console.log(line);
  });
}

if (import.meta.main) await runScript(main);
