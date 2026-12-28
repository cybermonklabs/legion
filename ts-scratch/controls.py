"""Undoes one part of the fix at a time, runs the tests that cover it, and restores the file."""
import hashlib
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent / "packages/envoy-client"
CREDENTIAL = ROOT / "src/nats-credential.ts"
PEER_ECHO = ROOT / "src/__tests__/nats-peer-echo.test.ts"
TESTS = [
    "src/__tests__/nats-credential-keeper.test.ts",
    "src/__tests__/nats-credential-deadlines.test.ts",
]
RUN = ["bun", "test", "--timeout", "45000", *TESTS]
TYPES = ["bun", "x", "--no-install", "tsgo", "--noEmit"]

CONTROLS = [
    (
        "keeper-ignores-a-token-it-did-not-trade",
        CREDENTIAL,
        """      if (!renewing && credential.tokenGeneration() !== scheduledFor.generation) {
        scheduleInHand(Date.now());
      }
""",
        "",
        RUN,
    ),
    (
        "keeper-takes-its-own-renewal-for-another's",
        CREDENTIAL,
        "if (!renewing && credential.tokenGeneration() !== scheduledFor.generation) {",
        "if (credential.tokenGeneration() !== scheduledFor.generation) {",
        RUN,
    ),
    (
        "follow-asks-needsReconnect",
        CREDENTIAL,
        "  if (!credential.awaitsAdmission()) return;\n",
        "  if (!credential.needsReconnect()) return;\n",
        RUN,
    ),
    (
        "follow-tells-no-admission",
        CREDENTIAL,
        "      if (credential.awaitsAdmission()) credential.admitted();\n",
        "",
        RUN,
    ),
    (
        "a-new-token-keeps-the-admission-of-the-one-before",
        CREDENTIAL,
        "      if (presented !== accessToken) presentedAdmitted = false;\n",
        "",
        RUN,
    ),
    (
        "an-admission-marks-no-token",
        CREDENTIAL,
        "      presentedAdmitted = true;\n",
        "",
        RUN,
    ),
    (
        "a-token-that-was-not-presented-counts-as-admitted",
        CREDENTIAL,
        "!(presentedAdmitted && presented === held?.token.accessToken)",
        "!presentedAdmitted",
        RUN,
    ),
    (
        "credential-reads-the-shared-client",
        CREDENTIAL,
        "    const inHand = tokens.held(name);\n",
        "    const inHand = heldTokenFor(env, name);\n",
        RUN,
    ),
    (
        "credential-drops-in-the-shared-client",
        CREDENTIAL,
        "    if (dropped !== undefined) tokens.drop(dropped);\n",
        "    if (dropped !== undefined) dropTradedToken(env, dropped);\n",
        RUN,
    ),
    (
        "credential-trades-with-the-shared-client",
        CREDENTIAL,
        "    return tokens.trade(limit, waitForReady).then(\n",
        "    return brokerTokenFor(env, session)(limit, waitForReady).then(\n",
        RUN,
    ),
    (
        "a-stand-in-without-asksAgain",
        PEER_ECHO,
        "      asksAgain: () => false,\n",
        "",
        TYPES,
    ),
]


def main() -> int:
    unseen = []
    for name, path, fixed, undone, command in CONTROLS:
        source = path.read_bytes()
        text = source.decode()
        if text.count(fixed) != 1:
            print(f"=== {name}: the fixed text is there {text.count(fixed)} times")
            unseen.append(name)
            continue
        try:
            path.write_text(text.replace(fixed, undone))
            ran = subprocess.run(command, cwd=ROOT, capture_output=True, text=True, timeout=400)
        finally:
            path.write_bytes(source)
        output = re.sub(r"\x1b\[[0-9;]*m", "", ran.stdout + ran.stderr)
        (Path(__file__).parent / f"control-{name}.log").write_text(output)
        print(f"=== {name}: rc={ran.returncode}")
        for line in output.splitlines():
            if re.search(r"\(fail\)|error:|error TS|Expected|Received|^\s+at .*\.test\.ts:|^ +\d+ (pass|fail)$", line):
                print("   ", line.strip()[:230])
        if ran.returncode == 0:
            unseen.append(name)
        restored = hashlib.sha256(path.read_bytes()).digest() == hashlib.sha256(source).digest()
        print(f"    restored={restored}", flush=True)
    print("not seen by a test:", unseen)
    return len(unseen)


sys.exit(main())
