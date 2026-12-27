package rolelease_test

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	keyHash64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	keyHash32 = "fedcba9876543210fedcba9876543210"
)

func longestRoleKey() string {
	project := "ABCDEFGHIJ"
	key := native.SubjectMaxBytes - len("$KV.") - len(rolelease.LeaseBucket) - len(".") - len("lease.67108863.")
	return project + ".r" + strings.Repeat("x", key-len(project)-2)
}

func TestEveryLeaseBucketKeyFormRoundTrips(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		leases, succession := rolelease.LeaseBucket, rolelease.SuccessionBucket
		for _, row := range []struct {
			key  string
			info rolelease.KeyInfo
		}{
			{"lease.7.reviewer", rolelease.KeyInfo{Kind: rolelease.KindLease, Bucket: leases, Generation: 7, Role: "reviewer"}},
			{"lease.7.PROJ.reviewer", rolelease.KeyInfo{Kind: rolelease.KindLease, Bucket: leases, Generation: 7, Role: "PROJ.reviewer"}},
			{"lease.67108863.legion-foo-planner", rolelease.KeyInfo{Kind: rolelease.KindLease, Bucket: leases, Generation: rolelease.MaxGeneration, Role: "legion-foo-planner"}},
			{"adm.3." + keyHash64, rolelease.KeyInfo{Kind: rolelease.KindAdmission, Bucket: leases, Generation: 3, IDHash: keyHash64}},
			{"seq.3.reviewer.PROJ.12", rolelease.KeyInfo{Kind: rolelease.KindIndex, Bucket: leases, Generation: 3, Role: "reviewer", Project: "PROJ", Sequence: 12}},
			{"seq.3.PROJ.reviewer._.9007199254740991", rolelease.KeyInfo{Kind: rolelease.KindIndex, Bucket: leases, Generation: 3, Role: "PROJ.reviewer", Project: "_", Sequence: rolelease.MaxCounter}},
			{"stamp", rolelease.KeyInfo{Kind: rolelease.KindStamp, Bucket: leases}},
			{"complete.4", rolelease.KeyInfo{Kind: rolelease.KindComplete, Bucket: leases, Generation: 4}},
			{"fwd.4", rolelease.KeyInfo{Kind: rolelease.KindForward, Bucket: leases, Generation: 4}},
			{"dropped.rebuilt.4", rolelease.KeyInfo{Kind: rolelease.KindRebuilt, Bucket: leases, Generation: 4}},
			{"kimp.4.reviewer." + keyHash64, rolelease.KeyInfo{Kind: rolelease.KindImportGroup, Bucket: leases, Generation: 4, Role: "reviewer", GroupID: keyHash64}},
			{"kimp.4.PROJ.reviewer." + keyHash64, rolelease.KeyInfo{Kind: rolelease.KindImportGroup, Bucket: leases, Generation: 4, Role: "PROJ.reviewer", GroupID: keyHash64}},
			{"kcov.4.PROJ.reviewer", rolelease.KeyInfo{Kind: rolelease.KindImportCoverage, Bucket: leases, Generation: 4, Role: "PROJ.reviewer"}},
			{"kdec.4.reviewer." + keyHash64, rolelease.KeyInfo{Kind: rolelease.KindMoveDecision, Bucket: leases, Generation: 4, Role: "reviewer", IDHash: keyHash64}},
			{"kdec.4.PROJ.reviewer." + keyHash64, rolelease.KeyInfo{Kind: rolelease.KindMoveDecision, Bucket: leases, Generation: 4, Role: "PROJ.reviewer", IDHash: keyHash64}},
			{"ctl.4.reviewer", rolelease.KeyInfo{Kind: rolelease.KindControlHead, Bucket: leases, Generation: 4, Role: "reviewer"}},
			{"ctl.4.PROJ.reviewer", rolelease.KeyInfo{Kind: rolelease.KindControlHead, Bucket: leases, Generation: 4, Role: "PROJ.reviewer"}},
			{"ctl.4.reviewer." + keyHash64, rolelease.KeyInfo{Kind: rolelease.KindControlOperation, Bucket: leases, Generation: 4, Role: "reviewer", OperationID: keyHash64}},
			{"ctl.4.reviewer." + keyHash32, rolelease.KeyInfo{Kind: rolelease.KindControlOperation, Bucket: leases, Generation: 4, Role: "reviewer", OperationID: keyHash32}},
			{"ctl.4.PROJ.reviewer." + keyHash32, rolelease.KeyInfo{Kind: rolelease.KindControlOperation, Bucket: leases, Generation: 4, Role: "PROJ.reviewer", OperationID: keyHash32}},
			{"dropped.rebuilt.closed", rolelease.KeyInfo{Kind: rolelease.KindRebuiltClosed, Bucket: leases}},
			{"copy.4.reviewer.12", rolelease.KeyInfo{Kind: rolelease.KindCopyRecord, Bucket: leases, Generation: 4, Role: "reviewer", Sequence: 12}},
			{"copy.67108863.PROJ.reviewer.9007199254740991", rolelease.KeyInfo{Kind: rolelease.KindCopyRecord, Bucket: leases, Generation: rolelease.MaxGeneration, Role: "PROJ.reviewer", Sequence: rolelease.MaxCounter}},
			{"suspended.ses_01holder", rolelease.KeyInfo{Kind: rolelease.KindSuspended, Bucket: succession, Session: "ses_01holder"}},
			{"accounts.moved", rolelease.KeyInfo{Kind: rolelease.KindAccountsMoved, Bucket: leases}},
			{"probe", rolelease.KeyInfo{Kind: rolelease.KindProbe, Bucket: leases}},
			{"markers.4", rolelease.KeyInfo{Kind: rolelease.KindMarkerCheckpoint, Bucket: leases, Generation: 4}},
			{"markers", rolelease.KeyInfo{Kind: rolelease.KindMarkerCheckpoint, Bucket: succession}},
			{"lease.67108863." + longestRoleKey(), rolelease.KeyInfo{Kind: rolelease.KindLease, Bucket: leases, Generation: rolelease.MaxGeneration, Role: longestRoleKey()}},
		} {
			parsed, err := rolelease.ParseKey(row.key)
			want := row.info
			want.Key = row.key
			if err != nil || parsed != want {
				t.Errorf("ParseKey(%.80q) = %+v, %v; want %+v", row.key, parsed, err, want)
			}
			key, err := rolelease.FormatKey(row.info)
			if err != nil || key != row.key {
				t.Errorf("FormatKey(%+v) = %.80q, %v; want %.80q", row.info, key, err, row.key)
			}
		}
	})
}

