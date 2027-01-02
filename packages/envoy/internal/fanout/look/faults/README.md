# Look controls

Each patch breaks one rule of `judge.go`, `look.go` or `compare.go`.
Apply it to a private repository copy with `patch --batch --forward --fuzz=0 -p1`, then run `go test -tags natslive ./internal/fanout/look/` from `packages/envoy`.
Each must fail in the case named below; the release source contains no fault switch.

`age-threshold-96h.patch` lets a message end by age from 96 hours on.
`TestNumber/below-first-one-second-over-71-hours` must fail with a false sign.

`no-age-exception.patch` counts every message below the log's first number as a sign.
`TestNumber/below-first-at-100-hours` must fail.

`no-tail-look.patch` takes a number above the log's last one for no sign.
`TestNumber/above-last` must fail.

`sign-on-first-read.patch` counts a sign after one answer of the leader.
`TestLiveLog/transient-answer-of-a-lagging-leader` must fail.

`quiet-jump-as-age.patch` ignores when the place was last written with nothing left to read.
`TestPlace/jump-in-a-quiet-log` must fail: the lost messages show as ended by age.

`aged-mark-no-gap.patch` goes on at the log's first number without the gap that the mark's session is owed.
`TestMark/ended` must fail.

`aged-mark-without-look.patch` judges a mark without the look at the slice's own place.
`TestMark/sign-at-the-place` must fail: mail is skipped while a sign stands.

`stood-still-lists-only.patch` tells only a session whose newest passed entry is a list.
`TestHearsStoodStill/own-end` must fail.

`no-place-is-first-start.patch` takes a lost place for a first start.
`TestLiveLog/slice-without-a-place` must fail: the slice begins above owed mail and raises no alarm.

`look-highest-only.patch` compares only the highest of the known numbers.
`TestCompareFindsTheOldestLostNumber/lower-number-lost-beside-a-right-higher-one` must fail.

`comparison-kept-over-lead-change.patch` keeps what a comparison found although the lead has changed meanwhile.
`TestCompareStartsAgainUnderAnotherLead` must fail.

`untimed-number-skipped.patch` takes each number without a time for right.
`TestNumber/untimed-above-last` must fail.

`began-by-first-seq.patch` decides by the number of an entry's first writing whether the slice has passed it, and `began-by-rests-on.patch` by the list on which it rests.
`TestMissingRow/renewal-first-written-before-began` and `TestMissingRow/rests-on-one-before-began` must fail, in that order.

`began-across-log-identities.patch` compares a `began` of another log by its number, and `began-unreadable.patch` takes an unreadable one for nothing passed.
`TestMissingRow/began-in-another-log` and `TestMissingRow/began-unreadable` must fail, in that order.

`first-list-starts-at-zero.patch` starts the first row at 0 where the session's list is a first one.
`TestLiveFirstRow/after-a-bucket-loss` must fail: the next copy names 0 as the one before it, and not the second of the two unread copies.

`older-row-no-age-check.patch` ignores the age of a standing row's list.
`TestRow/at-71-hours` must fail.

`newer-entry-as-row-lost.patch` takes a newer passed entry for a lost row, and `row-lost-on-new-log-id.patch` a row of another log.
`TestRow/newer-passed` and `TestRow/new-log-identity` must fail, in that order.

`alarm-across-log-identities.patch` raises the older row's alarm for a row of another log.
`TestRow/new-log-identity-newer-passed` must fail.

`one-miss-believed.patch` takes one "no such message" for the truth, and `miss-not-read-again.patch` does not read again where the leader's state disagrees.
`other-answer-taken.patch` takes each answer for its own.
`TestASingleReadBelievesNoWrongAnswer` must fail for each.

`finer-digits-compared.patch` compares stored times to the last nanosecond.
`TestNumber/same-stored-time-with-finer-digits` must fail with a false sign.

`lost-place-tells-nobody.patch` takes a missing place for one that was just written.
`TestUnchecked/a-missing-place` must fail.

`age-of-71-hours.patch` asks for a gap only from 71 hours on.
`TestUnchecked/another-places-age` must fail.

`later-gap-spares.patch` lets a gap spare its session that begins later than the one asked for.
`TestSpares/a-later-since` must fail.

`old-gap-spares.patch` lets a gap of any age spare its session.
`TestSpares` must fail.

`gap-by-since-spares.patch` lets a gap spare its session that was stored before the write that asks.
`TestSpares/from-before-the-write` must fail.
