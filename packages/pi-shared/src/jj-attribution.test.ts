import { afterEach, describe, expect, it, jest } from "bun:test";
import {
  appendFile,
  chmod,
  mkdir,
  mkdtemp,
  readdir,
  readFile,
  realpath,
  rm,
  symlink,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { LEGION_ROLES } from "@legion/contracts";
import { turnsUntil } from "@legion/test-fixtures/fake-clock";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";
import { jjBinary } from "@legion/test-fixtures/version-control-tools";
import { LONGEST_TIMER_MS, settled, timeLeft, until } from "@legion/test-fixtures/wait";
import {
  exportJjSessionAttribution,
  paneAttributionOptions,
  resolvedRepository,
  resolvedWorkspace,
  sessionIdFromTranscript,
  userConfigChain,
} from "./jj-attribution";

const ROOT_TRANSCRIPT =
  "/sessions/-legion-default/2026-08-30T03-47-40-329Z_01a050c7-b4a9-7000-a539-240e20271441.jsonl";
const ROOT_ID = "01a050c7-b4a9-7000-a539-240e20271441";
const OTHER_ID = ROOT_ID.replace("b4a9", "dead");
const HOLDS_ROLE_LINE = 'trailers.any(|t| t.key() == "Legion-Role")';
const JJ = Bun.which("jj");
const ON_ACTIONS = process.env.GITHUB_ACTIONS === "true";

describe("sessionIdFromTranscript", () => {
  it("extracts the resumable id from a top-level transcript", () => {
    expect(sessionIdFromTranscript(ROOT_TRANSCRIPT)).toBe(ROOT_ID);
  });

  it("rejects subagent transcripts named after their agent", () => {
    expect(
      sessionIdFromTranscript("/sessions/-x/2026-08-30T03-47-40-329Z_abc/EnvProbe.jsonl")
    ).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  it("rejects timestamped basenames whose id is not a UUID", () => {
    expect(
      sessionIdFromTranscript("/sessions/-x/2026-08-30T03-47-40-329Z_bad'id.jsonl")
    ).toBeUndefined();
  });
});

describe("exportJjSessionAttribution", () => {
  const dirs: string[] = [];
  async function stateDir(prefix = "jj-attribution-"): Promise<string> {
    const dir = await mkdtemp(path.join(tmpdir(), prefix));
    dirs.push(dir);
    return dir;
  }
  let jjRunning: { command: string; child: Bun.Subprocess<"ignore", "pipe", "pipe"> } | undefined;
  afterEach(async () => {
    const running = jjRunning;
    jjRunning = undefined;
    running?.child.kill("SIGKILL");
    await running?.child.exited;
    await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
    if (running !== undefined) {
      throw new Error(`${running.command} still ran when its row ended, killed here`);
    }
  });
  async function overlayText(dir: string): Promise<string> {
    return await readFile(path.join(dir, `omp-attribution-${ROOT_ID}.toml`), "utf8");
  }
  async function overlayTables(
    dir: string
  ): Promise<[unscoped: string, scope: string | undefined]> {
    const text = await overlayText(dir);
    const at = text.indexOf("[[--scope]]");
    return at < 0 ? [text, undefined] : [text.slice(0, at), text.slice(at)];
  }
  async function expectSessionLineAlone(dir: string): Promise<void> {
    const [unscoped, scope] = await overlayTables(dir);
    expect(scope).toBeUndefined();
    const lines = unscoped.split("\n");
    expect(lines).toContain(`commit_trailers = '"Omp-Session: ${ROOT_ID}"'`);
    expect(lines).toContain(`  "Omp-Session: ${ROOT_ID}\\n",`);
    expect(lines).toContain(
      `    if(!trailers.any(|t| t.key() == "Omp-Session" && t.value() == "${ROOT_ID}"), "Omp-Session: ${ROOT_ID}\\n"),`
    );
    expect(unscoped).not.toContain("Legion-Role:");
    expect(unscoped).not.toContain("Dispatch");
  }
  async function realDirectory(name = "ws"): Promise<string> {
    const dir = path.join(await stateDir("jj-attribution-ws-"), name);
    await mkdir(dir, { recursive: true });
    return await realpath(dir);
  }

  // If this test fails because it is brittle, delete it.
  it("writes the trailer overlay and chains it after the resolved user config", async () => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    const chain = await exportJjSessionAttribution(ROOT_ID, dir, {
      env,
      resolveBase: async () => "/u/a.toml:/u/b.toml",
    });

    const overlay = path.join(dir, `omp-attribution-${ROOT_ID}.toml`);
    expect(chain).toBe(`/u/a.toml:/u/b.toml:${overlay}`);
    expect(env.JJ_CONFIG).toBe(chain);
    await expectSessionLineAlone(dir);
  });

  // If this test fails because it is brittle, delete it.
  it.each([
    ["absent", undefined],
    ["empty", ""],
    ["holding a double quote", 'pane"x@example.invalid'],
    ["holding a backslash", "pane\\x@example.invalid"],
    ["holding a single quote", "pane'x@example.invalid"],
    ["holding a space", "pane x@example.invalid"],
    ["holding a newline", "pane@example.invalid\nx"],
    ["holding a DEL", "pane\u007f@example.invalid"],
    ["holding no @", "pane.example.invalid"],
  ])(
    "writes no author clause into the duplicate template for an email %s",
    async (_name, email) => {
      const dir = await stateDir();
      await exportJjSessionAttribution(ROOT_ID, dir, {
        role: "tester",
        ...(email === undefined ? {} : { email }),
        env: {},
        resolveBase: async () => "/u/base.toml",
      });
      const text = await overlayText(dir);
      expect(text.split("\n")).toContain(`  if(description && ${HOLDS_ROLE_LINE}, concat(`);
      expect(text).not.toContain("author.email()");
    }
  );

  // If this test fails because it is brittle, delete it.
  it("writes Legion-Role: controller for the controller", async () => {
    const dir = await stateDir();
    await exportJjSessionAttribution(ROOT_ID, dir, {
      ...paneAttributionOptions({ LEGION_ROLE: "controller" }),
      env: {},
      resolveBase: async () => "/u/base.toml",
    });
    const lines = (await overlayText(dir)).split("\n");
    expect(lines).toContain(
      `commit_trailers = '"Omp-Session: ${ROOT_ID}\\nLegion-Role: controller"'`
    );
    expect(lines).toContain(`  "Legion-Role: controller\\n",`);
    expect(lines).toContain(
      `    if(!trailers.any(|t| t.key() == "Legion-Role" && t.value() == "controller"), "Legion-Role: controller\\n"),`
    );
  });

  // If this test fails because it is brittle, delete it.
  it("writes Legion-Role: checker for a role of the issue's plan", async () => {
    const dir = await stateDir();
    await exportJjSessionAttribution(ROOT_ID, dir, {
      ...paneAttributionOptions({ LEGION_ROLE: "checker" }),
      env: {},
      resolveBase: async () => "/u/base.toml",
    });
    const lines = (await overlayText(dir)).split("\n");
    expect(lines).toContain(`commit_trailers = '"Omp-Session: ${ROOT_ID}\\nLegion-Role: checker"'`);
    expect(lines).toContain(`  "Legion-Role: checker\\n",`);
  });

  // If this test fails because it is brittle, delete it.
  it.each([
    ["unset", undefined],
    ["empty", ""],
    ["outside the role grammar", "Bogus"],
    ['x"y', 'x"y'],
  ])("writes the session line alone for LEGION_ROLE %s", async (_name, role) => {
    const dir = await stateDir();
    const options = paneAttributionOptions(role === undefined ? {} : { LEGION_ROLE: role });
    expect(options).not.toHaveProperty("role");
    await exportJjSessionAttribution(ROOT_ID, dir, {
      ...options,
      env: {},
      resolveBase: async () => "/u/base.toml",
    });
    await expectSessionLineAlone(dir);
  });

  // If this test fails because it is brittle, delete it.
  it.each([
    ["a value outside the role grammar", "Bogus"],
    ["a value holding a double quote", 'x"y'],
    ["a role with a trailing newline", "tester\n"],
  ])("writes the session line alone for %s passed as the role", async (_name, role) => {
    const dir = await stateDir();
    await exportJjSessionAttribution(ROOT_ID, dir, {
      role,
      env: {},
      resolveBase: async () => "/u/base.toml",
    });
    await expectSessionLineAlone(dir);
  });

  // If this test fails because it is brittle, delete it.
  it("scopes the Dispatch line to the pane's repository for a key of the accepted shape", async () => {
    const dir = await stateDir();
    const repo = await realDirectory();
    const env: NodeJS.ProcessEnv = {};
    await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "ACME-7",
      repository: repo,
      env,
      resolveBase: async () => "/u/base.toml",
    });
    const [unscoped, scope] = await overlayTables(dir);
    expect(unscoped).not.toContain("Dispatch");
    const scoped = scope?.split("\n");
    expect(scoped).toContain(`--when.repositories = ["${repo}"]`);
    expect(scoped).toContain(`commit_trailers = '"Omp-Session: ${ROOT_ID}\\nDispatch: ACME-7"'`);
  });

  // If this test fails because it is brittle, delete it.
  it("writes no scope for an accepted key with no workspace", async () => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "ACME-7",
      env,
      resolveBase: async () => "/u/base.toml",
    });
    await expectSessionLineAlone(dir);
  });

  // If this test fails because it is brittle, delete it.
  it("scopes to the clone's real store when the workspace is reached through a symlink", async () => {
    const dir = await stateDir();
    const root = await realDirectory("layout");
    const store = path.join(root, "repos", "widgets", ".jj", "repo");
    await mkdir(store, { recursive: true });
    const ws = path.join(root, "workspaces", "acme-7");
    await mkdir(path.join(ws, ".jj"), { recursive: true });
    await Bun.write(path.join(ws, ".jj", "repo"), "../../../repos/widgets/.jj/repo");
    const link = path.join(root, "link-ws");
    await symlink(ws, link);
    const env: NodeJS.ProcessEnv = {};
    await exportJjSessionAttribution(ROOT_ID, dir, {
      ...paneAttributionOptions({ LEGION_ISSUE_TRAILER: "ACME-7", LEGION_WORKSPACE: link }),
      env,
      resolveBase: async () => "/u/base.toml",
    });
    const [, scope] = await overlayTables(dir);
    expect(scope?.split("\n")).toContain(`--when.repositories = ["${await realpath(store)}"]`);
  });

  // If this test fails because it is brittle, delete it.
  it("writes no scope for a workspace path that does not exist", async () => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "ACME-7",
      repository: resolvedRepository(path.join(dir, "no-such-workspace")),
      env,
      resolveBase: async () => "/u/base.toml",
    });
    await expectSessionLineAlone(dir);
  });

  // If this test fails because it is brittle, delete it.
  it("escapes a repository path holding a double quote and a backslash", async () => {
    const dir = await stateDir();
    const repo = await realDirectory('ws "quoted\\odd');
    const env: NodeJS.ProcessEnv = {};
    await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "ACME-7",
      repository: repo,
      env,
      resolveBase: async () => "/u/base.toml",
    });
    const [, scope] = await overlayTables(dir);
    expect(scope?.split("\n")).toContain(
      `--when.repositories = ["${path.dirname(repo)}/ws \\"quoted\\\\odd"]`
    );
  });

  // If this test fails because it is brittle, delete it.
  it.each([
    ["a newline", "/ws/line\nbreak"],
    ["a tab", "/ws/tab\there"],
    ["a DEL", "/ws/del\u007fhere"],
  ])("writes no scope for a repository path holding %s", async (_name, repo) => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "ACME-7",
      repository: repo,
      env,
      resolveBase: async () => "/u/base.toml",
    });
    await expectSessionLineAlone(dir);
  });

  // If this test fails because it is brittle, delete it.
  it.each([
    ["no key", undefined],
    ["an empty key", ""],
    ["a key with a prefix", "legion/ACME-7"],
    ["a key with a trailing space", "ACME-7 "],
    ["a value holding a single quote", "ACME-7'"],
    ["a value holding a backslash", "ACME\\-7"],
    ["a value holding a newline", "ACME-7\nDispatch: OTHER-1"],
    ["a project part over ten characters", "ABCDEFGHIJK-7"],
    ["a lowercase key", "acme-7"],
  ])("writes the session line alone for %s", async (_name, issueKey) => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey,
      repository: await realDirectory(),
      env,
      resolveBase: async () => "/u/base.toml",
    });
    await expectSessionLineAlone(dir);
  });

  // If this test fails because it is brittle, delete it.
  it("carries a state directory holding a space and a single quote whole", async () => {
    const dir = path.join(await stateDir(), "state 'dir");
    const repo = await realDirectory();
    const env: NodeJS.ProcessEnv = {};
    const chain = await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "ACME-7",
      repository: repo,
      env,
      resolveBase: async () => "/u/base.toml",
    });
    const overlay = path.join(dir, `omp-attribution-${ROOT_ID}.toml`);
    expect(chain).toBe(`/u/base.toml:${overlay}`);
    expect(await readFile(overlay, "utf8")).toStartWith("[templates]\n");
  });

  it("strips stale attribution overlays from an inherited JJ_CONFIG, keeping user layers", async () => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {
      JJ_CONFIG: `/u/base.toml:/home/x/.cache/omp/jj/omp-attribution-${ROOT_ID.replace("b4a9", "dead")}.toml`,
    };
    await exportJjSessionAttribution(ROOT_ID, dir, {
      env,
      resolveBase: async () => {
        throw new Error("must not resolve");
      },
    });
    expect(env.JJ_CONFIG).toBe(`/u/base.toml:${path.join(dir, `omp-attribution-${ROOT_ID}.toml`)}`);
  });

  it("re-resolves the base when the inherited chain was only stale overlays", async () => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = { JJ_CONFIG: "/tmp/omp-attribution-old.toml" };
    await exportJjSessionAttribution(ROOT_ID, dir, {
      env,
      resolveBase: async () => "/u/base.toml",
    });
    expect(env.JJ_CONFIG).toBe(`/u/base.toml:${path.join(dir, `omp-attribution-${ROOT_ID}.toml`)}`);
  });

  it("returns the live chain and leaves the file alone when the overlay is already chained", async () => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    const first = await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "ACME-7",
      env,
      resolveBase: async () => "/u/base.toml",
    });
    const overlay = path.join(dir, `omp-attribution-${ROOT_ID}.toml`);
    const written = await readFile(overlay, "utf8");

    const again = await exportJjSessionAttribution(ROOT_ID, dir, {
      issueKey: "OTHER-9",
      env,
      resolveBase: async () => {
        throw new Error("must not resolve");
      },
    });
    expect(again).toBe(first);
    expect(env.JJ_CONFIG).toBe(first);
    expect(await readFile(overlay, "utf8")).toBe(written);
  });

  it("publishes the clean base and exports nothing when the overlay cannot be written", async () => {
    const dir = await stateDir();
    const blocked = path.join(dir, "not-a-directory");
    await Bun.write(blocked, "occupied");
    const env: NodeJS.ProcessEnv = { JJ_CONFIG: "/u/base.toml:/tmp/omp-attribution-old.toml" };
    const chain = await exportJjSessionAttribution(ROOT_ID, path.join(blocked, "nested"), {
      issueKey: "ACME-7",
      env,
    });
    expect(chain).toBeUndefined();
    expect(env.JJ_CONFIG).toBe("/u/base.toml");
    expect(await readFile(blocked, "utf8")).toBe("occupied");
  });

  it("leaves the environment untouched when jj is unavailable", async () => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    expect(
      await exportJjSessionAttribution(ROOT_ID, dir, { env, resolveBase: async () => undefined })
    ).toBeUndefined();
    expect(env.JJ_CONFIG).toBeUndefined();
  });

  it.each([
    ["an empty session id", ""],
    ["a session id holding a single quote", "s'1"],
    ["a session id holding a slash", "../s-1"],
    ["a session id holding a backslash", "s\\1"],
    ["a session id over 128 characters", "s".repeat(129)],
  ])("leaves the environment untouched and writes nothing for %s", async (_name, sessionId) => {
    const dir = await stateDir();
    const env: NodeJS.ProcessEnv = {};
    expect(
      await exportJjSessionAttribution(sessionId, dir, {
        env,
        resolveBase: async () => "/u/base.toml",
      })
    ).toBeUndefined();
    expect(env.JJ_CONFIG).toBeUndefined();
    expect(await readdir(dir)).toEqual([]);
  });

  const TEMPLATE_ROW_JJ_COMMANDS = 46;
  function countedJj(jj: string, env: NodeJS.ProcessEnv, limit: number) {
    let count = 0;
    return {
      run: async (cwd: string, ...args: string[]): Promise<string> => {
        const command = `jj ${args.join(" ")} in ${cwd}`;
        count += 1;
        if (count > limit) {
          throw new Error(`${command} is past the ${limit} commands this row counts`);
        }
        const child = Bun.spawn([jj, ...args], {
          cwd,
          env,
          stdin: "ignore",
          stdout: "pipe",
          stderr: "pipe",
        });
        jjRunning = { command, child };
        try {
          const [code, stdout, stderr] = await Promise.all([
            child.exited,
            new Response(child.stdout).text(),
            new Response(child.stderr).text(),
          ]);
          if (code !== 0) throw new Error(`${command} exited ${code}: ${stderr}`);
          return stdout;
        } finally {
          if (jjRunning?.child === child) jjRunning = undefined;
        }
      },
      ran: () => count,
    };
  }

  // If this test fails because it is brittle, delete it.
  it.skipIf(JJ === null && !ON_ACTIONS)(
    "the overlay's three templates give each jj command the running pair",
    async () => {
      if (JJ === null) throw new Error("no jj on PATH on GitHub Actions (install-jj installs one)");
      const root = await mkdtemp(path.join(memoryRoot(), "jj-attribution-jj-"));
      dirs.push(root);
      const base = path.join(root, "base.toml");
      await Bun.write(base, 'ui.color = "never"\n');
      const email = "attribution-test@example.invalid";
      const env: NodeJS.ProcessEnv = {
        PATH: process.env.PATH ?? "",
        HOME: root,
        XDG_CONFIG_HOME: path.join(root, "config"),
        JJ_USER: "Attribution Test",
        JJ_EMAIL: email,
      };
      const state = path.join(root, "state");
      const chain = await exportJjSessionAttribution(ROOT_ID, state, {
        role: "tester",
        email,
        env,
        resolveBase: async () => base,
      });
      expect(chain).toBe(`${base}:${path.join(state, `omp-attribution-${ROOT_ID}.toml`)}`);
      const repo = path.join(root, "repo");
      await mkdir(repo);
      const binary = await jjBinary(root);
      const counted = countedJj(binary, env, TEMPLATE_ROW_JJ_COMMANDS);
      const jj = (...args: string[]): Promise<string> => counted.run(repo, ...args);
      const description = (revision: string) =>
        jj("log", "--no-graph", "-r", revision, "-T", "description");
      const pair = `Omp-Session: ${ROOT_ID}\nLegion-Role: tester\n`;

      await jj("git", "init");
      await Bun.write(path.join(repo, "a"), "a\n");
      await jj("commit", "-m", "commit message");
      expect(await description("@-")).toBe(`commit message\n\n${pair}`);
      await jj("describe", "-m", "describe message");
      expect(await description("@")).toBe(`describe message\n\n${pair}`);
      await Bun.write(path.join(repo, "b"), "b\n");
      await Bun.write(path.join(repo, "c"), "c\n");
      await jj("split", "-m", "split message", "b");
      expect(await description("@-")).toBe(`split message\n\n${pair}`);
      const split = (await jj("log", "--no-graph", "-r", "@-", "-T", "commit_id")).trim();
      await jj("revert", "-r", "@-", "--insert-before", "@");
      expect(await description("@-")).toBe(
        `Revert "split message"\n\nThis reverts commit ${split}.\n\n${pair}`
      );

      const snapshot = async () => {
        const entries = await jj(
          "log",
          "--no-graph",
          "-r",
          "all()",
          "-T",
          'if(current_working_copy, "@", "") ++ change_id ++ "\\n" ++ description ++ "\\nEND DESCRIPTION\\n"'
        );
        const changes = new Map<string, string>();
        let workingCopy: string | undefined;
        for (const entry of entries.split("\nEND DESCRIPTION\n").slice(0, -1)) {
          const newline = entry.indexOf("\n");
          if (newline < 0) throw new Error(`invalid jj log entry: ${entry}`);
          const marker = entry.slice(0, newline);
          const id = marker.replace(/^@/, "");
          const description = entry.slice(newline + 1);
          if (marker.startsWith("@")) workingCopy = description;
          changes.set(id, description);
        }
        if (workingCopy === undefined) throw new Error("jj log did not name the working copy");
        return { changes, workingCopy };
      };
      const duplicateOf = async (message: string | undefined, author?: string): Promise<string> => {
        const given = message === undefined ? [] : ["-m", message];
        const by =
          author === undefined
            ? []
            : ["--config", 'user.name="Outside Author"', "--config", `user.email="${author}"`];
        await jj("new", ...by, "--config", 'templates.commit_trailers=""', ...given, "root()");
        const before = await snapshot();
        expect(before.workingCopy).toBe(message === undefined ? "" : `${message}\n`);
        await jj("duplicate", "@");
        const after = await snapshot();
        const [duplicate, ...more] = [...after.changes].filter(([id]) => !before.changes.has(id));
        expect(more).toEqual([]);
        if (duplicate === undefined) throw new Error("jj duplicate added no commit");
        return duplicate[1];
      };
      const other = `Omp-Session: ${OTHER_ID}\nLegion-Role: implementer\n`;
      expect(await duplicateOf("own, no trailer")).toBe(`own, no trailer\n\n${pair}`);
      expect(await duplicateOf(`another pair\n\n${other.trimEnd()}`)).toBe(
        `another pair\n\n${other}${pair}`
      );
      expect(await duplicateOf(`the running pair\n\n${pair.trimEnd()}`)).toBe(
        `the running pair\n\n${pair}`
      );
      expect(await duplicateOf(undefined)).toBe("");
      const outside = "outside@example.invalid";
      expect(await duplicateOf("outside, no trailer", outside)).toBe("outside, no trailer\n");
      const signedOff = `outside, signed off\n\nSigned-off-by: Outside Author <${outside}>`;
      expect(await duplicateOf(signedOff, outside)).toBe(`${signedOff}\n`);
      const sessionLine = `outside, a session line\n\nOmp-Session: ${OTHER_ID}`;
      expect(await duplicateOf(sessionLine, outside)).toBe(`${sessionLine}\n`);
      const roleLine = "outside, a role line\n\nLegion-Role: implementer";
      expect(await duplicateOf(roleLine, outside)).toBe(`${roleLine}\n${pair}`);
      expect(await duplicateOf(`outside, another pair\n\n${other.trimEnd()}`, outside)).toBe(
        `outside, another pair\n\n${other}${pair}`
      );
      expect(counted.ran()).toBe(TEMPLATE_ROW_JJ_COMMANDS);
    }
  );

  const COPIES_ROW_JJ_COMMANDS = 15;

  // If this test fails because it is brittle, delete it.
  it.skipIf(JJ === null && !ON_ACTIONS)(
    "the issue key is in a commit of each working copy of the issue's clone",
    async () => {
      if (JJ === null) throw new Error("no jj on PATH on GitHub Actions (install-jj installs one)");
      const root = await mkdtemp(path.join(memoryRoot(), "jj-attribution-copies-"));
      dirs.push(root);
      const isolated = versionControlEnvironment(path.join(root, "home"));
      const config = isolated.JJ_CONFIG;
      if (config === undefined) throw new Error("versionControlEnvironment set no JJ_CONFIG");
      const git = hostTool("git");
      if (git === null) throw new Error("git is not on PATH");
      const executable = JSON.stringify(git).replaceAll("\u007f", "\\u007f");
      await appendFile(config, `git.executable-path = ${executable}\n`);
      const env: NodeJS.ProcessEnv = { PATH: process.env.PATH ?? "", ...isolated };
      const base = env.JJ_CONFIG;
      const { run: jj, ran } = countedJj(await jjBinary(root), env, COPIES_ROW_JJ_COMMANDS);

      const clone = path.join(root, "repos", "widgets");
      const issue = path.join(root, "workspaces", "acme-7");
      const task = path.join(root, "workspaces", "acme-7.b");
      const otherIssue = path.join(root, "workspaces", "acme-8");
      const second = path.join(root, "elsewhere", "widgets");
      await mkdir(clone, { recursive: true });
      await mkdir(path.dirname(issue));
      await mkdir(path.dirname(second));
      await jj(clone, "git", "init");
      await Bun.write(path.join(clone, "a"), "a\n");
      await jj(clone, "commit", "-m", "base");
      await jj(clone, "bookmark", "create", "main", "-r", "@-");
      await jj(clone, "workspace", "add", issue, "--name", "acme-7");
      await jj(clone, "workspace", "add", task, "--name", "acme-7.b");
      await jj(clone, "workspace", "add", otherIssue, "--name", "acme-8");
      await jj(path.dirname(second), "git", "clone", clone, second);

      const state = path.join(root, "state");
      const chain = await exportJjSessionAttribution(ROOT_ID, state, {
        ...paneAttributionOptions({
          LEGION_ISSUE_TRAILER: "ACME-7",
          LEGION_WORKSPACE: issue,
          LEGION_ROLE: "implementer",
        }),
        env,
        resolveBase: async () => {
          throw new Error("must not resolve: the pane's JJ_CONFIG is the base");
        },
      });
      expect(chain).toBe(`${base}:${path.join(state, `omp-attribution-${ROOT_ID}.toml`)}`);

      const pair = `Omp-Session: ${ROOT_ID}\nLegion-Role: implementer\n`;
      for (const [name, dir, trailers] of [
        ["the issue's working copy", issue, `${pair}Dispatch: ACME-7\n`],
        ["another issue's working copy of the same clone", otherIssue, `${pair}Dispatch: ACME-7\n`],
        ["a task's working copy beside it", task, `${pair}Dispatch: ACME-7\n`],
        ["a second clone of the same repository", second, pair],
      ] as const) {
        await Bun.write(path.join(dir, "work"), `${name}\n`);
        await jj(dir, "commit", "-m", "work");
        expect(await jj(dir, "log", "--no-graph", "-r", "@-", "-T", "description"), name).toBe(
          `work\n\n${trailers}`
        );
      }
      expect(ran()).toBe(COPIES_ROW_JJ_COMMANDS);
    }
  );
});