func TestEveryLeaseBucketKeyOfAnotherFormRefusesWithItsKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tooLongRole := longestRoleKey() + "x"
		for _, row := range []struct {
			key  string
			kind rolelease.Kind
		}{
			{"lease.0.reviewer", rolelease.KindLease},
			{"lease.07.reviewer", rolelease.KindLease},
			{"lease.67108864.reviewer", rolelease.KindLease},
			{"adm.67108864." + keyHash64, rolelease.KindAdmission},
			{"seq.67108864.reviewer.PROJ.12", rolelease.KindIndex},
			{"complete.67108864", rolelease.KindComplete},
			{"fwd.67108864", rolelease.KindForward},
			{"dropped.rebuilt.67108864", rolelease.KindRebuilt},
			{"kimp.67108864.reviewer." + keyHash64, rolelease.KindImportGroup},
			{"kcov.67108864.reviewer", rolelease.KindImportCoverage},
			{"kdec.67108864.reviewer." + keyHash64, rolelease.KindMoveDecision},
			{"ctl.67108864.reviewer", rolelease.KindControlHead},
			{"markers.67108864", rolelease.KindMarkerCheckpoint},
			{"lease.7", rolelease.KindLease},
			{"lease.7.Reviewer", rolelease.KindLease},
			{"lease.7._.reviewer", rolelease.KindLease},
			{"lease.7.FOO.legion-foo-planner", rolelease.KindLease},
			{"lease.7.PROJ.re.viewer", rolelease.KindLease},
			{"lease.7.proj.reviewer", rolelease.KindLease},
			{"lease.67108863." + tooLongRole, rolelease.KindLease},
			{"seq.67108863." + longestRoleKey() + "._.1", rolelease.KindIndex},
			{"kimp.1." + longestRoleKey() + "." + keyHash64, rolelease.KindImportGroup},
			{"kcov.67108863." + tooLongRole + "xx", rolelease.KindImportCoverage},
			{"ctl.67108863." + tooLongRole + "xxx", rolelease.KindControlHead},
			{"ctl.1." + longestRoleKey() + "." + keyHash32, rolelease.KindControlOperation},
			{"adm.7." + strings.ToUpper(keyHash64), rolelease.KindAdmission},
			{"adm.7." + keyHash32, rolelease.KindAdmission},
			{"adm.7", rolelease.KindAdmission},
			{"seq.7.reviewer.PROJ.0", rolelease.KindIndex},
			{"seq.7.reviewer.PROJ.012", rolelease.KindIndex},
			{"seq.7.reviewer.proj.12", rolelease.KindIndex},
			{"seq.7.reviewer.12", rolelease.KindIndex},
			{"complete.0", rolelease.KindComplete},
			{"complete.7.8", rolelease.KindComplete},
			{"fwd", rolelease.KindForward},
			{"dropped.rebuilt", rolelease.KindRebuilt},
			{"dropped.other.7", rolelease.KindRebuilt},
			{"dropped.rebuilt.7.8", rolelease.KindRebuilt},
			{"dropped.closed", rolelease.KindRebuilt},
			{"dropped.rebuilt.closed.7", rolelease.KindRebuilt},
			{"copy.7", rolelease.KindCopyRecord},
			{"copy.7.reviewer", rolelease.KindCopyRecord},
			{"copy.7.12", rolelease.KindCopyRecord},
			{"copy.7.reviewer.0", rolelease.KindCopyRecord},
			{"copy.7.reviewer.012", rolelease.KindCopyRecord},
			{"copy.7.PROJ.re.viewer.12", rolelease.KindCopyRecord},
			{"copy.67108864.reviewer.12", rolelease.KindCopyRecord},
			{"copy.1." + longestRoleKey() + ".9007199254740991", rolelease.KindCopyRecord},
			{"suspended", rolelease.KindSuspended},
			{"suspended.ses.a", rolelease.KindSuspended},
			{"suspended." + strings.Repeat("s", native.NativeSessionIDMaxBytes+1), rolelease.KindSuspended},
			{"kimp.7.reviewer." + keyHash32, rolelease.KindImportGroup},
			{"kimp.7.reviewer", rolelease.KindImportGroup},
			{"kcov.7", rolelease.KindImportCoverage},
			{"kdec.7.reviewer." + keyHash32, rolelease.KindMoveDecision},
			{"kdec.7." + keyHash64, rolelease.KindMoveDecision},
			{"ctl.7", rolelease.KindControlHead},
			{"ctl.7.Reviewer", rolelease.KindControlHead},
			{"ctl.7.reviewer.abc", rolelease.KindControlOperation},
			{"ctl.7.reviewer." + keyHash32[:31], rolelease.KindControlOperation},
			{"ctl.7.reviewer." + strings.ToUpper(keyHash64), rolelease.KindControlOperation},
			{"ctl.7.PROJ.reviewer.x.y", rolelease.KindControlOperation},
			{"markers.0", rolelease.KindMarkerCheckpoint},
			{"markers.7.8", rolelease.KindMarkerCheckpoint},
			{"stamp.7", rolelease.KindUnknownForm},
			{"accounts.moved.7", rolelease.KindUnknownForm},
			{"probe.7", rolelease.KindUnknownForm},
			{"lease_x", rolelease.KindUnknownForm},
			{"", rolelease.KindUnknownForm},
			{"hold", rolelease.KindUnknownForm},
			{"hold.barriers", rolelease.KindUnknownForm},
		} {
			_, err := rolelease.ParseKey(row.key)
			var refused *rolelease.DecodeError
			if !errors.As(err, &refused) || refused.Kind != row.kind || !errors.Is(err, rolelease.ErrMalformed) {
				t.Errorf("ParseKey(%.80q) = %v; want a refusal of kind %s", row.key, err, row.kind)
			}
		}
		var refused *rolelease.DecodeError
		if _, err := rolelease.FormatKey(rolelease.KeyInfo{Kind: rolelease.KindImportGroup, Generation: 1, Role: longestRoleKey(), GroupID: keyHash64}); !errors.As(err, &refused) || refused.Kind != rolelease.KindImportGroup {
			t.Errorf("FormatKey builds a kimp key whose KV subject is past %d bytes: %v", native.SubjectMaxBytes, err)
		}
		for _, key := range []string{"hold.barrier", "hold.barrier.0123", "hold.barrier.a.b.c", "wake-key", "roles-fence"} {
			info, err := rolelease.ParseKey(key)
			if err != nil || info.Kind != rolelease.KindOtherOwner || info.Generation != 0 {
				t.Errorf("ParseKey(%q) = %+v, %v; want another owner's key of no generation", key, info, err)
			}
		}
	})
}
