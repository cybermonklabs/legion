#!/bin/bash
# Takes one rule out of the harness at a time and runs the tests that should notice. Run from the repository's root.
cd packages/envoy/internal/fanout/fanouttest || exit 1
bad=0
while IFS='@' read -r name file edit package tests; do
  [ -n "$name" ] || continue
  cp "$file" /work/tmp/kept.go; sed -i -E "$edit" "$file"
  if cmp -s "$file" /work/tmp/kept.go; then echo "RULE $name: THE EDIT CHANGED NOTHING"; bad=1; continue; fi
  out=$(go test -tags natslive -count=1 -timeout 5m -skip '^TestPace$' -run "$tests" "$package" 2>&1); code=$?
  cp /work/tmp/kept.go "$file"
  if [ $code = 0 ]; then verdict="NOT CAUGHT"; bad=1; elif grep -q 'build failed\|setup failed' <<< "$out"; then verdict="DID NOT BUILD"; bad=1; else verdict=caught; fi
  echo "RULE $name: $verdict"; grep -E '^ *--- FAIL|_test.go:[0-9]+:|^[a-z./]+go:[0-9]+' <<< "$out" | cut -c1-260 | head -3
done <<'LIST'
the clocks count against a limit@measure.go@s/over > -apart.Seconds\(\)/over > 0 \&\& apart > 0/@.@TestTheClocksDifference
the clocks count against the time for a lost copy@measure.go@s/\(LostAfter - j.apart\)/(LostAfter)/@.@TestTheClocksDifference
a start gets an empty store@member.go@s/os.Mkdir\(m.dir, 0o700\)/os.MkdirAll(m.dir, 0o700)/@.@TestEachStartGetsANewServer
a start gets a new directory@member.go@s/fmt.Sprintf\("start%d", m.started\)/"start"/@.@TestEachStartGetsANewServer
the word@member.go@s/if m.cfg.Word == "" .*\{/if subtle.ConstantTimeCompare(nil, nil) == 0 {/@.@TestAMemberAnswersOnlyToItsWord
the idle end@member.go@s/if member.Idle\(\) < idle \{/if true {/@.@TestAMemberEndsOnceNobodyAsksIt
an ask keeps a member alive@member.go@s/^\tm.asked = time.Now\(\)$/\t_ = by/@.@TestAMemberEndsOnceNobodyAsksIt
steady disks@disks.go@s/return s.Syncs == 0 .. s.P99 > want.P99.Seconds\(\)/return s.Syncs == 0/@.@TestARunWaitsUntil
near clocks before a start@disks.go@s/if apart <= want.Clocks && /if /@.@TestARunWaitsUntil
a server that is gone has ended@member.go@s/^\t\t<-server.exited$/\t\t_ = server/@.@TestAServerThatEndsWhileItIsAskedFor
a second watch@member.go@s/if m.watches\[of\] != nil \{/if false {/@.@TestARigWatchesEachServer
no result with clocks far apart@pace/result.go@s/case r.Servers.ClocksApart > ClocksWithin.Seconds\(\):/case false:/@./pace/@.
no result without the clocks@pace/result.go@s/case r.Servers.Apart \&\& len\(r.Servers.Clocks\) == 0:/case false:/@./pace/@.
a replica without a word is a miss@pace/result.go@s/if r.Replica.ExitCode == NoWord \{/if false {/@./pace/@.
the clocks come first@pace/result.go@s/if clocks := r.Servers.clocksLine\(\); clocks != "" \{/if clocks := r.Servers.clocksLine(); false {/@./pace/@.
a server above its cores@pace/result.go@s/use.Process.PeakCores > r.ServerCoresHigh/use.Process.PeakCores > 100/@./pace/@.
the room of each server's machine@pace/result.go@s/^\tif r.Servers.Apart \{$/\tif false {/@./pace/@.
the rig's servers can be on other machines@rig.go@s/name == bus.AllowRemoteEnvVar/false/@.@TestMakeStoresMayGoToOtherMachines
a refused first copy counts@measure.go@s/if w.Refused \{/if w.Refused \&\& false {/@.@TestTheFirstCopies
the number of the newest copy in a standing row@harness.go@s/cfg.Rows\[session\].Newest, at/cfg.Rows[session].Row.Copy, at/@.@TestAReplicaReplaces
the standing row goes on from the server's number@harness.go@s/rs.row.Copy = stands.Newest/_ = stands.Newest/@.@TestAReplicaReplaces
the revision of a standing row@harness.go@s/revision: stands.Revision, /revision: 0 * stands.Revision, /@.@TestAReplicaReplaces
a standing list is not written again@harness.go@s/stands != nil \&\& \*stands == list.entry/stands != nil \&\& false/@.@TestAReplicaReplaces
a list that differs is written@harness.go@s/stands != nil \&\& \*stands == list.entry/stands != nil/@.@TestAReplicaReplaces
a replica for each run@pace/neighbour.go@s/filepath.Join\(dir, sharedLog\)\); err == nil/dir + "none"); err == nil/@./pace/@.
the CPU of a replica that was done early@pace/record.go@s/until.Before\(to\)/until.IsZero()/@./pace/@.
the sum of the archive@pace/day.go@s/is.SHA256 != want \{/false \&\& is.SHA256 != want {/@./pace/@.
a missing right ends the reading@../logread/log.go@s/if refused := r.missingRight\(before, subject\); refused != nil \{/if refused := r.missingRight(before, subject); refused != nil \&\& false {/@../logread/@TestLiveAMissingRight
a missing right to pull ends the reading@../logread/log.go@s/r.consumer\)\); refused != nil \{/r.consumer)); refused != nil \&\& false {/@../logread/@TestLiveAMissingRight
an unknown error is noted@../logread/log.go@s/if !unanswered.Is\(err\) \&\& !oneOf\(err, interruptions\) \{/if false {/@../logread/@TestLiveNextGoesOnAfterAPull
an unreadable header ends the reading@../logread/log.go@s/nats.ErrConnectionClosed, errStoredHeader\}/nats.ErrConnectionClosed}/@../logread/@TestLiveAStoredHeader|TestOnlyAFew
a copy waits for its newest one@../copywrite/copywrite.go@s/for unanswered.Is\(settledErr\) \{/for false {/@../copywrite/@TestACopyWaits
a copy asks for its claim after a wait@../copywrite/copywrite.go@s/if w.cfg.Owned == nil \{/if true {/@../copywrite/@TestACopyEndsUnwritten
a replica's copies ask for the claim@harness.go@s/_, err := s.standing\(s.ctx\)$/_, err := s, error(nil)/@.@TestACopyIsNotWrittenOnce|TestAnOldOwner
no last place without the claim@harness.go@s/if errors.Is\(context.Cause\(s.ctx\), errLost\) \{/if false {/@.@TestASliceWritesNoMarkAndNoPlace
the slice's own new claim refuses no write for good@claim.go@s/case owner.Process != s.cfg.Process:/case true:/@.@TestASliceGoesOnAfterItsOwnNewClaim
the numbers of a new claim are kept@claim.go@s/^\t\ts.owner = owner$/\t\t_ = owner/@.@TestASliceGoesOnAfterItsOwnNewClaim
the summary has the waits@pace/result.go@s/^\tline\("%s", unansweredSummary\(r.Run.Slices\)\)$//@./pace/@.
LIST
exit $bad
