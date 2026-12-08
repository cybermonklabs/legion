package cijobs

import (
	"errors"
	"fmt"
	"time"
)

const (
	CompactEncoder   = "encoder"
	CompactFieldList = "field-list"
)

// FieldListIdentity names a producer field list by its document and version, and the commit of
// the transformation code that applies it to collected records.
type FieldListIdentity struct {
	Document             string `json:"document"`
	Version              int    `json:"version"`
	TransformationCommit string `json:"transformation_commit"`
}

// CompactSource is the input that computes a kind's compact size, a tagged choice: an encoder
// candidate, or a field list.
type CompactSource struct {
	Kind      string             `json:"kind"`
	Encoder   *EncoderCandidate  `json:"encoder,omitempty"`
	FieldList *FieldListIdentity `json:"field_list,omitempty"`
}

func (s *CompactSource) UnmarshalJSON(raw []byte) error {
	type plain CompactSource
	var p plain
	if err := strictDataRow(raw, &p); err != nil {
		return err
	}
	if err := CompactSource(p).Validate(); err != nil {
		return err
	}
	*s = CompactSource(p)
	return nil
}

// Validate holds a source to exactly one complete tagged identity.
func (s CompactSource) Validate() error {
	switch s.Kind {
	case CompactEncoder:
		if s.Encoder == nil || s.FieldList != nil {
			return errors.New("an encoder source names its encoder and no field list")
		}
		return s.Encoder.Validate()
	case CompactFieldList:
		if s.FieldList == nil || s.Encoder != nil {
			return errors.New("a field-list source names its field list and no encoder")
		}
		f := s.FieldList
		if f.Document == "" || f.Version < 1 || !fullCommit.MatchString(f.TransformationCommit) {
			return errors.New("a field list names its document, its integer version and its transformation's full commit")
		}
		return nil
	}
	return fmt.Errorf("compact source kind %q is neither %q nor %q", s.Kind, CompactEncoder, CompactFieldList)
}

// Deployment evidence states. Only an observed build's own format bytes can support a MEASURED
// compact size; the other states leave every encoder-computed size an honest MODEL.
const (
	DeployNone            = "none"
	DeployHashUnavailable = "hash-unavailable"
	DeployObserved        = "observed"
)

// DeployedFormat is what was read of the compact format the producer's deployed build writes. An
// observed state names the build, the byte source its format bytes were read from, the command
// that read them, when, and their SHA-256; a commit, an OCI revision or a health endpoint's commit
// identifies a build but is no format hash.
type DeployedFormat struct {
	State        string    `json:"state"`
	Build        string    `json:"build,omitempty"`
	ByteSource   string    `json:"byte_source,omitempty"`
	ReadCommand  string    `json:"read_command,omitempty"`
	ReadAt       time.Time `json:"read_at,omitzero"`
	FormatSHA256 string    `json:"format_sha256,omitempty"`
}

func (d DeployedFormat) Validate() error {
	switch d.State {
	case DeployNone:
		if d.FormatSHA256 != "" {
			return errors.New("no deployed format names no format hash")
		}
		return nil
	case DeployHashUnavailable:
		if d.Build == "" || d.FormatSHA256 != "" {
			return errors.New("a build whose format hash is unavailable names the build and no hash")
		}
		return nil
	case DeployObserved:
		if d.Build == "" || d.ByteSource == "" || d.ReadCommand == "" || d.ReadAt.IsZero() || !sha256Pattern.MatchString(d.FormatSHA256) {
			return errors.New("an observed deployed format names its build, the byte source and command its format bytes were read with, the read time and their sha256")
		}
		return nil
	}
	return fmt.Errorf("deployment state %q is not %q, %q or %q", d.State, DeployNone, DeployHashUnavailable, DeployObserved)
}

// observedFormat is the format hash a valid observed deployment read, or empty.
func (d *DeployedFormat) observedFormat() string {
	if d == nil || d.State != DeployObserved || d.Validate() != nil {
		return ""
	}
	return d.FormatSHA256
}

// CompactMark is the mark a compact size computed from source may carry, with its basis. A size
// is MEASURED only from an encoder whose format SHA-256 equals the hash read from the observed
// deployed build, with every input the size uses MEASURED; every other encoder size is MODEL with
// its format's SHA-256, and a field-list size is always MODEL with its document, version and
// transformation commit. uses is what the size actually uses; an unused default is not in it.
func CompactMark(source CompactSource, deployed *DeployedFormat, uses []UsedInput) (string, string) {
	if err := source.Validate(); err != nil {
		return Model, "no valid compact input identity: " + err.Error()
	}
	if source.Kind == CompactFieldList {
		f := source.FieldList
		return Model, fmt.Sprintf("MODEL: field list %s version %d applied by transformation commit %s", f.Document, f.Version, f.TransformationCommit)
	}
	format := source.Encoder.Format.SHA256
	basis := "encoder format sha256 " + format
	switch observed := deployed.observedFormat(); {
	case observed == "":
		return Model, "MODEL: " + basis + "; no format hash was read from a deployed build"
	case observed != format:
		return Model, "MODEL: " + basis + " differs from deployed build " + deployed.Build + "'s format sha256 " + observed
	case inputMark(uses, true, true, true) == Model:
		return Model, "MODEL: " + basis + " equals deployed build " + deployed.Build + "'s, and an input the size uses is a model"
	}
	return Measured, "MEASURED: " + basis + " equals the format hash read from deployed build " + deployed.Build + " (" + deployed.ReadCommand + " at " + deployed.ReadAt.UTC().Format(time.RFC3339) + ") and every input the size uses is measured"
}

// CheckCompactMark refuses a claimed mark the evidence does not support. MODEL is honest for any
// valid source whatever the deployment shows, a matching one included.
func CheckCompactMark(claimed string, source CompactSource, deployed *DeployedFormat, uses []UsedInput) error {
	if err := source.Validate(); err != nil {
		return fmt.Errorf("a compact size with no valid input identity: %w", err)
	}
	switch claimed {
	case Model:
		return nil
	case Measured:
		if mark, basis := CompactMark(source, deployed, uses); mark != Measured {
			return errors.New("the compact size is marked MEASURED but its evidence gives " + basis)
		}
		return nil
	}
	return fmt.Errorf("mark %q is neither %s nor %s", claimed, Measured, Model)
}
