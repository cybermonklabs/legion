package specgraph

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

type State struct {
	Subject    Point            `json:"subject"`
	Checks     []CheckState     `json:"checks"`
	Statements []StatementState `json:"statements"`
}

// Derive is the state at in.Subject of each check that deriveChecks judges, and of each statement
// that the approved spec holds a current text of, in preorder: the top statements by id, then the
// statements under each one by id, depth first.
//
// The state of a statement S follows its own checks that read the subject, the checks that
// deriveChecks judges (R10: "Only the checks that read the subject count"), the state of each
// statement under S, and the state of each statement that supports S, the statements whose serves
// names S (R1: "A statement is true when the statements under it, the statements that support it,
// and its own checks are true"). So it follows them at each level: a failing check of a supporter
// of a statement under S, or of a supporter of a supporter, makes S not met. They are taken in the
// search order: S itself, S's own checks by id, each statement under S by id, then S's supporters
// by id. The first rule that holds decides, and Detail names the first statement, check or
// supporter in the search order that the rule reads, a statement under S giving its own reason and
// Detail (statementJudge.byChecks):
//
//  1. The files do not hold the current approved text of S or of a statement under it: not_built,
//     not_built, Detail the first such statement in preorder, S first (R10: "Not built: the files
//     at that commit do not hold the approved text of the statement, or of a statement under it").
//     A supporter that is not built does not make S not built; it makes S unknown (rule 3).
//  2. An own check is false, or a statement under S or a supporter is not met: not_met,
//     check_false or supporter_not_met (R10: "Not met: an own check reads false, or a statement
//     under it or that supports it reads not met"), also when the tree rules refuse S, since a
//     refusal never hides a failure.
//  3. An own check is unknown, S has no check where the tree rules ask for one (a leaf, or a
//     statement that other statements serve), the tree rules refuse S, or a statement under S or a
//     supporter is unknown or not built: unknown, check_unknown, no_check, refused,
//     statement_refused, supporter_unknown or supporter_not_built (R10: "Unknown: every other
//     case"; R6: "Each leaf statement has one or more checks"; R5: "A statement that other
//     statements support still has checks of its own"; R7: "silence is not a pass"; and no clean
//     state for a tree that the rules refuse).
//  4. Else met, checks_true, also when no check counts (R10: "Met: its own checks read true, and
//     statements under it or that support it read met"), and
//     PartlyChecked when the approved spec marks S (R10: "The page then says partly checked beside
//     met"). R37 needs that reading of no check: a statement whose only checks read production or
//     the graph is met at the head of main before its issue is done and its production checks run.
//     A leaf whose checks all read production or the graph is such a statement, and not a leaf with
//     no check.
//
// Own is the state of S over its own checks that read the subject, which a wait on S reads (R29:
// "its own checks read true there. The statements under it do not count for that wait"; R10:
// "Only the checks that read the subject count"), in this order (statementJudge.ownState):
// not_built when the files do not hold S's current text; else not_met when one of them is false,
// also when the tree rules refuse S, since a refusal never hides a failure; else unknown when S has
// no check where the tree rules ask for one, the tree rules refuse S, or one of them is unknown, so
// a wait on it holds (R6, R5, and R10: "Met means that its checks pass"); else met, also when S
// has statements under it, no supporter and no own check, or none of its checks reads the subject.
// So at the head of main a wait on S never waits for a check of production.
//
// Derive gives an error, and no state, for an Input that is not whole (Input.check), and for a
// History that could not answer, as deriveChecks does.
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
		case !hasWord(commit):
			return fmt.Sprintf("commit %s: a commit of no letter and no digit names no commit", quoted(commit))
		case checks == nil:
			return fmt.Sprintf("commit %s: it sets no map of the checks that CI refused there, and a commit where CI refused no check has an empty map or no key", quoted(commit))
		}
		for _, check := range slices.Sorted(maps.Keys(checks)) {
			switch {
			case !hasWord(check):
				return fmt.Sprintf("commit %s: check %s: a check of no letter and no digit names no check", quoted(commit), quoted(check))
			case checks[check] == "":
				return fmt.Sprintf("commit %s: check %s: its rule is empty, and a refusal of CI names the rule that refused the check", quoted(commit), quoted(check))
			}
		}
	}
	return ""
}

// WaitEnds is whether a wait on the statement ends at the subject (R29: "That wait ends when main
// holds the statement's approved text and its own checks read true there"): the subject is the
// head of main and the statement's Own state is met. It is false for an id that is no current
// statement.
func (s State) WaitEnds(statement string) bool {
	if s.Subject.Branch != "main" {
		return false
	}
	i := slices.IndexFunc(s.Statements, func(st StatementState) bool { return st.ID == statement })
	return i >= 0 && s.Statements[i].Own == statementMet
}
