package store

import "testing"

func TestCachedStampKeepsEveryMatchingSourceRow(t *testing.T) {
	database := openTestStore(t)
	classes := RowSecurityList{
		"cache_many_sources": {Class: RowSecurityOwned, Reader: true, KeyOrder: []string{"id"}, LockOrder: 100},
		"cache_many_children": {Class: RowSecurityLink, EachTarget: true, Reader: true, KeyOrder: []string{"id"}, LockOrder: 200,
			Parents: from{rowOf("cache_many_sources", "p.group_id = t.group_id")},
			Targets: from{rowOf("cache_many_sources", "p.group_id = t.group_id")}},
	}
	changeRow(t, database, `create table cache_many_sources (id integer primary key, group_id integer, project_key text, owner text, parties text[], reader_person text)`)
	changeRow(t, database, `create table cache_many_children (id integer primary key, group_id integer)`)
	statements, err := rowSecuritySQL(classes, []string{"cache_many_sources", "cache_many_children"})
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"cache_many_sources", "cache_many_children"} {
		changeRow(t, database, statements.Columns[table])
	}
	stamp, err := classes.stampSQL("cache_many_children")
	if err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, stamp)
	changeRow(t, database, `insert into cache_many_sources (id,group_id,project_key,owner,parties,reader_person) values
		(1,1,'ALPHA',null,null,null),(2,1,'BETA',null,null,null),
		(3,2,null,'person:a','{person:a,person:shared}','a'),
		(4,2,null,'person:b','{person:b,person:shared}','b')`)
	changeRow(t, database, `insert into cache_many_children (id,group_id) values (1,1),(2,2)`)
	for _, row := range []struct {
		id   int
		want string
	}{
		{1, `{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"]}`},
		{2, `{"target_owner_required":true,"target_parties":[],"reader_person":""}`},
	} {
		requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from cache_many_children t where id=$1`, row.id), row.want)
	}
	expected, err := RowSecurityExpectedKeys(classes, "cache_many_children")
	if err != nil {
		t.Fatal(err)
	}
	var wrong int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from cache_many_children t cross join lateral (`+expected+`) k
		where (t.project_key,t.owner,t.parties,t.target_project_keys,t.target_owner_required,t.target_parties,t.reader_person)
		is distinct from (k.key_project_key,k.key_owner,k.key_parties,k.key_target_project_keys,k.key_target_owner_required,k.key_target_parties,k.key_reader_person)`).Scan(&wrong); err != nil {
		t.Fatal(err)
	}
	if wrong != 0 {
		t.Fatalf("%d multirow children disagree with the canonical query", wrong)
	}
}
