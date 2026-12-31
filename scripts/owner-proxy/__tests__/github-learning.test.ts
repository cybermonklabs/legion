import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const repo = "sjawhar/legion-smoke";
const firstLine = "Check both replicas before switching traffic.";
const secondLine = "Verify each replica before moving live traffic.";

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-github.ts",
  import.meta.url
).pathname;
const planModule = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-plan.ts",
  import.meta.url
).pathname;
const apiModule = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-github-api.ts",
  import.meta.url
).pathname;
const base =
  "# Architecture\n\n## Design principles\n\n- Keep deployments reversible.\n\n## Components\n\nThe runner applies the plan.\n";
const initial = { branches: {}, pulls: [], reviewers: {}, writes: 0, base };
const first = "dispatch://SMOKE-297/comment/f581f933-7ae9-4515-99d7-bbe7d90edae9";
const second = "dispatch://SMOKE-297/comment/b117bd3f-1981-4fb9-b2be-218c54932ad9";

const fakeGh = `
import assert from 'node:assert/strict';
const spawn = Bun.spawn;
Bun.spawn = (options, settings) => {
if (Array.isArray(options)) {
  assert.equal(options[0], 'flock');
  const ledgerAppend = options.some((value) => value.endsWith('/lib/ledger-file.ts'));
  const [lock, shell, flag, script] = options.slice(-4);
  const locationLock = lock?.endsWith('/owner-proxy.yaml.ledger-location.lock') &&
    shell === 'sh' && flag === '-c' && script === ${JSON.stringify("printf 'locked\\n' && exec cat >/dev/null")};
  assert.ok(ledgerAppend || locationLock, 'unexpected flock subprocess');
  return spawn(options, settings);
}
if (options.cmd[0] === 'flock') {
  const child = options.cmd.indexOf(process.execPath);
  return spawn({
    ...options,
    cmd: options.cmd.toSpliced(child + 1, 0, '--preload', process.env.LEARNING_PRELOAD),
  });
}
if (!['gh', 'gh-app-token', 'omp', 'dispatch'].includes(options.cmd[0]))
  throw new Error('Unexpected local command ' + options.cmd[0]);
const args = options.cmd.slice(1);
const run = async () => {
const state = await Bun.file(process.env.LEARNING_FIXTURE).json();
if (options.cmd[0] === 'dispatch') {
  const path = args[args.indexOf('--path') + 1];
  if (path === '/api/v1/issues/SMOKE-297') {
    if (state.issueUnreadable) return { code: 1, body: '{"error":"unreadable fixture issue"}' };
    return { code: 0, body: JSON.stringify({ key: 'SMOKE-297', resolved_repo: 'example/override' }) };
  }
  assert.equal(path, '/api/v1/projects');
  return { code: 0, body: JSON.stringify([{ key: 'SMOKE', default_repo: '${repo}' }]) };
}
if (options.cmd[0] === 'omp') {
  const [prompt, json] = (await options.stdin.text()).split('\\n');
  const input = JSON.parse(json);
  if (prompt.startsWith('Verify the proposed principle'))
    return { code: 0, body: JSON.stringify({ span: input.span, supported: true }) };
  const later = input.item.endsWith('/25');
  const answer = prompt.startsWith('Choose the ARCHITECTURE.md')
    ? { path: later && !state.keepPath ? 'runner/ARCHITECTURE.md' : 'ARCHITECTURE.md' }
    : later ? { line: ${JSON.stringify(secondLine)}, replaces: state.replaceId }
      : { line: ${JSON.stringify(firstLine)} };
  return { code: 0, body: JSON.stringify(answer) };
}
if (options.cmd[0] === 'gh-app-token') {
  assert.deepEqual(args.map((part) => part.toLowerCase()), ['agent', '--owner', 'sjawhar', '--repo', 'legion-smoke']);
  assert.equal(options.env.GH_TOKEN, undefined);
  return state.denyApp ? { code: 77, body: '' } : { code: 0, body: 'ghs_fixture_agent' };
}
const route = new URL(args.at(-1), 'https://api.github.example/');
const path = decodeURIComponent(route.pathname).replace(/^\\/repos\\/[^/]+\\/[^/]+/, (value) => value.toLowerCase());
const method = args[args.indexOf('--method') + 1];
if (method !== 'GET' && options.env.GH_TOKEN === 'ghs_fixture_agent')
  state.appWrites = (state.appWrites ?? 0) + 1;
const data = args.includes('--input') ? JSON.parse(await options.stdin.text()) : null;
const root = '/repos/${repo}';
const branchRef = 'refs/heads/';
const head = route.searchParams.get('head')?.split(':')[1];
const filePath = path.slice((root + '/contents/').length);
const ref = route.searchParams.get('ref');
const pull = state.pulls.find((entry) => path === root + '/pulls/' + entry.number ||
  path.startsWith(root + '/pulls/' + entry.number + '/') ||
  path === root + '/issues/' + entry.number + '/timeline');
const ledger = process.env.LEARNING_LEDGER;
if (ledger && state.closeAfterTarget && state.pulls[0]?.state === 'open') {
  const markdown = await Bun.file(ledger).text();
  if ([...markdown.matchAll(/^\`{3}json\\n([^\\n]+)\\n\`{3}$/gm)].some(([, json]) => {
    const row = JSON.parse(json);
    return row.type === 'principle_target' && row.principle_id !== state.replaceId;
  })) state.pulls[0].state = 'closed';
}
let result;
if (path === root && method === 'GET') result = { default_branch: 'main' };
else if (path === root + '/git/trees/main' && method === 'GET') result = {
  truncated: false,
  tree: (state.missingArchitecture ? [] : ['ARCHITECTURE.md', 'runner/ARCHITECTURE.md'])
    .map((path) => ({ path, type: 'blob', mode: '100644' })),
};
else if (path === root + '/pulls' && method === 'GET') {
  assert.ok(head);
  result = state.pulls.filter((entry) => entry.head.ref === head);
} else if (path === root + '/git/ref/heads/main' && method === 'GET') result = { object: { sha: 'main' } };
else if (path.startsWith(root + '/git/ref/heads/') && method === 'GET') {
  const ref = path.slice((root + '/git/ref/heads/').length);
  if (state.branches[ref]) result = { ref: branchRef + ref, object: { sha: state.branches[ref].sha } };
} else if (path === root + '/git/refs' && method === 'POST' && data.sha === 'main') {
  const ref = data.ref.slice(branchRef.length);
  if (!state.branches[ref]) result = state.branches[ref] = { sha: 'main', files: {} };
} else if (path.startsWith(root + '/contents/') && ['ARCHITECTURE.md', 'runner/ARCHITECTURE.md'].includes(filePath)) {
  if (method === 'GET') {
    const snapshot = state.branches[ref] ?? state.snapshots?.[ref];
    if (snapshot || ref === 'main') {
      const file = snapshot?.files[filePath];
      if (file || !state.missingArchitecture)
        result = { encoding: 'base64', content: Buffer.from(file?.text ?? state.base).toString('base64'), sha: file?.sha ?? 'base' };
    }
  } else if (method === 'PUT') {
    const branch = state.branches[data.branch];
    if (branch && data.sha === (branch.files[filePath]?.sha ?? (state.missingArchitecture ? undefined : 'base'))) {
      const sha = 'commit-' + ++state.writes;
      branch.sha = sha;
      branch.files[filePath] = { text: Buffer.from(data.content, 'base64').toString('utf8'), sha };
      (state.snapshots ??= {})[sha] = branch;
      const reviewed = state.pulls.find((entry) => entry.head.ref === data.branch && entry.state === 'open');
      if (reviewed) {
        reviewed.head.sha = sha;
        if (state.closeAfterWrite) reviewed.state = 'closed';
      }
      result = {};
    }
  }
} else if (path === root + '/pulls' && method === 'POST' && data.base === 'main' &&
  state.branches[data.head] && !state.pulls.some((entry) => entry.head.ref === data.head)) {
  result = { number: 8 + state.pulls.length, body: data.body, state: 'open', user: { login: 'integration[bot]' },
    head: { ref: data.head, sha: state.branches[data.head].sha, repo: { full_name: '${repo}' } } };
  state.pulls.push(result);
} else if (pull && path.endsWith('/requested_reviewers')) {
  if (state.unreadableReviewers) return { code: 1, body: 'HTTP/2.0 503 Service Unavailable\\n\\n{}' };
  const reviewers = (state.reviewers[pull.number] ??= []);
  if (method === 'POST') reviewers.push(...data.reviewers);
  result = { users: reviewers.map((login) => ({ login })) };
} else if (pull && path.endsWith('/reviews') && method === 'GET') result = state.reviews ?? [];
else if (pull && path.endsWith('/timeline') && method === 'GET') {
  result = [{ event: 'closed', actor: { login: state.closer ?? 'test-owner' } }];
} else if (pull && method === 'GET') result = pull;
await Bun.write(process.env.LEARNING_FIXTURE, JSON.stringify(state));
if (!result) return { code: 1, body: 'HTTP/2.0 404 Not Found\\n\\n{}' };
return { code: 0, body: 'HTTP/2.0 200 OK\\n\\n' + JSON.stringify(result) };
};
const response = run();
return {
  stdout: new ReadableStream({
    async start(controller) {
      controller.enqueue(new TextEncoder().encode((await response).body));
      controller.close();
    },
  }),
  stderr: new Response('').body,
  exited: response.then((value) => value.code),
};
};
`;

