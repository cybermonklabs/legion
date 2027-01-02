import { afterAll, beforeAll, expect, test } from "bun:test";
import { createHash, createHmac } from "node:crypto";
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { connect, createServer, type Server } from "node:net";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";

type Obj = Record<string, unknown>;
type Ran = { status: number; out: string; err: string };

const program = join(import.meta.dir, "github-standin.ts");
const dir = mkdtempSync(join(tmpdir(), "github-standin-test-"));
const repository = "acme/widgets";
const secret = "not-a-secret";
const slow = 600_000;
const deliveries: { event: string; body: Obj; signed: boolean }[] = [];

let standin: ReturnType<typeof Bun.spawn>;
let proxy: Server;
let listener: ReturnType<typeof Bun.serve>;
let proxyUrl = "";
let http = "";
let implement = "";
let review = "";
let leakCheck = { repository: "", manifest_sha256: "" };

const path = ["/usr/bin", "/bin", process.env.PATH ?? ""].join(delimiter);

function environment(token: string): Record<string, string> {
  return {
    PATH: path,
    HOME: dir,
    GH_CONFIG_DIR: join(dir, "gh"),
    GH_TOKEN: token,
    GH_PROMPT_DISABLED: "1",
    GH_NO_UPDATE_NOTIFIER: "1",
    GH_SPINNER_DISABLED: "1",
    HTTPS_PROXY: proxyUrl,
    https_proxy: proxyUrl,
    SSL_CERT_FILE: join(dir, "ca.pem"),
    GIT_SSL_CAINFO: join(dir, "ca.pem"),
    GIT_CONFIG_NOSYSTEM: "1",
    GIT_CONFIG_GLOBAL: join(dir, "gitconfig"),
    GIT_TERMINAL_PROMPT: "0",
    GIT_AUTHOR_NAME: "A Writer",
    GIT_AUTHOR_EMAIL: "writer@example.invalid",
    GIT_COMMITTER_NAME: "A Writer",
    GIT_COMMITTER_EMAIL: "writer@example.invalid",
  };
}

