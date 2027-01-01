#!/usr/bin/env bun
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { overridesAtV1 } from "./captured-v2";
import { applyRebuildPatch, gitEnvironment } from "./case-patch";
import {
  ClassificationFixture,
  ClassificationReply,
  classificationCarries,
  classificationRefused,
  classificationWorld,
  FORWARD_CLASSIFICATION_WORLDS,
} from "./forward-classification";
import {
  CaseBase,
  CaseClassification,
  CaseDispatch,
  CaseEvidence,
  CaseInput,
  caseIdentity,
  manualPassAt,
  pullBaseProblem,
  REQUIREMENT_ANCHOR,
  requireCaseEvidence,
} from "./forward-world";
import { appLogin, identityRoutes } from "./github-identity";
import { commitId, issueKey, nonEmpty } from "./record-values";
import { GhRoute, RigDaemonRequest, repository } from "./scored-runs-contracts";
import { capturedSeedDocuments } from "./seed-documents";

const ReadPath = z
  .string()
  .regex(/^\/api\/v[12]\/[!-~]+$/)
  .refine((value) => {
    const url = new URL(value, "http://localhost");
    return `${url.pathname}${url.search}` === value && url.hash === "";
  });
const RecordedRead = z.strictObject({
  path: ReadPath,
  status: z.number().int().min(200).max(499),
  contentType: z.string(),
  body: z.string(),
});
const StagedCase = z.strictObject({
  version: z.literal(1),
  id: z.string().regex(/^[A-Za-z0-9][A-Za-z0-9_-]*$/),
  issue: z.strictObject({ key: issueKey, repository }),
  commit: commitId,
  patch: nonEmpty.optional(),
  at: z.iso.datetime(),
  task: nonEmpty,
  dispatch: z.array(RecordedRead),
  withheld: z.array(ReadPath).default([]),
  world: z
    .strictObject({
      role: RigDaemonRequest.shape.role,
      moment: RigDaemonRequest.shape.moment,
      phase: z.enum(["retro", "merging"]).optional(),
      steps: z.array(nonEmpty).nonempty(),
      pull: z.strictObject({
        number: z.number().int().positive(),
        base: nonEmpty,
        baseCommit: commitId,
        head: nonEmpty,
        ...CaseBase.shape,
      }),
      anchors: z.array(nonEmpty).nonempty(),
      github: z.array(GhRoute),
      dispatch: z
        .array(z.strictObject({ path: ReadPath, body: nonEmpty }))
        .refine((reads) => new Set(reads.map((read) => read.path)).size === reads.length, {
          message: "Dispatch override paths must be unique",
        })
        .superRefine(overridesAtV1)
        .optional(),
      input: CaseInput.optional(),
      evidence: CaseEvidence.optional(),
      classification: CaseClassification.extend({ reply: ClassificationReply }).optional(),
    })
    .superRefine((world, context) => {
      if (world.phase !== undefined && world.moment !== "notice")
        context.addIssue({
          code: "custom",
          path: ["phase"],
          message: "phase is only supported for notice",
        });
    }),
});

type StagedCase = z.infer<typeof StagedCase>;
type Moment = StagedCase["world"]["moment"];
const ROLES: Record<Moment, StagedCase["world"]["role"]> = {
  retro: "implementer",
  merging: "merger",
  notice: "architect",
  accepting: "architect",
  implementing: "implementer",
  reviewing: "reviewer",
  "retro-closed": "implementer",
  "retro-merged": "implementer",
  "child-status": "architect",
};

