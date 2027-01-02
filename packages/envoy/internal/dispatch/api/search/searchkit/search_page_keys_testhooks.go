//go:build testhooks

package searchkit

func (s *Server) searchPageInOne() bool {
	return s.Hooks.SearchPageInOne
}
