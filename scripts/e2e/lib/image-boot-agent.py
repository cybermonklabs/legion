#!/usr/bin/env python3
"""The scripted agent test-daemon-image-boot.sh names as LEGION_OMP_PATH inside the released image.

It stands in for Oh My Pi's model reasoning and for nothing of the daemon: the daemon under test is
the image's own /opt/legion/bin/legion, its tmux runtime starts this file in a real pane behind the
image's own `legion worker-shim`, and every frame below crosses that shim to the daemon's worker
stream. Three ways it is run:

- `models ...`: the plugin gate's load probe. It answers as a pane whose Oh My Pi loaded the image's
  own pi-legion and pi-envoy (/opt/legion/pi-legion and /opt/legion/pi-envoy, which the run links
  into the pane's OMP profile, so the gate's contract probe reads the image's own manifest), and
  that every task agent, model and skill the prompts name resolves. The gate therefore proves the
  image's plugin manifest and contract, and not that the image's Oh My Pi loads them: a limit the
  run's report names.
- `config get retry.modelFallback --json`: the read after the gate, answered as Oh My Pi's default.
- `... --mode rpc ...`: the agent. It registers its launch with the daemon as pi-legion does
  (POST /legion/v1/claims/register with the pane's boot token, then /legion/v1/claims/ready), as
  the session whose file `--resume=<file>` names where the launch resumes one, as Oh My Pi does
  (the daemon refuses a resumed claim's registration under any other session,
  claim.SameAgentRefusal; the tmux runtime always names a resumed session by its file), and as a
  new session otherwise; and
  answers the RPC frames the daemon sends through the shim: negotiate_protocol, get_state, and each
  prompt. A prompt is acknowledged, then, unless /fixture/agent/mode reads `withhold`, its turn
  starts (agent_start), stays open until the driver writes /fixture/turn/release-<delivery id>, and
  ends (agent_end, then the prompt's prompt_result). Under `withhold` the prompt is acknowledged and
  no turn ever starts, which is the run's task-blindness control. Under `immediate`, the mode of the
  run's setup process, the turn ends at once, with no release.

Every frame read and every call made is one JSON line in /fixture/agent-out/agent.jsonl.
"""

import json
import os
import secrets
import sys
import threading
import time
import urllib.error
import urllib.request

AGENT_LOG = "/fixture/agent-out/agent.jsonl"
SESSIONS = "/fixture/agent-out/sessions"
MODE_FILE = "/fixture/agent/mode"
TURN_DIR = "/fixture/turn"
PLUGIN_MANIFEST = "/opt/legion/pi-legion/package.json"
# How long a turn waits for the driver's release before it ends on its own: past the driver's own
# bound, so an end the driver did not release is written as such in the log.
TURN_RELEASE_SECONDS = 600
# One writer at a time on stdout and on the log: a turn's end is written from its own thread while
# the main loop answers the daemon's other frames.
WRITE = threading.Lock()
# The delivery whose turn runs, "" when none does: what get_state answers isStreaming from.
TURN = {"delivery": ""}


def log(event, **fields):
    record = {"at": time.time(), "pid": os.getpid(), "event": event, **fields}
    with WRITE, open(AGENT_LOG, "a", encoding="utf-8") as out:
        out.write(json.dumps(record, sort_keys=True) + "\n")


def send(frame):
    with WRITE:
        sys.stdout.write(json.dumps(frame, separators=(",", ":")) + "\n")
        sys.stdout.flush()
    log("sent", frame=frame)


def gate_probe():
    lines = [
        "LEGION_PLUGIN_LOADED=yes",
        "LEGION_PLUGIN_LOADED_FROM=file:///opt/legion/pi-legion/dist/legion.js",
        "LEGION_PLUGIN_ENVOY_INTERFACE=1",
        "LEGION_ENVOY_INTERFACE=1",
        "LEGION_ENVOY_LOADED_FROM=file:///opt/legion/pi-envoy/dist/envoy.js",
    ]
    if os.environ.get("LEGION_PROMPT_AGENTS"):
        lines.append("LEGION_PROMPT_AGENTS=resolved")
        if not os.environ.get("LEGION_SKIP_AGENT_MODELS"):
            lines.append("LEGION_AGENT_MODELS=resolved")
    if os.environ.get("LEGION_PROMPT_SKILLS"):
        lines.append("LEGION_PROMPT_SKILLS=resolved")
    sys.stderr.write("".join(line + "\n" for line in lines))
    return 0