async function run(argv: string[], token: string, cwd = dir): Promise<Ran> {
  const child = Bun.spawn(argv, {
    cwd,
    env: environment(token),
    stdin: "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const [status, out, err] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { status, out, err };
}

async function ok(argv: string[], token: string, cwd?: string): Promise<string> {
  const { status, out, err } = await run(argv, token, cwd);
  if (status !== 0) throw new Error(`${argv.join(" ")} exited ${status}: ${err}${out}`);
  return out;
}

let delivered = () => {};

async function ask(token: string, method: string, path: string, body?: Obj) {
  const answer = await fetch(`${http}${path}`, {
    method,
    headers: { Authorization: `Bearer ${token}` },
    ...(body === undefined ? {} : { body: JSON.stringify(body) }),
  });
  const said = await answer.text();
  return { status: answer.status, body: (said === "" ? {} : JSON.parse(said)) as Obj };
}

const gh = (token: string, ...argv: string[]) => ok(["gh", ...argv, "-R", repository], token);

async function installationToken(appId: number): Promise<string> {
  const part = (value: Obj) => Buffer.from(JSON.stringify(value)).toString("base64url");
  const now = Math.floor(Date.now() / 1000);
  const jwt = `${part({ alg: "RS256" })}.${part({ iss: String(appId), iat: now - 60, exp: now + 540 })}.c2ln`;
  const headers = { Authorization: `Bearer ${jwt}`, Accept: "application/vnd.github+json" };
  const installation = (await (
    await fetch(`${http}/repos/${repository}/installation`, { headers })
  ).json()) as { id: number };
  const minted = (await (
    await fetch(`${http}/app/installations/${installation.id}/access_tokens`, {
      method: "POST",
      headers,
      body: JSON.stringify({
        permissions: { contents: "write", pull_requests: "write", issues: "write" },
        repositories: ["widgets"],
      }),
    })
  ).json()) as { token: string; expires_at: string; repository_selection: string };
  expect(minted.repository_selection).toBe("selected");
  expect(Date.parse(minted.expires_at)).toBeGreaterThan(Date.now() + 3_000_000);
  return minted.token;
}

beforeAll(async () => {
  writeFileSync(join(dir, "secret"), `${secret}\n`);
  writeFileSync(join(dir, "gitconfig"), "[credential]\n\thelper = !gh auth git-credential\n");
  listener = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request) {
      const raw = await request.text();
      deliveries.push({
        event: request.headers.get("x-github-event") ?? "",
        body: JSON.parse(raw),
        signed:
          request.headers.get("x-hub-signature-256") ===
          `sha256=${createHmac("sha256", secret).update(raw).digest("hex")}`,
      });
      delivered();
      return new Response("ok");
    },
  });
  await ok(
    [
      process.execPath,
      program,
      "certificate",
      ...["--ca-cert", join(dir, "ca.pem"), "--ca-key", join(dir, "ca.key")],
      ...["--out-cert", join(dir, "tls.pem"), "--out-key", join(dir, "tls.key")],
    ],
    ""
  );
  standin = Bun.spawn(
    [
      process.execPath,
      program,
      "serve",
      ...["--repository", repository, "--dir", join(dir, "repository")],
      ...["--tls-port", "0", "--tls-cert", join(dir, "tls.pem"), "--tls-key", join(dir, "tls.key")],
      ...["--http-port", "0", "--listen", "127.0.0.1", "--log", join(dir, "log.jsonl")],
      ...["--webhook", `http://127.0.0.1:${listener.port}/webhook/github`],
      ...["--webhook-secret-file", join(dir, "secret")],
    ],
    { env: environment(""), stdout: "pipe", stderr: "inherit" }
  );
  const reader = (standin.stdout as ReadableStream<Uint8Array>).getReader();
  let said = "";
  while (!said.includes("\n")) {
    const { value, done } = await reader.read();
    if (done) throw new Error("the stand-in ended before it listened");
    said += Buffer.from(value).toString();
  }
  const ports = JSON.parse(said) as {
    tlsPort: number;
    httpPort: number;
    leakCheck: typeof leakCheck;
  };
  leakCheck = ports.leakCheck;
  http = `http://127.0.0.1:${ports.httpPort}`;
  proxy = createServer((client) => {
    client.on("error", () => client.destroy());
    client.once("data", (head) => {
      if (!/^CONNECT (api\.|uploads\.|codeload\.)?github\.com:443 /.test(head.toString())) {
        client.end("HTTP/1.1 403 Forbidden\r\n\r\n");
        return;
      }
      const upstream = connect(ports.tlsPort, "127.0.0.1", () => {
        client.write("HTTP/1.1 200 Connection Established\r\n\r\n");
        client.pipe(upstream).pipe(client);
      });
      upstream.on("error", () => client.destroy());
    });
  });
  await new Promise<void>((done) => proxy.listen(0, "127.0.0.1", done));
  const address = proxy.address();
  if (address === null || typeof address === "string") throw new Error("the proxy has no port");
  proxyUrl = `http://127.0.0.1:${address.port}`;
  implement = await installationToken(1001);
  review = await installationToken(1002);
}, slow);

afterAll(async () => {
  standin?.kill("SIGTERM");
  await standin?.exited;
  proxy?.close();
  listener?.stop(true);
  rmSync(dir, { recursive: true, force: true });
}, slow);

const logged = () =>
  readFileSync(join(dir, "log.jsonl"), "utf8")
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line) as Obj);

const clone = join(dir, "clone");
const branch = "legion/TEST-1";
let head = "";

test(
  "clone and push a branch with git, as the implement App",
  async () => {
    await ok(["git", "clone", "-q", `https://github.com/${repository}.git`, clone], implement);
    await ok(["git", "switch", "-q", "-c", branch], implement, clone);
    writeFileSync(join(clone, "hello.txt"), "hello\nworld\n");
    await ok(["git", "add", "hello.txt"], implement, clone);
    await ok(["git", "commit", "-q", "-m", "add hello\n\nA greeting."], implement, clone);
    await ok(["git", "push", "-q", "origin", branch], implement, clone);
    head = (await ok(["git", "rev-parse", "HEAD"], implement, clone)).trim();
    const ref = await ok(["gh", "api", `repos/${repository}/git/ref/heads/${branch}`], implement);
    expect(JSON.parse(ref).object.sha).toBe(head);
    const activity = await ok(
      ["gh", "api", `repos/${repository}/activity?ref=refs/heads/${branch}`],
      implement
    );
    expect(JSON.parse(activity)[0]).toMatchObject({
      activity_type: "branch_creation",
      after: head,
      actor: { login: "legion-implement[bot]" },
    });
  },
  slow
);

