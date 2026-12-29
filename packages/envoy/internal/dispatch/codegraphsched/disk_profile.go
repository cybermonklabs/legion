package codegraphsched

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/util/validation"
	strictjson "sigs.k8s.io/json"
)

// DiskProfile describes a measured ephemeral storage allocation for one builder mode and compute class.
type DiskProfile struct {
	Version        int     `json:"version"`
	RepositoryID   int64   `json:"repositoryId,omitempty"`
	EngineHash     string  `json:"engineHash,omitempty"`
	Mode           JobKind `json:"mode"`
	ComputeClass   string  `json:"computeClass"`
	RequiredBytes  int64   `json:"requiredBytes"`
	RequestBytes   int64   `json:"requestBytes"`
	LimitBytes     int64   `json:"limitBytes"`
	AvailableBytes int64   `json:"availableBytes"`
}

// DiskProfiles holds the deployment's validated disk measurements. Its zero value admits no jobs.
type DiskProfiles struct {
	byKey map[diskProfileKey]DiskProfile
}

type diskProfileKey struct {
	repositoryID int64
	engineHash   string
	mode         JobKind
	computeClass string
}

// ParseDiskProfiles validates a JSON array of measured disk profiles before any profile can be used.
func ParseDiskProfiles(raw string) (DiskProfiles, error) {
	var entries []struct {
		DiskProfile
		RepositoryID json.RawMessage `json:"repositoryId"`
		EngineHash   json.RawMessage `json:"engineHash"`
	}
	strictErrors, err := strictjson.UnmarshalStrict([]byte(raw), &entries)
	if err != nil {
		return DiskProfiles{}, fmt.Errorf("read CodeGraph disk profiles: %w", err)
	}
	if len(strictErrors) != 0 {
		return DiskProfiles{}, fmt.Errorf("read CodeGraph disk profiles: %w", errors.Join(strictErrors...))
	}
	if len(entries) == 0 {
		return DiskProfiles{}, fmt.Errorf("expected a nonempty array of CodeGraph disk profiles")
	}
	profiles := DiskProfiles{byKey: make(map[diskProfileKey]DiskProfile, len(entries))}
	for i, entry := range entries {
		profile := entry.DiskProfile
		if profile.Mode == KindList {
			if entry.RepositoryID != nil || entry.EngineHash != nil {
				return DiskProfiles{}, fmt.Errorf("CodeGraph disk profile %d: list must omit repositoryId and engineHash", i+1)
			}
		} else if json.Unmarshal(entry.RepositoryID, &profile.RepositoryID) != nil || json.Unmarshal(entry.EngineHash, &profile.EngineHash) != nil {
			return DiskProfiles{}, fmt.Errorf("CodeGraph disk profile %d: expected integer repositoryId and string engineHash", i+1)
		}
		if err := validateDiskProfile(profile); err != nil {
			return DiskProfiles{}, fmt.Errorf("CodeGraph disk profile %d: %w", i+1, err)
		}
		key := diskProfileKey{profile.RepositoryID, profile.EngineHash, profile.Mode, profile.ComputeClass}
		if _, exists := profiles.byKey[key]; exists {
			return DiskProfiles{}, fmt.Errorf("CodeGraph disk profile %d: duplicate repository, engine, mode and compute class", i+1)
		}
		profiles.byKey[key] = profile
	}
	return profiles, nil
}

func validateDiskProfile(profile DiskProfile) error {
	if profile.Version != 1 {
		return fmt.Errorf("expected version 1, got %d", profile.Version)
	}
	switch profile.Mode {
	case KindList:
	case KindUpdate, KindFull, KindInitializeIndex, KindWithdraw, KindBucketGC, KindRetire, KindFetchProbe:
		if profile.RepositoryID <= 0 || !hashPattern.MatchString(profile.EngineHash) {
			return fmt.Errorf("%s needs a positive repositoryId and a lowercase 64-digit engineHash", profile.Mode)
		}
	default:
		return fmt.Errorf("unknown mode %q", profile.Mode)
	}
	if profile.ComputeClass == "" || len(validation.IsValidLabelValue(profile.ComputeClass)) != 0 {
		return fmt.Errorf("computeClass must be a nonempty Kubernetes label value")
	}
	if profile.RequiredBytes <= 0 || profile.RequestBytes < profile.RequiredBytes ||
		profile.LimitBytes < profile.RequestBytes || profile.AvailableBytes < profile.LimitBytes {
		return fmt.Errorf("expected 0 < requiredBytes <= requestBytes <= limitBytes <= availableBytes")
	}
	return nil
}

// Lookup returns the profile for the exact identity and placement of a job.
func (p DiskProfiles) Lookup(repositoryID int64, engineHash string, mode JobKind, computeClass string) (DiskProfile, error) {
	if profile, ok := p.byKey[diskProfileKey{repositoryID, engineHash, mode, computeClass}]; ok {
		return profile, nil
	}
	return DiskProfile{}, fmt.Errorf("%w: no measured disk profile for repository %d, engine %q, mode %q, class %q",
		ErrJobRefused, repositoryID, engineHash, mode, computeClass)
}

// RequireChainProfiles checks all modes needed before using an enrolled source and engine.
func (p DiskProfiles) RequireChainProfiles(repositoryID int64, engineHash, spotClass, onDemandClass string) error {
	if _, err := p.Lookup(repositoryID, engineHash, KindFull, onDemandClass); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if _, err := p.Lookup(repositoryID, engineHash, KindUpdate, spotClass); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if _, err := p.Lookup(repositoryID, engineHash, KindInitializeIndex, spotClass); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return nil
}

// AdmissionProfile picks a measured shape for a server-side dry run of a mode and class.
func (p DiskProfiles) AdmissionProfile(mode JobKind, computeClass string) (DiskProfile, error) {
	var selected DiskProfile
	for _, profile := range p.byKey {
		if profile.Mode != mode || profile.ComputeClass != computeClass {
			continue
		}
		if cmp.Or(cmp.Compare(profile.RequestBytes, selected.RequestBytes),
			cmp.Compare(profile.LimitBytes, selected.LimitBytes),
			cmp.Compare(profile.RepositoryID, selected.RepositoryID),
			cmp.Compare(profile.EngineHash, selected.EngineHash)) > 0 {
			selected = profile
		}
	}
	if selected.RequestBytes == 0 {
		return DiskProfile{}, fmt.Errorf("%w: no measured disk profile for admission of mode %q, class %q", ErrJobRefused, mode, computeClass)
	}
	return selected, nil
}
