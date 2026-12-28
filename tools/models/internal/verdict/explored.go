package verdict

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/tools/models/internal/checker"
	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
)

type Exploration struct {
	Unit     string
	Explored *uint64
}

func (e Exploration) Label() string {
	if e.Unit == "" {
		return ""
	}
	count := "unknown"
	if e.Explored != nil {
		count = strconv.FormatUint(*e.Explored, 10)
	}
	return e.Unit + "=" + count
}

var (
	tlcStates  = regexp.MustCompile(`(?:^|[^0-9,])([0-9]+(?:,[0-9]{3})*) distinct states found\b`)
	simSamples = regexp.MustCompile(`\bout of ([0-9]+) explored\b`)
)

func QuintExplored(out checker.Output, tlc bool, samples json.Number) Exploration {
	e := Exploration{Unit: "samples"}
	pattern := simSamples
	if tlc {
		e.Unit, pattern = "states", tlcStates
	}
	text := manifest.NormalizeLines(out.Text)
	matches := pattern.FindAllStringSubmatch(text, -1)
	value := ""
	if len(matches) > 0 {
		value = strings.ReplaceAll(matches[len(matches)-1][1], ",", "")
	} else if !tlc && !out.Incomplete() && !simViolation.MatchString(text) && !strings.Contains(text, ", which stopped the run") &&
		(simComplete.MatchString(text) || simNotObserved.MatchString(text)) {
		value = samples.String()
	}
	if n, err := strconv.ParseUint(value, 10, 64); err == nil {
		e.Explored = &n
	}
	return e
}
