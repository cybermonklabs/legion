package store

import "context"

// IssueTitles is a read method planted by a control of INFRA-7193's differential run (R3): it
// reads a content table under the viewer its context carries, and no reader of the run calls it.
// TestRowSecurityDifferentialRunNamesAReadMethodItNeverCalls copies it into a scratch copy of the
// package; unvisited_read_method.patch plants it in the package itself.
func (s *Store) IssueTitles(ctx context.Context) ([]string, error) {
	rows, err := s.Pool.Query(ctx, `select title from issues`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var titles []string
	for rows.Next() {
		var title string
		if err := rows.Scan(&title); err != nil {
			return nil, err
		}
		titles = append(titles, title)
	}
	return titles, rows.Err()
}
