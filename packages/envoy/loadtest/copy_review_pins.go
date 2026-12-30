package main

const copyReviewPinSQL = `case when t.content_sha256 = artifact_version_text_sha256(t.artifact_id, t.version)
	then artifact_version_text_sha256(loadtest_copy.uid(t.artifact_id, $1), t.version) else t.content_sha256 end`
