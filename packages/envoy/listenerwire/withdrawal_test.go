package listenerwire

import "testing"

func TestWithdrawalKeysKeepPublishedEncoding(t *testing.T) {
	t.Parallel()
	const role = "legion-capture-controller"
	const original = "legion-outbox:12:1796011200000000"
	const mark = "d1b4c7f6e0f92377dffaa9e53687cbe510f00da0190d4a771b82c4c3da308b38"
	const report = "envoy.dead-letter.withdrawn.d1b4c7f6e0f92377dffaa9e53687cbe510f00da0190d4a771b82c4c3da308b38"
	if got := WithdrawalMarkKey(role, original); got != mark {
		t.Fatalf("mark key = %q; want %q", got, mark)
	}
	if got := WithdrawalReportKey(role, original); got != report {
		t.Fatalf("report key = %q; want %q", got, report)
	}
}