test("a Dispatch issue's resolved repository takes precedence over its project default", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learning-repo-"));
  try {
    const fixture = join(dir, "github.json");
    await writeFile(fixture, JSON.stringify(initial));
    const child = Bun.spawn(
      [
        process.execPath,
        "-e",
        `import { learningDestination } from ${JSON.stringify(planModule)};
        ${fakeGh}
        const destination = (item) => learningDestination({}, { item, project: "SMOKE" });
        const issue = "dispatch://SMOKE-297/ask/139736cc-b6cf-47b5-91b1-45792f5318fa";
        const artifact = "dispatch://SMOKE/artifact/policy-md/ask/139736cc-b6cf-47b5-91b1-45792f5318fa";
        const resolved = await destination(issue);
        const fallback = await destination(artifact);
        const fixture = process.env.LEARNING_FIXTURE;
        const state = await Bun.file(fixture).json();
        await Bun.write(fixture, JSON.stringify({ ...state, issueUnreadable: true }));
        let refused;
        try { await destination(issue); } catch (error) { refused = String(error); }
        console.log(JSON.stringify({ resolved, fallback, refused }));`,
      ],
      { env: { ...process.env, LEARNING_FIXTURE: fixture }, stdout: "pipe", stderr: "pipe" }
    );
    const [exit, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    expect(exit, stderr).toBe(0);
    expect(JSON.parse(stdout)).toMatchObject({
      resolved: { kind: "github", repo: "example/override", path: "ARCHITECTURE.md" },
      fallback: { kind: "github", repo, path: "ARCHITECTURE.md" },
      refused: expect.stringContaining("SMOKE-297"),
    });
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 5_000);

async function verifyLearningPull(missingArchitecture: boolean) {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-github-learning-"));
  try {
    const fixture = join(dir, "github.json");
    await writeFile(fixture, JSON.stringify({ ...initial, missingArchitecture }));
    const env = {
      ...process.env,
      LEARNING_FIXTURE: fixture,
      GH_TOKEN: "fixture-owner-token",
      DISPATCH_PUBLIC_URL: "https://decisions.example.test",
    };
    const run = async (code: string) => {
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `import { publishGitHub, checkGitHub } from ${JSON.stringify(modulePath)};
          import { chooseArchitecture } from ${JSON.stringify(planModule)};
          import { architecturePaths } from ${JSON.stringify(apiModule)};
          ${fakeGh}\n${code}`,
        ],
        { env, stdout: "pipe", stderr: "pipe" }
      );
      const [exit, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (exit !== 0) throw new Error(stderr || stdout);
      return JSON.parse(stdout);
    };
    const destination = { kind: "github", repo, path: "ARCHITECTURE.md" };
    const lesson = {
      id: "01KDX2C4000000000000000000",
      project: "EX",
      issue: "SMOKE-297",
      owner: { email: "owner@example.test", github: "test-owner" },
      line: firstLine,
      answerLinks: [first],
    };
    const result = await run(`
      const destination = ${JSON.stringify(destination)};
      const paths = await architecturePaths(destination.repo);
      destination.path = await chooseArchitecture({ model: "fixture/model" }, { item: "fixture/23" }, ${JSON.stringify(firstLine)}, paths);
      const lesson = ${JSON.stringify(lesson)};
      const publish = (value) => publishGitHub(destination, value, async () => {});
      const path = process.env.LEARNING_FIXTURE;
      const initial = await Bun.file(path).json();
      await Bun.write(path, JSON.stringify({ ...initial, denyApp: true }));
      let denied;
      try { await publish(lesson); } catch (error) { denied = String(error); }
      const afterDenied = await Bun.file(path).json();
      await Bun.write(path, JSON.stringify(initial));
      const firstReceipt = await publish(lesson);
      const repeated = { ...lesson, answerLinks: ${JSON.stringify([first, second])}, previousLine: firstReceipt.publishedLine };
      const repeatedReceipt = await publish(repeated);
      await publish(repeated);
      const deniedPublication = { denied, branches: afterDenied.branches, pulls: afterDenied.pulls, writes: afterDenied.writes };
      const state = await Bun.file(path).json();
      const readReview = () => checkGitHub(repeatedReceipt, lesson.owner);
      state.reviews = [{ user: { login: lesson.owner.github }, state: "CHANGES_REQUESTED" }];
      await Bun.write(path, JSON.stringify(state));
      const openReview = await readReview();
      state.reviews = [];
      state.pulls[0].state = "closed";
      state.closer = "different-reviewer";
      await Bun.write(path, JSON.stringify(state));
      const unrelatedClosure = (await readReview()).state;
      state.closer = lesson.owner.github;
      await Bun.write(path, JSON.stringify(state));
      const ownerClosure = (await readReview()).state;
      await publish(repeated);
      const final = await Bun.file(path).json();
      console.log(JSON.stringify({ firstReceipt, repeatedReceipt, state, openReview, unrelatedClosure, ownerClosure, deniedPublication, writesAfterClosure: final.writes }));
    `);
    expect(result.repeatedReceipt.link).toBe(result.firstReceipt.link);
    expect(result.deniedPublication).toEqual({
      denied: expect.stringContaining("GitHub agent identity"),
      branches: {},
      pulls: [],
      writes: 0,
    });
    const state = result.state;
    const text = state.branches[state.pulls[0].head.ref].files["ARCHITECTURE.md"].text;
    const original = missingArchitecture ? "# Architecture\n\n## Design principles\n" : base;
    const learned = text.split("\n").filter((line: string) => !original.split("\n").includes(line));
    expect(learned).toHaveLength(1);
    expect(learned[0]).toContain(
      "https://decisions.example.test/issues/SMOKE-297/comments/f581f933-7ae9-4515-99d7-bbe7d90edae9"
    );
    expect(learned[0]).toContain(
      "https://decisions.example.test/issues/SMOKE-297/comments/b117bd3f-1981-4fb9-b2be-218c54932ad9"
    );
    expect(text.replace(`${learned[0]}\n`, "")).toBe(original);
    expect(state.reviewers).toEqual({ 8: [lesson.owner.github] });
    expect(state.writes).toBe(2);
    expect(state.appWrites).toBe(5);
    expect(result.openReview).toEqual({ state: "active", open: true });
    expect(result.unrelatedClosure).toBe("active");
    expect(result.ownerClosure).toBe("retired");
    expect(result.writesAfterClosure).toBe(2);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test.each([false, true])(
  "repeated teaching updates one reviewed pull request (no architecture file: %s)",
  verifyLearningPull,
  20_000
);

test.each([
  "open paraphrase",
  "open replacement",
  "open cross-kind replacement without first receipt",
  "open cross-kind replacement after a repository case change",
  "open across components",
  "open with an earlier owner review",
  "open without first receipt",
  "closed before target",
  "closed without first receipt",
  "closed without first receipt, replayed first",
  "closed after target",
  "closed after write",
])(
  "learn publishes two owner corrections with %s",
  async (scenario) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learn-github-"));
    try {
      const fixture = join(dir, "github.json");
      const path = join(dir, "record.md");
      const preload = join(dir, "github-preload.ts");
      const config = join(dir, "owner-proxy.yaml");
      const replayedFirst = scenario === "closed without first receipt, replayed first";
      const closedWithoutReceipt = scenario === "closed without first receipt" || replayedFirst;
      const caseChanged = scenario === "open cross-kind replacement after a repository case change";
      const interruptedCrossKind = scenario === "open cross-kind replacement without first receipt";
      const crossKind = caseChanged || interruptedCrossKind;
      const noFirstReceipt =
        scenario === "open without first receipt" || interruptedCrossKind || closedWithoutReceipt;
      const closedBeforeWrite =
        scenario === "closed before target" ||
        scenario === "closed after target" ||
        closedWithoutReceipt;
      const differentComponent = scenario === "open across components";
      const earlierReview = scenario === "open with an earlier owner review";
      const replacement = !(
        differentComponent ||
        earlierReview ||
        scenario === "open paraphrase" ||
        scenario === "open without first receipt"
      );
      await writeFile(fixture, JSON.stringify({ ...initial, unreadableReviewers: noFirstReceipt }));
      await writeFile(preload, fakeGh);
      await writeFile(
        config,
        `owner:\n  email: owner@example.test\n  github: test-owner\nmodel: example/model\nledger: ${path}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: shadow\n  deployments: ${crossKind ? "shadow" : "off"}\n`
      );
      const ledger = openLedger(path);
      const item = (number: number) =>
        crossKind && number === 25
          ? `https://github.com/${caseChanged ? repo.toUpperCase() : repo}/actions/runs/${number}`
          : `https://github.com/${repo}/pull/${number}`;
      const source = (number: number) =>
        crossKind && number === 25 ? item(number) : `${item(number)}#pullrequestreview-${number}`;
      const appendAnswer = (number: number, answer: string) =>
        ledger.append(
          newEntry({
            type: "owner_answer",
            kind: crossKind && number === 25 ? "deployments" : "code_owner_reviews",
            item: item(number),
            project: "SMOKE",
            revision: "reviewed-head",
            mode: "shadow",
            session: "fixture",
            actor: "person:owner@example.test",
            trigger: "correction",
            source: "github",
            answered_at: new Date().toISOString(),
            answer,
            link: source(number),
          })
        );
      const learn = (id: string) =>
        Bun.spawnSync(
          [process.execPath, "--preload", preload, cli, "learn", "--config", config, "--entry", id],
          {
            env: {
              ...process.env,
              XDG_STATE_HOME: dir,
              OMP_SESSION_ID: "fixture",
              LEARNING_PRELOAD: preload,
              LEARNING_FIXTURE: fixture,
              LEARNING_LEDGER: path,
            },
          }
        );
      const save = (state: object) => writeFile(fixture, JSON.stringify(state));
      const read = () => Bun.file(fixture).json();
      const earlier = await appendAnswer(24, "Check both replicas before switching.");
      const one = learn(earlier.id);
      if (noFirstReceipt) {
        expect(one.exitCode).toBe(1);
        expect(one.stdout.toString()).toContain("503");
      } else if (one.exitCode !== 0)
        throw new Error(one.stderr.toString() || one.stdout.toString());
      const history = await ledger.readDays();
      expect(history.filter((row) => row.type === "principle_update")).toHaveLength(
        noFirstReceipt ? 0 : 1
      );
      const prior = history.find((row) => row.type === "principle_line");
      expect(prior?.answer_id).toBe(earlier.id);
      const state = await read();
      expect(state.pulls).toHaveLength(1);
      const original = state.pulls[0].head.ref;
      if (earlierReview) {
        state.reviewers[8] = [];
        state.reviews = [
          { user: { login: "test-owner" }, state: "APPROVED", commit_id: state.pulls[0].head.sha },
        ];
      }
      if (scenario === "closed before target" || closedWithoutReceipt)
        state.pulls[0].state = "closed";
      await save({
        ...state,
        unreadableReviewers: false,
        replaceId: replacement ? prior?.id : undefined,
        keepPath: !differentComponent && !caseChanged && scenario !== "open replacement",
        closeAfterTarget: scenario === "closed after target",
        closeAfterWrite: scenario === "closed after write",
      });
      if (replayedFirst) {
        const repeated = await appendAnswer(24, "Check both replicas before switching.");
        const replay = learn(repeated.id);
        expect(replay.exitCode).toBe(0);
        expect(JSON.parse(replay.stdout.toString())).toMatchObject({
          skipped: true,
          reason: "owner_rejected_lesson",
        });
        expect((await read()).pulls).toHaveLength(1);
        return;
      }

      const later = await appendAnswer(
        25,
        differentComponent
          ? "For the runner component, verify every replica before moving traffic."
          : "Verify every replica before moving traffic."
      );
      const two = learn(later.id);
      if (two.exitCode !== 0) throw new Error(two.stderr.toString() || two.stdout.toString());
      const result = await read();
      expect(result.pulls.map((pull: { number: number }) => pull.number)).toEqual(
        closedBeforeWrite ? [8, 9] : [8]
      );
      const expectedPull = closedBeforeWrite ? 9 : 8;
      const current = result.pulls.at(-1).head.ref;
      const files = result.branches[current].files;
      const expectedPath = differentComponent ? "runner/ARCHITECTURE.md" : "ARCHITECTURE.md";
      const updated = files[expectedPath]?.text;
      expect(updated).toBeString();
      const link24 = `https://github.com/${repo}/pull/24#pullrequestreview-24`;
      const link25 = source(25);
      const published = `- ${secondLine} [Owner answer](${closedBeforeWrite || !replacement ? link25 : `${link24}) [Owner answer](${link25}`})`;
      expect(updated.split("\n")).toContain(published);
      if (closedBeforeWrite) {
        const old = result.branches[original].files["ARCHITECTURE.md"].text;
        expect(old.split("\n")).toContain(`- ${firstLine} [Owner answer](${link24})`);
        expect(old).not.toContain(link25);
        expect(updated).not.toContain(link24);
      } else if (differentComponent) {
        expect(files["ARCHITECTURE.md"].text.split("\n")).toContain(
          `- ${firstLine} [Owner answer](${link24})`
        );
        expect(files["ARCHITECTURE.md"].text).not.toContain(link25);
      } else if (replacement) {
        expect(updated).not.toContain(firstLine);
      } else {
        expect(updated.split("\n")).toContain(`- ${firstLine} [Owner answer](${link24})`);
      }
      if (!differentComponent) expect(files["runner/ARCHITECTURE.md"]).toBeUndefined();
      expect(JSON.parse(two.stdout.toString()).link).toBe(
        `https://github.com/${repo}/pull/${expectedPull}`
      );
      if (earlierReview) {
        expect(result.pulls[0].head.sha).not.toBe(state.reviews[0].commit_id);
        expect(result.reviewers[8]).toEqual(["test-owner"]);
      }
      const records = await ledger.readDays();
      const learned = records.find(
        (row) => row.type === "principle_line" && row.answer_id === later.id
      );
      if (crossKind) {
        expect(learned).toMatchObject({ answer_kind: "deployments", replaces: prior?.id });
        expect(records).toContainEqual(
          expect.objectContaining({
            type: "principle_retired",
            principle_id: prior?.id,
            replaced_by: learned?.id,
          })
        );
      }
      const targets = records.filter(
        (row) => row.type === "principle_target" && row.principle_id === learned?.id
      );
      expect(targets.at(-1)?.target).toMatchObject({ path: expectedPath });
      expect(targets.map((row) => row.publication_id)).toEqual(
        scenario === "closed after target"
          ? [earlier.id, later.id]
          : [closedBeforeWrite ? later.id : earlier.id]
      );
      expect(
        records.filter((row) => row.type === "principle_update" && row.principle_id === learned?.id)
      ).toMatchObject([
        {
          link: `https://github.com/${repo}/pull/${expectedPull}`,
          receipt: { destination: { path: expectedPath }, publishedLine: published },
        },
      ]);
      if (closedWithoutReceipt) {
        expect(
          records.filter(
            (row) =>
              row.type === "principle_retired" && row.reason === "owner_rejected_pull_request"
          )
        ).toMatchObject([{ principle_id: prior?.id, link: `https://github.com/${repo}/pull/8` }]);
        const replay = await appendAnswer(24, "Check both replicas before switching.");
        const replayed = learn(replay.id);
        expect(replayed.exitCode).toBe(0);
        expect(JSON.parse(replayed.stdout.toString())).toMatchObject({
          skipped: true,
          reason: "owner_rejected_lesson",
        });
        expect((await read()).pulls).toHaveLength(2);
      }
      expect(learn(later.id).exitCode).toBe(0);
      expect((await read()).writes).toBe(result.writes);
      if (differentComponent) {
        result.pulls[0].state = "closed";
        await save(result);
        const replay = await appendAnswer(
          25,
          "For the runner component, verify every replica before moving traffic."
        );
        const rejected = learn(replay.id);
        expect(rejected.exitCode).toBe(0);
        expect(JSON.parse(rejected.stdout.toString())).toMatchObject({
          skipped: true,
          reason: "owner_rejected_lesson",
        });
        const retired = (await ledger.readDays())
          .filter(
            (row) =>
              row.type === "principle_retired" && row.reason === "owner_rejected_pull_request"
          )
          .map((row) => row.principle_id);
        expect(retired).toEqual([prior?.id, learned?.id]);
        expect((await read()).pulls).toHaveLength(1);
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
  40_000
);
