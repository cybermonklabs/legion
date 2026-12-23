"""Resolve the role's agent process in this pod and run second-owner's credential probes.

scripts/e2e/multi-repo-acceptance.sh streams this file over `kubectl exec -i` into the pod's one
`roles` container and from there into the role's own namespaces (lib/role-namespaces.sh's
role_enter_sh: the role's `legion launcher role-init`'s user, mount, PID and IPC namespaces, then
its worker-shim's user namespace), where it runs as

    python3 -I - <proc root> <T repo> <O repo> <O owner> <GitHub base URL> <trusted root>

and reads the one JSON object it prints. `-I` (isolated mode: no cwd or user site on sys.path, no
PYTHON* variables) matters because the exec's working directory is the issue's workspace and its
HOME is one the agent writes to: a planted `hashlib.py` or `.pth` would otherwise run before this
file and forge the answer. <trusted root> is empty in a pod; a test points it at a directory laid out
like the image so the prober's absolute paths below resolve to fakes.

Which process is the role's agent: the one child of the one `worker-shim` (the process whose
argv[1] is worker-shim, as every reader of a Legion process tree takes it, never one naming it in
a later argv word; own parent PID 1, which
inside the role's PID namespace is its role-init, so /proc shows that role's processes alone;
executing the image's root-owned /opt/legion/bin/legion, which rules out a renamed process or a
copy of the binary) whose argv equals the shim's own argv after its first `--`, or, when that argv
is the install wrapper `/bin/sh -c <script> legion-plugins <agent argv...>`
(packages/daemon/internal/runtime/sandbox/plugins.go, installArgv), the argv after the wrapper's
four leading elements, since the wrapper's `exec "$@"` replaces its image with the agent.
Parentage alone is ambiguous because the shim starts other children. The GitHub session relay must be
another direct child of the same shim, executing the image's agent-secrets
binary with the expected profile. Its runtime directory determines the
configuration and socket, which are checked before stock gh runs. The agent's
environment confirms the configuration choice but cannot supply its path or
any API token. Git receives its separate read-only owner bundle.

What goes back is facts, never values: the pid, argv[0], the argument count and a sha256 of the
whole /proc/<pid>/cmdline (the agent runs with `--append-system-prompt <its prompt file>`, and one
of an older daemon with the composed prompt itself as that argument), whether the agent's gh
variables are the image's, the `gh` read of
T, and, for each of O and T, the HTTP status, content type and body (never the token) GitHub answers
to the receive-pack advertisement request a `git push` opens with. A token that can push to a
repository gets 200 and the advertisement; one that cannot gets 403.

No git runs: git reads ~/.netrc and ~/.gitconfig, the repository's own .git/config and the GIT_*
variables, any of which can supply a credential or redirect a URL and all of which the agent's uid
can write. The request is Python's urllib, which reads no netrc and no git config, with default TLS
verification.
"""

import base64
import hashlib
import json
import os
import re
import socket
import stat
import struct
import subprocess
import sys
import tempfile
import urllib.error
import urllib.request

PROBE_TIMEOUT_SECONDS = 120
LEGION_BINARY = "/opt/legion/bin/legion"
AGENT_SECRETS = "/opt/legion/bin/agent-secrets"
REAL_GH = "/usr/local/bin/gh"
OWNERS_DIR = "/var/run/legion/gh"
IMAGE_PATH = ("/opt/legion/bin", "/opt/omp/bin", "/opt/codegraph/bin", "/usr/local/bin", "/usr/bin", "/bin")


def fail(message):
    sys.stderr.write("as_role: %s\n" % message)
    sys.exit(1)


def read_file(proc_root, pid, name):
    with open(os.path.join(proc_root, pid, name), "rb") as handle:
        return handle.read()


def argv_of(raw):
    fields = raw.split(b"\x00")
    if fields and fields[-1] == b"":
        fields = fields[:-1]
    return fields


def parent_of(proc_root, pid):
    for line in read_file(proc_root, pid, "status").splitlines():
        if line.startswith(b"PPid:"):
            return line.split()[1].decode()
    return None


