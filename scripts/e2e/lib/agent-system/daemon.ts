import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Broker } from "../agent-broker";
import type { Kube } from "./api";
import { apply, type Cluster } from "./cluster";
import {
  checkDaemonConfig,
  type DaemonConfig,
  type DaemonFiles,
  daemonAnswers,
  daemonPort,
} from "./harness";
import { type Model, modelSettings, tokenOf } from "./models";
import { tell, until } from "./processes";
import { keep, random, type Services } from "./services";

export const namespace = "legion";
export const daemonName = "legion-daemon";
const configName = "legion-config";
const harnessName = "legion-harness";
const phaseRoles = ["planner", "implementer", "tester", "reviewer", "merger"];
const fieldManager = "agent-system";

export type DaemonSettings = {
  cluster: Cluster;
  kubectl: string;
  services: Services;
  broker: Broker;
  directory: string;
  project: string;
  /** The program of each role of an issue but the architect, as worker_backends names it. */
  backend: string;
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
  github: { config: Kube; secret: Record<string, string>; trust: string };
  harness?: { config: DaemonConfig; files: DaemonFiles };
  signal?: AbortSignal;
};
export type ConfigSettings = Pick<
  DaemonSettings,
  "project" | "addresses" | "backend" | "image" | "settings" | "model"
