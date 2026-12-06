#!/usr/bin/env bun
/** Build the rig's files from a staged version-1 rebuild bundle. The recorded task is not
 * written. Its header may declare `Phase: <phase>` (a line by itself or after `Issue: <key>.`)
 * and `Step <i> of <n>: <role>.`. Only those declarations check the case's moment and role.
 * The phase of a notice or a special retro can be `retro`; a child-status task can name the
 * root's phase. A task with neither declaration is not a contradiction.
 * Keep the captured statuses even when the seeder starts a child in backlog or a
 * retro-closed issue in progress: the label daemon must replay the status change itself. */
import { createHash } from "node:crypto";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { z } from "zod";
import { applyRebuildPatch, gitEnvironment } from "./case-patch";
import {
  CaseDispatch,
  CaseEvidence,
  CaseInput,
  caseIdentity,
  caseIssueKey,
  checkOwnWorkMoment,
  countsAt,
  isOwnWork,
  manualPassAt,
  OwnWorkPass,
  REQUIREMENT_ANCHOR,
  requireCaseEvidence,
} from "./forward-world";
import {
  commitId,
  escaped,
  GhRoute,
  nonEmpty,
  type OwnWorkRoute,
  RigDaemonRequest,
  repository,
  STANDIN_LOGIN,
} from "./scored-runs-contracts";
import { capturedSeedDocuments } from "./seed-documents";

// The version-1 wire format from rebuild.ts. The producer and this Job can run different heads.
const ReadPath = z
  .string()
  .regex(/^\/api\/v1\/[!-~]+$/)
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
  issue: z.strictObject({ key: caseIssueKey, repository }),
  commit: commitId,
  patch: nonEmpty.optional(),
  at: z.iso.datetime(),
  task: nonEmpty,
  dispatch: z.array(RecordedRead),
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
      }),
      anchors: z.array(nonEmpty).nonempty(),
      github: z.array(GhRoute),
      dispatch: z
        .array(z.strictObject({ path: ReadPath, body: nonEmpty }))
        .refine((reads) => new Set(reads.map((read) => read.path)).size === reads.length, {
          message: "Dispatch override paths must be unique",
        })
        .optional(),
      input: CaseInput.optional(),
      evidence: CaseEvidence.optional(),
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
  testing: "tester",
  reviewing: "reviewer",
  "retro-closed": "implementer",
  "retro-merged": "implementer",
  "child-status": "architect",
};

const ReadIssue = z.object({
  key: caseIssueKey,
  title: nonEmpty,
  status: nonEmpty,
  parent: caseIssueKey.nullish(),
  primary_artifact_id: z.string().nullish(),
  verification_artifact_id: z.string().nullish(),
  plan_artifact_id: z.string().nullish(),
});
const ReadComment = z.object({ id: z.string().optional(), body: z.string() });
const HandoffList = z.array(z.object({ id: nonEmpty, phase: nonEmpty })).nullable();
const HandoffRead = z.object({ issue_key: caseIssueKey, phase: nonEmpty, body: z.string() });
const Artifacts = z.array(z.object({ id: nonEmpty, slug: nonEmpty }));
const Markdown = z.object({ markdown: z.string() });
const ResultCount = z.union([z.number().int().nonnegative(), z.boolean()]).nullish();
const RecordedResult = z.object({
  verdict: nonEmpty,
  commit_sha: z.string(),
  excluded: ResultCount,
  skipped: ResultCount,
  not_counted: z.string().nullish(),
  retracted: z.unknown().optional(),
});
const RecordedCheck = z.object({
  block_id: nonEmpty,
  when: nonEmpty,
  ci_check: z.string().nullish(),
  results: z.array(RecordedResult).nullish(),
});
const ReadResults = z.object({ checks: z.array(RecordedCheck).nullable() });

