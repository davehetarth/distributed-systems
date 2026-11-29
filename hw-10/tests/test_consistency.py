#!/usr/bin/env python3
"""
HW10 Part D: unit tests for consistency and for the inconsistency window.

    python3 -m pytest test_consistency.py -v

Run against the docker-compose cluster (ports 8101-8105 Leader-Follower,
8201-8205 Leaderless). Override with HW10_LF_PORTS / HW10_LL_PORTS to point at
a deployed cluster.

Three groups, matching the assignment:

  1. Leader-Follower CONSISTENCY — after the Leader acknowledges a write, both
     the Leader and any Follower must return the new value, in all three
     configurations.

  2. Leader-Follower INCONSISTENCY — within the update window, local_read on a
     Follower shows the old value. This is expected to fail intermittently by
     design, so the test repeats and asserts that it happens at least once
     rather than every time.

  3. Leaderless INCONSISTENCY — a read to a node the Write Coordinator has not
     yet reached returns stale data; a read to the Coordinator, or to any node
     after the write completes, is consistent.
"""

import os
import time
import uuid

import pytest
import requests

LF = [f"http://localhost:{p}" for p in
      os.environ.get("HW10_LF_PORTS", "8101,8102,8103,8104,8105").split(",")]
LL = [f"http://localhost:{p}" for p in
      os.environ.get("HW10_LL_PORTS", "8201,8202,8203,8204,8205").split(",")]

LEADER = LF[0]
FOLLOWERS = LF[1:]

# The delays the service applies, from the assignment.
LEADER_SEND_MS = 200
FOLLOWER_APPLY_MS = 100
# Worst case: the Leader replicating sequentially to four Followers.
FULL_FANOUT_MS = 4 * FOLLOWER_APPLY_MS + 3 * LEADER_SEND_MS   # 1000


# ------------------------------------------------------------------ helpers

def unique_key(prefix="k"):
    """A fresh key per test, so repeated runs never see a previous version."""
    return f"{prefix}-{uuid.uuid4().hex[:12]}"


def set_config(base, r, w):
    resp = requests.post(f"{base}/config", json={"r": r, "w": w}, timeout=5)
    resp.raise_for_status()
    return resp.json()


def write(base, key, value, timeout=15):
    return requests.post(f"{base}/kv/{key}", json={"value": value}, timeout=timeout)


def read(base, key, timeout=15):
    return requests.get(f"{base}/kv/{key}", timeout=timeout)


def local_read(base, key, timeout=5):
    """The sneaky endpoint: one node's own copy, no replication or fan-out."""
    return requests.get(f"{base}/local/{key}", timeout=timeout)


@pytest.fixture(scope="module", autouse=True)
def cluster_is_up():
    """Fail fast and clearly if the cluster is not running."""
    for base in LF + LL:
        try:
            requests.get(f"{base}/health", timeout=3).raise_for_status()
        except Exception as exc:
            pytest.exit(f"{base} is not reachable: {exc}\n"
                        f"Start the cluster with: docker compose up -d")


# =========================================================================
# 1. Leader-Follower consistency
# =========================================================================

# All three configurations satisfy R + W > N, so all three must be consistent
# once the Leader has acknowledged. The point of testing all three is that they
# achieve it by different routes: W=5 by writing everywhere before replying,
# W=1/R=5 by reading everywhere, W=3/R=3 by overlapping quorums.
CONFIGS = [
    pytest.param(5, 1, id="W5_R1_write_everywhere"),
    pytest.param(1, 5, id="W1_R5_read_everywhere"),
    pytest.param(3, 3, id="W3_R3_quorum"),
]


@pytest.mark.parametrize("w,r", CONFIGS)
def test_leader_read_after_write_is_consistent(w, r):
    """After the Leader acknowledges, reading the Leader returns the write."""
    set_config(LEADER, r=r, w=w)
    key, value = unique_key("leader"), f"value-{w}-{r}"

    resp = write(LEADER, key, value)
    assert resp.status_code == 201, resp.text

    got = read(LEADER, key)
    assert got.status_code == 200, got.text
    assert got.json()["value"] == value


