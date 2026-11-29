// HW10: an in-memory key-value service that runs as either a Leader-Follower
// node or a Leaderless peer, selected at startup.
//
// Client API (identical for both databases):
//
//	POST /kv/{key}   body {"value":"..."}   201 Created
//	GET  /kv/{key}                          200 with the value, or 404
//
// Testing and operations:
//
//	GET  /local/{key}   local_read — this node's own copy, no replication or
//	                    fan-out. Deliberately API-breaking; it exists to make
//	                    the inconsistency window observable from a test.
//	GET  /config        current N, R, W
//	POST /config        change R and W at runtime, so one deployment can be
//	                    measured in all three configurations without redeploying
//	GET  /stats         counters for the report
//	GET  /health        200
//
// Internal, node-to-node:
//
//	POST /internal/replicate      a coordinator pushing a value (sleeps 100 ms)
//	GET  /internal/read/{key}     a coordinator reading this node (sleeps 50 ms)
package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Role string

const (
	RoleLeader   Role = "leader"
	RoleFollower Role = "follower"
	RolePeer     Role = "peer" // leaderless
)

// Node is this process: its role, its peers, and the replication parameters.
type Node struct {
	id    string
	role  Role
	peers []string // every OTHER node this one replicates to or reads from
	store *Store

	// N, R and W are mutable at runtime via POST /config, guarded because the
	// load tester changes them between runs while requests are in flight.
	cfgMu sync.RWMutex
	n     int
	r     int
	w     int

	client *http.Client
}

func (nd *Node) config() (n, r, w int) {
	nd.cfgMu.RLock()
	defer nd.cfgMu.RUnlock()
	return nd.n, nd.r, nd.w
}

// ---------------------------------------------------------------- logging

func logJSON(fields map[string]any) {
	line, _ := json.Marshal(fields)
	log.Println(string(line))
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		json.NewEncoder(w).Encode(v)
	}
}

// --------------------------------------------------------- client handlers

type setRequest struct {
	Value *string `json:"value"`
}

// handleSet is the write path.
//
// On a Leader or a Leaderless peer this node becomes the write coordinator: it
// assigns the version, writes locally, and replicates until W acknowledgements
// are in hand.
//
// On a Follower it is a client error — the assignment says all writes go to the
// Leader. Returning 421 rather than silently accepting makes a misdirected load
// test visible instead of quietly producing split-brain data.
func (nd *Node) handleSet(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if key == "" {
		writeJSON(w, http.StatusBadRequest,
			map[string]string{"error": "key cannot be empty"})
		return
	}

	if nd.role == RoleFollower {
		writeJSON(w, http.StatusMisdirectedRequest, map[string]string{
			"error": "writes must go to the leader", "leader_required": "true"})
		return
	}

	var body setRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	// A pointer, so "" (a valid value per the spec) is distinguishable from
	// the field being absent.
	if body.Value == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "value is required"})
		return
	}

	_, _, wq := nd.config()

	v := Versioned{
		Value:   *body.Value,
		Version: nd.store.Next(key),
		NodeID:  nd.id,
	}

	start := time.Now()
	acks, err := nd.writeQuorum(r.Context(), key, v, wq)
	elapsed := time.Since(start)

	w.Header().Set("Server-Timing", fmt.Sprintf("write;dur=%.1f", float64(elapsed.Milliseconds())))
	w.Header().Set("X-Version", strconv.FormatInt(v.Version, 10))
	w.Header().Set("X-Acks", strconv.Itoa(acks))

	if err != nil {
		// W could not be met. The local write stands and background
		// replication continues, so this is "accepted but not durable to W" —
		// 503 tells the client not to assume the quorum guarantee.
		logJSON(map[string]any{"msg": "write quorum failed", "key": key,
			"acks": acks, "w": wq, "err": err.Error()})
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": "write quorum not met", "acks": acks, "required": wq})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"key": key, "version": v.Version, "acks": acks, "node": nd.id,
	})
}

// handleGet is the read path: gather from R nodes, return the newest.
func (nd *Node) handleGet(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	_, rq, _ := nd.config()

	start := time.Now()
	v, found, responses, stale := nd.readQuorum(r.Context(), key, rq)
	elapsed := time.Since(start)

	w.Header().Set("Server-Timing", fmt.Sprintf("read;dur=%.1f", float64(elapsed.Milliseconds())))
	w.Header().Set("X-Responses", strconv.Itoa(responses))
	// How many of the nodes consulted held something older than the winner.
	// The load tester records this to count stale replicas directly, rather
	// than only inferring staleness from versions it tracked itself.
	w.Header().Set("X-Stale-Replicas", strconv.Itoa(stale))

	if !found {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "key not found"})
		return
	}
	w.Header().Set("X-Version", strconv.FormatInt(v.Version, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"key": key, "value": v.Value, "version": v.Version, "node": nd.id,
	})
}

// handleLocalRead is local_read: this node's own copy, nothing else.
//
// It deliberately breaks the API's consistency guarantee. During a write it
// will often disagree with the coordinator, which is exactly what the
// inconsistency-window test needs to observe.
func (nd *Node) handleLocalRead(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	v, found := nd.store.Get(key)

	w.Header().Set("X-Node", nd.id)
	if !found {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": "key not found", "node": nd.id})
		return
	}
	w.Header().Set("X-Version", strconv.FormatInt(v.Version, 10))
	writeJSON(w, http.StatusOK, map[string]any{
		"key": key, "value": v.Value, "version": v.Version, "node": nd.id,
	})
}

// -------------------------------------------------------- internal handlers

