# The spike's presence check of one raw capture of what a NATS server sent a client:
#   python3 check.py <file> [--sid RE] [--subject RE] [--reply RE] [--header RE] [--payload RE]
#                           [--no-payload RE] [--json KEY=VALUE]... [--audit-error]
#                           [--audit-no-client] [--err RE] [--list]
# It splits the file by the protocol's own framing (each MSG and HMSG frame by the byte counts its
# line states; INFO, PING, PONG, +OK and -ERR lines), and prints one JSON line: the frames, the
# frames that match every given test (--sid, --subject and --reply match the frame's whole SID,
# subject and reply, the others search the frame's headers or payload; --no-payload holds a frame
# whose payload does not match; each --json holds a frame whose payload is a JSON object whose KEY
# holds the JSON VALUE, of the same JSON type; --audit-error holds a frame whose payload is a JSON
# object whose response field is a JSON string decoding to a JSON object with a non-null error
# object; --audit-no-client holds a frame whose payload is a JSON object where client is absent or
# null, or is an object with kind "JetStream" and empty or absent name and user), the -ERR lines
# that match --err, and whether the capture is broken (truncated). It frames each MSG and HMSG as
# the harness's own reader of these captures does (readAuditWire in api_audit.go): its sizes are
# decimal integers whose header size is at least 0 and at most the total, and its payload is
# followed by CRLF. A file that ends inside a frame, or a frame whose line or sizes do not hold or
# whose payload is not followed by CRLF, is truncated; the read stops there, so that frame and
# everything after it count as no frame, no matching frame and no -ERR line. The spike reports a
# truncated capture as broken. With --list it also prints the SID, subject and reply of each
# matching frame, so that the spike can join two captures by them. It judges presence alone:
# the harness's readers of these captures judge their content, and this check parses a payload
# only for a JSON test.
import json, re, sys

# SIZE is a frame size as strconv.Atoi reads it: an optional sign, then decimal digits.
SIZE = re.compile(rb"[+-]?[0-9]+")


def size(field):
    if not SIZE.fullmatch(field):
        raise ValueError(field)
    return int(field)


def holds(payload, fields):
    try:
        value = json.loads(payload)
    except ValueError:
        return False
    return isinstance(value, dict) and all(
        key in value and type(value[key]) is type(want) and value[key] == want for key, want in fields)


def audit_error(payload):
    try:
        value = json.loads(payload)
    except ValueError:
        return None
    if not isinstance(value, dict):
        return None
    response = value.get("response")
    if not isinstance(response, str):
        return None
    try:
        inner = json.loads(response)
    except ValueError:
        return None
    if not isinstance(inner, dict):
        return None
    err = inner.get("error")
    if not isinstance(err, dict):
        return None
    return {"subject": value.get("subject"), "error": err}


def audit_no_client(payload):
    try:
        value = json.loads(payload)
    except ValueError:
        return None
    if not isinstance(value, dict):
        return None
    if "client" not in value or value["client"] is None:
        reason = "client_absent" if "client" not in value else "client_null"
        return {"reason": reason, "subject": value.get("subject"), "client": value.get("client")}
    client = value["client"]
    if (isinstance(client, dict)
            and client.get("kind") == "JetStream"
            and client.get("name") in (None, "")
            and client.get("user") in (None, "")):
        return {"reason": "jetstream_client_no_identity", "subject": value.get("subject"), "client": client}
    return None