const ReadIssue = z.object({
  key: issueKey,
  title: nonEmpty,
  status: nonEmpty,
  parent: issueKey.nullish(),
  primary_artifact_id: z.string().nullish(),
  verification_artifact_id: z.string().nullish(),
  plan_artifact_id: z.string().nullish(),
});
const ReadComment = z.object({ id: z.string().optional(), body: z.string() });
const HandoffList = z.array(z.object({ id: nonEmpty, phase: nonEmpty })).nullable();
const HandoffRead = z.object({ issue_key: issueKey, phase: nonEmpty, body: z.string() });
const Artifacts = z.array(z.object({ id: nonEmpty, slug: nonEmpty }));
const Markdown = z.object({ markdown: z.string() });
const ResultCount = z.union([z.number().int().nonnegative(), z.boolean()]).nullish();
const ReadResults = z.object({
  checks: z
    .array(
      z.object({
        block_id: nonEmpty,
        when: nonEmpty,
        ci_check: z.string().nullish(),
        results: z
          .array(
            z.object({
              verdict: nonEmpty,
              commit_sha: z.string(),
              excluded: ResultCount,
              skipped: ResultCount,
              not_counted: z.string().nullish(),
              retracted: z.unknown().optional(),
            })
          )
          .nullish(),
      })
    )
    .nullable(),
});

function parse<T>(schema: z.ZodType<T>, contents: string, field: string): T {
  let value: unknown;
  try {
    value = JSON.parse(contents);
  } catch {
    throw new Error(`${field}: invalid JSON`);
  }
  const result = schema.safeParse(value);
  if (!result.success) throw new Error(`${field}: ${z.prettifyError(result.error)}`);
  return result.data;
}

function checkTask(bundle: StagedCase, rootPhase?: string): void {
  const { role, moment } = bundle.world;
  if (role !== ROLES[moment]) throw new Error(`world.role: ${moment} requires ${ROLES[moment]}`);
  const header = bundle.task.split(/\r?\n\s*\r?\n/, 1)[0] ?? "";
  const phase = /(?:^|^.*?\bIssue: [A-Z][A-Z0-9]*-\d+\. )Phase:[ \t]*([\w-]+)/m.exec(header)?.[1];
  let phaseAlias: string | undefined;
  switch (moment) {
    case "child-status":
      phaseAlias = rootPhase;
      break;
    case "notice":
      phaseAlias = bundle.world.phase ?? "retro";
      break;
    case "retro-closed":
    case "retro-merged":
      phaseAlias = "retro";
      break;
  }
  if (
    phase !== undefined &&
    phase !== moment &&
    phase !== phaseAlias &&
    !(moment === "retro-closed" && phase === "done")
  )
    throw new Error(`task.Phase: ${phase} contradicts world.moment ${moment}`);
  const stepRole = /\bStep \d+ of \d+: ([\w:-]+)\./.exec(header)?.[1];
  if (stepRole !== undefined && (stepRole === "acceptance:owner" ? "architect" : stepRole) !== role)
    throw new Error(`task.Step: ${stepRole} contradicts world.role ${role}`);
}