test(
  "gh pr create, view, list, checks and diff",
  async () => {
    const url = await gh(
      implement,
      ...["pr", "create", "--title", "Add hello", "--body", "Closes nothing."],
      ...["--base", "main", "--head", branch]
    );
    expect(url.trim()).toBe(`https://github.com/${repository}/pull/1`);
    const fields =
      "number,state,isDraft,headRefName,headRefOid,baseRefName,author,mergeable,mergeStateStatus,reviewDecision,statusCheckRollup,files,commits,url";
    const seen = JSON.parse(await gh(implement, "pr", "view", "1", "--json", fields));
    expect(seen).toMatchObject({
      number: 1,
      state: "OPEN",
      headRefName: branch,
      headRefOid: head,
      baseRefName: "main",
      mergeable: "MERGEABLE",
      mergeStateStatus: "CLEAN",
      statusCheckRollup: [{ name: "ci", conclusion: "SUCCESS", status: "COMPLETED" }],
      files: [{ path: "hello.txt", additions: 2, deletions: 0 }],
      commits: [{ oid: head, messageHeadline: "add hello", messageBody: "A greeting." }],
    });
    expect(await gh(implement, "pr", "view", "1")).toContain("Add hello");
    expect(await gh(implement, "pr", "list")).toContain("Add hello");
    expect(await gh(implement, "pr", "list", "--search", "Add hello")).toContain("Add hello");
    expect(await gh(implement, "pr", "status")).toContain("Add hello");
    expect(await gh(implement, "pr", "checks", "1")).toContain("pass");
    const watched = await gh(
      implement,
      "pr",
      "checks",
      "1",
      "--json",
      "name,state,bucket,workflow"
    );
    expect(JSON.parse(watched)).toEqual([
      { name: "ci", state: "SUCCESS", bucket: "pass", workflow: "ci" },
    ]);
    expect(await gh(implement, "pr", "diff", "1")).toContain("+world");
    expect(await gh(implement, "run", "list")).toContain("ci");
  },
  slow
);

test(
  "a comment, a review with a line comment and its thread",
  async () => {
    await gh(implement, "pr", "comment", "1", "--body", "Ready for review.");
    await gh(review, "pr", "review", "1", "--request-changes", "--body", "One thing.");
    expect(
      JSON.parse(await gh(implement, "pr", "view", "1", "--json", "reviewDecision")).reviewDecision
    ).toBe("CHANGES_REQUESTED");
    writeFileSync(
      join(dir, "review.json"),
      JSON.stringify({
        commit_id: head,
        event: "COMMENT",
        body: "A note.",
        comments: [{ path: "hello.txt", line: 2, side: "RIGHT", body: "world?" }],
      })
    );
    await ok(
      ["gh", "api", `repos/${repository}/pulls/1/reviews`, "--input", join(dir, "review.json")],
      review
    );
    const threads = await ok(
      [
        ...[
          "gh",
          "api",
          "graphql",
          "-F",
          "owner=acme",
          "-F",
          "name=widgets",
          "-F",
          "number=1",
          "-f",
        ],
        "query=query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){reviewThreads(first:10){nodes{id isResolved comments(first:10){nodes{body path line diffHunk author{login}}}}}}}}",
      ],
      implement
    );
    const [thread] = JSON.parse(threads).data.repository.pullRequest.reviewThreads.nodes;
    expect(thread).toMatchObject({
      isResolved: false,
      comments: { nodes: [{ body: "world?", line: 2, author: { login: "legion-review" } }] },
    });
    await ok(
      [
        ...["gh", "api", "graphql", "-F", `id=${thread.id}`, "-f"],
        "query=mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}",
      ],
      implement
    );
    await gh(review, "pr", "review", "1", "--approve", "--body", "Good.");
    const seen = JSON.parse(
      await gh(implement, "pr", "view", "1", "--json", "reviews,comments,reviewDecision")
    );
    expect(seen.reviewDecision).toBe("APPROVED");
    expect(seen.comments).toMatchObject([{ body: "Ready for review." }]);
    expect(seen.reviews.map((one: Obj) => one.state)).toEqual([
      "CHANGES_REQUESTED",
      "COMMENTED",
      "APPROVED",
    ]);
    const own = await run(["gh", "pr", "review", "1", "-R", repository, "--approve"], implement);
    expect(own.status).not.toBe(0);
    expect(own.err).toContain("your own pull request");
  },
  slow
);

