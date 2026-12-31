//go:build !testhooks

package cireconcile

import "github.com/sjawhar/envoy/internal/contracts"

type passHooks struct{}

func (passHooks) runAfterExpiryCheck() {}

func (passHooks) runAfterHeadsListed([]unreadHead) {}

func (passHooks) runAfterHeadLocked(string, int, string) {}

func (passHooks) runBeforeClear(unreadHead) {}

func (passHooks) runBeforeLedgerRead([]string) {}

func (passHooks) runBeforeAnswerWait(int) {}

func (passHooks) runAfterTakenUp(contracts.CIHead, bool) {}
