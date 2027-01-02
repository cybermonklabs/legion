import sys
root, commit, tag = sys.argv[1:4]
PREVIOUS, FLOOR, OLDTAG = "42f3fd732fbc027913c1fac3ba204dd153ce5044", "328134a6d8647e883f0ed6560cbe0c73fed35528", "legion-envoy-v102.0.0"
texts, missed = {}, []
def sub(path, pairs):
    s = texts.get(path) or open(f"{root}/{path}").read()
    for old, new in pairs:
        if s.count(old) != 1: missed.append((path, old[:90], s.count(old)))
        s = s.replace(old, new)
    texts[path] = s
named = f"`{tag}` (`{commit[:12]}`)" if tag else "the first release that holds cybermonklabs/legion#22250"
plain = f"`{tag}`" if tag else "the first release that holds cybermonklabs/legion#22250"
sub("packages/envoy/scripts/dispatch-build-pins.txt", [("ROLLBACK_FLOOR_COMMIT=" + FLOOR, "ROLLBACK_FLOOR_COMMIT=" + commit), ("PREVIOUS_RELEASE_COMMIT=" + PREVIOUS, "PREVIOUS_RELEASE_COMMIT=" + commit)])
sub("packages/envoy/cmd/dispatch/twobuild_step_test.go", [(f'const rollbackFloorRelease = "{FLOOR}"', f'const rollbackFloorRelease = "{commit}"')])
if tag:
    sub("packages/envoy/scripts/build-dispatch-build.sh", [("release_floor=" + OLDTAG, "release_floor=" + tag)])
    sub("packages/dispatch/e2e/tools/retention-pair.ts", [(f'floorTag = "{OLDTAG}"', f'floorTag = "{tag}"')])
    sub("packages/dispatch/e2e/README.md", [(f"The previous-release floor is `{OLDTAG}`.", f"The previous-release floor is `{tag}`.")])
sub("docs/site/src/content/docs/dispatch/running-dispatch.md", [
    (f"Do not roll Dispatch back past `{OLDTAG}` (`{FLOOR[:12]}`), the rollback floor: an older build reads or writes columns of `events` that this version has removed.\n",
     f"Do not roll Dispatch back past {named}, the rollback floor.\nThis version has removed the view `answer_agreements` and the table `decision_keeps`, where the key fill of an older build stops.\nA build before `legion-envoy-v102.7.0` also keeps each agreement with an answer or a decision there, and one before `{OLDTAG}` reads or writes columns of `events` that are gone.\n"),
    ("7. Upgrade to this version, or start the auto-deployer's service again, which does it for you.\n",
     f"7. Where servers of two versions serve together during an upgrade, first upgrade every Dispatch process to {plain} or a later release.\n   Then upgrade to this version, or start the auto-deployer's service again, which does it for you.\n   This version removes a view and a table that an older release uses while it serves ([Two builds at once](/legion/dispatch/server/processes/#two-builds-at-once)).\n   Where a stored agreement does not say who agreed, the migration `20270102062300_agreements_old_places_cut` fails with `decision_keeps and agreements differ for <n> decisions` and changes nothing: the warnings `decision_keeps <document>/<block>: no link and no event says who agreed` before it name the rows.\n"),
    (f"This version goes back to `{OLDTAG}` with no step, and to nothing older:", f"This version goes back to {plain} with no step, and to nothing older:"),
])
sub("docs/site/src/content/docs/dispatch/server/processes.md", [
    (f"Before deploying this version, deploy `{OLDTAG}` or a later release to every serving Dispatch process,", f"Before deploying this version, deploy {plain} or a later release to every serving Dispatch process,"),
    ("A process of an older release can write no event beside this version.\n", "The key fill of an older release stops beside this version, because the view `answer_agreements` and the table `decision_keeps` are gone.\nA process of a release before `legion-envoy-v102.7.0` can also keep no agreement with an answer or a decision, and one of a release before `legion-envoy-v102.0.0` can write no event.\n"),
    (f"Do not roll Dispatch back past `{OLDTAG}` (`{FLOOR[:12]}`), the deployment's rollback floor; fix forward instead.\nAn older build reads or writes columns of `events` that this version has removed (", f"Do not roll Dispatch back past {named}, the deployment's rollback floor; fix forward instead.\nAn older build uses a view and a table that this version has removed ("),
])
sub("docs/site/src/content/docs/dispatch/server/backfills.md", [
    ("The release that brings the table `agreements` has two limits for the operator.\n",
     f"Before this version, run {plain} or a later release on every server: this version removes the view `answer_agreements` and the table `decision_keeps`, and the key fill of an older release stops where they are gone.\nOnce this version has run on a database, return to no release before that one.\nWhere a server of such a release has run beside this version or after it, the key fill can stand paused, with a `stopped_because` that names `decision_keeps`.\nThis version ends that step itself, also while the fill is paused.\nClear the stop and lift the pause, as [Running the key fill](#running-the-key-fill) says.\nOn the way to {plain}, two limits hold for the operator, and both have ended once every server runs this version.\n"),
    ("Start or continue no key fill until you will not return to a release before it; it is not enough that every server runs it.\n",
     "Start or continue no key fill until you will not return to a release before the one that brings the table `agreements`; it is not enough that every server runs it.\n"),
])
if missed: sys.exit("nothing written, places not found once: " + repr(missed))
for path, s in texts.items(): open(f"{root}/{path}", "w").write(s)
