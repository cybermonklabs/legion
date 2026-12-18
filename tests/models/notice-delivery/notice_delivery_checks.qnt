// -*- mode: Bluespec; -*-
/// The instances of notice_delivery that the checks run. The ci depth keeps each planted fault's
/// counterexample in reach: two changes of the role's holder, no change of the controller, and two
/// losses (the dedupe fault needs a lost answer and a failed forward). The deep depth adds churn,
/// controller changes and a pause.
module notice_delivery_ci {
  import notice_delivery(BUDGET = { churn: 2, ctrl: 0, losses: 2 }) as M from "./notice_delivery"
  action init = M::init
  action step = M::step
  val reachesSomeone = M::reachesSomeone
  val exactlyOnePair = M::exactlyOnePair
  val reachedMeansTaken = M::reachedMeansTaken
  observation keptCopyTaken = M::keptCopyTaken
  observation fellBackWithoutLetter = M::fellBackWithoutLetter
  observation lateLetterIgnored = M::lateLetterIgnored
  observation deliveredOnRepublish = M::deliveredOnRepublish
  observation takenAndEscalated = M::takenAndEscalated
}

module notice_delivery_deep {
  import notice_delivery(BUDGET = { churn: 3, ctrl: 2, losses: 2 }) as M from "./notice_delivery"
  action init = M::init
  action step = M::step
  val reachesSomeone = M::reachesSomeone
  val exactlyOnePair = M::exactlyOnePair
  val reachedMeansTaken = M::reachedMeansTaken
  observation keptCopyTaken = M::keptCopyTaken
  observation fellBackWithoutLetter = M::fellBackWithoutLetter
  observation lateLetterIgnored = M::lateLetterIgnored
  observation deliveredOnRepublish = M::deliveredOnRepublish
  observation takenAndEscalated = M::takenAndEscalated
}