test(
  "a check result is set by the control route, and gh pr merge puts the head on main",
  async () => {
    const set = (conclusion: string) =>
      fetch(`${http}/__standin/checks`, {
        method: "POST",
        body: JSON.stringify({ sha: head, conclusion }),
      });
    expect((await set("failure")).status).toBe(200);
    expect((await run(["gh", "pr", "checks", "1", "-R", repository], implement)).out).toContain(
      "fail"
    );
    const [failed] = JSON.parse(
      await gh(implement, "run", "list", "--branch", branch, "--json", "databaseId,conclusion")
    );
    expect(failed.conclusion).toBe("failure");
    expect(await gh(implement, "run", "view", String(failed.databaseId), "--log-failed")).toContain(
      "ci: failure"
    );
    await set("success");
    await gh(implement, "pr", "merge", "1", "--merge");
    const seen = JSON.parse(
      await gh(implement, "pr", "view", "1", "--json", "state,mergedAt,mergeCommit,mergedBy")
    );
    expect(seen.state).toBe("MERGED");
    const fresh = join(dir, "fresh");
    await ok(["git", "clone", "-q", `https://github.com/${repository}.git`, fresh], implement);
    const tip = (await ok(["git", "rev-parse", "HEAD"], implement, fresh)).trim();
    expect(tip).toBe(seen.mergeCommit.oid);
    expect(readFileSync(join(fresh, "hello.txt"), "utf8")).toBe("hello\nworld\n");
    await ok(["git", "merge-base", "--is-ancestor", head, tip], implement, fresh);
    const compared = await ok(
      ["gh", "api", `repos/${repository}/compare/${head}...${tip}?per_page=1`],
      implement
    );
    expect(JSON.parse(compared).status).toBe("ahead");
    await ok(
      ["gh", "api", "-X", "DELETE", `repos/${repository}/git/refs/heads/${branch}`],
      implement
    );
  },
  slow
);

test(
  "the listener gets the events, signed",
  async () => {
    const wanted = [
      "check_run.completed",
      "check_suite.completed",
      "issue_comment.created",
      "pull_request.closed",
      "pull_request.opened",
      "pull_request_review.submitted",
      "push",
      "workflow_run.completed",
    ];
    const got = () =>
      new Set(
        deliveries.map(({ event, body }) =>
          typeof body.action === "string" ? `${event}.${body.action}` : event
        )
      );
    while (!wanted.every((one) => got().has(one)))
      await new Promise<void>((next) => {
        delivered = next;
      });
    expect(deliveries.every((delivery) => delivery.signed)).toBe(true);
    expect(
      deliveries.every(
        ({ body }) => (body.repository as { full_name: string }).full_name === repository
      )
    ).toBe(true);
  },
  slow
);

test(
  "the leak check's tarball has the digest that the first line names, and its program runs",
  async () => {
    const answer = await fetch(`${http}/repos/${leakCheck.repository}/tarball/leak-check-v72`);
    expect(answer.status).toBe(200);
    const unpacked = join(dir, "leak-check");
    mkdirSync(unpacked);
    writeFileSync(join(dir, "leak-check.tar.gz"), await answer.bytes());
    await ok(
      ["tar", "-xzf", join(dir, "leak-check.tar.gz"), "-C", unpacked, "--strip-components=1"],
      ""
    );
    const check = join(unpacked, "leak-check");
    const files = [
      "public-leak-check.sh",
      "public_leak_check.py",
      "README.md",
      "must-pass-lines.txt",
      "gitleaks.toml",
    ];
    const sums = await ok(["sha256sum", ...files], "", check);
    expect(createHash("sha256").update(sums).digest("hex")).toBe(leakCheck.manifest_sha256);
    const help = await ok([join(check, "public-leak-check.sh"), "--help"], "");
    expect(help).toContain("check-public-text");
    expect(help).toContain("gh-guard");
    await ok([join(check, "public-leak-check.sh"), "--build-bytecode"], "", check);
    expect(readdirSync(check).sort()).toEqual(files.sort());
  },
  slow
);

