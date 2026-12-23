package store

import (
	"strconv"
	"strings"
)

type StorageIdentity struct {
	Tables      []string
	Triggers    []StorageTrigger
	Functions   []string
	Definitions []string
	Parts       []string
}

type StorageTrigger struct {
	Table, Name string
}

func (s StorageIdentity) SQL() string {
	arms := make([]string, 0, 4+len(s.Parts))
	if len(s.Tables) > 0 {
		arms = append(arms, `select case when c.relfilenode = pg_relation_filenode(c.oid) and c.relpersistence = 'p'
			then concat_ws(' ', 'table', c.relname, c.oid, c.relfilenode) end as part
		from unnest(array[`+QuoteLiterals(s.Tables)+`]) as kept(name)
		join pg_class c on c.oid = to_regclass(kept.name)`)
	}
	if len(s.Triggers) > 0 {
		values := make([]string, len(s.Triggers))
		for i, trigger := range s.Triggers {
			values[i] = `(` + QuoteLiterals([]string{trigger.Table, trigger.Name}) + `)`
		}
		arms = append(arms, `select concat_ws(' ', 'trigger', t.tgname, t.oid, t.xmin, p.oid, p.xmin)
		from (values `+strings.Join(values, ", ")+`) as kept(rel, name)
		join pg_trigger t on t.tgrelid = to_regclass(kept.rel) and t.tgname = kept.name and t.tgenabled = 'A'
		join pg_proc p on p.oid = t.tgfoid`)
	}
	if len(s.Functions) > 0 {
		arms = append(arms, `select concat_ws(' ', 'function', p.proname, p.oid, p.xmin)
		from unnest(array[`+QuoteLiterals(s.Functions)+`]) as kept(signature)
		join pg_proc p on p.oid = to_regprocedure(kept.signature)`)
	}
	if len(s.Definitions) > 0 {
		arms = append(arms, `select concat_ws(' ', 'definition', p.proname, p.oid, p.xmin, md5(pg_get_functiondef(p.oid)))
		from unnest(array[`+QuoteLiterals(s.Definitions)+`]) as kept(signature)
		join pg_proc p on p.oid = to_regprocedure(kept.signature)`)
	}
	arms = append(arms, s.Parts...)
	want := len(s.Tables) + len(s.Triggers) + len(s.Functions) + len(s.Definitions) + len(s.Parts)
	return `coalesce((
	select case when count(part) = ` + strconv.Itoa(want) + ` then md5(string_agg(part, ',' order by part)) end
	from (
		` + strings.Join(arms, "\n\t\tunion all\n\t\t") + `
	) as storage
), '')`
}
