import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

const modulePath = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-github.ts",
  import.meta.url
).pathname;
const base =
  "# Architecture\n\n## Design principles\n\n- Keep deployments reversible.\n\n## Components\n\nThe runner applies the plan.\n";
const initial = { base, text: base, branch: null, pull: null, reviewers: [], writes: 0 };
const first = "dispatch://EX-18/comment/f581f933-7ae9-4515-99d7-bbe7d90edae9";
const second = "dispatch://EX-21/comment/b117bd3f-1981-4fb9-b2be-218c54932ad9";

const fakeGh = `
Bun.spawn = (options) => {
if (options.cmd[0] !== 'gh') throw new Error('Unexpected local command ' + options.cmd[0]);
const args = options.cmd.slice(1);
const run = async () => {
const state = await Bun.file(process.env.LEARNING_FIXTURE).json();
const route = new URL(args.at(-1), 'https://api.github.example/');
const path = decodeURIComponent(route.pathname);
const method = args[args.indexOf('--method') + 1];
const data = args.includes('--input') ? JSON.parse(await options.stdin.text()) : null;
const root = '/repos/example/system';
let result;
if (path === root && method === 'GET') result = { default_branch: 'main' };
else if (path === root + '/pulls' && method === 'GET') result = state.pull ? [state.pull] : [];
else if (path === root + '/git/ref/heads/main' && method === 'GET') result = { object: { sha: 'main' } };
else if (path.startsWith(root + '/git/ref/heads/owner-proxy/') && method === 'GET') result = state.branch;
else if (path === root + '/git/refs' && method === 'POST' && !state.branch && data.sha === 'main') result = state.branch = { ref: data.ref };
else if (path === root + '/contents/ARCHITECTURE.md' && method === 'GET') result = {
  encoding: 'base64', content: Buffer.from(state.text).toString('base64'), sha: String(state.writes),
};
else if (path === root + '/contents/ARCHITECTURE.md' && method === 'PUT' && data.sha === String(state.writes) && state.branch.ref === 'refs/heads/' + data.branch) {
  state.text = Buffer.from(data.content, 'base64').toString('utf8');
  state.writes++;
  result = {};
}
else if (path === root + '/pulls' && method === 'POST' && !state.pull && data.base === 'main' && state.branch.ref === 'refs/heads/' + data.head) {
  result = state.pull = { number: 8, body: data.body, state: 'open', user: { login: 'integration[bot]' } };
}
else if (path === root + '/pulls/8/requested_reviewers') {
  if (method === 'POST') state.reviewers.push(...data.reviewers);
  result = { users: state.reviewers.map((login) => ({ login })) };
}
else if (path === root + '/pulls/8/reviews' && method === 'GET') result = [];
else if (path === root + '/pulls/8' && method === 'GET') result = state.pull;
else if (path === root + '/issues/8/timeline' && method === 'GET') result = [{ event: 'closed', actor: { login: state.closer } }];
if (!result) return { code: 1, body: 'HTTP/2.0 404 Not Found\\n\\n{}' };
await Bun.write(process.env.LEARNING_FIXTURE, JSON.stringify(state));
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

test("repeated teaching changes one existing pull request, with both source links and an owner rejection", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-github-learning-"));
  try {
    const fixture = join(dir, "github.json");
    await writeFile(fixture, JSON.stringify(initial));
    const env = {
      ...process.env,
      LEARNING_FIXTURE: fixture,
      DISPATCH_PUBLIC_URL: "https://decisions.example.test",
    };
    const run = async (code: string) => {
      const child = Bun.spawn(
        [
          process.execPath,
          "-e",
          `import { publishGitHub, checkGitHub } from ${JSON.stringify(modulePath)};\n${fakeGh}\n${code}`,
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
    const destination = { kind: "github", repo: "example/system", path: "ARCHITECTURE.md" };
    const lesson = {
      id: "01KDX2C4000000000000000000",
      project: "EX",
      issue: "EX-18",
      owner: { email: "owner@example.test", github: "test-owner" },
      line: "Check both replicas before switching traffic.",
      answerLinks: [first],
    };
    const result = await run(`
      const destination = ${JSON.stringify(destination)};
      const lesson = ${JSON.stringify(lesson)};
      const publish = (value) => publishGitHub(destination, value, async () => {});
      const firstReceipt = await publish(lesson);
      const repeated = { ...lesson, answerLinks: ${JSON.stringify([first, second])}, previousLine: firstReceipt.publishedLine };
      const repeatedReceipt = await publish(repeated);
      await publish(repeated);
      const path = process.env.LEARNING_FIXTURE;
      const state = await Bun.file(path).json();
      const readReview = () => checkGitHub(repeatedReceipt, lesson.owner);
      state.pull.state = "closed";
      state.closer = "different-reviewer";
      await Bun.write(path, JSON.stringify(state));
      const unrelatedClosure = (await readReview()).state;
      state.closer = lesson.owner.github;
      await Bun.write(path, JSON.stringify(state));
      const ownerClosure = (await readReview()).state;
      await publish(repeated);
      const final = await Bun.file(path).json();
      console.log(JSON.stringify({ firstReceipt, repeatedReceipt, state, unrelatedClosure, ownerClosure, writesAfterClosure: final.writes }));
    `);
    expect(result.repeatedReceipt.link).toBe(result.firstReceipt.link);
    const state = result.state;
    const learned = state.text
      .split("\n")
      .filter((line: string) => !base.split("\n").includes(line));
    expect(learned).toHaveLength(1);
    expect(learned[0]).toContain("https://decisions.example.test/issues/EX-18/comments/");
    expect(learned[0]).toContain("https://decisions.example.test/issues/EX-21/comments/");
    expect(state.text.replace(`${learned[0]}\n`, "")).toBe(base);
    expect(state.reviewers).toEqual([lesson.owner.github]);
    expect(state.writes).toBe(2);
    expect(result.unrelatedClosure).toBe("active");
    expect(result.ownerClosure).toBe("retired");
    expect(result.writesAfterClosure).toBe(2);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 20_000);
