package model

// WithheldAttemptSQL is true of the comment_deliveries row named row when a listener's report ended
// it: the stream holds its send, and no session was handed it. The error of a session's own answer
// can read as a report's reason does, and error_session_id tells the two apart.
func WithheldAttemptSQL(row string) string {
	return `(` + row + `.state = 'failed' and ` + row + `.error_session_id is null and exists (
		select 1 from delivery_frame_reports frame
		where frame.post_id = ` + row + `.comment_id and frame.withheld_reason = ` + row + `.error))`
}
