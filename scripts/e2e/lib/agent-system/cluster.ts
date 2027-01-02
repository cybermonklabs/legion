import { createPublicKey, generateKeyPairSync } from "node:crypto";
import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { Api, type Kube } from "./api";
import { Node, provisioner } from "./node";
import { freePort, type Processes, run, tell, until } from "./processes";
import { keep, random } from "./services";

export type Cluster = {
  api: Api;
  node: Node;
  kubeconfig: string;
  issuer: string;
  ca: string;
  /** The variables under which kubectl reaches this cluster and enters its pods. */
  env: Record<string, string>;
};
export type ClusterSettings = {
  processes: Processes;
  built: string;
  directory: string;
  over: Record<string, string>;
  podEnv: Record<string, string>;
  hosts: string[];
};

/** agent-staging.ts refuses each context of a copy whose name does not begin with kind-. */
export const contextName = "kind-agent-system";
const sandboxController = "/opt/agent-sandbox/agent-sandbox-controller";

/** Starts a Kubernetes control plane and the one node that runs its pods. */
export async function startCluster(settings: ClusterSettings): Promise<Cluster> {
  const { processes, built, directory } = settings;
  const own = join(directory, "cluster");
  mkdirSync(own, { recursive: true, mode: 0o700 });
  const [etcd, peers, port, logs, managerPort, schedulerPort] = await Promise.all(
    Array.from({ length: 6 }, () => freePort())
  );
  const { privateKey } = generateKeyPairSync("rsa", { modulusLength: 2048 });
  const key = keep(
    join(own, "sa.key"),
    privateKey.export({ type: "pkcs1", format: "pem" }) as string
  );
  const publicKey = createPublicKey(privateKey).export({ type: "spki", format: "pem" }) as string;
  const pub = keep(join(own, "sa.pub"), publicKey);
  const token = random();
  const tokens = keep(join(own, "tokens.csv"), `${token},admin,admin,"system:masters"\n`);
  const server = `https://127.0.0.1:${port}`;
  const program = (name: string) => join(built, "bin", name);
  await processes.start("etcd", {
    argv: [
      program("etcd"),
      `--data-dir=${join(own, "etcd")}`,
      `--listen-client-urls=http://127.0.0.1:${etcd}`,
      `--advertise-client-urls=http://127.0.0.1:${etcd}`,
      `--listen-peer-urls=http://127.0.0.1:${peers}`,
      `--initial-advertise-peer-urls=http://127.0.0.1:${peers}`,
      `--initial-cluster=default=http://127.0.0.1:${peers}`,
      "--unsafe-no-fsync",
      "--quota-backend-bytes=268435456",
    ],
  });
  await processes.start("kube-apiserver", {
    argv: [
      program("kube-apiserver"),
      `--etcd-servers=http://127.0.0.1:${etcd}`,
      "--bind-address=127.0.0.1",
      `--secure-port=${port}`,
      `--cert-dir=${join(own, "certificates")}`,
      "--service-cluster-ip-range=10.0.0.0/16",
      `--service-account-issuer=${server}`,
      `--service-account-jwks-uri=${server}/openid/v1/jwks`,
      `--service-account-key-file=${pub}`,
      `--service-account-signing-key-file=${key}`,
      "--service-account-extend-token-expiration=false",
      `--token-auth-file=${tokens}`,
      "--authorization-mode=RBAC",
      "--allow-privileged=true",
      "--kubelet-preferred-address-types=InternalIP",
    ],
    healthy: async () => {
      const ca = readFileSync(join(own, "certificates/apiserver.crt"), "utf8");
      return new Api(server, token, ca).get("/readyz");
    },
  });
  const ca = join(own, "certificates/apiserver.crt");
  const api = new Api(server, token, readFileSync(ca, "utf8"));
  const entry = { name: contextName };
  const kubeconfig = keep(
    join(own, "kubeconfig"),
    JSON.stringify({
      apiVersion: "v1",
      kind: "Config",
      clusters: [{ ...entry, cluster: { server, "certificate-authority": ca } }],
      users: [{ ...entry, user: { token } }],
      contexts: [{ ...entry, context: { cluster: entry.name, user: entry.name } }],
      "current-context": entry.name,
    })
  );
  const kept = { ...process.env, KUBECONFIG: kubeconfig } as Record<string, string>;
  await Promise.all([
    processes.start("kube-controller-manager", {
      argv: [
        program("kube-controller-manager"),
        `--kubeconfig=${kubeconfig}`,
        `--service-account-private-key-file=${key}`,
        `--root-ca-file=${ca}`,
        "--controllers=*,-node-lifecycle-controller",
        "--leader-elect=false",
        "--bind-address=127.0.0.1",
        `--secure-port=${managerPort}`,
        `--cert-dir=${join(own, "manager")}`,
      ],
    }),
    processes.start("kube-scheduler", {
      argv: [
        program("kube-scheduler"),
        `--kubeconfig=${kubeconfig}`,
        "--leader-elect=false",
        "--bind-address=127.0.0.1",
        `--secure-port=${schedulerPort}`,
        `--cert-dir=${join(own, "scheduler")}`,
      ],
    }),
  ]);
  const [cert, certKey] = [join(own, "node.crt"), join(own, "node.key")];
  const subject = ["-subj", "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1"];
  await run(
    ["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1"].concat(
      ["-nodes", "-days", "30", "-keyout", certKey, "-out", cert],
      subject
    )
  );
  const node = new Node({
    api,
    directory: join(directory, "node"),
    logs: { port: logs, cert, key: certKey },
    over: { ...settings.over, [sandboxController]: program("agent-sandbox-controller") },
    env: settings.podEnv,
    hosts: settings.hosts,
    entrypoints: [[/agent-sandbox-controller/, [sandboxController]]],
  });
  await node.start();
  await apply(kubeconfig, program("kubectl"), [
    {
      apiVersion: "node.k8s.io/v1",
      kind: "RuntimeClass",
      metadata: { name: "gvisor" },
      handler: "gvisor",
    },
    {
      apiVersion: "storage.k8s.io/v1",
      kind: "StorageClass",
      metadata: {
        name: "standard",
        annotations: { "storageclass.kubernetes.io/is-default-class": "true" },
      },
      provisioner,
      volumeBindingMode: "Immediate",
      reclaimPolicy: "Delete",
      allowVolumeExpansion: true,
    },
    {
      apiVersion: "rbac.authorization.k8s.io/v1",
      kind: "ClusterRoleBinding",
      metadata: { name: "agent-system:issuer" },
      roleRef: {
        apiGroup: "rbac.authorization.k8s.io",
        kind: "ClusterRole",
        name: "system:service-account-issuer-discovery",
      },
      subjects: [
        { apiGroup: "rbac.authorization.k8s.io", kind: "Group", name: "system:unauthenticated" },
      ],
    },
  ]);
  const files = ["apply", "--server-side", "--filename", join(built, "sandbox.yaml")];
  await run([program("kubectl"), ...files], { env: kept });
  await until("the Sandbox controller", 120, async () => {
    const path =
      "/apis/apps/v1/namespaces/agent-sandbox-system/deployments/agent-sandbox-controller";
    return ((await api.get(path)).status?.availableReplicas ?? 0) > 0;
  });
  tell(`the cluster serves ${server}`);
  return {
    api,
    node,
    kubeconfig,
    issuer: server,
    ca,
    env: {
      KUBECONFIG: kubeconfig,
      AGENT_SYSTEM_KUBECTL: program("kubectl"),
      AGENT_SYSTEM_NODE: join(directory, "node"),
    },
  };
}

export async function apply(
  kubeconfig: string,
  kubectl: string,
  objects: Kube[],
  manager?: string
) {
  const list = { apiVersion: "v1", kind: "List", items: objects };
  const words = ["apply", "--server-side", "--filename", "-"];
  const child = Bun.spawn(
    [kubectl, ...words, ...(manager ? ["--field-manager", manager, "--force-conflicts"] : [])],
    {
      env: { ...process.env, KUBECONFIG: kubeconfig },
      stdin: new Blob([JSON.stringify(list)]),
      stdout: "pipe",
      stderr: "pipe",
    }
  );
  const wrong = await new Response(child.stderr).text();
  if ((await child.exited) !== 0) throw new Error(`kubectl apply: ${wrong}`);
}
