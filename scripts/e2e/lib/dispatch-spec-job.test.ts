import { expect } from "bun:test";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import {
  base,
  bash,
  client,
  commit,
  expectRefused,
  expectWholeRun,
  hostPrograms,
  jsonLines,
  passed,
  python,
  realJq,
  realLs,
  row,
  specJobRig,
  tar,
  threeFailed,
} from "./dispatch-spec-job-rig";

// The options, refusals and manifest of scripts/e2e/dispatch-spec-job.sh, through whole runs of the
// script against the rig's stand-ins (dispatch-spec-job-rig.ts), and the commands of the Job's
// container. Row j1 runs the Job's own command, read from the manifest a dry run prints, with its
// scratch directory moved under the row's and stand-ins for git, curl, unzip, bun, go, node and ls,
// so it checks the commands the Job's container runs rather than the manifest's words.
const { scratch, waits, runScript } = specJobRig("dispatch-spec-job");
const host = hostGate({ programs: hostPrograms });

// Stand-ins for the programs the Job's command runs that would reach the network or build: each
// records its arguments and working directory as one JSON line, through python3, since jq reads an
// option such as --version among its positional arguments. bun's build:web writes the dist's
// index.html where it runs, and the Job's bunx is bun under that name.
const record = (file: string) =>
  `${python} -c 'import json, os, sys; print(json.dumps({"name": os.path.basename(sys.argv[1]), "argv": sys.argv[2:], "cwd": os.path.realpath("."), "webDist": os.environ.get("DISPATCH_E2E_SERVER_WEB_DIST")}))' "$0" "$@" >> "$SPEC_TEST_RECORDS/${file}"`;
const bunDouble = `#!${bash}
${record("bun.jsonl")}
if [ "$(basename "$0") $*" = "bun --version" ]; then echo 1.4.4; fi
if [ "$(basename "$0") $*" = "bun --bun run build:web" ]; then mkdir -p web/dist && echo '<!doctype html>' > web/dist/index.html; fi
exit 0
`;
const gitDouble = `#!${bash}
${record("git.jsonl")}
dir=$PWD
if [ "$1" = -C ]; then dir=$2; shift 2; fi
while [ "$1" = -c ]; do shift 2; done
case "$1" in
  init) mkdir -p "\${!#}" ;;
  remote | config | fetch | status) ;;
  checkout) cp -R "$SPEC_TEST_TREE/." "$dir/" ;;
  rev-parse) echo 1111111111111111111111111111111111111111 ;;
  log) echo "commit 1111111111111111111111111111111111111111" ;;
  *) echo "stand-in git: no answer for $*" >&2; exit 1 ;;
esac
`;
const jobCurlDouble = `#!${bash}
out=""
url=""
while [ $# -gt 0 ]; do
  case "$1" in
    -o) out=$2; shift 2 ;;
    -H | -X | --data-binary | --retry) shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
echo "$url" >> "$SPEC_TEST_RECORDS/curl.urls"
case "$url" in
  https://go.dev/dl/*) cp "$SPEC_TEST_GO_TARBALL" "$out" ;;
  https://github.com/oven-sh/bun/releases/*) echo "a stand-in of bun's zip" > "$out" ;;
  *computeMetadata*) printf '{"%s":"%s"}\\n' access_token stand-in ;;
  https://storage.googleapis.com/upload/*) echo '{"generation":"7"}' ;;
  *) echo "stand-in curl: no answer for $url" >&2; exit 22 ;;
esac
`;
const unzipDouble = `#!${bash}
mkdir -p "\${!#}/bun-linux-x64" && cp "$SPEC_TEST_BUN" "\${!#}/bun-linux-x64/bun" && chmod +x "\${!#}/bun-linux-x64/bun"
`;
const goDouble = `#!${bash}
echo "go $* in $(pwd -P)" >> "$SPEC_TEST_RECORDS/go.calls"
[ "$1" != version ] || echo "go version go1.27.3 linux/amd64"
`;
const nodeDouble = `#!${bash}
echo v26.13.0
`;
const lsDouble = `#!${bash}
if [ "$*" = /ms-playwright ]; then echo chromium-1234; else exec ${realLs} "$@"; fi
`;

