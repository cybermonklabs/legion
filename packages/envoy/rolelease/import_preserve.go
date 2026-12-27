package rolelease

func importPreserved(lease RoleRecord, activation string, read ImportStageRead, snapshot importSnapshot) (map[string]bool, []StoredCopy, error) {
	admissions := map[string]bool{}
	var copies []StoredCopy
	if len(read.Lanes) == 0 {
		return admissions, copies, nil
	}
	plans, err := PlanImports(ImportPlanInput{
		Generation: snapshot.generation, ActivationID: activation, Lease: lease, Restored: lease.Authority() != nil,
		Candidates: read.Lanes, Records: read.Listing, Copies: read.Copies,
	})
	if err != nil {
		return nil, nil, err
	}
	for _, plan := range plans {
		if plan.Join {
			continue
		}
		if plan.Existing != nil && plan.Existing.Decision == nil {
			admissions[plan.Key] = true
		}
		if plan.Target != nil {
			copies = append(copies, *plan.Target)
		}
	}
	return admissions, copies, nil
}
