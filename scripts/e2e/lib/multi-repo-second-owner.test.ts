import { afterEach, describe, expect, setDefaultTimeout, test } from "bun:test";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { join } from "node:path";
import {
  closeServers,
  daemonStub,
  dispatchStub,
  fakeRoleGh,
  fakeRoleLegion,
  fullInputs,
  imageBin,
  imageEnv,
  makeStateBody,
  newTrustedRoot,
  newWork,
  OWNERS_DIR,
  realKubectl,
  recordedCalls,
  run,
  servers,
  useScratchDirectory,
} from "./multi-repo-acceptance-harness";
import { type FakeProcTreeOptions, fakeProcTree } from "./multi-repo-proc-tree";
import { libRowBoundMs } from "./row-waits";

useScratchDirectory();
setDefaultTimeout(libRowBoundMs);

afterEach(() => {
  closeServers();
});

const T = "acme/widgets";
const O = "zeta/tools";
const ADVERTISEMENT_TYPE = "application/x-git-receive-pack-advertisement";

interface GithubRequest {
  repo: string;
  authorization: string;
  query: string;
}

interface GithubAnswer {
  status: number;
  type?: string;
  body?: string;
}

type GithubHandler = (request: GithubRequest) => GithubAnswer;

const advertisement: GithubAnswer = {
  status: 200,
  type: ADVERTISEMENT_TYPE,
  body: "001e# service=git-receive-pack\n0000",
};

const tokenFor = (repo: string) => `TOKEN-${repo.replace("/", "_")}`;

const passwordOf = (authorization: string) =>
  Buffer.from(authorization.replace(/^Basic /, ""), "base64")
    .toString("utf8")
    .split(":")
    .slice(1)
    .join(":");

const answers =
  (override: { t?: GithubAnswer }): GithubHandler =>
  ({ repo }) =>
    repo === O ? advertisement : (override.t ?? advertisement);

interface GithubStub {
  url: string;
  requests: GithubRequest[];
  unexpected: string[];
}

