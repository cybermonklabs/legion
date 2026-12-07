package docs

import (
	"context"
	"errors"
	"slices"
	"time"
)

// The owed-version hooks let a test arm the negative controls of the check c-owed-versions
// (TestAnOwedVersionKeepsItsIndexWhenTheNextVersionIsWritten) on the build it tests, and read how
// long each pass over an owed document's block index held the document owner's lock; and they let
// cmd/dispatch's TestTheRoutesPayAnOwedVersionBeforeTheyWrite (c-owed-versions-routes) arm, over
// HTTP, a fault on one document's writes on a running server: the failure of its payment, and the
// check's two controls (OwedVersionFault). A service built without Deps.TestHooks holds none of
// this: s.hooks is nil, each seam below is a nil check, and each exported hook answers
// ErrTestHooksOff.

// OwedVersionControl is a fault a test arms on a version write's payment of the block index its
// document's latest version still owes (Service.WriteAfterPayingOwedBlockIndex).
type OwedVersionControl string

const (
	// OwedVersionPaidBefore is no fault: the write pays the debt before its transaction opens and
	// reads it again under its owner lock, as every write does where no control is armed.
	OwedVersionPaidBefore OwedVersionControl = ""
	// OwedVersionUnpaid is the write path before the payment: the write pays nothing, so its
	// version is indexed against the rows the index holds and its revision fence clears the
	// earlier version's debt, or it leaves its own version owed and the reconciliation indexes
	// that one alone.
	OwedVersionUnpaid OwedVersionControl = "unpaid"
	// OwedVersionPaidAfter moves the payment behind the write: a write that finds the debt before
	// its transaction opens pays nothing then, and the same payment runs once the write's
	// transaction has committed (Ledger.CommitReading), when the version the write indexed or
	// left owed is the document's latest.
	OwedVersionPaidAfter OwedVersionControl = "paid-after"
	// OwedVersionGoneOn lets a write go on over a payment that failed, as though the pass had left
	// the debt on purpose, where the write is refused without the control.
	OwedVersionGoneOn OwedVersionControl = "gone-on"
	// OwedVersionUnchecked pays before each write as no control does and never reads the debt
	// again under the write's owner lock, so a version another write commits between the payment
	// and that lock is left owed and the write goes on over it.
	OwedVersionUnchecked OwedVersionControl = "unchecked"
)

// OwedVersionFault is a fault a test arms on one document's version writes on this process and on
// their payments of the block index the document's latest version still owes
// (ArmOwedVersionFaultForTest, which PUT /api/v1/artifacts/{id}/_test/owed-version-faults/{fault}
// calls): the payment's failure, which a route must refuse, and the two controls of the check
// c-owed-versions-routes, each a route's write gone wrong. A fault stays armed for its document
// until the process ends, and the faults armed for one document add up.
type OwedVersionFault string

const (
	// FaultFailedPayment fails each pass over the document's owed block index (indexOwedDocument)
	// once it has written the document's rows and before it commits, so they roll back and the
	// debt stands: a version write's payment fails, and the write is refused (ErrBlockIndexOwed).
	FaultFailedPayment OwedVersionFault = "failed-payment"
	// FaultPaidInside has the document's version write open its transaction with no payment
	// before it and make the payment inside it instead, from its read of the debt under the owner
	// lock (OwesBlockIndex), on the write's own context, which holds that transaction's
	// connection: the pool refuses the payment's first read there (store.ErrNestedAcquire), and
	// the write answers that error.
	FaultPaidInside OwedVersionFault = "paid-inside"
	// FaultGoneOn lets the document's version write go on over a payment that failed, as
	// OwedVersionGoneOn lets every write: with FaultFailedPayment, the write writes its version
	// and answers success.
	FaultGoneOn OwedVersionFault = "gone-on"
)

// OwedVersionFaults is every fault ArmOwedVersionFaultForTest arms, which the refusal of another
// names.
var OwedVersionFaults = []OwedVersionFault{FaultFailedPayment, FaultPaidInside, FaultGoneOn}

