package deliveryrank

import "github.com/sjawhar/envoy/internal/dispatch/model"

// CutoverActor is Dispatch's own system actor of the project.updated events the delivery-rank
// cutover appends (api.DeliveryRankCutover): the moment from which Dispatch ranks by the one rule
// and a process of the release before, which ranked each project by its own setting, answers no
// decision.
var CutoverActor = model.Actor{Kind: "system", ID: "delivery-rank-cutover"}

// CutoverSummary names the one rule in the human-readable summary of each envelope the outbox
// publishes for a cutover event (outbox's payload summary).
const CutoverSummary = "delivery rank: one board order across projects"
