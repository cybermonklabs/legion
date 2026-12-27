package refs

type scopeRelations struct {
	documents string
	specs     string
}

func (r scopeRelations) heldDocument(id string) string {
	return `jsonb_populate_record(null::artifacts, ` + r.documents + ` -> (` + id + `)::text)`
}

func (r scopeRelations) documentJoin(join, alias, id, condition string) string {
	if condition != "" {
		condition = ` and ` + condition
	}
	if r.documents == "" {
		return join + ` artifacts ` + alias + ` on ` + alias + `.id = ` + id + condition
	}
	return join + ` lateral ` + r.heldDocument(id) + ` as ` + alias + ` on ` + alias + `.id is not null` + condition
}

func (r scopeRelations) documentFrom(alias, id string) string {
	if r.documents == "" {
		return `artifacts ` + alias + ` where ` + alias + `.id = ` + id
	}
	return r.heldDocument(id) + ` as ` + alias + ` where ` + alias + `.id is not null`
}

func (r scopeRelations) specID(issueKey string) string {
	if r.specs == "" {
		return `(select issue_spec.id from artifacts issue_spec where issue_spec.issue_key = ` + issueKey + ` and issue_spec.is_primary)`
	}
	return `(` + r.specs + ` ->> (` + issueKey + `))::uuid`
}

func (r scopeRelations) specJoin(join, spec, holder string) string {
	return r.documentJoin(join, spec, r.specID(holder+`.issue_key`), "")
}

func (r scopeRelations) commentOwnJoin() string {
	return `left join asks k on k.id = c.ask_id ` + r.specJoin("left join", "ks", "k")
}
