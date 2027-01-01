package reviewed

import (
	"fmt"
	"slices"
)

// NativeStep is the name of the account layout that new servers start with. Placements and the accounts of
// each Family are read under it as under the other steps.
const NativeStep = "native"

// How often the exporting account answers a call: once within nats-server's own time, once within the time of
// a diagnostic read, or in several messages.
const (
	AnswersOnce = "one"
	AnswersRead = "read"
	AnswersMany = "many"
)

// NativeStore is a store of the new servers with the subjects it keeps, the barrier of a repair among them.
type NativeStore struct {
	Stream   string   `json:"stream"`
	Subjects []string `json:"subjects"`
}

// NativeAccount is an account of the layout native with its stores.
type NativeAccount struct {
	Name   string        `json:"name"`
	Stores []NativeStore `json:"stores"`
}

// NativeCrossing is one subject that leaves the account From and is named Local in the account To. Answers is
// "" for a stream.
type NativeCrossing struct{ From, To, Subject, Local, Answers string }

// NativeLayout is the layout native as it was designed: every account, every kind of login that has no place
// there, and every crossing.
type NativeLayout struct {
	Accounts  []NativeAccount
	Absent    []string
	Crossings []NativeCrossing
}

// Native is a copy of the layout native.
func Native() NativeLayout {
	native := loaded().native
	copied := NativeLayout{Absent: slices.Clone(native.Absent), Crossings: slices.Clone(native.Crossings)}
	for _, account := range native.Accounts {
		stores := slices.Clone(account.Stores)
		for index := range stores {
			stores[index].Subjects = slices.Clone(stores[index].Subjects)
		}
		copied.Accounts = append(copied.Accounts, NativeAccount{Name: account.Name, Stores: stores})
	}
	return copied
}

type nativeFile struct {
	Accounts []NativeAccount    `json:"accounts"`
	Absent   []string           `json:"absent"`
	Services []nativeServiceRow `json:"services"`
	Streams  []nativeStreamRow  `json:"streams"`
	Families []nativeFamilyRow  `json:"families"`

	FamiliesHereAlone   []nativeOwnFamilyRow  `json:"families_here_alone"`
	ExceptionsHereAlone []nativeExceptionsRow `json:"exceptions_here_alone"`
}

type nativeServiceRow struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Subject string `json:"subject"`
	Answers string `json:"answers"`
}

type nativeStreamRow struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Subject string `json:"subject"`
	Local   string `json:"local"`
}

type nativeFamilyRow struct {
	Pattern        string   `json:"pattern"`
	WriterAccounts []string `json:"writer_accounts"`
	CaptureAccount string   `json:"capture_account"`
}

type nativeOwnFamilyRow struct {
	Pattern        string   `json:"pattern"`
	Writers        []string `json:"writers"`
	Class          Class    `json:"class"`
	Except         []string `json:"except"`
	WriterAccounts []string `json:"writer_accounts"`
	CaptureAccount string   `json:"capture_account"`
}

type nativeExceptionsRow struct {
	Pattern string   `json:"pattern"`
	Except  []string `json:"except"`
}

func decodeNative(raw []byte, into *reviewedData) error {
	var file nativeFile
	if err := decodeStrict(raw, &file); err != nil {
		return err
	}
	var accounts, stores []string
	for _, account := range file.Accounts {
		if account.Name == "" || slices.Contains(accounts, account.Name) {
			return fmt.Errorf("the account %q has no name or two rows", account.Name)
		}
		accounts = append(accounts, account.Name)
		for _, store := range account.Stores {
			if store.Stream == "" || slices.Contains(stores, store.Stream) {
				return fmt.Errorf("the store %q has no name or two accounts", store.Stream)
			}
			if err := subjectsOnce(store.Subjects); err != nil {
				return fmt.Errorf("the store %s: %w", store.Stream, err)
			}
			stores = append(stores, store.Stream)
		}
	}
	if err := checkNativePlacements(file, accounts, into.placements[NativeStep]); err != nil {
		return err
	}
	crossings, err := nativeCrossings(file, accounts)
	if err != nil {
		return err
	}
	into.native = NativeLayout{Accounts: file.Accounts, Absent: file.Absent, Crossings: crossings}
	return addNativeFamilies(file, accounts, into)
}

func checkNativePlacements(file nativeFile, accounts []string, placements []Placement) error {
	for _, placement := range placements {
		if !slices.Contains(accounts, placement.Account) && placement.Account != "$SYS" && placement.Account != "$G" {
			return fmt.Errorf("%s/%s stands in %q, which is no account", placement.Kind, placement.User, placement.Account)
		}
	}
	for index, kind := range file.Absent {
		if kind == "" || slices.Contains(file.Absent[:index], kind) || slices.ContainsFunc(placements, func(p Placement) bool { return p.Kind == kind }) {
			return fmt.Errorf("the kind %q without a place is empty, named twice or placed", kind)
		}
	}
	return nil
}

