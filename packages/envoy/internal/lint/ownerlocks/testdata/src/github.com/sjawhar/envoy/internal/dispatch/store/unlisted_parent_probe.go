package store

type Store struct{}

func (s *Store) unlistedParentProbe(query func(string, ...any)) {
	query("  perform 1 from public.artifacts source where source.id = $1 for key share;\n  -- bump:probe") // want `^ownerlocks: the statement in Store\.unlistedParentProbe takes a row lock on`
}