def daemon_call(method, path, body):
    url = os.environ["LEGION_DAEMON_URL"].rstrip("/") + path
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(url, data=data, method=method, headers={"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(request, timeout=30) as response:
            raw = response.read()
            status = response.status
    except urllib.error.HTTPError as refused:
        raw = refused.read()
        status = refused.code
    log("daemon_call", method=method, path=path, status=status, body=raw.decode(errors="replace")[:2000])
    if status >= 300:
        raise SystemExit(f"{method} {path} answered {status}: {raw[:500]!r}")
    return json.loads(raw) if raw else None


def session_of(argv):
    """The session this launch runs: the one in the file `--resume=<file>` names, kept in that
    file, else a new one with a new file. A resume that names no file this agent wrote ends the
    launch, naming it: the tmux runtime resolves every resume to a file before it launches."""
    resume = next((arg[len("--resume="):] for arg in argv if arg.startswith("--resume=")), "")
    if resume:
        if not os.path.isfile(resume):
            raise SystemExit(f"--resume={resume} names no session file")
        with open(resume, encoding="utf-8") as transcript:
            header = json.loads(transcript.readline())
        return header["id"], resume, True
    session = "imageboot-" + secrets.token_hex(8)
    os.makedirs(SESSIONS, exist_ok=True)
    session_file = os.path.join(SESSIONS, session + ".jsonl")
    with open(session_file, "a", encoding="utf-8") as transcript:
        transcript.write(json.dumps({"type": "session", "id": session}) + "\n")
    return session, session_file, False


def register(argv):
    with open(os.environ["LEGION_BOOT_TOKEN_FILE"], encoding="utf-8") as tokens:
        boot_token = tokens.read().strip()
    with open(PLUGIN_MANIFEST, encoding="utf-8") as manifest:
        contract = json.load(manifest)["legion"]["daemonApiVersion"]
    session, session_file, resumed = session_of(argv)
    log("session", session=session, file=session_file, resumed=resumed)
    registered = daemon_call("POST", "/legion/v1/claims/register", {
        "bootToken": boot_token, "sessionId": session, "ompSessionFile": session_file,
        "agentId": session, "pluginContract": contract,
    })
    daemon_call("POST", "/legion/v1/claims/ready", {
        "claimToken": registered["claimToken"], "sessionId": session,
        "secret": registered["secret"], "generation": registered["generation"],
    })
    log("ready", claim=registered["claimToken"], generation=registered["generation"], session=session,
        role=os.environ.get("LEGION_ROLE", ""), contract=contract)


def mode():
    try:
        with open(MODE_FILE, encoding="utf-8") as chosen:
            return chosen.read().strip()
    except OSError:
        return "complete"


def end_turn(prompt, immediate):
    delivery = prompt.get("deliveryId", "")
    release = os.path.join(TURN_DIR, "release-" + delivery)
    deadline = time.monotonic() + TURN_RELEASE_SECONDS
    while not immediate and not os.path.exists(release) and time.monotonic() < deadline:
        time.sleep(0.2)
    log("turn_end", deliveryId=delivery, released=os.path.exists(release))
    send({"type": "agent_end", "messages": []})
    send({"type": "prompt_result", "id": prompt["id"], "agentInvoked": True})
    TURN["delivery"] = ""


def rpc(argv):
    send({"type": "ready"})
    register(argv)
    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            frame = json.loads(line)
        except json.JSONDecodeError:
            log("unreadable", line=line[:500])
            continue
        log("received", frame=frame)
        kind, ident = frame.get("type"), frame.get("id")
        if kind == "negotiate_protocol":
            send({"type": "response", "id": ident, "command": kind, "success": True})
        elif kind == "get_state":
            send({"type": "response", "id": ident, "command": kind, "success": True,
                  "data": {"isStreaming": TURN["delivery"] != ""}})
        elif kind == "prompt":
            chosen = mode()
            message = str(frame.get("message", ""))
            log("prompt", id=ident, deliveryId=frame.get("deliveryId", ""), mode=chosen,
                first_line=message.splitlines()[0][:200] if message else "")
            send({"type": "response", "id": ident, "command": "prompt", "success": True})
            if chosen != "withhold":
                TURN["delivery"] = frame.get("deliveryId", "")
                send({"type": "agent_start"})
                threading.Thread(target=end_turn, args=(frame, chosen == "immediate"), daemon=True).start()
        elif ident is not None:
            send({"type": "response", "id": ident, "command": kind, "success": False,
                  "error": "the image-boot scripted agent answers no " + str(kind)})
    log("stdin_closed")
    return 0


def main(argv):
    if argv[:1] == ["models"]:
        return gate_probe()
    if argv == ["config", "get", "retry.modelFallback", "--json"]:
        print(json.dumps({"key": "retry.modelFallback", "value": True, "type": "boolean"}))
        return 0
    if "--mode" in argv and argv[argv.index("--mode") + 1:argv.index("--mode") + 2] == ["rpc"]:
        return rpc(argv)
    sys.stderr.write("the image-boot scripted agent does not answer: " + " ".join(argv) + "\n")
    return 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
