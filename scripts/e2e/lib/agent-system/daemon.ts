import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { startBroker } from "../agent-broker";
import type { Kube } from "./api";
import { apply, type Cluster } from "./cluster";
import { machine, machineSettings } from "./machine";
import { type Model, modelSettings, tokenDirectory, tokenOf } from "./models";
import { tell, until } from "./processes";
import { keep, random, type Services } from "./services";

export const namespace = "legion";
export const daemonName = "legion-daemon";
const configName = "legion-config";
const phaseRoles = ["planner", "implementer", "tester", "reviewer", "merger"];
const fieldManager = "agent-system";

export type DaemonSettings = {
  cluster: Cluster;
  kubectl: string;
  services: Services;
  broker: Awaited<ReturnType<typeof startBroker>>;
  directory: string;
  project: string;
  /** The program of each role of an issue but the architect, as worker_backends names it. */
  backend: string;
  /** Where the agents run: each in a pod, or all in panes of tmux on the daemon's own machine. */
  runtime: "kubernetes" | "tmux";
  /** Directories of this machine that the daemon's own machine has too, with tmux. */
  shared: string[];
  /** legion.yaml's own settings of a case, laid over those of the copy. */
  settings: Kube;
  addresses: {
    dispatch: string;
    envoy: string;
    nats: string;
    daemon: string;
    host: string;
    /** This machine's own address: the daemon refuses a loopback one. */
    daemonOwn: string;
  };
  image: string;
  model: Model;
  github: { config: Kube; secret: Record<string, string> };
  /** What the sign-in of the NATS servers adds to legion.yaml, and for whom the daemon's own token is. */
  hub?: { config: Kube; audience: string };
};
type ModelSettings = ReturnType<typeof modelSettings>;
const modelsName = "legion-models";
const modelKeyName = "legion-model-key";

/** Lays one object over another: a mapping into a mapping, anything else in its place. */
export function laidOver(base: Kube, over: Kube): Kube {
  const mapping = (value: Kube) =>
    value !== null && typeof value === "object" && !Array.isArray(value);
  if (!mapping(base) || !mapping(over)) return over === undefined ? base : over;
  const keys = new Set([...Object.keys(base), ...Object.keys(over)]);
  return Object.fromEntries([...keys].map((key) => [key, laidOver(base[key], over[key])]));
}

export function configOf(own: DaemonSettings, model: ModelSettings): Kube {
  const { project, addresses, broker } = own;
  const base = {
    project,
    state_dir: "/legion/state",
    operator_token_file: "/etc/legion/operator-token",
    dispatch_url: addresses.dispatch,
    envoy_url: addresses.envoy,
    nats_urls: [addresses.nats],
    worker_boot_timeout_seconds: 300,
    projects: { [project]: {} },
    gates: { design: [] },
    acp_roles: phaseRoles,
    worker_backends: Object.fromEntries(phaseRoles.map((role) => [role, own.backend])),
  };
  if (own.runtime === "tmux") {
    const key = { model_key_command: model.config.model_key_command };
    const { LEGION_CODEX_BASE_URL, LEGION_CODEX_MODEL } = model.config.runtime.kubernetes.pod.env;
    const LEGION_CODEX_TOKEN_FILE = `${tokenDirectory}/token`;
    const { runtime, ...hub } = own.hub?.config ?? {};
    const paneEnv = {
      ...runtime?.kubernetes.pod.env,
      ...(own.backend === "codex" && {
        LEGION_CODEX_BASE_URL,
        LEGION_CODEX_MODEL,
        LEGION_CODEX_TOKEN_FILE,
      }),
    };
    const panes = Object.keys(paneEnv).length > 0 && { runtime: { tmux: { pane_env: paneEnv } } };
    return [machineSettings, hub, key, panes || {}, own.github.config, own.settings].reduce(
      laidOver,
      base
    );
  }
  const pods = {
    bind: addresses.daemonOwn,
    advertise_host: addresses.host,
    daemon_url: addresses.daemon,
    runtime: {
      kubernetes: {
        namespace,
        image: own.image,
        storage_class: "standard",
        session_store: "postgres",
        session_dsn_secret: "SESSION_DSN",
        resources: { issue: { cpu: "1", memory: "1Gi" } },
        pod: { env: { ENVOY_MACHINE_ID: "agent-system" } },
      },
    },
  };
  const secrets = structuredClone(broker.daemonConfig) as Kube;
  secrets.runtime.kubernetes.agent_secrets.token_file = "/var/run/legion-broker/login";
  const hub = own.hub?.config ?? {};
  return [pods, hub, secrets, model.config, own.github.config, own.settings].reduce(laidOver, base);
}

