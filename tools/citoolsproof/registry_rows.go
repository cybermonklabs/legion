package citoolsproof

import (
	"fmt"
	"regexp"
	"strings"
)

// regFilledLine is the copier's report of a fill, at the start of any line of its output.
var regFilledLine = regexp.MustCompile(`(?m)^filled `)

type regMatrixRow struct {
	regName       string
	regKind       string
	regFault      regFault
	regSuccess    bool
	regDiagnostic string
	regNoWrite    bool
	regNoSource   bool
}

func regMatrixRows() []regMatrixRow {
	rows := []regMatrixRow{
		{"M-held", "held", regFault{}, true, "held ", true, true},
		{"M-tag-repair", "repair", regFault{}, true, "held repair ", false, true},
		{"M-missing", "missing", regFault{}, false, "holds no blob", true, true},
		{"M-cold", "cold", regFault{}, true, "cold ", true, false},
		{"M-bootstrap-cold", "bootstrap-cold", regFault{}, true, "cold ", true, false},
		{"M-fill-whole", "fill-whole", regFault{}, true, "filled ", false, false},
		{"M-fill-member", "fill-member", regFault{}, true, "filled ", false, false},
		{"M-bad-bytes-source", "bad-source", regFault{}, false, "not the pinned ones", true, false},
		{"M-bad-bytes-member", "bad-member", regFault{}, false, "not the pinned ones", true, false},
		{"M-bad-bytes-held", "bad-held", regFault{}, false, "not the pinned ones", true, true},
	}
	for _, side := range []string{"blob", "tag"} {
		path := "/blobs/"
		if side == "tag" {
			path = "/manifests/"
		}
		for _, status := range []int{401, 403, 429, 500, 0, -1} {
			fault := regFault{regMethod: "HEAD", regPath: path, regStatus: status}
			label := fmt.Sprint(status)
			if status == 0 {
				label, fault.regTransport = "disconnect", "disconnect"
			}
			if status == -1 {
				label, fault.regTransport, fault.regStatus = "malformed", "malformed", 0
			}
			rows = append(rows, regMatrixRow{"M-bad-state-" + side + "-" + label, "state", fault, false, "a HEAD of ", true, true})
		}
	}
	return append(rows,
		regMatrixRow{"M-upload-upload", "upload", regFault{regMethod: "POST", regPath: "/blobs/uploads/", regStatus: 403}, false, "oras push of ", false, false},
		regMatrixRow{"M-upload-location", "location", regFault{regMethod: "POST", regPath: "/blobs/uploads/", regBadLocation: true}, false, "oras push of ", false, false},
		regMatrixRow{"M-upload-manifest", "manifest", regFault{regMethod: "PUT", regPath: "/manifests/", regStatus: 403}, false, "oras push of ", false, false},
		regMatrixRow{"M-readback", "readback", regFault{}, false, "a defect of the fill", false, false},
		regMatrixRow{"M-none", "none", regFault{}, true, "needs no copy", true, true},
		regMatrixRow{"M-consumer-integrity", "integrity", regFault{}, true, "", false, false},
	)
}

func regNoWrite(records []regRequest) bool {
	for _, record := range records {
		switch record.Method {
		case "POST", "PATCH", "PUT", "DELETE":
			return false
		}
	}
	return true
}

func regNoSource(records []regRequest, target string) bool {
	for _, record := range records {
		if record.Method == "GET" && (target != "" && record.Path == target || target == "" && !strings.HasPrefix(record.Path, "/v2/") && !strings.HasPrefix(record.Path, "/token")) {
			return false
		}
	}
	return true
}

func regCheckOutcome(row regMatrixRow, code int, output string, records []regRequest) error {
	if (code == 0) != row.regSuccess {
		return fmt.Errorf("%s: copier exit %d does not match success=%t", row.regName, code, row.regSuccess)
	}
	if row.regDiagnostic != "" && !strings.Contains(output, row.regDiagnostic) {
		return fmt.Errorf("%s: required copier outcome absent", row.regName)
	}
	if row.regNoWrite && !regNoWrite(records) {
		return fmt.Errorf("%s: refused or held row wrote storage", row.regName)
	}
	if row.regNoSource && !regNoSource(records, "") {
		return fmt.Errorf("%s: row unexpectedly read upstream", row.regName)
	}
	if !row.regSuccess && regFilledLine.MatchString(output) {
		return fmt.Errorf("%s: refused row claimed a fill", row.regName)
	}
	return nil
}
