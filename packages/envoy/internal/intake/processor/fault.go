package processor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// FaultExitCode distinguishes the operator's planted crash from boot and settings failures.
const FaultExitCode = 3

type faultTarget struct {
	repository, sha string
}

// ArmFault is called only by POST /admin/fault. The allow-list is the safety boundary even
// where the optional private-projects bucket is absent or the processor cannot read it.
func (p *Processor) ArmFault(ctx context.Context, repository, sha string) error {
	allowed := false
	for _, entry := range p.config.FaultRepositories {
		if strings.EqualFold(repository, entry) {
			allowed = true
			break
		}
	}
	if !allowed {
		return errors.New("intake fault: repository is not on ENVOY_INTAKE_FAULT_REPOSITORIES")
	}
	if len(sha) != 40 && len(sha) != 64 {
		return errors.New("intake fault: sha must be a full hexadecimal head SHA")
	}
	for _, c := range sha {
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
			return errors.New("intake fault: sha must be hexadecimal")
		}
	}
	private, err := p.privateRepository(ctx, repository)
	if err != nil {
		return errors.New("intake fault: could not check the readable private-projects bucket")
	}
	if private {
		return errors.New("intake fault: repository belongs to a private project")
	}
	p.fault.Store(&faultTarget{repository: repository, sha: sha})
	return nil
}

func (p *Processor) privateRepository(ctx context.Context, repository string) (bool, error) {
	kv, err := bus.OpenKeyValue(ctx, p.config.Bus.Connection(), p.config.Bus.JS(), bus.PrivateProjectsBucket)
	if err != nil {
		if errors.Is(err, nats.ErrBucketNotFound) || errors.Is(err, bus.ErrPublishDenied) {
			// Like the listener's bucket contract, absence or refused access names no private
			// project. The explicit repository allow-list remains mandatory in either case.
			return false, nil
		}
		var apiErr *nats.APIError
		if errors.As(err, &apiErr) && apiErr.Code == 403 {
			return false, nil
		}
		return false, err
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return false, err
	}
	keys, err := kv.StoredKeys(ctx, ">", state.LastSeq)
	if err != nil {
		return false, err
	}
	for _, key := range keys {
		entry, err := kv.GetFromLeader(ctx, key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		// No writer is deployed yet. Accept the provisional list and object encodings;
		// both name repositories as owner/repo, matched without case distinctions.
		var repositories []string
		if err := json.Unmarshal(entry.Value(), &repositories); err != nil {
			var project struct {
				Repositories []string `json:"repositories"`
			}
			if err := json.Unmarshal(entry.Value(), &project); err != nil {
				return false, fmt.Errorf("decode private project: %w", err)
			}
			repositories = project.Repositories
		}
		for _, name := range repositories {
			if strings.EqualFold(name, repository) {
				return true, nil
			}
		}
	}
	return false, nil
}

// afterSettlement runs only after the summary publisher succeeded, before it returns to
// cistore's mark. No delivery envelope or CI-lane observation passes through this hook.
func (p *Processor) afterSettlement(item contracts.Envelope) error {
	target := p.fault.Load()
	if target == nil {
		return nil
	}
	var head struct {
		Repository string `json:"repo"`
		SHA        string `json:"sha"`
	}
	if json.Unmarshal([]byte(item.Payload), &head) != nil || !strings.EqualFold(head.Repository, target.repository) || !strings.EqualFold(head.SHA, target.sha) {
		return nil
	}
	if !p.fault.CompareAndSwap(target, nil) {
		return nil
	}
	p.config.Logger.Error("intake fault fired after settlement publish before mark", slog.String("repository", target.repository), slog.String("sha", target.sha))
	exit := p.config.FaultExit
	if exit == nil {
		exit = os.Exit
	}
	exit(FaultExitCode)
	// A test exit may return, but must never let the summary loop mark this publication.
	return errors.New("intake fault: exit returned before settlement mark")
}
