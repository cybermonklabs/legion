package onesource_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheMigrateStepIsRepeatedWithoutAValueOfARow(t *testing.T) {
	t.Parallel()
	const said = `config check: OK
{"message":"pgmigrate: a migration was refused a lock; the runner tries it again","migration":"20270101000020_first.up.sql","reason":"could not obtain lock on relation \"graph_tuples\" a secret"}
{"message":"pgmigrate: a migration was refused a lock; the runner tries it again","migration":"20270101000020_first.up.sql","reason":"could not obtain lock on relation \"comments\""}
{"message":"pgmigrate: a migration's statements ran","migration":"20270101000020_first.up.sql","took":"1m2s","longest_wait":"3ms"}
{"message":"pgmigrate: a migration's statements ran","migration":"20270101000100_second.up.sql","took":"a secret","longest_wait":"0s"}
{"message":"dispatch: committed a searchable write","took":"1ms","kind":"a secret"}
{"message":"dispatch: a step of the copy of the moved posts has ended","step":"comments","batches":15,"longest_hold":"506ms"}
{"message":"dispatch: a step of the copy of the moved posts has ended","step":"A Secret","batches":15,"longest_hold":"506ms"}
{"message":"dispatch: every step of the copy of the moved posts has ended","batches":18,"rows":850,"duration":"6.225s"}
`
	const failed = said + `{"message":"pgmigrate: a migration gave up waiting for a lock; after its pause the runner tries it again","migration":"20270101000200_third.up.sql","reason":"it was queued behind pid 7 (user dispatch, application \"dispatch-worker\", active, transaction open 3s). Find the sessions holding locks on it: l.relation = 'public.asks'::regclass"}
{"message":"pgmigrate: a migration lost a deadlock; after its pause the runner tries it again","migration":"20270101000200_third.up.sql","reason":"application \"A Secret\", relation \"comments\""}
{"message":"pgmigrate: a migration gave up waiting for a lock on its last attempt; so the runner fails","migration":"20270101000200_third.up.sql","reason":""}
migrate: execute migration 20270101000200_third.up.sql: ERROR: new row for relation "asks" violates check constraint "asks_follow_graph": a secret (SQLSTATE 23514)
{"severity":"ERROR","message":"a secret","error":"DISPATCH_TABLE_COPIES names a secret; relation \"asks\""}
`
	const broken = `{"message":"pgmigrate: a migration stepped aside for a read or a save that waited behind it; after its pause the runner tries it again","migration":"20270101000200_third.up.sql","reason":"a secret"}
migrate: migration 20270101000200_third.up.sql was broken off after 3.418s and applied nothing: a read or a save (pid 7) had waited 3.105s for it on transactionid. The file stays pending, and each later run tries it again before any later file, so change this file, with its -- replaces: line: ERROR: canceling statement due to user request: a secret (SQLSTATE 57014)
`
	ran := []string{
		`"what":"the statements of a migration ran","build":"older","migration":"20270101000020_first","took":62000,"longest_wait":3,"refused_locks":2,"refused_by":"comments graph_tuples","held_by":""}`,
		`"what":"the statements of a migration ran","build":"older","migration":"20270101000100_second","took":"`,
		`"what":"a step of the copying of the old messages has ended","build":"older","step":"comments","batches":15,"longest_hold":506}`,
		`"what":"the copying of the old messages has ended","build":"older","batches":18,"rows":850,"took":6225}`,
	}
	for _, c := range []struct {
		name, said string
		failed     bool
		want       []string
	}{
		{"one that ended well", said, false, ran},
		{"one that failed", failed, true, append(ran,
			`"what":"a migration never got its locks","build":"older","migration":"20270101000200_third","refused_locks":3,"refused_by":"asks comments","held_by":"dispatch-worker"}`,
			`"what":"the migrations of a build failed","build":"older","codes":"23514","migrations":"20270101000200_third","names":"asks asks_follow_graph","settings":"DISPATCH_TABLE_COPIES"}`)},
		{"one that the runner broke off", broken, true, []string{
			`"what":"a migration never got its locks","build":"older","migration":"20270101000200_third","refused_locks":1,"refused_by":"","held_by":""}`,
			`"what":"the runner broke a migration off, since a read or a save waited too long for it","build":"older","migration":"20270101000200_third","after":3418,"waited":3105,"for":"transactionid"}`,
			`"what":"the migrations of a build failed","build":"older","codes":"57014","migrations":"20270101000200_third","names":"","settings":""}`,
		}},
	} {
		var log bytes.Buffer
		onesource.Told(onesource.NewLog(&log, time.Now), "older", strings.NewReader(c.said), c.failed)
		lines := strings.Split(strings.TrimSpace(log.String()), "\n")
		if len(lines) != len(c.want) || strings.Contains(strings.ToLower(log.String()), "a secret") {
			t.Fatalf("%s: the log has %d lines; want %d and no value:\n%s", c.name, len(lines), len(c.want), log.String())
		}
		for i, want := range c.want {
			if !strings.Contains(lines[i], want) {
				t.Errorf("%s: line %d is %s; want %s", c.name, i+1, lines[i], want)
			}
		}
	}
}