var (
	// ErrOwedVersionControl refuses a control ArmOwedVersionControlForTest does not know.
	ErrOwedVersionControl = errors.New("unknown owed version control")
	// ErrOwedVersionFault refuses a fault ArmOwedVersionFaultForTest does not know.
	ErrOwedVersionFault = errors.New("unknown owed-version fault")
	// errOwedIndexPassFault is the failure FaultFailedPayment gives a pass over the document's
	// owed block index (owedIndexPassFault).
	errOwedIndexPassFault = errors.New("the test hook failed-payment fails the pass over the document's owed block index before its commit")
)

// OwedIndexPass is one committed pass over an owed document's block index (indexOwedDocument),
// the reconciliation's or a version write's payment: the document, the version it indexed, and
// how long its transaction held the document owner's lock, from the lock to the commit.
type OwedIndexPass struct {
	ArtifactID    string
	Version       int
	HeldOwnerLock time.Duration
}

// owedVersionHooks is the owed-version hooks' state in testHooks, read and written under its mu:
// the control armed, the documents a write under OwedVersionPaidAfter found owing an index before
// its transaction opened, which the payment after that write's commit takes (paidAfter), and the
// hook each pass over an owed document's index runs once it has committed.
type owedVersionHooks struct {
	control   OwedVersionControl
	paidAfter map[string]struct{}
	pass      func(OwedIndexPass)
	// paid is the hook AfterOwedIndexPaymentForTest set, run between each payment of a version
	// write and that write's transaction (WriteAfterPayingOwedBlockIndex).
	paid func(artifactID string)
	// faults is, per document, the faults ArmOwedVersionFaultForTest armed for it.
	faults map[string][]OwedVersionFault
}

// ArmOwedVersionControlForTest arms control on every version write's payment of an owed block
// index the service makes from now on (WriteAfterPayingOwedBlockIndex); OwedVersionPaidBefore
// disarms it.
func (s *Service) ArmOwedVersionControlForTest(control OwedVersionControl) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	switch control {
	case OwedVersionPaidBefore, OwedVersionUnpaid, OwedVersionPaidAfter, OwedVersionGoneOn, OwedVersionUnchecked:
	default:
		return ErrOwedVersionControl
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.owedVersions.control = control
	return nil
}

// ArmOwedVersionFaultForTest arms fault (OwedVersionFaults) on the version writes of artifactID
// this process makes from now on and on their payments of the document's owed block index, beside
// any fault armed for it already.
func (s *Service) ArmOwedVersionFaultForTest(artifactID string, fault OwedVersionFault) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	if !slices.Contains(OwedVersionFaults, fault) {
		return ErrOwedVersionFault
	}
	h.mu.Lock()
	if h.owedVersions.faults == nil {
		h.owedVersions.faults = map[string][]OwedVersionFault{}
	}
	if !slices.Contains(h.owedVersions.faults[artifactID], fault) {
		h.owedVersions.faults[artifactID] = append(h.owedVersions.faults[artifactID], fault)
	}
	h.mu.Unlock()
	s.log().Info("dispatch: test hook armed an owed-version fault", "artifact", artifactID, "fault", string(fault))
	return nil
}

// owedVersionFaulted reports whether fault is armed for artifactID (ArmOwedVersionFaultForTest),
// false where the hooks are off.
func (h *testHooks) owedVersionFaulted(artifactID string, fault OwedVersionFault) bool {
	if h == nil {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.owedVersions.faults[artifactID], fault)
}

// owedIndexPassFault is the failure FaultFailedPayment gives a pass over artifactID's owed block
// index once it has written the document's rows and before it commits (indexOwedDocument), and nil
// where that fault is not armed.
func (h *testHooks) owedIndexPassFault(artifactID string) error {
	if h.owedVersionFaulted(artifactID, FaultFailedPayment) {
		return errOwedIndexPassFault
	}
	return nil
}

