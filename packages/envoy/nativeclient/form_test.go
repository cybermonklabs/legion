package nativeclient

import (
	"os"

	"github.com/sjawhar/envoy/internal/sessionmailruns"
)

// libraryForm is what the list leaves to a library, as this one does it. FORM=<tries><late><page><signin>, four digits,
// names another form.
func libraryForm() sessionmailruns.Form {
	of := os.Getenv("FORM")
	if of == "" {
		of = "0111"
	}
	return sessionmailruns.Form{Tries: sessionmailruns.Tries(of[0] - '0'), HearsLate: of[1] == '1', WaitsForThePage: of[2] == '1', DropsForASignIn: of[3] == '1'}
}