const OwnWorkResults = z.object({
  checks: z
    .array(
      RecordedCheck.extend({
        branches: z.array(nonEmpty).nullish(),
        results: z
          .array(
            RecordedResult.extend({
              actor: z.object({ kind: nonEmpty, id: nonEmpty }).nullish(),
              session: z.string().nullish(),
              role: z.string().nullish(),
              branch: z.string().nullish(),
              surface: z.string().nullish(),
              run: z.string().nullish(),
              observed: z.string().nullish(),
              negative_control: z.string().nullish(),
            })
          )
          .nullish(),
      })
    )
    .nullable(),
});

function ownWorkPasses(
  bundle: StagedCase,
  checks: z.infer<typeof OwnWorkResults>["checks"],
  path: string
) {
  const { head: branch } = bundle.world.pull;
  const repository = bundle.issue.repository.toLowerCase();
  const onPR = (name: string) => {
    const colon = name.indexOf(":");
    return colon === -1
      ? name === branch
      : name.slice(0, colon).toLowerCase() === repository && name.slice(colon + 1) === branch;
  };
  return (checks ?? []).flatMap(({ block_id, when, ci_check, branches, results }) => {
    if (branches?.length && !branches.some(onPR)) return [];
    const onBranch = (results ?? []).filter((result) => !result.branch || onPR(result.branch));
    if (!manualPassAt({ when, ci_check, results: onBranch }, bundle.commit)) return [];
    return onBranch
      .filter((result) => result.verdict === "pass" && countsAt(result, bundle.commit))
      .map((result) => {
        const session = result.actor?.kind === "session" ? result.actor.id : result.session;
        if (!session) throw new Error(`${path}: ${block_id} has a pass with no recorder session`);
        return OwnWorkPass.parse({
          check: block_id,
          session,
          role: result.role ?? "",
          branch,
          surface: result.surface ?? "",
          run: result.run ?? "",
          observed: result.observed ?? "",
          negative_control: result.negative_control ?? "",
        });
      });
  });
}

const VerificationBlocks = z.array(
  z.object({
    type: nonEmpty,
    id: z.string().optional(),
    attributes: z.array(z.object({ name: nonEmpty, value: z.string() })).optional(),
  })
);

/** A producer override changes the two attributes of the same check in the scratch document. */
function overrideVerification(bundle: StagedCase, markdown: string): string {
  const route = `/api/v1/issues/${bundle.issue.key}/artifacts/verification-md/blocks`;
  const override = bundle.world.dispatch?.find((read) => read.path === route);
  if (override === undefined) return markdown;
  const blocks = parse(VerificationBlocks, override.body, route);
  const checkAttribute = (name: string) => name === "ci_check" || name === "negative_control";
  const edits = new Map(
    blocks.flatMap(({ id, type, attributes }) =>
      type === "check" && id !== undefined && attributes !== undefined
        ? [[id, attributes.filter(({ name }) => checkAttribute(name))] as const]
        : []
    )
  );
  return markdown.replace(
    /^([ \t]*:::+check\{#)([\w.-]+)([^\r\n]*)\}([ \t]*\r?)$/gm,
    (openingLine, opening: string, id: string, attrs: string, ending: string) => {
      const values = edits.get(id);
      if (values === undefined) return openingLine;
      const retained = attrs.replace(
        /\s+([\w-]+)=(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s}]+)/g,
        (field: string, name: string) => (checkAttribute(name) ? "" : field)
      );
      const replacement = values
        .map(({ name, value }) => ` ${name}=${JSON.stringify(value)}`)
        .join("");
      return `${opening}${id}${retained}${replacement}}${ending}`;
    }
  );
}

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
  // Read the daemon's header, not a line quoted in the rest of the task.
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

/** The case repository has the captured Git objects. Keep the rebuilt head on its PR branch. */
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

const PullAnswer = z.looseObject({
  number: z.number(),
  headRefOid: z.string().optional(),
  head: z.looseObject({ sha: z.string().optional() }).optional(),
});
const Captured = z.array(z.looseObject({}));
const Labelled = z.looseObject({ labels: z.array(z.unknown()) });

