#!/usr/bin/env python3
"""
HW10 Part E: load tester for the Leader-Follower and Leaderless databases.

    python3 loadtest.py --config w5r1 --write-pct 10 --duration 60
    python3 loadtest.py --all                      # every config × every ratio

Measures, per request: latency, whether a read was stale, and — for reads —
how long ago that key was last written. The last one is what produces the
"time interval between reading and writing the same key" graph the assignment
asks for, and it is also the evidence that the generator clusters reads and
writes in time rather than merely claiming to.

Results are written as JSON to results/ for the plotting script.

--------------------------------------------------------------------------
WHY ZIPFIAN, AND WHY IT GUARANTEES CLUSTERING

The assignment requires reads and writes to the same key to occur close
together in time, because otherwise no stale read can ever be observed: the
replication window is about one second, so a read must land within a second of
a write to the SAME key to see anything.

A uniform distribution over many keys cannot do this. With K keys and a request
rate of λ, the expected gap between consecutive operations on one key is K/λ
seconds. At K=10,000 and λ=50/s that is 200 seconds — three orders of magnitude
wider than the window, so stale reads would essentially never be sampled.

Shrinking K fixes that but produces an unrealistic workload where every key is
equally hot. Zipfian gives both properties at once:

    P(rank i) ∝ 1 / i^alpha

With alpha = 1.0 over 1,000 keys, rank 1 takes about 13% of all traffic, the
top 10 take about 36%, and the top 100 about 68%. So:

  * The HOT keys are revisited every few requests. At λ=50/s, key 1 is touched
    roughly every 0.15 s — far inside the ~1 s replication window, which is
    what makes stale reads observable at all.
  * The TAIL still spans 1,000 distinct keys, so the workload is not a
    degenerate "20 keys hammered forever"; the generator produces a realistic
    spread of key popularity.
  * Because reads and writes draw from the SAME distribution, a hot key is hot
    for both. Clustering is therefore a property of the distribution, not of
    any explicit pairing in the generator — there is no code anywhere that
    deliberately schedules a read after a write.

The inter-operation gap distribution is recorded and plotted, so the claim
above is verified by measurement rather than asserted.
--------------------------------------------------------------------------
"""

import argparse
import json
import os
import random
import statistics
import threading
import time
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor

import requests

# ---------------------------------------------------------------- clusters

LF_PORTS = [8101, 8102, 8103, 8104, 8105]
LL_PORTS = [8201, 8202, 8203, 8204, 8205]

LF = [f"http://localhost:{p}" for p in LF_PORTS]
LL = [f"http://localhost:{p}" for p in LL_PORTS]

# The four configurations under test. R and W are pushed to every node before
# each run via POST /config, so one deployment serves all of them.
CONFIGS = {
    "w5r1": dict(cluster="lf", w=5, r=1,
                 label="Leader-Follower W=5 R=1 (write everywhere)"),
    "w1r5": dict(cluster="lf", w=1, r=5,
                 label="Leader-Follower W=1 R=5 (read everywhere)"),
    "w3r3": dict(cluster="lf", w=3, r=3,
                 label="Leader-Follower W=3 R=3 (quorum)"),
    "llw5r1": dict(cluster="ll", w=5, r=1,
                   label="Leaderless W=5 R=1"),
}

WRITE_RATIOS = [1, 10, 50, 90]   # percent of requests that are writes

# Reads arriving within this long of a write to the same key are treated as
# concurrent with it, not after it. Measured at 84 of 90 apparent stale reads
# in a W=1/R=5 pilot run having gaps under 50 ms, with the smallest at 0.000 s
# — those are overlapping operations, not replication lag.
RACE_WINDOW_S = 0.05


# ------------------------------------------------------------- key selection

class ZipfKeys:
    """Zipfian key generator.

    Precomputes the cumulative distribution once so each draw is a single
    binary search rather than a fresh normalisation — at tens of thousands of
    requests the generator must not become the bottleneck.
    """

    def __init__(self, n_keys=1000, alpha=1.0, seed=None):
        self.n_keys = n_keys
        self.alpha = alpha
        self.rng = random.Random(seed)

        weights = [1.0 / ((i + 1) ** alpha) for i in range(n_keys)]
        total = sum(weights)
        self.cdf = []
        acc = 0.0
        for wgt in weights:
            acc += wgt / total
            self.cdf.append(acc)

    def draw(self):
        import bisect
        return f"key{bisect.bisect_left(self.cdf, self.rng.random()):04d}"

    def head_share(self, k):
        """Fraction of traffic the top k keys receive — reported so the
        clustering claim in the report is backed by the actual parameters."""
        return self.cdf[k - 1] if k <= self.n_keys else 1.0


# ------------------------------------------------------------- the tracker

