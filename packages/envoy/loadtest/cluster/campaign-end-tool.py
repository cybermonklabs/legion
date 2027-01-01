"""A stand-in of the deployment's scratch-instance tool: the calls that clear-instances.py makes of it, against the API at $SCRATCH_API."""
import json
import os
import urllib.error
import urllib.request

PREFIX = "scratch-"
WAIT_SECONDS = int(os.environ["DISPATCH_SCRATCH_WAIT"])
POLL_SECONDS = 0.1


class Refused(Exception):
    """A call that the API refuses, or an answer that cannot be used."""


def say(line):
    print(line, flush=True)


def call(method, path, body=None):
    data = None if body is None else json.dumps(body).encode()
    try:
        with urllib.request.urlopen(urllib.request.Request(os.environ["SCRATCH_API"] + path, method=method, data=data)) as answer:
            return json.load(answer)
    except urllib.error.HTTPError as e:
        raise Refused(f"{method} {path}: {e.code}") from None


def instances(warnings):
    body = call("GET", "/instances")
    warnings.update(w["code"] for w in body.get("warnings", []))
    return body["items"]


def readable_instance(instance):
    return isinstance(instance.get("name"), str)


def prepare_removal(name, settings):
    if settings["protected"]:
        call("PATCH", f"/instances/{name}")


def set_shape(name, args):
    option, tier = args
    if option != "--tier":
        raise Refused(f"{option} is no option of this stand-in")
    call("PATCH", f"/instances/{name}", {"tier": tier})


def delete_instance(name):
    return call("DELETE", f"/instances/{name}")["name"]