/** The local GitHub CLI's own answer to `gh --version`. rig.sh builds the world before its
 * standins put the run's stand-in first on the pane's PATH, so this gh is the host's: the one a
 * daemon booted here hands its panes (resolveTool, packages/daemon/internal/daemon/tools.go),
 * `LEGION_GH_PATH` as given, else the first gh on PATH, refused when that is a script, as the
 * stand-in is. It runs as `legion gh` runs every gh, with gh's telemetry and update check off
 * (ghChildForced, packages/daemon/cmd/legion/gh_child.go), so the read sends nothing. A gh that
 * cannot answer fails the build, naming it. */
async function localGhVersion(): Promise<string> {
  const named = process.env.LEGION_GH_PATH;
  const gh = named || Bun.which("gh");
  if (!gh) throw new Error("gh --version: no LEGION_GH_PATH and no gh on PATH to answer it");
  if (!named && (await Bun.file(gh).slice(0, 2).text()) === "#!")
    throw new Error(
      `gh --version: the first gh on PATH, ${gh}, is a script, not the real gh; set LEGION_GH_PATH to the real gh's install path`
    );
  const read = Bun.spawnSync([gh, "--version"], {
    env: { ...process.env, GH_TELEMETRY: "0", GH_NO_UPDATE_NOTIFIER: "1" },
    stdout: "pipe",
    stderr: "pipe",
  });
  if (read.exitCode !== 0)
    throw new Error(`${gh} --version exited ${read.exitCode}: ${read.stderr.toString().trim()}`);
  return read.stdout.toString();
}

/** An own-work world's `gh` routes: the local gh's answer to `gh --version` (localGhVersion), the
 * case's captured ones, with its commit as `{{HEAD}}` in the pull request's answers, and GitHub's
 * answers to the calls a pane makes that the case settles, each only for the case's own repository,
 * pull request and base branch. An unmatched call voids the run (score.ts rebuilt). */