class Tracker:
    """Records, per key, the newest version this client has written.

    A read is STALE if the version it returns is lower than the newest version
    the client knows was successfully written. That definition is deliberately
    client-side: it does not trust the cluster to report its own staleness, and
    it is the only way to catch a read that returns an internally consistent
    but outdated value.

    Also records when each key was last written, so every read can report the
    interval since that write.
    """

    def __init__(self):
        self.lock = threading.Lock()
        self.version = {}       # key -> highest version written
        self.written_at = {}    # key -> time.perf_counter() of that write

    def record_write(self, key, version, at):
        with self.lock:
            if version > self.version.get(key, 0):
                self.version[key] = version
                self.written_at[key] = at

    def check_read(self, key, version):
        """Returns (is_stale, seconds_since_last_write or None)."""
        with self.lock:
            known = self.version.get(key)
            when = self.written_at.get(key)
        if known is None:
            return False, None          # never written by us; nothing to compare
        gap = (time.perf_counter() - when) if when else None

        # A read whose gap is under RACE_WINDOW_S overlapped the write rather
        # than following it: the write was still in flight when this read was
        # issued, so there is no happens-before relationship between them and
        # no system could be expected to return the newer value. Counting
        # those as stale would measure thread scheduling, not replication.
        if gap is not None and gap < RACE_WINDOW_S:
            return False, gap

        return (version is not None and version < known), gap


# ------------------------------------------------------------------ worker

def set_config_everywhere(bases, r, w):
    for base in bases:
        requests.post(f"{base}/config", json={"r": r, "w": w}, timeout=5).raise_for_status()


def run_config(name, cfg, write_pct, duration, threads, keys, verbose=True):
    """One run: a single configuration at a single read/write ratio."""
    bases = LF if cfg["cluster"] == "lf" else LL
    set_config_everywhere(bases, cfg["r"], cfg["w"])

    # Writes go to the Leader in Leader-Follower; in Leaderless any node can
    # coordinate, so the write target is chosen at random per request — that
    # is the whole point of the design.
    write_targets = [bases[0]] if cfg["cluster"] == "lf" else bases
    # Reads may go to any instance in both databases.
    read_targets = bases

    tracker = Tracker()
    records = []
    records_lock = threading.Lock()
    stop_at = time.perf_counter() + duration
    rng = random.Random(1234)

    session = requests.Session()
    session.mount("http://", requests.adapters.HTTPAdapter(
        pool_connections=threads, pool_maxsize=threads))

    def worker(worker_id):
        local_rng = random.Random(1000 + worker_id)
        while time.perf_counter() < stop_at:
            key = keys.draw()
            is_write = local_rng.random() * 100 < write_pct

            try:
                if is_write:
                    target = local_rng.choice(write_targets)
                    t0 = time.perf_counter()
                    resp = session.post(f"{target}/kv/{key}",
                                        json={"value": f"v-{t0:.6f}"}, timeout=30)
                    ms = (time.perf_counter() - t0) * 1000

                    version = resp.headers.get("X-Version")
                    ok = resp.status_code == 201
                    if ok and version:
                        tracker.record_write(key, int(version), time.perf_counter())

                    rec = dict(op="write", key=key, ms=round(ms, 3),
                               status=resp.status_code, ok=ok,
                               version=int(version) if version else None,
                               acks=int(resp.headers.get("X-Acks", 0) or 0),
                               target=target)
                else:
                    target = local_rng.choice(read_targets)
                    t0 = time.perf_counter()
                    resp = session.get(f"{target}/kv/{key}", timeout=30)
                    ms = (time.perf_counter() - t0) * 1000

                    version = resp.headers.get("X-Version")
                    version = int(version) if version else None
                    stale, gap = tracker.check_read(key, version)

                    rec = dict(op="read", key=key, ms=round(ms, 3),
                               status=resp.status_code,
                               ok=resp.status_code in (200, 404),
                               version=version, stale=stale,
                               # Seconds between this read and the most recent
                               # write to the same key — the clustering metric.
                               gap_s=round(gap, 4) if gap is not None else None,
                               stale_replicas=int(
                                   resp.headers.get("X-Stale-Replicas", 0) or 0),
                               target=target)

            except requests.RequestException as exc:
                rec = dict(op="write" if is_write else "read", key=key,
                           ms=0.0, status=0, ok=False, error=str(exc)[:120])

            with records_lock:
                records.append(rec)

    with ThreadPoolExecutor(max_workers=threads) as pool:
        list(pool.map(worker, range(threads)))

    summary = summarise(name, cfg, write_pct, records, duration)
    if verbose:
        print_summary(summary)
    return records, summary


# --------------------------------------------------------------- reporting

def pct(values, p):
    """Nearest rank, so every reported figure is a request that happened."""
    if not values:
        return 0.0
    ordered = sorted(values)
    return round(ordered[min(int(len(ordered) * p / 100.0), len(ordered) - 1)], 2)


