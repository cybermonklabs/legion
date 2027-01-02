#!/usr/bin/env bun
import { parseArgs } from "node:util";

const usage = `agent-suspend-setting.ts: whether the daemon of each named project can suspend a pod

  agent-suspend-setting.ts --context CONTEXT --namespace NAMESPACE PROJECT...
  agent-suspend-setting.ts --self-test

Exits 0 when no daemon can, 1 when one can, and 2 when one cannot be read.`;

const configDir = "/etc/legion-config";
const suspends: Record<string, boolean> = { tmux: false, kubernetes: false, actors: true };

type Daemon = { name: string; config: unknown };
type Deployment = {
  metadata: { name: string };
  spec: {
    replicas?: number;
    template: {
      spec: {
        containers: { volumeMounts?: { name: string; mountPath: string }[] }[];
        volumes?: { name: string; configMap?: { name: string } }[];
      };
    };
  };
};

function configMapOf({ spec }: Deployment): string | undefined {
  const pod = spec.template.spec;
  const mounts = pod.containers.flatMap(({ volumeMounts }) => volumeMounts ?? []);
  const mount = mounts.find(({ mountPath }) => mountPath === configDir);
  return mount && pod.volumes?.find(({ name }) => name === mount.name)?.configMap?.name;
}

function runtimeOf(config: unknown): string {
  const { runtime } = config as { runtime?: unknown };
  const names = typeof runtime === "object" && runtime ? Object.keys(runtime) : [runtime ?? "tmux"];
  return names.join(" and ") || "none";
}

function read(projects: string[], daemons: Daemon[]): { lines: string[]; exit: number } {
  const able: string[] = [];
  const unread: string[] = [];
  const lines = projects.map((project) => {
    const own = daemons.filter(
      ({ config }) => (config as { project?: string }).project === project
    );
    const [daemon] = own;
    if (!daemon || own.length > 1) {
      unread.push(project);
      return `${project}: ${own.length} daemons, want 1`;
    }
    const runtime = runtimeOf(daemon.config);
    if (!Object.hasOwn(suspends, runtime)) {
      unread.push(project);
      return `${project}: ${daemon.name} has the unknown runtime ${runtime}`;
    }
    if (suspends[runtime]) able.push(project);
    const word = suspends[runtime] ? "can suspend a pod" : "cannot suspend a pod";
    return `${project}: ${daemon.name} has the runtime ${runtime}, which ${word}`;
  });
  if (unread.length > 0)
    return { lines: [...lines, `UNKNOWN nobody can read ${unread.join(", ")}`], exit: 2 };
  if (able.length > 0)
    return { lines: [...lines, `${able.join(", ")} can suspend a pod`], exit: 1 };
  return { lines: [...lines, "ok no daemon can suspend a pod"], exit: 0 };
}

async function daemonsIn(context: string, namespace: string): Promise<Daemon[]> {
  const get = async (...what: string[]) =>
    JSON.parse(
      await Bun.$`kubectl --context ${context} --namespace ${namespace} get ${what} --output json`.text()
    );
  const { items } = (await get("deployments")) as { items: Deployment[] };
  const running = items.flatMap((each) => {
    const map = each.spec.replicas === 0 ? undefined : configMapOf(each);
    return map ? [{ name: each.metadata.name, map }] : [];
  });
  return Promise.all(
    running.map(async ({ name, map }) => {
      const { data } = (await get("configmap", map)) as { data: Record<string, string> };
      return { name, config: Bun.YAML.parse(data["legion.yaml"] ?? "") ?? {} };
    })
  );
}

function selfTest() {
  const daemon = (project: string, runtime?: unknown) => ({
    name: `d-${project}`,
    config: { project, runtime },
  });
  const kubernetes = { kubernetes: { namespace: "n" } };
  const want = (what: string, daemons: Daemon[], exit: number, last: string) => {
    const got = read(["A", "B"], daemons);
    if (got.exit !== exit || got.lines.at(-1) !== last || got.lines.length !== 3)
      throw new Error(`${what}: ${JSON.stringify(got)}, want ${exit} ${last}`);
  };
  const a = daemon("A", kubernetes);
  want(
    "no daemon can",
    [a, daemon("B"), daemon("C", { actors: {} })],
    0,
    "ok no daemon can suspend a pod"
  );
  want("one daemon can", [a, daemon("B", { actors: {} })], 1, "B can suspend a pod");
  want("a daemon is missing", [a], 2, "UNKNOWN nobody can read B");
  want("a project has two", [a, a, daemon("B", "tmux")], 2, "UNKNOWN nobody can read A");
  want("a runtime is new", [a, daemon("B", { later: {} })], 2, "UNKNOWN nobody can read B");
  want("a runtime is empty", [a, daemon("B", {})], 2, "UNKNOWN nobody can read B");
  const mounted = {
    metadata: { name: "d" },
    spec: {
      template: {
        spec: {
          containers: [{}, { volumeMounts: [{ name: "v", mountPath: configDir }] }],
          volumes: [
            { name: "w", configMap: { name: "other" } },
            { name: "v", configMap: { name: "own" } },
          ],
        },
      },
    },
  };
  if (configMapOf(mounted) !== "own") throw new Error("the settings of a daemon are not found");
  console.log("ok self-test");
}

function refuse(): never {
  console.error(usage);
  process.exit(64);
}
function argumentsOf() {
  try {
    return parseArgs({
      args: process.argv.slice(2),
      allowPositionals: true,
      options: {
        context: { type: "string" },
        namespace: { type: "string" },
        "self-test": { type: "boolean" },
      },
    });
  } catch {
    return refuse();
  }
}
const { values, positionals } = argumentsOf();
if (values["self-test"]) selfTest();
else if (!values.context || !values.namespace || positionals.length === 0) {
  refuse();
} else {
  const { lines, exit } = await daemonsIn(values.context, values.namespace).then(
    (daemons) => read(positionals, daemons),
    (error) => ({
      lines: [`UNKNOWN nobody can read the cluster: ${error.stderr ?? error}`],
      exit: 2,
    })
  );
  console.log([`read at ${new Date().toISOString()}`, ...lines].join("\n"));
  process.exitCode = exit;
}
