package outbox

func readNotices() string {
	return `{"seq":1,"next_by_subj":"notifications.envoy.kept.expired.>"}` // want `string holding "next_by_subj" names a stored-message read by subject`
}
