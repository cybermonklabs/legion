module delivery_held_branches {
  import delivery_protocol(MAX_EVENTS = 13).* from "./protocol"

  run aLaunchBelowTheSentLaunchEndsUndeliveredTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("sent-at-next-launch"))).then(take(ev("write")))
    .then(take(ev("first-launch"))).then(take(ev("register"))).then(take(attempt(0,"-")))
    .expect(w.rows.nth(0).end == "undelivered" and w.rows.nth(0).calls == 0 and broken == Set())

  run aLaunchEqualToTheSentLaunchIsAllowedTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("sent-at-next-launch"))).then(take(ev("write")))
    .then(take(ev("first-launch"))).then(take(ev("register"))).then(take(ev("relaunch"))).then(take(attempt(0,"ok")))
    .expect(w.rows.nth(0).end == "published" and w.rows.nth(0).toldLaunch == 2 and broken == Set())

  run aReviewerBelowItsContractFloorPublishesNothingTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("as-reviewer"))).then(take(ev("write")))
    .then(take(ev("first-launch"))).then(take(ev("register"))).then(take(ev("floor-blocks"))).then(take(attempt(0,"-")))
    .expect(w.rows.nth(0).live and w.rows.nth(0).calls == 0 and broken == Set())
    .then(take(ev("floor-ready"))).then(take(attempt(0,"ok")))
    .expect(w.rows.nth(0).end == "published" and broken == Set())

  run aReviewerAtAnOldHeadWaitsForItsRelaunchTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("as-reviewer"))).then(take(ev("write")))
    .then(take(ev("first-launch"))).then(take(ev("register"))).then(take(ev("head-changes"))).then(take(attempt(0,"-")))
    .expect(w.rows.nth(0).live and w.rows.nth(0).calls == 0 and broken == Set())
    .then(take(ev("head-current"))).then(take(attempt(0,"ok")))
    .expect(w.rows.nth(0).end == "published" and broken == Set())

  run aBusyReviewerDoesNotBlockTheLaneTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("as-reviewer"))).then(take(ev("write")))
    .then(take(ev("first-launch"))).then(take(ev("register"))).then(take(ev("machine-busy"))).then(take(attempt(0,"-")))
    .expect(w.rows.nth(0).key == "claim" and w.rows.nth(0).calls == 0 and broken == Set())

  run aReviewerHeadReadFailureRetriesTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("as-reviewer"))).then(take(ev("write")))
    .then(take(ev("first-launch"))).then(take(ev("register"))).then(take(ev("head-read-fails"))).then(take(attempt(0,"-")))
    .expect(w.rows.nth(0).key == "backoff" and w.rows.nth(0).calls == 0 and broken == Set())

  run aRefusedEndCallbackRetriesTheSameStoredPublicationTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("write"))).then(take(ev("first-launch"))).then(take(ev("register")))
    .then(take(ev("callback-fails"))).then(take(attempt(0,"ok")))
    .expect(w.rows.nth(0).live and w.rows.nth(0).stored == 1 and broken == Set())
    .then(take(ev("callback-ok"))).then(take(attempt(0,"ok")))
    .expect(w.rows.nth(0).end == "published" and w.rows.nth(0).stored == 1 and w.rows.nth(0).toldLaunch == 1 and broken == Set())

  run anUnnamedHolderIsAcceptedButNotCreditedTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("write"))).then(take(ev("first-launch"))).then(take(ev("register")))
    .then(take(attempt(0,"unnamed")))
    .expect(w.rows.nth(0).end == "published" and w.rows.nth(0).toldLaunch == 0 and broken == Set())

  run anAskMayExplicitlyCreditAnUnnamedHolderTest = reset("merge",0)
    .then(take(ev("as-forward"))).then(take(ev("credit-unnamed"))).then(take(ev("write")))
    .then(take(ev("first-launch"))).then(take(ev("register"))).then(take(attempt(0,"unnamed")))
    .expect(w.rows.nth(0).end == "published" and w.rows.nth(0).toldLaunch == 1 and broken == Set())
}
