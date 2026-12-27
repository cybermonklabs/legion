package rolelease

func importPreserved(lease RoleRecord, read ImportStageRead, snapshot importSnapshot) (map[string]bool, []StoredCopy, error) {
	admissions := map[string]bool{}
	var copies []StoredCopy
	if len(read.Lanes) == 0 {
		return admissions, copies, nil
	}
	plans, err := PlanImports(ImportPlanInput{
		Generation: snapshot.generation, Lease: lease, Proved: read.Proved,
		Candidates: read.Lanes, Records: read.Listing, Copies: read.Copies,
	})
	if err != nil {
		return nil, nil, err
	}
	for _, plan := range plans {
		if plan.Existing == nil || plan.Join || plan.Existing.Decision != nil {
			continue
		}
		admissions[plan.Key] = true
		if copy := plan.Existing.OriginalCopy(); copy != nil {
			copies = append(copies, *copy)
		}
	}
	return admissions, copies, nil
}
