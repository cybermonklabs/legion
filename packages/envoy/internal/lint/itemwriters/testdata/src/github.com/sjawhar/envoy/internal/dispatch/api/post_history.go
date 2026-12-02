package api

import "fmt"

func clearDeletedPostBody(exec func(string, ...any)) {
	exec(`update comments set body = '' where id = $1`)
}

// queueDeletedPostSettlement writes the deliveries table of either post kind, which a format verb
// names: a table the rule cannot read.
func queueDeletedPostSettlement(exec func(string, ...any), table string) {
	exec(fmt.Sprintf("update %s set state = 'settled' where post_id = $1", table)) // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}