describe("paneAttributionOptions", () => {
  it.each([...LEGION_ROLES, "controller"])("passes LEGION_ROLE=%s on as the role", (role) => {
    expect(paneAttributionOptions({ LEGION_ROLE: role })).toEqual({ role });
  });

  it("passes a usable JJ_EMAIL on as the email", () => {
    const email = "1+legion-implementer[bot]@users.noreply.github.com";
    expect(paneAttributionOptions({ JJ_EMAIL: email, LEGION_ROLE: "tester" })).toEqual({
      role: "tester",
      email,
    });
    expect(paneAttributionOptions({ JJ_EMAIL: "a@b@c" })).toEqual({ email: "a@b@c" });
  });

  it('refuses a JJ_EMAIL of 50,000 `!@` and a `"`', () => {
    const options = paneAttributionOptions({ JJ_EMAIL: `${"!@".repeat(50_000)}"` });
    expect(options).not.toHaveProperty("email");
  });
});

describe("resolvedWorkspace", () => {
  const dirs: string[] = [];
  afterEach(async () => {
    await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
  });
  async function scratch(): Promise<string> {
    const dir = await mkdtemp(path.join(tmpdir(), "jj-attribution-resolve-"));
    dirs.push(dir);
    return await realpath(dir);
  }

  it("answers the real path of an existing directory", async () => {
    const dir = await scratch();
    expect(resolvedWorkspace(dir)).toBe(dir);
  });

  it("follows a symlink to the path jj would resolve the workspace to", async () => {
    const dir = await scratch();
    const real = path.join(dir, "real");
    await mkdir(real);
    const link = path.join(dir, "link");
    await symlink(real, link);
    expect(resolvedWorkspace(link)).toBe(real);
  });

  it("answers an absolute path for a relative one", async () => {
    const dir = await scratch();
    const relative = path.relative(process.cwd(), dir);
    expect(path.isAbsolute(relative)).toBe(false);
    expect(resolvedWorkspace(relative)).toBe(dir);
  });

  it.each([
    ["an unset workspace", undefined],
    ["an empty workspace", ""],
  ])("answers undefined for %s", (_name, workspace) => {
    expect(resolvedWorkspace(workspace)).toBeUndefined();
  });

  it("answers undefined for a path that does not exist", async () => {
    expect(resolvedWorkspace(path.join(await scratch(), "gone"))).toBeUndefined();
  });
});