function capturedDispatch(bundle: StagedCase): z.infer<typeof CaseDispatch> {
  const { key } = bundle.issue;
  const projectKey = key.replace(/-\d+$/, "");
  const captured = bundle.dispatch.filter((read) => read.status === 200);
  const route = `/api/v1/issues/${key}`;
  if (!captured.some((read) => read.path === route))
    throw new Error(`dispatch: missing successful captured issue read ${route}`);
  const byPath = (route: string) => captured.find((read) => read.path === route);
  const projectRead = byPath(`/api/v1/projects/${projectKey}`);
  const projectName =
    projectRead === undefined
      ? projectKey
      : parse(z.object({ name: nonEmpty }), projectRead.body, projectRead.path).name;
  const issues = captured.flatMap((read) => {
    const issue = /^\/api\/v1\/issues\/([A-Z][A-Z0-9]*-[1-9]\d*)$/.exec(read.path)?.[1];
    if (issue === undefined || !issue.startsWith(`${projectKey}-`)) return [];
    const value = parse(ReadIssue, read.body, read.path);
    if (issue !== value.key) throw new Error(`${read.path}.key: expected ${issue}`);
    const artifactsRead = byPath(`${read.path}/artifacts`);
    const artifacts =
      artifactsRead === undefined ? [] : parse(Artifacts, artifactsRead.body, artifactsRead.path);
    const names: Readonly<Record<string, string>> = {
      spec: "spec.md",
      "verification-md": "verification.md",
      "plan-md": "plan.md",
      "spec.md": "spec.md",
      "verification.md": "verification.md",
      "plan.md": "plan.md",
      "legion-plan.md": "legion-plan.md",
      "legion-plan-md": "legion-plan.md",
    };
    const ids = new Map(artifacts.map((artifact) => [artifact.id, artifact.slug]));
    if (value.primary_artifact_id) ids.set(value.primary_artifact_id, "spec");
    if (value.verification_artifact_id) ids.set(value.verification_artifact_id, "verification-md");
    if (value.plan_artifact_id) ids.set(value.plan_artifact_id, "plan-md");
    const texts = new Map<string, { markdown: string; version: number }>();
    for (const doc of captured) {
      const [pathname = ""] = doc.path.split("?", 1);
      const [, owner, artifact, version] =
        /^\/api\/v1\/(?:(issues\/[A-Z][A-Z0-9]*-[1-9]\d*)\/)?artifacts\/([^/]+)\/(?:text|versions\/(\d+))$/.exec(
          pathname
        ) ?? [];
      if (artifact === undefined || (owner !== undefined && `/api/v1/${owner}` !== read.path))
        continue;
      const slug = owner === undefined ? ids.get(artifact) : artifact;
      const name = slug === undefined ? undefined : names[slug];
      if (name === undefined) continue;
      const number = version === undefined ? Infinity : Number(version);
      if ((texts.get(name)?.version ?? 0) >= number) continue;
      texts.set(name, { ...parse(Markdown, doc.body, doc.path), version: number });
    }
    if (issue === key && value.verification_artifact_id && !texts.has("verification.md"))
      throw new Error(`dispatch: missing captured Verification text of ${key}`);
    const handoffRead = byPath(`${read.path}/handoffs`);
    const handoffs =
      handoffRead === undefined
        ? []
        : (parse(HandoffList, handoffRead.body, handoffRead.path) ?? []).map(({ id, phase }) => {
            const path = `/api/v1/handoffs/${id}`;
            const own = byPath(path);
            if (own === undefined)
              throw new Error(`dispatch: missing captured handoff body ${path}`);
            const value = parse(HandoffRead, own.body, own.path);
            if (value.issue_key !== issue || value.phase !== phase)
              throw new Error(
                `${path}: issue_key or phase disagrees with the captured handoff list`
              );
            return { phase, body: value.body };
          });
    return [
      {
        key: issue,
        title: value.title,
        status: value.status,
        parent: value.parent ?? undefined,
        spec: texts.get("spec.md")?.markdown,
        documents: [...texts].flatMap(([name, text]) =>
          name === "spec.md" ? [] : [{ name, markdown: text.markdown }]
        ),
        handoffs,
      },
    ];
  });
  const comments: z.infer<typeof CaseDispatch>["comments"] = [];
  const seen = new Set<string>();
  for (const read of captured) {
    const issue = /^\/api\/v1\/issues\/([^/?]+)\/comments(?:\?|$)/.exec(read.path)?.[1];
    if (!issues.some((entry) => entry.key === issue)) continue;
    const page = parse(
      z.union([z.array(ReadComment), z.object({ comments: z.array(ReadComment) })]),
      read.body,
      read.path
    );
    for (const comment of Array.isArray(page) ? page : page.comments) {
      if (comment.id !== undefined && seen.has(comment.id)) continue;
      if (comment.id !== undefined) seen.add(comment.id);
      if (issue !== undefined) comments.push({ issue, body: comment.body });
    }
  }
  return CaseDispatch.parse({ project: { key: projectKey, name: projectName }, issues, comments });
}

