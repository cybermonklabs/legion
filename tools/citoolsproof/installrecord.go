package citoolsproof

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
)

// InstallRequest describes one completed install. Window starts before the real
// caller runs. PinnedDigest is the installed object's verified pin (or the digest
// of the member read from a verified archive). Receipt consumption is owned by
// this request's caller, and happens only after a record is written successfully.
type InstallRequest struct {
	Case              string
	Tuple             Tuple
	Inventory         Inventory
	Window            ObservationWindow
	ExitStatus        int
	InstalledPath     string
	PinnedDigest      string
	ExpectedMode      os.FileMode
	Executable        bool
	ExpectedSource    string
	Receipts          []SourceReceipt
	SingleSource      *SingleSourceReceipt
	VersionPin        string
	VersionExitStatus int
	VersionStdout     []byte
	VersionStderr     []byte
}

// SingleSourceReceipt is an exact-URL transfer and its consumed state. Keep one
// instance for the install window; copying it would lose its consumption history.
type SingleSourceReceipt struct {
	Receipt  SourceReceipt `json:"receipt"`
	Consumed bool          `json:"consumed"`
}

// CheckSingleSourceReceipt requires this install's successful exact-URL GET.
// Reading cached bytes, a HEAD, a failed transfer or a consumed receipt proves none.
func CheckSingleSourceReceipt(receipt *SingleSourceReceipt, row, exactURL string, window ObservationWindow) error {
	if receipt == nil || receipt.Consumed {
		return errors.New("no unconsumed single-source receipt")
	}
	if err := obsWindow(window); err != nil {
		return err
	}
	r := receipt.Receipt
	if err := obsReceipt(r, window, row); err != nil {
		return err
	}
	u, err := url.Parse(exactURL)
	if err != nil || u.Scheme != "https" || u.Hostname() != "github.com" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !strings.Contains(u.Path, "/releases/download/") || r.URL != exactURL || r.Kind != "transfer" || r.Source != "github-release" {
		return errors.New("no successful exact-URL single-source download")
	}
	return nil
}

// SelectInstallSource reads current-window observations rather than trusting a
// caller's source label. Corrupted bytes and ambiguous successful sources refuse.
// An observed primary 504 establishes the declared alternate only for this row.
func SelectInstallSource(row InventoryRow, window ObservationWindow, receipts []SourceReceipt) (SourceReceipt, error) {
	if err := obsWindow(window); err != nil {
		return SourceReceipt{}, err
	}
	var selected SourceReceipt
	for _, receipt := range receipts {
		if receipt.Row != row.Row || receipt.WindowID != window.ID || receipt.ObservedAt.Before(window.StartedAt) || receipt.ObservedAt.After(window.EndedAt) {
			continue
		}
		if receipt.Corrupt {
			return SourceReceipt{}, errors.New("received corrupted bytes in this install window")
		}
		if receipt.Kind != "transfer" {
			continue
		}
		if err := obsReceipt(receipt, window, row.Row); err != nil {
			continue
		}
		if !slices.Contains(row.Sources, receipt.Source) {
			return SourceReceipt{}, errors.New("transfer used an undeclared source")
		}
		if selected.ID != "" && selected.Source != receipt.Source {
			return SourceReceipt{}, errors.New("more than one source served this install")
		}
		selected = receipt
	}
	if selected.ID != "" {
		return selected, nil
	}
	if len(row.Sources) != 2 {
		return SourceReceipt{}, errors.New("no observed source transfer")
	}
	primary, err := url.Parse(row.PrimaryURL)
	if err != nil {
		return SourceReceipt{}, err
	}
	for _, receipt := range receipts {
		if receipt.Kind != "proxy-refusal" || receipt.Source != row.Sources[1] || (primary.Hostname() != "" && !strings.EqualFold(receipt.Host, primary.Hostname())) {
			continue
		}
		if err := obsReceipt(receipt, window, row.Row); err == nil {
			return receipt, nil
		}
	}
	return SourceReceipt{}, errors.New("no observation says which source served this install")
}

