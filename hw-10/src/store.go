package main

import (
	"sync"
)

// Versioned is one key's value plus the logical version that orders it.
//
// Wall-clock time cannot order writes across five machines with five
// unsynchronised clocks, so every value carries a counter instead. When a
// reader collects values from several nodes it keeps the highest version —
// that is what makes R=5 and R=3 able to return "the most recent value"
// without anyone agreeing on what time it is.
//
// NodeID breaks ties. Two nodes can independently produce version 7 for the
// same key in the leaderless database, since there is no single writer; the
// node ID makes the ordering total rather than merely partial, so every
// replica resolves a tie the same way. (Last-writer-wins by node ID is
// arbitrary but deterministic, which is the property that matters: all
// replicas must pick the SAME winner, not the "right" one.)
type Versioned struct {
	Value   string `json:"value"`
	Version int64  `json:"version"`
	NodeID  string `json:"node_id"`
}

// Newer reports whether v should replace other.
//
// Higher version wins; on a tie the larger node ID wins. Comparing by this
// rule everywhere means a replica never oscillates between two values.
func (v Versioned) Newer(other Versioned) bool {
	if v.Version != other.Version {
		return v.Version > other.Version
	}
	return v.NodeID > other.NodeID
}

// Store is the in-memory key-value map. Nothing is written to disk: the
// assignment says values are lost on shutdown, which also keeps the
// replication behaviour the only thing being measured.
type Store struct {
	mu     sync.RWMutex
	data   map[string]Versioned
	nodeID string
}

func NewStore(nodeID string) *Store {
	return &Store{data: make(map[string]Versioned), nodeID: nodeID}
}

// Get returns the local value for a key, with no replication or fan-out.
// This is what both the real get and the local_read endpoint read from; the
// difference between them is what the HANDLER does around this call.
func (s *Store) Get(key string) (Versioned, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.data[key]
	return v, ok
}

// Next assigns the version for a new local write: one higher than whatever
// this node currently holds for the key.
//
// Per key, not global. A global counter would serialise every write in the
// system through one number — the same hot-row problem as a shared counter
// table. Per-key counters let writes to different keys proceed independently.
func (s *Store) Next(key string) int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.data[key]; ok {
		return v.Version + 1
	}
	return 1
}

// Set stores a value unconditionally. Used by the write coordinator for its
// own copy, where the version has already been chosen.
func (s *Store) Set(key string, v Versioned) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = v
}

// Apply stores a replicated value ONLY if it is newer than what is already
// held, and reports whether it was applied.
//
// This is the important one. Replication messages can arrive out of order —
// the leader sleeps 200 ms between followers, so a later write to the same key
// can overtake an earlier one in flight. Without this check a node could end
// up holding an older value than one it had already seen, and no amount of
// re-reading would fix it.
func (s *Store) Apply(key string, v Versioned) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.data[key]
	if ok && !v.Newer(existing) {
		return false
	}
	s.data[key] = v
	return true
}

// Snapshot returns the number of keys held, for the /stats endpoint.
func (s *Store) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.data)
}