def pids_of(proc_root):
    try:
        return [entry for entry in os.listdir(proc_root) if entry.isdigit()]
    except OSError as error:
        fail("could not list %s: %s" % (proc_root, error))


def runs_legion(proc_root, pid):
    """Whether the process executes the image's own, root-owned legion binary: a process the agent
    started under another name or from a copy elsewhere is not a shim."""
    try:
        return os.readlink(os.path.join(proc_root, pid, "exe")) == LEGION_BINARY
    except OSError:
        return False


def resolve_agent(proc_root):
    pids = pids_of(proc_root)

    shims = []
    for pid in pids:
        try:
            fields = argv_of(read_file(proc_root, pid, "cmdline"))
            parent = parent_of(proc_root, pid)
        except OSError:
            continue
        if fields[1:2] == [b"worker-shim"] and parent == "1" and runs_legion(proc_root, pid):
            shims.append(pid)
    if len(shims) != 1:
        fail(
            "expected exactly one worker-shim process whose own parent is PID 1, found %d (%s)"
            % (len(shims), " ".join(sorted(shims)))
        )
    shim = shims[0]

    shim_argv = argv_of(read_file(proc_root, shim, "cmdline"))
    if b"--" not in shim_argv:
        fail("worker-shim %s own cmdline carries no -- separator, so its agent argv is unknown" % shim)
    direct = shim_argv[shim_argv.index(b"--") + 1 :]
    expected = [direct]
    if (
        len(direct) >= 5
        and direct[0] == b"/bin/sh"
        and direct[1] == b"-c"
        and direct[3] == b"legion-plugins"
    ):
        expected.append(direct[4:])

    matches = []
    for pid in pids:
        if pid == shim:
            continue
        try:
            if parent_of(proc_root, pid) != shim:
                continue
            fields = argv_of(read_file(proc_root, pid, "cmdline"))
        except OSError:
            continue
        if fields in expected:
            matches.append(pid)
    if len(matches) != 1:
        fail(
            "expected exactly one child of worker-shim %s matching its own argv (directly, or through "
            "the install wrapper's exec), found %d (%s)" % (shim, len(matches), " ".join(sorted(matches)))
        )
    return shim, matches[0]


def resolve_relay(proc_root, root, shim):
    binary = os.stat(root + AGENT_SECRETS, follow_symlinks=False)
    legion = os.stat(root + LEGION_BINARY, follow_symlinks=False)
    if (
        not stat.S_ISREG(binary.st_mode)
        or binary.st_mode & 0o022
        or binary.st_uid != legion.st_uid
        or (not root and binary.st_uid == os.geteuid())
    ):
        fail("the relay executable is not owned by the image")
    matches = []
    for pid in pids_of(proc_root):
        try:
            if parent_of(proc_root, pid) != shim:
                continue
            exe = os.path.join(proc_root, pid, "exe")
            if os.readlink(exe) != AGENT_SECRETS or (not root and not os.path.samestat(os.stat(exe), binary)):
                continue
            argv = argv_of(read_file(proc_root, pid, "cmdline"))
        except OSError:
            continue
        if (
            argv[:3] == [os.fsencode(AGENT_SECRETS), b"github-session", b"--runtime-dir"]
            and argv[4:] == [b"--profile", b"GITHUB_SESSION", b"--ready-fd", b"3"]
            and re.fullmatch(rb"/tmp/legion-gh-[A-Za-z0-9]+/relay", argv[3])
        ):
            matches.append((pid, os.fsdecode(argv[3])))
    if len(matches) != 1:
        fail("expected exactly one GitHub session relay under the worker shim, found %d" % len(matches))
    return matches[0]


def expect_private(path, mode, kind):
    info = os.lstat(path)
    if not kind(info.st_mode) or stat.S_IMODE(info.st_mode) != mode or info.st_uid != os.geteuid():
        raise ValueError("unexpected session file type, mode or owner")


def read_private(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, "rb") as handle:
        info = os.fstat(handle.fileno())
        if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o600 or info.st_uid != os.geteuid():
            raise ValueError("unexpected session configuration file")
        return handle.read(4097)


