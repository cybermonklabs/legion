package codegraphsched

import (
	"cmp"
	"fmt"

	"github.com/sjawhar/envoy/internal/codegraphbases/buildersettings"
)

// DiskProfile describes a measured ephemeral storage allocation for one builder mode and compute class.
type DiskProfile = buildersettings.DiskProfile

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
	entries, err := buildersettings.ParseDiskProfiles(raw)
	if err != nil {
		return DiskProfiles{}, err
	}
	profiles := DiskProfiles{byKey: make(map[diskProfileKey]DiskProfile, len(entries))}
	for _, profile := range entries {
		profiles.byKey[diskProfileKey{profile.RepositoryID, profile.EngineHash, profile.Mode, profile.ComputeClass}] = profile
	}
	return profiles, nil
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