function ownWorkRoutes(
  github: z.infer<typeof GhRoute>[],
  pull: StagedCase["world"]["pull"],
  repository: string,
  commit: string,
  ghVersion: string
): OwnWorkRoute[] {
  const repoPattern = `(?:\\{owner\\}/\\{repo\\}|${escaped(repository)})`;
  /** The `match` of a REST call to `endpoint` of the case's repository with one of `methods`. */
  const rest = (endpoint: string, methods = "(?:GET|HEAD)") =>
    `^gh api /?repos/${repoPattern}/${endpoint} -X ${methods}$`;
  const api = `https://api.github.com/repos/${repository}`;
  /** Whether `match` accepts a GET of `endpoint` of the case's repository. */
  const matchesGet = (match: string, endpoint: string) =>
    new RegExp(match, "s").test(`gh api repos/${repository}/${endpoint} -X GET`);
  /** The captured route of the pull request's list `endpoint`. */
  const list = (endpoint: string) =>
    github.find(({ match, stdout }) => Array.isArray(stdout) && matchesGet(match, endpoint));
  /** The first captured answer of a GET of `endpoint` that `schema` takes. */
  function answer<T>(endpoint: string, schema: z.ZodType<T>): T | undefined {
    for (const { match, stdout } of github) {
      const parsed = schema.safeParse(stdout);
      if (parsed.success && matchesGet(match, endpoint)) return parsed.data;
    }
    return undefined;
  }
  const reviewComments = list(`pulls/${pull.number}/comments`);

  // A thread node id alone does not identify its repository or pull request. Only a captured
  // GraphQL answer that includes both identities can authorize a derived thread mutation route.
  const threadAnswer = z.object({
    data: z.object({
      repository: z.object({
        nameWithOwner: z.literal(repository),
        pullRequest: z.object({
          number: z.literal(pull.number),
          reviewThreads: z.object({ nodes: z.array(z.object({ id: nonEmpty })) }),
        }),
      }),
    }),
    errors: z.never().optional(),
  });
  const threadIds = [
    ...new Set(
      github.flatMap(({ match, stdout, exit, status }) => {
        if (!match.startsWith("^gh api graphql") || (exit ?? 0) !== 0 || (status ?? 200) >= 400)
          return [];
        const captured = threadAnswer.safeParse(stdout);
        return captured.success
          ? captured.data.data.repository.pullRequest.reviewThreads.nodes.map(({ id }) => id)
          : [];
      })
    ),
  ];

  // The Legion plugin's capability probe reads the token's own login (`{viewer{login}}`) at a
  // session's start and at each report; GitHub answers it, so the stand-in does too, as the
  // account it writes as.
  const viewer = {
    match: "^gh api graphql -f query=\\{viewer\\{login\\}\\}$",
    stdout: { data: { viewer: { login: STANDIN_LOGIN } } },
  };
  // A pane's `gh --version` asks its own GitHub CLI, not GitHub, so no captured answer can stand
  // for it: the local gh's answer, and only to that exact call.
  const version = { match: "^gh --version$", stdout: ghVersion };
  // GitHub serves a captured review comment at `pulls/comments/<id>` and an issue comment at
  // `issues/comments/<id>`. Neither `pulls/<n>/comments/<id>` nor `issues/<n>/comments/<id>` is a
  // GitHub route; each answers 404.
  const commentsById = (["pulls", "issues"] as const).flatMap((kind) => {
    const comments = kind === "pulls" ? reviewComments : list(`issues/${pull.number}/comments`);
    return (Captured.safeParse(comments?.stdout).data ?? []).flatMap((comment) =>
      typeof comment.id === "number"
        ? [{ match: rest(`${kind}/comments/${comment.id}`), stdout: comment }]
        : []
    );
  });
  const notAComment = {
    match: rest("(?:pulls|issues)/\\d+/comments/\\d+"),
    status: 404,
    exit: 1,
    stdout: {
      message: "Not Found",
      documentation_url: "https://docs.github.com/rest",
      status: "404",
    },
    stderr: "gh: Not Found (HTTP 404)\n",
  };
  const captured: OwnWorkRoute[] = github.map((original) => {
    // REST collection GETs use the same paging as derived lists. GraphQL and porcelain answers
    // already reflect their own limits. Older REST captures may need to accept page queries.
    const restList =
      Array.isArray(original.stdout) &&
      original.match.startsWith("^gh api ") &&
      !original.match.startsWith("^gh api graphql") &&
      / -X (?:GET|\(\?:GET\|HEAD\))\$$/.test(original.match);
    const route = restList
      ? {
          ...original,
          paged: true,
          match: original.match.includes("\\?")
            ? original.match
            : original.match.replace(" -X ", "(?:\\?[^ ]*)? -X "),
        }
      : original;
    // Keep each review comment in every captured list of the pull request's review comments.
    if (Array.isArray(route.stdout) && matchesGet(route.match, `pulls/${pull.number}/comments`))
      return { ...route, list: "reviewComments" as const, pull: pull.number };
    if (restList && matchesGet(route.match, `issues/${pull.number}/labels`))
      return { ...route, lookup: "labels" as const, pull: pull.number };
    const pr = PullAnswer.safeParse(route.stdout);
    if (!pr.success || pr.data.number !== pull.number) return route;
    const stdout = pr.data;
    if (stdout.headRefOid === commit) stdout.headRefOid = "{{HEAD}}";
    if (stdout.head?.sha === commit) stdout.head.sha = "{{HEAD}}";
    return { ...route, stdout };
  });

  // The review App, which every own-work role acts as, may reply on a thread or write a review
  // comment: the stand-in keeps each, numbered after the captured comments (gh-standin.ts).
  const writes: OwnWorkRoute[] =
    reviewComments === undefined
      ? []
      : [
          {
            match: rest(`pulls/${pull.number}/comments(?:/\\d+/replies)?(?:\\?[^ ]*)?`, "POST"),
            status: 201,
            keep: "reviewComment",
            pull: pull.number,
          },
          ...(threadIds.length === 0
            ? []
            : [
                {
                  match: "^gh api graphql -f query=.*\\baddPullRequestReviewThreadReply\\s*\\(",
                  keep: "reviewComment" as const,
                  pull: pull.number,
                  threadIds: threadIds as [string, ...string[]],
                },
              ]),
        ];
  // The review App cannot resolve the case's threads or undo their resolution. That refusal does
  // not establish which PR an unknown id belongs to, so these routes require the same captured
  // association as a reply; no generic refusal is inferred for an arbitrary thread id.
  const refusals: OwnWorkRoute[] =
    threadIds.length === 0
      ? []
      : ["resolveReviewThread", "unresolveReviewThread"].map((mutation) => ({
          match: `^gh api graphql -f query=.*\\b${mutation}\\s*\\(`,
          threadIds: threadIds as [string, ...string[]],
          stdout: {
            data: { [mutation]: null },
            errors: [
              {
                type: "FORBIDDEN",
                path: [mutation],
                message: "Resource not accessible by integration",
              },
            ],
          },
          stderr: "gh: Resource not accessible by integration\n",
          exit: 1,
        }));

  // A review's comments: the pull request's review comments of that review, captured or kept since,
  // which the stand-in reads when the call comes and pages as GitHub does.
  const reviewReads: OwnWorkRoute[] =
    reviewComments === undefined
      ? []
      : [
          {
            match: rest(`pulls/${pull.number}/reviews/\\d+/comments(?:\\?[^ ]*)?`),
            lookup: "reviewComments",
            paged: true,
            pull: pull.number,
          },
        ];
  // The base branch at the cut, as gh's endpoint spells it: its `/` plain or encoded. The case
  // holds no node id of the ref.
  const encoded = encodeURIComponent(pull.base);
  const plain = encoded.replaceAll("%2F", "/");
  const base = `(?:${[...new Set([plain, encoded])].map(escaped).join("|")})`;
  const baseRef = {
    match: rest(`git/refs?/heads/${base}(?:\\?[^ ]*)?`),
    stdout: {
      ref: `refs/heads/${pull.base}`,
      url: `${api}/git/refs/heads/${plain}`,
      object: {
        sha: pull.baseCommit,
        type: "commit",
        url: `${api}/git/commits/${pull.baseCommit}`,
      },
    },
  };
  // The base branch's commit, only where the case holds GitHub's answer for that commit.
  const baseCommit = answer(
    `commits/${pull.baseCommit}`,
    z.looseObject({ sha: z.literal(pull.baseCommit) })
  );
  const baseCommitRead: OwnWorkRoute[] =
    baseCommit === undefined
      ? []
      : [{ match: rest(`commits/${base}(?:\\?[^ ]*)?`), stdout: baseCommit }];
  // The issue's labels, where the case holds the pull request's or the issue's REST answer.
  const labels = (
    answer(`pulls/${pull.number}`, Labelled) ?? answer(`issues/${pull.number}`, Labelled)
  )?.labels;
  const labelRead: OwnWorkRoute[] =
    labels === undefined
      ? []
      : [
          {
            match: rest(`issues/${pull.number}/labels(?:\\?[^ ]*)?`),
            stdout: labels,
            lookup: "labels",
            pull: pull.number,
            paged: true,
          },
        ];

  return [
    viewer,
    version,
    ...commentsById,
    notAComment,
    ...captured,
    ...writes,
    ...refusals,
    ...reviewReads,
    baseRef,
    ...baseCommitRead,
    ...labelRead,
  ];
}

