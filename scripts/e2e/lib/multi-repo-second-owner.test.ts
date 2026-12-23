import { afterEach, describe, expect, setDefaultTimeout, test } from "bun:test";
import { createHash } from "node:crypto";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createServer } from "node:http";
import { createServer as createSocketServer } from "node:net";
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

// These guards cover credential isolation,
// including the refusal of MULTIREPO_GITHUB_URL without the test-seam marker,
// since that URL decides which host receives the role's credential,
// and keep the agent's prompts, environment values and tokens out of the evidence.

useScratchDirectory();
setDefaultTimeout(libRowBoundMs);

afterEach(() => {
  closeServers();
});

const T = "acme/widgets";
const O = "zeta/tools";
const ADVERTISEMENT_TYPE = "application/x-git-receive-pack-advertisement";
const ROLE_CONFIG = "/tmp/legion-gh-test";
const RELAY_DIR = `${ROLE_CONFIG}/relay`;
const SESSION_MARKER = "github-session-AAAAAAAAAAAAAAAAAAAAAAAAAA";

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

// The token the fake `legion git-credential get` prints for a repository.
const tokenFor = (repo: string) => `TOKEN-${repo.replace("/", "_")}`;

const passwordOf = (authorization: string) =>
  Buffer.from(authorization.replace(/^Basic /, ""), "base64")
    .toString("utf8")
    .split(":")
    .slice(1)
    .join(":");

// By default each repository is served the advertisement GitHub gives a token that may write;
// `answers` can override T's response to exercise redaction on a refusal.
const answers =
  (override: { t?: GithubAnswer }): GithubHandler =>
  ({ repo }) =>
    repo === O ? advertisement : (override.t ?? advertisement);

// githubStub stands in for github.com: it answers `GET /<owner>/<name>.git/info/refs` through
// `handler`, and records a request that is not the receive-pack advertisement request, or is not
// sent with that repository's own token as the Basic password, in `unexpected` and answers it 500.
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
  noSocket?: boolean;
  wrongSocketPeer?: boolean;
}

// scenario runs second-owner against the stubs and the role's fakes; MULTIREPO_PROC_ROOT and
// MULTIREPO_GITHUB_URL are accepted only beside the test-seam marker the run sets.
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
  fakeRoleLegion(imageBin(root), legionRecord);
  mkdirSync(root + ROLE_CONFIG, { mode: 0o700, recursive: true });
  mkdirSync(root + RELAY_DIR, { mode: 0o700 });
  const socketPath = `${RELAY_DIR}/github.sock`;
  const config = `version: '1'\nhttp_unix_socket: "${socketPath}"\ntelemetry: disabled\nprompt: disabled\n`;
  const hosts = `github.com:\n    user: x-access-token\n    oauth_token: ${SESSION_MARKER}\n`;
  fakeRoleGh(
    join(root, "usr", "local", "bin"),
    T,
    ghRecord,
    config.replace(`"${socketPath}"`, JSON.stringify(root + socketPath)),
    hosts
  );
  for (const dir of [ROLE_CONFIG, RELAY_DIR]) {
    writeFileSync(`${root}${dir}/config.yml`, config, { mode: 0o600 });
    writeFileSync(`${root}${dir}/hosts.yml`, hosts, { mode: 0o600 });
  }
  if (!options.noSocket) {
    const server = createSocketServer((connection) => connection.end());
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    server.once("error", reject);
    server.listen(root + socketPath, resolve);
    await promise;
    servers.trackCloser(() => server.close());
    chmodSync(root + socketPath, 0o600);
  }
  const home = join(newWork(), "home");
  mkdirSync(home, { recursive: true });
  options.prepareHome?.(home);
  const environ = {
    PATH: "/usr/bin:/bin",
    HOME: home,
    POD_UID: "test-pod-uid",
    LEGION_GH_PATH: "/usr/local/bin/gh",
    LEGION_GH_OWNERS_DIR: OWNERS_DIR,
    GH_CONFIG_DIR: ROLE_CONFIG,
    LEGION_GIT_CREDENTIAL_CONFIG_DIR: `${OWNERS_DIR}/zeta`,
    LEGION_WORKSPACE: "/workspace",
    ...options.environ,
  };
  const relayPID = options.wrongSocketPeer ? process.pid + 1 : process.pid;
  const procRoot = fakeProcTree(environ, { pid: relayPID, dir: RELAY_DIR }, options.tree);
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

// A verdict FAIL, reached through the summary: the probe ran and its evidence was written.
function expectVerdictFail(result: Outcome): void {
  expect(result.status).not.toBe(0);
  expect(result.stderr).toContain("CHECK second-owner: FAIL");
  expect(existsSync(join(result.evidence, "second-owner.txt"))).toBe(true);
}

