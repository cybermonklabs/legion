package api

func joinedLockWaits(query func(string)) {
	query("select d.id from messages d join events e on true for key share of d, e nowait")
	query("select d.id from messages d join events e on true for key share of d, e") // want `^lockwaits: .* joinedLockWaits takes a lock that waits, outside the lock-wait helpers and on neither list:`
	query("select d.id from messages d join events e on true for no key update of d, e skip locked")
	query("select d.id from messages d join events e on true for no key update of d, e nowait for share of e") // want `^lockwaits: .* joinedLockWaits takes a lock that waits, outside the lock-wait helpers and on neither list:`
}