@pytest.mark.parametrize("w,r", CONFIGS)
@pytest.mark.parametrize("follower_index", range(4))
def test_follower_read_after_write_is_consistent(w, r, follower_index):
    """After the Leader acknowledges, reading a Follower returns the write.

    Every Follower is checked, not just one. With W=3 the Leader replies after
    three acknowledgements, so Followers four and five are still being written
    in the background — a Follower's /kv read must therefore apply R and gather
    from other nodes, not simply answer from its own copy. That is what makes
    the configuration consistent despite the incomplete write.
    """
    follower = FOLLOWERS[follower_index]

    # R and W must be set on whichever node coordinates the read. A Follower
    # serving /kv is itself a coordinator for that read.
    set_config(LEADER, r=r, w=w)
    set_config(follower, r=r, w=w)

    key, value = unique_key("follower"), f"value-{w}-{r}"

    resp = write(LEADER, key, value)
    assert resp.status_code == 201, resp.text

    got = read(follower, key)
    assert got.status_code == 200, (
        f"follower {follower} returned {got.status_code} after an acknowledged "
        f"write with W={w}, R={r}: {got.text}")
    assert got.json()["value"] == value


def test_w5_leaves_every_node_consistent_immediately():
    """With W=5 the client is not told until all five hold the value, so even
    local_read — which does no fan-out at all — must agree on every node."""
    set_config(LEADER, r=1, w=5)
    key, value = unique_key("w5"), "everywhere"

    assert write(LEADER, key, value).status_code == 201

    for base in LF:
        got = local_read(base, key)
        assert got.status_code == 200, f"{base} has no copy: {got.text}"
        assert got.json()["value"] == value, f"{base} disagrees"


# =========================================================================
# 2. Leader-Follower inconsistency window
# =========================================================================

def test_local_read_exposes_inconsistency_window():
    """Within the update window, local_read on a Follower shows the old value.

    This is the assignment's "sneaky" test. The Leader writes with W=1, so it
    replies after writing only its own copy and replicates to the Followers in
    the background — sequentially, with 200 ms between each.

    The test asserts the window exists at least once across several attempts
    rather than on every attempt: it is a race by construction, and a test that
    required it every time would be the flaky one.
    """
    set_config(LEADER, r=1, w=1)
    # The LAST follower in the Leader's peer list is written last, so it has
    # the widest window — roughly the full fan-out.
    last_follower = FOLLOWERS[-1]

    observed = []
    attempts = 5

    for _ in range(attempts):
        key, value = unique_key("window"), "new-value"

        resp = write(LEADER, key, value)
        assert resp.status_code == 201
        assert resp.headers.get("X-Acks") == "1", \
            "W=1 should acknowledge after the local write alone"

        # Sample immediately: the Leader has returned, the last Follower has
        # not been contacted yet.
        got = local_read(last_follower, key)
        if got.status_code == 404:
            observed.append("missing")

        # Let the background replication finish before the next attempt, so
        # attempts do not overlap.
        time.sleep((FULL_FANOUT_MS + 300) / 1000)

        # And confirm it converges: the window closes, it does not persist.
        after = local_read(last_follower, key)
        assert after.status_code == 200, \
            f"{last_follower} never received the value: {after.text}"
        assert after.json()["value"] == value

    assert observed, (
        f"no inconsistency observed in {attempts} attempts — the window should "
        f"be about {FULL_FANOUT_MS} ms on the last follower")


def test_window_closes_on_every_follower():
    """The window is transient on all four Followers, not only the last.

    Samples each Follower immediately after a W=1 write, then again after the
    fan-out should have completed, and reports which were caught mid-window.
    """
    set_config(LEADER, r=1, w=1)
    key, value = unique_key("allwindow"), "propagating"

    assert write(LEADER, key, value).status_code == 201

    during = {}
    for i, f in enumerate(FOLLOWERS):
        during[f"follower{i + 2}"] = local_read(f, key).status_code

    time.sleep((FULL_FANOUT_MS + 500) / 1000)

    after = {}
    for i, f in enumerate(FOLLOWERS):
        resp = local_read(f, key)
        after[f"follower{i + 2}"] = resp.status_code
        assert resp.status_code == 200, f"{f} never converged"
        assert resp.json()["value"] == value

    print(f"\n  during the window: {during}")
    print(f"  after convergence: {after}")

    # At least one Follower should have been caught behind. The first one may
    # legitimately already have the value — it is contacted within ~100 ms.
    assert any(code == 404 for code in during.values()), \
        f"no follower was caught mid-window: {during}"


