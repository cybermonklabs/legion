import { join } from "node:path";
import type { Kube } from "./api";
import { apply, type Cluster } from "./cluster";
import { freePort, until } from "./processes";

const doorsName = "agent-staging";
const programs = "/opt/agent-system";

/** The program and its kubectl, at their places in the pass-through's pod. */
export const doorsOver = (built: string) => ({
  [`${programs}/agent-staging.ts`]: join(import.meta.dir, "../../agent-staging.ts"),
  [`${programs}/bin/kubectl`]: join(built, "bin/kubectl"),
});

type Behind = Record<"dispatch" | "envoy" | "model" | "daemon" | "stream" | "hub", string>;

/** Chooses the port of each door. Its Service has another port than the pod, so a pod comes through a
 * relay of its own, and the pass-through sees the address of that pod. */
export async function planDoors(namespace: string, behind: Behind) {
  const host = `${doorsName}.${namespace}.svc`;
  const doors = { ...behind };
  const entries: { name: string; url: string; port: number; targetPort: number }[] = [];
  for (const [name, text] of Object.entries(behind)) {
    const url = new URL(text);
    if (!["http:", "nats:"].includes(url.protocol) || !["", "/"].includes(url.pathname)) continue;
    const port = Number(url.port || 80);
    const behindIt = `http://${url.hostname}:${port}`;
    entries.push({ name, url: behindIt, port, targetPort: await freePort() });
    doors[name as keyof Behind] = `${url.protocol}//${host}:${port}`;
  }
  return { doors, host, namespace, entries };
}

/** Runs agent-staging.ts serve as staging does, in a pod of its own. */
export async function startDoors(
  { kubeconfig, api }: Cluster,
  kubectl: string,
  image: string,
  { namespace, entries }: Pick<Awaited<ReturnType<typeof planDoors>>, "namespace" | "entries">
) {
  const labels = { app: doorsName };
  const metadata = { name: doorsName, namespace, labels };
  const words = entries.map(
    ({ name, url, targetPort }) => `${name === "stream" ? "daemon" : name}=${targetPort}=${url}`
  );
  const objects: Kube[] = [
    { apiVersion: "v1", kind: "ServiceAccount", metadata },
    {
      apiVersion: "rbac.authorization.k8s.io/v1",
      kind: "Role",
      metadata,
      rules: [{ apiGroups: [""], resources: ["pods"], verbs: ["get", "list"] }],
    },
    {
      apiVersion: "rbac.authorization.k8s.io/v1",
      kind: "RoleBinding",
      metadata,
      roleRef: { apiGroup: "rbac.authorization.k8s.io", kind: "Role", name: doorsName },
      subjects: [{ kind: "ServiceAccount", name: doorsName, namespace }],
    },
    {
      apiVersion: "v1",
      kind: "Service",
      metadata,
      spec: {
        selector: labels,
        ports: entries.map(({ name, port, targetPort }) => ({ name, port, targetPort })),
      },
    },
    {
      apiVersion: "apps/v1",
      kind: "Deployment",
      metadata,
      spec: {
        replicas: 1,
        strategy: { type: "Recreate" },
        selector: { matchLabels: labels },
        template: {
          metadata: { labels },
          spec: {
            serviceAccountName: doorsName,
            containers: [
              {
                name: doorsName,
                image,
                command: [
                  "sh",
                  "-c",
                  `PATH=${programs}/bin:$PATH exec bun ${programs}/agent-staging.ts serve`,
                ],
                env: [
                  { name: "AGENT_STAGING_NAMESPACE", value: namespace },
                  { name: "AGENT_STAGING_DOORS", value: words.join(" ") },
                ],
                readinessProbe: { tcpSocket: { port: entries[0].targetPort }, periodSeconds: 2 },
              },
            ],
          },
        },
      },
    },
  ];
  await apply(kubeconfig, kubectl, objects, "agent-system");
  const at = `/apis/apps/v1/namespaces/${namespace}/deployments/${doorsName}`;
  await until(
    "the pass-through",
    120,
    async () => ((await api.get(at)).status?.availableReplicas ?? 0) > 0
  );
}
