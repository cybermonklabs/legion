package main // want `copystore: walkKeptRole is no longer declared in package main`

func runTakeoverPass() {}

type sessionRelays struct{}

func (m *sessionRelays) takeOverFrame() {}

func relayCopyFrame() {}

func keepTakenCopy() {}

func storeTakenCopy() {}

func handOverDirectFrame() {}

type roleForwarder struct{}

func (f *roleForwarder) publish() {}

func (f *roleForwarder) finish() {}

func forwardCopy() {}

func refreshStaleRoleForward() {}

func keepRoleLaneMessage() {}

func keepRoleMessage() {}

func storeKeptRoleCopy() {}

type roleSend struct{}

func (s *roleSend) answeredLateForward() {}

func (s *roleSend) standing() {}

func lateFrameWithdrawn() {}

func walkTheKeptRoleLane() {}

func forwardPastLateFrame() {}

func copyTooLargeReason() {}

type endingCopy struct{}

func (c endingCopy) tooLarge() {}

func endCopyTooLarge() {}

func endLaneCopyTooLarge() {}

func markTooLargeFrame() {}

type supersededCopies struct{}

func (s *supersededCopies) take() {}

func endUnkeptCopy() {}

func keptCopyEnding() {}

func keptEndVerdict() {}