# =========================================================================
# 3. Leaderless inconsistency window
# =========================================================================

def test_leaderless_write_coordinator_is_consistent():
    """After the Coordinator acknowledges, reading the Coordinator is correct.

    With W=N the Coordinator does not reply until every node holds the value,
    so this is the strongest case.
    """
    coordinator = LL[0]
    set_config(coordinator, r=1, w=5)

    key, value = unique_key("ll-coord"), "coordinated"
    assert write(coordinator, key, value).status_code == 201

    got = read(coordinator, key)
    assert got.status_code == 200
    assert got.json()["value"] == value


def test_leaderless_other_nodes_consistent_after_write():
    """After the Coordinator acknowledges with W=N, every other node agrees.

    Uses local_read rather than /kv: with R=1 a /kv read returns the node's own
    copy anyway, and local_read makes it explicit that no fan-out is hiding a
    stale replica.
    """
    coordinator = LL[0]
    set_config(coordinator, r=1, w=5)

    key, value = unique_key("ll-all"), "replicated"
    assert write(coordinator, key, value).status_code == 201

    for base in LL:
        got = local_read(base, key)
        assert got.status_code == 200, f"{base} has no copy after W=N"
        assert got.json()["value"] == value, f"{base} disagrees"


def test_leaderless_exposes_inconsistency_window():
    """Within the update window, a read to a non-Coordinator node is stale.

    The Coordinator replicates sequentially with 200 ms between peers, so a
    read arriving at a later peer during that fan-out sees the old value — or
    none at all. The assignment calls this flaw acceptable precisely so it can
    be demonstrated.

    Two keys are used per attempt: the key is written once and read mid-write,
    so there is a definite "old" state (absent) to observe.
    """
    coordinator = LL[0]
    others = LL[1:]
    set_config(coordinator, r=1, w=5)

    caught = []
    attempts = 5

    for _ in range(attempts):
        key, value = unique_key("ll-window"), "in-flight"

        # Write in a background thread so the test can read during the
        # Coordinator's fan-out rather than after it.
        import threading
        result = {}

        def do_write():
            result["resp"] = write(coordinator, key, value)

        t = threading.Thread(target=do_write)
        t.start()

        # Sample the last peer while the Coordinator is still working. It is
        # contacted last, so its window is the widest.
        time.sleep(0.15)
        mid = local_read(others[-1], key)
        if mid.status_code == 404:
            caught.append("stale")

        t.join()
        assert result["resp"].status_code == 201

        # After the Coordinator acknowledges with W=N, every node agrees.
        for base in LL:
            got = local_read(base, key)
            assert got.status_code == 200, f"{base} missing after W=N"
            assert got.json()["value"] == value

    assert caught, (
        f"no stale read observed in {attempts} attempts; the window on the "
        f"last peer should be roughly {FULL_FANOUT_MS} ms")


def test_leaderless_any_node_accepts_writes():
    """Any node can be the Write Coordinator — that is what leaderless means.

    Each node coordinates one write, and all five are then checked. This also
    exercises the node-ID tie-break in the version ordering, since different
    coordinators assign versions independently.
    """
    for i, coordinator in enumerate(LL):
        set_config(coordinator, r=1, w=5)
        key, value = unique_key(f"ll-any{i}"), f"from-node-{i + 1}"

        resp = write(coordinator, key, value)
        assert resp.status_code == 201, \
            f"{coordinator} refused a write: {resp.text}"

        for base in LL:
            got = local_read(base, key)
            assert got.status_code == 200, \
                f"{base} missing a write coordinated by {coordinator}"
            assert got.json()["value"] == value
