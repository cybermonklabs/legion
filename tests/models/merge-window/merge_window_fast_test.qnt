/// The guard of the fast instances' literal starts (README, "Literal starts"): each literal of
/// merge_window_fast_starts.qnt, which a fast module's `init` assigns, equals `W::startState(<facts>, List())` for that
/// module's facts. A case fails when a literal differs from the start it stands for, after a change of merge_window's
/// records, its verdict or a fast scenario's facts: run generate_fast_starts.py then, and never edit a literal by hand.
/// A fast module's own instance `W` is not visible to a module that imports it, so each instance here takes the
/// requests and heads of the fast module it stands for; a start computed on other requests or heads differs too.
module merge_window_fast_test {
  import merge_window(PRS = Set(2, 4), HEADS = Set(2, 4)) as HolderW from "./merge_window"
  import merge_window(PRS = Set(2, 3, 4), HEADS = Set(2, 3, 4)) as TopW from "./merge_window"
  import merge_window(PRS = Set(1, 2), HEADS = Set(1, 2)) as OrderW from "./merge_window"
  import merge_window_fast_holder as Holder from "./merge_window_fast"
  import merge_window_fast_top as Top from "./merge_window_fast"
  import merge_window_fast_order as Order from "./merge_window_fast"
  import merge_window_fast_starts.* from "./merge_window_fast_starts"

  run failedHolderStartTest = assert(failedHolderStart == HolderW::startState(Holder::failedHolderFacts, List()))
  run sharedHeadStartTest = assert(sharedHeadStart == TopW::startState(Top::sharedHeadFacts, List()))
  run stackRankStartTest = assert(stackRankStart == TopW::startState(Top::stackRankFacts, List()))
  run sharedLayerStartTest = assert(sharedLayerStart == TopW::startState(Top::sharedLayerFacts, List()))
  run orderReleaseStartTest = assert(orderReleaseStart == OrderW::startState(Order::orderReleaseFacts, List()))
}
