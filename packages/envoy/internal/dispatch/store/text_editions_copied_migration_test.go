package store

import "testing"

const (
	textEditionsCopiedVersion = 20270102082900

	editionsCompared = `update table_copies set copied_at = now(), compared_at = now(), place = '{"stage": "edition-numbers"}' where copy = 'text_editions'`
)

func TestThePartsAreReadOnlyAfterTheCopyOfTheEditionsHasEnded(t *testing.T) {
	t.Parallel()
	const (
		text        = `'00000000-0000-4000-8000-000000000001'`
		ofAComment  = `insert into comment_block_state (comment_id) values (` + text + `)`
		ofAQuestion = `insert into ask_block_state (ask_id) values (` + text + `)`
		open        = `; insert into table_copy_open (copy, kind, id, why, detail) values ('text_editions', 'comment', ` + text + `, `
		refusal     = "nothing shows that text_editions holds every edition"
	)
	for _, row := range []struct {
		name, holds, then, ended, refusal string
	}{
		{name: "no part and no copy"},
		{name: "the parts of a comment", holds: ofAComment, ended: editionsCompared, refusal: refusal},
		{name: "the parts of a question", holds: ofAQuestion, ended: editionsCompared, refusal: refusal},
		{
			name:    "a copy that nobody compared",
			holds:   ofAComment,
			then:    `update table_copies set copied_at = now(), place = '{"stage": "edition-numbers"}' where copy = 'text_editions'`,
			ended:   editionsCompared,
			refusal: refusal,
		},
		{
			name:    "a comparison that did not read the numbers",
			holds:   ofAComment,
			then:    `update table_copies set copied_at = now(), compared_at = now() where copy = 'text_editions'`,
			ended:   editionsCompared,
			refusal: refusal,
		},
		{
			name:    "a text that the copy cannot build",
			holds:   ofAComment,
			then:    editionsCompared + open + `'failed', 'data_exception')`,
			ended:   `delete from table_copy_open`,
			refusal: refusal,
		},
		{
			name:    "a text that differs",
			holds:   ofAComment,
			then:    editionsCompared + open + `'differs', 'part_from')`,
			ended:   `delete from table_copy_open`,
			refusal: refusal,
		},
		{name: "a text that waits for the job", holds: ofAComment, then: editionsCompared + open + `'to_build', 'commit')`},
		{name: "a copy that was compared", holds: ofAComment, then: editionsCompared},
		{name: "a copy that has gone", holds: ofAComment, then: `update table_copies set ended_at = now() where copy = 'text_editions'`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			migratesOnlyOnceEnded(t, textEditionsCopiedVersion, []string{row.holds, row.then}, row.refusal, row.ended)
		})
	}
}
