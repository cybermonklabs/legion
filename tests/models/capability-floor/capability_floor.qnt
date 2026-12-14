// The capability floor's checks. At ci the initial deployments each give the environment the
// budget of one family of races; at deep each deployment gives every budget at once, so the
// families also race each other.
module capability_floor {
  import floor(CONFIGS = Set(
    // Writers, the standalone writer and the consumer's work against raises of both keys.
    {
      s1: "fab",
      s2: "",
      budget: {
        writes: 3, aborts: 1, raises: 2, raisers: Set("r1"), routes: 0, crashes: 0, lapses: 0,
        failures: 0, callerStops: 0,
      },
    },
    // Two raisers at once.
    {
      s1: "fab",
      s2: "",
      budget: {
        writes: 1, aborts: 0, raises: 2, raisers: Set("r1", "r2"), routes: 0, crashes: 0,
        lapses: 0, failures: 0, callerStops: 0,
      },
    },
    // An older server beside a floor-aware one, whose heartbeat can lapse while it runs.
    {
      s1: "fab",
      s2: "old",
      budget: {
        writes: 1, aborts: 0, raises: 1, raisers: Set("r1"), routes: 0, crashes: 0, lapses: 1,
        failures: 0, callerStops: 0,
      },
    },
    // A stop-first route whose target can fail readiness and whose caller can stop.
    {
      s1: "fab",
      s2: "",
      budget: {
        writes: 0, aborts: 0, raises: 2, raisers: Set("r1"), routes: 1, crashes: 0, lapses: 0,
        failures: 1, callerStops: 1,
      },
    },
    // A crash of the only server, its restart and its readiness.
    {
      s1: "fab",
      s2: "",
      budget: {
        writes: 0, aborts: 0, raises: 1, raisers: Set("r1"), routes: 0, crashes: 1, lapses: 0,
        failures: 1, callerStops: 0,
      },
    },
  )).* from "./floor"

  invariant raisedKeysQualified = everyRaisedKeyQualified
  invariant writersDeclareRaised = everyWriterDeclaresRaised
  invariant deploymentsDeclareRaised = everyDeploymentDeclaresRaised
  invariant raisesHadServingCapacity = not(capacityLost)

  temporal writersFinish = everyWriterFinishes
  temporal raisesEnd = everyRaiseEnds
  temporal reservationsClose = everyReservationCloses
  temporal servingResumes = servingKeepsResuming

  observation bothKeysRaised = raised == KEYS
  observation independentRaise = raised == Set("b")
  observation orphanedReservation = route.phase == "orphaned" and resvOpen and op.stage != "none"
  observation originalServesAfterFailedTarget = originalServesAgain
  observation raiseMeetsReservation = qualifiedRaiseMeetsReservation
}

module capability_floor_deep {
  import floor(CONFIGS = Set(
    // A floor-aware server beside one that lacks key b.
    {
      s1: "fab",
      s2: "fa",
      budget: {
        writes: 2, aborts: 1, raises: 2, raisers: Set("r1", "r2"), routes: 1, crashes: 1,
        lapses: 1, failures: 1, callerStops: 1,
      },
    },
    // A floor-aware server beside an older one.
    {
      s1: "fab",
      s2: "old",
      budget: {
        writes: 2, aborts: 1, raises: 2, raisers: Set("r1", "r2"), routes: 1, crashes: 1,
        lapses: 1, failures: 1, callerStops: 1,
      },
    },
  )).* from "./floor"

  invariant raisedKeysQualified = everyRaisedKeyQualified
  invariant writersDeclareRaised = everyWriterDeclaresRaised
  invariant deploymentsDeclareRaised = everyDeploymentDeclaresRaised
  invariant raisesHadServingCapacity = not(capacityLost)

  temporal writersFinish = everyWriterFinishes
  temporal raisesEnd = everyRaiseEnds
  temporal reservationsClose = everyReservationCloses
  temporal servingResumes = servingKeepsResuming

  observation bothKeysRaised = raised == KEYS
  observation independentRaise = raised == Set("b")
  observation orphanedReservation = route.phase == "orphaned" and resvOpen and op.stage != "none"
  observation originalServesAfterFailedTarget = originalServesAgain
  observation raiseMeetsReservation = qualifiedRaiseMeetsReservation
}