> & {
  broker: Pick<DaemonSettings["broker"], "url" | "daemonConfig">;
  github: Pick<DaemonSettings["github"], "config">;
  harness?: Pick<NonNullable<DaemonSettings["harness"]>, "config">;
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

export function configOf(own: ConfigSettings, model: ModelSettings): Kube {
  const { project, addresses, broker } = own;
  const base = {
    project,
    state_dir: "/legion/state",
    bind: addresses.daemonOwn,
    advertise_host: addresses.host,
    daemon_url: addresses.daemon,
    operator_token_file: "/etc/legion/operator-token",
    dispatch_url: addresses.dispatch,
    envoy_url: addresses.envoy,
    nats_urls: [addresses.nats],
    worker_boot_timeout_seconds: 300,
    projects: { [project]: {} },
    gates: { design: [] },
    acp_roles: phaseRoles,
    worker_backends: Object.fromEntries(phaseRoles.map((role) => [role, own.backend])),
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
  const secrets = structuredClone(broker.daemonConfig);
  secrets.runtime.kubernetes.agent_secrets.token_file = "/var/run/legion-broker/login";
  if (!own.harness)
    return checkBroker(
      [secrets, model.config, own.github.config, own.settings].reduce(laidOver, base),
      secrets
    );
  const { runtime, ...keys } = own.harness.config;
  const config = [secrets, model.config, own.github.config, keys, own.settings].reduce(
    laidOver,
    base
  );
  const pod = config.runtime?.kubernetes?.pod;
  if (!pod || typeof pod !== "object" || Array.isArray(pod))
    throw new Error("runtime.kubernetes.pod must be a mapping to hold the harness's CA volume");
  for (const [key, identity] of [
    ["volumes", "name"],
    ["volume_mounts", "mount_path"],
  ] as const) {
    if (pod[key] != null && !Array.isArray(pod[key]))
      throw new Error(`runtime.kubernetes.pod.${key} must be a list`);
    const entries = [...(pod[key] ?? [])];
    for (const entry of runtime.kubernetes.pod[key]) {
      const name = (entry as Record<string, string>)[identity];
      if (entries.some((each: Kube) => each?.[identity] === name))
        throw new Error(
          `runtime.kubernetes.pod.${key} has duplicate ${identity} ${JSON.stringify(name)}`
        );
      entries.push(entry);
    }
    pod[key] = entries;
  }
  checkDaemonConfig(config, own.harness.config);
  return checkBroker(config, secrets);
}

/** The keys of runtime.kubernetes.agent_secrets that the copy's broker and the daemon's Deployment
 * are made for: the daemon's login token is projected at token_file for audience, and its exchange
 * token for exchange_audience, and the broker takes those alone. */
const brokerKeys = ["url", "token_file", "audience", "exchange_audience"] as const;

export function checkBroker(config: Kube, generated: Kube): Kube {
  const have = config?.runtime?.kubernetes?.agent_secrets;
  const want = generated.runtime.kubernetes.agent_secrets;
  for (const key of brokerKeys)
    if (have?.[key] !== want[key])
      throw new Error(
        `legion.yaml sets runtime.kubernetes.agent_secrets.${key} to ${JSON.stringify(have?.[key])}, but the copy's broker and the daemon's Deployment use ${JSON.stringify(want[key])}: the case settings may not change it`
      );
  return config;
}

export const daemonConfig = (own: ConfigSettings): Kube =>
  configOf(own, modelSettings(own.model, modelsName, modelKeyName));

/** Runs the daemon as a Deployment, as a cluster does. */
export async function startDaemon(own: DaemonSettings) {
  const { cluster, kubectl, services, broker } = own;
  const operatorToken = random();
  const model = modelSettings(own.model, modelsName, modelKeyName);
  const settings = configOf(own, model);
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
    ...(own.harness
      ? [
          {
            apiVersion: "v1",
            kind: "Secret",
            metadata: { name: harnessName, namespace },
            stringData: own.harness.files,
          },
        ]
      : []),
  ];
  await apply(cluster.kubeconfig, kubectl, objects, fieldManager);
  const writeModelKey = async () => {
    const stringData = { token: await tokenOf(own.model) };
    if (own.signal?.aborted) return;
    const metadata = { name: modelKeyName, namespace };
    const key = { apiVersion: "v1", kind: "Secret", metadata, stringData };
    await apply(cluster.kubeconfig, kubectl, [key], fieldManager);
  };
  await writeModelKey();
  own.signal?.throwIfAborted();
  const config = `${Bun.YAML.stringify(settings, null, 2)}\n`;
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
                httpGet: {
                  host: own.addresses.daemonOwn,
                  path: "/healthz",
                  port: 13370,
                  scheme: settings.tls_cert_file ? "HTTPS" : "HTTP",
                },
                periodSeconds: 2,
              },
              volumeMounts: [
                { name: "config", mountPath: "/etc/legion-config" },
                { name: "secret", mountPath: "/etc/legion" },
                { name: "broker", mountPath: "/var/run/legion-broker" },
                { name: "state", mountPath: "/legion/state" },
                ...(own.harness ? [{ name: "harness", mountPath: "/etc/legion-harness" }] : []),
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
                  token("login", broker.audience),
                  token("exchange", broker.exchangeAudience),
                ],
              },
            },
            { name: "state", emptyDir: {} },
            ...(own.harness
              ? [{ name: "harness", secret: { secretName: harnessName, defaultMode: 0o400 } }]
              : []),
          ],
        },
      },
    },
  };
  await apply(cluster.kubeconfig, kubectl, [deployment], fieldManager);
  const at = `/apis/apps/v1/namespaces/${namespace}/deployments/${daemonName}`;
  const pods = `/api/v1/namespaces/${namespace}/pods?labelSelector=app%3D${daemonName}`;
  let ends = 0;
  await until("the daemon", 240, async () => {
    if (own.signal?.aborted) return true;
    const { items } = await cluster.api.get(pods);
    for (const { status } of items)
      for (const { restartCount } of status?.containerStatuses ?? [])
        ends = Math.max(ends, restartCount);
    if (ends >= 3) return true;
    if (((await cluster.api.get(at)).status?.availableReplicas ?? 0) === 0) return false;
    return (
      !own.harness ||
      daemonAnswers(`https://${own.addresses.daemonOwn}:${daemonPort}/healthz`, own.github.trust)
    );
  });
  own.signal?.throwIfAborted();
  if (ends >= 3)
    throw new Error(`the daemon ended ${ends} times, see ${join(own.directory, "node/logs")}`);
  tell("the daemon is ready");
  const tokens = join(own.directory, "tokens");
  mkdirSync(tokens, { recursive: true, mode: 0o700 });
  const timer = setInterval(
    () => writeModelKey().catch((error) => tell("the model's key:", error)),
    600_000
  );
  own.signal?.addEventListener("abort", () => clearInterval(timer), { once: true });
  return {
    operatorTokenFile: keep(join(tokens, "operator"), operatorToken),
    config: join(own.directory, "legion.yaml"),
  };
}