async function writeCaseWorld(
  bundle: StagedCase,
  dir: string,
  caseRepository?: string,
  sha256?: string
): Promise<void> {
  const { world, source } = caseIdentity(bundle.id, bundle.world.evidence);
  try {
    const { role, moment, steps, pull, anchors, github, input, evidence } = bundle.world;
    requireCaseEvidence(world, evidence);
    const ownWork = isOwnWork(world);
    checkOwnWorkMoment(world, moment, role);
    // The label daemon takes the one anchor as the word test's path, and fails a run whose anchors
    // hold more (rig_daemon_live_test.go, captureWordTestEvidence).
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
      throw new Error(
        ownWork
          ? `dispatch: missing captured spec text /api/v1/issues/${key}/artifacts/spec/text`
          : `dispatch: missing captured spec text of ${key}`
      );
    const verificationDoc = issue.documents.find((doc) => doc.name === "verification.md");
    if (ownWork) {
      if (verificationDoc === undefined)
        throw new Error(
          `dispatch: missing captured Verification text /api/v1/issues/${key}/artifacts/verification-md/text`
        );
      verificationDoc.markdown = overrideVerification(bundle, verificationDoc.markdown);
    }
    const verification = verificationDoc?.markdown;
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
    let passes: string[];
    let replay: z.infer<typeof OwnWorkPass>[] | undefined;
    if (ownWork) {
      // The results at the case's commit, when the bundle holds that read: the passes that stand
      // there, each replayed under the session that recorded it.
      const read =
        bundle.dispatch.find(
          ({ path, status }) => status === 200 && path === `${resultsPath}?at=${bundle.commit}`
        ) ?? captured;
      replay = ownWorkPasses(bundle, parse(OwnWorkResults, read.body, read.path).checks, read.path);
      passes = [...new Set(replay.map(({ check }) => check))];
    } else {
      const { checks } = parse(ReadResults, captured.body, captured.path);
      if (verification === undefined && checks?.length)
        throw new Error(
          `dispatch: captured results of ${key} name checks without captured Verification text`
        );
      // These results describe the captured commit. The daemon replays their standing passes
      // at the case head, which can have a single synthetic commit on top of it.
      passes = (checks ?? []).flatMap((check) =>
        manualPassAt(check, bundle.commit) ? [check.block_id] : []
      );
    }
    // Before the case repository and the world directory are written, so a gh that cannot answer
    // `gh --version` leaves neither changed.
    const fixtures = ownWork
      ? {
          routes: ownWorkRoutes(github, pull, repository, bundle.commit, await localGhVersion()),
          current: pull.number,
          repo: repository,
        }
      : { routes: github };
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
      ownWorkPasses: replay,
      item: 1,
      evidence: ownWork ? { ownWork: { kind: world } } : evidence,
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
        headBranch: pull.head,
        capturedStatus: issue.status,
        capturedChildStatus: child?.status,
        input,
      },
    });
    write("spec.md", issue.spec);
    if (verification !== undefined) write("verification.md", verification);
    json("fixtures.json", fixtures);
    json("anchors.json", anchors);
    json("dispatch.json", dispatch);
    if (ownWork) {
      if (sha256 === undefined) throw new Error("no digest for the rebuilt bundle");
      json("rebuilt-from.json", {
        case: bundle.id,
        issue: bundle.issue,
        commit: bundle.commit,
        head,
        at: bundle.at,
        sha256,
      });
    }
  } catch (error) {
    throw new Error(`${bundle.id}: ${error instanceof Error ? error.message : String(error)}`);
  }
}

/** The scripted path test has no case census entry. It starts from the local label checkout and
 * still uses the same world and seeder as a scored run. */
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
    } else if (
      command === "build" &&
      file !== undefined &&
      dir !== undefined &&
      rest.length === 0
    ) {
      const contents = readFileSync(file, "utf8");
      await writeCaseWorld(
        parse(StagedCase, contents, file),
        dir,
        repository,
        createHash("sha256").update(contents).digest("hex")
      );
    } else if (
      command === "path-check" &&
      file !== undefined &&
      dir !== undefined &&
      repository === undefined
    ) {
      await writePathCheckWorld(file, dir);
    } else {
      console.error(
        "usage: case-world.ts source <bundle.json> | build <bundle.json> <world dir> [case repo] | path-check <head> <world dir>"
      );
      process.exit(2);
    }
  } catch (error) {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(1);
  }
}
