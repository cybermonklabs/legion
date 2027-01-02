// -*- mode: Bluespec; -*-
// The search of each model way-a-refusal-<number> in tests/models/manifest.json: where it starts, how it goes on, and
// what holds at each step.
module way_a_refusal_checks {
  import wayA as m from "./way_a"
  action init: bool = nondet p = Set("unloadable", "agedOut", "behindList", "badEntry", "listEnds", "rights",
    "noQuorum").oneOf() m::initProfile(p)
  action step: bool = m::systemStep
  val AtLeastOnce: bool = m::AtLeastOnce
  val Order: bool = m::Order
  val NoGapForStoredMessage: bool = m::NoGapForStoredMessage
  val NoRepeat: bool = m::NoRepeat
  val NumberCurrent: bool = m::NumberCurrent
  val ChainIntact: bool = m::ChainIntact
  val MailGoesOn: bool = m::MailGoesOn
  val WalkBackComplete: bool = m::WalkBackComplete
  val LostEndSigned: bool = m::LostEndSigned
  val SignOnlyAfterLoss: bool = m::SignOnlyAfterLoss
  val GapEntryFirst: bool = m::GapEntryFirst
  val ServiceGapFirst: bool = m::ServiceGapFirst
  val RecordKeepsGap: bool = m::RecordKeepsGap
  val GapOnce: bool = m::GapOnce
  val GapNotForLoss: bool = m::GapNotForLoss
  val LossTold: bool = m::LossTold
  val RowTakenNamesOwnList: bool = m::RowTakenNamesOwnList
  val CleanRowStands: bool = m::CleanRowStands
  val OnlyNewOwnerTellsRowLost: bool = m::OnlyNewOwnerTellsRowLost
}