def main(argv):
    path, tests, fields, listed = argv[1], {}, [], None
    want_audit_error = want_audit_no_client = False
    i = 2
    while i < len(argv):
        name = argv[i]
        if name == "--list":
            listed = []
            i += 1
            continue
        if name == "--audit-error":
            want_audit_error = True
            i += 1
            continue
        if name == "--audit-no-client":
            want_audit_no_client = True
            i += 1
            continue
        if name not in ("--sid", "--subject", "--reply", "--header", "--payload", "--no-payload", "--json", "--err") or i + 1 >= len(argv):
            sys.exit("check.py: unknown or incomplete test " + repr(name))
        if name == "--json":
            key, eq, value = argv[i + 1].partition("=")
            try:
                if not key or not eq:
                    raise ValueError(argv[i + 1])
                fields.append((key, json.loads(value)))
            except ValueError:
                sys.exit("check.py: --json takes KEY=<a JSON value>, not " + repr(argv[i + 1]))
        else:
            tests[name] = re.compile(argv[i + 1].encode(), re.S)
        i += 2
    with open(path, "rb") as f:
        data = f.read()
    frames = matching = errors = 0
    err_subjects, err_sample = set(), None
    no_client_reasons, no_client_subjects, no_client_sample = {}, set(), None
    truncated, pos = False, 0
    while pos < len(data):
        end = data.find(b"\r\n", pos)
        if end < 0:
            truncated = data[pos:].strip() != b""
            break
        line, pos = data[pos:end], end + 2
        parts = line.split(b" ")
        if parts[0] in (b"MSG", b"HMSG"):
            try:
                if parts[0] == b"MSG" and len(parts) in (4, 5):
                    hdr, total = 0, size(parts[-1])
                elif parts[0] == b"HMSG" and len(parts) in (5, 6):
                    hdr, total = size(parts[-2]), size(parts[-1])
                else:
                    raise ValueError(line)
                if not 0 <= hdr <= total:
                    raise ValueError(line)
            except ValueError:
                truncated = True
                break
            if pos + total + 2 > len(data) or data[pos + total:pos + total + 2] != b"\r\n":
                truncated = True
                break
            subject, sid = parts[1], parts[2]
            reply = parts[3] if len(parts) == (5 if parts[0] == b"MSG" else 6) else b""
            headers, payload = data[pos:pos + hdr], data[pos + hdr:pos + total]
            pos += total + 2
            frames += 1
            ok = True
            if "--sid" in tests and not tests["--sid"].fullmatch(sid):
                ok = False
            if "--subject" in tests and not tests["--subject"].fullmatch(subject):
                ok = False
            if "--reply" in tests and not tests["--reply"].fullmatch(reply):
                ok = False
            if "--header" in tests and not tests["--header"].search(headers):
                ok = False
            if "--payload" in tests and not tests["--payload"].search(payload):
                ok = False
            if "--no-payload" in tests and tests["--no-payload"].search(payload):
                ok = False
            if fields and not holds(payload, fields):
                ok = False
            err_match = no_client_match = None
            if ok and want_audit_error:
                err_match = audit_error(payload)
                if err_match is None:
                    ok = False
            if ok and want_audit_no_client:
                no_client_match = audit_no_client(payload)
                if no_client_match is None:
                    ok = False
            if ok:
                matching += 1
                if listed is not None:
                    listed.append({"sid": sid.decode("utf-8", "replace"), "subject": subject.decode("utf-8", "replace"),
                                   "reply": reply.decode("utf-8", "replace")})
                if err_match is not None:
                    if isinstance(err_match["subject"], str):
                        err_subjects.add(err_match["subject"])
                    if err_sample is None:
                        err_sample = err_match
                if no_client_match is not None:
                    reason = no_client_match["reason"]
                    no_client_reasons[reason] = no_client_reasons.get(reason, 0) + 1
                    if isinstance(no_client_match["subject"], str):
                        no_client_subjects.add(no_client_match["subject"])
                    if no_client_sample is None:
                        no_client_sample = no_client_match
        elif parts[0] == b"-ERR" and "--err" in tests and tests["--err"].search(line):
            errors += 1
    out = {"file": path, "frames": frames, "matching": matching, "errors": errors, "truncated": truncated}
    if listed is not None:
        out["listed"] = listed
    if want_audit_error:
        out["audit_error"] = {"subjects": sorted(err_subjects), "sample": err_sample}
    if want_audit_no_client:
        out["audit_no_client"] = {
            "reasons": no_client_reasons,
            "subjects": sorted(no_client_subjects),
            "sample": no_client_sample,
        }
    print(json.dumps(out))


if __name__ == "__main__":
    main(sys.argv)
