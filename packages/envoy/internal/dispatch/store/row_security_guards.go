package store

import (
	"fmt"
	"slices"
	"strings"
)

func (l RowSecurityList) ownerGuardRows(name string, copied bool) (string, error) {
	table := l[name]
	var rows []string
	for _, parent := range table.Targets {
		if parent.Copy != copied {
			continue
		}
		above, found := l[parent.Table]
		if !found {
			return "", fmt.Errorf("%s has unknown target %s", name, parent.Table)
		}
		if above.Unkeyed {
			continue
		}
		if parent.Column != "" {
			rows = append(rows, "select p.previous_parties as parties from public."+parent.Table+" p where "+parent.On+" and p."+parent.Column+" is null and p.previous_parties is not null")
			continue
		}
		if parent.Second {
			if above.HasTargets() {
				rows = append(rows, "select p.target_parties as parties from public."+parent.Table+" p where "+parent.On+" and p.target_owner_required")
			}
		} else if l.HoldsOwner(parent.Table) {
			rows = append(rows, "select p."+above.PartiesColumn()+" as parties from public."+parent.Table+" p where "+parent.On+" and p."+above.KeyColumn()+" is null and p.owner is not null")
		}
		if above.Reader {
			rows = append(rows, "select array['person:' || p.reader_person] as parties from public."+parent.Table+" p where "+parent.On+" and p.reader_person is not null")
		}
	}
	if len(rows) == 0 {
		return "select null::text[] as parties where false", nil
	}
	return strings.Join(rows, " union all "), nil
}

func ownerIntersection(rows string) string {
	return `array(select person from (select distinct unnest(parties) as person from (`+rows+`) source) candidates
		where not exists (select from (`+rows+`) required where not coalesce(candidates.person = any(required.parties), false)) order by person)`
}

func (l RowSecurityList) ownerGuard(name string, copying bool) (required, parties string, err error) {
	live, err := l.ownerGuardRows(name, false)
	if err != nil {
		return "", "", err
	}
	copied := "select t.copied_parties as parties where t.copied_owner_required"
	if !copying {
		source, err := l.ownerGuardRows(name, true)
		if err != nil {
			return "", "", err
		}
		copied += " union all select parties from ("+source+") source where t.copied_owner_required is null or array_position(t.copied_project_keys, null) is not null"
	}
	rows := live+" union all "+copied
	return "exists(select from ("+rows+") required)", ownerIntersection(rows), nil
}

func (l RowSecurityList) readerRows(name string, copied bool) string {
	var readers []string
	for _, parent := range slices.Concat(l[name].Parents, l[name].Targets) {
		above := l[parent.Table]
		if parent.Copy == copied && parent.Column == "" && above.Reader && !above.Unkeyed {
			readers = append(readers, "select p.reader_person as person from public."+parent.Table+" p where "+parent.On+" and p.reader_person is not null")
		}
	}
	if len(readers) == 0 {
		return "select null::text as person where false"
	}
	return strings.Join(readers, " union all ")
}

func (l RowSecurityList) readerOfRow(name string, copying bool) string {
	readers := []string{l.readerRows(name, false), "select unnest(t.copied_reader_people) as person"}
	if !copying {
		pending := "t.copied_reader_people is null"
		if l[name].HasTargets() {
			pending += " or array_position(t.copied_project_keys, null) is not null"
		}
		readers = append(readers, "select person from ("+l.readerRows(name, true)+") source where "+pending)
	}
	if name == "asks" || name == "comments" {
		kind := "ask"
		if name == "comments" {
			kind = "comment"
		}
		readers = append(readers, "select t.reader_person as person where t.reader_person is not null",
			"select coalesce(nullif(public.user_threads_login(p.made_by ->> 'owner'), ''), case when p.made_by ->> 'kind' = 'user' then public.user_threads_login(p.made_by ->> 'id') end, '') as person from public.graph_nodes p where p.kind = '"+kind+"' and p.id = t.id::text and p.visibility = 'author'")
	}
	return "(select case when count(distinct person) > 1 then '' else min(person) end from ("+strings.Join(readers, " union all ")+") readers)"
}

func (l RowSecurityList) copiedSourcesReady(name string) string {
	return l.sourcesReady(slices.Concat(l[name].Parents, l[name].Targets), true)
}

func (l RowSecurityList) liveTargetsReady(name string) string {
	return l.sourcesReady(l[name].Targets, false)
}

func (l RowSecurityList) sourcesReady(parents []RowSecurityParent, copied bool) string {
	var ready []string
	for _, parent := range parents {
		above := l[parent.Table]
		if parent.Copy != copied || parent.Column != "" || above.Unkeyed || !above.Keyed() || len(above.CustomKeyColumns) != 0 {
			continue
		}
		unfilled := "p."+above.KeyColumn()+" is null"
		if l.HoldsOwner(parent.Table) {
			unfilled += " and p.owner is null"
		}
		if above.HasTargets() {
			unfilled = "("+unfilled+") or p."+above.TargetColumn()+" is null"
		}
		ready = append(ready, "not exists (select from public."+parent.Table+" p where ("+parent.On+") and ("+unfilled+"))")
	}
	if len(ready) == 0 {
		return "true"
	}
	return strings.Join(ready, " and ")
}