describe("resolvedRepository", () => {
  const dirs: string[] = [];
  afterEach(async () => {
    await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
  });
  async function clone(): Promise<{ root: string; store: string }> {
    const root = await realpath(await mkdtemp(path.join(tmpdir(), "jj-attribution-repo-")));
    dirs.push(root);
    const store = path.join(root, "repos", "widgets", ".jj", "repo");
    await mkdir(store, { recursive: true });
    return { root, store };
  }
  async function workspaceNaming(root: string, name: string, named: string): Promise<string> {
    const ws = path.join(root, "workspaces", name);
    await mkdir(path.join(ws, ".jj"), { recursive: true });
    await Bun.write(path.join(ws, ".jj", "repo"), named);
    return ws;
  }

  it("is the clone's own store for the clone's workspace", async () => {
    const { root, store } = await clone();
    expect(resolvedRepository(path.join(root, "repos", "widgets"))).toBe(store);
  });

  it("is the clone's store for a workspace whose .jj/repo names it by a relative path", async () => {
    const { root, store } = await clone();
    expect(
      resolvedRepository(
        await workspaceNaming(root, "acme-7.b", "../../../repos/widgets/.jj/repo\n")
      )
    ).toBe(store);
  });

  it("is the clone's store for a workspace whose .jj/repo names it by an absolute path", async () => {
    const { root, store } = await clone();
    expect(resolvedRepository(await workspaceNaming(root, "acme-7", store))).toBe(store);
  });

  it.each([
    ["an empty file", ""],
    ["a store that does not exist", "../../../repos/gone/.jj/repo"],
  ])("is undefined for a workspace whose .jj/repo names %s", async (_name, named) => {
    const { root } = await clone();
    expect(resolvedRepository(await workspaceNaming(root, "acme-7", named))).toBeUndefined();
  });

  it("is undefined for a directory that is no jj workspace, and for none", async () => {
    const { root } = await clone();
    expect(resolvedRepository(root)).toBeUndefined();
    expect(resolvedRepository(path.join(root, "no-such-workspace"))).toBeUndefined();
    expect(resolvedRepository(undefined)).toBeUndefined();
  });
});

