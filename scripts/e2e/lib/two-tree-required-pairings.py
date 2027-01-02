#!/usr/bin/env python3
import json
import sys


def same_build(promised, build):
    commit = promised.get("commit")
    contract = promised.get("contract")
    return bool(commit and contract) and commit == build.get("commit") and str(contract) == str(build.get("contract"))


def observed(receipt):
    observations = receipt.get("observations") or {}
    if observations.get("schemaVersion") != 1:
        return None
    return observations


def ran(promised, observations):
    return any(same_build(promised, executable) for executable in observations.get("executables", []))


def data_of(events, kind):
    return [event.get("data") or {} for event in events if event.get("kind") == kind]


def same_claim(left, right):
    keys = ("token", "session", "generation", "pluginContract")
    return all(left.get(key) and left.get(key) == right.get(key) for key in keys)


def in_turn(claim):
    """Whether a receipt's claim is in a turn: a server below the claim-words entry serves the stored
    state `working`, and one at or above it serves `running` with `inTurn` true."""
    return claim.get("state") == "working" or (claim.get("state") == "running" and claim.get("inTurn") is True)


def at_rest(claim, stored=("idle", "ready")):
    """Whether a receipt's claim is out of any turn: one of the stored states a server below the
    claim-words entry serves, or `running` with `inTurn` false from one at or above it, which holds
    ready and idle alike."""
    return claim.get("state") in stored or (claim.get("state") == "running" and claim.get("inTurn") is False)


def same_pane(left, right):
    keys = ("panePID", "shimPID", "shimSha256", "bridgePID", "bridgeSha256", "hostPID",
            "hostStart", "launchPluginCommit", "packagePaths", "installedFileSha256")
    return (
        same_claim(left.get("claim") or {}, right.get("claim") or {})
        and all(key in left and left[key] == right.get(key) for key in keys)
        and (left.get("claim", {}).get("locator") or {}).get("incarnation")
        == (right.get("claim", {}).get("locator") or {}).get("incarnation")
    )


def packages_from(packages, build, backend):
    required = ("claude-envoy",) if backend == "claude" else ("pi-envoy", "pi-legion")
    if backend != "claude":
        bundled = ((packages.get("pi-envoy") or {}).get("digests") or {}).get("dist/dispatch.js")
        if not bundled or "pi-dispatch" in packages:
            required += ("pi-dispatch",)
            files = (packages.get("pi-dispatch") or {}).get("digests") or {}
            if not files.get("dist/dispatch.js") or not files.get("dist/extension.js"):
                return False
    return all(
        (package := packages.get(name) or {}).get("sourceCommit") == build.get("commit")
        and bool(package.get("digests"))
        and (name in ("pi-envoy", "pi-dispatch") or str(package.get("legion.daemonApiVersion")) == str(build.get("contract")))
        for name in required
    )


def pane_from(pane, build, backend):
    identity = pane.get("claim") or {}
    digest = (build.get("digests") or {}).get("legion")
    return (
        bool(identity.get("session")) and bool(identity.get("generation"))
        and str(identity.get("pluginContract")) == str(build.get("contract"))
        and pane.get("launchPluginCommit") == build.get("commit")
        and bool(digest) and pane.get("shimSha256") == digest
        and (pane.get("installedFileSha256") or {}).get("helper-legion") == digest
        and all(pane.get(key, 0) > 0 for key in ("panePID", "shimPID", "hostPID"))
        and bool(pane.get("hostStart")) and bool(pane.get("packagePaths"))
        and (identity.get("locator") or {}).get("runtime") == "tmux"
        and bool((identity.get("locator") or {}).get("incarnation"))
        and (backend != "claude" or pane.get("bridgePID", 0) > 0 and pane.get("bridgeSha256") == digest)
        and packages_from(pane.get("packages") or {}, build, backend)
        and pane.get("loadedBundleSha256") is None
    )


def on_boot(event, boot):
    return all(event.get(key) == boot.get(key) for key in ("subcase", "boot", "serverCommit", "serverPID"))


