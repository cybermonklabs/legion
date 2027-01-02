package storetest

import (
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// ownKind is how a statement asks for the member kind of its caller's own person, whom it was given as credential
	// (access.VisibleProjectsSQL and access.ResolveArgumentSQL).
	ownKind = "(select member_kind from people where email = credential.person)"
	// storedCredential begins the credential that access.RecordedPersonSQL makes of a stored login, and recordedViewer sends
	// access.VisibleProjectsSQL for one. Either asks for another person in the words of ownKind.
	storedCredential = "jsonb_to_record(jsonb_build_object("
	recordedViewer   = "internal/dispatch/access.RecordedViewer"
)

var namesPeople = regexp.MustCompile(`(?i)\bpeople\b`)

// readersOfOtherPeople names, by the function that sends it, each statement that reads more of people than the row of its
// caller's own person, with the reason why no answer is wrong. A reason holds only while no route sends the statement.
var readersOfOtherPeople = map[string]string{}

// readsOtherPeople says whether s asks people for more than the kind of its caller's own person.
func (s requestStatement) readsOtherPeople() (bool, error) {
	if !namesPeople.MatchString(s.sql) {
		return false, nil
	}
	if s.sender() == recordedViewer || strings.Contains(s.sql, storedCredential) && strings.Contains(s.sql, ownKind) {
		return true, nil
	}
	relations, _, err := publicNamesIn(strings.ReplaceAll(s.sql, ownKind, "(null)"))
	if err != nil {
		return false, err
	}
	return slices.Contains(relations, "people"), nil
}

func (s requestStatement) sender() string {
	sender, _, _ := strings.Cut(s.place, " (")
	return sender
}

func peopleReadFaults(statements []requestStatement, reasons map[string]string) (faults []string) {
	for _, statement := range statements {
		others, err := statement.readsOtherPeople()
		switch {
		case err != nil:
			faults = append(faults, fmt.Sprintf("it is not known whether %s reads the rows of other people: %v | %s", statement.place, err, excerpt(statement.sql)))
		case others && (reasons[statement.sender()] == "" || len(statement.routes) > 0):
			from := ""
			if len(statement.routes) > 0 {
				from = " for " + strings.Join(statement.routes, ", ")
			}
			faults = append(faults, fmt.Sprintf("%s reads other people's rows of people as %s%s. A limited member finds their own row alone there, and no error says so: "+
				"the answer can lose people, and it can GROW, where the statement holds something back because somebody else is limited. "+
				"Read them as the tables' owner (store.AsOwnerIn), or say in readersOfOtherPeople why no answer is wrong, which holds for no statement of a route | %s",
				statement.place, store.RequestRole, from, excerpt(statement.sql)))
		}
	}
	return faults
}

// checkPeopleReads judges the statements that the server's code sent as store.RequestRole in this process.
func checkPeopleReads(w io.Writer) bool {
	statements, _ := processStatements.serverStatements()
	faults := peopleReadFaults(statements, readersOfOtherPeople)
	for _, fault := range faults {
		fmt.Fprintf(w, "storetest: FAIL: %s\n", fault)
	}
	return len(faults) == 0
}
