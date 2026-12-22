package docs

// anchorRead is one statement this package runs to find a document's anchored asks or comments:
// the function that owns it, its text, the indexes every scan of it must use, and whether its
// rows come back in an order the statement itself fixes. Both tests below are a walk over this
// one list, so a read added to the package is added here once and is then held to its index and
// to main's rows alike.
type anchorRead struct {
	name    string
	query   string
	oracle  string
	indexes []string
	ordered bool
}

// mainOpenAnchoredAsksQuery and the five oracles below it are the statements main runs, copied
// from main as literals rather than built from this package's own helpers: built from the
// helpers, an edit to a helper would move the oracle and the read together and the comparison
// would pass whatever either said. Each is the read before this change added the uuid
// comparison that its table's anchor index carries. The last two keep main's `for share` and
// their own names: this change dropped that lock from them, the caller holding the document
// owner's lock instead (checkTableAnchorRows), and a row lock changes no row a read returns,
// so each of them still returns exactly main's rows.
const (
	mainOpenAnchoredAsksQuery = `
		select id::text, anchor, 'dispatchAsk'
		from asks
		where anchor is not null and anchor->>'artifact_id' = $1 and state = 'open'
		order by created_at, id
	`
	mainOpenAnchoredCommentsQuery = `
		select id::text, anchor, case when suggestion is null then 'proofComment' else 'proofSuggestion' end
		from comments
		where anchor is not null and anchor->>'artifact_id' = $1 and not resolved
		order by created_at, id
	`
	mainTableAnchorRecordsQuery = `
		select anchor->>'mark_id' from asks
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
		union
		select anchor->>'mark_id' from comments
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
	`
	mainActiveTableAnchorsQuery = `
		select 'ask', id::text, anchor->>'mark_id'
		from asks
		where anchor->>'artifact_id' = $1 and state = 'open' and anchor->>'mark_id' = any($2::text[])
		union all
		select 'comment', id::text, anchor->>'mark_id'
		from comments
		where anchor->>'artifact_id' = $1 and not resolved and anchor->>'mark_id' = any($2::text[])
		order by 1, 2
	`
	mainLockTableAskAnchorsQuery = `
		select id::text, anchor->>'mark_id', state
		from asks
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
		for share
	`
	mainLockTableCommentAnchorsQuery = `
		select id::text, anchor->>'mark_id', resolved
		from comments
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
		for share
	`
)

// anchorReads is every read of this package that finds a document's rows by its anchor, with the
// statement main ran for each. recordedAskMarksQuery and recordedCommentMarksQuery are left out:
// each compares the uuid expression already, and TestRecordedMarkRefsReadsThroughTheAnchorIndexes
// holds them to their indexes.
func anchorReads() []anchorRead {
	return []anchorRead{
		{
			name:    "openAnchoredMarks asks",
			query:   openAnchoredMarksQuery(asksAnchorTarget),
			oracle:  mainOpenAnchoredAsksQuery,
			indexes: []string{asksAnchorTarget.index},
			ordered: true,
		},
		{
			name:    "openAnchoredMarks comments",
			query:   openAnchoredMarksQuery(commentsAnchorTarget),
			oracle:  mainOpenAnchoredCommentsQuery,
			indexes: []string{commentsAnchorTarget.index},
			ordered: true,
		},
		{
			name:    "rejectUnindexedTableMarks",
			query:   tableAnchorRecordsQuery,
			oracle:  mainTableAnchorRecordsQuery,
			indexes: []string{asksAnchorTarget.index, commentsAnchorTarget.index},
		},
		{
			name:    "rejectLiveTableAnchors",
			query:   activeTableAnchorsQuery,
			oracle:  mainActiveTableAnchorsQuery,
			indexes: []string{asksAnchorTarget.index, commentsAnchorTarget.index},
			ordered: true,
		},
		{
			name:    "checkTableAnchorRows asks",
			query:   tableAskAnchorsQuery,
			oracle:  mainLockTableAskAnchorsQuery,
			indexes: []string{asksAnchorTarget.index},
		},
		{
			name:    "checkTableAnchorRows comments",
			query:   tableCommentAnchorsQuery,
			oracle:  mainLockTableCommentAnchorsQuery,
			indexes: []string{commentsAnchorTarget.index},
		},
	}
}

