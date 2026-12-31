//go:build !testhooks

package cireconcile

import "github.com/cybermonklabs/legion/packages/envoy/internal/contracts"

type passHooks struct{}

func (passHooks) runAfterExpiryCheck() {}

func (passHooks) runAfterHeadsListed([]unreadHead) {}

func (passHooks) runAfterHeadLocked(string, int, string) {}

func (passHooks) runBeforeClear(unreadHead) {}

func (passHooks) runBeforeAnswerWait(int) {}

func (passHooks) runAfterTakenUp(contracts.CIHead, bool) {}
