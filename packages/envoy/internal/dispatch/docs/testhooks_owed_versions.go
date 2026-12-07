package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// The owed-version hooks arm a fault on one document's version writes and on their payments of the
// block index the document's latest version still owes (OwedVersionFault), which a test arms in
// its own process or over HTTP on a running server, report each committed pass over an owed
// document's block index, with how long it held the document owner's lock (OwedIndexPass), and
// run a test's own code before each try of a version write, once its payment is made
// (BeforeOwedVersionTryForTest). A service built without Deps.TestHooks holds none of this:
// s.hooks is nil, each seam below is a nil check, and each exported hook answers ErrTestHooksOff.

// OwedVersionFault is a fault a test arms on one document's version writes on this process and on
// their payments of the block index the document's latest version still owes
// (ArmOwedVersionFaultForTest, which PUT /api/v1/artifacts/{id}/_test/owed-version-faults/{fault}
// calls): the payment's failure, which a write must refuse; a write that pays inside its own
// transaction; and a write that goes on over a payment that failed. A fault stays armed for its
// document until the process ends, and the faults armed for one document add up.
type OwedVersionFault string

const (
	// FaultFailedPayment fails each pass over the document's owed block index (indexOwedDocument)
	// once it has written the document's rows and before it commits, so they roll back and the
	// debt stands: a version write's payment fails, and the write is refused (ErrBlockIndexOwed).
	// The failure wraps ErrServiceUnavailable, which a document's own error answers 503, so the
	// write's refusal answers as the debt's whatever its cause carries.
	FaultFailedPayment OwedVersionFault = "failed-payment"
	// FaultPaidInside has the document's version write open its transaction with no payment
	// before it and make the payment inside it instead, from its read of the debt under the owner
	// lock (OwesBlockIndex), on the write's own context, which holds that transaction's
	// connection: the pool refuses the payment's first read there (store.ErrNestedAcquire), and
	// the write answers that refusal as a payment that failed.
	FaultPaidInside OwedVersionFault = "paid-inside"
	// FaultGoneOn lets the document's version write go on over a payment that failed, as though
	// the pass had left the debt on purpose: with FaultFailedPayment, the write writes its version
	// and answers success.
	FaultGoneOn OwedVersionFault = "gone-on"
)

// OwedVersionFaults is every fault ArmOwedVersionFaultForTest arms, which the refusal of another
// names.
var OwedVersionFaults = []OwedVersionFault{FaultFailedPayment, FaultPaidInside, FaultGoneOn}

var (
	// ErrOwedVersionFault refuses a fault ArmOwedVersionFaultForTest does not know.
	ErrOwedVersionFault = errors.New("unknown owed-version fault")
	// errOwedIndexPassFault is the failure FaultFailedPayment gives a pass over the document's
	// owed block index (owedIndexPassFault).
	errOwedIndexPassFault = fmt.Errorf("the test hook failed-payment fails the pass over the document's owed block index before its commit: %w", ErrServiceUnavailable)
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
// the hook each pass over an owed document's index runs once it has committed, the hook a version
// write runs before each try, and, per document, the faults ArmOwedVersionFaultForTest armed for
// it.
type owedVersionHooks struct {
	pass      func(OwedIndexPass)
	beforeTry func(artifactID string)
	faults    map[string][]OwedVersionFault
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

// BeforeOwedVersionTryForTest sets the hook a version write runs before each try of its
// transaction (WriteAfterPayingOwedBlockIndex), once that try's payment is made and before the try
// begins, with the document the try paid, empty for a try that paid none. What the hook commits
// lands between the try's payment and its owner lock. The hook runs on the write's own goroutine,
// for every write run through WriteAfterPayingOwedBlockIndex, those the hook makes itself
// included; nil clears it.
func (s *Service) BeforeOwedVersionTryForTest(hook func(artifactID string)) error {
	h := s.hooks
	if h == nil {
		return ErrTestHooksOff
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.owedVersions.beforeTry = hook
	return nil
}

// beforeOwedVersionTry runs the hook BeforeOwedVersionTryForTest set with artifactID, outside mu,
// and does nothing where hooks are off or none is set.
func (h *testHooks) beforeOwedVersionTry(artifactID string) {
	if h == nil {
		return
	}
	h.mu.Lock()
	hook := h.owedVersions.beforeTry
	h.mu.Unlock()
	if hook != nil {
		hook(artifactID)
	}
}