host.test(
  "g1: --grep hands the Job's container the regex as DSJ_GREP, each $ doubled against Kubernetes's expansion of an env value, and the run names it",
  () => {
    const regex = "comment: (bullet|numbered|task) list keys$";
    const run = runScript("g1", ["--grep", regex], {
      status: 0,
      rows: [row("bullet list keys", 137, "expected", passed)],
    });
    expectWholeRun(run);
    expect({
      exit: run.exit,
      grep: run.env?.["DSJ_GREP"],
      named: run.lines.includes(`grep:          ${regex}`),
    }).toEqual({ exit: 0, grep: "comment: (bullet|numbered|task) list keys$$", named: true });
  }
);

host.test(
  "p1: --project hands the Job's container the project as DSJ_PROJECT, chromium where none is given",
  () => {
    const report = { status: 0, rows: [row("bullet list keys", 137, "expected", passed)] };
    const plain = runScript("p1-plain", [], report);
    const stub = runScript("p1-stub", ["--project", "stub"], report);
    expectWholeRun(plain);
    expectWholeRun(stub);
    expect({
      plain: plain.env?.["DSJ_PROJECT"],
      stub: stub.env?.["DSJ_PROJECT"],
      named: stub.lines.includes("project:       stub"),
    }).toEqual({ plain: "chromium", stub: "stub", named: true });
  }
);

host.test(
  "c1: --client hands the Job's container that commit as DSJ_CLIENT beside --merge-main's tree, and the run names it",
  () => {
    const run = runScript("c1", ["--merge-main", "--client", client], {
      status: 1,
      rows: threeFailed,
    });
    expectWholeRun(run);
    expect({
      exit: run.exit,
      client: run.env?.["DSJ_CLIENT"],
      mode: run.env?.["DSJ_MODE"],
      named: run.lines.some((line) =>
        line.startsWith(`client:        the web client of ${client}`)
      ),
    }).toEqual({ exit: 1, client, mode: "merge-main", named: true });
  }
);

host.test(
  "c2: --client with --base, with --commit's own commit or with a stub project is refused before any call of kubectl",
  () => {
    expectRefused(
      runScript("c2-base", ["--client", client, "--base", base]),
      /--client and --base/
    );
    expectRefused(runScript("c2-commit", ["--client", commit]), /--client is --commit/);
    expectRefused(
      runScript("c2-stub", ["--client", client, "--project", "stub-phone"]),
      /--client with the project stub-phone/
    );
  }
);

interface Container {
  command: string[];
  args: string[];
  env: { name: string; value: string }[];
}

/** The Job's container in the manifest a dry run of the script prints with EXTRA. */
function dryRunContainer(id: string, extra: string[]): Container {
  const run = runScript(id, ["--dry-run", ...extra]);
  const heading = "== the manifest, rendered and not created\n";
  const start = run.stdout.indexOf(heading);
  expect({
    exit: run.exit,
    refused: run.calls.filter((call) => call.refused !== undefined),
    printed: start !== -1 ? true : `${run.stdout}${run.stderr}`,
  }).toEqual({ exit: 0, refused: [], printed: true });
  const text = run.stdout.slice(start + heading.length);
  const manifest = Bun.YAML.parse(text.slice(0, text.indexOf("\n\n== "))) as {
    spec: { template: { spec: { containers: Container[] } } };
  };
  const container = manifest.spec.template.spec.containers[0];
  if (container === undefined) throw new Error(`the dry run printed no container: ${text}`);
  return container;
}

/** TEXT as Kubernetes hands it to a container whose environment is ENV: each $$ made one $, and
 *  each $(NAME) of ENV made its value. */
