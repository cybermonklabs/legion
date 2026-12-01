package deliveryrank

// BandEntries gives the two ordered parts of a non-empty band.
type BandEntries struct {
	Band     Band     `json:"band" enum:"P0,P1,P2,P3,none,all"`
	Returned []string `json:"returned" nullable:"false"`
	Starting []string `json:"starting" nullable:"false"`
}

// ReadSet records the sequences read for visible issues and project settings.
type ReadSet struct {
	Issues   map[string]int64 `json:"issues" nullable:"false"`
	Projects map[string]int64 `json:"projects" nullable:"false"`
}

// Answer holds the rank decision or an unread result, never both.
type Answer struct {
	Project      string
	Setting      Setting
	Bands        []BandEntries
	ReadSet      ReadSet
	HiddenInputs bool
	Unread       *Unread
}

// BuildAnswer assembles the parts for the exact project and key lists of a load, under the
// setting the load read. It preserves returned order and orders new starts within each band.
func BuildAnswer(project string, returned, starting []string, loaded Loaded) Answer {
	if loaded.Unread != nil {
		return Answer{Project: project, Unread: loaded.Unread}
	}
	setting := loaded.Setting
	answer := Answer{
		Project: project, Setting: setting, Bands: []BandEntries{},
		ReadSet: loaded.readSet, HiddenInputs: loaded.hiddenInputs,
	}
	var buckets [len(orderedBands)]struct {
		returned []string
		starting []Candidate
	}
	for _, key := range returned {
		index := bandIndex(setting, loaded.candidates[key].Effective)
		buckets[index].returned = append(buckets[index].returned, key)
	}
	for _, key := range starting {
		candidate := loaded.candidates[key]
		index := bandIndex(setting, candidate.Effective)
		buckets[index].starting = append(buckets[index].starting, candidate)
	}
	for i, label := range orderedBands {
		bucket := buckets[i]
		if len(bucket.returned)+len(bucket.starting) == 0 {
			continue
		}
		if bucket.returned == nil {
			bucket.returned = []string{}
		}
		answer.Bands = append(answer.Bands, BandEntries{
			Band: label, Returned: bucket.returned, Starting: StartOrder(bucket.starting),
		})
	}
	return answer
}
