package specgraph

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type State struct {
	Subject    Point            `json:"subject"`
	Checks     []CheckState     `json:"checks"`
	Statements []StatementState `json:"statements"`
}

func Derive(in Input) (State, error) {
	checks, states, err := deriveChecks(in)
	if err != nil {
		return State{}, err
	}
	s := State{Subject: in.Subject, Checks: states}
	if s.Checks == nil {
		s.Checks = []CheckState{}
	}
	j := newStatementJudge(checks.current, in.Approved, checks.holds, checks.refused, s.Checks)
	s.Statements = j.derive(checks.current)
	return s, nil
}

func (in Input) check(current Tree) error {
	if fault := subjectFault(in.Subject, in.Now); fault != "" {
		return fmt.Errorf("specgraph: subject: %s", fault)
	}
	nodes := make([]ApprovedNode, 0, len(in.Approved.Nodes))
	for _, id := range slices.Sorted(maps.Keys(in.Approved.Nodes)) {
		n := in.Approved.Nodes[id]
		if err := n.keyFault(id); err != nil {
			return err
		}
		nodes = append(nodes, n)
	}
	if err := approvedFault(nodes, nil); err != nil {
		return err
	}
	type text struct {
		check  *Check
		digest string
	}
	texts := make(map[string]text, len(current.Checks))
	for i := range current.Checks {
		c := &current.Checks[i]
		texts[c.ID] = text{c, c.Digest()}
	}
	procedures := make([]*Check, len(in.Results))
	for i, r := range in.Results {
		if t, held := texts[r.Check]; held && t.digest == r.CheckDigest {
			procedures[i] = t.check
		}
		if fault := r.fault(procedures[i]); fault != "" {
			return fmt.Errorf("specgraph: result %d: %s", i+1, fault)
		}
	}
	if fault := sameRecordFault(in.Results); fault != "" {
		return errors.New("specgraph: " + fault)
	}
	if err := historyFault(in.History); err != nil {
		return err
	}
	if in.Ties == nil {
		return errors.New("specgraph: it sets no Ties; an Input that knows no tie sets CommitTies{}")
	}
	if err := in.Ties.fault(); err != nil {
		return fmt.Errorf("specgraph: ties: %w", err)
	}
	switch {
	case in.JobRuns == nil:
		return errors.New("specgraph: it sets no JobRuns; an Input at a commit where no job ran sets an empty list")
	case in.Uncited == nil:
		return errors.New("specgraph: it sets no Uncited; an Input in whose history CI refused no check sets an empty map")
	}
	if fault := uncitedFault(in.Uncited); fault != "" {
		return errors.New("specgraph: uncited: " + fault)
	}
	for i, r := range in.JobRuns {
		if fault := r.fault(); fault != "" {
			return fmt.Errorf("specgraph: job run %d: %s", i+1, fault)
		}
	}
	if fault, _ := legFault(in.JobRuns, in.Results, procedures); fault != "" {
		return errors.New("specgraph: " + fault)
	}
	return nil
}

func uncitedFault(uncited map[string]map[string]string) string {
	for _, commit := range slices.Sorted(maps.Keys(uncited)) {
		checks := uncited[commit]
		switch {
		case !text.HasWordRune(commit):
			return fmt.Sprintf("commit %s: a commit of no letter and no digit names no commit", quoted(commit))
		case checks == nil:
			return fmt.Sprintf("commit %s: it sets no map of the checks that CI refused there, and a commit where CI refused no check has an empty map or no key", quoted(commit))
		}
		for _, check := range slices.Sorted(maps.Keys(checks)) {
			switch {
			case !text.HasWordRune(check):
				return fmt.Sprintf("commit %s: check %s: a check of no letter and no digit names no check", quoted(commit), quoted(check))
			case checks[check] == "":
				return fmt.Sprintf("commit %s: check %s: its rule is empty, and a refusal of CI names the rule that refused the check", quoted(commit), quoted(check))
			}
		}
	}
	return ""
}

func (s State) WaitEnds(statement string) bool {
	if s.Subject.Branch != "main" {
		return false
	}
	i := slices.IndexFunc(s.Statements, func(st StatementState) bool { return st.ID == statement })
	return i >= 0 && s.Statements[i].Own == statementMet
}