// ObserveInstall reads, hashes and checks the actual installed file before
// encoding any record. A failed process never appends a successful install.
func ObserveInstall(w io.Writer, request InstallRequest) (Observation, error) {
	var observation Observation
	if request.ExitStatus != 0 {
		return observation, fmt.Errorf("install exited %d", request.ExitStatus)
	}
	tuples, err := RequiredTuples(request.Inventory, request.Tuple.Architecture)
	if err != nil {
		return observation, err
	}
	if !slices.Contains(tuples, request.Tuple) {
		return observation, errors.New("install has no inventory tuple")
	}
	var row InventoryRow
	for _, candidate := range request.Inventory.Rows {
		if candidate.Row == request.Tuple.Row {
			row = candidate
			break
		}
	}
	var receipt SourceReceipt
	if row.Declined {
		if err := CheckSingleSourceReceipt(request.SingleSource, row.Row, row.PrimaryURL, request.Window); err != nil {
			return observation, err
		}
		receipt = request.SingleSource.Receipt
	} else {
		receipt, err = SelectInstallSource(row, request.Window, request.Receipts)
		if err != nil {
			return observation, err
		}
	}
	if request.ExpectedSource != "" && receipt.Source != request.ExpectedSource {
		return observation, errors.New("observed source differs from expected source")
	}
	if !obsDigest.MatchString(request.PinnedDigest) {
		return observation, errors.New("missing installed-object digest pin")
	}
	file, err := os.Open(request.InstalledPath)
	if err != nil {
		return observation, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return observation, err
	}
	if !info.Mode().IsRegular() {
		return observation, errors.New("installed object is not a regular file")
	}
	changedAt := info.ModTime()
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		changedAt = time.Unix(stat.Ctim.Sec, stat.Ctim.Nsec)
	}
	if changedAt.Before(request.Window.StartedAt) {
		return observation, errors.New("installed object predates this install window")
	}
	if request.ExpectedMode != 0 && info.Mode().Perm() != request.ExpectedMode.Perm() {
		return observation, errors.New("installed object has the wrong mode")
	}
	if (request.Executable || request.VersionPin != "") && info.Mode().Perm()&0o111 == 0 {
		return observation, errors.New("installed object is not executable")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return observation, err
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if digest != request.PinnedDigest {
		return observation, errors.New("installed bytes are not the pinned ones")
	}
	if request.VersionPin != "" {
		if err := CheckVersion(request.VersionPin, request.VersionExitStatus, request.VersionStdout, request.VersionStderr); err != nil {
			return observation, err
		}
	}
	observedAt := time.Now().UTC()
	observation = Observation{Case: request.Case, Row: request.Tuple.Row, Architecture: request.Tuple.Architecture, Caller: request.Tuple.Caller, Window: request.Window, SourceReceipt: receipt, ExitStatus: request.ExitStatus, InstalledPath: request.InstalledPath, Digest: digest, PinnedDigest: request.PinnedDigest, Mode: uint32(info.Mode().Perm()), ChangedAt: changedAt.UTC(), ObservedAt: observedAt}
	if err := WriteObservations(w, []Observation{observation}); err != nil {
		return Observation{}, err
	}
	if request.SingleSource != nil && row.Declined {
		request.SingleSource.Consumed = true
	}
	return observation, nil
}

// CheckVersion keeps the version process's exit separate from both captured
// streams. Match complete version components, allowing v prefixes and build metadata.
// Fork tags may answer their upstream version before a dash suffix.
func CheckVersion(pin string, exitStatus int, stdout, stderr []byte) error {
	if exitStatus != 0 {
		return fmt.Errorf("version process exited %d", exitStatus)
	}
	if strings.TrimSpace(pin) == "" {
		return errors.New("missing version pin")
	}
	pin = strings.TrimPrefix(pin, "v")
	base, _, _ := strings.Cut(pin, "-")
	for word := range strings.FieldsFuncSeq(string(stdout), func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || strings.ContainsRune("._+-", r))
	}) {
		word = strings.TrimPrefix(word, "v")
		version, _, _ := strings.Cut(word, "+")
		if word == pin || version == pin || base != "" && version == base {
			return nil
		}
	}
	return errors.New("version answer does not match the pin")
}

// InstalledToolReading keeps command results apart from the object to inspect.
// Stdout/Stderr are captured independently by the caller's exec.CommandContext.
type InstalledToolReading struct {
	Name         string
	Path         string
	PinnedDigest string
	VersionPin   string
	ExitStatus   int
	Stdout       []byte
	Stderr       []byte
}

// InstalledState is a filesystem reading, not a per-tool verdict.
type InstalledState struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Present bool   `json:"present"`
	Digest  string `json:"digest"`
	Mode    uint32 `json:"mode"`
}

// ReadFinalInstalledState inspects every later tool after an earlier failure and
// every refused path, including both bun and bunx and dangling symlinks.
func ReadFinalInstalledState(tools []InstalledToolReading, refusedPaths []string) ([]InstalledState, error) {
	states := make([]InstalledState, 0, len(tools)+len(refusedPaths))
	var problems []error
	for _, tool := range tools {
		state := InstalledState{Name: tool.Name, Path: tool.Path}
		file, err := os.Open(tool.Path)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", tool.Name, err))
		} else {
			info, statErr := file.Stat()
			if statErr != nil {
				problems = append(problems, statErr)
			} else if !info.Mode().IsRegular() {
				problems = append(problems, fmt.Errorf("%s: not a runnable file", tool.Name))
			} else {
				state.Present = true
				state.Mode = uint32(info.Mode().Perm())
				if info.Mode().Perm()&0o111 == 0 {
					problems = append(problems, fmt.Errorf("%s: not a runnable file", tool.Name))
				}
				hash := sha256.New()
				if _, err := io.Copy(hash, file); err != nil {
					problems = append(problems, err)
				} else {
					state.Digest = hex.EncodeToString(hash.Sum(nil))
					if tool.PinnedDigest != "" && state.Digest != tool.PinnedDigest {
						problems = append(problems, fmt.Errorf("%s: installed digest differs", tool.Name))
					}
				}
			}
			if err := file.Close(); err != nil {
				problems = append(problems, err)
			}
		}
		if err := CheckVersion(tool.VersionPin, tool.ExitStatus, tool.Stdout, tool.Stderr); err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", tool.Name, err))
		}
		states = append(states, state)
	}
	for _, path := range refusedPaths {
		state := InstalledState{Path: path}
		_, err := os.Lstat(path)
		if err == nil {
			state.Present = true
			problems = append(problems, fmt.Errorf("refused object remains at %s", path))
		} else if !os.IsNotExist(err) {
			problems = append(problems, err)
		}
		states = append(states, state)
	}
	return states, errors.Join(problems...)
}