def own_boot(event, build, backend):
    data = event.get("data") or {}
    digests = build.get("digests") or {}
    return (
        event.get("serverCommit") == build.get("commit") and event.get("serverPID", 0) > 0
        and data.get("pid") == event.get("serverPID")
        and data.get("executableSha256") == (digests.get("legiond") or digests.get("legion"))
        and str(data.get("healthContract")) == str(build.get("contract"))
        and data.get("launchHelpersCommit") == build.get("commit")
        and str(data.get("launchHelpersContract")) == str(build.get("contract"))
        and data.get("launchHelpersSha256") == digests.get("legion")
        and packages_from(data.get("launchPackages") or {}, build, backend)
    )


def record_for(events, pane, phase):
    identity = pane.get("claim") or {}
    kind, place = ("merge", "0") if phase == "merging" else ("step", {"implementing": "2", "testing": "3", "reviewing": "4"}[phase])
    run_state = "ended" if phase == "reviewing" else "open"
    return any(
        record.get("status") == 200 and record.get("completionPhase") == phase
        and same_claim(record.get("claim") or {}, identity)
        and (run := record.get("run") or {}).get("run") == run_state
        and run.get("kind") == kind and str(run.get("place")) == place
        and (run.get("claim") or run.get("agent")) == identity.get("token")
        and run.get("issue") == identity.get("issue") and run.get("task") == "default"
        for record in data_of(events, "rollback-record")
    )


def logged_answer(events, answer):
    keys = ("claim", "role", "handoffId", "handoffVersion", "commit", "status", "code", "started")
    return any(
        all(line.get(key) == answer.get(key) for key in keys) and line.get("took", -1) >= 0
        for line in data_of(events, "completion-answer")
    )


def recorded_completion(events, completion, token, phase, started):
    answer, handoff = completion.get("answer") or {}, completion.get("handoff") or {}
    held = completion.get("handoffRecord") or {}
    return (
        completion.get("toolError") is False and completion.get("phase") == phase
        and answer.get("claim") == token and answer.get("status") == 200
        and bool(handoff.get("id")) and handoff.get("version", 0) > 0 and bool(handoff.get("head"))
        and answer.get("handoffId") == handoff["id"] and answer.get("handoffVersion") == handoff["version"]
        and answer.get("commit") == handoff["head"] and answer.get("started") == started
        and held.get("id") == handoff["id"] and held.get("version") == handoff["version"]
        and logged_answer(events, answer)
    )


def retained_pane(events, served, role, client, backend):
    for retained in data_of(served, "rollback-retained"):
        before, after = retained.get("before") or {}, retained.get("after") or {}
        if (
            (after.get("claim") or {}).get("role") == role
            and in_turn(after.get("claim") or {})
            and pane_from(before, client, backend) and pane_from(after, client, backend)
            and same_pane(before, after)
            and any(event.get("kind") == "pane" and event.get("serverCommit") == client.get("commit")
                    and same_pane(event.get("data") or {}, before) for event in events)
        ):
            return after
    return None


def reviewer_served(events, served, client, backend):
    pane = retained_pane(events, served, "reviewer", client, backend)
    return pane is not None and record_for(served, pane, "reviewing") and any(
        recorded_completion(served, completion, pane["claim"]["token"], "accepting", "")
        for completion in data_of(served, "rollback-reviewer-completion")
    )


def merger_served(events, served, client, backend):
    pane = retained_pane(events, served, "merger", client, backend)
    if pane is None or not record_for(served, pane, "merging"):
        return False
    return merger_answers(served, pane, "rollback-merger-owed", "rollback-merger-completion")