// handleReplicate receives a value from a coordinator.
//
// Sleeps followerApplyDelay BEFORE applying and responding, per the
// specification. The sleep is what widens the window during which this node
// still holds the old value while the coordinator has the new one.
func (nd *Node) handleReplicate(w http.ResponseWriter, r *http.Request) {
	var req replicateRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	time.Sleep(followerApplyDelay)

	// Apply, not Set: a message carrying an older version than one already
	// held must be ignored. With 200 ms between sends, a second write to the
	// same key can overtake the first in flight.
	applied := nd.store.Apply(req.Key, req.Value)

	writeJSON(w, http.StatusOK, map[string]any{
		"applied": applied, "node": nd.id, "version": req.Value.Version})
}

// handleInternalRead answers a coordinator's read. Sleeps followerReadDelay
// first, per the specification.
func (nd *Node) handleInternalRead(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	time.Sleep(followerReadDelay)

	v, found := nd.store.Get(key)
	writeJSON(w, http.StatusOK, readResponse{Found: found, Value: v, Node: nd.id})
}

// ----------------------------------------------------------- config & stats

type configBody struct {
	R *int `json:"r"`
	W *int `json:"w"`
}

// handleConfig changes R and W at runtime so one deployment can be measured in
// all three Leader-Follower configurations without redeploying. N is fixed by
// how many nodes were launched and is not settable.
//
// Validated against N: an R or W above N could never be satisfied and would
// turn every request into a 503.
func (nd *Node) handleConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		n, rq, wq := nd.config()
		writeJSON(w, http.StatusOK, map[string]any{
			"node": nd.id, "role": nd.role, "n": n, "r": rq, "w": wq,
			"peers": nd.peers, "consistent": rq+wq > n,
		})
		return
	}

	var body configBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}

	nd.cfgMu.Lock()
	defer nd.cfgMu.Unlock()

	if body.R != nil {
		if *body.R < 1 || *body.R > nd.n {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "r must be between 1 and n", "n": nd.n})
			return
		}
		nd.r = *body.R
	}
	if body.W != nil {
		if *body.W < 1 || *body.W > nd.n {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"error": "w must be between 1 and n", "n": nd.n})
			return
		}
		nd.w = *body.W
	}

	logJSON(map[string]any{"msg": "config changed", "node": nd.id,
		"n": nd.n, "r": nd.r, "w": nd.w, "consistent": nd.r+nd.w > nd.n})

	writeJSON(w, http.StatusOK, map[string]any{
		"node": nd.id, "n": nd.n, "r": nd.r, "w": nd.w,
		"consistent": nd.r+nd.w > nd.n})
}

func (nd *Node) handleStats(w http.ResponseWriter, r *http.Request) {
	n, rq, wq := nd.config()
	writeJSON(w, http.StatusOK, map[string]any{
		"node": nd.id, "role": nd.role, "n": n, "r": rq, "w": wq,
		"keys":                nd.store.Len(),
		"replications_sent":   replicationsSent.Load(),
		"replications_failed": replicationsFailed.Load(),
		"remote_reads_issued": remoteReadsIssued.Load(),
		"reads_seeing_stale":  staleRepairsObserved.Load(),
	})
}

// ------------------------------------------------------------------- main

func envStr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func envInt(name string, fallback int) int {
	if v := os.Getenv(name); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
		logJSON(map[string]any{"msg": "ignoring invalid env", "name": name, "value": v})
	}
	return fallback
}

func main() {
	log.SetFlags(0)

	id := envStr("NODE_ID", "node")
	role := Role(envStr("ROLE", string(RolePeer)))

	// PEERS is a comma-separated list of the OTHER nodes, host:port each.
	// Discoverability is handled by passing the list in at launch, which the
	// assignment explicitly allows: every node is started knowing the others.
	var peers []string
	if raw := os.Getenv("PEERS"); raw != "" {
		for _, p := range strings.Split(raw, ",") {
			if p = strings.TrimSpace(p); p != "" {
				peers = append(peers, p)
			}
		}
	}

	// N is the whole cluster: this node plus its peers.
	n := len(peers) + 1
	if forced := envInt("N", 0); forced > 0 {
		n = forced
	}

	node := &Node{
		id:    id,
		role:  role,
		peers: peers,
		store: NewStore(id),
		n:     n,
		r:     envInt("R", 1),
		w:     envInt("W", n),
		client: &http.Client{
			// Must exceed the worst sequential fan-out: a coordinator
			// replicating to four peers takes 4 × (200 + 100) = 1,200 ms, and
			// a peer under load can be slower still.
			Timeout: 10 * time.Second,
		},
	}

	mux := http.NewServeMux()

	mux.HandleFunc("POST /kv/{key}", node.handleSet)
	mux.HandleFunc("GET /kv/{key}", node.handleGet)
	mux.HandleFunc("GET /local/{key}", node.handleLocalRead)

	mux.HandleFunc("POST /internal/replicate", node.handleReplicate)
	mux.HandleFunc("GET /internal/read/{key}", node.handleInternalRead)

	mux.HandleFunc("GET /config", node.handleConfig)
	mux.HandleFunc("POST /config", node.handleConfig)
	mux.HandleFunc("GET /stats", node.handleStats)
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "node": id})
	})

	port := envStr("PORT", "8080")
	logJSON(map[string]any{
		"msg": "node started", "node": id, "role": role, "port": port,
		"n": node.n, "r": node.r, "w": node.w, "peers": peers,
		"consistent": node.r+node.w > node.n,
	})

	srv := &http.Server{
		Addr:    ":" + port,
		Handler: mux,
		// No WriteTimeout: a W=5 write legitimately takes 1.2 s and a slow
		// peer can push it higher. Cutting it off would hide the behaviour
		// being measured.
		ReadHeaderTimeout: 10 * time.Second,
	}

	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}