def config_for(socket_path):
    return (
        "version: '1'\nhttp_unix_socket: %s\ntelemetry: disabled\nprompt: disabled\n" % json.dumps(socket_path)
    ).encode()


def expect_socket_peer(path, pid):
    expect_private(path, 0o600, stat.S_ISSOCK)
    with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as peer:
        peer.settimeout(5)
        peer.connect(path)
        peer_pid, peer_uid, _ = struct.unpack("3i", peer.getsockopt(socket.SOL_SOCKET, socket.SO_PEERCRED, 12))
    if peer_pid != int(pid) or peer_uid != os.geteuid():
        raise ValueError("the session socket belongs to another process")


def read_through_session(root, relay_pid, relay_dir, repo, env):
    agent_dir = os.path.dirname(relay_dir)
    socket_path = relay_dir + "/github.sock"
    try:
        for directory in (agent_dir, relay_dir):
            expect_private(root + directory, 0o700, stat.S_ISDIR)
            if read_private(root + directory + "/config.yml") != config_for(socket_path):
                raise ValueError("configuration did not name exactly the shim's socket")
        hosts = read_private(root + relay_dir + "/hosts.yml")
        if not re.fullmatch(
            rb"github\.com:\n    user: x-access-token\n    oauth_token: github-session-[A-Z2-7]{26}\n", hosts
        ) or read_private(root + agent_dir + "/hosts.yml") != hosts:
            raise ValueError("the agent and relay do not hold the same session marker")
        expect_socket_peer(root + socket_path, relay_pid)
        # Use the verified bytes, not the agent's mutable config. With the socket
        # fixed in this copy even a missing relay cannot cause a direct API call.
        with tempfile.TemporaryDirectory(prefix="legion-gh-probe-", dir="/tmp") as snapshot:
            for name, body in (("config.yml", config_for(root + socket_path)), ("hosts.yml", hosts)):
                with open(os.path.join(snapshot, name), "xb") as handle:
                    os.fchmod(handle.fileno(), 0o600)
                    handle.write(body)
            api_env = {
                "HOME": env["HOME"],
                "PATH": env["PATH"],
                "GH_CONFIG_DIR": snapshot,
                "GH_NO_UPDATE_NOTIFIER": "1",
            }
            result = run([root + REAL_GH, "api", "repos/" + repo, "--jq", ".full_name"], api_env)
        expect_socket_peer(root + socket_path, relay_pid)
    except (OSError, ValueError):
        fail("could not verify the shim's GitHub session")
    # The relay's error or an unexpected reply is not safe evidence text.
    if result["status"] != 0 or result["output"].lower() != repo.lower():
        return {"status": result["status"] or 1, "output": "GitHub session did not return the requested repository"}
    return {"status": 0, "output": repo}


def environment_of(proc_root, pid):
    environ = {}
    for item in read_file(proc_root, pid, "environ").split(b"\x00"):
        if item:
            key, _, value = item.partition(b"=")
            environ[os.fsdecode(key)] = os.fsdecode(value)
    return environ


def run(argv, env, stdin=None):
    feed = {"input": stdin} if stdin is not None else {"stdin": subprocess.DEVNULL}
    try:
        done = subprocess.run(
            argv,
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            timeout=PROBE_TIMEOUT_SECONDS,
            **feed,
        )
    except subprocess.TimeoutExpired as expired:
        return {"status": 124, "output": (expired.output or b"").decode("utf-8", "replace").rstrip("\n")}
    except OSError as error:
        return {"status": 127, "output": "%s: %s" % (argv[0], error)}
    return {"status": done.returncode, "output": done.stdout.decode("utf-8", "replace").rstrip("\n")}


def trusted_environment(root, environ, owner):
    """The separate Git helper gets the image's owner bundle and only proxy
    routing from the agent; requests still verify TLS against the image CA."""
    owners_dir = root + OWNERS_DIR
    env = {
        "HOME": "/nonexistent",
        "PATH": ":".join(root + directory for directory in IMAGE_PATH),
        "LEGION_GH_OWNERS_DIR": owners_dir,
        "LEGION_GIT_CREDENTIAL_CONFIG_DIR": owners_dir + "/" + owner,
    }
    for name in ("https_proxy", "HTTPS_PROXY", "no_proxy", "NO_PROXY"):
        if name in environ:
            env[name] = environ[name]
    return env


