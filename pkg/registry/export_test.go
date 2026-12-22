package registry

// HoldCollection makes the registry behave as if a collection were running, until release is
// called.
func (s *Server) HoldCollection() (release func()) {
	s.collecting.Store(true)
	s.writes.Lock()
	return func() {
		s.writes.Unlock()
		s.collecting.Store(false)
	}
}
