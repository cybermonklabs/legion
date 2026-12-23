#!/usr/bin/env python3
"""Render the proof's isolated Kubernetes resources. No credentials or cluster access."""
import argparse
import json
import re


MARKER = "theorem.dev/listener-fence-fixture"
KUBE_TOKEN_DIR = "/var/run/secrets/kubernetes.io/serviceaccount"


def obj(kind, name, ns="", *, api="v1", labels=None, **body):
    meta = {"name": name}
    if ns:
        meta["namespace"] = ns
    if labels:
        meta["labels"] = labels
    return {"apiVersion": api, "kind": kind, "metadata": meta, **body}


def account(name, ns):
    return obj("ServiceAccount", name, ns, automountServiceAccountToken=False)


def rbac(ns, name, rules):
    group = "rbac.authorization.k8s.io"
    return [obj("Role", name, ns, api=group + "/v1", rules=rules),
            obj("RoleBinding", name, ns, api=group + "/v1",
                roleRef={"apiGroup": group, "kind": "Role", "name": name},
                subjects=[{"kind": "ServiceAccount", "name": name, "namespace": ns}])]


def token(path, audience=None):
    value = {"path": path, "expirationSeconds": 3600}
    if audience:
        value["audience"] = audience
    return {"serviceAccountToken": value}


def projected(name, *sources):
    return {"name": name, "projected": {"sources": list(sources)}}


def configmap(volume, name):
    return {"name": volume, "configMap": {"name": name}}


def mount(name, path, writable=False):
    return {"name": name, "mountPath": path, "readOnly": not writable}


def environment(values):
    return [{"name": k, "value": str(v)} for k, v in values.items()]


def service(ns, name, labels, port):
    return obj("Service", name, ns, spec={"selector": labels, "ports": [{"port": port}]})


def pod(ns, name, label, image, container_name, command, port, *, env=None, mounts=(), volumes=(), sa=None, pull="Never"):
    labels = {MARKER: "true", "app": label}
    container = {"name": container_name, "image": image, "imagePullPolicy": pull,
                 "volumeMounts": list(mounts)}
    if command:
        container["command"] = command
    if env:
        container["env"] = environment(env)
    if port:
        container["ports"] = [{"containerPort": port}]
    spec = {"automountServiceAccountToken": False, "restartPolicy": "Never",
            "containers": [container], "volumes": list(volumes)}
    if sa:
        spec["serviceAccountName"] = sa
    result = [obj("Pod", name, ns, labels=labels, spec=spec)]
    if port:
        result.append(service(ns, name, labels, port))
    return result


