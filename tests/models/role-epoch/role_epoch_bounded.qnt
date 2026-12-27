// Today's claims as TLC searches them to the end: one role, one destination, and no step out of a state
// whose clock is past LAST_READING, except that a restore always gets its raise. role_epoch itself has two
// roles, two destinations and a clock to 12. TLC cannot finish that search, so it is only sampled.
module role_epoch_bounded {
  import role_epoch as R from "./role_epoch"

  pure val ROLE = "r1"
  pure val DESTINATION = "dispatch"
  // A restore after two claims moves the clock to 3, so its raise comes past this reading.
  pure val LAST_READING = 2

  action init = R::init

  action step = all {
    R::clock <= LAST_READING or R::phase == R::RESTORED,
    any {
      nondet session = R::SESSIONS.oneOf()
      nondet process = R::PROCESSES.union(Set(R::NO_PROCESS)).oneOf()
      any {
        R::claim(ROLE, session, process),
        R::renew(ROLE),
        R::adopt(ROLE, process),
        R::handBack(ROLE),
        R::release(ROLE),
        R::readRole(ROLE),
        R::writePresence(session),
        R::reap(session),
        any { R::copyStore, R::restore, R::raiseEpochs, R::newBucket },
      },
      nondet holder = R::answered.get(ROLE).oneOf()
      any { R::routeEffect(ROLE, holder), R::destinationRead(DESTINATION, ROLE, holder) },
      nondet request = R::inflight.get(DESTINATION).get(ROLE).oneOf()
      R::destinationCommit(DESTINATION, ROLE, request),
    },
  }

  val noFormerHolderAfterTheNewHoldersFirstCommit = R::noFormerHolderAfterTheNewHoldersFirstCommit
  val noFormerHolderAtAnEnvoyRouteAfterTheAnswer = R::noFormerHolderAtAnEnvoyRouteAfterTheAnswer
  val epochNeverRepeatsOrFalls = R::epochNeverRepeatsOrFalls

  observation holderChanged = R::holderChanged
  observation restoredAndRaised = R::restoredAndRaised
  observation refusedByTheEpochItRead = R::refusedByTheEpochItRead
  observation formerHolderCommitsInsideOneRead = R::formerHolderCommitsInsideOneRead
}
