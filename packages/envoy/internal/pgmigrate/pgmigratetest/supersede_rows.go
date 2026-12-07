package pgmigratetest

// SupersedeRowsMarker is created only by L and removed by N. A rollback test can
// look for it to detect a release running L's text after that migration was skipped.
const SupersedeRowsMarker = "supersede_rows_marker"

// SupersedeRowsFiles supplies the same SQL fixture to the every-database and
// two-build rollback tests. Each argument is a forward migration filename, so
// callers can choose versions above the real set without changing the SQL or rows.
// Before creates the table whose rows carry inline keys; L copies the keys into supersede_old_keys.
// N supersedes L, copies either old form into supersede_new_keys and clears inline keys.
// Keeping the inline column nullable lets an L-only rollback execute L if its skip
// row is lost: the marker exposes that mistake without a missing-column boot failure.
func SupersedeRowsFiles(beforeName, landedName, supersedingName string) map[string]string {
	const before = `create table supersede_rows (
    id text primary key,
    contents text not null,
    key text not null
);
`
	const landed = `create table supersede_rows_marker (id integer);
create table supersede_old_keys (
    id text primary key references supersede_rows (id),
    key text not null unique
);
insert into supersede_old_keys (id, key) select id, key from supersede_rows where key is not null;
alter table supersede_rows alter column key drop not null;
`
	const superseding = `create table supersede_new_keys (
    id text primary key references supersede_rows (id),
    key text not null unique
);
do $$
begin
    if to_regclass('supersede_old_keys') is not null then
        execute 'insert into supersede_new_keys (id, key) select id, key from supersede_old_keys';
    else
        execute 'insert into supersede_new_keys (id, key) select id, key from supersede_rows where key is not null';
    end if;
end
$$;
drop table if exists supersede_old_keys;
alter table supersede_rows alter column key drop not null;
update supersede_rows set key = null where key is not null;
drop table if exists supersede_rows_marker;
`
	return map[string]string{
		beforeName:      before,
		landedName:      landed,
		supersedingName: "-- pgmigrate:supersedes " + identity(landedName, landed).String() + "\n" + superseding,
	}
}

// supersedeRowsValues names the logical rows all three histories hold. Their
// contents and keys are fixed, not defaults whose values differ between runs.
const supersedeRowsValues = `values
    ('amber', 'contents of amber', 'request-amber'),
    ('birch', 'contents of birch', 'request-birch'),
    ('cedar', 'contents of cedar', 'request-cedar')`

// SupersedeRowsSeedBefore writes the logical rows in the form before L.
const SupersedeRowsSeedBefore = `insert into supersede_rows (id, contents, key) ` + supersedeRowsValues

// SupersedeRowsSeedLanded writes those same rows in L's form, after L applied.
const SupersedeRowsSeedLanded = `with seed (id, contents, key) as (` + supersedeRowsValues + `),
seeded as (insert into supersede_rows (id, contents) select id, contents from seed returning id)
insert into supersede_old_keys (id, key) select id, key from seed join seeded using (id)`

// SupersedeRowsSeedNew writes those same rows in N's form, after a fresh migrate.
const SupersedeRowsSeedNew = `with seed (id, contents, key) as (` + supersedeRowsValues + `),
seeded as (insert into supersede_rows (id, contents) select id, contents from seed returning id)
insert into supersede_new_keys (id, key) select id, key from seed join seeded using (id)`

// SupersedeRowsCheck returns every named row, its expected contents and key, then
// its actual contents and key (nullable). Starting from the expected rows and
// joining both tables separately exposes a missing row or key rather than losing
// it to an inner join. Callers assert and log every returned row by its id.
const SupersedeRowsCheck = `with seed (id, contents, key) as (` + supersedeRowsValues + `)
select seed.id, seed.contents, seed.key, rows.contents, keys.key
from seed left join supersede_rows rows on rows.id = seed.id
left join supersede_new_keys keys on keys.id = seed.id
order by seed.id`