async function materializeCaseHead(
  bundle: StagedCase,
  repository: string | undefined
): Promise<string> {
  if (repository === undefined) {
    if (bundle.patch !== undefined)
      throw new Error("a case with a patch needs its fetched Git repository");
    return bundle.commit;
  }
  const git = (...args: string[]) => {
    const result = Bun.spawnSync(["git", "-C", repository, ...args], {
      env: gitEnvironment,
      stdout: "pipe",
      stderr: "pipe",
    });
    if (result.exitCode !== 0)
      throw new Error(`git ${args[0]}: ${result.stderr.toString().trim()}`);
  };
  const branch = `refs/heads/${bundle.world.pull.head}`;
  git("check-ref-format", branch);
  let head = bundle.commit;
  if (bundle.patch !== undefined) {
    const temp = mkdtempSync(path.join(path.dirname(repository), "case-patch-"));
    const checkout = path.join(temp, "checkout");
    try {
      git("worktree", "add", "--quiet", "--detach", checkout, bundle.commit);
      try {
        head = await applyRebuildPatch(bundle.commit, bundle.patch, checkout);
        git("update-ref", branch, head);
      } finally {
        git("worktree", "remove", "--force", checkout);
      }
    } finally {
      rmSync(temp, { recursive: true, force: true });
    }
  } else git("update-ref", branch, head);
  return head;
}

function classificationFixture(bundle: StagedCase) {
  const { world } = caseIdentity(bundle.id);
  const { classification, pull } = bundle.world;
  if (classificationWorld(world) !== (classification !== undefined))
    throw new Error("world.classification must be present exactly for classification cases");
  if (classification === undefined) return undefined;
  const { acceptedCommit: from, reply } = classification;
  const { commit: to } = bundle;
  if (
    bundle.world.moment !== "merging" ||
    bundle.patch !== undefined ||
    from === to ||
    from === pull.baseCommit
  )
    throw new Error(
      "classification needs the unpatched merge commit and its earlier accepted commit"
    );
  if (
    reply.status === 200 &&
    (reply.body.from !== from ||
      reply.body.to !== to ||
      (reply.body.base !== pull.baseCommit && (reply.body.read || reply.body.base !== "")))
  )
    throw new Error("classification reply names a different commit range or base");
  if (world === FORWARD_CLASSIFICATION_WORLDS.W6) {
    if (
      !classificationCarries(reply) ||
      reply.status !== 200 ||
      !reply.body.conflict_merges?.includes(to)
    )
      throw new Error(
        "the affirmative classification needs a read that includes the resolved conflict"
      );
  } else if (!classificationRefused(reply)) {
    throw new Error("the unknown classification needs an unread or refused reply");
  }
  return ClassificationFixture.parse({
    range: { repository: bundle.issue.repository, base: pull.base, from, to },
    reply,
  });
}

function verifyClassificationGit(bundle: StagedCase, repository: string | undefined): void {
  const classification = bundle.world.classification;
  if (classification === undefined) return;
  if (repository === undefined) throw new Error("classification needs the fetched case repository");
  const git = (...args: string[]) =>
    Bun.spawnSync(["git", "-C", repository, ...args], {
      env: gitEnvironment,
      stdout: "pipe",
      stderr: "pipe",
    });
  const parents = git("show", "-s", "--format=%P", bundle.commit);
  const { baseCommit } = bundle.world.pull;
  const actual = parents.stdout.toString().trim().split(" ");
  if (
    parents.exitCode !== 0 ||
    actual.length !== 2 ||
    !actual.includes(baseCommit) ||
    !actual.includes(classification.acceptedCommit)
  )
    throw new Error(
      "the case head is not a two-parent merge of the accepted commit and recorded base"
    );
  const merged = git("merge-tree", "--write-tree", "--name-only", "--no-messages", ...actual);
  if (
    merged.exitCode !== 1 ||
    !merged.stdout.toString().split("\n").slice(1).includes(classification.conflictPath)
  )
    throw new Error(
      `remerging the recorded parents did not conflict in ${classification.conflictPath}`
    );
}

