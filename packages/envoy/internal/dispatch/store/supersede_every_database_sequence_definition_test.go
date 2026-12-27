package store

func supersedeSequenceDefinitionCases() []supersedeCraftedCase {
	files, entries := supersedePair()
	files["0001_rows.up.sql"] += " create sequence reader_draw;"
	files["0003_new.up.sql"] += " alter sequence reader_draw increment by 2;"
	return []supersedeCraftedCase{{
		name: "an unlisted sequence increment change fails retention", files: files, entries: entries,
		tests: map[string]supersedeTest{"0003_new.up.sql": supersedePairProof()},
		want:  []string{"retention", "0002_old.up.sql", "0003_new.up.sql", "relation public.reader_draw"},
	}}
}