// payOwedBlockIndexInsideForTest is the payment FaultPaidInside moves inside a version write's own
// transaction: called from the write's read of the debt under its owner lock (OwesBlockIndex),
// with ctx, the write's own context, it makes the payment a write makes before its transaction
// where no fault is armed (payOwedBlockIndex). Where the fault is not armed it does nothing.
func (s *Service) payOwedBlockIndexInsideForTest(ctx context.Context, artifactID string) error {
	if !s.hooks.owedVersionFaulted(artifactID, FaultPaidInside) {
		return nil
	}
	_, err := s.payOwedBlockIndex(ctx, artifactID)
	return err
}

// AfterOwedIndexPassForTest sets the hook each pass over an owed document's block index runs once
// its transaction has committed (indexOwedDocument), with what it indexed and how long it held the
// document owner's lock. The hook runs on the pass's own goroutine; nil clears it.
func (s *Service) AfterOwedIndexPassForTest(hook func(OwedIndexPass)) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.owedVersions.pass = hook
	return nil
}

// AfterOwedIndexPaymentForTest sets the hook a version write runs between each payment of the
// block index its document owes and the write's own transaction (WriteAfterPayingOwedBlockIndex),
// with the document: the window in which another write can commit a version that owes its index.
// The hook runs on the writing goroutine; nil clears it.
func (s *Service) AfterOwedIndexPaymentForTest(hook func(artifactID string)) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.owedVersions.paid = hook
	return nil
}

// owedIndexPaymentMade runs the hook AfterOwedIndexPaymentForTest set, where one is.
func (h *testHooks) owedIndexPaymentMade(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	hook := h.owedVersions.paid
	h.mu.Unlock()
	if hook != nil {
		hook(artifactID)
	}
}

// owedVersionControl is the control armed, OwedVersionPaidBefore where none is or the hooks are
// off.
func (h *testHooks) owedVersionControl() OwedVersionControl {
	if h == nil {
		return OwedVersionPaidBefore
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.owedVersions.control
}

// owedIndexPassHook is the hook AfterOwedIndexPassForTest set, or nil where hooks are off or none
// is set.
func (h *testHooks) owedIndexPassHook() func(OwedIndexPass) {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	hook := h.owedVersions.pass
	h.mu.Unlock()
	return hook
}

// keepOwedBlockIndexForAfterCommit is the payment under OwedVersionPaidAfter: it reads whether
// the document owes an index as the payment reads it (owedVersion) and, where it does, pays
// nothing and keeps the document for the commit of the write that follows
// (payOwedBlockIndexesAfterCommit). A document that owes nothing is kept for nothing, so the
// write of a version that only then becomes owed is not paid behind its own commit.
func (s *Service) keepOwedBlockIndexForAfterCommit(ctx context.Context, artifactID string) error {
	_, owed, err := s.owedVersion(ctx, artifactID)
	if err != nil || !owed {
		return err
	}
	h := s.hooks
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.owedVersions.paidAfter == nil {
		h.owedVersions.paidAfter = map[string]struct{}{}
	}
	h.owedVersions.paidAfter[artifactID] = struct{}{}
	return nil
}

// payOwedBlockIndexesAfterCommit is the seam of OwedVersionPaidAfter in a committed write
// (Ledger.CommitReading): for each document the write wrote a version of (written) that a payment
// under that control kept, it makes the payment a write makes where no control is armed
// (payOwedBlockIndex). Without the hooks, or with nothing kept, it does nothing.
func (s *Service) payOwedBlockIndexesAfterCommit(ctx context.Context, written []ledgerVersionText) {
	if s == nil || s.hooks == nil || len(written) == 0 {
		return
	}
	h := s.hooks
	h.mu.Lock()
	kept := make([]string, 0, len(written))
	for _, version := range written {
		if _, held := h.owedVersions.paidAfter[version.artifactID]; held {
			delete(h.owedVersions.paidAfter, version.artifactID)
			kept = append(kept, version.artifactID)
		}
	}
	h.mu.Unlock()
	for _, artifactID := range kept {
		if _, err := s.payOwedBlockIndex(ctx, artifactID); err != nil {
			s.log().Error("dispatch: the payment of an owed block index after a write's commit failed", "artifact", artifactID, "error", err)
		}
	}
}