def credential_for(root, repo, env):
    """What the image's own `legion git-credential get` answers for github.com/<repo>: a
    (username, password) pair, or None and why not."""
    asked = run(
        [root + LEGION_BINARY, "git-credential", "get"],
        env,
        stdin=("protocol=https\nhost=github.com\npath=%s\n\n" % repo).encode(),
    )
    answer = dict(
        line.split("=", 1) for line in asked["output"].splitlines() if "=" in line
    )
    if asked["status"] != 0 or "password" not in answer:
        return None, "legion git-credential answered nothing for %s (exit %d)" % (repo, asked["status"])
    return (answer.get("username", ""), answer["password"]), ""


def advertisement_of(root, base_url, repo, env):
    """GitHub's answer to the request a `git push` of <repo> opens with, made with the credential
    the image's own helper hands out: 200 and the receive-pack advertisement for a token that can
    push, 403 for one that cannot."""
    pair, why = credential_for(root, repo, env)
    if pair is None:
        return {"status": 0, "content_type": "", "output": why}
    username, password = pair
    proxy = env.get("https_proxy") or env.get("HTTPS_PROXY")
    opener = urllib.request.build_opener(
        urllib.request.ProxyHandler({"https": proxy} if proxy else {})
    )
    request = urllib.request.Request(
        "%s/%s.git/info/refs?service=git-receive-pack" % (base_url, repo),
        headers={
            "Authorization": "Basic " + base64.b64encode(("%s:%s" % (username, password)).encode()).decode(),
            "User-Agent": "legion-second-owner-probe",
            "Accept": "*/*",
        },
    )
    try:
        with opener.open(request, timeout=PROBE_TIMEOUT_SECONDS) as response:
            content_type = response.headers.get("Content-Type", "")
            response.read(1)
            return {"status": response.status, "content_type": content_type, "output": ""}
    except urllib.error.HTTPError as error:
        body = error.read(4096).decode("utf-8", "replace").replace(password, "<token>")
        return {
            "status": error.code,
            "content_type": error.headers.get("Content-Type", ""),
            "output": body.strip(),
        }
    except (urllib.error.URLError, OSError) as error:
        return {"status": 0, "content_type": "", "output": str(error).replace(password, "<token>")}


def main():
    if len(sys.argv) != 7:
        fail("usage: as-role.py <proc root> <T repo> <O repo> <O owner> <GitHub base URL> <trusted root>")
    proc_root, t_repo, o_repo, o_owner, base_url, root = sys.argv[1:]

    shim, pid = resolve_agent(proc_root)
    relay_pid, relay_dir = resolve_relay(proc_root, root, shim)
    cmdline = read_file(proc_root, pid, "cmdline")
    argv = argv_of(cmdline)
    environ = environment_of(proc_root, pid)

    # The agent can rewrite its environment. Check it, but do not take API credentials from it.
    env_match = (
        environ.get("LEGION_GH_OWNERS_DIR") == OWNERS_DIR
        and environ.get("GH_CONFIG_DIR") == os.path.dirname(relay_dir)
        and environ.get("LEGION_GIT_CREDENTIAL_CONFIG_DIR") == OWNERS_DIR + "/" + o_owner
        and environ.get("LEGION_GH_PATH") == REAL_GH
    )
    if not env_match:
        fail("agent environment does not match the shim's GitHub session and Git credential bundle")
    env = trusted_environment(root, environ, o_owner)
    github_read = read_through_session(root, relay_pid, relay_dir, t_repo, env)

    print(
        json.dumps(
            {
                "pid": pid,
                "argv0": os.fsdecode(argv[0]) if argv else "",
                "argc": len(argv),
                "sha256": hashlib.sha256(cmdline).hexdigest(),
                "env_match": env_match,
                "read": github_read,
                "push_o": advertisement_of(root, base_url, o_repo, env),
                "push_t": advertisement_of(root, base_url, t_repo, env),
            }
        )
    )


main()