/** Runs the daemon as a Deployment, as a cluster does. */
export async function startDaemon(own: DaemonSettings) {
  const { cluster, kubectl, services, broker } = own;
  const operatorToken = random();
  const model = modelSettings(own.model, modelsName, modelKeyName);
  const labels = { app: daemonName };
  const token = (path: string, audience: string) => ({
    serviceAccountToken: { path, audience, expirationSeconds: 3600 },
  });
  const objects: Kube[] = [
    { apiVersion: "v1", kind: "Namespace", metadata: { name: namespace } },
    ...[daemonName, "legion-worker"].map((name) => ({
      apiVersion: "v1",
      kind: "ServiceAccount",
      metadata: { name, namespace },
    })),
    {
      apiVersion: "rbac.authorization.k8s.io/v1",
      kind: "ClusterRoleBinding",
      metadata: { name: daemonName },
      roleRef: {
        apiGroup: "rbac.authorization.k8s.io",
        kind: "ClusterRole",
        name: "cluster-admin",
      },
      subjects: [{ kind: "ServiceAccount", name: daemonName, namespace }],
    },
    {
      apiVersion: "v1",
      kind: "Secret",
      metadata: { name: "legion-daemon", namespace },
      stringData: {
        "operator-token": operatorToken,
        LEGION_POSTGRES_DSN: services.databases.legion,
        "dispatch-token": services.dispatchToken,
        "envoy-token": services.listenerToken,
        ...own.github.secret,
      },
    },
    {
      apiVersion: "v1",
      kind: "Secret",
      metadata: { name: `legion-${own.project.toLowerCase()}-providers`, namespace },
      stringData: { SESSION_DSN: services.databases.sessions },
    },
    {
      apiVersion: "v1",
      kind: "ConfigMap",
      metadata: { name: modelsName, namespace },
      data: model.data,
    },
  ];
  await apply(cluster.kubeconfig, kubectl, objects, fieldManager);
  const writeModelKey = async () => {
    const stringData = { token: await tokenOf(own.model) };
    const metadata = { name: modelKeyName, namespace };
    const key = { apiVersion: "v1", kind: "Secret", metadata, stringData };
    await apply(cluster.kubeconfig, kubectl, [key], fieldManager);
  };
  await writeModelKey();
  setInterval(() => writeModelKey().catch((error) => tell("the model's key:", error)), 600_000);
  const config = `${Bun.YAML.stringify(configOf(own, model), null, 2)}\n`;
  writeFileSync(join(own.directory, "legion.yaml"), config);
  const map = { apiVersion: "v1", kind: "ConfigMap", metadata: { name: configName, namespace } };
  await apply(
    cluster.kubeconfig,
    kubectl,
    [{ ...map, data: { "legion.yaml": config } }],
    fieldManager
  );
  const { AGENT_SECRETS_MACHINE_TOKEN_FILE: _, ...broking } = broker.daemonEnv;
  const env = {
    ...broking,
    AGENT_SECRETS_MACHINE_TOKEN_FILE: "/var/run/legion-broker/exchange",
    LEGION_OMP_PATH: "/opt/omp/bin/omp",
  };
  const fromSecret = (key: string) => ({
    name: key,
    valueFrom: { secretKeyRef: { name: "legion-daemon", key } },
  });
  const deployment = {
    apiVersion: "apps/v1",
    kind: "Deployment",
    metadata: { name: daemonName, namespace, labels },
    spec: {
      replicas: 1,
      strategy: { type: "Recreate" },
      selector: { matchLabels: labels },
      template: {
        metadata: { labels },
        spec: {
          serviceAccountName: daemonName,
          terminationGracePeriodSeconds: 30,
          containers: [
            {
              name: "daemon",
              image: own.image,
              args: ["start", "--config", "/etc/legion-config/legion.yaml"],
              env: [
                ...Object.entries(env).map(([name, value]) => ({ name, value })),
                fromSecret("LEGION_POSTGRES_DSN"),
              ],
              ports: [{ name: "http", containerPort: 13370 }],
              readinessProbe: {
                httpGet: { host: own.addresses.daemonOwn, path: "/healthz", port: 13370 },
                periodSeconds: 2,
              },
              volumeMounts: [
                { name: "config", mountPath: "/etc/legion-config" },
                { name: "secret", mountPath: "/etc/legion" },
                { name: "broker", mountPath: "/var/run/legion-broker" },
                { name: "state", mountPath: "/legion/state" },
              ],
            },
          ],
          volumes: [
            { name: "config", configMap: { name: configName } },
            { name: "secret", secret: { secretName: "legion-daemon", defaultMode: 0o400 } },
            {
              name: "broker",
              projected: {
                sources: [
                  token("login", "cipher"),
                  token("exchange", "legion-broker-exchange"),
                  ...(own.hub ? [token("hub", own.hub.audience)] : []),
                ],
              },
            },
            { name: "state", emptyDir: {} },
          ],
        },
      },
    },
  };
  if (own.runtime === "tmux")
    machine(deployment.spec.template.spec, model.config, own.shared, own.backend);
  await apply(cluster.kubeconfig, kubectl, [deployment], fieldManager);
  const at = `/apis/apps/v1/namespaces/${namespace}/deployments/${daemonName}`;
  const pods = `/api/v1/namespaces/${namespace}/pods?labelSelector=app%3D${daemonName}`;
  let ends = 0;
  await until("the daemon", 240, async () => {
    const { items } = await cluster.api.get(pods);
    for (const { status } of items)
      for (const { restartCount } of status?.containerStatuses ?? [])
        ends = Math.max(ends, restartCount);
    return ends >= 3 || ((await cluster.api.get(at)).status?.availableReplicas ?? 0) > 0;
  });
  if (ends >= 3)
    throw new Error(`the daemon ended ${ends} times, see ${join(own.directory, "node/logs")}`);
  tell("the daemon is ready");
  const tokens = join(own.directory, "tokens");
  mkdirSync(tokens, { recursive: true, mode: 0o700 });
  return {
    operatorTokenFile: keep(join(tokens, "operator"), operatorToken),
    config: join(own.directory, "legion.yaml"),
  };
}