describe("userConfigChain", () => {
  const dirs: string[] = [];
  async function withJj(body: string): Promise<NodeJS.ProcessEnv> {
    const dir = await mkdtemp(path.join(tmpdir(), "jj-attribution-bin-"));
    dirs.push(dir);
    await Bun.write(path.join(dir, "jj"), `#!/bin/sh\n${body}\n`);
    await chmod(path.join(dir, "jj"), 0o755);
    return { PATH: `${dir}:${process.env.PATH ?? ""}`, HOME: dir };
  }
  const CHILD_SLEEP_S = 3_600;
  const pidFiles: string[] = [];
  async function childPidFile(): Promise<string> {
    const dir = await mkdtemp(path.join(tmpdir(), "jj-attribution-child-"));
    dirs.push(dir);
    const pidFile = path.join(dir, "pid");
    pidFiles.push(pidFile);
    return pidFile;
  }
  let rowGeneration = 0;
  async function pidIn(pidFile: string): Promise<number | undefined> {
    const pid = await readFile(pidFile, "utf8")
      .then((value) => Number(value.trim()))
      .catch(() => 0);
    return Number.isInteger(pid) && pid > 0 ? pid : undefined;
  }
  afterEach(async () => {
    rowGeneration += 1;
    jest.useRealTimers();
    const survivors: number[] = [];
    for (const pidFile of pidFiles.splice(0)) {
      const pid = await pidIn(pidFile);
      if (pid === undefined || !(await running(pid))) continue;
      survivors.push(pid);
      try {
        process.kill(pid, "SIGKILL");
      } catch {}
    }
    await Promise.all(dirs.splice(0).map((dir) => rm(dir, { recursive: true, force: true })));
    if (survivors.length > 0) {
      throw new Error(`the wrapper's child ${survivors.join(", ")} outlived its row, killed here`);
    }
  });
  function onRow<T>(row: number, what: string, read: () => Promise<T>): () => Promise<T> {
    return async () => {
      if (row !== rowGeneration) throw new Error(`stopped waiting for ${what}: the row ended`);
      return await read();
    };
  }

  async function pidFrom(row: number, pidFile: string): Promise<number> {
    const what = `the jj wrapper to write ${pidFile}`;
    return await until(
      what,
      onRow(row, what, () => pidIn(pidFile))
    );
  }

  async function running(pid: number): Promise<boolean> {
    const stat = await readFile(`/proc/${pid}/stat`, "utf8").catch(() => undefined);
    if (stat !== undefined && stat[stat.lastIndexOf(")") + 2] === "Z") return false;
    try {
      process.kill(pid, 0);
      return true;
    } catch {
      return false;
    }
  }

  async function reaped(row: number, pidFile: string, pid: number): Promise<void> {
    const what = `the wrapper's child ${pid} to be gone after the group kill`;
    await until(
      what,
      onRow(row, what, async () => !(await running(pid)))
    );
    const at = pidFiles.indexOf(pidFile);
    if (at >= 0) pidFiles.splice(at, 1);
  }

  async function settlesAfterMs(call: () => Promise<unknown>, capMs: number): Promise<number> {
    jest.useFakeTimers();
    try {
      const began = Date.now();
      let done = false;
      const end = () => {
        done = true;
      };
      void call().then(end, end);
      await turnsUntil(
        "the call to settle, or the fake clock to reach its cap",
        () => done || Date.now() - began >= capMs,
        { each: () => jest.advanceTimersByTime(1) }
      );
      return Date.now() - began;
    } finally {
      jest.useRealTimers();
    }
  }

  it("chains the user config files jj prints, in order", async () => {
    const env = await withJj("printf '/u/a.toml\\n/u/b.toml\\n'");
    expect(await userConfigChain(timeLeft(), env)).toBe("/u/a.toml:/u/b.toml");
  });

  it("gives up on a jj that never answers, so attribution never holds bootstrap", async () => {
    const row = rowGeneration;
    const pidFile = await childPidFile();
    const env = await withJj(`echo $$ > ${JSON.stringify(pidFile)} && exec sleep ${CHILD_SLEEP_S}`);
    const dir = await mkdtemp(path.join(tmpdir(), "jj-attribution-"));
    dirs.push(dir);
    const exported: NodeJS.ProcessEnv = {};
    const tookMs = await settlesAfterMs(
      () =>
        exportJjSessionAttribution(ROOT_ID, dir, {
          env: exported,
          resolveBase: () => userConfigChain(200, env),
        }),
      5_000
    );
    expect(tookMs).toBeGreaterThanOrEqual(200);
    expect(tookMs).toBeLessThan(5_000);
    expect(exported.JJ_CONFIG).toBeUndefined();
    const pid = await pidIn(pidFile);
    if (pid !== undefined) await reaped(row, pidFile, pid);
  });

  // If this test fails because it is brittle, delete it.
  it("kills a wrapper's forked child when jj times out", async () => {
    const row = rowGeneration;
    const pidFile = await childPidFile();
    const env = await withJj(
      `sh -c 'echo $$ > "$1" && exec sleep ${CHILD_SLEEP_S}' sh ${JSON.stringify(pidFile)} & wait`
    );
    const giveUp = new AbortController();
    const chain = userConfigChain(LONGEST_TIMER_MS, env, giveUp.signal);
    const pid = await pidFrom(row, pidFile).finally(() => giveUp.abort());
    expect(await settled("the chain to answer its give-up", chain)).toBeUndefined();
    await reaped(row, pidFile, pid);
  });

  // If this test fails because it is brittle, delete it.
  it("kills a wrapper's detached child after jj returns a config path", async () => {
    const row = rowGeneration;
    const pidFile = await childPidFile();
    const quotedFile = JSON.stringify(pidFile);
    const env = await withJj(
      [
        `ready=$(sh -c 'echo $$ > "$1" && echo $$ && exec sleep ${CHILD_SLEEP_S} >/dev/null' sh ${quotedFile} </dev/null 2>/dev/null &)`,
        '[ -n "$ready" ] || exit 1',
        "printf '/u/a.toml\\n'",
      ].join("\n")
    );
    const paths = await userConfigChain(timeLeft(), env);
    expect(paths).toBe("/u/a.toml");
    const pid = await pidIn(pidFile);
    if (pid === undefined) throw new Error(`the jj wrapper answered with no pid in ${pidFile}`);
    await reaped(row, pidFile, pid);
  });
});
