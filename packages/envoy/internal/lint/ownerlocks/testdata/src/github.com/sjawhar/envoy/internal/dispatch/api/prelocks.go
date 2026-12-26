package api

const lockedInOrder = `order by e.kind, e.id for no key update of e`

const staleLock = `with stale as (select i.key from issues i), locked as materialized (select e.id from stale join embeddings e on e.id = stale.key ` + lockedInOrder + `) update embeddings e set title = '' from locked where e.id = locked.id`

func textHash(text string) string {
	return "encode(sha256(convert_to(" + text + ", 'UTF8')), 'hex')"
}

func tableFor(table string) string {
	if table == "" {
		return "issues"
	}
	return table
}

var issueTexts = `select s.id, ` + textHash("s.text") + ` as hash from (select i.key as id, i.title as text from issues i) s`

var repairTexts = `with stale as (select e.kind, e.id, item.hash from (` + issueTexts + `) item join embeddings e on e.id = item.id), locked as materialized (select e.kind, e.id, stale.hash from stale join embeddings e on e.kind = stale.kind and e.id = stale.id ` + lockedInOrder + `) update embeddings e set content_hash = locked.hash from locked where e.kind = locked.kind and e.id = locked.id`

var lockedTexts = `select ` + textHash("i.title") + ` from issues i for share of i` // want `^ownerlocks: the statement in lockedTexts takes a row lock on`

var branchedLock = `select e.id from embeddings e where exists (select from ` + tableFor("issues") + `) for share of e` // want `^ownerlocks: the statement in branchedLock takes a row lock on`

var rewrittenLock = staleLock // want `^ownerlocks: the statement in rewrittenLock takes a row lock on`

var addressedLock = staleLock // want `^ownerlocks: the statement in addressedLock takes a row lock on`

var ExportedLock = staleLock // want `^ownerlocks: the statement in ExportedLock takes a row lock on`

func sentLocks(query func(string, ...any)) {
	query(repairTexts)
	query(lockedTexts)  // want `^ownerlocks: the statement in sentLocks takes a row lock on`
	query(ExportedLock) // want `^ownerlocks: the statement in sentLocks takes a row lock on`
}

func rewriteLock(query func(string, ...any), other string) {
	query(rewrittenLock) // want `^ownerlocks: the statement in rewriteLock takes a row lock on`
	rewrittenLock = other
}

func addressLock(query func(string, ...any), fill func(*string)) {
	query(addressedLock) // want `^ownerlocks: the statement in addressLock takes a row lock on`
	fill(&addressedLock)
}

func orderedPrelocks(query func(string, ...any)) {
	query(staleLock)
	query(`with locked as (select e.id from embeddings e where exists (select from issues i where i.key = e.id) ` + lockedInOrder + `) update embeddings e set title = i.title from locked, issues i where e.id = locked.id and i.key = e.id`)
	query(`with locked as (select e.id from embeddings e ` + lockedInOrder + `) update issues i set title = locked.id from locked where i.key = locked.id`)
	query(`with locked as (select e.id from embeddings e ` + lockedInOrder + `), labelled as (update embeddings e set project_key = i.project_key from locked, issues i where e.id = locked.id and i.key = e.id returning e.id) select count(*) from labelled`)
	query(`with locked as (select issues.id from embeddings issues for no key update of issues) update embeddings e set title = '' from locked where e.id = locked.id`)
	query(`with embeddings as (select e.id from embeddings e where exists (select from issues) for share of e) select from embeddings`)
}

func ownerPrelocks(query func(string, ...any)) {
	query(`with locked as (select i.key from issues i join embeddings e on e.id = i.key order by i.key for no key update of i) update embeddings e set title = '' from locked where e.id = locked.key`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`with locked as (select e.key from issues e join embeddings i on i.id = e.key order by e.key for no key update of e) update embeddings e set title = '' from locked where e.id = locked.key`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`with locked as (select e.id from embeddings e join issues i on i.key = e.id for no key update) update embeddings e set title = '' from locked where e.id = locked.id`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`with locked as (select i.key from issues i for update of i) update embeddings e set title = '' from locked where e.id = locked.key`) // want `^ownerlocks: the statement in ownerPrelocks locks a row of`

	query(`with held as (select i.key from issues i for share of i), locked as (select e.id from embeddings e for update of e) update embeddings e set title = held.key from held, locked where e.id = locked.id`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`with stale as (select item.key from (select i.key from issues i for share) item), locked as (select e.id from stale join embeddings e on e.id = stale.key for no key update of e) update embeddings e set title = '' from locked where e.id = locked.id`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`with kept as (with held as (select i.key from issues i for share of i) select held.key from held) update embeddings e set title = '' from kept where e.id = kept.key`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`with locked as (select e.id from embeddings e for no key update of e), moved as (update embeddings e set title = i.title from (select key, title from issues for no key update) i where i.key = e.id returning e.id) select from locked, moved`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`update embeddings e set title = '' where e.id in (select i.key from issues i for key share of i)`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`

	query(`update embeddings e set title = i.title from (select key, title from issues for share) i where i.key = e.id`) // want `^ownerlocks: the statement in ownerPrelocks takes a row lock on`
}

func uncertainPrelocks(query func(string, ...any)) {
	query(`with stale as (select key from issues), locked as (select s.key from stale s join embeddings e on e.id = s.key for no key update of s) update embeddings e set title = '' from locked where e.id = locked.key`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`

	query(`with stale as (select key from issues), locked as (select e.id from stale join embeddings e on e.id = stale.key for no key update) update embeddings e set title = '' from locked where e.id = locked.id`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`

	query(`with embeddings as (select key as id from issues), locked as (select e.id from embeddings e for no key update of e) update embeddings e set title = '' from locked where e.id = locked.id`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`

	query(`with stale as (select key from issues) update embeddings e set title = '' where exists (select from stale for share)`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`

	query(`with recursive stale as (select key from issues), locked as (select e.id from embeddings e for no key update of e) update embeddings e set title = '' from locked where e.id = locked.id`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`

	query(`with locked as (select e.id from embeddings e join (select key from issues) i on i.key = e.id for no key update of e) update embeddings e set title = '' from locked where e.id = locked.id`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`

	query(`with locked as (select e.id from embeddings e for no key update of e), kept as (insert into notes select key from issues returning id) update embeddings e set title = '' from locked where e.id = locked.id`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`

	query(`with locked as (select e.id from embeddings e for no key update of e) delete from embeddings e using locked, issues i where e.id = locked.id and i.key = e.id`) // want `^ownerlocks: the statement in uncertainPrelocks takes a row lock on`
}