function expanded(text: string, env: Record<string, string>): string {
  return text.replace(/\$\$|\$\(([A-Za-z_][A-Za-z0-9_]*)\)/g, (found, name: string | undefined) =>
    found === "$$" ? "$" : name !== undefined && name in env ? (env[name] as string) : found
  );
}

interface BunCall {
  name: string;
  argv: string[];
  cwd: string;
  webDist: string | null;
}

/** CONTAINER's command run with its environment, its scratch directory moved under the row's, and
 *  the stand-ins first on its PATH, each tree it checks out a copy of a small tree that holds the
 *  spec and the pins the tools step reads. */
function runJob(id: string, container: Container) {
  const dir = scratch(id);
  const bin = join(dir, "bin");
  const records = join(dir, "records");
  const tree = join(dir, "tree");
  const root = join(dir, "scratch");
  for (const made of [bin, records, root, join(dir, "home"), join(dir, "go-src", "go")]) {
    mkdirSync(made, { recursive: true });
  }
  if (realJq !== null) symlinkSync(realJq, join(bin, "jq"));
  const bun = join(dir, "bun-stand-in");
  writeFileSync(bun, bunDouble, { mode: 0o755 });
  const doubles = {
    git: gitDouble,
    curl: jobCurlDouble,
    unzip: unzipDouble,
    go: goDouble,
    node: nodeDouble,
    ls: lsDouble,
  };
  for (const [name, text] of Object.entries(doubles))
    writeFileSync(join(bin, name), text, { mode: 0o755 });
  const goTarball = join(dir, "go.tgz");
  const packed = Bun.spawnSync([tar, "-C", join(dir, "go-src"), "-czf", goTarball, "go"]);
  expect(packed.exitCode, packed.stderr.toString()).toBe(0);
  const goSha256 = createHash("sha256").update(readFileSync(goTarball)).digest("hex");
  const files: Record<string, string> = {
    "packages/dispatch/e2e/textarea-list-tab.e2e.ts": "// the spec, a stand-in\n",
    "packages/envoy/go.mod": "module stand-in\n",
    "packages/daemon/docker/worker.Dockerfile": `ARG GO_VERSION=1.27.3\nARG GO_SHA256=${goSha256}\n`,
    ".bun-version": "1.4.4\n",
    ".github/scripts/ci-tools.sh": [
      "ci_tools_field() { echo 1.4.4; }",
      `ci_tools_digest() { echo ${"a".repeat(64)}; }`,
      "ci_tools_verify() { return 0; }",
      "ci_tools_source_name() { echo primary; }",
      "",
    ].join("\n"),
  };
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(join(tree, path, ".."), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
  const env = Object.fromEntries(
    container.env.map((each) => [each.name, expanded(each.value, {})])
  );
  const lines = expanded(container.args[0] ?? "", env).split("\n");
  expect({
    command: container.command,
    scratchLines: lines.filter((line) => line === "S=/scratch").length,
  }).toEqual({ command: ["/bin/bash", "-c"], scratchLines: 1 });
  const body = lines.map((line) => (line === "S=/scratch" ? `S=${root}` : line)).join("\n");
  const run = Bun.spawnSync([bash, "-c", body], {
    cwd: dir,
    env: {
      ...env,
      PATH: `${bin}:${process.env.PATH ?? ""}`,
      HOME: join(dir, "home"),
      GCE_METADATA_HOST: "metadata.spec-test.test",
      SPEC_TEST_RECORDS: records,
      SPEC_TEST_TREE: tree,
      SPEC_TEST_GO_TARBALL: goTarball,
      SPEC_TEST_BUN: bun,
    },
    stdout: "pipe",
    stderr: "pipe",
    timeout: Math.max(1, Math.floor(waits.end() - performance.now())),
    killSignal: "SIGKILL",
  });
  return {
    exit: run.exitCode,
    stdout: run.stdout.toString(),
    root,
    physical: realpathSync(root),
    bun: jsonLines<BunCall>(join(records, "bun.jsonl")),
    git: jsonLines<{ argv: string[] }>(join(records, "git.jsonl")).map((call) => call.argv),
  };
}

host.test(
  "j1: the Job's command builds --client's web client in a tree of its own, serves it through DISPATCH_E2E_SERVER_WEB_DIST, and runs Playwright in --project with --grep; with none of them it runs main's command",
  () => {
    const grep = "comment: (bullet|numbered|task) list keys$";
    const job = runJob(
      "j1-client",
      dryRunContainer("j1-client-dry", ["--client", client, "--project", "webkit", "--grep", grep])
    );
    const plain = runJob("j1-plain", dryRunContainer("j1-plain-dry", []));
    const builds = (S: string): BunCall[] => [
      { name: "bun", argv: ["--version"], cwd: `${S}/src`, webDist: null },
      {
        name: "bun",
        argv: ["install", "--frozen-lockfile", "--ignore-scripts"],
        cwd: `${S}/src`,
        webDist: null,
      },
      {
        name: "bun",
        argv: ["run", "build:contracts"],
        cwd: `${S}/src/packages/dispatch`,
        webDist: null,
      },
      {
        name: "bun",
        argv: ["--bun", "run", "build:web"],
        cwd: `${S}/src/packages/dispatch`,
        webDist: null,
      },
    ];
    const playwright = (project: string, extra: string[]) => [
      "playwright",
      "test",
      "--config",
      "e2e/playwright.config.ts",
      `--project=${project}`,
      "--workers=1",
      "--reporter=list,json,html,./e2e/failure-reporter.ts",
      ...extra,
      "e2e/textarea-list-tab.e2e.ts",
    ];
    const clientDist = `${job.root}/client/packages/dispatch/web/dist`;
    const uploadedLine =
      /^UPLOADED: gs:\/\/example-bucket\/spec-test\/[0-9a-f]{8}\/report\.tgz#7$/m;
    expect({
      exit: job.exit,
      uploaded: uploadedLine.test(job.stdout) ? true : job.stdout,
      bun: job.bun,
      clientCheckout: job.git.filter((argv) => argv[0] === "-C"),
      clientDistBuilt: existsSync(join(clientDist, "index.html")),
    }).toEqual({
      exit: 0,
      uploaded: true,
      bun: [
        ...builds(job.physical),
        {
          name: "bun",
          argv: ["install", "--frozen-lockfile", "--ignore-scripts"],
          cwd: `${job.physical}/client`,
          webDist: null,
        },
        {
          name: "bun",
          argv: ["run", "build:contracts"],
          cwd: `${job.physical}/client/packages/dispatch`,
          webDist: null,
        },
        {
          name: "bun",
          argv: ["--bun", "run", "build:web"],
          cwd: `${job.physical}/client/packages/dispatch`,
          webDist: null,
        },
        {
          name: "bunx",
          argv: playwright("webkit", ["--grep", grep]),
          cwd: `${job.physical}/src/packages/dispatch`,
          webDist: clientDist,
        },
      ],
      clientCheckout: [
        [
          "-C",
          `${job.root}/client`,
          "remote",
          "add",
          "origin",
          "https://github.com/cybermonklabs/legion",
        ],
        ["-C", `${job.root}/client`, "fetch", "-q", "--depth", "1", "origin", client],
        ["-C", `${job.root}/client`, "checkout", "-q", "--detach", client],
        ["-C", `${job.root}/client`, "log", "-1", "--format=fuller", "HEAD"],
      ],
      clientDistBuilt: true,
    });
    expect({
      exit: plain.exit,
      uploaded: uploadedLine.test(plain.stdout) ? true : plain.stdout,
      bun: plain.bun,
      clientCheckout: plain.git.filter((argv) => argv[0] === "-C"),
    }).toEqual({
      exit: 0,
      uploaded: true,
      bun: [
        ...builds(plain.physical),
        {
          name: "bunx",
          argv: playwright("chromium", []),
          cwd: `${plain.physical}/src/packages/dispatch`,
          webDist: null,
        },
      ],
      clientCheckout: [],
    });
  }
);
