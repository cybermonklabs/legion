// What TLC searches exhaustively of the role: both corpora of the suspend mark, and today's claims
// alone. Quint turns a module into TLA+ only where no local or parameter bears the name of a
// definition and each definition reaches it by one name, so the corpora's module imports the files of
// its state and not the composed model.
module role_epoch_lease_marks_finite {
  import lease_replica.* from "./lease_replica"
  import lease_control_state.* from "./lease_control_state"
  import lease_mark_schedules.* from "./lease_mark_schedules"
  import lease_mark_safety.* from "./lease_mark_safety"

  action init = {
    nondet corpus = Set("suspend", "markread").oneOf()
    all { initMarkCorpus(corpus), controls' = NO_CONTROLS }
  }
  action step = all { markCorpusStep, controls' = controls }

  temporal suspendMarkClaims = always(suspendMarkClaimsAt(now))
  temporal suspendMarkWakes = always(suspendMarkWakesAt(now))
  temporal P0 = always(P0At(now))
  temporal P1a = always(P1aAt(now))
  temporal P2 = always(P2At(now))
  temporal P4 = always(P4At(now))
  temporal P1b = P1bWhenFair
  temporal P3 = P3WhenFair
  temporal P5 = P5WhenFair
  temporal minutePassSafety = always(minutePassSafetyAt(now))
}

// The model of role_epoch.qnt under its own names, with nothing added: a manifest entry names one
// file for all that TLC searches at a depth. It imports the corpora's module only to come after it,
// since Quint finds each definition of a file in the module that it flattened last, and this one
// reaches the claims' definitions by another name.
module role_epoch_claims {
  import role_epoch as R from "./role_epoch"
  import role_epoch_lease_marks_finite as AfterTheCorpora
  action init = R::init
  action step = R::step

  val noFormerHolderAfterTheNewHoldersFirstCommit = R::noFormerHolderAfterTheNewHoldersFirstCommit
  val noFormerHolderAtAnEnvoyRouteAfterTheAnswer = R::noFormerHolderAtAnEnvoyRouteAfterTheAnswer
  val epochNeverRepeatsOrFalls = R::epochNeverRepeatsOrFalls
  observation holderChanged = R::holderChanged
  observation restoredAndRaised = R::restoredAndRaised
  observation refusedByTheEpochItRead = R::refusedByTheEpochItRead
  observation formerHolderCommitsInsideOneRead = R::formerHolderCommitsInsideOneRead
}
