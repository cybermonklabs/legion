# The verdict of one run of scripts/e2e/test-daemon-image-boot.sh, read from the observations the
# script and its driver wrote (observations.json). Input: that one JSON object. Output: {verdict,
# stage, bootStage, reasons, expected, held}.
#
# Each stage is judged in order: identity (the running container is the image the digest names, and
# the driver that seeded the store was built from that image's own revision),
# first-attempt (one process start, no restart), boot (Ready), auth (the operator route answers the
# operator and refuses a stranger), restoration (seeded held catch-ups, each read and placed or let
# out by the restore), task (one task delivered, confirmed by a turn, retired, and seen by the
# scripted agent under the same delivery id) and fixture (no request the fixture did not model, and a
# driver that exited 0). `stage` is the first stage that did not hold, null for a pass; `reasons`
# names every stage that did not hold. A value that is absent is "not observed" and fails its stage:
# no observation can pass by being missing.
#
# bootStage names where the first process stopped. A waiting-notice error, which `ReadOnly`
# returns without the restore label, names held-restore only with the recorded fixture lock
# and blocked outbox query. Admission has its own error label.
#
# `held` means the run met its expectation. An expected failure needs a working fixture and
# observations of its specific case: the obstruction reached the boot, a task was acknowledged
# but not confirmed, or the seeded store was empty.
def observed: . != null;
def why($stage; $text): {stage: $stage, text: $text};
def missing($stage; $what): why($stage; "\($what) not observed");