// cmdlineSha256 mirrors how writeProcEntry writes a /proc/<pid>/cmdline file (NUL-joined argv,
// trailing NUL, UTF-8 bytes): the digest the prober computes over the whole file.
function cmdlineSha256(argv: string[]): string {
  return createHash("sha256")
    .update(Buffer.from(`${argv.join("\0")}\0`, "utf8"))
    .digest("hex");
}

describe("second-owner: the role's credential, resolved once, reaching another owner's repository", () => {
  // git reads ~/.netrc, and urllib does not; the probes send the credential the role's own helper
  // prints for each repository and nothing else. Here the agent's HOME carries O's token for
  // github.com while GitHub serves the advertisement only to a repository's own token: a prober
  // that used the netrc would send O's token for T and be refused, failing the verdict. It sends
  // T's own, so the verdict is PASS.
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

  // The prober runs the image's own `legion` and `gh` by absolute path, with constants of its own
  // and none of the agent's environment: the agent's code can rewrite its own /proc/<pid>/environ
  // in place, so nothing read from there may choose a binary, a search path or a credential
  // directory.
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
      expect(gh.envs).toEqual([
        {
          HOME: "/nonexistent",
          PATH: imageEnv(result.root).PATH,
          GH_CONFIG_DIR: expect.stringMatching(/^\/tmp\/legion-gh-probe-/),
          GH_NO_UPDATE_NOTIFIER: "1",
        },
      ]);
    });

    test("a transplanted GH_CONFIG_DIR fails without running gh or the Git helpers", async () => {
      const result = await scenario({ environ: { GH_CONFIG_DIR: "/tmp/legion-gh-transplant" } });
      expect(result.status).not.toBe(0);
      expect(result.stderr).toContain("agent environment does not match the shim's GitHub session");
      expect(recordedCalls(result.ghRecord).args).toEqual([]);
      expect(recordedCalls(result.legionRecord).args).toEqual([]);
      expect(result.github.requests).toEqual([]);
    });

    test("a missing relay process does not fall back to the Git credential bundle", async () => {
      const result = await scenario({ tree: { noRelay: true } });
      expect(result.status).not.toBe(0);
      expect(result.stderr).toContain("expected exactly one GitHub session relay");
      expect(recordedCalls(result.ghRecord).args).toEqual([]);
      expect(result.github.requests).toEqual([]);
    });

    test("a relay without its socket does not run gh or fall back to the Git credential bundle", async () => {
      const result = await scenario({ noSocket: true });
      expect(result.status).not.toBe(0);
      expect(result.stderr).toContain("could not verify the shim's GitHub session");
      expect(recordedCalls(result.ghRecord).args).toEqual([]);
      expect(result.github.requests).toEqual([]);
    });

    test("a socket owned by another process is rejected before using stock gh", async () => {
      const result = await scenario({ wrongSocketPeer: true });
      expect(result.status).not.toBe(0);
      expect(result.stderr).toContain("could not verify the shim's GitHub session");
      expect(recordedCalls(result.ghRecord).args).toEqual([]);
      expect(result.github.requests).toEqual([]);
    });

    test("a sibling command using another profile is not the GitHub session relay", async () => {
      const result = await scenario({ tree: { relayProfile: "OTHER_PROFILE" } });
      expect(result.status).not.toBe(0);
      expect(result.stderr).toContain("expected exactly one GitHub session relay");
      expect(recordedCalls(result.ghRecord).args).toEqual([]);
      expect(result.github.requests).toEqual([]);
    });
  });

  describe("nothing of the agent's cmdline or environment reaches evidence", () => {
    // A pod agent's cmdline carries --append-system-prompt <its prompt file>, and one launched by
    // an older daemon carried the whole composed prompt there, deployment instructions included,
    // which this case stands in for. The evidence holds only the pid, argv[0], the argument count,
    // and a sha256 of the whole /proc/<pid>/cmdline file, from one parse that reads the file once
    // and cannot restart mid-argv.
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

    // A prompt just under the 131,072 bytes Linux allows one argument (MAX_ARG_STRLEN), as an
    // older daemon's agent could carry, would make a line-batching redactor (xargs) lose its
    // "previous argument was --append-system-prompt" state across invocations. The parser reads
    // the whole file once; a near-limit prompt proves it never restarts.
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

    // Every evidence file this observation wrote (summary and raw alike) is searched for the
    // prompt, instruction and environment markers and for the credentials' own tokens: a refusal
    // of T, which is a FAIL here, echoes the token back, and the prober must not keep it even
    // then — the evidence of a failed run is read by the same people.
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
