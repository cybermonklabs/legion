package testnats

import (
	"strconv"
	"strings"
)

// ViolationClass is the operation a denied publish attempted.
type ViolationClass string

const (
	// PullViolation is a consumer's request for its next batch of messages.
	PullViolation ViolationClass = "pull"
	// APIViolation is a JetStream API request other than a pull.
	APIViolation ViolationClass = "api_request"
	// StreamPublishViolation is a publish outside the JetStream API subject family.
	StreamPublishViolation ViolationClass = "stream_publish"
)

// PermissionViolation names one publish the server refused and the class of its subject.
type PermissionViolation struct {
	Subject string
	Class   ViolationClass
}

// PermissionViolations reads each publish denial from the in-process server's logger,
// in log order, including repeated denials of the same subject and earlier server runs.
// It returns the subjects the server logged, not client-side asynchronous errors.
func (s *Server) PermissionViolations() []PermissionViolation {
	var violations []PermissionViolation
	for line := range strings.SplitSeq(s.Log(), "\n") {
		if violation, ok := parsePermissionViolation(line); ok {
			violations = append(violations, violation)
		}
	}
	return violations
}

// parsePermissionViolation reads the quoted subject in nats-server's publish denial line.
func parsePermissionViolation(line string) (PermissionViolation, bool) {
	_, quoted, ok := strings.Cut(line, "Publish Violation - Subject ")
	if !ok {
		return PermissionViolation{}, false
	}
	subject, err := strconv.Unquote(quoted)
	if err != nil {
		return PermissionViolation{}, false
	}
	class := StreamPublishViolation
	if strings.HasPrefix(subject, "$JS.API.CONSUMER.MSG.NEXT.") {
		class = PullViolation
	} else if strings.HasPrefix(subject, "$JS.API.") {
		class = APIViolation
	}
	return PermissionViolation{Subject: subject, Class: class}, true
}