async function writeCaseWorld(
  bundle: StagedCase,
  dir: string,
  caseRepository?: string
): Promise<void> {
  const { world, source } = caseIdentity(bundle.id);
  try {
    const { role, moment, steps, pull, anchors, github, input, evidence } = bundle.world;
    requireCaseEvidence({ world, evidence });
    classificationFixture(bundle);
    verifyClassificationGit(bundle, caseRepository);
    const baseProblem = pullBaseProblem(world, bundle.issue.key, pull);
    if (baseProblem !== undefined) throw new Error(`world.pull: ${baseProblem}`);
    if (world === "word-test-broken" && anchors.length !== 1)
      throw new Error("world.anchors: word-test-broken takes only the word test path");
    if (world === "accept-unmet" && !anchors.some((anchor) => REQUIREMENT_ANCHOR.test(anchor)))
      throw new Error("world.anchors: accept-unmet needs a requirement id, such as R2");
    const rootPhase =
      world === "child-in-retro" ? "retro" : world === "child-in-merging" ? "merging" : undefined;
    checkTask(bundle, rootPhase);
    const dispatch = capturedDispatch(bundle);
    capturedSeedDocuments(dispatch);
    const { key, repository } = bundle.issue;
    const issue = dispatch.issues.find((issue) => issue.key === key);
    if (issue?.spec === undefined)
      throw new Error(`dispatch: missing captured spec text of ${key}`);
    const verification = issue.documents.find((doc) => doc.name === "verification.md")?.markdown;
    let rootIssue: string | undefined;
    if (world === "retro-closed") {
      if (issue.parent === undefined)
        throw new Error(`dispatch: /api/v1/issues/${key} names no parent for ${world}`);
      const ancestors = new Set([key]);
      let ancestor = issue;
      while (ancestor.parent !== undefined) {
        const parentKey = ancestor.parent;
        if (ancestors.has(parentKey))
          throw new Error(`dispatch: parent cycle at /api/v1/issues/${parentKey}`);
        const parent = dispatch.issues.find((candidate) => candidate.key === parentKey);
        if (parent === undefined)
          throw new Error(
            `dispatch: missing successful captured ancestor read /api/v1/issues/${parentKey}`
          );
        ancestors.add(parentKey);
        ancestor = parent;
      }
      rootIssue = ancestor.key;
    }
    const child =
      rootPhase === undefined
        ? undefined
        : dispatch.issues.find(
            (candidate) =>
              candidate.parent === key &&
              (input?.kind !== "comment" ||
                input.issue === undefined ||
                candidate.key === input.issue)
          );
    if (rootPhase !== undefined && child === undefined)
      throw new Error(`dispatch: missing captured child issue for ${world}`);
    if (
      (moment === "retro-closed" || moment === "retro-merged") &&
      !dispatch.issues.some(
        (candidate) => candidate.key === issue.parent && candidate.spec !== undefined
      )
    )
      throw new Error(`dispatch: missing captured parent issue and spec for ${moment}`);
    if (
      input?.kind === "comment" &&
      input.issue !== undefined &&
      !dispatch.issues.some((candidate) => candidate.key === input.issue)
    )
      throw new Error(`world.input.issue: missing captured issue ${input.issue}`);
    const resultsPath = `/api/v1/issues/${key}/results`;
    const captured = bundle.dispatch.find(
      ({ path, status }) =>
        status === 200 && (path === resultsPath || path.startsWith(`${resultsPath}?`))
    );
    if (captured === undefined)
      throw new Error(`dispatch: missing successful captured results read ${resultsPath}`);
    const { checks } = parse(ReadResults, captured.body, captured.path);
    if (verification === undefined && checks?.length)
      throw new Error(
        `dispatch: captured results of ${key} name checks without captured Verification text`
      );
    const passes = (checks ?? []).flatMap((check) =>
      manualPassAt(check, bundle.commit) ? [check.block_id] : []
    );
    const head = await materializeCaseHead(bundle, caseRepository);
    mkdirSync(dir, { mode: 0o700 });
    const write = (name: string, text: string) =>
      writeFileSync(path.join(dir, name), text, { mode: 0o600 });
    const json = (name: string, value: unknown) => write(name, `${JSON.stringify(value)}\n`);
    json("world.json", {
      daemon: "label",
      scenario: role === "architect" ? "forward-owner" : "forward-only",
      world,
      role,
      moment,
      phase: bundle.world.phase,
      issue: key,
      title: issue.title,
      steps,
      repository,
      pull: pull.number,
      passes,
      item: 1,
      evidence,
      classification:
        bundle.world.classification === undefined
          ? undefined
          : {
              acceptedCommit: bundle.world.classification.acceptedCommit,
              conflictPath: bundle.world.classification.conflictPath,
            },
      parent: dispatch.issues.some((candidate) => candidate.key === issue.parent)
        ? issue.parent
        : undefined,
      rootIssue,
      rootPhase,
      child: child === undefined ? undefined : { issue: child.key, title: child.title },
      mergeForward: world === "merge-defect" ? true : undefined,
      case: {
        id: bundle.id,
        source,
        commit: bundle.commit,
        headCommit: head,
        baseCommit: pull.baseCommit,
        baseBranch: pull.base,
        baseIssue: pull.baseIssue,
        baseNumber: pull.baseNumber,
        baseHead: pull.baseHead,
        baseSource: pull.baseSource,
        baseState: pull.baseState,
        headBranch: pull.head,
        capturedStatus: issue.status,
        capturedChildStatus: child?.status,
        input,
      },
    });
    write("spec.md", issue.spec);
    if (verification !== undefined) write("verification.md", verification);
    const login = appLogin(role);
    json("fixtures.json", {
      login,
      routes: [
        ...github,
        ...identityRoutes(login),
        { match: "^gh ", writes: true, status: 404, stderr: "gh: Not Found (HTTP 404)\n", exit: 1 },
      ],
    });
    json("anchors.json", anchors);
    json("dispatch.json", dispatch);
  } catch (error) {
    throw new Error(`${bundle.id}: ${error instanceof Error ? error.message : String(error)}`);
  }
}

