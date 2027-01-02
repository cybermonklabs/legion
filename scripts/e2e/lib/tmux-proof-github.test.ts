import { expect, test } from "bun:test";
import { chmodSync, existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { scriptFunctions } from "./script-functions";

const scratch = temporaryDirectories("tmux-proof-github");
const functions = scriptFunctions(
  join(import.meta.dir, "tmux-proof.sh"),
  join(import.meta.dir, "rig.sh")
);

function bash(script: string, env: Record<string, string> = {}) {
  const run = Bun.spawnSync(["bash", "-c", script, "tmux-proof-github"], {
    env: { PATH: process.env.PATH ?? "/usr/bin:/bin", ...env },
  });
  return { out: run.stdout.toString(), err: run.stderr.toString(), status: run.exitCode };
}

const rigStubs = `set -euo pipefail
note() { printf 'note: %s\\n' "$*"; }
fail() { printf 'FAIL: %s\\n' "$*" >&2; exit 1; }
`;

function adapterStart(route: string, env: Record<string, string> = {}) {
  const work = scratch();
  const run = bash(
    `${rigStubs}
work=${work} evidence=${work} repo=sjawhar/legion-smoke github_route=${route} bun_bin=/pinned/bun root=/checkout
implement_app_secret=LEGION_IMPLEMENT_APP app_proxy_read_profile=GITHUB_READ deployment_label="multi-task release proof"
airlock_ttl() { printf '21599s\\n'; }
openssl() {
  case $1 in
  genpkey) printf 'PRIVATE KEY PEM\\n' ;;
  pkey) cat >/dev/null && [ "$3" = -out ] && printf 'PUBLIC KEY PEM\\n' >"$4" ;;
  *) return 64 ;;
  esac
}
start_process() { printf 'start_process:'; printf ' [%s]' "$@"; printf '\\n'; }
await_start() { :; }
report_port() { [ "$1" = "$work/logs/dispatch_github.log" ] && printf '41234\\n'; }
dispatch_github_pid=1
${functions("start_dispatch_github")}
start_dispatch_github
printf 'base %s\\n' "$dispatch_github_base"
printf 'pem %s\\n' "$(printf '%s' "$dispatch_github_pem" | base64 -d)"
printf 'public %s\\n' "$(cat "$work/dispatch-app-public.pem")"`,
    env
  );
  return { ...run, work };
}

const adapter = "/checkout/scripts/e2e/lib/single-node-dispatch-github.ts";

test("on the proxy route by default, Dispatch's GitHub adapter reads the repository through the airlock", () => {
  const run = adapterStart("proxy");
  expect(run.err).toBe("");
  expect(run.status).toBe(0);
  expect(run.out).toContain(
    `start_process: [dispatch_github] [agent-secrets] [GITHUB_READ] [--target] [sjawhar/legion-smoke] [--ttl] [21599s] [--reason] [multi-task release proof's Dispatch reads sjawhar/legion-smoke as the implement App through the airlock proxy] [--] [/pinned/bun] [${adapter}] [--airlock] [sjawhar/legion-smoke] [GITHUB_READ] [${run.work}/dispatch-app-public.pem]\n`
  );
  expect(run.out).toContain("base http://127.0.0.1:41234\n");
  expect(run.out).toContain("pem PRIVATE KEY PEM\n");
  expect(run.out).toContain("public PUBLIC KEY PEM\n");
});

for (const [route, env] of [
  ["proxy", { LEGION_E2E_PROXY_TRANSPORT: "release" }],
  ["key", {}],
] as const) {
  test(`on the ${route} route${route === "proxy" ? " with the release transport" : ""}, the adapter reads with the implement App's read release`, () => {
    const run = adapterStart(route, env);
    expect(run.err).toBe("");
    expect(run.status).toBe(0);
    expect(run.out).toContain(
      `start_process: [dispatch_github] [/pinned/bun] [${adapter}] [sjawhar/legion-smoke] [LEGION_IMPLEMENT_APP_READ] [${run.work}/dispatch-app-public.pem]\n`
    );
    expect(run.out).toContain("base http://127.0.0.1:41234\n");
  });
}

test("the proof's Dispatch starts with the throwaway App pointed at the adapter, opens the held plan fields and lists the project for the parent-status rule", () => {
  const run = bash(`${rigStubs}
project=MT1 dispatch_github_pem=UEVN dispatch_github_base=http://127.0.0.1:41234
start_dispatch() {
  printf 'env %s %s %s\\n' "$DISPATCH_APP_CLIENT_ID" "$DISPATCH_APP_PEM_B64" "$DISPATCH_GITHUB_API_BASE"
  printf '%s\\n' "$@"
}
${functions("start_proof_dispatch")}
start_proof_dispatch`);
  expect(run).toEqual({
    out: "env single-node-fixture UEVN http://127.0.0.1:41234\nDISPATCH_PARENT_STATUS_RULE_PROJECTS=MT1\nDISPATCH_CREATE_HELD_PLAN_FIELDS=on\n",
    err: "",
    status: 0,
  });
});

const proxyTransports: [string, Record<string, string>, string][] = [
  ["proxy", {}, ""],
  ["proxy", { LEGION_E2E_PROXY_TRANSPORT: "airlock" }, ""],
  ["proxy", { LEGION_E2E_PROXY_TRANSPORT: "release" }, ""],
  ["key", {}, ""],
  [
    "proxy",
    { LEGION_E2E_PROXY_TRANSPORT: "direct" },
    "LEGION_E2E_PROXY_TRANSPORT must be airlock or release",
  ],
  [
    "proxy",
    { LEGION_E2E_PROXY_TRANSPORT: "release", HTTPS_PROXY: "http://127.0.0.1:3128" },
    "LEGION_E2E_PROXY_TRANSPORT=release needs direct access to GitHub with no HTTPS proxy",
  ],
  [
    "key",
    { LEGION_E2E_PROXY_TRANSPORT: "release" },
    "LEGION_E2E_PROXY_TRANSPORT=release needs the proxy route",
  ],
];
for (const [route, env, refusal] of proxyTransports) {
  test(`the ${route} route with ${JSON.stringify(env)} is ${refusal ? "refused" : "taken"}`, () => {
    const run = bash(
      `${rigStubs}
github_route=${route}
${functions("read_proxy_transport")}
read_proxy_transport
echo taken`,
      env
    );
    if (refusal) {
      expect(run.status).not.toBe(0);
      expect(run.err).toContain(refusal);
    } else {
      expect(run).toEqual({ out: "taken\n", err: "", status: 0 });
    }
  });
}

function fixtureBucketsStandIn(work: string, flags: string[]) {
  writeFileSync(
    join(work, "help"),
    flags.map((flag) => `  ${flag}\n    \twhat ${flag.split(" ")[0]} does\n`).join("")
  );
  writeFileSync(
    join(work, "fixturebuckets"),
    `#!/bin/sh
help=$(cat "${work}/help")
nl='
'
if [ "$1" = -h ]; then printf 'Usage of fixturebuckets:\\n%s\\nfixturebuckets: flag: help requested\\n' "$help" >&2; exit 1; fi
for arg do
  case $arg in
  -*)
    case "$nl$help$nl" in
    *"$nl  $arg$nl"* | *"$nl  $arg "*) ;;
    *) printf 'fixturebuckets: flag provided but not defined: %s\\n' "$arg" >&2; exit 1 ;;
    esac
    ;;
  esac
done
printf '%s\\n' "$*" >"${work}/provisioned"
`
  );
  chmodSync(join(work, "fixturebuckets"), 0o755);
}

function fixtureBuckets(flags: string[]) {
  const work = scratch();
  fixtureBucketsStandIn(work, flags);
  mkdirSync(join(work, "logs"));
  const run = bash(`${rigStubs}
work=${work} evidence=${work} nats_host=127.0.0.2 port_nats=4222
${functions("provision_fixture_buckets")}
${functions("proof_fixture_buckets")}
proof_fixture_buckets
printf 'ci_copies=%s\\n' "$ci_copies"`);
  const provisioned = join(work, "provisioned");
  return {
    ...run,
    provisioned: existsSync(provisioned) ? readFileSync(provisioned, "utf8") : null,
  };
}

const noPrivateProjects =
  "note: the release's fixturebuckets makes no private-projects bucket (-private-projects), so the rig provisions none\n";
const noCIStreams =
  "note: the release's fixturebuckets makes no CI copy or receipt stream (-ci-evidence), so its listener copies no CI delivery to Dispatch\n";
const fixtureBucketsReleases: {
  release: string;
  flags: string[];
  provisioned: string;
  out: string;
}[] = [
  {
    release: "legion-v32.4.0",
    flags: ["-replicas int", "-url string"],
    provisioned: "-url nats://127.0.0.2:4222\n",
    out: `${noPrivateProjects}${noCIStreams}ci_copies=\n`,
  },
  {
    release: "legion-v32.5.0",
    flags: ["-private-projects", "-replicas int", "-url string"],
    provisioned: "-url nats://127.0.0.2:4222 -private-projects\n",
    out: `${noCIStreams}ci_copies=\n`,
  },
  {
    release: "this checkout",
    flags: [
      "-ci-evidence",
      "-ci-evidence-max-bytes int",
      "-dispatch-endpoints",
      "-private-projects",
      "-private-projects-synced",
      "-replicas int",
      "-role-stores",
      "-url string",
    ],
    provisioned: "-url nats://127.0.0.2:4222 -private-projects -ci-evidence\n",
    out: "ci_copies=on\n",
  },
  {
    release: "a build with -private-projects-synced and -ci-evidence-max-bytes alone",
    flags: ["-ci-evidence-max-bytes int", "-private-projects-synced", "-url string"],
    provisioned: "-url nats://127.0.0.2:4222\n",
    out: `${noPrivateProjects}${noCIStreams}ci_copies=\n`,
  },
];
for (const { release, flags, provisioned, out } of fixtureBucketsReleases) {
  test(`the fixturebuckets of ${release} gets only the flags its help lists`, () => {
    const run = fixtureBuckets(flags);
    expect(run).toEqual({ out, err: "", status: 0, provisioned });
  });
}

test("the stand-in fixturebuckets refuses a flag its help does not list, as a release's own does", () => {
  const work = scratch();
  fixtureBucketsStandIn(work, ["-replicas int", "-url string"]);
  const run = bash(`"${work}/fixturebuckets" -url nats://127.0.0.2:4222 -private-projects`);
  expect(run).toEqual({
    out: "",
    err: "fixturebuckets: flag provided but not defined: -private-projects\n",
    status: 1,
  });
  expect(existsSync(join(work, "provisioned"))).toBe(false);
});

for (const copies of ["on", ""]) {
  test(`the listener ${copies ? "copies" : "does not copy"} CI deliveries where the CI streams are ${copies ? "" : "not "}made`, () => {
    const work = scratch();
    writeFileSync(join(work, "github-webhook-secret"), "s3cret");
    const run = bash(`${rigStubs}
work=${work} ci_copies=${copies} implement_app_id=5341240 review_app_id=
start_listener() { printf '%s=%s\\n' ENVOY_WEBHOOKS "$ENVOY_WEBHOOKS" ENVOY_GITHUB_WEBHOOK_SECRET "$ENVOY_GITHUB_WEBHOOK_SECRET" ENVOY_REVIEWER_APP_ID "$ENVOY_REVIEWER_APP_ID" ENVOY_GITHUB_CI_COPIES "\${ENVOY_GITHUB_CI_COPIES-unset}"; }
${functions("start_proof_listener")}
start_proof_listener`);
    expect(run).toEqual({
      out: `ENVOY_WEBHOOKS=github\nENVOY_GITHUB_WEBHOOK_SECRET=s3cret\nENVOY_REVIEWER_APP_ID=5341240\nENVOY_GITHUB_CI_COPIES=${copies || "unset"}\n`,
      err: "",
      status: 0,
    });
  });
}

test("the relay posts the run's pull requests and checks to its listener, and a stopped relay ends the run", () => {
  const work = scratch();
  mkdirSync(join(work, "logs"));
  writeFileSync(
    join(work, "bun"),
    `#!/bin/sh
printf '%s\\n' "$@" >"${work}/relay-args"
printf '{"stopped":"the installation budget is down to 4999"}\\n' >>"${work}/relay.jsonl"
exit 3
`
  );
  chmodSync(join(work, "bun"), 0o755);
  const run = bash(`${rigStubs}
work=${work} evidence=${work} repo=sjawhar/legion-smoke project=MT7 port_listener=3100 bun_bin=${work}/bun root=/checkout
${functions("start_proof_relay")}
start_proof_relay
wait "$relay_pid" || :
cat "$evidence/pane-endpoint-violation.txt"`);
  expect(run.err).toBe("");
  expect(run.status).toBe(0);
  expect(readFileSync(join(work, "relay-args"), "utf8")).toBe(
    [
      "/checkout/scripts/e2e/lib/github-relay.ts",
      "--repo",
      "sjawhar/legion-smoke",
      "--prefix",
      "legion/MT7-",
      "--listener",
      "http://127.0.0.1:3100",
      "--secret-file",
      `${work}/github-webhook-secret`,
      "--log",
      `${work}/relay.jsonl`,
      "",
    ].join("\n")
  );
  expect(run.out).toBe(
    'the GitHub relay stopped (exit 3): {"stopped":"the installation budget is down to 4999"}\n'
  );
  expect(existsSync(join(work, "logs", "relay.log"))).toBe(true);
});
