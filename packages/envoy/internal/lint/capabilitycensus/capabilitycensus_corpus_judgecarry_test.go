package capabilitycensus

var judgeCarryTable = corpusTable{
	statusAnswerers: frameStatusAnswerers,
	resultOnlyFuncs: frameResultOnlyFuncs,
	resultOnly:      frameResultOnly,
	contexts: map[string]corpusResult{
		"api.callerContext":      {reason: "it adds the caller's name, a plain string, which carries no refusal", code: "f042034d2ec1e6f7"},
		"api.movedCallerContext": {reason: "it adds the caller's name, a plain string, which carries no refusal", code: "0123456789abcdef"},
	},
	walk: map[string]corpusStop{
		"api.notifyWatchers": {kind: corpusDrops,
			reason: "the write drops it at notifyWatchers too: a refusal of the watch rule is only logged, and the write goes on"},
		"api.notifyFollowers": {kind: corpusDrops,
			reason: "the write drops it at notifyFollowers too: a refusal of the follow rule is only logged, and the write goes on"},
		"api.watchNotice.notify": {kind: corpusDrops,
			reason: "the write drops it at watchNotice.notify too: a refusal of the watch rule is only logged, and the write goes on"},
		"api.watchersLabel": {kind: corpusDrops,
			reason: "the write drops it at watchersLabel too: a refusal of the label rule is logged and answered empty, and the write goes on"},
		"api.heldWatchersLabel": {kind: corpusDrops,
			reason: "the write drops it at heldWatchersLabel too: a refusal of the label rule is logged and answered muted, and the write goes on"},
		"api.describedWatchersLabel": {kind: corpusDrops,
			reason: "the write drops it at describedWatchersLabel too: a refusal of the label rule is logged as text, and the write goes on"},
		"api.valuedWatchersLabel": {kind: corpusDrops,
			reason: "the write drops it at valuedWatchersLabel too: a refusal of the label rule is logged and answered empty, and the write goes on"},
	},
	carryHelpers: map[string]corpusResult{
		"api.claimAtCall": {reason: "it names the claim rule at-call where the claim cannot be read, and answers any other error as it stands", code: "c5b8f4abbd51afcc"},
		"api.ownerAtCall": {reason: "it answers the owner rule's error as it stands", code: "870572156ee7836d"},
		"api.movedAtCall": {reason: "it answers the error it is handed as it stands", code: "0123456789abcdef"},
	},
	joins: map[corpusSite]corpusResult{
		{"api.movedJoinedClaim", "errors.Join", 1}: {reason: "errStepUnplanned carries no code, so the join answers the claim rule's", code: "0123456789abcdef"},
	},
	rewrites: map[corpusSite]corpusResult{
		{"api.recoveredClaim", "(func() literal)", 1}: {reason: "the deferred literal sets the result only where the rule panicked", code: "0123456789abcdef"},
	},
	translations: map[corpusSite]corpusTranslation{
		{"api.laterProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "0b8bc79c2ea30997"},
		{"api.laterConditionProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "af5670fb0f1ef0d2"},
		{"api.laterArgumentProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "c63728d4a2df3965"},
		{"api.laterAssignedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "9d031af63e9fb97e"},
		{"api.laterReturnProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "8cdffe457985f004"},
		{"api.laterLoopProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "bbf411a422cc96c4"},
		{"api.laterDroppedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the judge runs next",
			later: "api.laterDroppedPlanMove", code: "29404301fb8d2ea5"},
		{"api.laterHeldProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "9cccdc5116ba03ca", holds: map[string]string{"api.laterHeldJudged": "0da7269b2cc9cdbe"}},
		{"api.heldBetweenProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "66320396410f4b37"},
		{"api.heldAddressedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next",
			later: "api.laterPlanMove", code: "85379509c82f7644"},
		{"api.heldFieldProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to heldMovePlan, which the judge runs next",
			later: "api.heldMovePlan", code: "e122e2d169e65d93"},
		{"api.heldProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next and " +
			"holds to the write's position", later: "api.laterPlanMove", code: "263d2be967e61919", holds: map[string]string{
			"api.heldJudged": "1c866997189a41b5", "api.heldWrite": "6e7b8857442daa25"}},
		{"api.heldFailureProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next " +
			"and holds to the write's position", later: "api.laterPlanMove", code: "5d814683324e1338", holds: map[string]string{
			"api.heldFailureJudged": "a85c85cbcf234efa", "api.heldFailureWrite": "148ee0c85c5f547c"}},
		{"api.reachProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "516eda5781fb8d0a", holds: map[string]string{
			"api.reachJudged": "1713313f4cd6bd36", "api.reachWrite": "890797bd88893ec0", "api.pinnedRefusal": "f2d04ebce7d4238f",
			"api.pinnedDeeper": "d8d67bf2f919c263", "api.pinnedLabelled": "11280855e79453b0"}},
		{"api.handProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "8e10c01542be7c71", holds: map[string]string{
			"api.handJudged": "fdb6b5e2484a0406", "api.handWrite": "b1c26b22b8230bb8", "api.newHandBasis": "67fa05c70af4965b"}, handed: map[string]HandOff{
			"api.handCheck": {Reason: "a corpus row of the judgecarry tree: handed ctx, a string and a basis newHandBasis makes",
				Builders: map[string]string{"api.newHandBasis": "67fa05c70af4965b"}}}},
		{"api.handInputProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "8c79c6789577ca09", holds: map[string]string{
			"api.handInputJudged": "39924b58ab825b5b", "api.handInputWrite": "0eca7071e59c94d9", "api.handBasisOf": "c40ba41bb61a1b78"},
			handed: map[string]HandOff{"api.handCheck": {Reason: "a corpus row of the judgecarry tree: its builder returns its input's pointer",
				Builders: map[string]string{"api.handBasisOf": "c40ba41bb61a1b78"}}}},
		{"api.handOperandProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "8a94ae756ec9c8fb", holds: map[string]string{
			"api.handOperandJudged": "366d3576342fedba", "api.handOperandWrite": "f74f29755509918f"}, handed: map[string]HandOff{
			"api.handMoveCheck": {Reason: "a corpus row of the judgecarry tree: handed the later call's own operand"}}},
		{"api.handReceiverProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "3057a9a14f78bbaf", holds: map[string]string{
			"api.handReceiverJudged": "3e691200521c87ca", "api.handReceiverWrite": "5272486bd16497a0"}, handed: map[string]HandOff{
			"api.pinnedMove.handOwnCheck": {Reason: "a corpus row of the judgecarry tree: its receiver is the later call's operand"}}},
		{"api.handWrittenProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "4820ea728eacbfbc", holds: map[string]string{
			"api.handWrittenJudged": "d7d27c1c53b5a584", "api.handWrittenWrite": "4cd39ebc58b53bc4", "api.newHandBasis": "67fa05c70af4965b"},
			handed: map[string]HandOff{"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the basis is written between its build and the hand-off",
				Builders: map[string]string{"api.newHandBasis": "67fa05c70af4965b"}}}},
		{"api.handPairedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "82a95b80fc447c71", holds: map[string]string{
			"api.handPairedJudged": "ce6694f887ceaaa7", "api.handPairedWrite": "760421681cac470f", "api.pairBasis": "7be83afa7b4e3fa7",
			"api.pairedBasis": "68880c1239533340"}, handed: map[string]HandOff{
			"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder takes its basis as one of two call results",
				Builders: map[string]string{"api.pairedBasis": "68880c1239533340"}}}},
		{"api.handRangedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "72d883bf213295a2", holds: map[string]string{
			"api.handRangedJudged": "3cb6f993c1deda3e", "api.handRangedWrite": "e5dc15470f1e1f3c", "api.rangedBasis": "be42112cc4c6eaca"},
			handed: map[string]HandOff{"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder takes its basis from what it ranges over",
				Builders: map[string]string{"api.rangedBasis": "be42112cc4c6eaca"}}}},
		{"api.handKeptProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "0ff8dc51793ea4cc", holds: map[string]string{
			"api.handKeptJudged": "096868c3319da662", "api.handKeptWrite": "add5f02c3feefdeb"}, handed: map[string]HandOff{
			"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder hands its basis to a method",
				Builders: map[string]string{"api.keptBasis": "d557239b5a4dace0"}}}},
		{"api.handNamedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "4ec9cbe55c7b983d", holds: map[string]string{
			"api.handNamedJudged": "9cd2033edda61123", "api.handNamedWrite": "533be1114e5264e7"}, handed: map[string]HandOff{
			"api.handCheck": {Reason: "a corpus row of the judgecarry tree: the builder takes a name, which holds no reference, as one of two call results",
				Builders: map[string]string{"api.namedBasis": "cec82c2c3e7db2ed"}}}},
		{"api.heldPinProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "c37cc86734ebfa90", holds: map[string]string{
			"api.heldPinJudged": "fd1c2eb5bf59fbc7", "api.heldPinWrite": "c54cc2cb734a3e44", "api.pinnedRefusal": "0123456789abcdef",
			"api.pinnedDeeper": "d8d67bf2f919c263"}},
		{"api.heldDeeperProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to pinnedPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.pinnedPlan", code: "ae52bffc7905ce83", holds: map[string]string{
			"api.heldDeeperJudged": "aa1ed51516368605", "api.heldDeeperWrite": "72192e20d18c93a4", "api.pinnedRefusal": "f2d04ebce7d4238f",
			"api.pinnedDeeper": "0123456789abcdef"}},
		{"api.tablesProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs next " +
			"and holds to the write's position", later: "api.tablesPlan", code: "04188ad2003691d9", holds: map[string]string{
			"api.tablesWrite": "581c7cbce643102a"}},
		{"api.tablesUnreadProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesPlan", code: "79c69e70ab5f2e17", holds: map[string]string{
			"api.tablesUnreadWrite": "7c4189f518b3c48a"}},
		{"api.tablesTwoProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesPlan", code: "83abc33d36eaf598", holds: map[string]string{
			"api.tablesTwoWrite": "2b47230d9f5f8d73"}},
		{"api.tablesSettleProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the write " +
			"makes after a statement the census cannot read, so the judge answers it at call time right after the probe through tablesAtCall, which " +
			"answers it at-call for each move with a key, and returns that at-call where the write plans", later: "api.tablesPlan",
			code: "dade7cca9cab6da7", holds: map[string]string{
				"api.tablesAtCallJudged": "d62f8659b51b58cd", "api.tablesSettleWrite": "21ea02bd6350a669", "api.tablesAtCall": "051e57be91d960a1"}},
		{"api.tablesDocsProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesPlan", code: "2b1883946742fa0c", holds: map[string]string{
			"api.tablesDocsWrite": "70dd57621fc3a718"}},
		{"api.tablesPausedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesPlan", code: "d994707d262be5ac", holds: map[string]string{
			"api.tablesPausedWrite": "e3d1e2cb731ac82c"}},
		{"api.tablesQuotedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesPlan", code: "e320f9f5777eb5d1", holds: map[string]string{
			"api.tablesQuotedWrite": "e1f95baf106a86b6"}},
		{"api.tablesViewProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesViewPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesViewPlan", code: "7c58d00e561438cb", holds: map[string]string{
			"api.tablesViewWrite": "f415f0188f25531e"}},
		{"api.tablesCopyProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesPlan", code: "1e966d05876b7fae", holds: map[string]string{
			"api.tablesCopyWrite": "77662d2d8c14c11e"}},
		{"api.tablesIntoProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge runs " +
			"next and holds to the write's position", later: "api.tablesPlan", code: "18b716dadf9ec961", holds: map[string]string{
			"api.tablesIntoWrite": "39eeec1598552a3e"}},
		{"api.tablesShadowProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesShadowPlan, which the judge " +
			"runs next and holds to the write's position", later: "api.tablesShadowPlan", code: "a85fe737cdeb94f9", holds: map[string]string{
			"api.tablesShadowWrite": "55047dd019917867"}},
		{"api.tablesNestedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesNestedPlan, which the judge " +
			"runs next and holds to the write's position", later: "api.tablesNestedPlan", code: "2efcaf26c3b7ab36", holds: map[string]string{
			"api.tablesNestedJudged": "303426b78615432d", "api.tablesNestedWrite": "5acd4f167ff641b3"}},
		{"api.tablesUnscannedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge " +
			"runs next and holds to the write's position", later: "api.tablesPlan", code: "dbab4d17364c810a", holds: map[string]string{
			"api.tablesUnscannedWrite": "839e41408881d53f"}},
		{"api.tablesKeyedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge " +
			"runs next and holds to the write's position", later: "api.tablesPlan", code: "8f4e318de09e6c64", holds: map[string]string{
			"api.tablesKeyedWrite": "ddd3932529270c72"}},
		{"api.tablesOracleProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the judge " +
			"runs next and holds to the write's position", later: "api.tablesPlan", code: "f54c3c4522fe4ba1", holds: map[string]string{
			"api.tablesOracleWrite": "ec26eb244a3a8434"}},
		{"api.tablesNeverProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesPlan, which the write " +
			"makes after a statement the census cannot read, so the judge answers it at call time right after the probe through tablesNeverAtCall, " +
			"whose code, as its pin holds it, answers it at-call for each move with a key", later: "api.tablesPlan", code: "7b1dccc0d37edd07",
			holds: map[string]string{
				"api.tablesNeverJudged": "0f4fad24e31cf11b", "api.tablesNeverWrite": "515b6b4b881fec67", "api.tablesNeverAtCall": "0123456789abcdef"}},
		{"api.tablesCountedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to tablesCountedPlan, which the " +
			"judge runs next and holds to the write's position", later: "api.tablesCountedPlan", code: "e1f507b0d7573bc5", holds: map[string]string{
			"api.tablesCountedJudged": "f1a66b701c212798", "api.tablesCountedWrite": "1b31d0b919a62c06"}},
		{"api.heldEarlyProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterPlanMove, which the judge runs next " +
			"and holds to the write's position", later: "api.laterPlanMove", code: "f6ce27b54c453a94", holds: map[string]string{
			"api.heldEarlyJudged": "54bde6d1d5d2bd0d"}},
		{"api.heldReassignedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
			"judge runs next", later: "api.laterDroppedPlanMove", code: "7f812b26990619c5"},
		{"api.heldUnreturnedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
			"judge runs next", later: "api.laterDroppedPlanMove", code: "7f74679b8f229ab5"},
		{"api.heldBranchProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
			"judge runs next", later: "api.laterDroppedPlanMove", code: "f5812e024b53b83d"},
		{"api.heldAllowedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make leaves its answer to laterDroppedPlanMove, which the " +
			"judge runs next", later: "api.laterDroppedPlanMove", code: "47a1e738d888b7ca"},
		{"api.labelsOfMerge", "api.labelsCapRefusal", 1}: {reason: "the cap only decides here whether the merge is written; the judge refuses it later, through labelsMergeRefused",
			later: "api.labelsMergeRefused", code: "b20dfb2c46f6fa95"},
		{"api.pinnedProbe", "err != nil || !equal", 1}: {reason: "a plan the probe cannot make answers no refusal of the probe; a move that is not between equal neighbours has none",
			code: "189bb094ac945ae5"},
		{"carrystore.Span", "err != nil", 1}: {reason: "carryunits.Offset answers a plain error, which carries no refusal, and Span answers ErrHeld in its place",
			code: "a0c81513775cebf7"},
		{"carrystore.Skip", "carryunits.Offset", 1}: {reason: "carryunits.Offset answers a plain error, which carries no refusal, and only for an empty body, " +
			"which Skip refuses before the call", code: "eb3405ceeb3951dd"},
	},
	results: map[corpusSite]corpusResult{
		{"api.closureJudged", "api.laterRefusal", 1}: {reason: "the function laterRefusal answers is called at once, and its error returned", code: "da20146ad49990b0"},
		{"api.pinnedMoveChecked", "api.planMove", 1}: {reason: "the plan's conflict is returned after the plan's error", code: "724ae6dc8e034273"},
	},
	atCalls: map[corpusSite][]string{
		{"api.claimAtCall", "ruleAtCallOf", 1}:               {"api.claimRefusal"},
		{"api.askedAtCall", "ruleAtCallOf", 1}:               {"api.askedAboveRefusal"},
		{"api.server.judgeHeldAtCall", "ruleAtCallOf", 1}:    {"api.heldClaimRefusal"},
		{"api.server.judgeDroppedAtCall", "ruleAtCallOf", 1}: {"api.droppedAnchorRefusal"},
		{"api.tablesAtCall", "ruleAtCallOf", 1}:              {"api.laterMapper"},
		{"api.tablesNeverAtCall", "ruleAtCallOf", 1}:         {"api.laterMapper"},
	},
	atCallReasons: map[string]string{
		"api.claimRefusal":         "a corpus rule of the judgecarry tree",
		"api.askedAboveRefusal":    "a corpus rule of the judgecarry tree",
		"api.heldClaimRefusal":     "a corpus rule of the judgecarry tree",
		"api.droppedAnchorRefusal": "a corpus rule of the judgecarry tree",
		"api.laterMapper":          "a corpus rule of the judgecarry tree",
	},
	views: map[string][]string{"moves_view": nil},
	sites: map[string]map[string]corpusCount{
		"api.server.handleContexts": {"": {count: 2, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
	},
}
