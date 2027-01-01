package nativeclient

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestLostCheckNamesAWishThatEndsTooEarly(t *testing.T) {
	const later, atOnce, untold = lostLater, lostAtOnce, lostUntold
	for _, c := range []struct{ name, steps, want string }{
		{"nobody has the role with a higher epoch, and no wish is open", "0 host claim; 0 claim 1; 0.1 1: held 1; 90 read 2; 90.1 2: nobody 2; 90.1 hears lost; 400 passes", ""},
		{"nobody has the role with a higher epoch, and a newer wish is open", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: refused twin; 90 read 3; 90.1 3: nobody 2; 90.1 hears lost; 400 passes", later},
		{"the same, and a claim goes after it", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: refused twin; 90 read 3; 90.1 3: nobody 2; 90.1 hears lost; 95 claim 4; 95.1 4: held 3; 400 passes", ""},
		{"the wish's last claim is refused in the name of a session that keeps the role", "0 host claim; 0 claim 1; 0.1 1: refused B; 0.1 hears lost; 400 passes", ""},
		{"that session hands the role back", "0 host claim; 0 claim 1; 0.1 1: refused B back; 0.1 hears pending; 1 hears lost", atOnce},
		{"another process has the role, then a session that hands it back at once", "0 host claim; 0 claim 1; 0.1 1: refused twin; 0.1 hears pending; 5 claim 2; 5.1 2: refused B back; 5.1 hears lost", atOnce},
		{"the last claim is refused without a name", "0 host claim; 0 claim 1; 0.1 1: refused hidden; 0.1 hears lost; 400 passes", ""},
		{"nobody can say whether another process or a session came later, and a read finds that out", "0 host claim; 0 claim 1; 0.1 1: refused twin; 0.1 hears pending; 5 claim 2; 6 read 3; 6.1 3: B 3; 7 2: refused twin; 7 read 4; 7.1 4: B 3; 7.1 hears lost; 400 passes", ""},
		{"the same, and the read has no answer", "0 host claim; 0 claim 1; 0.1 1: refused twin; 0.1 hears pending; 5 claim 2; 6 read 3; 6.1 3: B 3; 7 2: refused twin; 7 read 4; 12 hears lost; 400 passes", ""},
		{"a claim by force without an epoch has no answer, and the read after it names a session that keeps the role", "0 host force; 0 read 1; 0.1 1: no_lease; 0.1 claim 2 force; 0.1 hears pending; 10 read 3; 10.1 3: B 3; 10.1 hears lost; 400 passes", ""},
		{"a claim by force that names an epoch has no answer, and a read names the same holder", "0 host force; 0 read 1; 0.1 1: B 3; 0.1 claim 2 force 3; 0.1 hears pending; 10 read 3; 10.1 3: B 3; 10.1 hears lost", atOnce},
		{"the same, and the read names a newer holder", "0 host force; 0 read 1; 0.1 1: B 3; 0.1 claim 2 force 3; 0.1 hears pending; 10 read 3; 10.1 3: B 4; 10.1 hears lost; 400 passes", ""},
		{"the claim is refused in the name of the program's last session", "0 host claim; 0 claim 1; 0.1 1: refused last; 0.1 hears lost; 400 passes", later},
		{"the claim names that session, and is refused in its name", "0 host claim; 0 claim 1 naming before; 0.1 1: refused last; 0.1 hears lost; 400 passes", ""},
		{"the claim names another one, and is refused in the name of the program's last session", "0 host claim; 0 claim 1 naming between; 0.1 1: refused last; 0.1 hears lost; 400 passes", later},
		{"the same, and it goes once more and names that one", "0 host claim; 0 claim 1 naming between; 0.1 1: refused last; 0.1 claim 2 naming before; 0.2 2: refused last; 0.2 hears lost; 400 passes", ""},
		{"it goes once more and is refused in that name again", "0 host claim; 0 claim 1; 0.1 1: refused last; 0.1 claim 2; 0.2 2: refused last; 0.2 hears lost; 400 passes", ""},
		{"a claim by force that names an epoch is refused without a name", "0 host force; 0 read 1; 0.1 1: B 3; 0.1 claim 2 force 3; 0.2 2: refused hidden; 0.2 hears lost; 400 passes", later},
		{"an earlier try is held for an epoch that is over, and a read has named the session that keeps the role", "0 host claim; 0 claim 1; 5 claim 2; 5 read 3; 5.1 3: B 2; 11 1: held 1; 11 hears lost; 400 passes", ""},
		{"a claim by force has become a soft one, which has no answer, and a read names a newer holder", "0 host force; 0 read 1; 0.1 1: B 3; 0.1 claim 2 force 3; 0.2 2: refused hidden; 0.2 hears pending; 1 claim 3; 90 read 4; 90.1 4: B 5; 90.1 hears lost", atOnce},
		{"a read from before says that it keeps the role, and the refusal that comes after it says that it gives it back", "0 host claim; 0 read 1; 5 claim 2; 7 1: B 3; 7 hears lost; 7.1 2: refused B back; 400 passes", atOnce},
		{"a read names the session that keeps the role while the claim has no answer", "0 host claim; 0 claim 1; 0.1 1: refused twin; 0.1 hears pending; 5 claim 2; 90 read 3; 90.1 3: B 3; 90.1 hears lost", atOnce},
		{"the same, and the claim has to wait", "0 host claim; 0 claim 1; 0.1 1: refused twin; 0.1 hears pending; 5 claim 2; 5.1 2: wait 1800; 90 read 3; 90.1 3: B 3; 90.1 hears lost; 4000 passes", ""},
		{"an earlier claim has to wait, and the last one is refused in the name of a session that hands the role back", "0 host claim; 0 claim 1; 1 host claim; 1 claim 2; 2 1: wait 1800; 2.1 2: refused B back; 2.2 hears lost; 2300 passes", atOnce},
		{"the same, and no claim goes after that wait", "0 host claim; 0 claim 1; 1 host claim; 1 claim 2; 2 1: wait 1800; 2.1 2: refused B back; 2.2 hears lost; 2400 passes", atOnce},
		{"a restore brings this process's older epoch back, and nobody has the role once that is released", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 5 read 2; 5.1 2: B 3; 5.1 hears lost; 6 host claim; 6 claim 3; 7 read 4; 7.1 4: nobody 3; 7.2 hears lost; 8 read 5; 8.1 5: me 1; 8.1 release 6 1; 8.2 6: done; 9 3: refused B back; 400 passes", atOnce},
		{"the release of an older epoch is done, and a claim that went after it is refused in the name of a session that keeps the role", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 5 read 2; 5.1 2: B 3; 5.1 hears lost; 90 read 3; 90.1 3: me 1; 90.1 release 4 1; 95 host claim; 95 claim 5; 95.1 4: done; 95.2 5: refused B; 95.2 hears lost; 400 passes", ""},
		{"the claim is refused without a name, and a read from before it said that nobody has the role", "0 host claim; 0 read 1; 0 claim 2; 0.1 1: no_lease; 0.2 2: refused hidden; 0.2 hears lost; 400 passes", ""},
		{"an earlier claim has to wait, the last one is out, and the read that names a holder is older than both", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 1 page 3 1; 1.1 3: superseded; 1.1 read 4; 1.2 4: B 2; 1.2 hears lost; 5 claim 5; 10 claim 6; 14 5: wait 120; 14.1 6: refused twin; 14.1 hears pending; 400 passes", later},
		{"an earlier claim has to wait, and a read names the holder 1.4 seconds after the last one", "0 host claim; 0 claim 1; 5 claim 2; 6 1: wait 120; 6.4 read 3; 6.6 3: B 2; 6.6 hears lost", atOnce},
		{"the same, and the read goes out 5 seconds after it", "0 host claim; 0 claim 1; 5 claim 2; 6 1: wait 120; 10 read 3; 10.2 3: B 2; 10.2 hears lost; 400 passes", ""},
		{"a read from before the last claim names the holder, and a later one that said nobody changes nothing in that", "0 host claim; 0 claim 1; 5 claim 2; 6 1: wait 120; 6.4 read 3; 10 read 4; 10.1 4: nobody 1; 12 3: B 2; 12 hears lost; 400 passes", atOnce},
		{"the same, and the later read has no answer", "0 host claim; 0 claim 1; 5 claim 2; 6 1: wait 120; 6.4 read 3; 10 read 4; 12 3: B 2; 12 hears lost", atOnce},
		{"the last claim has to wait, an earlier one is out, and the read that names a holder is older than both", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 1 page 3 1; 1.1 3: superseded; 1.1 read 4; 1.2 4: B 2; 1.2 hears lost; 5 claim 5; 10 claim 6; 14 6: wait 120; 400 passes", later},
		{"an earlier claim has to wait, the last one has no answer, and a later read names the holder", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 1 page 3 1; 1.1 3: superseded; 1.1 read 4; 1.2 4: B 2; 1.2 hears lost; 5 claim 5; 10 claim 6; 14 5: wait 1800; 90 read 7; 90.1 7: B 2; 2400 passes", ""},
		{"the release has to wait, the host claims, and a read names this process", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host release; 1 release 2 1; 1.1 2: wait 20; 1.2 host force; 1.2 read 3; 1.3 3: me 1; 1.3 hears held; 90 read 4; 90.1 4: B 2; 90.1 hears lost; 400 passes", ""},
		{"the hold is superseded, and a read from before that says that nobody has the role", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host force; 1 read 2; 1.5 page 3 1; 1.6 3: superseded; 1.7 2: no_lease; 1.7 hears lost; 400 passes", ""},
		{"the release of an epoch that is back is done, and a read has named a session with a higher one since it went", "0 host claim; 0 claim 1; 0.1 1: held 2; 0.1 hears held; 7 read 2; 8 read 3; 8.1 3: me 1; 8.1 release 4 1; 9 host claim; 9 claim 5; 9.1 2: B 3; 9.1 4: done; 9.2 5: refused C; 9.2 hears lost; 400 passes", ""},
		{"a claim by force without an epoch has to wait, and no read after that is answered", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host force; 1 read 2; 1.1 2: no_lease; 1.1 claim 3 force; 1.2 3: wait 120; 2 page 4 1; 2.1 4: superseded; 7.1 hears lost; 160 read 5; 190 read 6; 600 passes", ""},
		{"the same, and a read is answered, and no claim goes", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host force; 1 read 2; 1.1 2: no_lease; 1.1 claim 3 force; 1.2 3: wait 120; 2 page 4 1; 2.1 4: superseded; 7.1 hears lost; 160 read 5; 190 read 6; 190.1 6: no_lease; 400 passes", later},
		{"a slow read from before the claims says that nobody has the role under an epoch that is known, and they are refused in one name", "0 host claim; 0 read 1; 0.1 1: C 2; 1 read 2; 5 read 3; 5.1 3: nobody 2; 10 host claim; 10 claim 4; 10.1 4: refused B; 10.1 hears lost; 11 host claim; 11 claim 5; 11.1 2: nobody 2; 11.2 5: refused B; 11.2 hears lost; 400 passes", ""},
		{"a claim by force is held for an epoch that was over before, and no read after that is answered", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host force; 1 read 2; 1.1 2: B 3 back; 1.1 hears lost; 1.1 claim 3 force 3; 1.2 3: held 1; 1.2 release 4 1; 1.3 4: done; 80 read 5; 600 passes", ""},
		{"a read for a claim by force names this process with an epoch that is over, and no read after its release is answered", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 read 2; 1.8 host force; 2 2: B 2; 2 hears lost; 7 read 3; 7.1 3: me 1; 7.1 release 4 1; 8 4: superseded; 9 read 5; 40 read 6; 600 passes", ""},
		{"the same with a soft claim, which goes at once", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 read 2; 1.1 2: B 3 back; 1.1 hears lost; 1.1 claim 3; 1.2 3: held 1; 1.2 release 4 1; 1.3 4: done; 80 read 5; 600 passes", later},
		{"every claim is told to wait for a moment, a read says that the role is pending, and a later one names a session that keeps it", "0 host claim; 0 claim 1; 0.1 1: wait 1; 5 read 2; 10 claim 3; 10.1 3: wait 1; 10.5 read 4; 10.6 2: twin 9; 10.6 hears pending; 14 4: B 10; 14 hears lost; 200 passes", ""},
		{"a claim is told to wait, and a read from beside it names a session that keeps the role", "0 host claim; 0 claim 1; 0.05 read 2; 0.1 1: wait 60; 0.2 2: B 2; 0.2 hears lost; 200 passes", atOnce},
		{"the role is pending, and slow reads name nobody and that process in turn", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 1 page 3 1; 1.1 3: superseded; 1.1 2: wait 30; 1.1 read 4; 6.1 hears lost; 40 claim 9; 40.1 9: refused twin; 40.1 hears pending; 90 read 5; 90.1 5: twin 2; 100 read 6; 110 read 7; 151 6: nobody 1; 221 7: twin 2; 290 passes", ""},
		{"the same, and no claim goes for two minutes after the last of them", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 1 page 3 1; 1.1 3: superseded; 1.1 2: wait 30; 1.1 read 4; 6.1 hears lost; 40 claim 9; 40.1 9: refused twin; 40.1 hears pending; 90 read 5; 90.1 5: twin 2; 100 read 6; 110 read 7; 151 6: nobody 1; 221 7: twin 2; 290 passes; 342 passes", later},
		{"the role is pending, each heartbeat's read names that process, and no claim goes", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 1 page 3 1; 1.1 3: superseded; 1.1 2: wait 30; 1.1 read 4; 6.1 hears lost; 40 claim 9; 40.1 9: refused twin; 40.1 hears pending; 90 read 5; 90.1 5: twin 2; 180 read 6; 180.1 6: twin 2; 260 passes", later},
		{"nobody can say who has the role, the last claim is answered, and an earlier one is out", "0 host claim; 0 claim 1; 0.5 host claim; 0.5 claim 2; 5.5 claim 3; 5.7 3: refused twin; 5.7 hears pending; 6 1: held 1; 6 hears held; 6.2 page 4 1; 6.3 4: superseded; 6.3 read 5; 11.3 hears lost; 400 passes", later},
		{"a late held has answered the wish, the last claim shows the holder as handed back, and an older read does not", "0 host claim; 0 claim 1; 1 read 2; 5 claim 3; 5.1 read 4; 5.2 4: C 2; 5.3 1: held 1; 6 host claim; 6 claim 5; 6.1 read 6; 6.2 6: B 3; 11 claim 7; 11.1 5: held 1; 11.2 read 8; 16 claim 9; 16.1 9: refused B back; 16.1 hears pending; 16.2 8: B 3; 16.2 hears lost", atOnce},
		{"a claim is held for an epoch that is over, and this session holds the role with a newer one", "0 host claim; 0 claim 1; 5 claim 2; 10 host claim; 10 claim 3; 11 2: held 6; 11 hears held; 11 3: held 5; 90 read 4; 90.1 4: nobody 7; 90.1 hears lost; 400 passes", ""},
		{"a claim by force has to wait, then the rights are refused and come back, and a read names the session that keeps the role", "0 host force; 0 read 1; 0.1 1: B 2; 0.1 claim 2 force 2; 0.2 2: wait 80000; 100 read 3; 100.1 3: not_allowed; 100.1 hears not_allowed; 200 rights; 200 read 4; 200.1 4: B 2; 200.1 hears lost; 99000 passes", ""},
		{"the hold is superseded after an old page was refused for rights that are gone, and nobody can say who has the role", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 19 host force; 19 read 2; 20 page 3 1; 20.1 rights; 20.1 page 4 1; 20.2 3: not_allowed; 20.3 4: superseded; 25.3 hears lost; 400 passes", ""},
		{"the wish is open after a loss, a read names another process of the session, and the host does not hear that the role is pending", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: refused twin; 8.2 claim 3; 9 page 4 1; 9.1 4: superseded; 14.1 hears lost; 30 read 5; 30.1 5: twin 2; 31 passes", untold},
		{"the same after refusals in this session's own name, which answer no wish", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: refused twin; 8.2 claim 3; 8.3 3: refused me; 9 page 4 1; 9.1 4: superseded; 14.1 hears lost; 15 claim 5; 15.1 5: refused me; 30 read 6; 30.1 6: twin 2; 40 claim 7; 41 passes", untold},
		{"the same with a claim by force against that process", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host force; 1 read 2; 1.1 2: twin 2; 1.1 claim 3 force 2; 1.2 page 4 1; 1.3 4: superseded; 6.3 hears lost; 7 read 5; 7.1 5: twin 2; 20 passes", ""},
		{"the same, and the host hears it", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: refused twin; 8.2 claim 3; 9 page 4 1; 9.1 4: superseded; 14.1 hears lost; 30 read 5; 30.1 5: twin 2; 30.1 hears pending; 31 passes", ""},
		{"a read for a claim by force says that nobody has the role, a release goes first, and the next read names a session", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 read 2; 31 host force; 31 read 3; 32 2: me 1; 32 3: no_lease; 32 release 4 1; 32.1 4: superseded; 32.1 read 5; 32.2 5: B 8; 32.2 hears lost; 400 passes", ""},
		{"nobody has the role, and the claim has to wait", "0 host claim; 0 claim 1; 0.1 1: refused twin; 0.1 hears pending; 5 claim 2; 5.1 2: wait 1800; 90 read 3; 90.1 3: nobody 3; 90.1 hears lost", atOnce},
		{"the hold is superseded, nobody can say who has the role, and the last claim is answered", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: held 1; 9 host claim; 9 claim 5; 9.1 page 3 1; 9.2 3: superseded; 9.2 read 4; 9.3 5: held 1; 14.2 hears lost; 400 passes", ""},
		{"the same, and the last claim's refusal is overtaken", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: refused twin; 9 page 3 1; 9.1 3: superseded; 9.1 read 4; 14.1 hears lost; 400 passes", later},
		{"the same, and the last claim has no answer", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 9 page 3 1; 9.1 3: superseded; 9.1 read 4; 14.1 hears lost; 400 passes", later},
		{"a refusal has ended the hold, and an earlier claim is held for the same epoch after it", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 2 host claim; 2 claim 3; 2.1 3: refused B; 2.1 hears lost; 3 2: held 1; 90 read 4; 90.1 4: nobody 2; 400 passes", ""},
		{"the same, and that claim is held for a higher epoch: this process has the role, until nobody has it", "0 host claim; 0 claim 1; 0.1 1: held 1; 0.1 hears held; 1 host claim; 1 claim 2; 2 host claim; 2 claim 3; 2.1 3: refused B; 2.1 hears lost; 3 2: held 5; 90 read 4; 90.1 4: nobody 6; 400 passes", later},
		{"the slow look from before the word says that nobody has the role, and the claim is refused in the name of a session that keeps it", "0 host claim; 0 claim 1; 0.1 1: refused B; 0.1 hears lost; 1000 read 2 slow; 1100 host claim; 1100 claim 3; 1100.1 2: nobody 5; 1100.2 3: refused C; 1100.2 hears lost; 1400 passes", ""},
		{"the same, and that look was an ordinary read", "0 host claim; 0 claim 1; 0.1 1: refused B; 0.1 hears lost; 1000 read 2; 1100 host claim; 1100 claim 3; 1100.1 2: nobody 5; 1100.2 3: refused C; 1100.2 hears lost; 1400 passes", later},
		{"the host lets the role go after the loss", "0 host claim; 0 claim 1; 1 host claim; 5 claim 2; 8 1: held 1; 8 hears held; 8.2 2: refused twin; 90 read 3; 90.1 3: nobody 2; 90.1 hears lost; 91 host release; 400 passes", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			begun := time.Unix(1000, 0)
			l := newLostCheck(lostHolder{"me", "now"}, "before", begun, false)
			names := map[string]lostHolder{"me": {"me", "now"}, "twin": {"me", "another"}, "B": {"B", "other"}, "C": {"C", "other"}, "last": {"before", "now"}, "hidden": {}}
			calls := map[string]*lostCall{}
			for step := range strings.SplitSeq(c.steps, "; ") {
				words := strings.Fields(step)
				seconds, err := strconv.ParseFloat(words[0], 64)
				if err != nil {
					t.Fatal(err)
				}
				number := func(i int) uint64 {
					if i >= len(words) {
						return 0
					}
					n, _ := strconv.ParseUint(words[i], 10, 64)
					return n
				}
				at := begun.Add(time.Duration(seconds * float64(time.Second)))
				switch what := words[1]; what {
				case "host":
					l.says(at, words[2] != "release", words[2] == "force")
				case "hears":
					l.hears(at, words[2])
				case "rights":
					l.changesRights(at)
				case "passes":
					l.passes(at)
				case "claim", "read", "page", "release":
					call := &lostCall{verb: what, epoch: number(3), isHard: slices.Contains(words, "force"), isSlow: slices.Contains(words, "slow")}
					if call.isHard {
						call.epoch = number(4)
					}
					if i := slices.Index(words, "naming"); i >= 0 {
						call.names = words[i+1]
					}
					calls[words[2]] = l.goes(at, call)
				default:
					a := lostAnswer{result: words[2], isLive: true, handedBack: slices.Contains(words, "back")}
					switch words[2] {
					case "held":
						a.epoch = number(3)
					case "refused":
						a.holder = names[words[3]]
					case "wait":
						a.wait = time.Duration(number(3)) * time.Second
					case "superseded", "done", "no_lease", "not_allowed":
					default:
						a.result, a.holder, a.epoch = "lease", names[words[2]], number(3)
					}
					l.answered(at, calls[strings.TrimSuffix(what, ":")], a)
				}
			}
			if got := strings.Join(l.wrong, "; "); got != c.want {
				t.Errorf("the check says %q, want %q", got, c.want)
			}
		})
	}
}
