import { expect } from "bun:test";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { hostGate, hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

const host = hostGate({ programs: ["bash", "python3", "jq", "setsid"] });
const bash = hostTool("bash") ?? "bash";
const root = join(import.meta.dir, "..", "..", "..");
const scratch = temporaryDirectories("job-recipe-labels");
const read = (path: string) => readFileSync(join(root, path), "utf8");

function between(text: string, start: string, end: string) {
  const body = text.split(start)[1];
  if (body === undefined) throw new Error(`recipe has no ${start}`);
  return body.split(end)[0];
}

interface Inputs {
  owner: string;
  project: string;
  legionProject?: string;
}

function render(recipe: string, { owner, project, legionProject }: Inputs) {
  const dir = scratch();
  const manifest = join(dir, "manifest");
  const calls = join(dir, "calls");
  const bin = join(dir, "bin");
  const source = join(dir, "source");
  mkdirSync(bin);
  mkdirSync(source);
  writeFileSync(calls, "");
  writeFileSync(
    join(bin, "kubectl"),
    `#!${bash}
echo "$*" >>"$CALLS"
case " $* " in
  *" get deployment "*) echo '{"metadata":{"namespace":"example"},"spec":{"template":{"spec":{"initContainers":[{"name":"cloud-sql-proxy"}],"containers":[{"name":"envoy-dispatch","env":[]}]}}}}' ;;
  *" --dry-run=server "*) ;;
  *" create "*)
    f=-; prev=; for a; do [ "$prev" = -f ] && f=$a; prev=$a; done
    if [ "$f" = - ]; then cat >"$MANIFEST"; else cp "$f" "$MANIFEST"; fi
    [ -z "$CREATE_REFUSED" ] || exit 1
    echo pod/versions-example ;;
  *" get pod "*) echo Succeeded ;;
esac
`,
    { mode: 0o755 }
  );
  const env: Record<string, string> = {
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    HOME: dir,
    TMPDIR: dir,
    MANIFEST: manifest,
    CALLS: calls,
    OWNER: owner,
    PROJECT: project,
  };
  if (legionProject !== undefined) env.LEGION_PROJECT = legionProject;
  let command: string;
  if (recipe === "Postgres Job") {
    // Refusing the captured create keeps the sequence from waiting for a pod that never comes.
    env.CREATE_REFUSED = "1";
    command = between(
      read("docs/kubernetes/running-a-workload-in-the-cluster-from-a-role.md"),
      "cat > \"$sequence\" <<'SEQUENCE'\n",
      "\nSEQUENCE\n"
    )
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
    const path = recipe.startsWith("r")
      ? `packages/envoy/internal/dispatch/legion/legionbench/${recipe}.yaml`
      : "scripts/e2e/admission-pass-load.yaml";
    const text = read(path);
    writeFileSync(join(source, path.split("/").at(-1) ?? ""), text);
    const lines = text.split("\n");
    const start = lines.indexOf("#   python3 -c '");
    if (start < 0) throw new Error(`${path} holds no python3 render`);
    let end = start;
    while (lines[end + 1]?.startsWith("#   ")) end++;
    command = `${lines
      .slice(start, end + 1)
      .map((line) =>
        line.replace(/^# {3}/, "").replace("<the manager's kubeconfig>", "example.kubeconfig")
      )
      .join("\n")}\n`;
    const names = /^names = \((.*)\)$/m.exec(command)?.[1];
    if (names === undefined) throw new Error(`${path} holds no names`);
    for (const name of names.matchAll(/"([A-Z][A-Z0-9_]*)"/g))
      if (name[1] !== "OWNER" && name[1] !== "PROJECT") env[name[1] ?? ""] = "example";
  }
  const script = join(dir, "recipe.sh");
  writeFileSync(script, command);
  const result = Bun.spawnSync([bash, script], {
    cwd: source,
    env,
    stdout: "pipe",
    stderr: "pipe",
  });
  const text = existsSync(manifest) ? readFileSync(manifest, "utf8") : "";
  return {
    status: result.exitCode,
    error: result.stderr.toString(),
    object: text
      ? (Bun.YAML.parse(text) as {
          metadata: { labels: Record<string, string> };
          spec: { template?: { metadata: { labels: Record<string, string> } } };
        })
      : undefined,
    creates: readFileSync(calls, "utf8")
      .split("\n")
      .filter((line) => /(^| )create( |$)/.test(line) && !line.includes("--dry-run")),
    calls: readFileSync(calls, "utf8"),
  };
}

const recipes = ["Postgres Job", "versions Pod", "admission load Job", "r7", "r8"];

// `names` is the input whose refusal the recipe must name.
const refusals: readonly (Inputs & { name: string; names: "owner" | "project" })[] = [
  { name: "a missing owner", owner: "", project: "acme", legionProject: "globex", names: "owner" },
  {
    name: "a missing project with LEGION_PROJECT unset",
    owner: "alice",
    project: "",
    names: "project",
  },
  {
    name: "an owner ending in -",
    owner: "alice-",
    project: "acme",
    legionProject: "globex",
    names: "owner",
  },
  {
    name: "a filled project ending in _",
    owner: "alice",
    project: "acme_",
    legionProject: "globex",
    names: "project",
  },
  {
    name: "a LEGION_PROJECT ending in - with no filled project",
    owner: "alice",
    project: "",
    legionProject: "acme-",
    names: "project",
  },
];

const renders: readonly (Inputs & { name: string; want: string })[] = [
  {
    name: "the filled project before LEGION_PROJECT",
    owner: "alice",
    project: "acme",
    legionProject: "globex",
    want: "acme",
  },
  {
    name: "LEGION_PROJECT when the filled project is empty",
    owner: "alice",
    project: "",
    legionProject: "globex",
    want: "globex",
  },
];

for (const recipe of recipes) {
  for (const row of renders) {
    host.test(`${recipe} creates one object with ${row.name}`, () => {
      const { status, error, object, creates } = render(recipe, row);
      // Postgres's create is the stand-in's refusal, so its sequence ends there with status 1.
      const postgres = recipe === "Postgres Job";
      expect({ status, error: postgres ? "" : error }).toEqual({
        status: postgres ? 1 : 0,
        error: "",
      });
      expect(creates).toHaveLength(1);
      const labels = { owner: row.owner, project: row.want };
      expect(object?.metadata.labels).toMatchObject(labels);
      if (recipe !== "versions Pod")
        expect(object?.spec.template?.metadata.labels).toMatchObject(labels);
    });
  }
  for (const row of refusals) {
    host.test(`${recipe} refuses ${row.name} before any kubectl call`, () => {
      const { status, error, object, calls } = render(recipe, row);
      expect(status).not.toBe(0);
      expect({ object, calls }).toEqual({ object: undefined, calls: "" });
      expect(error.toLowerCase()).toContain(row.names);
    });
  }
}