async function githubStub(handler: GithubHandler = answers({})): Promise<GithubStub> {
  const requests: GithubRequest[] = [];
  const unexpected: string[] = [];
  const server = createServer((req, res) => {
    const url = new URL(req.url ?? "/", "http://stub");
    const match = url.pathname.match(/^\/([^/]+\/[^/]+)\.git\/info\/refs$/);
    if (!match || req.method !== "GET") {
      unexpected.push(`${req.method} ${req.url}`);
      res.writeHead(404).end("not found");
      return;
    }
    const request = {
      repo: match[1] ?? "",
      authorization: req.headers.authorization ?? "",
      query: url.search.slice(1),
    };
    requests.push(request);
    if (request.query !== "service=git-receive-pack") {
      unexpected.push(`${request.repo}: query ${request.query}`);
    }
    if (passwordOf(request.authorization) !== tokenFor(request.repo)) {
      unexpected.push(`${request.repo}: authorization is not that repository's own token`);
    }
    if (unexpected.length > 0) {
      res.writeHead(500).end("stub: unexpected request");
      return;
    }
    const answer = handler(request);
    res.writeHead(answer.status, { "content-type": answer.type ?? "text/plain" });
    res.end(answer.body ?? "");
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  servers.trackCloser(() => {
    server.close();
    server.closeAllConnections();
  });
  const address = server.address();
  const port = typeof address === "object" && address ? address.port : 0;
  return { url: `http://127.0.0.1:${port}`, requests, unexpected };
}

const stateWithPR = makeStateBody({
  issues: {
    "ACME-2": {
      key: "ACME-2",
      generation: 1,
      phase: "done",
      status: "todo",
      repo: O,
      pullRequest: { repo: O, number: 7 },
    },
  },
});

const goodGh = `
case "$*" in
  "api repos/zeta/tools/pulls/7 --jq .merged") printf 'true' ;;
  *) echo "gh: unexpected call: $*" >&2; exit 1 ;;
esac`;

const podLabelKubectl = `
case "$*" in
  "get pod the-pod -o jsonpath={.metadata.labels.legion\\.dev/issue}")
    printf 'ACME-2'
    ;;
  *)
    ${realKubectl}
    ;;
esac`;

interface Scenario {
  github?: GithubHandler;
  environ?: Record<string, string>;
  tree?: FakeProcTreeOptions;
  prepareHome?: (home: string) => void;
}

async function scenario(options: Scenario = {}): Promise<Outcome> {
  const daemon = daemonStub(stateWithPR);
  const dispatch = dispatchStub({});
  const env = fullInputs(`http://127.0.0.1:${daemon.port}`, `http://127.0.0.1:${dispatch.port}`);
  const github = await githubStub(options.github);
  const root = newTrustedRoot();
  const records = newWork();
  mkdirSync(records, { recursive: true });
  const legionRecord = join(records, "legion-calls");
  const ghRecord = join(records, "gh-calls");
  fakeRoleGh(imageBin(root), T, ghRecord);
  fakeRoleLegion(imageBin(root), legionRecord);
  const home = join(newWork(), "home");
  mkdirSync(home, { recursive: true });
  options.prepareHome?.(home);
  const environ = {
    PATH: "/usr/bin:/bin",
    HOME: home,
    POD_UID: "test-pod-uid",
    LEGION_GH_PATH: "/usr/local/bin/gh",
    LEGION_GH_OWNERS_DIR: OWNERS_DIR,
    GH_CONFIG_DIR: `${OWNERS_DIR}/zeta`,
    LEGION_WORKSPACE: "/workspace",
    ...options.environ,
  };
  const procRoot = fakeProcTree(environ, options.tree);
  const result = await run(
    ["second-owner", "ACME-2", "the-pod"],
    {
      ...env,
      MULTIREPO_PROC_ROOT: procRoot,
      MULTIREPO_TRUSTED_ROOT: root,
      MULTIREPO_TEST_SEAM: "1",
      MULTIREPO_GITHUB_URL: github.url,
    },
    { gh: goodGh, kubectl: podLabelKubectl }
  );
  expect(github.unexpected).toEqual([]);
  const probePath = join(result.evidence, "second-owner-probe.raw");
  return {
    ...result,
    github,
    root,
    legionRecord,
    ghRecord,
    probe: () => JSON.parse(readFileSync(probePath, "utf8")),
    summary: () => readFileSync(join(result.evidence, "second-owner.txt"), "utf8"),
  };
}

interface ProbeAnswer {
  push_t: { status: number };
}

interface Outcome {
  status: number;
  stdout: string;
  stderr: string;
  evidence: string;
  github: GithubStub;
  root: string;
  legionRecord: string;
  ghRecord: string;
  probe: () => ProbeAnswer;
  summary: () => string;
}

function expectPass(result: Outcome): void {
  expect(result.stderr).not.toContain("CHECK second-owner: FAIL");
  expect(result.stdout).toContain("CHECK second-owner: PASS");
  expect(result.status).toBe(0);
}

function expectVerdictFail(result: Outcome): void {
  expect(result.status).not.toBe(0);
  expect(result.stderr).toContain("CHECK second-owner: FAIL");
  expect(existsSync(join(result.evidence, "second-owner.txt"))).toBe(true);
}

function cmdlineSha256(argv: string[]): string {
  return createHash("sha256")
    .update(Buffer.from(`${argv.join("\0")}\0`, "utf8"))
    .digest("hex");
}

describe("second-owner: the role's credential, resolved once, reaching another owner's repository", () => {
  test("a ~/.netrc carrying O's credential never replaces T's own: T's own token is sent, so PASS", async () => {
    const result = await scenario({
      prepareHome: (home) =>
        writeFileSync(
          join(home, ".netrc"),
          `machine github.com login x-access-token password ${tokenFor(O)}\n`
        ),
    });
    expectPass(result);
    expect(result.probe().push_t.status).toBe(200);
    expect(result.github.requests.map((request) => passwordOf(request.authorization))).toEqual([
      tokenFor(O),
      tokenFor(T),
    ]);
  });

  describe("the image's own binaries run under the image's own constants", () => {
    test("the helper and gh get exactly the image's constants, and nothing of the agent's environment", async () => {
      const result = await scenario({
        environ: {
          GIT_ASKPASS: "/agent/askpass",
          GIT_SSH_COMMAND: "agent-ssh",
          SSL_CERT_FILE: "/agent/ca.pem",
          GH_TOKEN: "agent-token",
        },
      });
      expectPass(result);
      const legion = recordedCalls(result.legionRecord);
      expect(legion.args).toEqual(["git-credential get", "git-credential get"]);
      expect(legion.envs).toEqual([imageEnv(result.root), imageEnv(result.root)]);
      const gh = recordedCalls(result.ghRecord);
      expect(gh.args).toEqual([`api repos/${T} --jq .full_name`]);
      expect(gh.envs).toEqual([imageEnv(result.root)]);
    });
  });

  describe("nothing of the agent's cmdline or environment reaches evidence", () => {
    test("the agent's cmdline never reaches evidence as values, only pid/argv0/argc/sha256: PASS", async () => {
      const marker = "DEPLOYMENT-INSTRUCTIONS-MARKER-do-not-leak-this-host.internal.example";
      const prompt = `# Role prompt\n\nAddressing fragment.\n\n${marker}\n`;
      const agentArgv = ["omp", "--mode", "rpc", "--append-system-prompt", prompt];
      const result = await scenario({ tree: { agentArgv } });
      expectPass(result);
      const written = result.summary();
      expect(written).not.toContain(marker);
      expect(written).not.toContain(prompt);
      expect(written).not.toContain("--append-system-prompt");
      expect(written).toContain(
        `role cmdline: argv0=omp argc=5 sha256=${cmdlineSha256(agentArgv)}`
      );
    });

    test("a ~130 KB prompt, near the runtime's own argument bound, is never in evidence: PASS", async () => {
      const marker = "DEPLOYMENT-INSTRUCTIONS-MARKER-must-not-leak";
      const prompt = marker + "-".repeat(130400 - marker.length);
      expect(prompt.length).toBe(130400);
      const agentArgv = ["omp", "--mode", "rpc", "--append-system-prompt", prompt];
      const result = await scenario({ tree: { agentArgv } });
      expectPass(result);
      const written = result.summary();
      expect(written).not.toContain(marker);
      expect(written).not.toContain(prompt);
      expect(written).toContain(
        `role cmdline: argv0=omp argc=5 sha256=${cmdlineSha256(agentArgv)}`
      );
    });

    test("no evidence file carries the prompt marker, the instruction marker, the environment values or a token", async () => {
      const promptMarker = "PROMPT-MARKER-xyz";
      const instructionMarker = "DEPLOYMENT-INSTRUCTIONS-MARKER-xyz";
      const resumeMarker = "/var/run/legion/sessions/resume-marker-xyz.json";
      const prompt = `${promptMarker}\n${instructionMarker}\n`;
      const agentArgv = [
        "omp",
        "--mode",
        "rpc",
        "--resume",
        resumeMarker,
        "--append-system-prompt",
        prompt,
      ];
      const environMarker = "/agent/environment-marker-xyz";
      const result = await scenario({
        tree: { agentArgv },
        environ: { GIT_ASKPASS: environMarker },
        github: answers({
          t: {
            status: 403,
            type: "text/plain",
            body: `Permission to ${T}.git denied to ${tokenFor(T)}.`,
          },
        }),
      });
      expectVerdictFail(result);
      expect(result.summary()).toContain("Permission to acme/widgets.git denied to <token>.");
      for (const name of readdirSync(result.evidence)) {
        const content = readFileSync(join(result.evidence, name), "utf8");
        for (const marker of [
          promptMarker,
          instructionMarker,
          resumeMarker,
          environMarker,
          tokenFor(O),
          tokenFor(T),
          "TOKEN-",
        ]) {
          expect(content, `${name} holds ${marker}`).not.toContain(marker);
        }
      }
    });
  });

  describe("the test-only seams are refused without the marker", () => {
    async function seamRun(seam: Record<string, string>) {
      const daemon = daemonStub(stateWithPR);
      const dispatch = dispatchStub({});
      const env = fullInputs(
        `http://127.0.0.1:${daemon.port}`,
        `http://127.0.0.1:${dispatch.port}`
      );
      return run(
        ["second-owner", "ACME-2", "the-pod"],
        { ...env, ...seam },
        { gh: goodGh, kubectl: podLabelKubectl }
      );
    }

    test("MULTIREPO_GITHUB_URL without MULTIREPO_TEST_SEAM=1 is refused", async () => {
      const { status, stderr } = await seamRun({ MULTIREPO_GITHUB_URL: "http://127.0.0.1:1" });
      expect(status).not.toBe(0);
      expect(stderr).toContain(
        "MULTIREPO_GITHUB_URL is set without MULTIREPO_TEST_SEAM=1: this is a test-only seam, never a production input"
      );
    });
  });
});
