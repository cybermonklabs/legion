import io
import json
import sys
import tarfile
import zipfile
from hashlib import sha256
from pathlib import Path
from urllib.parse import urlsplit


def only(rows):
    rows = list(rows)
    assert len(rows) == 1, f"expected one record, got {len(rows)}"
    return rows[0]


def json_lines(data):
    return [json.loads(line) for line in data.splitlines() if line.strip()]


def request_data(archive, request):
    data = request["postData"]
    if data["text"]:
        return json.loads(data["text"])
    resource = data["_file"]
    assert resource.startswith("resources/")
    return json.loads(archive.read(resource))


def read_case(read, case):
    rows = json_lines(read(f"/{case}/work.jsonl"))
    backend = json_lines(read(f"/{case}/codex/backend.jsonl"))
    assert rows and backend

    def entry(field):
        return only(row for row in rows if field in row)

    def stage(name):
        return only(row for row in rows if row.get("stage") == name)

    stop = entry("aliveAtSuccess")
    foreground = entry("proc")["proc"]
    yielded = entry("bgProc")["bgProc"]
    finished = entry("ends")
    assert entry("before")["before"] and foreground["pid"] != yielded["pid"]
    assert stop["heldTurn"] == stop["reply"]["body"]["turn_id"]
    assert stop["yieldedAtSuccess"]["stat"][19] == yielded["stat"][19]
    assert finished["survivingPid"] == finished["yieldedPid"] == yielded["pid"]
    terminations = [
        row["packet"]["params"]["processId"]
        for row in backend
        if row["packet"].get("method") == "thread/backgroundTerminals/terminate"
    ]
    assert terminations == finished["ends"]
    if case == "resume":
        assert stop["reply"]["body"]["outcome"] == "cannot_stop"
        assert stop["reply"]["aliveAtHttp"] and finished["late"] and not terminations
    else:
        assert stop["reply"]["body"]["outcome"] == "stopped"
        assert not stop["reply"]["aliveAtHttp"] and not stop["aliveAtSuccess"] and not finished["late"]
        foreground_start = only(
            row["packet"]["params"]["item"]
            for row in backend
            if row["packet"].get("method") == "item/started"
            and row["packet"].get("params", {}).get("threadId") == stop["id"]
            and row["packet"]["params"]["turnId"] == stop["heldTurn"]
            and row["packet"]["params"]["item"].get("id") == "tool_run_codex"
        )
        assert terminations == [foreground_start["processId"]]

    send = entry("sendRequests")
    final = stage("browser-final")
    reconnect = stage("after-reconnect")
    assert final["attempt"] == reconnect["attempt"]
    assert final["sent"] == send["stored"] == final["attempt"]["message_id"]
    assert final["attempt"]["state"] == "sent" and final["attempt"]["accepted_as"] == "user_turn"
    assert final["attempt"]["attempt"] == 1 and final["attempt"]["envelope_id"]
    assert final["take"] and reconnect["take"] and reconnect["inRollout"]
    assert final["users"] == reconnect["users"] and final["calls"] == reconnect["calls"]
    queue = only(row["packet"] for row in backend if row["sequence"] in final["calls"])
    user = only(row["packet"] for row in backend if row["sequence"] in final["users"])
    assert queue["method"] == "thread/queue/add" and user["method"] == "item/completed"
    queued = queue["params"]
    taken = user["params"]
    assert queued["clientUserMessageId"] == taken["item"]["clientId"]
    assert queued["threadId"] == taken["threadId"] == send["id"] == final["attempt"]["session_id"]
    assert final["msg"] in json.dumps(taken["item"])
    verdict = entry("verdict")
    assert verdict["verdict"] == "PASS" and verdict["replayed"] > 0

    with zipfile.ZipFile(io.BytesIO(read(f"/{case}/codex/work.zip"))) as trace:
        actions = json_lines(trace.read("trace.trace"))
        network = json_lines(trace.read("trace.network"))
        clicks = [
            row["params"]["selector"]
            for row in actions
            if row.get("type") == "before" and row.get("method") == "click"
        ]
        stop_clicks = [selector for selector in clicks if selector.startswith('internal:role=button[name="Stop')]
        send_clicks = [
            selector for selector in clicks
            if 'data-testid="agent-composer"' in selector and 'role=button[name="Send' in selector
        ]
        expected = 1 if case == "resume" else 2
        assert len(stop_clicks) == len(send_clicks) == expected

        for suffix, status, body in (
            ("interrupts", 200, entry("stopRequests")["stopRequests"]),
            ("messages", 201, send["sendRequests"]),
        ):
            target = f'/api/v1/agents/{send["id"]}/{suffix}'
            snapshot = only(
                row["snapshot"] for row in network
                if "snapshot" in row and row["snapshot"]["request"]["method"] == "POST"
                and urlsplit(row["snapshot"]["request"]["url"]).path == target
            )
            assert snapshot["response"]["status"] == status
            assert [request_data(trace, snapshot["request"])] == body

    return {
        "case": case,
        "stop_clicks": len(stop_clicks),
        "send_clicks": len(send_clicks),
        "http_posts": 2,
        "stop_outcome": stop["reply"]["body"]["outcome"],
        "foreground_at_http_response": stop["reply"]["aliveAtHttp"],
        "foreground_pid": foreground["pid"],
        "yielded_pid": yielded["pid"],
        "terminated_native_handles": terminations,
        "native_send_client_id": queued["clientUserMessageId"],
        "stored_message_id": final["sent"],
        "write_receipt": final["attempt"].get("write_receipt"),
        "replayed_frames": verdict["replayed"],
        "same_attempt_after_reload": True,
    }


path, expected_sha, expected_tree = sys.argv[1:]
bundle = Path(path).read_bytes()
assert sha256(bundle).hexdigest() == expected_sha
with tarfile.open(fileobj=io.BytesIO(bundle), mode="r:gz") as archive:
    files = [member.name for member in archive.getmembers() if member.isfile()]
    assert len(files) == len(set(files))

    def read(suffix):
        member = only(name for name in files if name.endswith(suffix))
        return archive.extractfile(member).read()

    assert read("/viewer-integrated.tree").decode().strip() == expected_tree
    assert json_lines(read("/live-cases.jsonl")) == [
        {"item": "resume", "result": 0}, {"item": "good-resume", "result": 0}
    ]
    print(json.dumps({"files": len(files), "sha256": expected_sha, "git_tree": expected_tree}))
    for case in ("resume", "good-resume"):
        print(json.dumps(read_case(read, case)))
