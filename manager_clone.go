package ext

// Clone forks the installed extension catalog. Managers share the immutable
// snapshot until DDL publishes a replacement. Runtime statistics remain shared.
func (m *Manager) Clone() *Manager {
	if m == nil {
		return NewManager()
	}
	clone := &Manager{registry: m.registry}
	clone.snap.Store(m.snap.Load())
	clone.statProvider.Store(m.statProvider.Load())
	clone.alloc.Store(m.alloc.Load())
	return clone
}