def merger_answers(served, pane, owed_kind, completion_kind):
    for owed in data_of(served, owed_kind):
        if not (same_claim(owed.get("claim") or {}, pane["claim"]) and owed.get("phase") == "verifying"
                and owed.get("owed") is True and owed.get("receiptGeneration") == 0 and owed.get("receiptEntry") == 0
                and owed.get("generation", 0) > 0 and owed.get("entry", 0) > 0 and owed.get("commit")):
            continue
        for completion in data_of(served, completion_kind):
            first, repeat, ended = (completion.get(key) or {} for key in ("first", "repeat", "ended"))
            if (
                same_claim(completion.get("claim") or {}, pane["claim"])
                and all(completion.get(key) == owed[key] for key in ("generation", "entry", "commit"))
                and completion.get("toolError") is False and completion.get("repeatToolError") is True
                and completion.get("endedToolError") is True and completion.get("owed") is False
                and completion.get("unrelatedUnchanged") is True
                and first.get("status") == 200 and first.get("commit") == owed["commit"] and first.get("handoffId") == ""
                and repeat.get("status") == 409 and repeat.get("code") == "HANDOFF_ALREADY_RECORDED"
                and ended.get("status") == 409 and ended.get("code") == "HANDOFF_NOT_CURRENT_PHASE"
                and ended.get("commit") != owed["commit"]
                and all(answer.get("claim") == pane["claim"]["token"] and logged_answer(served, answer)
                        for answer in (first, repeat, ended))
            ):
                return True
    return False


def r_continuation(events, served, server, client, backend):
    for refused in data_of(served, "rollback-idle-refusal"):
        before, at_refusal = refused.get("before") or {}, refused.get("atRefusal") or {}
        token = (before.get("claim") or {}).get("token")
        wake = refused.get("queuedWake") or {}
        if not (
            refused.get("requestKind") == "same-session-reregistration" and refused.get("status") == 409
            and refused.get("refusal") == "StalePluginContract" and refused.get("freshAcceptanceObserved") is False
            and refused.get("error") and pane_from(before, client, backend) and same_pane(before, at_refusal)
            and at_rest(before["claim"], ("idle",)) and at_rest(at_refusal["claim"], ("idle",))
            and any(same_pane(before, pane) for pane in data_of(events, "rollback-idle-h"))
            and wake.get("claim") == token and wake.get("kind") in ("launch", "plugin-refresh")
            and wake.get("rate") == 1 and wake.get("burst") == 1 and wake.get("due")
            and any(same_claim(window.get("claim") or {}, before["claim"])
                    and (window.get("queuedWake") or window.get("bootRefreshGateHeld") is True)
                    for window in data_of(served, "rollback-idle-policy-window"))
            and any(line.get("claim") == token and line.get("request") == "register"
                    and line.get("reason") == refused["error"] for line in data_of(served, "registration-refused"))
            and any(line.get("claim") == token and str(line.get("pluginContract")) == str(client.get("contract"))
                    and str(line.get("daemonApiVersion")) == str(server.get("contract"))
                    for line in data_of(served, "stale-plugin-relaunch"))
        ):
            continue
        for replaced in data_of(served, "rollback-r-replacement"):
            pane = replaced.get("replacement") or {}
            identity = pane.get("claim") or {}
            if not (
                same_pane(replaced.get("previous") or {}, before) and pane_from(pane, server, backend)
                and identity.get("token") == token and identity.get("generation", 0) > before["claim"]["generation"]
                and (identity.get("locator") or {}).get("incarnation") != before["claim"]["locator"]["incarnation"]
                and all(pane.get(key) != before.get(key) for key in ("panePID", "shimPID", "hostPID"))
                and any(line.get("claim") == token and line.get("session") == identity.get("session")
                        and line.get("generation") == identity.get("generation")
                        and line.get("pluginContract") == identity.get("pluginContract")
                        for line in data_of(served, "registration-accepted"))
                and record_for(served, pane, "testing")
            ):
                continue
            for index, event in enumerate(served):
                completion = event.get("data") or {}
                if not (event.get("kind") == "rollback-completion"
                        and same_claim(completion.get("claim") or {}, identity)
                        and recorded_completion(served, completion, token, "reviewing", "reviewer")):
                    continue
                for next_start in data_of(served[index + 1:], "rollback-next-start"):
                    next_claim = next_start.get("claim") or {}
                    if (
                        next_start.get("phase") == "reviewing" and next_claim.get("role") == "reviewer"
                        and next_claim.get("issue") == identity.get("issue")
                        and next_start.get("delivery") and next_start.get("queuedAt") and next_start.get("confirmedAt")
                        and any(same_claim(next_pane.get("claim") or {}, next_claim)
                                and pane_from(next_pane, server, backend) for next_pane in data_of(served, "pane"))
                    ):
                        return True
    return False


