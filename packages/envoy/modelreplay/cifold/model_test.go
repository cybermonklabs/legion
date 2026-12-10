package cifold

import (
	"encoding/json"
	"fmt"
	"math/big"
	"slices"

	"github.com/sjawhar/envoy/modelreplay"
)

// The constants of tests/models/ci-fold/ci_fold.qnt the replay reads a state by.
const (
	statusAbsent     = -1
	statusQueued     = 0
	statusInProgress = 1
	statusCompleted  = 2
)

// modelIDs is IDS of ci_fold.qnt: run 1 and its rerun, run 2, both of one name.
var modelIDs = []int64{1, 2}

// modelPullRequests is PULL_REQUESTS of ci_fold.qnt.
var modelPullRequests = []int64{1, 2}

// modelState is one state of a ci_fold.qnt trace, each variable as the model names it (the README's
// "State" table). reached, the property's ghost, is not read: neverBackward is the model's own
// check, and the replay holds Go to the variables it reads.
type modelState struct {
	GitHub      modelGitHub               `json:"github"`
	Record      modelRecord               `json:"record"`
	Seq         int64                     `json:"seq"`
	Reads       modelReads                `json:"reads"`
	Sender      modelSender               `json:"sender"`
	Settlements map[int64]modelSettlement `json:"settlements"`
	Events      modelEvents               `json:"events"`
}

type modelGitHub struct {
	Runs         map[int64]modelRunState `json:"runs"`
	Changed      bool                    `json:"changed"`
	Inflight     []modelObservation      `json:"inflight"`
	PullRequests []int64                 `json:"pullRequests"`
}

type modelRunState struct {
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
}

type modelObservation struct {
	ID         int64  `json:"id"`
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
}

type modelRun struct {
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
	Unresolved bool   `json:"unresolved"`
	Read       int64  `json:"read"`
	Seq        int64  `json:"seq"`
}

type modelRecord struct {
	Present   bool               `json:"present"`
	Series    int64              `json:"series"`
	Runs      map[int64]modelRun `json:"runs"`
	Named     int64              `json:"named"`
	Complete  bool               `json:"complete"`
	ReadAsked bool               `json:"readAsked"`
}

type modelRead struct {
	Time     int64                   `json:"time"`
	Boundary int64                   `json:"boundary"`
	Answer   map[int64]modelRunState `json:"answer"`
}

type modelReads struct {
	Started int64       `json:"started"`
	Pending []modelRead `json:"pending"`
}

type modelRunText struct {
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
	Unresolved bool   `json:"unresolved"`
}

type modelText struct {
	Named int64                  `json:"named"`
	Runs  map[int64]modelRunText `json:"runs"`
}

type modelRevision struct {
	Series int64     `json:"series"`
	Seq    int64     `json:"seq"`
	Text   modelText `json:"text"`
}

type modelSender struct {
	Owed     []modelRevision `json:"owed"`
	Unmarked modelRevision   `json:"unmarked"`
}

type modelEntry struct {
	ID         int64  `json:"id"`
	Conclusion string `json:"conclusion"`
	Unresolved bool   `json:"unresolved"`
}

type modelPublished struct {
	Generation int64      `json:"generation"`
	Entry      modelEntry `json:"entry"`
}

type modelSettlement struct {
	Generation int64          `json:"generation"`
	Entry      modelEntry     `json:"entry"`
	Marked     bool           `json:"marked"`
	Top        int64          `json:"top"`
	Published  modelPublished `json:"published"`
}

type modelEvents struct {
	Expiries int64 `json:"expiries"`
	Crashes  int64 `json:"crashes"`
}

// listed is the pull requests GitHub lists the head on, in pull request order.
func (g modelGitHub) listed() []int64 {
	prs := slices.Clone(g.PullRequests)
	slices.Sort(prs)
	return prs
}

// sent reports whether GitHub sent o: whether o is in flight.
func (g modelGitHub) sent(o modelObservation) bool {
	return slices.Contains(g.Inflight, o)
}

// decodeState is the trace state's variables as a modelState.
func decodeState(state modelreplay.State) (modelState, error) {
	var decoded modelState
	if err := decodeValue(state.Vars, &decoded); err != nil {
		return modelState{}, fmt.Errorf("decode the model's state: %w", err)
	}
	return decoded, nil
}

// pick decodes the nondeterministic pick name of state into target: Quint records a pick as the
// variant Some of its value, and None where the action took none.
func pick(state modelreplay.State, name string, target any) error {
	variant, ok := state.NondetPicks[name].(modelreplay.Variant)
	if !ok || variant.Tag != "Some" {
		return fmt.Errorf("action %s has no nondeterministic pick %s: %v", state.Action, name, state.NondetPicks[name])
	}
	if err := decodeValue(variant.Value, target); err != nil {
		return fmt.Errorf("decode the pick %s of %s: %w", name, state.Action, err)
	}
	return nil
}

// decodeValue decodes an ITF value into target through JSON: a record or a map is an object (a
// map's integer keys become the object's keys, which encoding/json reads back into an integer-keyed
// map), a list, a tuple or a set is an array, an integer is a number and a variant is an object of
// its tag and value.
func decodeValue(value modelreplay.Value, target any) error {
	plain, err := plainValue(value)
	if err != nil {
		return err
	}
	text, err := json.Marshal(plain)
	if err != nil {
		return err
	}
	return json.Unmarshal(text, target)
}

func plainValue(value modelreplay.Value) (any, error) {
	switch v := value.(type) {
	case bool, string:
		return v, nil
	case *big.Int:
		return json.Number(v.String()), nil
	case modelreplay.List:
		return plainValues(v)
	case modelreplay.Tuple:
		return plainValues(v)
	case modelreplay.Set:
		return plainValues(v)
	case modelreplay.Record:
		object := make(map[string]any, len(v))
		for name, field := range v {
			plain, err := plainValue(field)
			if err != nil {
				return nil, err
			}
			object[name] = plain
		}
		return object, nil
	case modelreplay.Map:
		object := make(map[string]any, len(v))
		for _, entry := range v {
			key, err := plainValue(entry.Key)
			if err != nil {
				return nil, err
			}
			plain, err := plainValue(entry.Value)
			if err != nil {
				return nil, err
			}
			object[fmt.Sprint(key)] = plain
		}
		return object, nil
	case modelreplay.Variant:
		plain, err := plainValue(v.Value)
		if err != nil {
			return nil, err
		}
		return map[string]any{"tag": v.Tag, "value": plain}, nil
	}
	return nil, fmt.Errorf("no JSON form of the ITF value %T", value)
}

func plainValues(values []modelreplay.Value) ([]any, error) {
	plain := make([]any, 0, len(values))
	for _, value := range values {
		p, err := plainValue(value)
		if err != nil {
			return nil, err
		}
		plain = append(plain, p)
	}
	return plain, nil
}
