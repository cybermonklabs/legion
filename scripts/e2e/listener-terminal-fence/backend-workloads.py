#!/usr/bin/env python3
"""Run the real backend binaries and their disposable PostgreSQL on one Pod network."""
import json
import sys

from workloads import KUBE_TOKEN_DIR, MARKER, account, configmap, environment, mount, obj, pod, projected, token

def secret(name, resource):
    return {"name": name, "secret": {"secretName": resource}}


def container(image, name, command, mounts, env=None, env_from=None):
    result = {"name": name, "image": image, "imagePullPolicy": "Never", "command": command,
              "volumeMounts": mounts, "env": environment(env or {})}
    if env_from:
        result["envFrom"] = [{"configMapRef": {"name": env_from}}]
    return result


def service(ns, name, labels, port, target):
    return obj("Service", name, ns, spec={"selector": labels, "ports": [{"port": port, "targetPort": target}]})


def backends(ns, image, postgres_image):
    labels = {MARKER: "true", "app": "fence-proof-services"}
    trust = mount("trust", "/fixture-trust")
    broker = container(image, "cipherd", ["/bin/sh", "-ec", '''
        BROKER_DATABASE_URL="postgres://postgres:$(cat /fixture-db/password)@127.0.0.1:5432/proof_broker?sslmode=disable"
        export BROKER_DATABASE_URL
        exec /fixture/cipherd
    '''], [trust, mount("api", KUBE_TOKEN_DIR), mount("dispatch-token", "/fixture-auth"),
           mount("nats-seeds", "/fixture-nats"), mount("password", "/fixture-db"), mount("broker-store", "/fixture-secrets")],
       env_from="fence-proof-broker-env")
    dispatch = container(image, "dispatch", ["/bin/sh", "-ec", '''
        DATABASE_URL="postgres://postgres:$(cat /fixture-db/password)@127.0.0.1:5432/proof_dispatch?sslmode=disable"
        export DATABASE_URL
        exec /fixture/dispatch
    '''], [trust, mount("password", "/fixture-db"), mount("dispatch-data", "/fixture-data", True)],
       env_from="fence-proof-dispatch-env")
    postgres = {"name": "postgres", "image": postgres_image, "imagePullPolicy": "Never",
                "env": environment({"POSTGRES_PASSWORD_FILE": "/fixture-db/password", "PGDATA": "/var/lib/postgresql/fixture/pgdata"}),
                "volumeMounts": [mount("password", "/fixture-db"), mount("postgres-data", "/var/lib/postgresql/fixture", True),
                                 mount("init", "/docker-entrypoint-initdb.d")]}
    frontends = [container(image, "tls-" + name, ["/fixture/listenerfence-fixture", "front", name], [mount(name + "-tls", "/fixture-tls")])
                 for name in ("broker", "dispatch")]
    volumes = [configmap("trust", "fence-proof-trust"), configmap("broker-store", "fence-proof-broker-store"),
               configmap("init", "fence-proof-postgres-init"), secret("password", "fence-proof-postgres"),
               secret("nats-seeds", "fence-proof-nats-seeds"), secret("broker-tls", "fence-proof-broker-tls"),
               secret("dispatch-tls", "fence-proof-dispatch-tls"), {"name": "postgres-data", "emptyDir": {}},
               {"name": "dispatch-data", "emptyDir": {}},
               projected("api", token("token"), {"configMap": {"name": "kube-root-ca.crt", "items": [{"key": "ca.crt", "path": "ca.crt"}]}}),
               projected("dispatch-token", token("dispatch", "dispatch"))]
    return [obj("Pod", "fence-proof-services", ns, labels=labels, spec={
        "serviceAccountName": "fixture-broker", "automountServiceAccountToken": False,
        "containers": [postgres, broker, dispatch, *frontends], "volumes": volumes}),
        service(ns, "fence-proof-broker", labels, 443, 4341),
        service(ns, "fence-proof-dispatch", labels, 443, 4342)]


def fault(ns, image):
    items = pod(ns, "fence-proof-proxy", "fence-proof-proxy", image, "proxy",
                ["python3", "/fixture/broker_fault_proxy.py", "--upstream", "https://fence-proof-broker",
                 "--bind", "0.0.0.0", "--port", "4340", "--cert", "/fixture-tls/tls.crt", "--key", "/fixture-tls/tls.key"], 0,
                env={"SSL_CERT_FILE": "/fixture-trust/ca.pem"},
                mounts=[mount("trust", "/fixture-trust"), mount("tls", "/fixture-tls")],
                volumes=[configmap("trust", "fence-proof-trust"), secret("tls", "fence-proof-proxy-tls")])
    items[0]["spec"]["containers"][0]["env"].append({"name": "FENCE_FIXTURE_CONTROL_TOKEN", "valueFrom": {"secretKeyRef": {"name": "fence-proof-proxy-control", "key": "token"}}})
    items.append(service(ns, "fence-proof-proxy", items[0]["metadata"]["labels"], 443, 4340))
    return items


def actors(ns, image):
    items = []
    for name, sources in {
        "registrar": [token("broker", "agent-secrets")],
        "approver": [token("broker", "agent-secrets")],
        "actor-p": [token("enrol", "agent-secrets"), token("exchange", "fixture-exchange")],
        "actor-q": [token("enrol", "agent-secrets"), token("exchange", "fixture-exchange")],
    }.items():
        items.append(account(name, ns))
        items += pod(ns, "fence-proof-" + name, "fence-proof-" + name, image, "identity",
                     ["/bin/sh", "-c", "exec sleep 3600"], 0, mounts=[mount("identity", "/fixture-auth")],
                     volumes=[projected("identity", *sources)], sa=name)
    return items


if __name__ == "__main__":
    part, namespace, tree = sys.argv[1:]
    base = "listener-fence-fixture:" + tree
    render, image = {"backends": (backends, base), "fault": (fault, "listener-fence-proxy:" + tree), "actors": (actors, base)}[part]
    inputs = (namespace, image, "listener-fence-postgres:" + tree) if part == "backends" else (namespace, image)
    print(json.dumps({"apiVersion": "v1", "kind": "List", "items": render(*inputs)}))