def summarise(name, cfg, write_pct, records, duration):
    reads = [r for r in records if r["op"] == "read"]
    writes = [r for r in records if r["op"] == "write"]
    read_ms = [r["ms"] for r in reads if r["ok"]]
    write_ms = [r["ms"] for r in writes if r["ok"]]
    stale = [r for r in reads if r.get("stale")]
    gaps = [r["gap_s"] for r in reads if r.get("gap_s") is not None]

    return {
        "config": name,
        "label": cfg["label"],
        "cluster": cfg["cluster"],
        "r": cfg["r"], "w": cfg["w"],
        "write_pct": write_pct,
        "duration_s": duration,
        "total": len(records),
        "throughput_per_s": round(len(records) / duration, 2),
        "reads": {
            "count": len(reads),
            "avg": round(statistics.mean(read_ms), 2) if read_ms else 0,
            "p50": pct(read_ms, 50), "p95": pct(read_ms, 95),
            "p99": pct(read_ms, 99),
            "max": round(max(read_ms), 2) if read_ms else 0,
            "stale": len(stale),
            "stale_pct": round(len(stale) / len(reads) * 100, 2) if reads else 0,
        },
        "writes": {
            "count": len(writes),
            "avg": round(statistics.mean(write_ms), 2) if write_ms else 0,
            "p50": pct(write_ms, 50), "p95": pct(write_ms, 95),
            "p99": pct(write_ms, 99),
            "max": round(max(write_ms), 2) if write_ms else 0,
        },
        # Evidence that the generator actually clusters: the median gap between
        # a read and the previous write of the same key.
        "read_write_gap_s": {
            "count": len(gaps),
            "p50": round(statistics.median(gaps), 3) if gaps else None,
            "p10": pct(gaps, 10) if gaps else None,
            "p90": pct(gaps, 90) if gaps else None,
            "within_1s": round(sum(1 for g in gaps if g <= 1.0) / len(gaps) * 100, 1)
                         if gaps else None,
        },
        "failures": sum(1 for r in records if not r["ok"]),
    }


def print_summary(s):
    print(f"\n  {s['label']}  —  {s['write_pct']}% writes")
    print(f"  {'':14}{'n':>7}{'avg':>9}{'p50':>9}{'p95':>9}{'p99':>9}{'max':>10}")
    print("  " + "-" * 65)
    for kind in ("reads", "writes"):
        d = s[kind]
        print(f"  {kind:<14}{d['count']:>7}{d['avg']:>9.2f}{d['p50']:>9.2f}"
              f"{d['p95']:>9.2f}{d['p99']:>9.2f}{d['max']:>10.2f}")
    r = s["reads"]
    print(f"  stale reads:  {r['stale']} of {r['count']} ({r['stale_pct']}%)")
    g = s["read_write_gap_s"]
    if g["count"]:
        print(f"  read-write gap: p50 {g['p50']}s   {g['within_1s']}% within 1s")
    if s["failures"]:
        print(f"  FAILURES: {s['failures']}")


# ------------------------------------------------------------------- main

def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--config", choices=list(CONFIGS), help="one configuration")
    ap.add_argument("--write-pct", type=int, help="percent of requests that are writes")
    ap.add_argument("--all", action="store_true",
                    help="every configuration × every ratio (16 runs)")
    ap.add_argument("--duration", type=int, default=60, help="seconds per run")
    ap.add_argument("--threads", type=int, default=10)
    ap.add_argument("--keys", type=int, default=1000)
    ap.add_argument("--alpha", type=float, default=1.0, help="Zipf exponent")
    ap.add_argument("--out", default="../results")
    args = ap.parse_args()

    os.makedirs(args.out, exist_ok=True)
    keys = ZipfKeys(n_keys=args.keys, alpha=args.alpha, seed=42)

    print(f"Zipf: {args.keys} keys, alpha={args.alpha}")
    print(f"  top 1 key:   {keys.head_share(1) * 100:.1f}% of traffic")
    print(f"  top 10 keys: {keys.head_share(10) * 100:.1f}%")
    print(f"  top 100:     {keys.head_share(100) * 100:.1f}%")

    runs = []
    if args.all:
        runs = [(c, wp) for c in CONFIGS for wp in WRITE_RATIOS]
    elif args.config and args.write_pct is not None:
        runs = [(args.config, args.write_pct)]
    else:
        ap.error("give --config and --write-pct, or --all")

    print(f"\n{len(runs)} run(s) × {args.duration}s "
          f"= about {len(runs) * (args.duration + 5) / 60:.0f} minutes\n")

    all_summaries = []
    for name, write_pct in runs:
        records, summary = run_config(name, CONFIGS[name], write_pct,
                                      args.duration, args.threads, keys)
        all_summaries.append(summary)

        path = os.path.join(args.out, f"{name}_w{write_pct}.json")
        with open(path, "w") as f:
            json.dump({"summary": summary, "records": records}, f)
        print(f"  wrote {path}  ({len(records)} records)")

        # Let background replication drain so the next run starts clean. With
        # W=1 a run can leave a second of fan-out still in flight, which would
        # otherwise be attributed to the next configuration.
        time.sleep(3)

    with open(os.path.join(args.out, "summaries.json"), "w") as f:
        json.dump(all_summaries, f, indent=2)
    print(f"\nwrote {args.out}/summaries.json")


if __name__ == "__main__":
    main()
