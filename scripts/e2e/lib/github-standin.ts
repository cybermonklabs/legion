import { createHash, createHmac, randomBytes, randomUUID } from "node:crypto";
import { appendFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync } from "node:fs";
import { chmod, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

type Obj = Record<string, unknown>;
type Permissions = Record<string, string>;
type User = { login: string; id: number; type: "User" | "Bot" | "Organization"; name: string };
type App = {
  role: string;
  id: number;
  slug: string;
  installation: number;
  bot: User;
};
type Actor = { name: string; user: User; app?: App; permissions?: Permissions; jwt?: boolean };
type Token = { app: App; permissions: Permissions; expires: number };
type Review = {
  id: number;
  number: number;
  user: User;
  body: string;
  state: string;
  commit: string;
  at: string;
  submitted: string | null;
};
type ReviewComment = {
  id: number;
  number: number;
  review: number;
  user: User;
  path: string;
  line: number | null;
  side: string;
  startLine: number | null;
  startSide: string | null;
  body: string;
  commit: string;
  hunk: string;
  replyTo: number | null;
  resolvedBy: User | null;
  at: string;
  updated: string;
};
type Comment = {
  id: number;
  number: number;
  user: User;
  body: string;
  at: string;
  updated: string;
  minimized: string | null;
};
type Pull = {
  number: number;
  title: string;
  body: string;
  draft: boolean;
  open: boolean;
  headRef: string;
  headSha: string;
  baseRef: string;
  baseSha: string;
  user: User;
  at: string;
  updated: string;
  closed: string | null;
  merged: string | null;
  mergedBy: User | null;
  mergeSha: string | null;
  labels: string[];
  assignees: User[];
  reviewers: User[];
  auto: { method: string; by: User; at: string; title?: string; body?: string } | null;
};
type Label = { id: number; name: string; color: string; description: string };
type Run = {
  id: number;
  suite: number;
  name: string;
  status: string;
  conclusion: string | null;
  started: string;
  completed: string | null;
  output: { title: string | null; summary: string | null; text: string | null };
  url: string | null;
};
type Suite = {
  id: number;
  sha: string;
  branch: string;
  app: { id: number; slug: string; name: string };
  at: string;
  updated: string;
  workflow: { id: number; attempt: number; event: string } | null;
  actor: User;
  runs: Run[];
};
type Status = {
  id: number;
  sha: string;
  context: string;
  state: string;
  description: string | null;
  target: string | null;
  user: User;
  at: string;
};
type Activity = {
  id: number;
  type: string;
  ref: string;
  before: string;
  after: string;
  actor: User;
  at: string;
};
type Change = { ref: string; before: string; after: string };
type ChangedFile = {
  path: string;
  previous: string | null;
  status: string;
  sha: string;
  additions: number;
  deletions: number;
  patch: string | null;
};
type Commit = {
  sha: string;
  tree: string;
  parents: string[];
  author: { name: string; email: string; date: string };
  committer: { name: string; email: string; date: string };
  message: string;
};
type Call = { request: Request; url: URL; origin: string; actor: Actor; body: Obj };
type LogLine = Obj & { at: string; method: string; host: string; path: string };

const objectName = /^(?:[0-9a-f]{40}|[0-9a-f]{64})$/;
const branchPrefix = "refs/heads/";
const workflowFile = ".github/workflows/ci.yaml";
const single = { type: "string" } as const;
const flag = { type: "boolean" } as const;

class Refusal extends Error {
  constructor(
    readonly status: number,
    message: string,
    readonly more: Obj = {}
  ) {
    super(message);
  }
}
class Missing extends Error {}
class Fault extends Error {
  constructor(
    readonly kind: string,
    message: string
  ) {
    super(message);
  }
}

const notFound = (message = "Not Found") => new Refusal(404, message);
const invalid = (...errors: unknown[]) => new Refusal(422, "Validation Failed", { errors });
const now = () => new Date().toISOString().replace(/\.\d+Z$/, "Z");
const text = (value: unknown, otherwise = "") => (typeof value === "string" ? value : otherwise);
const maybe = (value: unknown) => (typeof value === "string" ? value : undefined);
const list = (value: unknown): unknown[] =>
  Array.isArray(value) ? value : value === undefined || value === null ? [] : [value];
const record = (value: unknown): Obj =>
  value !== null && typeof value === "object" && !Array.isArray(value) ? (value as Obj) : {};
const hashed = (value: string) =>
  Number.parseInt(createHash("sha256").update(value).digest("hex").slice(0, 7), 16) + 1;
const lines = (value: string) => value.split("\n").filter((line) => line !== "");

async function collect(command: string[], env: Record<string, string>, input?: Uint8Array) {
  const child = Bun.spawn(command, {
    env,
    stdin: input ?? "ignore",
    stdout: "pipe",
    stderr: "pipe",
  });
  const [out, err, status] = await Promise.all([
    new Response(child.stdout).arrayBuffer(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { status, out: Buffer.from(out), err };
}

async function certificate(args: string[]) {
  const { values: v } = parseArgs({
    args,
    strict: true,
    options: { "ca-cert": single, "ca-key": single, "out-cert": single, "out-key": single },
  });
  const [caCert, caKey, cert, key] = [v["ca-cert"], v["ca-key"], v["out-cert"], v["out-key"]];
  if (!caCert || !caKey || !cert || !key)
    throw new Error(
      "usage: github-standin.ts certificate --ca-cert FILE --ca-key FILE --out-cert FILE --out-key FILE"
    );
  const openssl = async (...argv: string[]) => {
    const { status, err } = await collect(
      ["openssl", ...argv],
      process.env as Record<string, string>
    );
    if (status !== 0) throw new Error(`openssl ${argv[0]} exited ${status}: ${err.trim()}`);
  };
  const dir = mkdtempSync(join(tmpdir(), "github-standin-"));
  try {
    const curve = ["-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1", "-nodes"];
    if (!existsSync(caCert) || !existsSync(caKey))
      await openssl(
        ...["req", "-x509", ...curve, "-days", "30", "-subj", "/CN=GitHub stand-in CA"],
        ...["-addext", "basicConstraints=critical,CA:TRUE"],
        ...["-addext", "keyUsage=critical,keyCertSign,cRLSign"],
        ...["-keyout", caKey, "-out", caCert]
      );
    const names = ["github.com", "api.github.com", "uploads.github.com", "codeload.github.com"];
    const extensions = join(dir, "extensions");
    await writeFile(
      extensions,
      [
        `subjectAltName=${[...names, "localhost"].map((name) => `DNS:${name}`).join(",")},IP:127.0.0.1`,
        "basicConstraints=critical,CA:FALSE",
        "extendedKeyUsage=serverAuth",
        "",
      ].join("\n")
    );
    const asked = join(dir, "request");
    await openssl("req", ...curve, "-subj", "/CN=github.com", "-keyout", key, "-out", asked);
    await openssl(
      ...["x509", "-req", "-in", asked, "-CA", caCert, "-CAkey", caKey, "-days", "30"],
      ...[
        "-set_serial",
        `0x${randomBytes(8).toString("hex")}`,
        "-extfile",
        extensions,
        "-out",
        cert,
      ]
    );
    await Promise.all([chmod(key, 0o600), chmod(caKey, 0o600)]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
}

type Setting = {
  repository: string;
  dir: string;
  log: string;
  webhook?: string;
  secret?: string;
  holdMerge: boolean;
  requireLogin: boolean;
  visibility: string;
  person: string;
  checkSeconds: number;
  apps: { role: string; id: number; slug: string }[];
  objectFormat: "sha1" | "sha256";
};

const lastingReads = new Set(
  "cat-file diff log ls-tree merge-base merge-tree rev-list rev-parse".split(" ")
);

class Git {
  readonly bare: string;
  readonly zero: string;
  private readonly reads = new Map<string, ReturnType<typeof collect>>();
  readonly env: Record<string, string>;
  private tail: Promise<unknown> = Promise.resolve();

  constructor(
    readonly dir: string,
    readonly objectFormat: "sha1" | "sha256" = "sha1"
  ) {
    this.bare = join(dir, "repository.git");
    this.zero = "0".repeat(objectFormat === "sha256" ? 64 : 40);
    this.env = {
      PATH: process.env.PATH ?? "/usr/bin:/bin",
      HOME: dir,
      GIT_CONFIG_NOSYSTEM: "1",
      GIT_CONFIG_GLOBAL: "/dev/null",
      LC_ALL: "C",
    };
  }

  run(args: string[], input?: string | Uint8Array, env: Record<string, string> = {}) {
    const lasting =
      input === undefined &&
      lastingReads.has(text(args[0])) &&
      args.slice(1).every((arg) => arg.startsWith("-") || /^(?:[0-9a-f]{40}|[0-9a-f]{64})([.:^].*)?$/.test(arg));
    const key = args.join("\0");
    const held = lasting ? this.reads.get(key) : undefined;
    if (held !== undefined) return held;
    const answer = collect(
      ["git", `--git-dir=${this.bare}`, ...args],
      { ...this.env, ...env },
      input === undefined ? undefined : Buffer.from(input)
    );
    if (lasting)
      this.reads.set(
        key,
        answer.then((read) => {
          if (read.status > (text(args[0]).startsWith("merge-") ? 1 : 0)) this.reads.delete(key);
          return read;
        })
      );
    return answer;
  }

  async text(args: string[], input?: string | Uint8Array, env?: Record<string, string>) {
    const { status, out, err } = await this.run(args, input, env);
    if (status !== 0) throw new Error(`git ${args[0]} exited ${status}: ${err.trim()}`);
    return out.toString().replace(/\n$/, "");
  }

  alone<T>(work: () => Promise<T>): Promise<T> {
    const next = this.tail.then(work, work);
    this.tail = next.catch(() => undefined);
    return next;
  }

  async start() {
    if (existsSync(this.bare)) return;
    mkdirSync(this.dir, { recursive: true });
    await this.text([
      "init",
      "--quiet",
      "--bare",
      "--initial-branch=main",
      `--object-format=${this.objectFormat}`,
      this.bare,
    ]);
    for (const [key, value] of Object.entries({
      "http.receivepack": "true",
      "uploadpack.allowFilter": "true",
      "uploadpack.allowAnySHA1InWant": "true",
      "receive.hideRefs": "refs/pull",
      "gc.auto": "0",
      "receive.autogc": "false",
    }))
      await this.text(["config", key, value]);
    const hook = join(this.bare, "hooks", "update");
    await writeFile(
      hook,
      [
        "#!/bin/sh",
        'if [ -n "$STANDIN_HELD_REF" ] && [ "$1" = "$STANDIN_HELD_REF" ]; then',
        '  echo "GH013: Repository rule violations found for $1." >&2',
        '  echo "- Changes must be made through a pull request." >&2',
        "  exit 1",
        "fi",
        "",
      ].join("\n")
    );
    await chmod(hook, 0o755);
    const readme = await this.text(["hash-object", "-w", "--stdin"], "# A repository for a test\n");
    const workflow = await this.text(
      ["hash-object", "-w", "--stdin"],
      "name: ci\non: [pull_request, push]\njobs:\n  ci:\n    runs-on: ubuntu-latest\n    steps:\n      - run: true\n"
    );
    const index = { GIT_INDEX_FILE: join(this.bare, "first-index") };
    await this.text(
      ["update-index", "--add", "--index-info"],
      `100644 ${readme}\tREADME.md\n100644 ${workflow}\t${workflowFile}\n`,
      index
    );
    const tree = await this.text(["write-tree"], undefined, index);
    rmSync(index.GIT_INDEX_FILE, { force: true });
    await this.text([
      "update-ref",
      "refs/heads/main",
      await this.commitTree(tree, [], "First commit"),
    ]);
  }

  commitTree(tree: string, parents: string[], message: string, as: Partial<Commit> = {}) {
    const author = as.author ?? { name: "GitHub", email: "noreply@github.com", date: now() };
    const committer = as.committer ?? { name: "GitHub", email: "noreply@github.com", date: now() };
    return this.text(
      ["commit-tree", tree, ...parents.flatMap((parent) => ["-p", parent]), "-F", "-"],
      message,
      {
        GIT_AUTHOR_NAME: author.name,
        GIT_AUTHOR_EMAIL: author.email,
        GIT_AUTHOR_DATE: author.date,
        GIT_COMMITTER_NAME: committer.name,
        GIT_COMMITTER_EMAIL: committer.email,
        GIT_COMMITTER_DATE: committer.date,
      }
    );
  }

  async refs(prefix = branchPrefix): Promise<Map<string, string>> {
    const out = await this.text(["for-each-ref", "--format=%(refname) %(objectname)", prefix]);
    return new Map(lines(out).map((line) => line.split(" ") as [string, string]));
  }

  async find(name: string, type = "commit"): Promise<string | undefined> {
    if (name === "" || name.startsWith("-") || /[\s~^:?*[\\]|\.\./.test(name)) return undefined;
    const tries = objectName.test(name)
      ? [name]
      : name.startsWith("refs/")
        ? [name]
        : [`refs/heads/${name}`, `refs/tags/${name}`, `refs/${name}`, name];
    for (const candidate of tries) {
      const found = await this.run(["rev-parse", "--verify", "--quiet", `${candidate}^{${type}}`]);
      if (found.status === 0) return found.out.toString().trim();
    }
    return undefined;
  }

  async commits(args: string[]): Promise<Commit[]> {
    const format = ["%H", "%T", "%P", "%an", "%ae", "%aI", "%cn", "%ce", "%cI", "%B"].join("%x00");
    const out = await this.text(["log", "-z", `--format=${format}%x01`, ...args]);
    return out
      .split("\x01")
      .map((entry) => entry.replace(/^\0/, ""))
      .filter((entry) => entry !== "")
      .map((entry) => {
        const [sha, tree, parents, an, ae, ad, cn, ce, cd, message] = entry.split("\0");
        const at = (date = "") => new Date(date).toISOString().replace(/\.\d+Z$/, "Z");
        return {
          sha: text(sha),
          tree: text(tree),
          parents: text(parents).split(" ").filter(Boolean),
          author: { name: text(an), email: text(ae), date: at(ad) },
          committer: { name: text(cn), email: text(ce), date: at(cd) },
          message: text(message).replace(/\n+$/, ""),
        };
      });
  }

  async commit(name: string): Promise<Commit | undefined> {
    const sha = await this.find(name);
    return sha === undefined ? undefined : (await this.commits(["-1", sha]))[0];
  }

  async mergeBase(a: string, b: string): Promise<string | undefined> {
    const { status, out } = await this.run(["merge-base", a, b]);
    return status === 0 ? out.toString().trim() : undefined;
  }

  async includes(tip: string, commit: string): Promise<boolean> {
    return (await this.run(["merge-base", "--is-ancestor", commit, tip])).status === 0;
  }

  async count(range: string): Promise<number> {
    return Number(await this.text(["rev-list", "--count", range]));
  }

  async mergeTree(ours: string, theirs: string, base?: string): Promise<string | undefined> {
    const { status, out } = await this.run([
      "merge-tree",
      "--write-tree",
      "--no-messages",
      ...(base === undefined ? [] : [`--merge-base=${base}`]),
      ours,
      theirs,
    ]);
    return status === 0 ? lines(out.toString())[0] : undefined;
  }

  async changed(base: string, head: string): Promise<ChangedFile[]> {
    const range = ["--no-ext-diff", "-M", "--full-index", base, head];
    const raw = (await this.text(["diff", "--raw", "--no-abbrev", "-z", ...range])).split("\0");
    const files: ChangedFile[] = [];
    for (let at = 0; at < raw.length && raw[at]?.startsWith(":"); ) {
      const [, , from, to, kind = ""] = text(raw[at]).split(" ");
      const moved = /^[RC]/.test(kind);
      const first = text(raw[at + 1]);
      const path = moved ? text(raw[at + 2]) : first;
      at += moved ? 3 : 2;
      files.push({
        path,
        previous: moved ? first : null,
        status:
          { A: "added", D: "removed", R: "renamed", C: "copied", T: "changed" }[kind[0] ?? ""] ??
          "modified",
        sha: text(kind === "D" ? from : to),
        additions: 0,
        deletions: 0,
        patch: null,
      });
    }
    const whole = await this.text(["diff", ...range]);
    for (const [index, part] of whole.split(/^(?=diff --git )/m).entries()) {
      const file = files[index];
      const hunks = part.search(/^@@ /m);
      if (file === undefined || hunks < 0) continue;
      file.patch = part.slice(hunks).replace(/\n$/, "");
      for (const line of file.patch.split("\n")) {
        if (line.startsWith("+")) file.additions++;
        if (line.startsWith("-")) file.deletions++;
      }
    }
    return files;
  }
}

function hunkAt(patch: string, line: number, side: string): string | undefined {
  let old = 0;
  let fresh = 0;
  let hunk: string[] = [];
  for (const row of patch.split("\n")) {
    const head = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(row);
    if (head) {
      old = Number(head[1]);
      fresh = Number(head[2]);
      hunk = [row];
      continue;
    }
    hunk.push(row);
    const [left, right] = [!row.startsWith("+"), !row.startsWith("-")];
    if ((side === "LEFT" && left && old === line) || (side !== "LEFT" && right && fresh === line))
      return hunk.join("\n");
    if (row.startsWith("\\")) continue;
    if (left) old++;
    if (right) fresh++;
  }
  return undefined;
}

class World {
  readonly git: Git;
  readonly owner: string;
  readonly name: string;
  readonly id: number;
  readonly started = now();
  readonly apps: App[];
  readonly person: User;
  readonly ownerUser: User;
  readonly tokens = new Map<string, Token>();
  readonly pulls: Pull[] = [];
  readonly reviews: Review[] = [];
  readonly reviewComments: ReviewComment[] = [];
  readonly comments: Comment[] = [];
  readonly suites: Suite[] = [];
  readonly statuses: Status[] = [];
  readonly activity: Activity[] = [];
  readonly labels: Label[] = [];
  readonly requests: LogLine[] = [];
  readonly checkRules = new Map<string, string>();
  private used = new Map<string, number>();
  private counter = 1000;
  private deliveries: Promise<unknown> = Promise.resolve();

  constructor(readonly setting: Setting) {
    const [owner, name] = setting.repository.split("/");
    this.owner = text(owner);
    this.name = text(name);
    this.id = hashed(setting.repository);
    this.git = new Git(setting.dir, setting.objectFormat);
    this.person = {
      login: setting.person,
      id: hashed(setting.person),
      type: "User",
      name: setting.person,
    };
    this.ownerUser = {
      login: this.owner,
      id: hashed(this.owner),
      type: "Organization",
      name: this.owner,
    };
    this.apps = setting.apps.map((app) => ({
      ...app,
      installation: app.id * 10 + 1,
      bot: {
        login: `${app.slug}[bot]`,
        id: hashed(`${app.slug}[bot]`),
        type: "Bot",
        name: app.slug,
      },
    }));
    for (const [label, color] of [
      ["bug", "d73a4a"],
      ["documentation", "0075ca"],
      ["enhancement", "a2eeef"],
    ])
      this.labels.push({ id: this.next(), name: text(label), color: text(color), description: "" });
  }

  get slug() {
    return `${this.owner}/${this.name}`;
  }

  next() {
    return ++this.counter;
  }

  named(owner: unknown, name: unknown) {
    return `${owner}/${name}`.toLowerCase() === this.slug.toLowerCase();
  }

  user(login: string): User | undefined {
    const wanted = login.toLowerCase();
    return [this.person, this.ownerUser, ...this.apps.map((app) => app.bot)].find(
      (user) =>
        user.login.toLowerCase() === wanted ||
        (user.type === "Bot" && user.name.toLowerCase() === wanted)
    );
  }

  userOfEmail(email: string): User | undefined {
    const login = /^(?:\d+\+)?(.+)@users\.noreply\.github\.com$/.exec(email)?.[1];
    return login === undefined ? undefined : this.user(login);
  }

  emailOf(user: User) {
    return `${user.id}+${user.login}@users.noreply.github.com`;
  }

  spend(actor: Actor, resource: string, amount = 1) {
    const key = `${actor.name} ${resource}`;
    const used = (this.used.get(key) ?? 0) + amount;
    this.used.set(key, used);
    return this.bucket(actor, resource);
  }

  bucket(actor: Actor, resource: string) {
    const limit = { search: 30, graphql: 5000, core: 15000 }[resource] ?? 5000;
    const used = (this.used.get(`${actor.name} ${resource}`) ?? 0) % limit;
    const hour = 3_600_000;
    return {
      limit,
      used,
      remaining: limit - used,
      reset: Math.floor((Math.floor(Date.now() / hour) * hour + hour) / 1000),
      resource,
    };
  }

  pull(number: unknown): Pull {
    const found = this.pulls.find((pull) => pull.number === Number(number));
    if (found === undefined) throw notFound();
    return found;
  }

  reviewsOf(pull: Pull) {
    return this.reviews.filter((review) => review.number === pull.number);
  }

  commentsOf(pull: Pull) {
    return this.comments.filter((comment) => comment.number === pull.number);
  }

  reviewCommentsOf(pull: Pull) {
    return this.reviewComments.filter((comment) => comment.number === pull.number);
  }

  label(name: string): Label {
    const found = this.labels.find((label) => label.name.toLowerCase() === name.toLowerCase());
    if (found) return found;
    const made = { id: this.next(), name, color: "ededed", description: "" };
    this.labels.push(made);
    return made;
  }

  async baseOf(pull: Pull): Promise<string> {
    const tip = pull.open ? await this.git.find(`refs/heads/${pull.baseRef}`) : undefined;
    const base = tip ?? pull.baseSha;
    return (await this.git.mergeBase(base, pull.headSha)) ?? base;
  }

  async filesOf(pull: Pull) {
    return this.git.changed(await this.baseOf(pull), pull.headSha);
  }

  async commitsOf(pull: Pull) {
    return this.git.commits(["--reverse", `${await this.baseOf(pull)}..${pull.headSha}`]);
  }

  async mergeTree(pull: Pull) {
    const base = await this.git.find(`refs/heads/${pull.baseRef}`);
    return base === undefined ? undefined : this.git.mergeTree(base, pull.headSha);
  }

  runsOn(sha: string): { run: Run; suite: Suite }[] {
    return this.suites
      .filter((suite) => suite.sha === sha)
      .flatMap((suite) => suite.runs.map((run) => ({ run, suite })));
  }

  latestRunsOn(sha: string) {
    const latest = new Map<string, { run: Run; suite: Suite }>();
    for (const entry of this.runsOn(sha)) latest.set(`${entry.suite.id} ${entry.run.name}`, entry);
    return [...latest.values()];
  }

  latestStatusesOn(sha: string) {
    const latest = new Map<string, Status>();
    for (const status of this.statuses) if (status.sha === sha) latest.set(status.context, status);
    return [...latest.values()];
  }

  rollup(sha: string): string | null {
    const states = [
      ...this.latestRunsOn(sha).map(({ run }) =>
        run.status !== "completed"
          ? "PENDING"
          : ["success", "neutral", "skipped"].includes(text(run.conclusion))
            ? "SUCCESS"
            : "FAILURE"
      ),
      ...this.latestStatusesOn(sha).map((status) =>
        status.state === "error" ? "FAILURE" : status.state.toUpperCase()
      ),
    ];
    return states.length === 0
      ? null
      : (["FAILURE", "PENDING", "SUCCESS"].find((state) => states.includes(state)) ?? null);
  }

  decision(pull: Pull): string | null {
    const latest = new Map<string, string>();
    for (const review of this.reviewsOf(pull))
      if (["APPROVED", "CHANGES_REQUESTED", "DISMISSED"].includes(review.state))
        latest.set(review.user.login, review.state);
    const states = [...latest.values()];
    if (states.includes("CHANGES_REQUESTED")) return "CHANGES_REQUESTED";
    if (this.setting.holdMerge)
      return latest.get(this.person.login) === "APPROVED" ? "APPROVED" : "REVIEW_REQUIRED";
    return states.includes("APPROVED") ? "APPROVED" : null;
  }

  async mergeState(pull: Pull): Promise<string> {
    if (!pull.open) return "UNKNOWN";
    if ((await this.mergeTree(pull)) === undefined) return "DIRTY";
    if (pull.draft) return "DRAFT";
    if (this.setting.holdMerge) return "BLOCKED";
    const state = this.rollup(pull.headSha);
    return state === null || state === "SUCCESS" ? "CLEAN" : "UNSTABLE";
  }

  async createPull(actor: Actor, asked: Obj): Promise<Pull> {
    const title = text(asked.title);
    const headRef = text(asked.head).replace(new RegExp(`^${this.owner}:`, "i"), "");
    const baseRef = text(asked.base).replace(/^refs\/heads\//, "");
    const refused = (field: string, code: string, message?: string) =>
      invalid({ resource: "PullRequest", field, code, ...(message ? { message } : {}) });
    if (title === "") throw refused("title", "missing_field");
    const [head, base] = [
      await this.git.find(`refs/heads/${headRef}`),
      await this.git.find(`refs/heads/${baseRef}`),
    ];
    if (head === undefined) throw refused("head", "invalid");
    if (base === undefined) throw refused("base", "invalid");
    if (this.pulls.some((p) => p.open && p.headRef === headRef && p.baseRef === baseRef))
      throw refused("", "custom", `A pull request already exists for ${this.owner}:${headRef}.`);
    if ((await this.git.count(`${base}..${head}`)) === 0)
      throw refused("", "custom", `No commits between ${baseRef} and ${headRef}`);
    const at = now();
    const pull: Pull = {
      number: this.pulls.length + 1,
      title,
      body: text(asked.body),
      draft: asked.draft === true,
      open: true,
      headRef,
      headSha: head,
      baseRef,
      baseSha: base,
      user: actor.user,
      at,
      updated: at,
      closed: null,
      merged: null,
      mergedBy: null,
      mergeSha: null,
      labels: [],
      assignees: [],
      reviewers: [],
      auto: null,
    };
    this.pulls.push(pull);
    await this.git.text(["update-ref", `refs/pull/${pull.number}/head`, head]);
    await this.tell("pull_request", "opened", actor, pull);
    return pull;
  }

  async editPull(actor: Actor, pull: Pull, asked: Obj) {
    if (asked.state !== undefined && !/^(open|closed)$/i.test(text(asked.state)))
      throw invalid({ resource: "PullRequest", field: "state", code: "invalid" });
    const changes: Obj = {};
    for (const key of ["title", "body"] as const) {
      const value = maybe(asked[key]);
      if (value === undefined || value === pull[key]) continue;
      changes[key] = { from: pull[key] };
      pull[key] = value;
    }
    const base = maybe(asked.base);
    if (base !== undefined && base !== pull.baseRef) {
      const sha = await this.git.find(`refs/heads/${base}`);
      if (sha === undefined)
        throw invalid({ resource: "PullRequest", field: "base", code: "invalid" });
      changes.base = { ref: { from: pull.baseRef }, sha: { from: pull.baseSha } };
      pull.baseRef = base;
      pull.baseSha = sha;
    }
    if (Object.keys(changes).length > 0) {
      pull.updated = now();
      await this.tell("pull_request", "edited", actor, pull, { changes });
    }
    const state = text(asked.state).toLowerCase();
    if (state === "closed" && pull.open) await this.closePull(actor, pull);
    if (state === "open" && !pull.open) {
      const tip = await this.git.find(`refs/heads/${pull.headRef}`);
      if (pull.merged !== null || tip === undefined)
        throw invalid({
          resource: "PullRequest",
          code: "custom",
          field: "state",
          message: "state cannot be changed. The pull request cannot be reopened.",
        });
      pull.headSha = tip;
      pull.baseSha = (await this.git.find(`refs/heads/${pull.baseRef}`)) ?? pull.baseSha;
      await this.git.text(["update-ref", `refs/pull/${pull.number}/head`, tip]);
      pull.open = true;
      pull.closed = null;
      pull.updated = now();
      await this.tell("pull_request", "reopened", actor, pull);
    }
  }

  async closePull(actor: Actor, pull: Pull) {
    pull.baseSha = (await this.git.find(`refs/heads/${pull.baseRef}`)) ?? pull.baseSha;
    pull.open = false;
    pull.auto = null;
    pull.closed = pull.updated = now();
    await this.tell("pull_request", "closed", actor, pull);
  }

  async merge(actor: Actor, pull: Pull, asked: Obj, asPerson = false): Promise<string> {
    return this.git.alone(async () => {
      const method = text(asked.method, "merge").toLowerCase();
      if (!["merge", "squash", "rebase"].includes(method))
        throw invalid({ resource: "PullRequest", field: "merge_method", code: "invalid" });
      if (!pull.open) throw new Refusal(405, "Pull Request is not mergeable");
      if (pull.draft) throw new Refusal(405, "Pull Request is still a draft");
      const wanted = maybe(asked.sha);
      if (wanted !== undefined && wanted !== pull.headSha)
        throw new Refusal(409, "Head branch was modified. Review and try the merge again.");
      if (this.setting.holdMerge && !asPerson)
        throw new Refusal(
          405,
          `Repository rule violations found\n\nWaiting on code owner review from ${this.person.login}.\n\n`
        );
      const ref = `refs/heads/${pull.baseRef}`;
      const base = await this.git.find(ref);
      const tree = await this.mergeTree(pull);
      if (base === undefined || tree === undefined)
        throw new Refusal(405, "Pull Request is not mergeable");
      const commits = await this.commitsOf(pull);
      const author = { name: actor.user.login, email: this.emailOf(actor.user), date: now() };
      const body = maybe(asked.body);
      let merged: string;
      if (method === "merge") {
        const title =
          text(asked.title) ||
          `Merge pull request #${pull.number} from ${this.owner}/${pull.headRef}`;
        merged = await this.git.commitTree(
          tree,
          [base, pull.headSha],
          `${title}\n\n${body ?? pull.title}`.trim(),
          { author }
        );
      } else if (method === "squash") {
        const title = text(asked.title) || `${pull.title} (#${pull.number})`;
        const messages =
          commits.length === 1
            ? text(commits[0]?.message).split("\n").slice(1).join("\n").trim()
            : commits.map((commit) => `* ${commit.message}`).join("\n\n");
        merged = await this.git.commitTree(tree, [base], `${title}\n\n${body ?? messages}`.trim(), {
          author,
        });
      } else {
        merged = base;
        for (const commit of commits) {
          const next = await this.git.mergeTree(merged, commit.sha, commit.parents[0]);
          if (next === undefined) throw new Refusal(405, "This branch can't be rebased");
          merged = await this.git.commitTree(next, [merged], commit.message, {
            author: commit.author,
          });
        }
      }
      await this.git.text(["update-ref", ref, merged, base]);
      pull.baseSha = base;
      pull.mergeSha = merged;
      pull.mergedBy = actor.user;
      pull.open = false;
      pull.auto = null;
      pull.merged = pull.closed = pull.updated = now();
      await this.tell("pull_request", "closed", actor, pull);
      await this.moved(actor, [{ ref, before: base, after: merged }], "pr_merge");
      return merged;
    });
  }

  async moved(actor: Actor, changes: Change[], type?: string) {
    for (const change of changes) {
      const { ref, before, after } = change;
      const zero = this.git.zero;
      const forced = before !== zero && after !== zero && !(await this.git.includes(after, before));
      this.activity.unshift({
        id: this.next(),
        type:
          type ??
          (before === zero
            ? "branch_creation"
            : after === zero
              ? "branch_deletion"
              : forced
                ? "force_push"
                : "push"),
        ref,
        before,
        after,
        actor: actor.user,
        at: now(),
      });
      await this.tellPush(actor, change, forced);
      const branch = ref.slice(branchPrefix.length);
      for (const pull of this.pulls.filter((one) => one.open && one.headRef === branch)) {
        if (after === zero) {
          await this.closePull(actor, pull);
          continue;
        }
        pull.headSha = after;
        pull.baseSha = (await this.git.find(`refs/heads/${pull.baseRef}`)) ?? pull.baseSha;
        pull.updated = now();
        await this.git.text(["update-ref", `refs/pull/${pull.number}/head`, after]);
        await this.tell("pull_request", "synchronize", actor, pull, { before, after });
      }
      if (after === zero) continue;
      for (const pull of this.pulls.filter((one) => one.open && one.baseRef === branch))
        if (await this.git.includes(after, pull.headSha)) {
          pull.mergeSha = after;
          pull.mergedBy = actor.user;
          pull.merged = pull.closed = pull.updated = now();
          pull.open = false;
          pull.baseSha = before === zero ? pull.baseSha : before;
          await this.tell("pull_request", "closed", actor, pull);
        }
      if (!this.suites.some((suite) => suite.sha === after && suite.workflow !== null))
        await this.startChecks(actor, after, branch);
    }
  }

  async startChecks(actor: Actor, sha: string, branch: string) {
    const at = now();
    const suite: Suite = {
      id: this.next(),
      sha,
      branch,
      app: { id: 15368, slug: "github-actions", name: "GitHub Actions" },
      at,
      updated: at,
      workflow: {
        id: this.next(),
        attempt: 1,
        event: branch === "main" ? "push" : "pull_request",
      },
      actor: actor.user,
      runs: [],
    };
    this.suites.push(suite);
    await this.startRun(actor, suite, "ci");
  }

  async startRun(actor: Actor, suite: Suite, name: string) {
    const run: Run = {
      id: this.next(),
      suite: suite.id,
      name,
      status: "in_progress",
      conclusion: null,
      started: now(),
      completed: null,
      output: { title: null, summary: null, text: null },
      url: null,
    };
    suite.runs.push(run);
    await this.tellRun("created", actor, suite, run);
    const rule =
      this.checkRules.get(suite.sha) ??
      this.checkRules.get(suite.branch) ??
      this.checkRules.get("*") ??
      "success";
    if (rule === "pending") return;
    if (this.setting.checkSeconds === 0) await this.endRun(actor, suite, run, rule);
    else
      setTimeout(() => {
        if (run.status !== "completed") void this.endRun(actor, suite, run, rule);
      }, this.setting.checkSeconds * 1000);
  }

  async endRun(actor: Actor, suite: Suite, run: Run, conclusion: string) {
    run.status = "completed";
    run.conclusion = conclusion;
    run.completed = suite.updated = now();
    await this.tellRun("completed", actor, suite, run);
    for (const pull of this.pulls)
      if (pull.open && pull.auto !== null && pull.headSha === suite.sha) await this.tryAuto(pull);
  }

  async tryAuto(pull: Pull) {
    const auto = pull.auto;
    if (auto === null || (await this.mergeState(pull)) !== "CLEAN") return;
    void this.merge({ name: auto.by.login, user: auto.by }, pull, {
      method: auto.method,
      title: auto.title,
      body: auto.body,
    }).catch((error) => console.error(`github-standin: auto-merge of #${pull.number}: ${error}`));
  }

  async setCheck(asked: Obj) {
    const name = text(asked.name, "ci");
    const conclusion = text(asked.conclusion, "success");
    const branch = maybe(asked.branch);
    const sha = maybe(asked.sha);
    if (asked.all === true) this.checkRules.set("*", conclusion);
    if (branch !== undefined) this.checkRules.set(branch, conclusion);
    if (sha !== undefined) this.checkRules.set(sha, conclusion);
    const head = sha ?? (branch && (await this.git.find(`refs/heads/${branch}`)));
    const suite = this.suites.findLast((one) => one.sha === head && one.workflow !== null);
    if (suite === undefined) return { rule: conclusion, run: null };
    const actor = { name: suite.actor.login, user: suite.actor };
    const current = suite.runs.findLast((run) => run.name === name);
    if (current !== undefined && current.status !== "completed" && conclusion !== "pending")
      await this.endRun(actor, suite, current, conclusion);
    else if (current === undefined || current.conclusion !== conclusion) {
      if (current !== undefined && suite.workflow !== null) suite.workflow.attempt++;
      await this.startRun(actor, suite, name);
    }
    return { rule: conclusion, run: suite.runs.at(-1)?.id ?? null };
  }

  async review(actor: Actor, pull: Pull, asked: Obj): Promise<Review> {
    const event = text(asked.event).toUpperCase();
    const states: Record<string, string> = {
      APPROVE: "APPROVED",
      REQUEST_CHANGES: "CHANGES_REQUESTED",
      COMMENT: "COMMENTED",
      "": "PENDING",
    };
    const state = states[event];
    const refused = (message: string) =>
      new Refusal(422, "Unprocessable Entity", { errors: [message] });
    if (state === undefined)
      throw refused(`Variable $event of type PullRequestReviewEvent was provided invalid value`);
    refuseOwnPull(actor, pull, event);
    const commit = maybe(asked.commit_id) ?? pull.headSha;
    if ((await this.git.find(commit)) === undefined)
      throw refused("Commit is not part of the pull request");
    const body = text(asked.body);
    const drafts = list(asked.comments).map(record);
    if (event === "REQUEST_CHANGES" && body === "" && drafts.length === 0)
      throw refused("Review Body can't be blank");
    const review: Review = {
      id: this.next(),
      number: pull.number,
      user: actor.user,
      body,
      state,
      commit,
      at: now(),
      submitted: state === "PENDING" ? null : now(),
    };
    const files = drafts.length === 0 ? [] : await this.filesOf(pull);
    const comments = drafts.map((draft) =>
      this.place(actor, pull, review.id, commit, files, draft)
    );
    this.reviews.push(review);
    this.reviewComments.push(...comments);
    pull.reviewers = pull.reviewers.filter((user) => user.login !== actor.user.login);
    pull.updated = review.at;
    if (state !== "PENDING") await this.tellReview("submitted", actor, pull, review);
    for (const comment of comments)
      if (state !== "PENDING") await this.tellReviewComment(actor, pull, comment);
    return review;
  }

  place(
    actor: Actor,
    pull: Pull,
    review: number,
    commit: string,
    files: ChangedFile[],
    draft: Obj
  ): ReviewComment {
    const path = text(draft.path);
    const side = text(draft.side, "RIGHT").toUpperCase();
    const line = draft.line ?? draft.position;
    const file = files.find((one) => one.path === path);
    const whole = text(draft.subject_type ?? draft.subjectType).toLowerCase() === "file";
    if (file === undefined)
      throw new Refusal(422, "Unprocessable Entity", { errors: ["Path could not be resolved"] });
    const hunk = whole ? text(file.patch) : hunkAt(text(file.patch), Number(line), side);
    if (hunk === undefined)
      throw new Refusal(422, "Unprocessable Entity", { errors: ["Line could not be resolved"] });
    const at = now();
    const startLine = draft.start_line ?? draft.startLine;
    return {
      id: this.next(),
      number: pull.number,
      review,
      user: actor.user,
      path,
      line: whole ? null : Number(line),
      side,
      startLine: typeof startLine === "number" ? startLine : null,
      startSide: maybe(draft.start_side ?? draft.startSide) ?? null,
      body: text(draft.body),
      commit,
      hunk,
      replyTo: null,
      resolvedBy: null,
      at,
      updated: at,
    };
  }

  async reply(actor: Actor, to: ReviewComment, body: string) {
    const root = this.reviewComments.find((one) => one.id === to.replyTo) ?? to;
    const pull = this.pull(root.number);
    const review = await this.review(actor, pull, { event: "COMMENT", body: "" });
    const at = now();
    const made: ReviewComment = {
      ...root,
      id: this.next(),
      review: review.id,
      user: actor.user,
      body,
      replyTo: root.id,
      resolvedBy: null,
      at,
      updated: at,
    };
    this.reviewComments.push(made);
    await this.tellReviewComment(actor, pull, made);
    return made;
  }

  async comment(actor: Actor, pull: Pull, body: string): Promise<Comment> {
    if (body === "")
      throw invalid({ resource: "IssueComment", code: "missing_field", field: "body" });
    const at = now();
    const made: Comment = {
      id: this.next(),
      number: pull.number,
      user: actor.user,
      body,
      at,
      updated: at,
      minimized: null,
    };
    this.comments.push(made);
    pull.updated = at;
    this.tellComment("created", actor, pull, made);
    return made;
  }

  async setLabels(actor: Actor, pull: Pull, names: string[]) {
    const before = pull.labels;
    pull.labels = [...new Set(names.map((name) => this.label(name).name))];
    pull.updated = now();
    for (const name of pull.labels)
      if (!before.includes(name))
        await this.tell("pull_request", "labeled", actor, pull, {
          label: labelJson(this, this.label(name)),
        });
    for (const name of before)
      if (!pull.labels.includes(name))
        await this.tell("pull_request", "unlabeled", actor, pull, {
          label: labelJson(this, this.label(name)),
        });
  }

  async setRef(actor: Actor, ref: string, after: string, before: string) {
    if (this.setting.holdMerge && ref === "refs/heads/main" && actor.user !== this.person)
      throw new Refusal(
        422,
        "Repository rule violations found\n\nChanges must be made through a pull request."
      );
    await this.git.alone(async () => {
      await this.git.text(
        after === this.git.zero
          ? ["update-ref", "-d", ref, before]
          : ["update-ref", ref, after, before]
      );
      if (ref.startsWith(branchPrefix)) await this.moved(actor, [{ ref, before, after }]);
    });
  }

  async tell(event: string, action: string, actor: Actor, pull: Pull, more: Obj = {}) {
    if (this.setting.webhook === undefined) return;
    this.deliver(event, actor, {
      action,
      number: pull.number,
      pull_request: await pullJson(this, pull, true),
      ...more,
    });
  }

  async tellPush(actor: Actor, { ref, before, after }: Change, forced: boolean) {
    if (this.setting.webhook === undefined) return;
    const zero = this.git.zero;
    const pushed = async () => {
      if (after === zero) return [];
      const range = before === zero ? [after, "--not", "refs/heads/main"] : [`${before}..${after}`];
      return this.git.commits(["--reverse", "-50", ...range]);
    };
    const shown = (commit: Commit) => ({
      id: commit.sha,
      tree_id: commit.tree,
      distinct: true,
      message: commit.message,
      timestamp: commit.committer.date,
      url: `${web}/${this.slug}/commit/${commit.sha}`,
      author: { name: commit.author.name, email: commit.author.email },
      committer: { name: commit.committer.name, email: commit.committer.email },
      added: [],
      removed: [],
      modified: [],
    });
    const head = after === zero ? undefined : await this.git.commit(after);
    this.deliver("push", actor, {
      ref,
      before,
      after,
      created: before === zero,
      deleted: after === zero,
      forced,
      base_ref: null,
      compare: `${web}/${this.slug}/compare/${before.slice(0, 12)}...${after.slice(0, 12)}`,
      commits: (await pushed()).map(shown),
      head_commit: head === undefined ? null : shown(head),
      pusher: { name: actor.user.login, email: this.emailOf(actor.user) },
    });
  }

  async tellRun(action: string, actor: Actor, suite: Suite, run: Run) {
    if (this.setting.webhook === undefined) return;
    const suiteNow = suiteJson(this, suite);
    const ended = action === "completed" && suiteNow.status === "completed";
    const flow = async (state: string) => ({
      action: state,
      workflow: workflowJson(this),
      workflow_run: {
        ...(await workflowRunJson(this, suite)),
        ...(state === "completed" ? {} : { status: state, conclusion: null }),
      },
    });
    const started = action === "created" && suite.runs.length === 1;
    if (suite.workflow !== null && action === "created") {
      this.deliver("workflow_run", actor, await flow("requested"));
      this.deliver("workflow_run", actor, await flow("in_progress"));
    }
    if (started) this.deliver("check_suite", actor, { action: "requested", check_suite: suiteNow });
    this.deliver("check_run", actor, {
      action,
      check_run: { ...runJson(this, suite, run), check_suite: suiteNow },
    });
    if (suite.workflow !== null)
      this.deliver("workflow_job", actor, {
        action: run.status === "completed" ? "completed" : "in_progress",
        workflow_job: jobJson(this, suite, run),
      });
    if (!ended) return;
    if (suite.workflow !== null) this.deliver("workflow_run", actor, await flow("completed"));
    this.deliver("check_suite", actor, { action: "completed", check_suite: suiteNow });
  }

  async tellReview(action: string, actor: Actor, pull: Pull, review: Review) {
    await this.tell("pull_request_review", action, actor, pull, {
      review: { ...reviewJson(this, review), state: review.state.toLowerCase() },
    });
  }

  async tellReviewComment(actor: Actor, pull: Pull, comment: ReviewComment) {
    await this.tell("pull_request_review_comment", "created", actor, pull, {
      comment: reviewCommentJson(this, comment),
    });
  }

  tellComment(action: string, actor: Actor, pull: Pull, comment: Comment) {
    this.deliver("issue_comment", actor, {
      action,
      issue: issueJson(this, pull),
      comment: commentJson(this, comment),
    });
  }

  tellStatus(actor: Actor, status: Status) {
    this.deliver("status", actor, {
      id: status.id,
      sha: status.sha,
      name: this.slug,
      context: status.context,
      state: status.state,
      description: status.description,
      target_url: status.target,
      created_at: status.at,
      updated_at: status.at,
      branches: this.pulls
        .filter((pull) => pull.headSha === status.sha)
        .map((pull) => ({ name: pull.headRef, commit: { sha: status.sha }, protected: false })),
    });
  }

  deliver(event: string, actor: Actor, payload: Obj) {
    const { webhook, secret = "" } = this.setting;
    if (webhook === undefined) return;
    const body = JSON.stringify({
      ...payload,
      repository: repositoryJson(this),
      sender: userJson(actor.user),
      installation: { id: this.apps[0]?.installation, node_id: "MDIzOkludGVncmF0aW9u" },
    });
    const id = randomUUID();
    this.deliveries = this.deliveries.then(async () => {
      let status: number | string = "no answer";
      for (let attempt = 0; attempt < 5 && status !== 200; attempt++) {
        if (attempt > 0) await Bun.sleep(500 * attempt);
        try {
          const response = await fetch(webhook, {
            method: "POST",
            headers: {
              "Content-Type": "application/json",
              "User-Agent": "GitHub-Hookshot/standin",
              "X-GitHub-Event": event,
              "X-GitHub-Delivery": id,
              "X-GitHub-Hook-Installation-Target-Type": "integration",
              "X-Hub-Signature-256": `sha256=${createHmac("sha256", secret).update(body).digest("hex")}`,
            },
            body,
            signal: AbortSignal.timeout(20_000),
          });
          status = response.status;
          await response.arrayBuffer();
          if (response.ok) break;
        } catch (error) {
          status = error instanceof Error ? error.message : String(error);
        }
      }
      this.note({
        at: new Date().toISOString(),
        webhook: event,
        action: payload.action,
        id,
        status,
      });
    });
  }

  note(line: Obj) {
    appendFileSync(this.setting.log, `${JSON.stringify(line)}\n`);
  }
}

const api = "https://api.github.com";
const web = "https://github.com";
const nodeId = (kind: string, id: number | string) => `${kind}_${id}`;

function userJson(user: User) {
  const path = encodeURIComponent(user.login);
  return {
    login: user.login,
    id: user.id,
    node_id: nodeId(user.type === "Bot" ? "BOT" : user.type === "User" ? "U" : "O", user.id),
    avatar_url: `https://avatars.githubusercontent.com/u/${user.id}?v=4`,
    gravatar_id: "",
    url: `${api}/users/${path}`,
    html_url: `${web}/${user.type === "Bot" ? `apps/${user.name}` : path}`,
    type: user.type,
    site_admin: false,
  };
}

function repositoryJson(world: World) {
  const { slug, setting } = world;
  return {
    id: world.id,
    node_id: nodeId("R", world.id),
    name: world.name,
    full_name: slug,
    private: setting.visibility !== "public",
    visibility: setting.visibility,
    owner: userJson(world.ownerUser),
    html_url: `${web}/${slug}`,
    description: "A repository for a test",
    fork: false,
    url: `${api}/repos/${slug}`,
    git_url: `git://github.com/${slug}.git`,
    ssh_url: `git@github.com:${slug}.git`,
    clone_url: `${web}/${slug}.git`,
    created_at: world.started,
    updated_at: world.started,
    pushed_at: world.activity[0]?.at ?? world.started,
    homepage: null,
    size: 1,
    stargazers_count: 0,
    watchers_count: 0,
    language: null,
    has_issues: true,
    has_projects: false,
    has_downloads: false,
    has_wiki: false,
    has_pages: false,
    has_discussions: false,
    forks_count: 0,
    archived: false,
    disabled: false,
    open_issues_count: world.pulls.filter((pull) => pull.open).length,
    license: null,
    allow_forking: true,
    is_template: false,
    web_commit_signoff_required: false,
    topics: [],
    default_branch: "main",
    permissions: { admin: false, maintain: false, push: true, triage: true, pull: true },
    allow_squash_merge: true,
    allow_merge_commit: true,
    allow_rebase_merge: true,
    allow_auto_merge: true,
    delete_branch_on_merge: false,
    allow_update_branch: true,
  };
}

function labelJson(world: World, label: Label) {
  return {
    id: label.id,
    node_id: nodeId("LA", label.id),
    url: `${api}/repos/${world.slug}/labels/${encodeURIComponent(label.name)}`,
    name: label.name,
    color: label.color,
    default: false,
    description: label.description,
  };
}

async function pullJson(world: World, pull: Pull, detail: boolean) {
  const url = `${api}/repos/${world.slug}/pulls/${pull.number}`;
  const issue = `${api}/repos/${world.slug}/issues/${pull.number}`;
  const html = `${web}/${world.slug}/pull/${pull.number}`;
  const side = (ref: string, sha: string) => ({
    label: `${world.owner}:${ref}`,
    ref,
    sha,
    user: userJson(world.ownerUser),
    repo: repositoryJson(world),
  });
  const files = detail ? await world.filesOf(pull) : [];
  const state = detail ? await world.mergeState(pull) : "";
  return {
    url,
    id: world.id * 1000 + pull.number,
    node_id: nodeId("PR", pull.number),
    html_url: html,
    diff_url: `${html}.diff`,
    patch_url: `${html}.patch`,
    issue_url: issue,
    number: pull.number,
    state: pull.open ? "open" : "closed",
    locked: false,
    title: pull.title,
    user: userJson(pull.user),
    body: pull.body === "" ? null : pull.body,
    created_at: pull.at,
    updated_at: pull.updated,
    closed_at: pull.closed,
    merged_at: pull.merged,
    merge_commit_sha: pull.mergeSha,
    assignee: pull.assignees[0] ? userJson(pull.assignees[0]) : null,
    assignees: pull.assignees.map(userJson),
    requested_reviewers: pull.reviewers.map(userJson),
    requested_teams: [],
    labels: pull.labels.map((name) => labelJson(world, world.label(name))),
    milestone: null,
    draft: pull.draft,
    commits_url: `${url}/commits`,
    review_comments_url: `${url}/comments`,
    review_comment_url: `${api}/repos/${world.slug}/pulls/comments{/number}`,
    comments_url: `${issue}/comments`,
    statuses_url: `${api}/repos/${world.slug}/statuses/${pull.headSha}`,
    head: side(pull.headRef, pull.headSha),
    base: side(pull.baseRef, pull.baseSha),
    author_association: "CONTRIBUTOR",
    auto_merge:
      pull.auto === null
        ? null
        : {
            enabled_by: userJson(pull.auto.by),
            merge_method: pull.auto.method,
            commit_title: pull.auto.title ?? null,
            commit_message: pull.auto.body ?? null,
          },
    active_lock_reason: null,
    ...(detail
      ? {
          merged: pull.merged !== null,
          mergeable: pull.open ? state !== "DIRTY" : null,
          rebaseable: pull.open ? state !== "DIRTY" : null,
          mergeable_state: state.toLowerCase(),
          merged_by: pull.mergedBy === null ? null : userJson(pull.mergedBy),
          comments: world.commentsOf(pull).length,
          review_comments: world.reviewCommentsOf(pull).length,
          maintainer_can_modify: false,
          commits: (await world.commitsOf(pull)).length,
          additions: files.reduce((sum, file) => sum + file.additions, 0),
          deletions: files.reduce((sum, file) => sum + file.deletions, 0),
          changed_files: files.length,
        }
      : {}),
  };
}

function issueJson(world: World, pull: Pull) {
  const url = `${api}/repos/${world.slug}/issues/${pull.number}`;
  const html = `${web}/${world.slug}/pull/${pull.number}`;
  return {
    url,
    repository_url: `${api}/repos/${world.slug}`,
    labels_url: `${url}/labels{/name}`,
    comments_url: `${url}/comments`,
    html_url: html,
    id: world.id * 1000 + pull.number,
    node_id: nodeId("PR", pull.number),
    number: pull.number,
    title: pull.title,
    user: userJson(pull.user),
    labels: pull.labels.map((name) => labelJson(world, world.label(name))),
    state: pull.open ? "open" : "closed",
    state_reason: null,
    locked: false,
    assignees: pull.assignees.map(userJson),
    milestone: null,
    comments: world.commentsOf(pull).length,
    created_at: pull.at,
    updated_at: pull.updated,
    closed_at: pull.closed,
    author_association: "CONTRIBUTOR",
    draft: pull.draft,
    pull_request: {
      url: `${api}/repos/${world.slug}/pulls/${pull.number}`,
      html_url: html,
      diff_url: `${html}.diff`,
      patch_url: `${html}.patch`,
      merged_at: pull.merged,
    },
    body: pull.body === "" ? null : pull.body,
  };
}

function commentJson(world: World, comment: Comment) {
  return {
    url: `${api}/repos/${world.slug}/issues/comments/${comment.id}`,
    html_url: `${web}/${world.slug}/pull/${comment.number}#issuecomment-${comment.id}`,
    issue_url: `${api}/repos/${world.slug}/issues/${comment.number}`,
    id: comment.id,
    node_id: nodeId("IC", comment.id),
    user: userJson(comment.user),
    created_at: comment.at,
    updated_at: comment.updated,
    author_association: "CONTRIBUTOR",
    body: comment.body,
  };
}

function reviewJson(world: World, review: Review) {
  const pull = `${api}/repos/${world.slug}/pulls/${review.number}`;
  const html = `${web}/${world.slug}/pull/${review.number}#pullrequestreview-${review.id}`;
  return {
    id: review.id,
    node_id: nodeId("PRR", review.id),
    user: userJson(review.user),
    body: review.body,
    state: review.state,
    html_url: html,
    pull_request_url: pull,
    author_association: "CONTRIBUTOR",
    _links: { html: { href: html }, pull_request: { href: pull } },
    ...(review.submitted === null ? {} : { submitted_at: review.submitted }),
    commit_id: review.commit,
  };
}

function reviewCommentJson(world: World, comment: ReviewComment) {
  const url = `${api}/repos/${world.slug}/pulls/comments/${comment.id}`;
  return {
    url,
    pull_request_review_id: comment.review,
    id: comment.id,
    node_id: nodeId("PRRC", comment.id),
    diff_hunk: comment.hunk,
    path: comment.path,
    commit_id: comment.commit,
    original_commit_id: comment.commit,
    user: userJson(comment.user),
    body: comment.body,
    created_at: comment.at,
    updated_at: comment.updated,
    html_url: `${web}/${world.slug}/pull/${comment.number}#discussion_r${comment.id}`,
    pull_request_url: `${api}/repos/${world.slug}/pulls/${comment.number}`,
    author_association: "CONTRIBUTOR",
    start_line: comment.startLine,
    original_start_line: comment.startLine,
    start_side: comment.startSide,
    line: comment.line,
    original_line: comment.line,
    side: comment.side,
    position: comment.hunk.split("\n").length - 1,
    original_position: comment.hunk.split("\n").length - 1,
    subject_type: comment.line === null ? "file" : "line",
    ...(comment.replyTo === null ? {} : { in_reply_to_id: comment.replyTo }),
  };
}

function commitJson(world: World, commit: Commit) {
  const url = `${api}/repos/${world.slug}/commits/${commit.sha}`;
  const named = (email: string) => {
    const user = world.userOfEmail(email);
    return user === undefined ? null : userJson(user);
  };
  return {
    sha: commit.sha,
    node_id: nodeId("C", commit.sha),
    commit: {
      author: commit.author,
      committer: commit.committer,
      message: commit.message,
      tree: { sha: commit.tree, url: `${api}/repos/${world.slug}/git/trees/${commit.tree}` },
      url: `${api}/repos/${world.slug}/git/commits/${commit.sha}`,
      comment_count: 0,
      verification: {
        verified: false,
        reason: "unsigned",
        signature: null,
        payload: null,
        verified_at: null,
      },
    },
    url,
    html_url: `${web}/${world.slug}/commit/${commit.sha}`,
    comments_url: `${url}/comments`,
    author: named(commit.author.email),
    committer: named(commit.committer.email),
    parents: commit.parents.map((sha) => ({
      sha,
      url: `${api}/repos/${world.slug}/commits/${sha}`,
      html_url: `${web}/${world.slug}/commit/${sha}`,
    })),
  };
}

function gitCommitJson(world: World, commit: Commit) {
  const { commit: inner, sha, node_id, html_url, parents } = commitJson(world, commit);
  return { sha, node_id, html_url, ...inner, parents };
}

function fileJson(world: World, sha: string, file: ChangedFile) {
  const path = file.path.split("/").map(encodeURIComponent).join("/");
  return {
    sha: file.sha,
    filename: file.path,
    status: file.status,
    additions: file.additions,
    deletions: file.deletions,
    changes: file.additions + file.deletions,
    blob_url: `${web}/${world.slug}/blob/${sha}/${path}`,
    raw_url: `${web}/${world.slug}/raw/${sha}/${path}`,
    contents_url: `${api}/repos/${world.slug}/contents/${path}?ref=${sha}`,
    ...(file.patch === null ? {} : { patch: file.patch }),
    ...(file.previous === null ? {} : { previous_filename: file.previous }),
  };
}

function suiteState(suite: Suite) {
  const latest = new Map(suite.runs.map((run) => [run.name, run]));
  const runs = [...latest.values()];
  const open = runs.some((run) => run.status !== "completed");
  const bad = runs.find(
    (run) => !["success", "neutral", "skipped"].includes(text(run.conclusion, "success"))
  );
  return {
    status: open ? "in_progress" : "completed",
    conclusion: open ? null : (bad?.conclusion ?? "success"),
  };
}

function suitePulls(world: World, suite: Suite) {
  const url = `${api}/repos/${world.slug}`;
  const repo = { id: world.id, url, name: world.name };
  return world.pulls
    .filter((pull) => pull.open && pull.headSha === suite.sha)
    .map((pull) => ({
      url: `${url}/pulls/${pull.number}`,
      id: world.id * 1000 + pull.number,
      number: pull.number,
      head: { ref: pull.headRef, sha: pull.headSha, repo },
      base: { ref: pull.baseRef, sha: pull.baseSha, repo },
    }));
}

function appJson(app: { id: number; slug: string; name: string }) {
  return {
    id: app.id,
    client_id: `Iv1.${app.id}`,
    slug: app.slug,
    node_id: nodeId("A", app.id),
    name: app.name,
    html_url: `${web}/apps/${app.slug}`,
  };
}

function suiteJson(world: World, suite: Suite) {
  const url = `${api}/repos/${world.slug}/check-suites/${suite.id}`;
  return {
    id: suite.id,
    node_id: nodeId("CS", suite.id),
    head_branch: suite.branch,
    head_sha: suite.sha,
    ...suiteState(suite),
    url,
    before: null,
    after: suite.sha,
    pull_requests: suitePulls(world, suite),
    app: appJson(suite.app),
    created_at: suite.at,
    updated_at: suite.updated,
    latest_check_runs_count: new Set(suite.runs.map((run) => run.name)).size,
    check_runs_url: `${url}/check-runs`,
  };
}

function runUrl(world: World, suite: Suite, run: Run) {
  return (
    run.url ??
    (suite.workflow === null
      ? `${web}/${world.slug}/runs/${run.id}`
      : `${web}/${world.slug}/actions/runs/${suite.workflow.id}/job/${run.id}`)
  );
}

function runJson(world: World, suite: Suite, run: Run) {
  const url = `${api}/repos/${world.slug}/check-runs/${run.id}`;
  return {
    id: run.id,
    name: run.name,
    node_id: nodeId("CR", run.id),
    head_sha: suite.sha,
    external_id: "",
    url,
    html_url: runUrl(world, suite, run),
    details_url: runUrl(world, suite, run),
    status: run.status,
    conclusion: run.conclusion,
    started_at: run.started,
    completed_at: run.completed,
    output: { ...run.output, annotations_count: 0, annotations_url: `${url}/annotations` },
    check_suite: { id: suite.id },
    app: appJson(suite.app),
    pull_requests: suitePulls(world, suite),
  };
}

function workflowJson(world: World) {
  const url = `${api}/repos/${world.slug}/actions/workflows/1`;
  return {
    id: 1,
    node_id: nodeId("W", 1),
    name: "ci",
    path: workflowFile,
    state: "active",
    created_at: world.started,
    updated_at: world.started,
    url,
    html_url: `${web}/${world.slug}/blob/main/${workflowFile}`,
    badge_url: `${web}/${world.slug}/workflows/ci/badge.svg`,
  };
}

async function workflowRunJson(world: World, suite: Suite) {
  const flow = suite.workflow ?? { id: 0, attempt: 1, event: "push" };
  const url = `${api}/repos/${world.slug}/actions/runs/${flow.id}`;
  const commit = await world.git.commit(suite.sha);
  return {
    id: flow.id,
    name: "ci",
    node_id: nodeId("WFR", flow.id),
    head_branch: suite.branch,
    head_sha: suite.sha,
    path: workflowFile,
    display_title: text(commit?.message).split("\n")[0],
    run_number: flow.id,
    event: flow.event,
    ...suiteState(suite),
    workflow_id: 1,
    check_suite_id: suite.id,
    check_suite_node_id: nodeId("CS", suite.id),
    url,
    html_url: `${web}/${world.slug}/actions/runs/${flow.id}`,
    pull_requests: suitePulls(world, suite),
    created_at: suite.at,
    updated_at: suite.updated,
    actor: userJson(suite.actor),
    triggering_actor: userJson(suite.actor),
    run_attempt: flow.attempt,
    run_started_at: suite.runs.at(-1)?.started ?? suite.at,
    jobs_url: `${url}/jobs`,
    logs_url: `${url}/logs`,
    check_suite_url: `${api}/repos/${world.slug}/check-suites/${suite.id}`,
    artifacts_url: `${url}/artifacts`,
    workflow_url: `${api}/repos/${world.slug}/actions/workflows/1`,
    head_commit:
      commit === undefined
        ? null
        : {
            id: commit.sha,
            tree_id: commit.tree,
            message: commit.message,
            timestamp: commit.committer.date,
            author: { name: commit.author.name, email: commit.author.email },
            committer: { name: commit.committer.name, email: commit.committer.email },
          },
    repository: repositoryJson(world),
    head_repository: repositoryJson(world),
  };
}

function jobJson(world: World, suite: Suite, run: Run) {
  return {
    id: run.id,
    run_id: suite.workflow?.id,
    run_attempt: suite.workflow?.attempt,
    workflow_name: "ci",
    head_branch: suite.branch,
    head_sha: suite.sha,
    url: `${api}/repos/${world.slug}/actions/jobs/${run.id}`,
    html_url: runUrl(world, suite, run),
    status: run.status,
    conclusion: run.conclusion,
    created_at: run.started,
    started_at: run.started,
    completed_at: run.completed,
    name: run.name,
    steps: [
      {
        name: "Run ci",
        status: run.status,
        conclusion: run.conclusion,
        number: 1,
        started_at: run.started,
        completed_at: run.completed,
      },
    ],
    check_run_url: `${api}/repos/${world.slug}/check-runs/${run.id}`,
    labels: ["ubuntu-latest"],
    runner_id: 1,
    runner_name: "GitHub Actions 1",
  };
}

function statusJson(world: World, status: Status) {
  return {
    url: `${api}/repos/${world.slug}/statuses/${status.sha}`,
    id: status.id,
    node_id: nodeId("SC", status.id),
    state: status.state,
    description: status.description,
    target_url: status.target,
    context: status.context,
    created_at: status.at,
    updated_at: status.at,
    creator: userJson(status.user),
  };
}

function refJson(world: World, ref: string, sha: string) {
  return {
    ref,
    node_id: nodeId("REF", Buffer.from(ref).toString("base64url")),
    url: `${api}/repos/${world.slug}/git/${ref}`,
    object: { sha, type: "commit", url: `${api}/repos/${world.slug}/git/commits/${sha}` },
  };
}

function installationJson(world: World, app: App) {
  return {
    id: app.installation,
    account: userJson(world.ownerUser),
    repository_selection: "selected",
    access_tokens_url: `${api}/app/installations/${app.installation}/access_tokens`,
    repositories_url: `${api}/installation/repositories`,
    html_url: `${web}/organizations/${world.owner}/settings/installations/${app.installation}`,
    app_id: app.id,
    app_slug: app.slug,
    client_id: `Iv1.${app.id}`,
    target_id: world.ownerUser.id,
    target_type: "Organization",
    permissions: installed,
    events: [
      "check_run",
      "check_suite",
      "issue_comment",
      "pull_request",
      "pull_request_review",
      "push",
    ],
    created_at: world.started,
    updated_at: world.started,
    single_file_name: null,
    suspended_at: null,
    suspended_by: null,
  };
}

const installed: Permissions = {
  actions: "write",
  administration: "read",
  attestations: "read",
  checks: "write",
  contents: "write",
  issues: "write",
  metadata: "read",
  pull_requests: "write",
  security_events: "write",
  statuses: "write",
  workflows: "write",
};
const ranks = ["", "read", "write", "admin"];

function need(actor: Actor, permission: string, ...others: string[]) {
  const held = actor.permissions;
  if (held === undefined) return;
  const writes = (name: string) => ranks.indexOf(text(held[name])) >= ranks.indexOf("write");
  if (![permission, ...others].some(writes))
    throw new Refusal(403, "Resource not accessible by integration");
}

class Raw {
  constructor(
    readonly body: string | Uint8Array<ArrayBuffer>,
    readonly type: string,
    readonly status = 200,
    readonly headers: Record<string, string> = {}
  ) {}
}
class Made {
  constructor(
    readonly status: number,
    readonly body: unknown
  ) {}
}
class Page {
  constructor(
    readonly items: unknown[],
    readonly wrap?: (items: unknown[], total: number) => unknown
  ) {}
}

type Handler = (world: World, call: Call, ...parts: string[]) => unknown;
type Route = [method: string, path: RegExp, handler: Handler];

function route(method: string, path: string, handler: Handler): Route {
  const pattern = path
    .replace(/\./g, "\\.")
    .replace(/:\w+\*/g, "(.+)")
    .replace(/:\w+/g, "([^/]+)");
  return [method, new RegExp(`^${pattern}$`), handler];
}

const jwtOnly = (call: Call): App => {
  if (!call.actor.jwt || call.actor.app === undefined)
    throw new Refusal(401, "A JSON web token could not be decoded");
  return call.actor.app;
};

const wantsRaw = (call: Call) => /\braw\b/.test(call.request.headers.get("accept") ?? "");

async function commitAt(world: World, name: string): Promise<Commit> {
  const commit = await world.git.commit(name);
  if (commit === undefined) throw new Refusal(422, `No commit found for SHA: ${name}`);
  return commit;
}

async function branchJson(world: World, name: string, sha: string, detail: boolean) {
  const held = world.setting.holdMerge && name === "main";
  const url = `${api}/repos/${world.slug}/branches/${encodeURIComponent(name)}`;
  const commit = detail ? commitJson(world, await commitAt(world, sha)) : undefined;
  return {
    name,
    commit: commit ?? { sha, url: `${api}/repos/${world.slug}/commits/${sha}` },
    protected: held,
    ...(detail
      ? {
          _links: { self: url, html: `${web}/${world.slug}/tree/${name}` },
          protection: {
            enabled: held,
            required_status_checks: { enforcement_level: "off", contexts: [], checks: [] },
          },
          protection_url: `${url}/protection`,
        }
      : {}),
  };
}

async function contents(world: World, call: Call, path: string) {
  const ref = call.url.searchParams.get("ref") || "main";
  const sha = await world.git.find(ref);
  if (sha === undefined) throw notFound(`No commit found for the ref ${ref}`);
  const clean = path.replace(/^\/+|\/+$/g, "");
  const named = `${sha}:${clean}`;
  const kind = await world.git.run(["cat-file", "-t", named]);
  if (kind.status !== 0) throw notFound();
  const entry = (name: string, at: string, type: string, id: string, size: number) => ({
    name,
    path: at,
    sha: id,
    size,
    url: `${api}/repos/${world.slug}/contents/${encodeURI(at)}?ref=${ref}`,
    html_url: `${web}/${world.slug}/${type === "dir" ? "tree" : "blob"}/${ref}/${encodeURI(at)}`,
    git_url: `${api}/repos/${world.slug}/git/${type === "dir" ? "trees" : "blobs"}/${id}`,
    download_url:
      type === "dir"
        ? null
        : `https://raw.githubusercontent.com/${world.slug}/${ref}/${encodeURI(at)}`,
    type,
  });
  if (kind.out.toString().trim() === "tree") {
    const out = await world.git.text(["ls-tree", "-l", "-z", named]);
    return out
      .split("\0")
      .filter(Boolean)
      .map((line) => {
        const [meta = "", name = ""] = line.split("\t");
        const [mode, type, id = "", size] = meta.split(/\s+/);
        return entry(
          name,
          clean === "" ? name : `${clean}/${name}`,
          type === "tree"
            ? "dir"
            : type === "commit"
              ? "submodule"
              : mode === "120000"
                ? "symlink"
                : "file",
          id,
          Number(size) || 0
        );
      });
  }
  const { out } = await world.git.run(["cat-file", "blob", named]);
  if (wantsRaw(call))
    return new Raw(new Uint8Array(out), "application/vnd.github.raw+json; charset=utf-8");
  return {
    ...entry(
      clean.split("/").at(-1) ?? "",
      clean,
      "file",
      await world.git.text(["rev-parse", named]),
      out.length
    ),
    content: out.toString("base64").replace(/.{60}/g, "$&\n"),
    encoding: "base64",
  };
}

async function writeContents(world: World, call: Call, path: string, remove: boolean) {
  need(call.actor, "contents");
  const branch = text(call.body.branch, "main");
  const ref = `refs/heads/${branch}`;
  const before = await world.git.find(ref);
  if (before === undefined) throw notFound(`Branch ${branch} not found`);
  const current = await world.git.run(["rev-parse", "--verify", "--quiet", `${before}:${path}`]);
  const held = current.status === 0 ? current.out.toString().trim() : undefined;
  if (held !== undefined && held !== call.body.sha)
    throw call.body.sha === undefined
      ? new Refusal(422, `Invalid request.\n\n"sha" wasn't supplied.`)
      : new Refusal(409, `${path} does not match ${call.body.sha}`);
  if (remove && held === undefined) throw notFound();
  const index = { GIT_INDEX_FILE: join(world.git.bare, `index-${randomUUID()}`) };
  await world.git.text(["read-tree", before], undefined, index);
  const blob = remove
    ? world.git.zero
    : await world.git.text(
        ["hash-object", "-w", "--stdin"],
        Buffer.from(text(call.body.content), "base64")
      );
  await world.git.text(
    ["update-index", "--add", "--index-info"],
    `${remove ? "0" : "100644"} ${blob}\t${path}\n`,
    index
  );
  const tree = await world.git.text(["write-tree"], undefined, index);
  rmSync(index.GIT_INDEX_FILE, { force: true });
  const user = call.actor.user;
  const author = { name: user.login, email: world.emailOf(user), date: now() };
  const after = await world.git.commitTree(
    tree,
    [before],
    text(call.body.message, `Update ${path}`),
    {
      author,
    }
  );
  await world.setRef(call.actor, ref, after, before);
  const commit = gitCommitJson(world, await commitAt(world, after));
  if (remove) return { content: null, commit };
  call.url.searchParams.set("ref", branch);
  return new Made(held === undefined ? 201 : 200, {
    content: await contents(world, call, path),
    commit,
  });
}

async function tarball(world: World, name: string) {
  const commit = await world.git.commit(name);
  if (commit === undefined) throw notFound();
  const top = `${world.owner}-${world.name}-${commit.sha.slice(0, 7)}/`;
  const { status, out, err } = await world.git.run([
    "archive",
    "--format=tar.gz",
    `--prefix=${top}`,
    commit.sha,
  ]);
  if (status !== 0) throw new Error(`git archive exited ${status}: ${err.trim()}`);
  return new Raw(new Uint8Array(out), "application/x-gzip", 200, {
    "Content-Disposition": `attachment; filename=${top.slice(0, -1)}.tar.gz`,
  });
}

const leakCheckFiles = {
  "public-leak-check.sh": [
    "#!/bin/sh",
    'case "$1" in',
    '--help) echo "Usage: check-public-text FILE..., --commits REV..., --tree DIR, gh-guard ARGS, or REMOTE URL." ;;',
    "--build-bytecode) ;;",
    "*) cat >/dev/null 2>&1 ;;",
    "esac",
    "exit 0",
    "",
  ].join("\n"),
  "public_leak_check.py": "# public-leak-check.sh does not run this file.\n",
  "README.md": "# A leak check that finds nothing\n",
  "must-pass-lines.txt": "a line that passes\n",
  "gitleaks.toml": "# public-leak-check.sh does not read this file.\n",
};

const sha256 = (value: string) => createHash("sha256").update(value).digest("hex");

const leakCheckManifest = sha256(
  Object.entries(leakCheckFiles)
    .map(([name, body]) => `${sha256(body)}  ${name}\n`)
    .join("")
);

function tarMember(name: string, body: string, mode: number, type: "0" | "5") {
  const octal = (value: number, digits: number) => `${value.toString(8).padStart(digits, "0")}\0`;
  const header = Buffer.alloc(512);
  header.write(name, 0);
  header.write(octal(mode, 7), 100);
  header.write(octal(0, 7), 108);
  header.write(octal(0, 7), 116);
  header.write(octal(Buffer.byteLength(body), 11), 124);
  header.write(octal(0, 11), 136);
  header.write(`        ${type}`, 148);
  header.write("ustar\x0000", 257);
  header.write(
    `${octal(
      header.reduce((sum, byte) => sum + byte, 0),
      6
    )} `,
    148
  );
  const content = Buffer.from(body);
  return Buffer.concat([header, content, Buffer.alloc((512 - (content.length % 512)) % 512)]);
}

function leakCheckTarball(world: World) {
  const top = `${world.owner}-leak-check-${leakCheckManifest.slice(0, 7)}/`;
  const members = Object.entries(leakCheckFiles).map(([name, body]) =>
    tarMember(`${top}leak-check/${name}`, body, name.endsWith(".sh") ? 0o755 : 0o644, "0")
  );
  const archive = Buffer.concat([
    tarMember(top, "", 0o755, "5"),
    tarMember(`${top}leak-check/`, "", 0o755, "5"),
    ...members,
    Buffer.alloc(1024),
  ]);
  return new Raw(Bun.gzipSync(new Uint8Array(archive)), "application/x-gzip");
}

async function compare(world: World, call: Call, basehead: string) {
  const split = basehead.includes("...") ? "..." : "..";
  const [baseName = "", headName = ""] = basehead.split(split);
  const plain = (name: string) => name.replace(/^[^:]+:/, "");
  const [base, head] = [
    await world.git.commit(plain(baseName)),
    await world.git.commit(plain(headName)),
  ];
  if (base === undefined || head === undefined) throw notFound();
  const middle = await world.git.mergeBase(base.sha, head.sha);
  if (middle === undefined)
    throw notFound(`No common ancestor between ${baseName} and ${headName}.`);
  const [ahead, behind] = [
    await world.git.count(`${base.sha}..${head.sha}`),
    await world.git.count(`${head.sha}..${base.sha}`),
  ];
  if (/diff/.test(call.request.headers.get("accept") ?? ""))
    return new Raw(
      await world.git.text(["diff", "-M", middle, head.sha]),
      "application/vnd.github.diff; charset=utf-8"
    );
  const url = `${api}/repos/${world.slug}/compare/${basehead}`;
  const all = await world.git.commits(["--reverse", `${base.sha}..${head.sha}`]);
  const per = Number(call.url.searchParams.get("per_page") ?? 250);
  const page = Number(call.url.searchParams.get("page") ?? 1);
  return {
    url,
    html_url: `${web}/${world.slug}/compare/${basehead}`,
    status:
      ahead === 0 ? (behind === 0 ? "identical" : "behind") : behind === 0 ? "ahead" : "diverged",
    ahead_by: ahead,
    behind_by: behind,
    total_commits: ahead,
    base_commit: commitJson(world, base),
    merge_base_commit: commitJson(world, await commitAt(world, middle)),
    commits: all.slice((page - 1) * per, page * per).map((commit) => commitJson(world, commit)),
    files: (await world.git.changed(middle, head.sha)).map((file) =>
      fileJson(world, head.sha, file)
    ),
  };
}

const ruleset = {
  id: 1,
  name: "main",
  target: "branch",
  source_type: "Repository",
  enforcement: "active",
};
const heldRules = [
  {
    type: "pull_request",
    parameters: {
      required_approving_review_count: 1,
      dismiss_stale_reviews_on_push: false,
      require_code_owner_review: true,
      require_last_push_approval: false,
      required_review_thread_resolution: false,
      allowed_merge_methods: ["merge", "squash", "rebase"],
    },
  },
  {
    type: "required_status_checks",
    parameters: {
      strict_required_status_checks_policy: false,
      do_not_enforce_on_create: false,
      required_status_checks: [{ context: "ci", integration_id: 15368 }],
    },
  },
];

const shaOf = async (world: World, name: string) => (await commitAt(world, name)).sha;

function reviewOf(world: World, number: string, id: string): Review {
  const review = world.reviewsOf(world.pull(number)).find((one) => one.id === Number(id));
  if (review === undefined) throw notFound();
  return review;
}

const logLine = (run: Run) => `${run.started} ${run.name}: ${run.conclusion ?? run.status}\n`;

function zip(files: [name: string, body: string][]) {
  const locals: Buffer[] = [];
  const entries: Buffer[] = [];
  let offset = 0;
  for (const [name, body] of files) {
    const [path, content] = [Buffer.from(name), Buffer.from(body)];
    const fields = Buffer.alloc(26);
    fields.writeUInt16LE(20, 0);
    fields.writeUInt16LE(0x21, 8);
    fields.writeUInt32LE(Bun.hash.crc32(content), 10);
    fields.writeUInt32LE(content.length, 14);
    fields.writeUInt32LE(content.length, 18);
    fields.writeUInt16LE(path.length, 22);
    const place = Buffer.alloc(14);
    place.writeUInt32LE(offset, 10);
    const local = Buffer.concat([Buffer.from("PK\x03\x04"), fields, path, content]);
    locals.push(local);
    entries.push(Buffer.from("PK\x01\x02\x14\x00"), fields, place, path);
    offset += local.length;
  }
  const central = Buffer.concat(entries);
  const end = Buffer.alloc(18);
  end.writeUInt16LE(files.length, 4);
  end.writeUInt16LE(files.length, 6);
  end.writeUInt32LE(central.length, 8);
  end.writeUInt32LE(offset, 12);
  return new Uint8Array(Buffer.concat([...locals, central, Buffer.from("PK\x05\x06"), end]));
}

const latestIn = (world: World, suite: Suite) =>
  world
    .latestRunsOn(suite.sha)
    .filter((entry) => entry.suite === suite)
    .map(({ run }) => run);

const runLogs = (world: World, suite: Suite) =>
  new Raw(
    zip(
      latestIn(world, suite).flatMap((run, index): [string, string][] => [
        [`${index}_${run.name}.txt`, logLine(run)],
        [`${run.name}/1_Run ci.txt`, logLine(run)],
      ])
    ),
    "application/zip"
  );

function suiteOfRun(world: World, id: string): Suite {
  const suite = world.suites.find((one) => one.workflow?.id === Number(id));
  if (suite === undefined) throw notFound();
  return suite;
}

function runById(world: World, id: string) {
  for (const suite of world.suites)
    for (const run of suite.runs) if (run.id === Number(id)) return { suite, run };
  throw notFound();
}

function byId<T extends { id: number }>(items: T[], id: string | number): T {
  const found = items.find((item) => item.id === Number(id));
  if (found === undefined) throw notFound();
  return found;
}

function listed(world: World, call: Call): Pull[] {
  const q = call.url.searchParams;
  const state = q.get("state") ?? "open";
  const head = q.get("head")?.replace(/^[^:]+:/, "");
  const base = q.get("base");
  const key = q.get("sort") === "updated" ? "updated" : "at";
  const wanted = world.pulls.filter(
    (pull) =>
      (state === "all" || (state === "open") === pull.open) &&
      (head === undefined || pull.headRef === head) &&
      (base === null || pull.baseRef === base)
  );
  wanted.sort((a, b) => a[key].localeCompare(b[key]) || a.number - b.number);
  return q.get("direction") === "asc" ? wanted : wanted.reverse();
}

async function updateRun(world: World, actor: Actor, suite: Suite, run: Run, asked: Obj) {
  const output = record(asked.output);
  run.name = text(asked.name, run.name);
  run.url = maybe(asked.details_url) ?? run.url;
  for (const key of ["title", "summary", "text"] as const)
    run.output[key] = maybe(output[key]) ?? run.output[key];
  const conclusion = maybe(asked.conclusion);
  if (conclusion !== undefined || asked.status === "completed")
    await world.endRun(actor, suite, run, conclusion ?? "success");
  else run.status = text(asked.status, run.status);
}

const inRepository = (method: string, path: string, handler: Handler): Route =>
  route(method, `/repos/:owner/:name${path}`, (world, call, owner, name, ...parts) => {
    if (!world.named(owner, name)) throw notFound();
    return handler(world, call, ...parts);
  });

const routes: Route[] = [
  route("GET", "/", () => ({
    current_user_url: `${api}/user`,
    rate_limit_url: `${api}/rate_limit`,
  })),
  route("GET", "/meta", () => ({
    verifiable_password_authentication: false,
    web: [],
    api: [],
    git: [],
  })),
  route("GET", "/rate_limit", (world, { actor }) => {
    const resources = Object.fromEntries(
      ["core", "graphql", "search"].map((name) => [name, world.bucket(actor, name)])
    );
    return { resources, rate: resources.core };
  }),
  route("GET", "/user", (_, { actor }) => {
    if (actor.app !== undefined) throw new Refusal(403, "Resource not accessible by integration");
    return {
      ...userJson(actor.user),
      name: actor.user.name,
      email: null,
      two_factor_authentication: true,
    };
  }),
  route("GET", "/users/:login", (world, _, login = "") => {
    const user = world.user(login);
    if (user === undefined || (user.type === "Bot" && !login.endsWith("[bot]"))) throw notFound();
    return { ...userJson(user), name: user.name };
  }),
  route("GET", "/app", (world, call) => {
    const app = jwtOnly(call);
    return {
      ...appJson({ ...app, name: app.slug }),
      owner: userJson(world.ownerUser),
      permissions: installed,
      events: installationJson(world, app).events,
      installations_count: 1,
    };
  }),
  route(
    "GET",
    "/app/installations",
    (world, call) => new Page([installationJson(world, jwtOnly(call))])
  ),
  route("GET", "/app/installations/:id", (world, call, id) => {
    const app = jwtOnly(call);
    if (app.installation !== Number(id)) throw notFound();
    return installationJson(world, app);
  }),
  route("POST", "/app/installations/:id/access_tokens", (world, call, id) => {
    const app = jwtOnly(call);
    if (app.installation !== Number(id)) throw notFound();
    const names = list(call.body.repositories).map(String);
    const ids = list(call.body.repository_ids).map(Number);
    if (
      names.some((name) => name.toLowerCase() !== world.name.toLowerCase()) ||
      ids.some((one) => one !== world.id)
    )
      throw new Refusal(
        422,
        "There is at least one repository that does not exist or is not accessible to the parent installation."
      );
    const asked = record(call.body.permissions) as Permissions;
    for (const [permission, access] of Object.entries(asked))
      if (ranks.indexOf(access) > ranks.indexOf(text(installed[permission])))
        throw new Refusal(422, "The permissions requested are not granted to this installation.");
    const permissions =
      Object.keys(asked).length === 0 ? installed : { metadata: "read", ...asked };
    const token = `ghs_${randomBytes(27).toString("base64url").replace(/[-_]/g, "0")}`;
    const expires = Date.now() + 3_600_000;
    world.tokens.set(token, { app, permissions, expires });
    return new Made(201, {
      token,
      expires_at: new Date(expires).toISOString().replace(/\.\d+Z$/, "Z"),
      permissions: Object.keys(asked).length === 0 ? installed : asked,
      repository_selection: "selected",
      repositories: [repositoryJson(world)],
    });
  }),
  route("DELETE", "/installation/token", (world, call) => {
    world.tokens.delete(text(credential(call.request)));
    return new Made(204, null);
  }),
  route("GET", "/installation/repositories", (world) => {
    return new Page([repositoryJson(world)], (repositories, total_count) => ({
      total_count,
      repository_selection: "selected",
      repositories,
    }));
  }),
  route("GET", "/apps/:slug", (world, _, slug) => {
    const app = world.apps.find((one) => one.slug === slug);
    if (app === undefined) throw notFound();
    return {
      ...appJson({ ...app, name: app.slug }),
      owner: userJson(world.ownerUser),
      permissions: installed,
    };
  }),
  ...["orgs", "users"].map((kind) =>
    route("GET", `/${kind}/:owner/installation`, (world, call, owner = "") => {
      const app = jwtOnly(call);
      if (owner.toLowerCase() !== world.owner.toLowerCase()) throw notFound();
      return installationJson(world, app);
    })
  ),
  route("GET", "/repos/:owner/leak-check/tarball/:tag*", (world, _, owner = "") => {
    if (owner.toLowerCase() !== world.owner.toLowerCase()) throw notFound();
    return leakCheckTarball(world);
  }),
  inRepository("GET", "/installation", (world, call) => installationJson(world, jwtOnly(call))),
  route("GET", "/orgs/:owner", (world, _, owner = "") => {
    if (owner.toLowerCase() !== world.owner.toLowerCase()) throw notFound();
    return userJson(world.ownerUser);
  }),
  route("GET", "/repositories/:id", (world, _, id) => {
    if (Number(id) !== world.id) throw notFound();
    return repositoryJson(world);
  }),
  inRepository("GET", "", (world) => repositoryJson(world)),
  inRepository("GET", "/branches", async (world, call) => {
    const held = call.url.searchParams.get("protected");
    const refs = [...(await world.git.refs())].filter(
      ([ref]) =>
        held === null ||
        (held === "true") === (world.setting.holdMerge && ref === "refs/heads/main")
    );
    return new Page(
      await Promise.all(
        refs.map(([ref, sha]) => branchJson(world, ref.slice(branchPrefix.length), sha, false))
      )
    );
  }),
  inRepository("GET", "/branches/:branch/protection", () => {
    throw notFound("Branch not protected");
  }),
  inRepository("GET", "/branches/:branch*", async (world, _, name = "") => {
    const sha = await world.git.find(`refs/heads/${name}`);
    if (sha === undefined) throw notFound("Branch not found");
    return branchJson(world, name, sha, true);
  }),
  inRepository("GET", "/rules/branches/:branch*", (world, _, branch) =>
    world.setting.holdMerge && branch === "main"
      ? new Page(
          heldRules.map((rule) => ({
            ...rule,
            ruleset_source_type: "Repository",
            ruleset_source: world.slug,
            ruleset_id: ruleset.id,
          }))
        )
      : new Page([])
  ),
  inRepository(
    "GET",
    "/rulesets",
    (world) => new Page(world.setting.holdMerge ? [{ ...ruleset, source: world.slug }] : [])
  ),
  inRepository("GET", "/rulesets/:id", (world, _, id) => {
    if (!world.setting.holdMerge || Number(id) !== ruleset.id) throw notFound();
    return {
      ...ruleset,
      source: world.slug,
      bypass_actors: [],
      conditions: { ref_name: { include: ["~DEFAULT_BRANCH"], exclude: [] } },
      rules: heldRules,
    };
  }),
  ...["/git/ref/:ref*", "/git/refs/:ref*"].map((path) =>
    inRepository("GET", path, async (world, _, ref = "") => {
      const sha = await world.git.find(`refs/${ref}`);
      if (sha === undefined) throw notFound();
      return refJson(world, `refs/${ref}`, sha);
    })
  ),
  inRepository("GET", "/git/matching-refs/:ref*", async (world, _, ref = "") => {
    const refs = await world.git.refs("refs/");
    return new Page(
      [...refs]
        .filter(([name]) => name.startsWith(`refs/${ref}`))
        .map(([name, sha]) => refJson(world, name, sha))
    );
  }),
  inRepository("POST", "/git/refs", async (world, { actor, body }) => {
    need(actor, "contents");
    const ref = text(body.ref);
    const sha = await world.git.find(text(body.sha));
    if (!/^refs\/[^/]+\/.+/.test(ref))
      throw new Refusal(
        422,
        "Reference name must start with 'refs/' and have at least two slashes."
      );
    if (sha === undefined) throw new Refusal(422, "Object does not exist");
    if ((await world.git.find(ref)) !== undefined)
      throw new Refusal(422, "Reference already exists");
    await world.setRef(actor, ref, sha, world.git.zero);
    return new Made(201, refJson(world, ref, sha));
  }),
  inRepository("PATCH", "/git/refs/:ref*", async (world, { actor, body }, name) => {
    need(actor, "contents");
    const ref = `refs/${name}`;
    const before = await world.git.find(ref);
    const sha = await world.git.find(text(body.sha));
    if (before === undefined) throw new Refusal(422, "Reference does not exist");
    if (sha === undefined) throw new Refusal(422, "Object does not exist");
    if (body.force !== true && !(await world.git.includes(sha, before)))
      throw new Refusal(422, "Update is not a fast forward");
    await world.setRef(actor, ref, sha, before);
    return refJson(world, ref, sha);
  }),
  inRepository("DELETE", "/git/refs/:ref*", async (world, { actor }, name) => {
    need(actor, "contents");
    const before = await world.git.find(`refs/${name}`);
    if (before === undefined) throw new Refusal(422, "Reference does not exist");
    await world.setRef(actor, `refs/${name}`, world.git.zero, before);
    return new Made(204, null);
  }),
  inRepository("GET", "/git/commits/:sha", async (world, _, sha = "") => {
    const commit = await world.git.commit(sha);
    if (commit === undefined) throw notFound();
    return gitCommitJson(world, commit);
  }),
  inRepository("POST", "/git/commits", async (world, { actor, body }) => {
    need(actor, "contents");
    const person = (value: unknown) => {
      const given = record(value);
      return {
        name: text(given.name, actor.user.login),
        email: text(given.email, world.emailOf(actor.user)),
        date: text(given.date, now()),
      };
    };
    const sha = await world.git.commitTree(
      text(body.tree),
      list(body.parents).map(String),
      text(body.message),
      { author: person(body.author), committer: person(body.committer ?? body.author) }
    );
    return new Made(201, gitCommitJson(world, await commitAt(world, sha)));
  }),
  inRepository("GET", "/git/trees/:tree*", async (world, call, name = "") => {
    const tree = await world.git.find(name, "tree");
    if (tree === undefined) throw notFound();
    const recursive = call.url.searchParams.has("recursive");
    const out = await world.git.text([
      "ls-tree",
      "-l",
      "-z",
      ...(recursive ? ["-r", "-t"] : []),
      tree,
    ]);
    return {
      sha: tree,
      url: `${api}/repos/${world.slug}/git/trees/${tree}`,
      tree: out
        .split("\0")
        .filter(Boolean)
        .map((line) => {
          const [meta = "", path] = line.split("\t");
          const [mode, type, sha, size] = meta.split(/\s+/);
          return {
            path,
            mode,
            type,
            sha,
            ...(type === "blob" ? { size: Number(size) } : {}),
            url: `${api}/repos/${world.slug}/git/${type}s/${sha}`,
          };
        }),
      truncated: false,
    };
  }),
  inRepository("POST", "/git/trees", async (world, { actor, body }) => {
    need(actor, "contents");
    const index = { GIT_INDEX_FILE: join(world.git.bare, `index-${randomUUID()}`) };
    const base = maybe(body.base_tree);
    if (base !== undefined) await world.git.text(["read-tree", base], undefined, index);
    for (const entry of list(body.tree).map(record)) {
      const given = maybe(entry.content);
      const sha =
        given === undefined
          ? entry.sha
          : await world.git.text(["hash-object", "-w", "--stdin"], given);
      await world.git.text(
        ["update-index", "--add", "--index-info"],
        sha === null
          ? `0 ${world.git.zero}\t${entry.path}\n`
          : `${entry.mode ?? "100644"} ${sha}\t${entry.path}\n`,
        index
      );
    }
    const sha = await world.git.text(["write-tree"], undefined, index);
    rmSync(index.GIT_INDEX_FILE, { force: true });
    return new Made(201, {
      sha,
      url: `${api}/repos/${world.slug}/git/trees/${sha}`,
      truncated: false,
    });
  }),
  inRepository("GET", "/git/blobs/:sha", async (world, call, sha = "") => {
    if (!objectName.test(sha)) throw notFound();
    const { status, out } = await world.git.run(["cat-file", "blob", sha]);
    if (status !== 0) throw notFound();
    if (wantsRaw(call))
      return new Raw(new Uint8Array(out), "application/vnd.github.raw+json; charset=utf-8");
    return {
      sha,
      node_id: nodeId("B", sha),
      size: out.length,
      url: `${api}/repos/${world.slug}/git/blobs/${sha}`,
      content: out.toString("base64").replace(/.{60}/g, "$&\n"),
      encoding: "base64",
    };
  }),
  inRepository("POST", "/git/blobs", async (world, { actor, body }) => {
    need(actor, "contents");
    const encoding = body.encoding === "base64" ? "base64" : "utf8";
    const sha = await world.git.text(
      ["hash-object", "-w", "--stdin"],
      Buffer.from(text(body.content), encoding)
    );
    return new Made(201, { sha, url: `${api}/repos/${world.slug}/git/blobs/${sha}` });
  }),
  inRepository("GET", "/commits", async (world, call) => {
    const q = call.url.searchParams;
    const sha = await shaOf(world, q.get("sha") || "main");
    const path = q.get("path");
    const commits = await world.git.commits([
      "-1000",
      ...["since", "until", "author"].flatMap((key) =>
        q.get(key) ? [`--${key}=${q.get(key)}`] : []
      ),
      sha,
      ...(path ? ["--", path] : []),
    ]);
    return new Page(commits.map((commit) => commitJson(world, commit)));
  }),
  inRepository("GET", "/commits/:ref*/pulls", async (world, _, ref = "") => {
    const sha = await shaOf(world, ref);
    const found = [];
    for (const pull of world.pulls)
      if (
        pull.mergeSha === sha ||
        pull.headSha === sha ||
        (await world.commitsOf(pull)).some((commit) => commit.sha === sha)
      )
        found.push(await pullJson(world, pull, false));
    return new Page(found);
  }),
  inRepository("GET", "/commits/:ref*/check-runs", async (world, call, ref = "") => {
    const q = call.url.searchParams;
    const sha = await shaOf(world, ref);
    const runs = q.get("filter") === "all" ? world.runsOn(sha) : world.latestRunsOn(sha);
    return new Page(
      runs
        .filter(
          ({ run, suite }) =>
            (!q.get("check_name") || q.get("check_name") === run.name) &&
            (!q.get("status") || q.get("status") === run.status) &&
            (!q.get("app_id") || Number(q.get("app_id")) === suite.app.id)
        )
        .map(({ run, suite }) => runJson(world, suite, run)),
      (check_runs, total_count) => ({ total_count, check_runs })
    );
  }),
  inRepository("GET", "/commits/:ref*/check-suites", async (world, _, ref = "") => {
    const sha = await shaOf(world, ref);
    return new Page(
      world.suites.filter((suite) => suite.sha === sha).map((suite) => suiteJson(world, suite)),
      (check_suites, total_count) => ({ total_count, check_suites })
    );
  }),
  inRepository("GET", "/commits/:ref*/status", async (world, _, ref = "") => {
    const sha = await shaOf(world, ref);
    const statuses = world.latestStatusesOn(sha);
    const states = statuses.map((status) => (status.state === "error" ? "failure" : status.state));
    return {
      state:
        states.length === 0
          ? "pending"
          : (["failure", "pending", "success"].find((state) => states.includes(state)) ??
            "pending"),
      statuses: statuses.map((status) => statusJson(world, status)),
      sha,
      total_count: statuses.length,
      repository: repositoryJson(world),
    };
  }),
  ...["/commits/:ref*/statuses", "/statuses/:ref*"].map((path) =>
    inRepository("GET", path, async (world, _, ref = "") => {
      const sha = await shaOf(world, ref);
      return new Page(
        world.statuses
          .filter((status) => status.sha === sha)
          .map((status) => statusJson(world, status))
          .reverse()
      );
    })
  ),
  inRepository("GET", "/commits/:ref*/comments", () => new Page([])),
  inRepository("GET", "/commits/:ref*", async (world, call, ref = "") => {
    const commit = await commitAt(world, ref);
    const accept = call.request.headers.get("accept") ?? "";
    if (/\.sha\b/.test(accept))
      return new Raw(commit.sha, "application/vnd.github.sha; charset=utf-8");
    const empty = "4b825dc642cb6eb9a060e54bf8d69288fbee4904";
    const before = commit.parents[0] ?? empty;
    if (/\.diff\b/.test(accept))
      return new Raw(
        await world.git.text(["diff", "-M", before, commit.sha]),
        "application/vnd.github.diff; charset=utf-8"
      );
    const files = await world.git.changed(before, commit.sha);
    const additions = files.reduce((sum, file) => sum + file.additions, 0);
    const deletions = files.reduce((sum, file) => sum + file.deletions, 0);
    return {
      ...commitJson(world, commit),
      stats: { total: additions + deletions, additions, deletions },
      files: files.map((file) => fileJson(world, commit.sha, file)),
    };
  }),
  inRepository("GET", "/compare/:basehead*", compare),
  inRepository("GET", "/contents", (world, call) => contents(world, call, "")),
  inRepository("GET", "/contents/:path*", contents),
  inRepository("PUT", "/contents/:path*", (world, call, path = "") =>
    writeContents(world, call, path, false)
  ),
  inRepository("DELETE", "/contents/:path*", (world, call, path = "") =>
    writeContents(world, call, path, true)
  ),
  inRepository("GET", "/readme", (world, call) => contents(world, call, "README.md")),
  inRepository("GET", "/tarball", (world) => tarball(world, "main")),
  inRepository("GET", "/tarball/:ref*", (world, _, ref = "") => tarball(world, ref)),
  inRepository("GET", "/activity", (world, call) => {
    const q = call.url.searchParams;
    const ref = q.get("ref")?.replace(/^(?!refs\/)/, branchPrefix);
    const found = world.activity.filter(
      (one) =>
        (ref === undefined || one.ref === ref) &&
        (!q.get("activity_type") || one.type === q.get("activity_type")) &&
        (!q.get("actor") || one.actor.login === q.get("actor"))
    );
    return new Page(
      found.map((one) => ({
        id: one.id,
        node_id: nodeId("PSH", one.id),
        before: one.before,
        after: one.after,
        ref: one.ref,
        timestamp: one.at,
        activity_type: one.type,
        actor: userJson(one.actor),
      }))
    );
  }),
  inRepository(
    "GET",
    "/pulls",
    async (world, call) =>
      new Page(await Promise.all(listed(world, call).map((pull) => pullJson(world, pull, false))))
  ),
  inRepository("POST", "/pulls", async (world, { actor, body }) => {
    need(actor, "pull_requests");
    return new Made(201, await pullJson(world, await world.createPull(actor, body), true));
  }),
  inRepository(
    "GET",
    "/pulls/comments",
    (world) => new Page(world.reviewComments.map((comment) => reviewCommentJson(world, comment)))
  ),
  inRepository("GET", "/pulls/comments/:id", (world, _, id = "") =>
    reviewCommentJson(world, byId(world.reviewComments, id))
  ),
  inRepository("PATCH", "/pulls/comments/:id", (world, { actor, body }, id = "") => {
    need(actor, "pull_requests");
    const comment = byId(world.reviewComments, id);
    comment.body = text(body.body, comment.body);
    comment.updated = now();
    return reviewCommentJson(world, comment);
  }),
  inRepository("DELETE", "/pulls/comments/:id", (world, { actor }, id = "") => {
    need(actor, "pull_requests");
    world.reviewComments.splice(world.reviewComments.indexOf(byId(world.reviewComments, id)), 1);
    return new Made(204, null);
  }),
  inRepository("GET", "/pulls/:number", async (world, call, number) => {
    const pull = world.pull(number);
    const accept = call.request.headers.get("accept") ?? "";
    if (/\.diff\b/.test(accept))
      return new Raw(
        `${await world.git.text(["diff", "-M", await world.baseOf(pull), pull.headSha])}\n`,
        "application/vnd.github.diff; charset=utf-8"
      );
    if (/\.patch\b/.test(accept))
      return new Raw(
        `${await world.git.text(["format-patch", "--stdout", `${await world.baseOf(pull)}..${pull.headSha}`])}\n`,
        "application/vnd.github.patch; charset=utf-8"
      );
    return pullJson(world, pull, true);
  }),
  inRepository("PATCH", "/pulls/:number", async (world, { actor, body }, number) => {
    need(actor, "pull_requests");
    const pull = world.pull(number);
    await world.editPull(actor, pull, body);
    return pullJson(world, pull, true);
  }),
  inRepository("GET", "/pulls/:number/files", async (world, _, number) => {
    const pull = world.pull(number);
    return new Page((await world.filesOf(pull)).map((file) => fileJson(world, pull.headSha, file)));
  }),
  inRepository(
    "GET",
    "/pulls/:number/commits",
    async (world, _, number) =>
      new Page(
        (await world.commitsOf(world.pull(number))).map((commit) => commitJson(world, commit))
      )
  ),
  inRepository("GET", "/pulls/:number/merge", (world, _, number) => {
    if (world.pull(number).merged === null) throw notFound();
    return new Made(204, null);
  }),
  inRepository("PUT", "/pulls/:number/merge", async (world, { actor, body }, number) => {
    need(actor, "contents");
    const sha = await world.merge(actor, world.pull(number), {
      method: text(body.merge_method, "merge"),
      title: body.commit_title,
      body: body.commit_message,
      sha: body.sha,
    });
    return { sha, merged: true, message: "Pull Request successfully merged" };
  }),
  inRepository("PUT", "/pulls/:number/update-branch", async (world, { actor, body }, number) => {
    need(actor, "pull_requests");
    const pull = world.pull(number);
    if (maybe(body.expected_head_sha) !== undefined && body.expected_head_sha !== pull.headSha)
      throw new Refusal(422, "expected head sha didn’t match current head ref.");
    await updateBranch(world, actor, pull);
    return new Made(202, {
      message: "Updating pull request branch.",
      url: `${api}/repos/${world.slug}/pulls/${pull.number}`,
    });
  }),
  inRepository(
    "GET",
    "/pulls/:number/reviews",
    (world, _, number) =>
      new Page(world.reviewsOf(world.pull(number)).map((review) => reviewJson(world, review)))
  ),
  inRepository("POST", "/pulls/:number/reviews", async (world, { actor, body }, number) => {
    need(actor, "pull_requests");
    return reviewJson(world, await world.review(actor, world.pull(number), body));
  }),
  inRepository("GET", "/pulls/:number/reviews/:id", (world, _, number = "", id = "") =>
    reviewJson(world, reviewOf(world, number, id))
  ),
  inRepository(
    "PUT",
    "/pulls/:number/reviews/:id",
    (world, { actor, body }, number = "", id = "") => {
      need(actor, "pull_requests");
      const review = reviewOf(world, number, id);
      review.body = text(body.body, review.body);
      return reviewJson(world, review);
    }
  ),
  inRepository("GET", "/pulls/:number/reviews/:id/comments", (world, _, number = "", id = "") => {
    const review = reviewOf(world, number, id);
    return new Page(
      world.reviewComments
        .filter((comment) => comment.review === review.id)
        .map((comment) => reviewCommentJson(world, comment))
    );
  }),
  inRepository(
    "POST",
    "/pulls/:number/reviews/:id/events",
    async (world, call, number = "", id = "") => {
      need(call.actor, "pull_requests");
      const review = reviewOf(world, number, id);
      await submitReview(world, call.actor, review, text(call.body.event), maybe(call.body.body));
      return reviewJson(world, review);
    }
  ),
  inRepository(
    "PUT",
    "/pulls/:number/reviews/:id/dismissals",
    async (world, call, number = "", id = "") => {
      need(call.actor, "pull_requests");
      const review = reviewOf(world, number, id);
      review.state = "DISMISSED";
      await world.tellReview("dismissed", call.actor, world.pull(number), review);
      return reviewJson(world, review);
    }
  ),
  inRepository(
    "GET",
    "/pulls/:number/comments",
    (world, _, number) =>
      new Page(
        world
          .reviewCommentsOf(world.pull(number))
          .map((comment) => reviewCommentJson(world, comment))
      )
  ),
  inRepository("POST", "/pulls/:number/comments", async (world, { actor, body }, number) => {
    need(actor, "pull_requests");
    const pull = world.pull(number);
    if (body.in_reply_to !== undefined) {
      const to = byId(world.reviewComments, Number(body.in_reply_to));
      return new Made(201, reviewCommentJson(world, await world.reply(actor, to, text(body.body))));
    }
    const review = await world.review(actor, pull, {
      event: "COMMENT",
      commit_id: body.commit_id,
      comments: [body],
    });
    const made = world.reviewComments.find((comment) => comment.review === review.id);
    return new Made(201, made && reviewCommentJson(world, made));
  }),
  inRepository("POST", "/pulls/:number/comments/:id/replies", async (world, call, _, id = "") => {
    need(call.actor, "pull_requests");
    const made = await world.reply(
      call.actor,
      byId(world.reviewComments, id),
      text(call.body.body)
    );
    return new Made(201, reviewCommentJson(world, made));
  }),
  inRepository("GET", "/pulls/:number/requested_reviewers", (world, _, number) => ({
    users: world.pull(number).reviewers.map(userJson),
    teams: [],
  })),
  inRepository(
    "POST",
    "/pulls/:number/requested_reviewers",
    async (world, { actor, body }, number) => {
      need(actor, "pull_requests");
      const pull = world.pull(number);
      await askReviewers(world, actor, pull, list(body.reviewers).map(String));
      return new Made(201, await pullJson(world, pull, false));
    }
  ),
  inRepository(
    "DELETE",
    "/pulls/:number/requested_reviewers",
    async (world, { actor, body }, number) => {
      need(actor, "pull_requests");
      const pull = world.pull(number);
      const gone = list(body.reviewers).map(String);
      pull.reviewers = pull.reviewers.filter((user) => !gone.includes(user.login));
      return pullJson(world, pull, false);
    }
  ),
  inRepository(
    "GET",
    "/issues",
    (world, call) => new Page(listed(world, call).map((pull) => issueJson(world, pull)))
  ),
  inRepository(
    "GET",
    "/issues/comments",
    (world) => new Page(world.comments.map((comment) => commentJson(world, comment)))
  ),
  inRepository("GET", "/issues/comments/:id", (world, _, id = "") =>
    commentJson(world, byId(world.comments, id))
  ),
  inRepository("PATCH", "/issues/comments/:id", async (world, { actor, body }, id = "") => {
    need(actor, "issues", "pull_requests");
    const comment = byId(world.comments, id);
    comment.body = text(body.body, comment.body);
    comment.updated = now();
    world.tellComment("edited", actor, world.pull(comment.number), comment);
    return commentJson(world, comment);
  }),
  inRepository("DELETE", "/issues/comments/:id", async (world, { actor }, id = "") => {
    need(actor, "issues", "pull_requests");
    const comment = byId(world.comments, id);
    world.comments.splice(world.comments.indexOf(comment), 1);
    world.tellComment("deleted", actor, world.pull(comment.number), comment);
    return new Made(204, null);
  }),
  inRepository("GET", "/issues/:number", (world, _, number) =>
    issueJson(world, world.pull(number))
  ),
  inRepository("PATCH", "/issues/:number", async (world, { actor, body }, number) => {
    need(actor, "issues", "pull_requests");
    const pull = world.pull(number);
    await world.editPull(actor, pull, body);
    if (Array.isArray(body.labels))
      await world.setLabels(
        actor,
        pull,
        body.labels.map((label) => text(label, text(record(label).name)))
      );
    return issueJson(world, pull);
  }),
  inRepository(
    "GET",
    "/issues/:number/comments",
    (world, _, number) =>
      new Page(world.commentsOf(world.pull(number)).map((comment) => commentJson(world, comment)))
  ),
  inRepository("POST", "/issues/:number/comments", async (world, { actor, body }, number) => {
    need(actor, "issues", "pull_requests");
    return new Made(
      201,
      commentJson(world, await world.comment(actor, world.pull(number), text(body.body)))
    );
  }),
  inRepository(
    "GET",
    "/issues/:number/labels",
    (world, _, number) =>
      new Page(world.pull(number).labels.map((name) => labelJson(world, world.label(name))))
  ),
  ...(["POST", "PUT"] as const).map((method) =>
    inRepository(method, "/issues/:number/labels", async (world, { actor, body }, number) => {
      need(actor, "issues", "pull_requests");
      const pull = world.pull(number);
      const asked = list(body.labels).map((label) => text(label, text(record(label).name)));
      await world.setLabels(actor, pull, method === "PUT" ? asked : [...pull.labels, ...asked]);
      return pull.labels.map((name) => labelJson(world, world.label(name)));
    })
  ),
  inRepository(
    "DELETE",
    "/issues/:number/labels/:label",
    async (world, { actor }, number, name) => {
      need(actor, "issues", "pull_requests");
      const pull = world.pull(number);
      if (!pull.labels.includes(text(name))) throw notFound("Label does not exist");
      await world.setLabels(
        actor,
        pull,
        pull.labels.filter((label) => label !== name)
      );
      return pull.labels.map((label) => labelJson(world, world.label(label)));
    }
  ),
  inRepository("POST", "/issues/:number/assignees", (world, { actor, body }, number) => {
    need(actor, "issues", "pull_requests");
    const pull = world.pull(number);
    for (const login of list(body.assignees).map(String)) {
      const user = world.user(login);
      if (user && !pull.assignees.includes(user)) pull.assignees.push(user);
    }
    return new Made(201, issueJson(world, pull));
  }),
  inRepository("GET", "/issues/:number/events", () => new Page([])),
  inRepository("GET", "/issues/:number/timeline", () => new Page([])),
  inRepository(
    "GET",
    "/labels",
    (world) => new Page(world.labels.map((label) => labelJson(world, label)))
  ),
  inRepository("POST", "/labels", (world, { actor, body }) => {
    need(actor, "issues", "pull_requests");
    const name = text(body.name);
    if (world.labels.some((label) => label.name.toLowerCase() === name.toLowerCase()))
      throw invalid({ resource: "Label", code: "already_exists", field: "name" });
    const label = world.label(name);
    label.color = text(body.color, label.color);
    label.description = text(body.description);
    return new Made(201, labelJson(world, label));
  }),
  inRepository("GET", "/labels/:name", (world, _, name) => {
    const label = world.labels.find((one) => one.name === name);
    if (label === undefined) throw notFound();
    return labelJson(world, label);
  }),
  inRepository("GET", "/assignees", (world) => new Page([userJson(world.person)])),
  inRepository("GET", "/collaborators/:login/permission", (world, _, login = "") => {
    const user = world.user(login);
    if (user === undefined) throw notFound();
    const permission = user === world.person ? "admin" : "write";
    return { permission, role_name: permission, user: userJson(user) };
  }),
  inRepository("POST", "/check-runs", async (world, { actor, body }) => {
    need(actor, "checks");
    const sha = await shaOf(world, text(body.head_sha));
    const app = actor.app ?? { id: 1, slug: actor.user.login };
    let suite = world.suites.find((one) => one.sha === sha && one.app.id === app.id);
    if (suite === undefined) {
      const at = now();
      suite = {
        id: world.next(),
        sha,
        branch: world.pulls.find((pull) => pull.headSha === sha)?.headRef ?? "main",
        app: { id: app.id, slug: app.slug, name: app.slug },
        at,
        updated: at,
        workflow: null,
        actor: actor.user,
        runs: [],
      };
      world.suites.push(suite);
    }
    const run: Run = {
      id: world.next(),
      suite: suite.id,
      name: text(body.name),
      status: text(body.status, "queued"),
      conclusion: null,
      started: text(body.started_at, now()),
      completed: null,
      output: { title: null, summary: null, text: null },
      url: null,
    };
    suite.runs.push(run);
    await world.tellRun("created", actor, suite, run);
    await updateRun(world, actor, suite, run, body);
    return new Made(201, runJson(world, suite, run));
  }),
  inRepository("GET", "/check-runs/:id", (world, _, id = "") => {
    const { suite, run } = runById(world, id);
    return runJson(world, suite, run);
  }),
  inRepository("PATCH", "/check-runs/:id", async (world, { actor, body }, id = "") => {
    need(actor, "checks");
    const { suite, run } = runById(world, id);
    await updateRun(world, actor, suite, run, body);
    return runJson(world, suite, run);
  }),
  inRepository("GET", "/check-runs/:id/annotations", (world, _, id = "") => {
    runById(world, id);
    return new Page([]);
  }),
  inRepository("GET", "/check-suites/:id", (world, _, id = "") =>
    suiteJson(world, byId(world.suites, id))
  ),
  inRepository("GET", "/check-suites/:id/check-runs", (world, _, id = "") => {
    const suite = byId(world.suites, id);
    return new Page(
      suite.runs.map((run) => runJson(world, suite, run)),
      (check_runs, total_count) => ({ total_count, check_runs })
    );
  }),
  inRepository("POST", "/statuses/:sha", async (world, { actor, body }, name = "") => {
    need(actor, "statuses");
    const status: Status = {
      id: world.next(),
      sha: await shaOf(world, name),
      context: text(body.context, "default"),
      state: text(body.state),
      description: maybe(body.description) ?? null,
      target: maybe(body.target_url) ?? null,
      user: actor.user,
      at: now(),
    };
    world.statuses.push(status);
    world.tellStatus(actor, status);
    return new Made(201, statusJson(world, status));
  }),
  inRepository(
    "GET",
    "/actions/workflows",
    (world) =>
      new Page([workflowJson(world)], (workflows, total_count) => ({ total_count, workflows }))
  ),
  inRepository("GET", "/actions/workflows/:id", (world, _, id = "") => {
    if (!["1", "ci.yaml", encodeURIComponent(workflowFile)].includes(id)) throw notFound();
    return workflowJson(world);
  }),
  ...["/actions/runs", "/actions/workflows/:id/runs"].map((path) =>
    inRepository("GET", path, async (world, call) => {
      const q = call.url.searchParams;
      const found = world.suites.filter((suite) => {
        const { status, conclusion } = suiteState(suite);
        const wanted = q.get("status");
        return (
          suite.workflow !== null &&
          (!q.get("head_sha") || q.get("head_sha") === suite.sha) &&
          (!q.get("branch") || q.get("branch") === suite.branch) &&
          (!q.get("event") || q.get("event") === suite.workflow.event) &&
          (!q.get("actor") || q.get("actor") === suite.actor.login) &&
          (!q.get("check_suite_id") || Number(q.get("check_suite_id")) === suite.id) &&
          (!wanted || wanted === status || wanted === conclusion)
        );
      });
      return new Page(
        await Promise.all(found.reverse().map((suite) => workflowRunJson(world, suite))),
        (workflow_runs, total_count) => ({ total_count, workflow_runs })
      );
    })
  ),
  ...["/actions/runs/:id", "/actions/runs/:id/attempts/:attempt"].map((path) =>
    inRepository("GET", path, (world, _, id = "") => workflowRunJson(world, suiteOfRun(world, id)))
  ),
  ...["/actions/runs/:id/jobs", "/actions/runs/:id/attempts/:attempt/jobs"].map((path) =>
    inRepository("GET", path, (world, _, id = "") => {
      const suite = suiteOfRun(world, id);
      return new Page(
        latestIn(world, suite).map((run) => jobJson(world, suite, run)),
        (jobs, total_count) => ({ total_count, jobs })
      );
    })
  ),
  inRepository("GET", "/actions/artifacts", () => ({ total_count: 0, artifacts: [] })),
  inRepository("GET", "/actions/runs/:id/artifacts", () => ({ total_count: 0, artifacts: [] })),
  ...["/actions/runs/:id/rerun", "/actions/runs/:id/rerun-failed-jobs"].map((path) =>
    inRepository("POST", path, async (world, { actor }, id = "") => {
      need(actor, "actions");
      const suite = suiteOfRun(world, id);
      if (suite.workflow !== null) suite.workflow.attempt++;
      await world.startRun(actor, suite, "ci");
      return new Made(201, {});
    })
  ),
  inRepository("GET", "/actions/jobs/:id", (world, _, id = "") => {
    const { suite, run } = runById(world, id);
    return jobJson(world, suite, run);
  }),
  inRepository("GET", "/actions/jobs/:id/logs", (world, _, id = "") => {
    const { run } = runById(world, id);
    return new Raw(logLine(run), "text/plain; charset=utf-8");
  }),
  ...["/actions/runs/:id/logs", "/actions/runs/:id/attempts/:attempt/logs"].map((path) =>
    inRepository("GET", path, (world, _, id = "") => runLogs(world, suiteOfRun(world, id)))
  ),
  route("GET", "/search/issues", (world, call) => {
    const found = search(world, call, call.url.searchParams.get("q") ?? "");
    return new Page(
      found.map((pull) => ({ ...issueJson(world, pull), score: 1 })),
      (items, total_count) => ({ total_count, incomplete_results: false, items })
    );
  }),
];

function refuseOwnPull(actor: Actor, pull: Pull, event: string) {
  if (event === "" || event === "COMMENT" || actor.user.login !== pull.user.login) return;
  const verb = event === "APPROVE" ? "approve" : "request changes on";
  throw new Refusal(422, "Unprocessable Entity", {
    errors: [`Review Can not ${verb} your own pull request`],
  });
}

async function submitReview(
  world: World,
  actor: Actor,
  review: Review,
  event: string,
  body?: string
) {
  const state = { APPROVE: "APPROVED", REQUEST_CHANGES: "CHANGES_REQUESTED", COMMENT: "COMMENTED" }[
    event.toUpperCase()
  ];
  if (state === undefined) throw new Refusal(422, "Unprocessable Entity");
  if (review.state !== "PENDING" || review.user.login !== actor.user.login)
    throw new Refusal(422, "Unprocessable Entity", {
      errors: ["Only your own pending review can be submitted"],
    });
  const pull = world.pull(review.number);
  refuseOwnPull(actor, pull, event.toUpperCase());
  review.state = state;
  review.body = body ?? review.body;
  review.submitted = now();
  await world.tellReview("submitted", actor, pull, review);
  for (const comment of world.reviewComments.filter((one) => one.review === review.id))
    await world.tellReviewComment(actor, pull, comment);
}

async function askReviewers(world: World, actor: Actor, pull: Pull, logins: string[]) {
  for (const login of logins) {
    const user = world.user(login);
    if (user === undefined)
      throw new Refusal(422, "Reviews may only be requested from collaborators.");
    if (!pull.reviewers.includes(user)) pull.reviewers.push(user);
    await world.tell("pull_request", "review_requested", actor, pull, {
      requested_reviewer: userJson(user),
    });
  }
}

async function updateBranch(world: World, actor: Actor, pull: Pull) {
  const base = await shaOf(world, `refs/heads/${pull.baseRef}`);
  const tree = await world.git.mergeTree(pull.headSha, base);
  if (tree === undefined) throw new Refusal(422, "merge conflict between base and head");
  const author = { name: actor.user.login, email: world.emailOf(actor.user), date: now() };
  const made = await world.git.commitTree(
    tree,
    [pull.headSha, base],
    `Merge branch '${pull.baseRef}' into ${pull.headRef}`,
    { author }
  );
  await world.setRef(actor, `refs/heads/${pull.headRef}`, made, pull.headSha);
}

function search(world: World, call: Call, query: string): Pull[] {
  const words = (query.match(/(?:[\w-]+:)?(?:"[^"]*"|[^\s"()]+)/g) ?? []).filter(
    (word) => word !== "AND"
  );
  const me = call.actor.user.login;
  return world.pulls
    .filter((pull) =>
      words.every((word) => {
        const at = word.indexOf(":");
        const key = at < 0 ? "" : word.slice(0, at).toLowerCase();
        const value = word.slice(at + 1).replaceAll('"', "");
        const login = (user: User) =>
          [user.login, user.name, user.type === "Bot" ? `app/${user.name}` : ""].includes(
            value === "@me" ? me : value
          );
        if (key === "repo") return value.toLowerCase() === world.slug.toLowerCase();
        if (key === "org" || key === "user")
          return value.toLowerCase() === world.owner.toLowerCase();
        if (key === "is" || key === "type" || key === "state")
          return (
            {
              open: pull.open,
              closed: !pull.open,
              merged: pull.merged !== null,
              unmerged: pull.merged === null,
              draft: pull.draft,
              pr: true,
              issue: false,
            }[value] ?? true
          );
        if (key === "head") return pull.headRef === value;
        if (key === "base") return pull.baseRef === value;
        if (key === "author") return login(pull.user);
        if (key === "label") return pull.labels.includes(value);
        if (key === "assignee") return pull.assignees.some(login);
        if (key === "review-requested") return pull.reviewers.some(login);
        if (key === "sort" || key === "in" || key === "archived") return true;
        return `${pull.title}\n${pull.body}`.toLowerCase().includes(value.toLowerCase());
      })
    )
    .reverse();
}

type Value =
  | { variable: string }
  | { list: Value[] }
  | { object: [string, Value][] }
  | { is: unknown };
type Selection = {
  kind: "field" | "spread" | "inline";
  name: string;
  alias: string;
  args: [string, Value][];
  directives: { name: string; args: [string, Value][] }[];
  selections: Selection[];
};
type Operation = {
  kind: string;
  name: string;
  defaults: [string, Value][];
  selections: Selection[];
};

function parseQuery(source: string) {
  const tokens =
    source.match(
      /"""[\s\S]*?"""|"(?:\\.|[^"\\])*"|#[^\n]*|\.\.\.|[!$():=@[\]{|}&]|[_A-Za-z]\w*|-?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?/g
    ) ?? [];
  const words = tokens.filter((token) => !token.startsWith("#"));
  let at = 0;
  const peek = () => words[at] ?? "";
  const take = () => words[at++] ?? "";
  const expect = (token: string) => {
    if (take() !== token)
      throw new Fault("PARSE", `Parse error: expected ${token} near ${words[at - 1]}`);
  };
  const optional = (token: string) => peek() === token && take() !== "";
  const value = (): Value => {
    const token = take();
    if (token === "$") return { variable: take() };
    if (token === "[") {
      const items: Value[] = [];
      while (!optional("]")) items.push(value());
      return { list: items };
    }
    if (token === "{") {
      const fields: [string, Value][] = [];
      while (!optional("}")) {
        const name = take();
        expect(":");
        fields.push([name, value()]);
      }
      return { object: fields };
    }
    if (token.startsWith('"""')) return { is: token.slice(3, -3) };
    if (token.startsWith('"') || /^-?\d/.test(token)) return { is: JSON.parse(token) };
    return {
      is: { true: true, false: false, null: null }[token] ?? (token === "null" ? null : token),
    };
  };
  const args = () => {
    const found: [string, Value][] = [];
    if (!optional("(")) return found;
    while (!optional(")")) {
      const name = take();
      expect(":");
      found.push([name, value()]);
    }
    return found;
  };
  const directives = () => {
    const found: Selection["directives"] = [];
    while (optional("@")) found.push({ name: take(), args: args() });
    return found;
  };
  const selections = (): Selection[] => {
    const found: Selection[] = [];
    if (!optional("{")) return found;
    while (!optional("}")) {
      if (at >= words.length) throw new Fault("PARSE", "Parse error: the query ends too early");
      if (optional("...")) {
        const spread = peek() !== "on" && peek() !== "{" && peek() !== "@";
        const name = spread ? take() : optional("on") ? take() : "";
        const on = directives();
        found.push({
          kind: spread ? "spread" : "inline",
          name,
          alias: "",
          args: [],
          directives: on,
          selections: spread ? [] : selections(),
        });
        continue;
      }
      const first = take();
      const name = optional(":") ? take() : first;
      found.push({
        kind: "field",
        alias: first,
        name,
        args: args(),
        directives: directives(),
        selections: selections(),
      });
    }
    return found;
  };
  const type = () => {
    if (optional("[")) {
      type();
      expect("]");
    } else take();
    optional("!");
  };
  const operations: Operation[] = [];
  const fragments = new Map<string, { on: string; selections: Selection[] }>();
  while (at < words.length) {
    if (peek() === "{") {
      operations.push({ kind: "query", name: "", defaults: [], selections: selections() });
      continue;
    }
    const kind = take();
    if (kind === "fragment") {
      const name = take();
      expect("on");
      const on = take();
      directives();
      fragments.set(name, { on, selections: selections() });
      continue;
    }
    if (!["query", "mutation"].includes(kind)) throw new Fault("PARSE", `Parse error near ${kind}`);
    const name = /^\w+$/.test(peek()) ? take() : "";
    const defaults: [string, Value][] = [];
    if (optional("("))
      while (!optional(")")) {
        expect("$");
        const variable = take();
        expect(":");
        type();
        if (optional("=")) defaults.push([variable, value()]);
      }
    directives();
    operations.push({ kind, name, defaults, selections: selections() });
  }
  return { operations, fragments };
}

class Node {
  constructor(
    readonly type: string,
    readonly self: unknown
  ) {}
}
type Resolver = (self: never, args: Obj, world: World, call: Call) => unknown;
type Fields = Record<string, Resolver>;

const typed = <T>(
  fields: Record<string, (self: T, args: Obj, world: World, call: Call) => unknown>
): Fields => fields as unknown as Fields;
const node = (type: string, self: unknown) =>
  self === null || self === undefined ? null : new Node(type, self);
const person = (user: User | null | undefined) => node(user?.type ?? "User", user);
type Connected = { type: string; items: unknown[]; args: Obj; more: Obj };
const connection = (type: string, items: unknown[], args: Obj, more: Obj = {}) =>
  new Node("Connection", { type, items, args, more } satisfies Connected);

function windowOf({ items, args }: Connected) {
  const place = (cursor: unknown) => Number(Buffer.from(text(cursor), "base64").toString()) || 0;
  let from = args.after ? place(args.after) : 0;
  let to = args.before ? place(args.before) - 1 : items.length;
  if (typeof args.first === "number") to = Math.min(to, from + args.first);
  else if (typeof args.last === "number") from = Math.max(from, to - args.last);
  return { from, to, shown: items.slice(from, to) };
}
const cursorOf = (index: number) => Buffer.from(String(index)).toString("base64");

const abstract = new Set(
  "Actor Node Assignable RepositoryOwner Comment GitObject Closable Labelable Reactable UniformResourceLocatable Updatable Assignee ProfileOwner RequestedReviewer".split(
    " "
  )
);

const reactions = () =>
  ["THUMBS_UP", "THUMBS_DOWN", "LAUGH", "HOORAY", "CONFUSED", "HEART", "ROCKET", "EYES"].map(
    (content) => new Node("ReactionGroup", content)
  );
const userFields = typed<User>({
  id: (user) => userJson(user).node_id,
  databaseId: (user) => user.id,
  login: (user) => (user.type === "Bot" ? user.name : user.login),
  name: (user) => user.name,
  url: (user) => userJson(user).html_url,
  resourcePath: (user) => new URL(userJson(user).html_url).pathname,
  avatarUrl: (user) => userJson(user).avatar_url,
  email: () => "",
  isViewer: (user, _, __, call) => user.login === call.actor.user.login,
  organization: () => null,
  organizations: (_, args) => connection("OrganizationConnection", [], args),
  projectsV2: (_, args) => connection("ProjectV2Connection", [], args),
});
type Thread = { root: ReviewComment };
const commented = {
  authorAssociation: () => "CONTRIBUTOR",
  includesCreatedEdit: () => false,
  isMinimized: () => false,
  minimizedReason: () => "",
  reactionGroups: reactions,
  viewerDidAuthor: (self: { user: User }, _: Obj, __: World, call: Call) =>
    self.user.login === call.actor.user.login,
  author: (self: { user: User }) => person(self.user),
  body: (self: { body: string }) => self.body,
  bodyText: (self: { body: string }) => self.body,
  createdAt: (self: { at: string }) => self.at,
};
const pullNode = (pull: Pull | undefined | null) => node("PullRequest", pull);
const pullsNode = (found: Pull[], args: Obj) => {
  const states = list(args.states).map(String);
  const order = record(args.orderBy);
  const key = order.field === "UPDATED_AT" ? "updated" : "at";
  const labels = list(args.labels).map(String);
  const wanted = found.filter(
    (pull) =>
      (states.length === 0 ||
        states.includes(pull.open ? "OPEN" : pull.merged === null ? "CLOSED" : "MERGED")) &&
      (!args.headRefName || args.headRefName === pull.headRef) &&
      (!args.baseRefName || args.baseRefName === pull.baseRef) &&
      (labels.length === 0 || labels.some((label) => pull.labels.includes(label)))
  );
  wanted.sort((a, b) => a[key].localeCompare(b[key]) || a.number - b.number);
  if (order.direction === "DESC") wanted.reverse();
  return connection("PullRequestConnection", wanted.map(pullNode), args);
};
const contextsOf = (world: World, sha: string) => [
  ...world.latestRunsOn(sha).map((entry) => new Node("CheckRun", entry)),
  ...world.latestStatusesOn(sha).map((status) => new Node("StatusContext", status)),
];
const rollupNode = (world: World, sha: string) =>
  world.rollup(sha) === null ? null : new Node("StatusCheckRollup", sha);
const threadsOf = (world: World, pull: Pull) =>
  world
    .reviewCommentsOf(pull)
    .filter((comment) => comment.replyTo === null)
    .map((root) => new Node("PullRequestReviewThread", { root } satisfies Thread));
const latestReviews = (world: World, pull: Pull, states?: string[]) => {
  const latest = new Map<string, Review>();
  for (const review of world.reviewsOf(pull))
    if (states === undefined ? review.state !== "PENDING" : states.includes(review.state))
      latest.set(review.user.login, review);
  return [...latest.values()].map((review) => new Node("PullRequestReview", review));
};
const refNode = async (world: World, name: string) => {
  const sha = await world.git.find(name.startsWith("refs/") ? name : `refs/heads/${name}`);
  return sha === undefined
    ? null
    : new Node("Ref", { name: name.replace(/^refs\/(heads|tags)\//, ""), sha });
};
const objectNode = async (world: World, name: string) => {
  const colon = name.indexOf(":");
  const rev = colon < 0 ? name : name.slice(0, colon);
  const sha = await world.git.find(rev === "HEAD" ? "main" : rev);
  if (sha === undefined) return null;
  if (colon < 0) return node("Commit", await world.git.commit(sha));
  const path = `${sha}:${name.slice(colon + 1)}`;
  const kind = await world.git.run(["cat-file", "-t", path]);
  if (kind.status !== 0) return null;
  return new Node(kind.out.toString().trim() === "tree" ? "Tree" : "Blob", {
    path,
    oid: await world.git.text(["rev-parse", path]),
  });
};

const types: Record<string, Fields> = {
  Query: typed<null>({
    viewer: (_, __, ___, call) => new Node("Viewer", call.actor.user),
    rateLimit: (_, __, ___, call) => new Node("RateLimit", call.actor),
    repository: (_, args, world) => {
      if (world.named(args.owner, args.name)) return new Node("Repository", world);
      throw new Fault(
        "NOT_FOUND",
        `Could not resolve to a Repository with the name '${args.owner}/${args.name}'.`
      );
    },
    user: (_, args, world) => {
      const user = world.user(text(args.login));
      if (user?.type === "User") return person(user);
      throw new Fault(
        "NOT_FOUND",
        `Could not resolve to a User with the login of '${args.login}'.`
      );
    },
    organization: (_, args, world) => {
      if (text(args.login).toLowerCase() === world.owner.toLowerCase())
        return person(world.ownerUser);
      throw new Fault(
        "NOT_FOUND",
        `Could not resolve to an Organization with the login of '${args.login}'.`
      );
    },
    repositoryOwner: (_, args, world) => person(world.user(text(args.login))),
    node: (_, args, world) => byNode(world, text(args.id)),
    nodes: (_, args, world) => Promise.all(list(args.ids).map((id) => byNode(world, text(id)))),
    resource: (_, args, world) => {
      const number = /\/pull\/(\d+)/.exec(text(args.url))?.[1];
      return number === undefined ? null : pullNode(world.pull(number));
    },
    search: (_, args, world, call) => {
      const found = args.type === "REPOSITORY" ? [] : search(world, call, text(args.query));
      return connection("SearchResultItemConnection", found.map(pullNode), args, {
        issueCount: found.length,
      });
    },
    __type: (_, args) => node("__Type", types[text(args.name)] && args.name),
  }),
  __Type: typed<string>({
    name: (name) => name,
    fields: (name) => Object.keys(types[name] ?? {}).map((field) => new Node("__Field", field)),
    inputFields: () => [],
    enumValues: () => [],
  }),
  __Field: typed<string>({ name: (name) => name }),
  Connection: typed<Connected>({
    nodes: (self) => windowOf(self).shown,
    edges: (self) => {
      const { from, shown } = windowOf(self);
      return shown.map(
        (item, index) => new Node("Edge", { item, cursor: cursorOf(from + index + 1) })
      );
    },
    totalCount: (self) => self.items.length,
    issueCount: (self) => self.more.issueCount ?? self.items.length,
    checkRunCount: (self) => countOf(self, "CheckRun"),
    checkRunCountsByState: (self) => countsOf(self, "CheckRun"),
    statusContextCount: (self) => countOf(self, "StatusContext"),
    statusContextCountsByState: (self) => countsOf(self, "StatusContext"),
    pageInfo: (self) => new Node("PageInfo", self),
  }),
  Count: typed<{ state: string; count: number }>({
    state: (self) => self.state,
    count: (self) => self.count,
  }),
  Edge: typed<{ item: unknown; cursor: string }>({
    node: (self) => self.item,
    cursor: (self) => self.cursor,
  }),
  PageInfo: typed<Connected>({
    hasNextPage: (self) => windowOf(self).to < self.items.length,
    hasPreviousPage: (self) => windowOf(self).from > 0,
    endCursor: (self) => {
      const { to, shown } = windowOf(self);
      return shown.length === 0 ? null : cursorOf(to);
    },
    startCursor: (self) => {
      const { from, shown } = windowOf(self);
      return shown.length === 0 ? null : cursorOf(from + 1);
    },
  }),
  RateLimit: typed<Actor>({
    limit: (actor, _, world) => world.bucket(actor, "graphql").limit,
    remaining: (actor, _, world) => world.bucket(actor, "graphql").remaining,
    used: (actor, _, world) => world.bucket(actor, "graphql").used,
    cost: () => 1,
    nodeCount: () => 1,
    resetAt: (actor, _, world) =>
      new Date(world.bucket(actor, "graphql").reset * 1000).toISOString().replace(/\.\d+Z$/, "Z"),
  }),
  Viewer: { ...userFields, ...typed<User>({ login: (user) => user.login }) },
  User: userFields,
  Bot: userFields,
  Organization: {
    ...userFields,
    ...typed<User>({ teams: (_, args) => connection("TeamConnection", [], args) }),
  },
  ReactionGroup: typed<string>({
    content: (content) => content,
    users: (_, args) => connection("ReactingUserConnection", [], args),
    reactors: (_, args) => connection("ReactorConnection", [], args),
  }),
  Repository: typed<World>({
    id: (world) => nodeId("R", world.id),
    databaseId: (world) => world.id,
    fullDatabaseId: (world) => String(world.id),
    name: (world) => world.name,
    nameWithOwner: (world) => world.slug,
    owner: (world) => person(world.ownerUser),
    url: (world) => `${web}/${world.slug}`,
    sshUrl: (world) => `git@github.com:${world.slug}.git`,
    homepageUrl: () => "",
    resourcePath: (world) => `/${world.slug}`,
    description: () => "A repository for a test",
    isPrivate: (world) => world.setting.visibility !== "public",
    visibility: (world) => world.setting.visibility.toUpperCase(),
    isFork: () => false,
    isArchived: () => false,
    isEmpty: () => false,
    isTemplate: () => false,
    isInOrganization: () => true,
    hasIssuesEnabled: () => true,
    hasWikiEnabled: () => false,
    hasProjectsEnabled: () => false,
    hasDiscussionsEnabled: () => false,
    viewerPermission: (world, _, __, call) =>
      call.actor.user === world.person ? "ADMIN" : "WRITE",
    viewerCanAdminister: (world, _, __, call) => call.actor.user === world.person,
    viewerHasStarred: () => false,
    viewerSubscription: () => "UNSUBSCRIBED",
    viewerDefaultMergeMethod: () => "MERGE",
    viewerDefaultCommitEmail: (world, _, __, call) => world.emailOf(call.actor.user),
    viewerPossibleCommitEmails: (world, _, __, call) => [world.emailOf(call.actor.user)],
    defaultBranchRef: (world) => refNode(world, "main"),
    parent: () => null,
    templateRepository: () => null,
    mergeCommitAllowed: () => true,
    squashMergeAllowed: () => true,
    rebaseMergeAllowed: () => true,
    autoMergeAllowed: () => true,
    deleteBranchOnMerge: () => false,
    mergeQueue: () => null,
    createdAt: (world) => world.started,
    updatedAt: (world) => world.started,
    pushedAt: (world) => world.activity[0]?.at ?? world.started,
    diskUsage: () => 1,
    forkCount: () => 0,
    stargazerCount: () => 0,
    primaryLanguage: () => null,
    licenseInfo: () => null,
    latestRelease: () => null,
    pullRequest: (world, args) => {
      const pull = world.pulls.find((one) => one.number === Number(args.number));
      if (pull === undefined)
        throw new Fault(
          "NOT_FOUND",
          `Could not resolve to a PullRequest with the number of ${args.number}.`
        );
      return pullNode(pull);
    },
    issueOrPullRequest: (world, args) => {
      const pull = world.pulls.find((one) => one.number === Number(args.number));
      if (pull === undefined)
        throw new Fault(
          "NOT_FOUND",
          `Could not resolve to an issue or pull request with the number of ${args.number}.`
        );
      return pullNode(pull);
    },
    issue: (_, args) => {
      throw new Fault(
        "NOT_FOUND",
        `Could not resolve to an Issue with the number of ${args.number}.`
      );
    },
    pullRequests: (world, args) => pullsNode(world.pulls, args),
    issues: (_, args) => connection("IssueConnection", [], args),
    ref: (world, args) => refNode(world, text(args.qualifiedName)),
    refs: async (world, args) => {
      const prefix = text(args.refPrefix, branchPrefix);
      const refs = [...(await world.git.refs(prefix))].map(
        ([ref, sha]) => new Node("Ref", { name: ref.slice(prefix.length), sha })
      );
      return connection("RefConnection", refs, args);
    },
    object: (world, args) => objectNode(world, text(args.expression ?? args.oid)),
    labels: (world, args) =>
      connection(
        "LabelConnection",
        world.labels.map((label) => new Node("Label", label)),
        args
      ),
    milestones: (_, args) => connection("MilestoneConnection", [], args),
    assignableUsers: (world, args) => connection("UserConnection", [person(world.person)], args),
    suggestedActors: (world, args) => connection("ActorConnection", [person(world.person)], args),
    collaborators: (world, args) => connection("UserConnection", [person(world.person)], args),
    pullRequestTemplates: () => [],
    issueTemplates: () => [],
    projectsV2: (_, args) => connection("ProjectV2Connection", [], args),
    languages: (_, args) => connection("LanguageConnection", [], args),
    repositoryTopics: (_, args) => connection("RepositoryTopicConnection", [], args),
    releases: (_, args) => connection("ReleaseConnection", [], args),
    branchProtectionRules: (_, args) => connection("BranchProtectionRuleConnection", [], args),
  }),
  PullRequest: typed<Pull>({
    ...commented,
    id: (pull) => nodeId("PR", pull.number),
    databaseId: (pull, _, world) => world.id * 1000 + pull.number,
    fullDatabaseId: (pull, _, world) => String(world.id * 1000 + pull.number),
    number: (pull) => pull.number,
    title: (pull) => pull.title,
    url: (pull, _, world) => `${web}/${world.slug}/pull/${pull.number}`,
    resourcePath: (pull, _, world) => `/${world.slug}/pull/${pull.number}`,
    state: (pull) => (pull.open ? "OPEN" : pull.merged === null ? "CLOSED" : "MERGED"),
    closed: (pull) => !pull.open,
    merged: (pull) => pull.merged !== null,
    isDraft: (pull) => pull.draft,
    locked: () => false,
    activeLockReason: () => null,
    updatedAt: (pull) => pull.updated,
    closedAt: (pull) => pull.closed,
    mergedAt: (pull) => pull.merged,
    lastEditedAt: () => null,
    mergedBy: (pull) => person(pull.mergedBy),
    mergeCommit: async (pull, _, world) =>
      pull.mergeSha === null ? null : node("Commit", await world.git.commit(pull.mergeSha)),
    potentialMergeCommit: () => null,
    mergeable: async (pull, _, world) =>
      !pull.open
        ? "UNKNOWN"
        : (await world.mergeTree(pull)) === undefined
          ? "CONFLICTING"
          : "MERGEABLE",
    mergeStateStatus: (pull, _, world) => world.mergeState(pull),
    canBeRebased: async (pull, _, world) =>
      pull.open && (await world.mergeTree(pull)) !== undefined,
    headRefName: (pull) => pull.headRef,
    headRefOid: (pull) => pull.headSha,
    headRef: (pull, _, world) => refNode(world, pull.headRef),
    headRepository: (_, __, world) => new Node("Repository", world),
    headRepositoryOwner: (_, __, world) => person(world.ownerUser),
    baseRefName: (pull) => pull.baseRef,
    baseRefOid: async (pull, _, world) =>
      (pull.open ? await world.git.find(`refs/heads/${pull.baseRef}`) : undefined) ?? pull.baseSha,
    baseRef: (pull, _, world) => refNode(world, pull.baseRef),
    baseRepository: (_, __, world) => new Node("Repository", world),
    repository: (_, __, world) => new Node("Repository", world),
    isCrossRepository: () => false,
    maintainerCanModify: () => false,
    additions: async (pull, _, world) =>
      (await world.filesOf(pull)).reduce((sum, file) => sum + file.additions, 0),
    deletions: async (pull, _, world) =>
      (await world.filesOf(pull)).reduce((sum, file) => sum + file.deletions, 0),
    changedFiles: async (pull, _, world) => (await world.filesOf(pull)).length,
    files: async (pull, args, world) =>
      connection(
        "PullRequestChangedFileConnection",
        (await world.filesOf(pull)).map((file) => new Node("PullRequestChangedFile", file)),
        args
      ),
    commits: async (pull, args, world) =>
      connection(
        "PullRequestCommitConnection",
        (await world.commitsOf(pull)).map((commit) => new Node("PullRequestCommit", commit)),
        args
      ),
    comments: (pull, args, world) =>
      connection(
        "IssueCommentConnection",
        world.commentsOf(pull).map((comment) => new Node("IssueComment", comment)),
        args
      ),
    reviews: (pull, args, world) => {
      const states = list(args.states).map(String);
      return connection(
        "PullRequestReviewConnection",
        world
          .reviewsOf(pull)
          .filter(
            (review) =>
              (states.length === 0 || states.includes(review.state)) &&
              (!args.author || [review.user.login, review.user.name].includes(text(args.author)))
          )
          .map((review) => new Node("PullRequestReview", review)),
        args
      );
    },
    latestReviews: (pull, args, world) =>
      connection("PullRequestReviewConnection", latestReviews(world, pull), args),
    latestOpinionatedReviews: (pull, args, world) =>
      connection(
        "PullRequestReviewConnection",
        latestReviews(world, pull, ["APPROVED", "CHANGES_REQUESTED", "DISMISSED"]),
        args
      ),
    viewerLatestReview: (pull, _, world, call) =>
      node(
        "PullRequestReview",
        world.reviewsOf(pull).findLast((review) => review.user.login === call.actor.user.login)
      ),
    reviewDecision: (pull, _, world) => world.decision(pull),
    reviewRequests: (pull, args) =>
      connection(
        "ReviewRequestConnection",
        pull.reviewers.map((user) => new Node("ReviewRequest", user)),
        args
      ),
    reviewThreads: (pull, args, world) =>
      connection("PullRequestReviewThreadConnection", threadsOf(world, pull), args),
    labels: (pull, args, world) =>
      connection(
        "LabelConnection",
        pull.labels.map((name) => new Node("Label", world.label(name))),
        args
      ),
    assignees: (pull, args) => connection("UserConnection", pull.assignees.map(person), args),
    assignedActors: (pull, args) =>
      connection("AssigneeConnection", pull.assignees.map(person), args),
    suggestedActors: (_, args, world) =>
      connection("AssigneeConnection", [person(world.person)], args),
    suggestedReviewerActors: (_, args, world) =>
      connection("ActorConnection", [person(world.person)], args),
    participants: (pull, args) => connection("UserConnection", [person(pull.user)], args),
    milestone: () => null,
    projectCards: (_, args) => connection("ProjectCardConnection", [], args),
    projectItems: (_, args) => connection("ProjectV2ItemConnection", [], args),
    closingIssuesReferences: (_, args) => connection("IssueConnection", [], args),
    timelineItems: (_, args) => connection("PullRequestTimelineItemsConnection", [], args),
    autoMergeRequest: (pull) => node("AutoMergeRequest", pull.auto),
    isInMergeQueue: () => false,
    isMergeQueueEnabled: () => false,
    mergeQueueEntry: () => null,
    stack: () => null,
    statusCheckRollup: (pull, _, world) => rollupNode(world, pull.headSha),
    viewerCanUpdate: () => true,
    viewerCanEnableAutoMerge: () => true,
    viewerCanMergeAsAdmin: () => false,
    viewerMergeHeadlineText: (pull) => `${pull.title} (#${pull.number})`,
    viewerMergeBodyText: (pull) => pull.body,
  }),
  PullRequestCommit: typed<Commit>({
    id: (commit) => nodeId("PRC", commit.sha),
    commit: (commit) => new Node("Commit", commit),
    url: (commit, _, world) => `${web}/${world.slug}/commit/${commit.sha}`,
  }),
  PullRequestChangedFile: typed<ChangedFile>({
    path: (file) => file.path,
    additions: (file) => file.additions,
    deletions: (file) => file.deletions,
    changeType: (file) => (file.status === "removed" ? "DELETED" : file.status.toUpperCase()),
    viewerViewedState: () => "UNVIEWED",
  }),
  ReviewRequest: typed<User>({
    requestedReviewer: (user) => person(user),
    asCodeOwner: () => false,
  }),
  AutoMergeRequest: typed<NonNullable<Pull["auto"]>>({
    authorEmail: (auto, _, world) => world.emailOf(auto.by),
    commitBody: (auto) => auto.body ?? null,
    commitHeadline: (auto) => auto.title ?? null,
    enabledAt: (auto) => auto.at,
    enabledBy: (auto) => person(auto.by),
    mergeMethod: (auto) => auto.method.toUpperCase(),
  }),
  Ref: typed<{ name: string; sha: string }>({
    id: (ref) => nodeId("REF", Buffer.from(`refs/heads/${ref.name}`).toString("base64url")),
    name: (ref) => ref.name,
    prefix: () => branchPrefix,
    repository: (_, __, world) => new Node("Repository", world),
    target: async (ref, _, world) => node("Commit", await world.git.commit(ref.sha)),
    associatedPullRequests: (ref, args, world) =>
      pullsNode(
        world.pulls.filter((pull) => pull.headRef === ref.name),
        args
      ),
    branchProtectionRule: () => null,
    refUpdateRule: () => null,
    compare: async (ref, args, world) => {
      const head = await world.git.find(text(args.headRef));
      return head === undefined ? null : new Node("Comparison", { base: ref.sha, head });
    },
  }),
  Comparison: typed<{ base: string; head: string }>({
    aheadBy: (self, _, world) => world.git.count(`${self.base}..${self.head}`),
    behindBy: (self, _, world) => world.git.count(`${self.head}..${self.base}`),
    status: async (self, _, world) => {
      const [ahead, behind] = [
        await world.git.count(`${self.base}..${self.head}`),
        await world.git.count(`${self.head}..${self.base}`),
      ];
      return ahead === 0
        ? behind === 0
          ? "IDENTICAL"
          : "BEHIND"
        : behind === 0
          ? "AHEAD"
          : "DIVERGED";
    },
    commits: async (self, args, world) =>
      connection(
        "ComparisonCommitConnection",
        (await world.git.commits(["--reverse", `${self.base}..${self.head}`])).map(
          (commit) => new Node("Commit", commit)
        ),
        args
      ),
  }),
  Commit: typed<Commit>({
    id: (commit) => nodeId("C", commit.sha),
    file: async (commit, { path }, world) => {
      const { status, out } = await world.git.run([
        "rev-parse",
        "--verify",
        `${commit.sha}:${path}`,
      ]);
      if (status !== 0) return null;
      return new Node("TreeFile", { oid: out.toString().trim(), path: text(path) });
    },
    oid: (commit) => commit.sha,
    abbreviatedOid: (commit) => commit.sha.slice(0, 7),
    message: (commit) => commit.message,
    messageHeadline: (commit) => commit.message.split("\n")[0],
    messageBody: (commit) => commit.message.split("\n").slice(1).join("\n").trim(),
    authoredDate: (commit) => commit.author.date,
    committedDate: (commit) => commit.committer.date,
    pushedDate: () => null,
    author: (commit) => new Node("GitActor", commit.author),
    committer: (commit) => new Node("GitActor", commit.committer),
    authors: (commit, args) =>
      connection("GitActorConnection", [new Node("GitActor", commit.author)], args),
    parents: async (commit, args, world) =>
      connection(
        "CommitConnection",
        await Promise.all(
          commit.parents.map(async (sha) => node("Commit", await world.git.commit(sha)))
        ),
        args
      ),
    tree: (commit) => new Node("Tree", { oid: commit.tree, path: commit.tree }),
    url: (commit, _, world) => `${web}/${world.slug}/commit/${commit.sha}`,
    repository: (_, __, world) => new Node("Repository", world),
    signature: () => null,
    status: (commit, _, world) =>
      world.latestStatusesOn(commit.sha).length === 0 ? null : new Node("Status", commit.sha),
    statusCheckRollup: (commit, _, world) => rollupNode(world, commit.sha),
    checkSuites: (commit, args, world) =>
      connection(
        "CheckSuiteConnection",
        world.suites
          .filter((suite) => suite.sha === commit.sha)
          .map((suite) => new Node("CheckSuite", suite)),
        args
      ),
    associatedPullRequests: async (commit, args, world) => {
      const found = [];
      for (const pull of world.pulls)
        if (
          pull.mergeSha === commit.sha ||
          (await world.commitsOf(pull)).some((one) => one.sha === commit.sha)
        )
          found.push(pull);
      return pullsNode(found, args);
    },
    history: async (commit, args, world) =>
      connection(
        "CommitHistoryConnection",
        (await world.git.commits(["-1000", commit.sha])).map((one) => new Node("Commit", one)),
        args
      ),
  }),
  TreeFile: typed<{ oid: string; path: string }>({
    oid: (file) => file.oid,
    path: (file) => file.path,
    name: (file) => file.path.split("/").at(-1),
    object: (file) => new Node("Blob", file),
  }),
  GitActor: typed<Commit["author"]>({
    name: (actor) => actor.name,
    email: (actor) => actor.email,
    date: (actor) => actor.date,
    avatarUrl: () => "",
    user: (actor, _, world) => {
      const user = world.userOfEmail(actor.email);
      return user?.type === "User" ? person(user) : null;
    },
  }),
  Tree: typed<{ oid: string; path: string }>({
    oid: (tree) => tree.oid,
    id: (tree) => nodeId("T", tree.oid),
    entries: async (tree, _, world) =>
      (await world.git.text(["ls-tree", "-z", tree.oid]))
        .split("\0")
        .filter(Boolean)
        .map((line) => new Node("TreeEntry", line)),
  }),
  TreeEntry: typed<string>({
    name: (line) => line.split("\t")[1],
    path: (line) => line.split("\t")[1],
    type: (line) => line.split(/\s/)[1],
    oid: (line) => line.split(/\s/)[2],
    mode: (line) => Number.parseInt(text(line.split(/\s/)[0]), 8),
    object: (line) => {
      const [, type, oid] = line.split(/\s/);
      return new Node(type === "tree" ? "Tree" : "Blob", { oid, path: oid });
    },
  }),
  Blob: typed<{ oid: string; path: string }>({
    oid: (blob) => blob.oid,
    id: (blob) => nodeId("B", blob.oid),
    text: async (blob, _, world) =>
      (await world.git.run(["cat-file", "blob", blob.oid])).out.toString(),
    byteSize: async (blob, _, world) => Number(await world.git.text(["cat-file", "-s", blob.oid])),
    isBinary: async (blob, _, world) =>
      (await world.git.run(["cat-file", "blob", blob.oid])).out.includes(0),
    isTruncated: () => false,
  }),
  Label: typed<Label>({
    id: (label) => nodeId("LA", label.id),
    name: (label) => label.name,
    color: (label) => label.color,
    description: (label) => label.description,
    createdAt: (_, __, world) => world.started,
    updatedAt: (_, __, world) => world.started,
    isDefault: () => false,
    url: (label, _, world) => `${web}/${world.slug}/labels/${encodeURIComponent(label.name)}`,
  }),
  IssueComment: typed<Comment>({
    ...commented,
    id: (comment) => nodeId("IC", comment.id),
    databaseId: (comment) => comment.id,
    fullDatabaseId: (comment) => String(comment.id),
    url: (comment, _, world) => commentJson(world, comment).html_url,
    updatedAt: (comment) => comment.updated,
    lastEditedAt: (comment) => (comment.updated === comment.at ? null : comment.updated),
    publishedAt: (comment) => comment.at,
    isMinimized: (comment) => comment.minimized !== null,
    minimizedReason: (comment) => text(comment.minimized).toLowerCase(),
    pullRequest: (comment, _, world) => pullNode(world.pull(comment.number)),
    repository: (_, __, world) => new Node("Repository", world),
    viewerCanUpdate: () => true,
  }),
  PullRequestReview: typed<Review>({
    ...commented,
    id: (review) => nodeId("PRR", review.id),
    databaseId: (review) => review.id,
    fullDatabaseId: (review) => String(review.id),
    state: (review) => review.state,
    submittedAt: (review) => review.submitted,
    updatedAt: (review) => review.submitted ?? review.at,
    url: (review, _, world) => reviewJson(world, review).html_url,
    commit: async (review, _, world) => node("Commit", await world.git.commit(review.commit)),
    pullRequest: (review, _, world) => pullNode(world.pull(review.number)),
    onBehalfOf: (_, args) => connection("TeamConnection", [], args),
    comments: (review, args, world) =>
      connection(
        "PullRequestReviewCommentConnection",
        world.reviewComments
          .filter((comment) => comment.review === review.id)
          .map((comment) => new Node("PullRequestReviewComment", comment)),
        args
      ),
  }),
  PullRequestReviewThread: typed<Thread>({
    id: ({ root }) => nodeId("PRRT", root.id),
    isResolved: ({ root }) => root.resolvedBy !== null,
    resolvedBy: ({ root }) => person(root.resolvedBy),
    isOutdated: ({ root }, _, world) => world.pull(root.number).headSha !== root.commit,
    isCollapsed: ({ root }) => root.resolvedBy !== null,
    path: ({ root }) => root.path,
    line: ({ root }) => root.line,
    originalLine: ({ root }) => root.line,
    startLine: ({ root }) => root.startLine,
    originalStartLine: ({ root }) => root.startLine,
    diffSide: ({ root }) => root.side,
    startDiffSide: ({ root }) => root.startSide,
    subjectType: ({ root }) => (root.line === null ? "FILE" : "LINE"),
    viewerCanReply: () => true,
    viewerCanResolve: ({ root }) => root.resolvedBy === null,
    viewerCanUnresolve: ({ root }) => root.resolvedBy !== null,
    pullRequest: ({ root }, _, world) => pullNode(world.pull(root.number)),
    comments: ({ root }, args, world) =>
      connection(
        "PullRequestReviewCommentConnection",
        world.reviewComments
          .filter((comment) => comment === root || comment.replyTo === root.id)
          .map((comment) => new Node("PullRequestReviewComment", comment)),
        args
      ),
  }),
  PullRequestReviewComment: typed<ReviewComment>({
    ...commented,
    id: (comment) => nodeId("PRRC", comment.id),
    databaseId: (comment) => comment.id,
    fullDatabaseId: (comment) => String(comment.id),
    url: (comment, _, world) => reviewCommentJson(world, comment).html_url,
    updatedAt: (comment) => comment.updated,
    path: (comment) => comment.path,
    line: (comment) => comment.line,
    originalLine: (comment) => comment.line,
    startLine: (comment) => comment.startLine,
    originalStartLine: (comment) => comment.startLine,
    position: (comment) => comment.hunk.split("\n").length - 1,
    originalPosition: (comment) => comment.hunk.split("\n").length - 1,
    diffHunk: (comment) => comment.hunk,
    outdated: (comment, _, world) => world.pull(comment.number).headSha !== comment.commit,
    state: () => "SUBMITTED",
    replyTo: (comment, _, world) =>
      node(
        "PullRequestReviewComment",
        world.reviewComments.find((one) => one.id === comment.replyTo)
      ),
    commit: async (comment, _, world) => node("Commit", await world.git.commit(comment.commit)),
    originalCommit: async (comment, _, world) =>
      node("Commit", await world.git.commit(comment.commit)),
    pullRequestReview: (comment, _, world) =>
      node(
        "PullRequestReview",
        world.reviews.find((review) => review.id === comment.review)
      ),
    pullRequest: (comment, _, world) => pullNode(world.pull(comment.number)),
  }),
  Status: typed<string>({
    id: (sha) => nodeId("S", sha),
    state: (sha, _, world) => world.rollup(sha),
    contexts: (sha, _, world) =>
      world.latestStatusesOn(sha).map((status) => new Node("StatusContext", status)),
  }),
  StatusCheckRollup: typed<string>({
    id: (sha) => nodeId("SCR", sha),
    state: (sha, _, world) => world.rollup(sha),
    contexts: (sha, args, world) =>
      connection("StatusCheckRollupContextConnection", contextsOf(world, sha), args),
    commit: async (sha, _, world) => node("Commit", await world.git.commit(sha)),
  }),
  StatusContext: typed<Status>({
    id: (status) => nodeId("SC", status.id),
    context: (status) => status.context,
    state: (status) => status.state.toUpperCase(),
    targetUrl: (status) => status.target,
    description: (status) => status.description,
    createdAt: (status) => status.at,
    creator: (status) => person(status.user),
    avatarUrl: () => "",
    isRequired: () => false,
  }),
  CheckRun: typed<{ run: Run; suite: Suite }>({
    id: ({ run }) => nodeId("CR", run.id),
    databaseId: ({ run }) => run.id,
    name: ({ run }) => run.name,
    status: ({ run }) => run.status.toUpperCase(),
    conclusion: ({ run }) => run.conclusion?.toUpperCase() ?? null,
    startedAt: ({ run }) => run.started,
    completedAt: ({ run }) => run.completed,
    detailsUrl: ({ run, suite }, _, world) => runUrl(world, suite, run),
    url: ({ run, suite }, _, world) => runUrl(world, suite, run),
    permalink: ({ run, suite }, _, world) => runUrl(world, suite, run),
    title: ({ run }) => run.output.title,
    summary: ({ run }) => run.output.summary,
    text: ({ run }) => run.output.text,
    externalId: () => "",
    isRequired: ({ run }, _, world) => world.setting.holdMerge && run.name === "ci",
    checkSuite: ({ suite }) => new Node("CheckSuite", suite),
    annotations: (_, args) => connection("CheckAnnotationConnection", [], args),
  }),
  CheckSuite: typed<Suite>({
    id: (suite) => nodeId("CS", suite.id),
    databaseId: (suite) => suite.id,
    status: (suite) => suiteState(suite).status.toUpperCase(),
    conclusion: (suite) => suiteState(suite).conclusion?.toUpperCase() ?? null,
    createdAt: (suite) => suite.at,
    updatedAt: (suite) => suite.updated,
    app: (suite) => new Node("App", suite.app),
    branch: (suite, _, world) => refNode(world, suite.branch),
    commit: async (suite, _, world) => node("Commit", await world.git.commit(suite.sha)),
    url: (suite, _, world) =>
      `${web}/${world.slug}/commit/${suite.sha}/checks?check_suite_id=${suite.id}`,
    workflowRun: (suite) => node("WorkflowRun", suite.workflow && suite),
    checkRuns: (suite, args) =>
      connection(
        "CheckRunConnection",
        suite.runs.map((run) => new Node("CheckRun", { run, suite })),
        args
      ),
  }),
  WorkflowRun: typed<Suite>({
    id: (suite) => nodeId("WFR", suite.workflow?.id ?? 0),
    databaseId: (suite) => suite.workflow?.id,
    event: (suite) => suite.workflow?.event,
    runNumber: (suite) => suite.workflow?.id,
    runAttempt: (suite) => suite.workflow?.attempt,
    createdAt: (suite) => suite.at,
    updatedAt: (suite) => suite.updated,
    url: (suite, _, world) => `${web}/${world.slug}/actions/runs/${suite.workflow?.id}`,
    workflow: () => new Node("Workflow", "ci"),
    checkSuite: (suite) => new Node("CheckSuite", suite),
  }),
  Workflow: typed<string>({
    id: () => nodeId("W", 1),
    databaseId: () => 1,
    name: (name) => name,
    state: () => "ACTIVE",
  }),
  App: typed<Suite["app"]>({
    id: (app) => nodeId("A", app.id),
    databaseId: (app) => app.id,
    slug: (app) => app.slug,
    name: (app) => app.name,
  }),
  Mutation: mutations(),
};

const countOf = (self: Connected, type: string) =>
  self.items.filter((item) => item instanceof Node && item.type === type).length;
function countsOf(self: Connected, type: string) {
  const counts = new Map<string, number>();
  for (const item of self.items) {
    if (!(item instanceof Node) || item.type !== type) continue;
    const state =
      type === "StatusContext"
        ? (item.self as Status).state
        : ((item.self as { run: Run }).run.conclusion ?? (item.self as { run: Run }).run.status);
    counts.set(state.toUpperCase(), (counts.get(state.toUpperCase()) ?? 0) + 1);
  }
  return [...counts].map(([state, count]) => new Node("Count", { state, count }));
}

async function byNode(world: World, id: string): Promise<Node | null> {
  const [, kind = "", rest = ""] = /^([A-Z]+)_(.+)$/.exec(id) ?? [];
  const number = Number(rest);
  const found = <T extends { id: number }>(type: string, items: T[]) =>
    node(
      type,
      items.find((item) => item.id === number)
    );
  let answer: Node | null = null;
  if (kind === "R" && number === world.id) answer = new Node("Repository", world);
  if (kind === "PR") answer = pullNode(world.pulls.find((pull) => pull.number === number));
  if (kind === "IC") answer = found("IssueComment", world.comments);
  if (kind === "PRR") answer = found("PullRequestReview", world.reviews);
  if (kind === "PRRC") answer = found("PullRequestReviewComment", world.reviewComments);
  if (kind === "LA") answer = found("Label", world.labels);
  if (kind === "CS") answer = found("CheckSuite", world.suites);
  if (kind === "C") answer = node("Commit", await world.git.commit(rest));
  if (kind === "REF") answer = await refNode(world, Buffer.from(rest, "base64url").toString());
  if (kind === "PRRT") {
    const root = world.reviewComments.find((comment) => comment.id === number);
    answer = root === undefined ? null : new Node("PullRequestReviewThread", { root });
  }
  if (kind === "CR") {
    const suite = world.suites.find((one) => one.runs.some((run) => run.id === number));
    answer = node("CheckRun", suite && { suite, run: suite.runs.find((run) => run.id === number) });
  }
  if (["U", "O", "BOT"].includes(kind))
    answer = person(
      [world.person, world.ownerUser, ...world.apps.map((app) => app.bot)].find(
        (user) => user.id === number
      )
    );
  if (answer === null)
    throw new Fault("NOT_FOUND", `Could not resolve to a node with the global id of '${id}'`);
  return answer;
}

async function userById(world: World, id: unknown): Promise<User> {
  const found = [world.person, world.ownerUser, ...world.apps.map((app) => app.bot)].find(
    (user) => userJson(user).node_id === id
  );
  if (found === undefined)
    throw new Fault("NOT_FOUND", `Could not resolve to a node with the global id of '${id}'`);
  return found;
}

function mutations(): Fields {
  const payload = (fields: Obj) => new Node("Payload", fields);
  const one = async <T>(world: World, id: unknown, type: string): Promise<T> => {
    const found = await byNode(world, text(id));
    if (found?.type !== type)
      throw new Fault("NOT_FOUND", `Could not resolve to a node with the global id of '${id}'`);
    return found.self as T;
  };
  type Work = (input: Obj, world: World, call: Call) => Promise<Obj>;
  const made = (permission: string, work: Work) =>
    typed<null>({
      run: async (_, args, world, call) => {
        need(call.actor, permission);
        const input = record(args.input);
        return payload({
          ...(await work(input, world, call)),
          clientMutationId: input.clientMutationId ?? null,
          actor: person(call.actor.user),
        });
      },
    }).run as Resolver;
  const onPull = (
    key: string,
    work: (pull: Pull, input: Obj, world: World, call: Call) => Promise<unknown>,
    permission = "pull_requests"
  ) =>
    made(permission, async (input, world, call) => {
      const pull = await one<Pull>(world, input[key], "PullRequest");
      await work(pull, input, world, call);
      return { pullRequest: pullNode(pull), [key.replace(/Id$/, "")]: pullNode(pull) };
    });
  return {
    createPullRequest: made("pull_requests", async (input, world, { actor }) => {
      if (input.repositoryId !== nodeId("R", world.id))
        throw new Fault(
          "NOT_FOUND",
          `Could not resolve to a node with the global id of '${input.repositoryId}'`
        );
      const pull = await world.createPull(actor, {
        title: input.title,
        body: input.body,
        head: input.headRefName,
        base: input.baseRefName,
        draft: input.draft,
      });
      return { pullRequest: pullNode(pull) };
    }),
    updatePullRequest: onPull("pullRequestId", async (pull, input, world, { actor }) => {
      await world.editPull(actor, pull, {
        title: input.title,
        body: input.body,
        base: input.baseRefName,
        state: input.state,
      });
      if (Array.isArray(input.labelIds)) {
        const labels = input.labelIds.map((id) =>
          world.labels.find((l) => nodeId("LA", l.id) === id)
        );
        await world.setLabels(
          actor,
          pull,
          labels.flatMap((label) => label?.name ?? [])
        );
      }
    }),
    closePullRequest: onPull("pullRequestId", (pull, _, world, { actor }) =>
      world.editPull(actor, pull, { state: "closed" })
    ),
    reopenPullRequest: onPull("pullRequestId", (pull, _, world, { actor }) =>
      world.editPull(actor, pull, { state: "open" })
    ),
    mergePullRequest: onPull(
      "pullRequestId",
      (pull, input, world, { actor }) =>
        world.merge(actor, pull, {
          method: text(input.mergeMethod, "MERGE"),
          title: input.commitHeadline,
          body: input.commitBody,
          sha: input.expectedHeadOid,
        }),
      "contents"
    ),
    enablePullRequestAutoMerge: onPull("pullRequestId", async (pull, input, world, { actor }) => {
      if ((await world.mergeState(pull)) === "CLEAN")
        throw new Fault("UNPROCESSABLE", "Pull request Pull request is in clean status");
      pull.auto = {
        method: text(input.mergeMethod, "MERGE").toLowerCase(),
        by: actor.user,
        at: now(),
        ...(maybe(input.commitHeadline) ? { title: text(input.commitHeadline) } : {}),
        ...(maybe(input.commitBody) === undefined ? {} : { body: text(input.commitBody) }),
      };
      await world.tell("pull_request", "auto_merge_enabled", actor, pull);
    }),
    disablePullRequestAutoMerge: onPull("pullRequestId", async (pull, _, world, { actor }) => {
      pull.auto = null;
      await world.tell("pull_request", "auto_merge_disabled", actor, pull);
    }),
    markPullRequestReadyForReview: onPull("pullRequestId", async (pull, _, world, { actor }) => {
      pull.draft = false;
      pull.updated = now();
      await world.tell("pull_request", "ready_for_review", actor, pull);
    }),
    convertPullRequestToDraft: onPull("pullRequestId", async (pull, _, world, { actor }) => {
      pull.draft = true;
      pull.updated = now();
      await world.tell("pull_request", "converted_to_draft", actor, pull);
    }),
    updatePullRequestBranch: onPull("pullRequestId", (pull, _, world, { actor }) =>
      updateBranch(world, actor, pull)
    ),
    requestReviews: onPull("pullRequestId", async (pull, input, world, { actor }) => {
      const ids = [...list(input.userIds), ...list(input.botIds)];
      const users = await Promise.all(ids.map((id) => userById(world, id)));
      const logins = users.map((user) => user.login);
      await askReviewers(world, actor, pull, logins);
    }),
    requestReviewsByLogin: onPull("pullRequestId", (pull, input, world, { actor }) =>
      askReviewers(
        world,
        actor,
        pull,
        [...list(input.userLogins), ...list(input.botLogins)].map(String)
      )
    ),
    addLabelsToLabelable: onPull("labelableId", async (pull, input, world, { actor }) => {
      const names = world.labels
        .filter((label) => list(input.labelIds).includes(nodeId("LA", label.id)))
        .map((label) => label.name);
      await world.setLabels(actor, pull, [...pull.labels, ...names]);
    }),
    removeLabelsFromLabelable: onPull("labelableId", async (pull, input, world, { actor }) => {
      const gone = world.labels
        .filter((label) => list(input.labelIds).includes(nodeId("LA", label.id)))
        .map((label) => label.name);
      await world.setLabels(
        actor,
        pull,
        pull.labels.filter((name) => !gone.includes(name))
      );
    }),
    replaceActorsForAssignable: onPull("assignableId", async (pull, input, world) => {
      const named = [...list(input.actorLogins).map((login) => world.user(text(login)))];
      for (const id of list(input.actorIds)) named.push(await userById(world, id));
      pull.assignees = named.flatMap((user) => user ?? []);
    }),
    addPullRequestReview: made("pull_requests", async (input, world, { actor }) => {
      const pull = await one<Pull>(world, input.pullRequestId, "PullRequest");
      const review = await world.review(actor, pull, {
        event: input.event,
        body: input.body,
        commit_id: input.commitOID,
        comments: [...list(input.comments), ...list(input.threads)],
      });
      return { pullRequestReview: new Node("PullRequestReview", review) };
    }),
    submitPullRequestReview: made("pull_requests", async (input, world, { actor }) => {
      const review =
        input.pullRequestReviewId === undefined || input.pullRequestReviewId === null
          ? world
              .reviewsOf(await one<Pull>(world, input.pullRequestId, "PullRequest"))
              .find((one) => one.state === "PENDING" && one.user.login === actor.user.login)
          : await one<Review>(world, input.pullRequestReviewId, "PullRequestReview");
      if (review === undefined) throw new Fault("NOT_FOUND", "Could not find a pending review");
      await submitReview(world, actor, review, text(input.event), maybe(input.body));
      return { pullRequestReview: new Node("PullRequestReview", review) };
    }),
    dismissPullRequestReview: made("pull_requests", async (input, world, { actor }) => {
      const review = await one<Review>(world, input.pullRequestReviewId, "PullRequestReview");
      review.state = "DISMISSED";
      await world.tellReview("dismissed", actor, world.pull(review.number), review);
      return { pullRequestReview: new Node("PullRequestReview", review) };
    }),
    addPullRequestReviewThread: made("pull_requests", async (input, world, { actor }) => {
      const pending = maybe(input.pullRequestReviewId);
      const review =
        pending === undefined ? undefined : await one<Review>(world, pending, "PullRequestReview");
      const pull =
        review === undefined
          ? await one<Pull>(world, input.pullRequestId, "PullRequest")
          : world.pull(review.number);
      if (review === undefined) {
        const made = await world.review(actor, pull, { event: "COMMENT", comments: [input] });
        const root = world.reviewComments.find((comment) => comment.review === made.id);
        return { thread: node("PullRequestReviewThread", root && { root }) };
      }
      const files = await world.filesOf(pull);
      const root = world.place(actor, pull, review.id, review.commit, files, input);
      world.reviewComments.push(root);
      return { thread: new Node("PullRequestReviewThread", { root }) };
    }),
    addPullRequestReviewThreadReply: made("pull_requests", async (input, world, { actor }) => {
      const thread = await one<Thread>(
        world,
        input.pullRequestReviewThreadId,
        "PullRequestReviewThread"
      );
      const reply = await world.reply(actor, thread.root, text(input.body));
      return { comment: new Node("PullRequestReviewComment", reply) };
    }),
    resolveReviewThread: made("pull_requests", async (input, world, { actor }) => {
      const thread = await one<Thread>(world, input.threadId, "PullRequestReviewThread");
      thread.root.resolvedBy = actor.user;
      return { thread: new Node("PullRequestReviewThread", thread) };
    }),
    unresolveReviewThread: made("pull_requests", async (input, world) => {
      const thread = await one<Thread>(world, input.threadId, "PullRequestReviewThread");
      thread.root.resolvedBy = null;
      return { thread: new Node("PullRequestReviewThread", thread) };
    }),
    updatePullRequestReviewComment: made("pull_requests", async (input, world) => {
      const comment = await one<ReviewComment>(
        world,
        input.pullRequestReviewCommentId,
        "PullRequestReviewComment"
      );
      comment.body = text(input.body);
      comment.updated = now();
      return { pullRequestReviewComment: new Node("PullRequestReviewComment", comment) };
    }),
    addComment: made("issues", async (input, world, { actor }) => {
      const pull = await one<Pull>(world, input.subjectId, "PullRequest");
      const comment = new Node("IssueComment", await world.comment(actor, pull, text(input.body)));
      return {
        commentEdge: new Node("Edge", { item: comment, cursor: "" }),
        subject: pullNode(pull),
      };
    }),
    updateIssueComment: made("issues", async (input, world, { actor }) => {
      const comment = await one<Comment>(world, input.id, "IssueComment");
      comment.body = text(input.body);
      comment.updated = now();
      world.tellComment("edited", actor, world.pull(comment.number), comment);
      return { issueComment: new Node("IssueComment", comment) };
    }),
    deleteIssueComment: made("issues", async (input, world, { actor }) => {
      const comment = await one<Comment>(world, input.id, "IssueComment");
      world.comments.splice(world.comments.indexOf(comment), 1);
      world.tellComment("deleted", actor, world.pull(comment.number), comment);
      return {};
    }),
    minimizeComment: made("issues", async (input, world) => {
      const found = await byNode(world, text(input.subjectId));
      if (found?.type === "IssueComment")
        (found.self as Comment).minimized = text(input.classifier);
      return { minimizedComment: found };
    }),
  };
}

async function graphql(world: World, call: Call) {
  const { operations, fragments } = parseQuery(text(call.body.query));
  const wanted = maybe(call.body.operationName);
  const operation = operations.find((one) => !wanted || one.name === wanted) ?? operations[0];
  if (operation === undefined)
    throw new Refusal(400, "A query attribute must be specified and must be a string.");
  const variables: Obj = {};
  const missing = new Set<string>();
  const errors: Obj[] = [];
  const plain = (value: Value): unknown => {
    if ("variable" in value) return variables[value.variable];
    if ("list" in value) return value.list.map(plain);
    if ("object" in value) return Object.fromEntries(value.object.map(([k, v]) => [k, plain(v)]));
    return value.is;
  };
  for (const [name, value] of operation.defaults) variables[name] = plain(value);
  Object.assign(variables, record(call.body.variables));
  const given = (pairs: [string, Value][]) =>
    Object.fromEntries(
      pairs.map(([name, value]) => [name, plain(value)]).filter(([, value]) => value !== undefined)
    ) as Obj;
  const typeOf = (on: Node) =>
    on.type === "Connection"
      ? (on.self as Connected).type
      : on.type === "Viewer"
        ? "User"
        : on.type;
  const gather = (on: Node, selections: Selection[], into: Map<string, Selection>) => {
    for (const selection of selections) {
      const shown = selection.directives.every(
        (one) => Boolean(given(one.args).if) === (one.name === "include")
      );
      if (!shown) continue;
      if (selection.kind === "field") {
        const held = into.get(selection.alias);
        into.set(
          selection.alias,
          held === undefined
            ? selection
            : { ...held, selections: [...held.selections, ...selection.selections] }
        );
        continue;
      }
      const fragment =
        selection.kind === "spread"
          ? fragments.get(selection.name)
          : { on: selection.name, selections: selection.selections };
      if (fragment === undefined) throw new Fault("PARSE", `Unknown fragment ${selection.name}`);
      if (
        fragment.on === "" ||
        abstract.has(fragment.on) ||
        [on.type, typeOf(on)].includes(fragment.on)
      )
        gather(on, fragment.selections, into);
    }
    return into;
  };
  const finish = async (
    value: unknown,
    selections: Selection[],
    path: (string | number)[]
  ): Promise<unknown> => {
    if (Array.isArray(value))
      return Promise.all(value.map((item, index) => finish(item, selections, [...path, index])));
    if (!(value instanceof Node)) return value ?? null;
    return object(value, selections, path);
  };
  const object = async (on: Node, selections: Selection[], path: (string | number)[]) => {
    const answer: Obj = {};
    for (const [alias, field] of gather(on, selections, new Map())) {
      if (field.name === "__typename") {
        answer[alias] = typeOf(on);
        continue;
      }
      const at = [...path, alias];
      const held = on.type === "Payload" ? record(on.self)[field.name] : undefined;
      const resolver = types[on.type]?.[field.name];
      if (on.type !== "Payload" && resolver === undefined) {
        missing.add(`${typeOf(on)}.${field.name}`);
        continue;
      }
      if (on.type === "Payload" && held === undefined) missing.add(`Payload.${field.name}`);
      try {
        const value =
          resolver === undefined
            ? held
            : await resolver(on.self as never, given(field.args), world, call);
        answer[alias] = await finish(value, field.selections, at);
      } catch (error) {
        if (!(error instanceof Fault || error instanceof Refusal)) throw error;
        answer[alias] = null;
        const details =
          error instanceof Refusal
            ? list(error.more.errors).map((one) => text(one, text(record(one).message)))
            : [];
        errors.push({
          type:
            error instanceof Fault
              ? error.kind
              : error.status === 403
                ? "FORBIDDEN"
                : "UNPROCESSABLE",
          path: at,
          locations: [{ line: 1, column: 1 }],
          message: details.filter(Boolean).join(", ") || error.message,
        });
      }
    }
    return answer;
  };
  const root = new Node(operation.kind === "mutation" ? "Mutation" : "Query", null);
  const data = await object(root, operation.selections, []);
  if (missing.size > 0) {
    const names = [...missing].join(", ");
    return new Made(501, {
      message: `the GitHub stand-in has no GraphQL field ${names}`,
      missing: [...missing],
      errors: [{ message: `the GitHub stand-in has no GraphQL field ${names}` }],
    });
  }
  return { data, ...(errors.length > 0 ? { errors } : {}) };
}

function credential(request: Request): string | undefined {
  const [, scheme = "", value = ""] =
    /^(\S+)\s+(\S+)$/.exec(request.headers.get("authorization") ?? "") ?? [];
  if (!/^basic$/i.test(scheme)) return value || undefined;
  const [user = "", ...rest] = Buffer.from(value, "base64").toString().split(":");
  const password = rest.join(":");
  return (password === "" || password === "x-oauth-basic" ? user : password) || undefined;
}

function actorOf(world: World, request: Request, trusted: boolean): Actor | undefined {
  const token = credential(request);
  if (token === undefined)
    return trusted ? { name: world.person.login, user: world.person } : undefined;
  const minted = world.tokens.get(token);
  if (minted !== undefined) {
    if (minted.expires <= Date.now()) throw new Refusal(401, "Bad credentials");
    const { app, permissions } = minted;
    return { name: app.slug, user: app.bot, app, permissions };
  }
  if (token.startsWith("ghs_")) throw new Refusal(401, "Bad credentials");
  if (/^ey[\w-]+\.[\w-]+\.[\w-]+$/.test(token)) {
    let claims: Obj;
    try {
      claims = record(JSON.parse(Buffer.from(text(token.split(".")[1]), "base64url").toString()));
    } catch {
      throw new Refusal(401, "A JSON web token could not be decoded");
    }
    const app = world.apps.find((one) =>
      [String(one.id), `Iv1.${one.id}`].includes(String(claims.iss))
    );
    if (app === undefined) throw new Refusal(404, "Integration not found");
    if (Number(claims.exp) * 1000 <= Date.now())
      throw new Refusal(401, "'Expiration time' claim ('exp') is too far in the past");
    return { name: `${app.slug} key`, user: app.bot, app, jwt: true };
  }
  return { name: world.person.login, user: world.person };
}

const gitPath =
  /^\/([^/]+)\/([^/]+?)(?:\.git)?\/(info\/refs|git-upload-pack|git-receive-pack|HEAD)$/;

async function serveGit(world: World, call: Call, signedIn: boolean, match: RegExpExecArray) {
  const [, owner, name, service = ""] = match;
  const challenge = (message: string) =>
    new Response(message, { status: 401, headers: { "WWW-Authenticate": 'Basic realm="GitHub"' } });
  const push =
    service === "git-receive-pack" || call.url.searchParams.get("service") === "git-receive-pack";
  if (!signedIn && (push || world.setting.requireLogin))
    return challenge("No anonymous write access.");
  if (!world.named(owner, name)) return new Response("Repository not found.", { status: 404 });
  if (push && call.actor.permissions !== undefined && call.actor.permissions.contents !== "write")
    return new Response("Write access to repository not granted.", { status: 403 });
  const { request } = call;
  const header = (key: string) => request.headers.get(key) ?? "";
  const body = request.method === "POST" ? new Uint8Array(await request.arrayBuffer()) : undefined;
  const held = world.setting.holdMerge && call.actor.user !== world.person ? "refs/heads/main" : "";
  const serve = () => {
    const child = Bun.spawn(["git", "http-backend"], {
      env: {
        ...world.git.env,
        GIT_PROJECT_ROOT: world.git.dir,
        GIT_HTTP_EXPORT_ALL: "1",
        PATH_INFO: `/repository.git/${service}`,
        REQUEST_METHOD: request.method,
        QUERY_STRING: call.url.search.slice(1),
        CONTENT_TYPE: header("content-type"),
        CONTENT_LENGTH: body === undefined ? "" : String(body.length),
        HTTP_CONTENT_ENCODING: header("content-encoding"),
        HTTP_GIT_PROTOCOL: header("git-protocol"),
        GIT_PROTOCOL: header("git-protocol"),
        REMOTE_USER: call.actor.user.login,
        REMOTE_ADDR: "127.0.0.1",
        GIT_COMMITTER_NAME: call.actor.user.login,
        GIT_COMMITTER_EMAIL: world.emailOf(call.actor.user),
        STANDIN_HELD_REF: held,
      },
      stdin: body ?? "ignore",
      stdout: "pipe",
      stderr: "inherit",
    });
    return child;
  };
  const answer = async (stdout: ReadableStream<Uint8Array>, kill: () => void) => {
    const reader = stdout.getReader();
    let held = Buffer.alloc(0);
    let end = -1;
    while (end < 0) {
      const { value, done } = await reader.read();
      if (done) throw new Error("git http-backend ended before its headers");
      held = Buffer.concat([held, value]);
      end = held.indexOf("\r\n\r\n");
    }
    const headers = new Headers();
    for (const line of held.subarray(0, end).toString().split("\r\n")) {
      const at = line.indexOf(":");
      headers.append(line.slice(0, at), line.slice(at + 1).trim());
    }
    const status = Number.parseInt(headers.get("status") ?? "200", 10);
    headers.delete("status");
    const first = new Uint8Array(held.subarray(end + 4));
    const rest = new ReadableStream<Uint8Array>({
      start(controller) {
        if (first.length > 0) controller.enqueue(first);
      },
      async pull(controller) {
        const { value, done } = await reader.read();
        if (done) controller.close();
        else controller.enqueue(value);
      },
      cancel: kill,
    });
    return { status, headers, rest };
  };
  if (service !== "git-receive-pack") {
    const child = serve();
    const { status, headers, rest } = await answer(child.stdout, () => child.kill());
    return new Response(rest, { status, headers });
  }
  return world.git.alone(async () => {
    const before = await world.git.refs();
    const child = serve();
    const { status, headers, rest } = await answer(child.stdout, () => child.kill());
    const whole = await new Response(rest).arrayBuffer();
    await child.exited;
    const after = await world.git.refs();
    const changes: Change[] = [];
    for (const ref of new Set([...before.keys(), ...after.keys()])) {
      const [old, fresh] = [before.get(ref) ?? world.git.zero, after.get(ref) ?? world.git.zero];
      if (old !== fresh) changes.push({ ref, before: old, after: fresh });
    }
    await world.moved(call.actor, changes);
    return new Response(whole, { status, headers });
  });
}

async function control(world: World, call: Call) {
  const { method } = call.request;
  const path = call.url.pathname.slice("/__standin/".length);
  if (method === "GET" && path === "requests") return Response.json(world.requests);
  if (method === "GET" && path === "state")
    return Response.json({
      pulls: await Promise.all(world.pulls.map((pull) => pullJson(world, pull, true))),
      checks: world.suites.flatMap((suite) => suite.runs.map((run) => runJson(world, suite, run))),
      activity: world.activity,
      checkRules: Object.fromEntries(world.checkRules),
    });
  if (method === "POST" && path === "checks")
    return Response.json(await world.git.alone(() => world.setCheck(call.body)));
  if (method === "POST" && path === "merge") {
    const actor = { name: world.person.login, user: world.person };
    const sha = await world.merge(actor, world.pull(call.body.number), call.body, true);
    return Response.json({ sha, merged: true });
  }
  if (method === "POST" && path === "review") {
    const actor = { name: world.person.login, user: world.person };
    return Response.json(
      reviewJson(world, await world.review(actor, world.pull(call.body.number), call.body))
    );
  }
  throw new Missing(`no control route ${method} ${call.url.pathname}`);
}

async function answerApi(world: World, call: Call): Promise<Response> {
  const { request, url, actor, origin } = call;
  const path = url.pathname.replace(/^\/api\/v3(?=\/)/, "").replace(/^\/api\/graphql$/, "/graphql");
  const resource =
    path === "/graphql" ? "graphql" : path.startsWith("/search/") ? "search" : "core";
  const headers = new Headers({
    "X-GitHub-Request-Id": randomUUID(),
    "X-GitHub-Media-Type": "github.v3",
  });
  const limits =
    path === "/rate_limit" ? world.bucket(actor, "core") : world.spend(actor, resource);
  for (const [key, value] of Object.entries(limits))
    headers.set(`X-RateLimit-${key[0]?.toUpperCase()}${key.slice(1)}`, String(value));
  if (actor.app === undefined) headers.set("X-OAuth-Scopes", "read:org, repo, workflow");
  let value: unknown;
  if (path === "/graphql" && request.method === "POST") value = await graphql(world, call);
  else {
    const clean = path.length > 1 ? path.replace(/\/+$/, "") : path;
    const method = request.method === "HEAD" ? "GET" : request.method;
    const found = routes
      .filter(([verb]) => verb === method)
      .map(([, pattern, handler]) => ({ match: pattern.exec(clean), handler }))
      .find(({ match }) => match !== null);
    if (found === undefined) throw new Missing(`no route ${request.method} ${path}`);
    const parts = (found.match ?? []).slice(1).map(decodeURIComponent);
    value = await found.handler(world, call, ...parts);
  }
  let status = 200;
  if (value instanceof Page) {
    const { items, wrap } = value;
    const per = Math.min(Number(url.searchParams.get("per_page")) || 30, 100);
    const page = Number(url.searchParams.get("page")) || 1;
    const last = Math.max(1, Math.ceil(items.length / per));
    const link = (number: number, rel: string) => {
      const target = new URL(`${origin}${url.pathname}${url.search}`);
      target.searchParams.set("page", String(number));
      return `<${target}>; rel="${rel}"`;
    };
    const links = [
      ...(page > 1 ? [link(page - 1, "prev"), link(1, "first")] : []),
      ...(page < last ? [link(page + 1, "next"), link(last, "last")] : []),
    ];
    if (links.length > 0) headers.set("Link", links.join(", "));
    const shown = items.slice((page - 1) * per, page * per);
    value = wrap === undefined ? shown : wrap(shown, items.length);
  }
  if (value instanceof Made) {
    status = value.status;
    if (status === 204) return new Response(null, { status, headers });
    value = value.body;
  }
  let body: string | Uint8Array<ArrayBuffer>;
  if (value instanceof Raw) {
    status = value.status;
    body = value.body;
    headers.set("Content-Type", value.type);
    for (const [key, one] of Object.entries(value.headers)) headers.set(key, one);
  } else {
    body = JSON.stringify(value);
    headers.set("Content-Type", "application/json; charset=utf-8");
  }
  if (request.method === "GET") {
    const tag = `W/"${createHash("sha256").update(body).digest("hex")}"`;
    headers.set("ETag", tag);
    headers.set("Cache-Control", "private, max-age=60, s-maxage=60");
    const held = request.headers.get("if-none-match");
    if (held?.split(/,\s*/).includes(tag)) return new Response(null, { status: 304, headers });
  }
  return new Response(body, { status, headers });
}

async function handle(world: World, request: Request, overHttp: boolean): Promise<Response> {
  const url = new URL(request.url);
  const host = (request.headers.get("host") ?? "").toLowerCase();
  const name = host.replace(/:\d+$/, "");
  const line: LogLine = {
    at: new Date().toISOString(),
    host,
    method: request.method,
    path: `${url.pathname}${url.search.replace(/((?:access_)?token|client_secret)=[^&]*/gi, "$1=REDACTED")}`,
  };
  const refuse = (status: number, message: string, more: Obj = {}) =>
    Response.json(
      {
        message,
        ...more,
        documentation_url: "https://docs.github.com/rest",
        status: String(status),
      },
      { status }
    );
  const answer = async () => {
    const actor = actorOf(world, request, overHttp);
    line.as = actor?.name ?? null;
    const call: Call = {
      request,
      url,
      origin: `${overHttp ? "http" : "https"}://${host}`,
      actor: actor ?? { name: "anonymous", user: world.person, permissions: { metadata: "read" } },
      body: {},
    };
    const git = gitPath.exec(url.pathname);
    if (git !== null && name !== "api.github.com")
      return serveGit(world, call, actor !== undefined, git);
    if (request.method !== "GET" && request.method !== "HEAD") {
      const sent = await request.text();
      if (sent !== "")
        try {
          call.body = record(JSON.parse(sent));
        } catch {
          throw new Refusal(400, "Problems parsing JSON");
        }
    }
    if (url.pathname === "/graphql" || url.pathname === "/api/graphql") {
      const named = /^\s*(query|mutation)\s+(\w+)/.exec(text(call.body.query));
      line.operation = named?.[2] ?? text(call.body.query).replace(/\s+/g, " ").slice(0, 120);
    }
    if (overHttp && url.pathname.startsWith("/__standin/")) return control(world, call);
    if (name === "codeload.github.com") {
      const asked =
        /^\/([^/]+)\/([^/]+)\/(?:legacy\.)?tar\.gz\/(?:refs\/(?:heads|tags)\/)?(.+)$/.exec(
          url.pathname
        );
      if (asked !== null) {
        url.pathname = `/repos/${asked[1]}/${asked[2]}/tarball/${asked[3]}`;
        return answerApi(world, call);
      }
    }
    if (name === "github.com" || name === "codeload.github.com")
      throw new Missing(`no page ${request.method} ${url.pathname}`);
    if (actor === undefined) {
      if (url.pathname === "/graphql")
        throw new Refusal(401, "This endpoint requires you to be authenticated.");
      if (world.setting.requireLogin && url.pathname.startsWith("/repos/")) throw notFound();
    }
    return answerApi(world, call);
  };
  let response: Response;
  try {
    response = await answer();
  } catch (error) {
    if (error instanceof Missing) {
      line.missing = error.message;
      response = refuse(501, `the GitHub stand-in has ${error.message}`);
    } else if (error instanceof Refusal) response = refuse(error.status, error.message, error.more);
    else if (error instanceof Fault)
      response = Response.json({ errors: [{ type: error.kind, message: error.message }] });
    else {
      line.error = error instanceof Error ? (error.stack ?? error.message) : String(error);
      response = refuse(500, `the GitHub stand-in failed: ${error}`);
    }
  }
  line.status = response.status;
  if (response.status === 501 && line.missing === undefined)
    line.missing = record(await response.clone().json()).message;
  world.requests.push(line);
  world.note(line);
  return response;
}

const appFlag = (role: string, given: string | undefined, id: number) => {
  const [, number, slug] = /^(\d+):([a-z0-9-]+)$/.exec(given ?? `${id}:legion-${role}`) ?? [];
  if (number === undefined || slug === undefined)
    throw new Error(`--${role}-app needs ID:SLUG, for example ${id}:legion-${role}`);
  return { role, id: Number(number), slug };
};

async function serve(args: string[]) {
  const { values: v } = parseArgs({
    args,
    strict: true,
    options: {
      repository: single,
      dir: single,
      "tls-port": single,
      "tls-cert": single,
      "tls-key": single,
      "http-port": single,
      listen: single,
      log: single,
      webhook: single,
      "webhook-secret-file": single,
      "hold-merge": flag,
      "require-login": flag,
      visibility: single,
      person: single,
      "check-seconds": single,
      "implement-app": single,
      "review-app": single,
      "object-format": single,
    },
  });
  const { repository = "", dir, log } = v;
  const [cert, key] = [v["tls-cert"], v["tls-key"]];
  const visibility = v.visibility ?? "private";
  const checkSeconds = Number(v["check-seconds"] ?? "0");
  const objectFormat = v["object-format"] ?? "sha1";
  if (
    !/^[\w.-]+\/[\w.-]+$/.test(repository) ||
    !dir ||
    !log ||
    !cert ||
    !key ||
    !v["tls-port"] ||
    !v["http-port"] ||
    !["public", "private", "internal"].includes(visibility) ||
    !(checkSeconds >= 0) ||
    (objectFormat !== "sha1" && objectFormat !== "sha256") ||
    (v.webhook === undefined) !== (v["webhook-secret-file"] === undefined)
  )
    throw new Error(
      "usage: github-standin.ts serve --repository OWNER/NAME --dir DIR --tls-port PORT --tls-cert FILE --tls-key FILE --http-port PORT --log FILE [--listen ADDRESS] [--webhook URL --webhook-secret-file FILE] [--hold-merge] [--require-login] [--visibility public|private|internal] [--person LOGIN] [--check-seconds N] [--implement-app ID:SLUG] [--review-app ID:SLUG] [--object-format sha1|sha256]"
    );
  const world = new World({
    repository,
    dir: resolve(dir),
    log: resolve(log),
    ...(v.webhook === undefined ? {} : { webhook: v.webhook }),
    ...(v["webhook-secret-file"] === undefined
      ? {}
      : { secret: readFileSync(v["webhook-secret-file"], "utf8").trim() }),
    holdMerge: v["hold-merge"] === true,
    requireLogin: v["require-login"] === true,
    visibility,
    person: v.person ?? "operator",
    checkSeconds,
    objectFormat,
    apps: [
      appFlag("implement", v["implement-app"], 1001),
      appFlag("review", v["review-app"], 1002),
    ],
  });
  await world.git.start();
  const common = {
    hostname: v.listen ?? "127.0.0.1",
    idleTimeout: 255,
    maxRequestBodySize: 2 ** 31,
  };
  const tls = Bun.serve({
    ...common,
    port: Number(v["tls-port"]),
    tls: { cert: readFileSync(cert), key: readFileSync(key) },
    fetch: (request) => handle(world, request, false),
  });
  const http = Bun.serve({
    ...common,
    port: Number(v["http-port"]),
    fetch: (request) => handle(world, request, true),
  });
  for (const signal of ["SIGTERM", "SIGINT"] as const)
    process.on(signal, () => {
      void Promise.all([tls.stop(true), http.stop(true)]).finally(() => process.exit(0));
    });
  console.log(
    JSON.stringify({
      repository,
      tlsPort: tls.port,
      httpPort: http.port,
      repositoryDir: world.git.bare,
      leakCheck: { repository: `${world.owner}/leak-check`, manifest_sha256: leakCheckManifest },
    })
  );
}

if (import.meta.main) {
  const [action, ...rest] = process.argv.slice(2);
  try {
    if (action === "serve") await serve(rest);
    else if (action === "certificate") await certificate(rest);
    else throw new Error("usage: github-standin.ts serve|certificate [options]");
  } catch (error) {
    console.error(`github-standin: ${error instanceof Error ? error.message : error}`);
    process.exit(2);
  }
}
