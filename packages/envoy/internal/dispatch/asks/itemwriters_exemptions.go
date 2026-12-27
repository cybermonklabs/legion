package asks

//itemwriters:exempt ["settle.go", "Queue", "the ask's owner lock, which every caller holds before it plans the change (asks.PlanSettle, docs.Ledger.PlanSettle): the answer route (transitionAskTx, requireOpenOwner), an ask's resolution (docs.WriteAskResolution), the reopen's restore (docs.WriteRestoredAsks, under api's lockIssue), the approval carry and settlement's restore of a retracted ask (lockArtifactOwner), and the seed's delivery batch (cmd/dispatch-seed's writeDeliveries, store.LockOwners)"]
