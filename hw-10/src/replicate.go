package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

// The delays the assignment specifies. They are enormous compared with real
// replication (which is sub-millisecond on a LAN) and that is the point: with
// a realistic window you can never observe a stale read, which is exactly what
// happened when we went looking for eventual consistency in DynamoDB and found
// 0 in 400. Here the window is built to be visible.
const (
	// Leader sleeps after sending each replication message to a Follower.
	leaderSendDelay = 200 * time.Millisecond
	// Follower sleeps on receiving a replication message, before responding.
	followerApplyDelay = 100 * time.Millisecond
	// Follower sleeps before answering a read issued by the Leader.
	followerReadDelay = 50 * time.Millisecond
)

// Counters for the report: how much work each strategy actually did.
var (
	replicationsSent     atomic.Int64
	replicationsFailed   atomic.Int64
	remoteReadsIssued    atomic.Int64
	staleRepairsObserved atomic.Int64
)

type replicateRequest struct {
	Key   string    `json:"key"`
	Value Versioned `json:"value"`
}

type readResponse struct {
	Found bool      `json:"found"`
	Value Versioned `json:"value"`
	Node  string    `json:"node"`
}

// ---------------------------------------------------------------- writing

// replicate sends one key/value to one peer and waits for its acknowledgement.
//
// The peer sleeps followerApplyDelay before replying, so this call takes at
// least that long. Returns an error if the peer is unreachable or rejects it.
func (n *Node) replicate(ctx context.Context, peer string, key string, v Versioned) error {
	body, err := json.Marshal(replicateRequest{Key: key, Value: v})
	if err != nil {
		return err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		fmt.Sprintf("http://%s/internal/replicate", peer), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	replicationsSent.Add(1)
	resp, err := n.client.Do(req)
	if err != nil {
		replicationsFailed.Add(1)
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		replicationsFailed.Add(1)
		return fmt.Errorf("peer %s returned %d", peer, resp.StatusCode)
	}
	return nil
}

// writeQuorum replicates a value to peers until W acknowledgements have been
// collected, counting the coordinator's own copy as the first.
//
// Replication is SEQUENTIAL, with leaderSendDelay between peers, because the
// assignment says the Leader "should sleep for 200ms following each message to
// a Follower". Done in parallel the whole fan-out would cost ~300 ms; done in
// sequence, W=5 costs 4 × (200 + 100) = 1,200 ms. The sequential reading is
// both the literal one and the one that makes the inconsistency window wide
// enough to observe, which is the assignment's stated purpose for the delays.
//
// Returns the number of acknowledgements (including this node) and any error
// if W could not be reached.
func (n *Node) writeQuorum(ctx context.Context, key string, v Versioned, w int) (int, error) {
	// The coordinator's own copy is written first and counts toward W. With
	// W=1 that means the call returns immediately and replication to the
	// others still happens — in the background, which is where the
	// inconsistency window comes from.
	n.store.Set(key, v)
	acks := 1

	if acks >= w {
		// W satisfied by the local write alone. Finish replicating in the
		// background so the other nodes eventually converge; the client is
		// not kept waiting for it.
		go n.replicateRemaining(context.Background(), key, v, n.peers)
		return acks, nil
	}

	var lastErr error
	for i, peer := range n.peers {
		if err := n.replicate(ctx, peer, key, v); err != nil {
			lastErr = err
		} else {
			acks++
		}

		// Sleep after each message, per the specification. Skipped after the
		// final peer: there is no next message for it to precede.
		if i < len(n.peers)-1 {
			time.Sleep(leaderSendDelay)
		}

		if acks >= w {
			// Quorum reached. Any peers not yet contacted are updated in the
			// background — this is precisely the window in which a read of
			// those nodes returns stale data, and W=3 is where it is visible
			// while still being a "consistent" configuration by R+W>N.
			if i+1 < len(n.peers) {
				remaining := append([]string(nil), n.peers[i+1:]...)
				go n.replicateRemaining(context.Background(), key, v, remaining)
			}
			return acks, nil
		}
	}

	if acks < w {
		return acks, fmt.Errorf("write quorum not met: %d of %d acks (last error: %v)",
			acks, w, lastErr)
	}
	return acks, nil
}

// replicateRemaining finishes replicating to peers the client is not waiting
// for. Errors are logged rather than returned: the client has already been
// told the write succeeded, so there is nobody left to tell.
func (n *Node) replicateRemaining(ctx context.Context, key string, v Versioned, peers []string) {
	for i, peer := range peers {
		if err := n.replicate(ctx, peer, key, v); err != nil {
			logJSON(map[string]any{
				"msg": "background replication failed", "peer": peer,
				"key": key, "version": v.Version, "err": err.Error(),
			})
		}
		if i < len(peers)-1 {
			time.Sleep(leaderSendDelay)
		}
	}
}

// ---------------------------------------------------------------- reading

// remoteRead asks one peer for its local value. The peer sleeps
// followerReadDelay before answering.
func (n *Node) remoteRead(ctx context.Context, peer string, key string) (readResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://%s/internal/read/%s", peer, key), nil)
	if err != nil {
		return readResponse{}, err
	}

	remoteReadsIssued.Add(1)
	resp, err := n.client.Do(req)
	if err != nil {
		return readResponse{}, err
	}
	defer resp.Body.Close()

	var out readResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return readResponse{}, err
	}
	return out, nil
}

// readQuorum gathers values from R nodes and returns the newest.
//
// The coordinator's own copy counts as the first read, so R=1 contacts nobody
// and is a pure local read. R=5 contacts all four peers.
//
// Peers are read in PARALLEL, unlike writes. The assignment imposes no delay
// between read messages — only a 50 ms delay at the Follower — so there is no
// reason to serialise them, and R=5 costs ~50 ms rather than 200 ms. This
// asymmetry is why W=1/R=5 is so much cheaper than W=5/R=1 despite both
// touching six nodes in total.
//
// Returns the newest value seen, how many nodes answered, and whether any peer
// held something older than the winner (a stale replica, which the report
// counts).
func (n *Node) readQuorum(ctx context.Context, key string, r int) (Versioned, bool, int, int) {
	best, found := n.store.Get(key)
	responses := 1
	stale := 0

	if responses >= r {
		return best, found, responses, stale
	}

	// How many peers to ask. Asking all of them and taking the first R-1 to
	// answer would be the production choice (it hides a slow replica), but the
	// assignment asks for an exact R, and contacting exactly R-1 keeps the
	// measured cost honest.
	need := r - 1
	if need > len(n.peers) {
		need = len(n.peers)
	}

	type result struct {
		resp readResponse
		err  error
	}
	ch := make(chan result, need)
	for _, peer := range n.peers[:need] {
		go func(p string) {
			resp, err := n.remoteRead(ctx, p, key)
			ch <- result{resp, err}
		}(peer)
	}

	for i := 0; i < need; i++ {
		res := <-ch
		if res.err != nil {
			logJSON(map[string]any{"msg": "remote read failed", "err": res.err.Error()})
			continue
		}
		responses++
		if !res.resp.Found {
			// A node that has never seen this key is stale if anyone else has.
			if found {
				stale++
			}
			continue
		}
		if !found || res.resp.Value.Newer(best) {
			if found {
				// Our own copy was behind this peer's.
				stale++
			}
			best, found = res.resp.Value, true
		} else if best.Newer(res.resp.Value) {
			stale++
		}
	}

	if stale > 0 {
		staleRepairsObserved.Add(1)
	}
	return best, found, responses, stale
}