def canonical_lifecycle(receipt, observations):
    server, client, backend = receipt["server"], receipt["client"], receipt["backend"]
    names = ("rollback-reapply", "rollback-reviewer", "rollback-merger", "rollback-r-continuation")
    runs = receipt.get("runs") or []
    if sorted(run.get("subcase", "") for run in runs) != sorted(names) or not same_build(server, receipt.get("nextClient") or {}):
        return False
    for name in names:
        events = [event for event in observations.get("events", []) if event.get("subcase") == name]
        boots = [event for event in events if event.get("kind") == "daemon-boot" and own_boot(event, server, backend)]
        if len(boots) != 1:
            return False
        if not any(event.get("kind") == "daemon-boot" and own_boot(event, client, backend)
                   and event.get("boot", 0) < boots[0].get("boot", 0) for event in events):
            return False
        served = [event for event in events if on_boot(event, boots[0])]
        run = next(run for run in runs if run["subcase"] == name)
        final = client if name == "rollback-reapply" else server
        if not (run.get("daemonLog") and packages_from(run.get("clientPackages") or {}, client, backend)
                and same_build(final, run.get("nextClient") or {})
                and packages_from(run.get("nextClientPackages") or {}, final, backend)):
            return False
        if name == "rollback-reviewer" and not reviewer_served(events, served, client, backend):
            return False
        if name == "rollback-merger" and not merger_served(events, served, client, backend):
            return False
        if name == "rollback-r-continuation" and not r_continuation(events, served, server, client, backend):
            return False
        if name == "rollback-reapply" and not any(
            event.get("serverCommit") == client.get("commit") and event.get("boot", 0) > boots[0].get("boot", 0)
            and event.get("kind") == "rollback-reapplication"
            and all((event.get("data") or {}).get(key) is True
                    for key in ("dispatchRecordsPreserved", "retainedRunsPreserved", "discardedSelectionsRemainUnknown"))
            for event in events
        ):
            return False
    return True


def support_store(events, boots, legacy, generation):
    previous = None
    for boot in boots:
        transitions = data_of([event for event in events if on_boot(event, boot)], "store-transition")
        if len(transitions) != 1:
            return False
        before, after = (transitions[0].get(key) or {} for key in ("before", "after"))
        versions = before.get("migrations")
        migrated = after.get("migrations")
        if not (
            before.get("database") and before["database"] == after.get("database")
            and isinstance(versions, list) and versions and isinstance(migrated, list) and migrated
            and set(versions).issubset(migrated)
            and (previous is None or before["database"] == previous["database"] and versions == previous["migrations"])
        ):
            return False
        if boot["boot"] > 1 and not any(
            run.get("generation") == generation and run.get("retro_beside_merge") is (not legacy)
            for run in after.get("runs", [])
        ):
            return False
        previous = after
    return True


def support_replacement(events, served, previous, build, backend):
    for replacement in data_of(served, "old-idle-replacement"):
        pane = replacement.get("replacement") or {}
        identity = pane.get("claim") or {}
        if not (
            same_pane(replacement.get("previous") or {}, previous) and pane_from(pane, build, backend)
            and identity.get("token") == previous["claim"]["token"]
            and identity.get("generation", 0) > previous["claim"]["generation"]
            and (identity.get("locator") or {}).get("incarnation") != previous["claim"]["locator"]["incarnation"]
            and all(pane.get(key) != previous.get(key) for key in ("panePID", "shimPID", "hostPID"))
            and at_rest(identity)
            and any(same_pane(previous, original) for original in data_of(events, "pane"))
            and any(line.get("claim") == identity["token"] and line.get("session") == identity.get("session")
                    and line.get("generation") == identity.get("generation")
                    and line.get("pluginContract") == identity.get("pluginContract")
                    for line in data_of(served, "registration-accepted"))
            and any(line.get("claim") == identity["token"]
                    and line.get("pluginContract") == previous["claim"]["pluginContract"]
                    and line.get("daemonApiVersion") == build["contract"]
                    for line in data_of(served, "stale-plugin-relaunch"))
        ):
            continue
        for result in data_of(served, "old-runtime-build"):
            if not (same_pane(result.get("pane") or {}, pane) and result.get("toolError") is False
                    and result.get("pluginContract") == build["contract"] and result.get("daemonContract") == build["contract"]):
                continue
            try:
                read = json.loads(result.get("raw", ""))
            except (ValueError, TypeError):
                continue
            package = pane["packages"]["claude-envoy" if backend == "claude" else "pi-legion"]
            if (read.get("plugin") == package.get("name") and read.get("version") == package.get("version")
                    and read.get("pluginContract") == build["contract"] and read.get("daemonContract") == build["contract"]):
                return pane
    return None


