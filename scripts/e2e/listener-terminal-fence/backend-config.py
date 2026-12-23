#!/usr/bin/env python3
"""Render non-secret settings for the real broker and Dispatch in the local kind proof."""
import argparse
import json
import re
import urllib.parse


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("namespace")
    parser.add_argument("transport", choices=("nats", "socket"))
    parser.add_argument("discovery", help="the real Kubernetes service-account discovery JSON file")
    args = parser.parse_args()
    ns = args.namespace
    if not re.fullmatch(r"fence-proof-[a-z0-9]{1,32}", ns):
        parser.error("refuse identities outside the disposable fixture namespace")
    with open(args.discovery, encoding="utf-8") as source:
        discovery = json.load(source)
    issuer = discovery["issuer"]
    uri = urllib.parse.urlsplit(issuer)
    if (uri.scheme != "https" or uri.hostname not in ("kubernetes.default.svc", "kubernetes.default.svc.cluster.local")
            or uri.username or uri.password or uri.port or uri.path or uri.query or uri.fragment
            or discovery.get("jwks_uri") != issuer + "/openid/v1/jwks"):
        parser.error("require kind's own HTTPS service-account issuer and public key endpoint")

    def subject(name):
        return f"system:serviceaccount:{ns}:{name}"

    publishers = ("target", "survivor")
    workload_role = "listener" if args.transport == "nats" else "edge-listener"
    api_accounts = [f"{workload_role}={subject('listener-' + name)}" for name in publishers]
    api_accounts.append(f"listener-fencer={subject('listener-fencer')}")
    api_accounts.append(f"dispatch={subject('approver')}")
    nats_grants = []
    for name in publishers:
        service_name = f"{workload_role}/fence-proof-{name}"
        if args.transport == "nats":
            service_name += "/*"
        nats_grants.append(f"{service_name}={subject('listener-' + name)}")

    settings = {
        "broker": {
            "BROKER_K8S_OIDC_ISSUER": issuer,
            "BROKER_LISTEN_ADDR": "127.0.0.1:13380",
            "BROKER_PUBLIC_URL": "https://fence-proof-broker",
            "BROKER_MACHINE_LOGIN_URL": "http://127.0.0.1:18777/credentials/machine",
            "BROKER_SIGNIN": "off",
            "BROKER_SECRETS_STORE": "memory",
            "BROKER_SECRETS_PREFIX": "fixture/agent-secrets/",
            "BROKER_MEMORY_SECRETS_FILE": "/fixture-secrets/secrets.json",
            "BROKER_SERVICE_LOGINS": f"fixture-registrar={subject('registrar')}",
            "BROKER_EXCHANGE_K8S_AUDIENCE": "fixture-exchange",
            "BROKER_EXCHANGE_ACCOUNTS": f"{subject('actor-p')}=PP=fence-proof@example.invalid "
                                        f"{subject('actor-q')}=QQ=fence-proof@example.invalid",
            "BROKER_POD_REGISTRARS": " ".join(f"{subject('registrar')}={subject(actor)}" for actor in ("actor-p", "actor-q")),
            "BROKER_ACCESS_TOKEN_SECONDS": "3600",
            "BROKER_K8S_OIDC_AUDIENCE": "agent-secrets",
            "BROKER_API_ACCOUNTS": " ".join(api_accounts),
            "BROKER_NATS_URLS": "nats://fence-proof-hub:4222",
            "BROKER_NATS_K8S_AUDIENCE": "envoy-nats",
            "BROKER_NATS_SERVICES": " ".join(nats_grants),
            "BROKER_NATS_SEED_FILE": "/fixture-nats/service.seed",
            "BROKER_NATS_ISSUER_SEED_FILE": "/fixture-nats/issuer.seed",
            "BROKER_NATS_XKEY_SEED_FILE": "/fixture-nats/xkey.seed",
            "BROKER_DELIVERY_PUBLISHER_ISSUER": issuer,
            "BROKER_DELIVERY_PUBLISHER_KUBE_CA_FILE": "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt",
            "BROKER_DELIVERY_PUBLISHER_KUBE_TOKEN_FILE": "/var/run/secrets/kubernetes.io/serviceaccount/token",
            "BROKER_DELIVERY_PUBLISHER_WORKLOADS": json.dumps([
                {"namespace": ns, "service_account": f"listener-{name}",
                 "deployment": f"fence-proof-{name}", "container": "listener"}
                for name in publishers
            ], separators=(",", ":")),
            "BROKER_PROJECT_ACCESS_URL": "https://fence-proof-dispatch",
            "BROKER_PROJECT_ACCESS_TOKEN_FILE": "/fixture-auth/dispatch",
            "SSL_CERT_FILE": "/fixture-trust/ca.pem",
        },
        "dispatch": {
            "DISPATCH_SERVER_URL": "http://127.0.0.1:18777",
            "DISPATCH_PORT": "18777",
            "DISPATCH_LISTEN_HOST": "127.0.0.1",
            "DISPATCH_DEV_SIGNIN": "1",
            "DISPATCH_IDENTITY": "cookie",
            "DISPATCH_INSECURE_COOKIE": "1",
            "DISPATCH_NATS_DISABLED": "1",
            "HOME": "/fixture-data",
            "XDG_DATA_HOME": "/fixture-data",
            "XDG_CONFIG_HOME": "/fixture-data",
            "DISPATCH_OIDC_ISSUER": f"kind-fixture={issuer}",
            "DISPATCH_OIDC_AUDIENCE": "dispatch",
            # The verifier returns the configured issuer NAME, not its discovered URL.
            "DISPATCH_ACCESS_ACCOUNTS": f"{subject('fixture-broker')}=kind-fixture",
            "DISPATCH_PRIVACY_STORES": ",".join(
                f"envoy-listener/{subject('listener-' + name)}=kind-fixture" for name in publishers),
            "SSL_CERT_FILE": "/fixture-trust/ca.pem",
        },
    }
    print(json.dumps(settings, indent=2))


if __name__ == "__main__":
    main()
