package nativeclient

// UnfollowInHandle is the unfollow that UnfollowInEachContext steps while Handle of ticket runs.
func UnfollowInHandle(in ChangeTopics, ticket uint64) ChangeTopics {
	in.handleTicket = ticket
	return in
}
