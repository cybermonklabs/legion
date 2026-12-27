package docs

//itemwriters:exempt ["anchor_blocks.go", "backfillAnchorBlock", "the row's owner lock, taken in the row's own transaction before the row is read (refs.LockItemOwner)"]
//itemwriters:exempt ["anchor_refresh.go", "refreshAnchors", "the document's owner lock, which the version write that calls it holds (lockArtifactOwner, writeVersionTx)"]
//itemwriters:exempt ["approval_ask.go", "rewriteApprovalAsk", "the document's owner lock, held by the version write that moves the request, by the reopen that follows a closed issue's versions or by the route that hands it back (lockArtifactOwner, api's lockIssue, requireOpenOwner)"]
//itemwriters:exempt ["ask_blocks.go", "createAskBlock", "the document's owner lock, which settlement holds (lockArtifactOwner)"]
//itemwriters:exempt ["ask_blocks.go", "reconcileAskBlocks", "the document's owner lock, which settlement holds (lockArtifactOwner)"]
//itemwriters:exempt ["decided_wording.go", "restoreWordings", "the ask's owner lock, taken by the leased pass (restoreDecidedWording) or held by the document settlement (restoreDocumentDecidedWordings, lockArtifactOwner)"]
//itemwriters:exempt ["decision_restore.go", "moveRows", "the issue's owner lock, which the decisions step's restore takes first in the transaction it opens (restoreIssueDecisions, lockArtifactOwner)"]