def publisher(ns, image, transport, role, origin):
    name = "fence-proof-" + role
    broker = "https://fence-proof-" + ("proxy" if role == "target" else "broker")
    dispatch = "https://fence-proof-dispatch"
    privacy = "/fixture-auth/dispatch"
    broker_token = "/fixture-auth/broker"
    values = {
        "PORT": 8080, "ENVOY_LISTEN_HOST": "127.0.0.1" if transport == "socket" else "0.0.0.0",
        "ENVOY_MACHINE_ID": name,
        "NATS_URLS": "nats://fence-proof-hub:4222", "ENVOY_ALLOW_REMOTE_NATS": 1,
        "ENVOY_NATS_REPLICAS": 1, "NATS_SERVICE_TOKEN_FILE": "/fixture-auth/nats",
        "ENVOY_DELIVERY_PRIVACY_URL": dispatch, "ENVOY_DELIVERY_PRIVACY_ACCOUNT_TOKEN_FILE": privacy,
        "SSL_CERT_FILE": "/fixture-trust/ca.pem",
    }
    if transport == "nats":
        values.update(ENVOY_AGENT_SECRETS_URL=broker, ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=broker_token,
                      ENVOY_PUBLIC_URL=origin)
    else:
        values.update(ENVOY_EDGE_DISPATCH_URL=dispatch, ENVOY_DELIVERY_BROKER_URL=broker,
                      ENVOY_DELIVERY_BROKER_ACCOUNT_TOKEN_FILE=broker_token)
    labels = {MARKER: "true", "app": name}
    container = {"name": "listener", "image": image, "imagePullPolicy": "Never",
                 "command": ["/fixture/listener"], "env": environment(values),
                 "ports": [{"containerPort": 8080}],
                 "readinessProbe": {"httpGet": {"path": "/healthz", "port": 8080}, "periodSeconds": 2},
                 "lifecycle": {"preStop": {"exec": {"command": ["/bin/sh", "-c", "sleep 8"]}}},
                 "volumeMounts": [mount("identity", "/fixture-auth"), mount("trust", "/fixture-trust")],
                 "securityContext": {"allowPrivilegeEscalation": False, "capabilities": {"drop": ["ALL"]}}}
    if transport == "socket":
        container["readinessProbe"] = {
            "exec": {"command": ["wget", "-q", "-O", "/dev/null", "http://127.0.0.1:8080/healthz"]},
            "periodSeconds": 2,
        }
    spec = {"serviceAccountName": "listener-" + role, "automountServiceAccountToken": False,
            "terminationGracePeriodSeconds": 40, "containers": [container],
            "volumes": [projected("identity", token("broker", "agent-secrets"), token("nats", "envoy-nats"),
                                  token("dispatch", "dispatch")), configmap("trust", "fence-proof-trust")]}
    return [obj("Deployment", name, ns, api="apps/v1", spec={"replicas": 1, "selector": {"matchLabels": labels},
                "template": {"metadata": {"labels": labels}, "spec": spec}}), service(ns, name, labels, 8080)]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("part", choices=("identity", "data", "publishers"))
    parser.add_argument("namespace")
    parser.add_argument("tree")
    parser.add_argument("transport", choices=("nats", "socket"))
    args = parser.parse_args()
    ns, tree = args.namespace, args.tree
    if not re.fullmatch(r"fence-proof-[a-z0-9]{1,32}", ns) or not re.fullmatch(r"[0-9a-f]{40}", tree):
        parser.error("expected a fresh fence-proof namespace and exact Git tree")
    image = "listener-fence-fixture:" + tree
    if args.part == "identity":
        result = [obj("Namespace", ns, labels={MARKER: "true"})]
        result += [account(sa, ns) for sa in ("fixture-broker", "listener-fencer", "listener-target", "listener-survivor")]
        result += rbac(ns, "fixture-broker", [
            {"apiGroups": [""], "resources": ["pods"], "verbs": ["get"]},
            {"apiGroups": ["apps"], "resources": ["replicasets", "deployments"], "verbs": ["get"]}])
        result += rbac(ns, "listener-fencer", [{"apiGroups": [""], "resources": ["pods"], "verbs": ["get", "watch", "delete"]}])
    elif args.part == "data":
        result = pod(ns, "fence-proof-hub", "fence-proof-hub", image, "nats", ["/fixture/nats-server", "-c", "/etc/fixture/nats.conf"], 4222,
                     mounts=[mount("config", "/etc/fixture"), mount("data", "/var/nats", True)],
                     volumes=[configmap("config", "fence-proof-nats"), {"name": "data", "emptyDir": {}}])
        result[0]["spec"]["containers"][0]["readinessProbe"] = {
            "tcpSocket": {"port": 4222}, "periodSeconds": 1,
        }
    else:
        result = pod(ns, "fence-proof-fencer", "fence-proof-fencer", image, "fencer", ["/bin/sh", "-c", "exec sleep 3600"], 0,
                     sa="listener-fencer", env={"SSL_CERT_FILE": "/fixture-trust/ca.pem"},
                     mounts=[mount("api", KUBE_TOKEN_DIR), mount("broker", "/fixture-auth"), mount("trust", "/fixture-trust")],
                     volumes=[projected("api", token("token"), {"configMap": {"name": "kube-root-ca.crt", "items": [
                         {"key": "ca.crt", "path": "ca.crt"}]}}), projected("broker", token("broker", "agent-secrets")),
                         configmap("trust", "fence-proof-trust")])
        result += publisher(ns, image, args.transport, "target", "http://127.0.0.1:18081")
        result += publisher(ns, image, args.transport, "survivor", "http://127.0.0.1:18082")
    print(json.dumps({"apiVersion": "v1", "kind": "List", "items": result}))


if __name__ == "__main__":
    main()