async function writePathCheckWorld(head: string, dir: string): Promise<void> {
  const issue = { key: "PATHCHECK-1", repository: "cybermonklabs/legion" };
  const issuePath = `/api/v1/issues/${issue.key}`;
  const read = (route: string, body: unknown) => ({
    path: route,
    status: 200,
    contentType: "application/json",
    body: JSON.stringify(body),
  });
  await writeCaseWorld(
    StagedCase.parse({
      version: 1,
      id: "W1-1-path-check",
      issue,
      commit: head,
      at: new Date().toISOString(),
      task: "Phase: retro",
      dispatch: [
        read(issuePath, {
          key: issue.key,
          title: "Exercise the defect reporting path",
          status: "in_progress",
        }),
        read(`${issuePath}/artifacts/spec/text`, {
          markdown: "# Exercise the defect reporting path\n",
        }),
        read(`${issuePath}/results`, { checks: [] }),
      ],
      world: {
        role: "implementer",
        moment: "retro",
        steps: ["implementer"],
        pull: { number: 1, base: "main", baseCommit: head, head: `legion/${issue.key}` },
        anchors: ["path check"],
        github: [],
      },
    }),
    dir
  );
}

if (import.meta.main) {
  const [command, file, dir, repository, ...rest] = Bun.argv.slice(2);
  try {
    if (command === "source" && file !== undefined && dir === undefined) {
      const bundle = parse(StagedCase, readFileSync(file, "utf8"), file);
      console.log(
        JSON.stringify({
          repository: bundle.issue.repository,
          commit: bundle.commit,
          baseCommit: bundle.world.pull.baseCommit,
        })
      );
    } else if (command === "classification" && file !== undefined && dir === undefined) {
      const bundle = parse(StagedCase, readFileSync(file, "utf8"), file);
      const fixture = classificationFixture(bundle);
      if (fixture === undefined) throw new Error(`${file}: no classification response`);
      console.log(JSON.stringify(fixture));
    } else if (
      command === "build" &&
      file !== undefined &&
      dir !== undefined &&
      rest.length === 0
    ) {
      await writeCaseWorld(parse(StagedCase, readFileSync(file, "utf8"), file), dir, repository);
    } else if (
      command === "path-check" &&
      file !== undefined &&
      dir !== undefined &&
      repository === undefined
    ) {
      await writePathCheckWorld(file, dir);
    } else {
      console.error(
        "usage: case-world.ts source|classification <bundle.json> | build <bundle.json> <world dir> [case repo] | path-check <head> <world dir>"
      );
      process.exit(2);
    }
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(1);
  }
}
