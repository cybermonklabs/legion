package distinct

type Strings struct {
	list []string
	seen map[string]struct{}
}

func New() *Strings {
	return &Strings{list: []string{}, seen: map[string]struct{}{}}
}

func (s *Strings) Add(values ...string) {
	for _, value := range values {
		if _, held := s.seen[value]; held {
			continue
		}
		s.seen[value] = struct{}{}
		s.list = append(s.list, value)
	}
}

func (s *Strings) List() []string {
	return s.list
}
