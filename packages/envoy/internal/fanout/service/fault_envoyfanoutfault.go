//go:build envoyfanoutfault

package service

import (
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
)

// omittedSubjects is the omitted-source fault of INFRA-7053's native proof: a comma list of NATS
// subject filters, which a build with the tag envoyfanoutfault sets with
// -ldflags "-X github.com/sjawhar/envoy/internal/fanout/service.omittedSubjects=<filters>". No
// release build carries the tag, so none links the variable or the function its init sets omit to.
var omittedSubjects string

// init arms the fault: each source on a subject one of omittedSubjects' filters holds is omitted
// (omit), copied nowhere and passed by its partition's checkpoint.
func init() {
	var filters []string
	for _, filter := range strings.Split(omittedSubjects, ",") {
		if filter = strings.TrimSpace(filter); filter != "" {
			filters = append(filters, filter)
		}
	}
	if len(filters) == 0 {
		return
	}
	omit = func(subject string, _ uint64) bool {
		for _, filter := range filters {
			if bus.SubjectContains(filter, subject) {
				return true
			}
		}
		return false
	}
}
