package model

import (
	"fmt"
	"testing"
)

func TestAViewerReadsEveryRowOnlyWithNoAdmission(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		for _, private := range []bool{false, true} {
			for _, admitted := range []bool{false, true} {
				t.Run(fmt.Sprintf("open_%t_private_%t_admitted_%t", open, private, admitted), func(t *testing.T) {
					viewer := Viewer{Open: open, AnyPrivate: private, AnyAdmitted: admitted}
					want := open && !private && !admitted
					if viewer.ReadsEveryRow() != want || viewer.SeesEveryProject() != want {
						t.Fatalf("viewer %+v: ReadsEveryRow=%t SeesEveryProject=%t, want %t", viewer, viewer.ReadsEveryRow(), viewer.SeesEveryProject(), want)
					}
					viewer.All = true
					if !viewer.SeesEveryProject() || viewer.ReadsEveryRow() != want {
						t.Fatal("the server viewer lost its explicit All arm")
					}
				})
			}
		}
	}
}