def native_completion_answer(events, answer):
    keys = ("claim", "role", "handoffId", "handoffVersion", "commit", "status", "code")
    return all(key in answer for key in keys) and any(
        all(line.get(key) == answer[key] for key in keys)
        and all((key in line) == (key in answer) and line.get(key) == answer.get(key) for key in ("took", "started"))
        for line in data_of(events, "completion-answer")
    )


def support_run(events, boots, name, old, intermediate, final, backend):
    origins = data_of([event for event in events if on_boot(event, boots[0])], "old-held-origin")
    if len(origins) != 1:
        return False
    origin = origins[0]
    pane, turn = origin.get("pane") or {}, origin.get("turn") or {}
    role = "merger" if name == "old-held-merger" else "implementer"
    if not (
        pane_from(pane, old, backend) and pane["claim"].get("role") == role and in_turn(pane["claim"])
        and origin.get("callID") and (origin.get("input") or {}).get("op") == "handoff_complete" and origin.get("task")
        and turn.get("generation", 0) > 0 and turn.get("deliveryID") and turn.get("lastTurnStart")
        and turn.get("entry", -1) >= 0
        and any(same_pane(pane, original) for original in data_of(events, "pane"))
        and support_store(events, boots, int(old["contract"]) < 312, turn["generation"])
    ):
        return False
    idle = None
    for boot, build in zip(boots[1:], (intermediate, final)):
        served = [event for event in events if on_boot(event, boot)]
        retained = data_of(served, "old-held-retained")
        if len(retained) != 1:
            return False
        kept = retained[0]
        after = kept.get("after") or {}
        if not (
            same_pane(pane, kept.get("before") or {}) and same_pane(pane, after)
            and pane_from(after, old, backend) and in_turn(after["claim"])
            and kept.get("turn") == turn and kept.get("callID") == origin["callID"] and kept.get("callHeld") is True
        ):
            return False
        if idle is None:
            candidates = [replacement.get("previous") or {} for replacement in data_of(served, "old-idle-replacement")]
            idle = next((candidate for candidate in candidates
                         if pane_from(candidate, old, backend) and candidate["claim"].get("role") == "tester"
                         and candidate["claim"].get("token") != pane["claim"]["token"]), None)
        if idle is None:
            return False
        idle = support_replacement(events, served, idle, build, backend)
        if idle is None:
            return False
    served = [event for event in events if on_boot(event, boots[-1])]
    releases = data_of(served, "old-held-release")
    if len(releases) != 1 or not (
        same_pane(pane, releases[0].get("pane") or {}) and releases[0].get("turn") == turn
        and releases[0].get("callID") == origin["callID"] and releases[0].get("heldBeforeRelease") is True
        and support_replacement(events, served, pane, final, backend) is not None
    ):
        return False
    retro_served = [event for event in events if on_boot(event, boots[0] if name == "old-held-merger" else boots[-1])]
    if not any(
        completion.get("toolError") is False and completion.get("phase") == "merging"
        and completion.get("legacyBeforeMerge") is (int(old["contract"]) < 312)
        and pane_from(completion.get("pane") or {}, old, backend)
        and (completion.get("input") or {}).get("op") == "handoff_complete"
        and (answer := completion.get("answer") or {}).get("status") == 200
        and answer.get("claim") == (completion.get("claim") or {}).get("token")
        and answer.get("commit")
        and (native_completion_answer(retro_served, answer) if name == "old-held-merger" else logged_answer(retro_served, answer))
        and (name == "old-held-merger" or same_pane(pane, completion["pane"])
             and completion.get("turn") == turn and completion.get("callID") == origin["callID"])
        for completion in data_of(retro_served, "old-retro-completion")
    ):
        return False
    if len(data_of(served, "old-merger-owed")) != 1 or len(data_of(served, "old-merger-completion")) != 1:
        return False
    completion = data_of(served, "old-merger-completion")[0]
    if name == "old-held-merger" and completion.get("callID") != origin["callID"]:
        return False
    for run in data_of(served, "old-merger-run"):
        merger = run.get("pane") or {}
        actual, record = run.get("run") or {}, run.get("record") or {}
        if not (
            run.get("status") == 200 and record.get("completionPhase") == "merging"
            and record.get("key") == (merger.get("claim") or {}).get("issue")
            and record.get("generation") == run.get("generation")
            and run.get("generation", 0) > 0 and run.get("entry", 0) > 0 and run.get("commit")
            and actual.get("generation") == run["generation"] and actual.get("entry") == run["entry"]
            and actual.get("claim") == (merger.get("claim") or {}).get("token") and actual.get("kind") == "merge"
            and actual.get("run") == "open"
            and pane_from(merger, old if name == "old-held-merger" else final, backend)
            and (name != "old-held-merger" or same_pane(pane, merger)
                 and run["generation"] == turn["generation"] and run["entry"] == turn["entry"])
        ):
            continue
        if not any(owed.get("generation") == run["generation"] and owed.get("entry") == run["entry"]
                   and owed.get("commit") == run["commit"] for owed in data_of(served, "old-merger-owed")):
            continue
        if merger_answers(served, merger, "old-merger-owed", "old-merger-completion"):
            return True
    return False


