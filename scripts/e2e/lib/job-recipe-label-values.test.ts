import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const host = hostGate({ programs: ["bash", "python3", "jq"] });
const bash = hostTool("bash") ?? "bash";
const root = join(import.meta.dir, "..", "..", "..");
const scratch = temporaryDirectories("job-recipe-labels");
const read = (path: string) => readFileSync(join(root, path), "utf8");

function between(text: string, start: string, end: string) {
  const body = text.split(start)[1];
  if (body === undefined) throw new Error(`recipe has no ${start}`);
  return body.split(end)[0];
}

function render(recipe: string, owner: string, project: string) {
  const dir = scratch();
  const manifest = join(dir, "manifest");
  const calls = join(dir, "calls");
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(calls, "");
  writeFileSync(
    join(bin, "kubectl"),
    `#!${bash}
echo "$*" >>"$CALLS"
case " $* " in
  *" get deployment "*) echo '{"metadata":{"namespace":"example"},"spec":{"template":{"spec":{"initContainers":[{"name":"cloud-sql-proxy"}],"containers":[{"name":"envoy-dispatch","env":[]}]}}}}' ;;
  *" create "*) cat >"$MANIFEST"; echo pod/versions-example ;;
  *" get pod "*) echo Succeeded ;;
esac
`,
    { mode: 0o755 }
  );
  let command: string;
  let input = "";
  if (recipe === "Postgres Job") {
    const doc = read("docs/kubernetes.md");
    command = between(doc, "cat > \"$sequence\" <<'SEQUENCE'\n", "\nSEQUENCE\n");
    command = command
      .slice(0, command.indexOf("\ncreated=$(kubectl create"))
      .replace(/^trap .*$/gm, "")
      .replace("owner=<the login of the person who answers for the run>", `owner='${owner}'`)
      .replace(/^project=<.*>$/m, `project='${project}'`)
      .replaceAll("<issue key lowercased>", "acme-1")
      .replace(
        "<the pod label the deployment's declaration names for a workload that asks to be reachable>",
        "example.test/reachable: 'true'"
      )
      .replace(
        "<the compute-class selector the deployment's declaration names>",
        "cloud.google.com/compute-class: build"
      );
    command += '\ncp "$dir/job.yaml" "$MANIFEST"\nrm -rf -- "$dir"\n';
  } else if (recipe === "versions Pod") {
    command = between(
      read("packages/envoy/infra/README.md"),
      "\nIMG=<envoyImage> RUN=versions",
      "\n```\n"
    );
    command = `IMG=example.invalid/image RUN=versions${command}`
      .replace("OWNER=<login>", `OWNER='${owner}'`)
      .replace("PROJECT=<key>", `PROJECT='${project}'`)
      .replaceAll("<namespace>", "example")
      .replaceAll("<hostname>", "example");
  } else {
    input = read(
      recipe.startsWith("r")
        ? `packages/envoy/internal/dispatch/legion/legionbench/${recipe}.yaml`
        : "scripts/e2e/admission-pass-load.yaml"
    );
    const python = between(input, "#   python3 -c '\n", "#   ' < ")
      .split("\n")
      .map((line) => line.replace(/^# {3}/, ""))
      .join("\n");
    command = `python3 -c '${python}' > "$MANIFEST"`;
  }
  const script = join(dir, "render.sh");
  writeFileSync(script, command);
  const env: Record<string, string> = {
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    HOME: dir,
    TMPDIR: dir,
    MANIFEST: manifest,
    CALLS: calls,
    LEGION_PROJECT: "globex",
    OWNER: owner,
    PROJECT: project,
  };
  for (const name of [
    "RUN",
    "MODE",
    "BASE",
    "HEAD",
    "BENCH",
    "MAIN",
    "AFTER",
    "READ_TIMEOUT",
    "HEAD_FACTS",
    "DURATION",
    "PROFILE",
    "BUNDLE_GENERATION",
    "BUNDLE_SHA256",
    "PATCH_GENERATION",
    "PATCH_SHA256",
    "TURN_PATCH_ARMS",
    "RANK_PATCH_ARMS",
    "DELAY_MS",
    "LIVE_ISSUES_SLEEP",
    "PASS_READ_SLEEP",
    "SCALE",
    "ARMS",
    "WINDOW",
    "BASE_REPORTS",
    "OMP_SESSION",
    "OMP_SESSION_TITLE",
    "LABEL_DOMAIN",
    "BUCKET",
  ])
    env[name] = "example";
  const result = Bun.spawnSync([bash, script], {
    cwd: dir,
    env,
    stdin: Buffer.from(input),
    stdout: "pipe",
    stderr: "pipe",
  });
  const text = existsSync(manifest) ? readFileSync(manifest, "utf8") : "";
  const object = text
    ? (Bun.YAML.parse(text) as {
        metadata: { labels: Record<string, string> };
        spec: { template?: { metadata: { labels: Record<string, string> } } };
      })
    : undefined;
  return {
    status: result.exitCode,
    error: result.stderr.toString(),
    object,
    calls: readFileSync(calls, "utf8"),
  };
}

for (const recipe of ["Postgres Job", "versions Pod", "admission load Job", "r7", "r8"]) {
  host.test(`${recipe} takes the filled project before LEGION_PROJECT`, () => {
    const { status, error, object } = render(recipe, "alice", "acme");
    expect({ status, error }).toEqual({ status: 0, error: "" });
    expect(object?.metadata.labels).toMatchObject({ owner: "alice", project: "acme" });
    if (recipe !== "versions Pod")
      expect(object?.spec.template?.metadata.labels).toMatchObject({
        owner: "alice",
        project: "acme",
      });
  });
  host.test(`${recipe} uses LEGION_PROJECT only when the filled project is empty`, () => {
    const { status, error, object } = render(recipe, "alice", "");
    expect({ status, error }).toEqual({ status: 0, error: "" });
    expect(object?.metadata.labels).toMatchObject({ owner: "alice", project: "globex" });
  });
  host.test(`${recipe} refuses an invalid owner before rendering or creating`, () => {
    const { status, error, object, calls } = render(recipe, "alice-", "acme");
    expect(status).not.toBe(0);
    expect(error).toMatch(/owner.*breaks the rule of a label value/i);
    expect({ object, calls }).toEqual({ object: undefined, calls: "" });
  });
}
