package jobs

import "github.com/benerages/pixsheaf/internal/jobproto"

// Stats is a snapshot of the manager for the metrics endpoint. It holds
// counts only: no IDs, names, or client keys.
type Stats struct {
	Jobs        int
	QueuedFiles int
	InFlight    int
	StoredBytes int64
	// FilesDone counts images processed since the start.
	FilesDone uint64
	// FilesFailed counts failed files per error code since the start.
	FilesFailed map[string]uint64
}

// Stats returns the current counts.
func (m *Manager) Stats() Stats {
	m.mu.Lock()
	defer m.mu.Unlock()
	failed := make(map[string]uint64, len(m.filesFailed))
	for code, n := range m.filesFailed {
		failed[code] = n
	}
	stored, _ := m.blobs.usage()
	return Stats{
		Jobs:        len(m.jobs),
		QueuedFiles: m.queue.len(),
		InFlight:    len(m.leases),
		StoredBytes: stored,
		FilesDone:   m.filesDone,
		FilesFailed: failed,
	}
}

// knownCodes are the API's file error codes; failLocked maps any other
// code to CodeInternal, so that clients and the metrics (one series per
// code) only ever see these.
var knownCodes = func() map[string]bool {
	m := make(map[string]bool, len(jobproto.Codes))
	for _, c := range jobproto.Codes {
		m[c] = true
	}
	return m
}()
