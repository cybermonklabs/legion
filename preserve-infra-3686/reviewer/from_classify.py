import re
import subprocess

MAIN = "0b8d586f9ea30a216ca00f29d2a7c1418cae5e60"
HEAD = "4bbc5275c7426978e952901132bf7b9b1c4303de"
NAMES = """changeReason StartAtRefusedNotice BranchRefusedNotice restartTask ResumePhaseTask CheckLook
AbandonedSession.OfAnotherAgent owedAskOf diedOf WorkerDied HeldNotice HeldFailureNotice failureOnOneLine
heldNoticeTask noticeTask mergedIntoOtherBase joinedTheTree releaseRepository releaseChildren retryChildRelease
treeCatchUp ParkedDecisionTask VolumeNearFullNotice roundKeptNotice workspaceTakenNotice launchTakenNotice
podKeptRecord PhaseEnded.Record DroppedMergeForward.Record MergeForwardMessage.Record operatorHoldReason
workSentences readError tellControllerOfProviderErrors podWaitDeclinedWords PodLack.Names HookPrompt.Record
declineMessage""".split()


def definitions(rev, name):
    if "." in name:
        receiver, method = name.split(".", 1)
        pattern = rf"^func \(\w+ \*?{re.escape(receiver)}\) {re.escape(method)}\("
    else:
        pattern = rf"^(func (\([^)]*\) )?{re.escape(name)}\(|(var|const|type) {re.escape(name)}\b)"
    result = subprocess.run(
        ["git", "grep", "-n", "-E", "-i" if False else "-e", pattern, rev, "--", "packages/daemon/internal", ":!*_test.go"],
        capture_output=True,
        text=True,
    )
    hits = [line.split(":", 2)[1] + ":" + line.split(":", 2)[2].split(":", 1)[0] for line in result.stdout.splitlines()]
    return hits


def lower_first(name):
    head, _, tail = name.partition(".")
    changed = head[:1].swapcase() + head[1:]
    return changed + ("." + tail if tail else "")


for name in NAMES:
    main = definitions(MAIN, name)
    swapped = definitions(MAIN, lower_first(name)) if not main else []
    head = definitions(HEAD, name)
    print(f"{name}\tmain={main or '-'}\tmain_case_swapped={swapped or '-'}\thead={head or '-'}")