def support_lifecycle(receipt, observations):
    old, final = receipt["client"], receipt["server"]
    intermediate, backend = receipt.get("intermediateSupport") or {}, receipt["backend"]
    if not (
        receipt.get("viaSupport") is True and receipt.get("row", "").startswith("plugins-ref:")
        and intermediate.get("ref") == "legion-v27.6.0"
        and intermediate.get("commit") == "6cece6d2631cdcae657df24b08c873a9acc6e08d"
        and ran(intermediate, observations) and same_build(final, receipt.get("nextClient") or {})
    ):
        return False
    declarations = receipt.get("expectedBuilds") or {}
    for name, build in (("old", old), ("server", intermediate), ("client", final)):
        expected = declarations.get(name) or {}
        if not (expected.get("commit") == build.get("commit") and expected.get("tree")
                and expected["tree"] == build.get("tree")
                and any(same_build(build, executable) and executable.get("sourceTree") == expected["tree"]
                        and executable.get("sourceContract") == build.get("contract")
                        for executable in observations.get("executables", []))):
            return False
    retro = "old-retro-before-merge" if int(old["contract"]) < 312 else "old-early-retro"
    names = (retro, "old-held-merger")
    runs = receipt.get("runs") or []
    if sorted(run.get("subcase", "") for run in runs) != sorted(names):
        return False
    for name in names:
        events = [event for event in observations.get("events", []) if event.get("subcase") == name]
        boots = [event for event in events if event.get("kind") == "daemon-boot"]
        if len(boots) != 3 or not all(
            boot.get("boot") == index and own_boot(boot, build, backend)
            and (boot.get("data") or {}).get("binaryContract") == build.get("contract")
            and (boot.get("data") or {}).get("sourceContract") == build.get("contract")
            for index, (boot, build) in enumerate(zip(boots, (old, intermediate, final)), 1)
        ):
            return False
        run = next(run for run in runs if run["subcase"] == name)
        if not (
            run.get("daemonLog") and packages_from(run.get("clientPackages") or {}, old, backend)
            and same_build(final, run.get("nextClient") or {})
            and packages_from(run.get("nextClientPackages") or {}, final, backend)
            and support_run(events, boots, name, old, intermediate, final, backend)
        ):
            return False
    return True


def canonical_scope(promise, support):
    return (
        promise.get("id", "").startswith(("support-new-pane:", "immediate-support-rollback:"))
        and promise.get("client", {}).get("ref") == "H"
        and promise.get("server", {}).get("ref") == support.get("tag")
        and bool(support.get("commit")) and promise["server"].get("commit") == support["commit"]
    )