test(
  "an unknown route answers 501 and is written to the log",
  async () => {
    const asked = await fetch(`${http}/repos/${repository}/hooks`);
    expect(asked.status).toBe(501);
    const refused = await run(["gh", "api", "gists"], implement);
    expect(refused.status).not.toBe(0);
    const field = await run(
      ["gh", "api", "graphql", "-f", "query={viewer{contributionsCollection{__typename}}}"],
      implement
    );
    expect(field.status).not.toBe(0);
    const missing = logged().filter((line) => line.status === 501);
    expect(missing.map((line) => [line.method, line.host, line.path, line.as])).toEqual([
      ["GET", expect.stringContaining("127.0.0.1"), `/repos/${repository}/hooks`, "operator"],
      ["GET", "api.github.com", "/gists", "legion-implement"],
      ["POST", "api.github.com", "/graphql", "legion-implement"],
    ]);
    expect(String(missing[2]?.missing)).toContain("contributionsCollection");
    const whole = readFileSync(join(dir, "log.jsonl"), "utf8");
    for (const token of [implement, review]) expect(whole).not.toContain(token);
  },
  slow
);

async function pushed(name: string, file: string, fresh: boolean): Promise<string> {
  await ok(["git", "fetch", "-q", "origin"], implement, clone);
  if (fresh) await ok(["git", "switch", "-q", "-c", name, "origin/main"], implement, clone);
  writeFileSync(join(clone, file), `${file}\n`);
  await ok(["git", "add", file], implement, clone);
  await ok(["git", "commit", "-q", "-m", `add ${file}`], implement, clone);
  await ok(["git", "push", "-q", "origin", name], implement, clone);
  return (await ok(["git", "rev-parse", "HEAD"], implement, clone)).trim();
}

const opened = (name: string) =>
  ask(implement, "POST", `/repos/${repository}/pulls`, { title: name, head: name, base: "main" });

test(
  "a token that was given back, or that nobody minted, is refused",
  async () => {
    const token = await installationToken(1001);
    expect((await ask(token, "GET", `/repos/${repository}`)).status).toBe(200);
    expect((await ask(token, "DELETE", "/installation/token")).status).toBe(204);
    expect((await ask(token, "GET", `/repos/${repository}`)).status).toBe(401);
    expect((await ask("ghs_nobody", "GET", `/repos/${repository}`)).status).toBe(401);
  },
  slow
);

test(
  "a pending review is submitted once, by its own writer, and never approves the writer's pull request",
  async () => {
    await pushed("pending", "pending.txt", true);
    const pulls = `/repos/${repository}/pulls/${(await opened("pending")).body.number}`;
    const started = async (token: string) =>
      `${pulls}/reviews/${(await ask(token, "POST", `${pulls}/reviews`, { body: "a draft" })).body.id}`;
    const own = await started(implement);
    expect((await ask(implement, "POST", `${own}/events`, { event: "APPROVE" })).status).toBe(422);
    expect((await ask(review, "POST", `${own}/events`, { event: "APPROVE" })).status).toBe(422);
    expect((await ask(implement, "GET", own)).body.state).toBe("PENDING");
    const other = await started(review);
    const approved = await ask(review, "POST", `${other}/events`, { event: "APPROVE" });
    expect(approved).toMatchObject({ status: 200, body: { state: "APPROVED" } });
    expect((await ask(review, "POST", `${other}/events`, { event: "COMMENT" })).status).toBe(422);
  },
  slow
);

test(
  "a pull request that is opened again has the commits that came while it was closed",
  async () => {
    await pushed("again", "first.txt", true);
    const pull = `/repos/${repository}/pulls/${(await opened("again")).body.number}`;
    await ask(implement, "PATCH", pull, { state: "closed" });
    const tip = await pushed("again", "second.txt", false);
    const seen = await ask(implement, "PATCH", pull, { state: "open" });
    expect(seen).toMatchObject({ status: 200, body: { state: "open", head: { sha: tip } } });
    expect((await ask(implement, "PUT", `${pull}/merge`, {})).status).toBe(200);
    expect((await ask(implement, "GET", `/repos/${repository}/contents/second.txt`)).status).toBe(
      200
    );
  },
  slow
);