func nativeCrossings(file nativeFile, accounts []string) ([]NativeCrossing, error) {
	var crossings []NativeCrossing
	for _, row := range file.Services {
		if !slices.Contains([]string{AnswersOnce, AnswersRead, AnswersMany}, row.Answers) {
			return nil, fmt.Errorf("the service %s from %s to %s answers %q", row.Subject, row.From, row.To, row.Answers)
		}
		crossings = append(crossings, NativeCrossing{From: row.From, To: row.To, Subject: row.Subject, Local: row.Subject, Answers: row.Answers})
	}
	for _, row := range file.Streams {
		crossings = append(crossings, NativeCrossing{From: row.From, To: row.To, Subject: row.Subject, Local: row.Local})
	}
	for index, crossing := range crossings {
		switch {
		case crossing.Subject == "" || crossing.Local == "":
			return nil, fmt.Errorf("a crossing from %s to %s names no subject", crossing.From, crossing.To)
		case !slices.Contains(accounts, crossing.From) || !slices.Contains(accounts, crossing.To) || crossing.From == crossing.To:
			return nil, fmt.Errorf("%s crosses from %q to %q, which are no two accounts", crossing.Subject, crossing.From, crossing.To)
		case slices.Contains(crossings[:index], crossing):
			return nil, fmt.Errorf("%s crosses twice from %s to %s", crossing.Subject, crossing.From, crossing.To)
		}
	}
	return crossings, nil
}

func addNativeFamilies(file nativeFile, accounts []string, into *reviewedData) error {
	into.nativeExcept, into.nativeFamilies = map[string][]string{}, nil
	var patterns []string
	for _, row := range file.Families {
		if row.Pattern == "" || slices.Contains(patterns, row.Pattern) {
			return fmt.Errorf("the family %q has no pattern or two rows", row.Pattern)
		}
		patterns = append(patterns, row.Pattern)
		if row.CaptureAccount != "" && !slices.Contains(accounts, row.CaptureAccount) {
			return fmt.Errorf("the family %s is kept in %q, which is no account", row.Pattern, row.CaptureAccount)
		}
		for _, account := range row.WriterAccounts {
			if !slices.Contains(accounts, account) {
				return fmt.Errorf("a writer of the family %s stands in %q, which is no account", row.Pattern, account)
			}
		}
		index := slices.IndexFunc(into.families, func(f Family) bool { return f.Pattern == row.Pattern })
		if index < 0 {
			return fmt.Errorf("families.json does not name the family %s", row.Pattern)
		}
		into.families[index].WriterAccounts[NativeStep] = row.WriterAccounts
		into.families[index].CaptureAccount[NativeStep] = row.CaptureAccount
	}
	for _, family := range into.families {
		if !slices.Contains(patterns, family.Pattern) {
			return fmt.Errorf("the family %s has no row", family.Pattern)
		}
	}
	for _, row := range file.FamiliesHereAlone {
		if row.Pattern == "" || slices.ContainsFunc(append(into.families, into.nativeFamilies...), func(f Family) bool { return f.Pattern == row.Pattern }) {
			return fmt.Errorf("the family %q has no pattern or another row", row.Pattern)
		}
		if err := knownOnce(row.Writers); err != nil {
			return fmt.Errorf("the family %s: %w", row.Pattern, err)
		}
		if !slices.Contains(classes, row.Class) {
			return fmt.Errorf("the family %s has the class %q, which is none of the three", row.Pattern, row.Class)
		}
		for _, account := range append(slices.Clone(row.WriterAccounts), row.CaptureAccount) {
			if !slices.Contains(accounts, account) {
				return fmt.Errorf("the family %s is written or kept in %q, which is no account", row.Pattern, account)
			}
		}
		into.nativeFamilies = append(into.nativeFamilies, Family{
			Pattern: row.Pattern, Writers: row.Writers, Except: row.Except, Class: row.Class,
			WriterAccounts: map[string][]string{NativeStep: row.WriterAccounts},
			CaptureAccount: map[string]string{NativeStep: row.CaptureAccount},
		})
	}
	for _, row := range file.ExceptionsHereAlone {
		if !slices.Contains(patterns, row.Pattern) {
			return fmt.Errorf("families.json does not name the family %s, which has exceptions", row.Pattern)
		}
		into.nativeExcept[row.Pattern] = row.Except
	}
	return nil
}