def lifecycle(promise, observations):
    expected = promise.get("expected_registration")
    events = observations.get("events", [])
    if expected == "accept":
        return any(
            event.get("kind") == "registration-outcome"
            and (event.get("data") or {}).get("outcome") == "accept"
            and (event.get("data") or {}).get("freshAcceptanceObserved") is True
            for event in events
        )
    if expected == "stale-refusal-relaunch":
        old = str(promise.get("client", {}).get("contract"))
        new = str(promise.get("server", {}).get("contract"))
        return any(
            event.get("kind") == "stale-plugin-relaunch"
            and str((event.get("data") or {}).get("pluginContract")) == old
            and str((event.get("data") or {}).get("daemonApiVersion")) == new
            for event in events
        )
    return False


def covers(promise, receipt, support):
    composite = promise.get("expected_registration") == "retained-h-and-r-continuation"
    continuous = promise.get("expected_registration") == "retained-old-via-support"
    if canonical_scope(promise, support) and not composite:
        return False
    if receipt.get("status") != "pass" or receipt.get("controls"):
        return False
    if composite:
        if not canonical_scope(promise, support):
            return False
        backend = receipt.get("backend")
        rollback_row = f"rollback:{support['tag']}:{backend}"
        if receipt.get("row") != rollback_row or promise["row"] not in (rollback_row, f"server-ref:{support['tag']}:{backend}"):
            return False
    elif receipt.get("row") != promise["row"]:
        return False
    if receipt.get("backend") not in promise.get("hosts", []):
        return False
    observations = observed(receipt)
    if observations is None:
        return False
    for side in ("server", "client"):
        if not same_build(promise.get(side, {}), receipt.get(side, {})) or not ran(promise.get(side, {}), observations):
            return False
    if continuous:
        if not support_lifecycle(receipt, observations):
            return False
    elif receipt.get("viaSupport") is True or promise.get("viaSupport") is True:
        return False
    elif not (canonical_lifecycle(receipt, observations) if composite else lifecycle(promise, observations)):
        return False
    return any(
        resolution.get("id") == promise.get("id")
        and resolution.get("source") == promise.get("source")
        and bool(resolution.get("qualification"))
        for resolution in receipt.get("resolutions", [])
    )


def main():
    if len(sys.argv) != 3:
        print("usage: two-tree-required-pairings.py PAIRINGS RECEIPTS", file=sys.stderr)
        return 2
    try:
        with open(sys.argv[1], encoding="utf-8") as source:
            inventory = json.load(source)
        promises = inventory["promises"]
        if not isinstance(promises, list) or any(not isinstance(p.get("row"), str) or not p["row"] for p in promises):
            raise ValueError("promises must be an array whose objects have a nonempty row")
        with open(sys.argv[2], encoding="utf-8") as source:
            receipts = [json.loads(line) for line in source if line.strip()]
        missing = []
        for promise in promises:
            if promise.get("expected_registration") not in ("accept", "stale-refusal-relaunch", "retained-h-and-r-continuation", "retained-old-via-support"):
                print(f"UNKNOWN required-pairings: {promise['row']} promise {promise.get('id', '<unnamed>')} expects registration {promise.get('expected_registration')!r}, which no observation decides", file=sys.stderr)
                missing.append(promise)
            elif not any(covers(promise, receipt, inventory.get("support") or {}) for receipt in receipts):
                print(f"FAIL required-pairings: no exact-build/window receipt for {promise['row']} promise {promise.get('id', '<unnamed>')}: {promise.get('source', '<no source>')}", file=sys.stderr)
                missing.append(promise)
        unresolved = inventory.get("unresolved", [])
        for item in unresolved:
            print(f"UNKNOWN required-pairings: {item['what']}: {item['why']}", file=sys.stderr)
        if missing or unresolved:
            return 1
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as error:
        print(f"FAIL required-pairings: {error}", file=sys.stderr)
        return 2
    print(f"ok required-pairings: {len(promises)} source promises have exact-build/window receipts")
    return 0


if __name__ == "__main__":
    sys.exit(main())