. as $o
| ($o.image // null) as $image
| ($o.process // null) as $process
| ($o.ready // null) as $ready
| ($o.seed // null) as $seed
| ($o.restoration // null) as $restoration
| ($o.task // null) as $task
| ($o.fixture // null) as $fixture
| ($o.obstruction // null) as $obstruction
| (($process.exitError // "") | tostring) as $error
| (($obstruction.kind // "") == "held-read-lock"
   and ($obstruction.installed // false)
   and (($obstruction.evidence // 0) >= 1)
   and $obstruction.blockedWaitEvent == "Lock:advisory"
   and (($obstruction.blockedQuery // "") | contains("from outbox") and contains("next_at > $2"))) as $heldReadBlocked
| (if ($ready.readyz // null) == 200 then null
   elif ($error | test("read held catch-ups")) then "held-restore"
   elif $heldReadBlocked and ($error | contains("list waiting notices:")) then "held-restore"
   elif ($error | test("list Dispatch issues for admission")) then "admission"
   elif $obstruction.kind == "admission-insert-delay"
        and ($obstruction.installed // false) and (($obstruction.evidence // 0) >= 1)
        and ($error | contains("reconcile admission: mirror the boot listing of "))
   then "admission"
   elif $error != "" then "other"
   else "not-ready" end) as $bootStage
| [
    # identity
    (if ($image | observed | not) then missing("identity"; "the image")
     else
       (($image.ref // "") | tostring) as $ref
       | (if ($ref | test("@sha256:[0-9a-f]{64}$") | not) then why("identity"; "the subject \($ref) is not named by a digest") else empty end),
         (if ($image.digest // null) == null then missing("identity"; "the manifest digest")
          elif ($ref | endswith("@" + $image.digest) | not) then why("identity"; "the digest \($image.digest) is not the one \($ref) names")
          else empty end),
         (if ([($image.repoDigests // [])[] | select(endswith("@" + ($image.digest // "-")))] | length) == 0
          then why("identity"; "the pulled image lists no repository digest equal to \($image.digest)") else empty end),
         (if ($image.imageId // "") == "" or ($image.containerImageId // "") == "" then missing("identity"; "the image id the container ran")
          elif $image.imageId != $image.containerImageId then why("identity"; "the container ran image \($image.containerImageId), not \($image.imageId)")
          else empty end),
         (if (($image.revision // "") | test("^[0-9a-f]{40}$") | not) then why("identity"; "the image names no source revision") else empty end),
         (if ($image.seedRevision // null) == null then missing("identity"; "the revision the seed was built from")
          elif $image.seedRevision != ($image.revision // "") then why("identity"; "the seed was built from \($image.seedRevision), not the image's own revision \($image.revision // "none")")
          else empty end),
         (if ($image.platform // "") != "linux/amd64" then why("identity"; "the image platform is \($image.platform // "unknown"), not linux/amd64") else empty end)
     end),
    # first-attempt
    (if ($process | observed | not) then missing("first-attempt"; "the process")
     else
       (if ($process.starts // null) != 1 then why("first-attempt"; "the run started the subject \($process.starts // "an unknown number of") times, not once") else empty end),
       (if ($process.restartCount // null) != 0 then why("first-attempt"; "the container runtime restarted the subject \($process.restartCount // "an unknown number of") times") else empty end)
     end),
    # boot
    (if ($ready | observed | not) then missing("boot"; "readiness")
     elif $ready.readyz != 200 then why("boot"; "the first process never answered /readyz 200 (last \($ready.readyz // "no answer")); exit \($process.exitCode // "none"): \($error)")
     else empty end),
    # auth
    (if ($ready | observed | not) then missing("auth"; "the operator route")
     else
       (if $ready.operatorAuthorized != 200 then why("auth"; "the operator route answered the operator \($ready.operatorAuthorized // "nothing"), not 200") else empty end),
       (if ([401, 403] | index($ready.operatorStranger)) == null then why("auth"; "the operator route answered a caller with no bearer \($ready.operatorStranger // "nothing"), not 401 or 403") else empty end),
       (if ($ready.stateReadError // "") != "" then why("auth"; "read authenticated state: \($ready.stateReadError)")
          elif $ready.stateStatus != 200 then why("auth"; "the authenticated state read answered \($ready.stateStatus // "nothing"), not 200")
          elif ($seed.project // "") == "" or $ready.project != $seed.project
          then why("auth"; "state does not identify the seeded project")
          elif ($ready.schemaVersion | type) != "number" or $ready.schemaVersion <= 0
          then missing("auth"; "the database schema version")
          else empty end)
     end),
    # restoration
    (if ($seed | observed | not) then missing("restoration"; "the seed")
     elif ($restoration | observed | not) then missing("restoration"; "the restoration")
     elif ($restoration.readError // "") != "" then why("restoration"; $restoration.readError)
     else
       (if ($seed.heldRows // 0) < 1 then why("restoration"; "the store held no held catch-up to restore") else empty end),
       (if (($restoration.placed // 0) + ($restoration.released // 0)) < 1 then why("restoration"; "no held catch-up was given a place or let out") else empty end),
       (if (($restoration.placed // 0) + ($restoration.released // 0) + ($restoration.stillHeldUnplaced // 0)) != $seed.heldRows
        then why("restoration"; "the placed, released, and unplaced counts do not cover all seeded rows") else empty end),
       (if ($restoration.stillHeldUnplaced // null) == null then missing("restoration"; "the held rows left without a place")
        elif $restoration.stillHeldUnplaced > 0 then why("restoration"; "\($restoration.stillHeldUnplaced) held catch-ups stand with no place in the pacing") else empty end),
       (if ($restoration.gateInstalled // false) and (($restoration.gateReads // 0) < ($seed.heldRows // 0) or ($seed.heldRows // 0) < 1)
        then why("restoration"; "the read gate saw \($restoration.gateReads // 0) held rows of \($seed.heldRows // 0) seeded") else empty end)
     end),
    # task
    (if ($task | observed | not) then missing("task"; "the task")
     else
       (if ($task.deliveryId // "") == "" then missing("task"; "a delivery") else empty end),
       (if ($task.delivered // false) | not then why("task"; "the task was never acknowledged") else empty end),
       (if ($task.confirmed // false) | not then why("task"; "no turn confirmed the task") else empty end),
       (if ($task.retired // false) | not then why("task"; "the task was never retired") else empty end),
       (if ($task.claimState // "") != "idle" then why("task"; "the claim ended \($task.claimState // "unknown"), not idle") else empty end),
       (if ($task.deliveryId // "") != "" and ($task.agentDeliveryId // "") != $task.deliveryId
        then why("task"; "the scripted agent saw delivery \($task.agentDeliveryId // "none"), not \($task.deliveryId)") else empty end)
     end),
    # fixture
    (if ($fixture | observed | not) then missing("fixture"; "the fixture's request log")
     else
       (if (($fixture.unexpectedRequests // null) | type) != "array" then missing("fixture"; "the unexpected request list")
        elif ($fixture.unexpectedRequests | length) > 0 then why("fixture"; "the fixture answered \($fixture.unexpectedRequests | length) requests it does not model: \($fixture.unexpectedRequests | map("\(.method) \(.host)\(.path)") | join(", "))")
        else empty end),
       (if ($fixture.driverExit // null) != 0 then why("fixture"; "the driver exited \($fixture.driverExit // "unobserved")") else empty end)
     end)
  ] as $failures
| (if ($failures | length) == 0 then null else $failures[0].stage end) as $stage
| (($o.expect // "pass") | tostring) as $expected
| (any($failures[]; .stage == "fixture") | not) as $fixtureValid
| (if $expected == "pass" then $stage == null
   elif ($expected | startswith("fail:boot:")) then
     $fixtureValid and $stage == "boot" and $bootStage == ($expected | ltrimstr("fail:boot:"))
     and ($obstruction.installed // false) and (($obstruction.evidence // 0) >= 1)
     and ($bootStage != "held-restore" or (($obstruction.blockedQuery // "") != ""))
   elif $expected == "fail:task" then
     $fixtureValid and $stage == "task" and ($task.deliveryId // "") != "" and $task.delivered == true
     and $task.agentDeliveryId == $task.deliveryId and $task.confirmed == false and $task.retired == false
   elif $expected == "fail:restoration" then
     $fixtureValid and $stage == "restoration" and $seed.heldRows == 0
   else false end) as $held
| {
    verdict: (if $stage == null then "pass" else "fail" end),
    stage: $stage,
    bootStage: $bootStage,
    reasons: [$failures[] | "\(.stage): \(.text)"],
    expected: $expected,
    held: $held
  }
