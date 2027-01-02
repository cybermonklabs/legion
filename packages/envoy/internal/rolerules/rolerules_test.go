package rolerules_test

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/rolerules"
)

func TestTheReleasedEnvoyImageStatesTheRoleRules(t *testing.T) {
	t.Parallel()
	dockerfile, err := os.ReadFile("../../docker/Dockerfile")
	require.NoError(t, err)
	released := string(dockerfile[strings.LastIndex(string(dockerfile), "\nFROM "):])
	require.Equal(t, [][]string{{"LABEL org.cybermonklabs.envoy.role-rules=" + strconv.Itoa(rolerules.RoleRules), strconv.Itoa(rolerules.RoleRules)}},
		regexp.MustCompile(`(?m)^LABEL org\.cybermonklabs\.envoy\.role-rules=(.*)$`).FindAllStringSubmatch(released, -1), "the released stage of docker/Dockerfile")
}
