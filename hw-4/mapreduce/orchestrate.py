#!/usr/bin/env python3
"""
Drives the MapReduce pipeline across ECS tasks and records timings.

Usage:
    python orchestrate.py --bucket my-bucket --key hamlet.txt \
        --splitter 1.2.3.4 --mappers 5.6.7.8 9.10.11.12 13.14.15.16 \
        --reducer 17.18.19.20

The coordination is manual on purpose: there is no scheduler here, so this
script *is* the orchestrator. That is one of the things the assignment asks
you to reflect on.
"""

import argparse
import json
import time
from concurrent.futures import ThreadPoolExecutor

import requests

TIMEOUT = 300


def call(ip, path, params):
    """One GET against one task, timed from the client's side."""
    url = f"http://{ip}:8080{path}"
    t0 = time.perf_counter()
    r = requests.get(url, params=params, timeout=TIMEOUT)
    elapsed = time.perf_counter() - t0
    r.raise_for_status()
    return r.json(), elapsed


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--bucket", required=True)
    ap.add_argument("--key", default="hamlet.txt")
    ap.add_argument("--splitter", required=True)
    ap.add_argument("--mappers", nargs="+", required=True)
    ap.add_argument("--reducer", required=True)
    ap.add_argument("--out", default="results.json")
    args = ap.parse_args()

    n = len(args.mappers)
    wall_start = time.perf_counter()

    # ---- split (serial) ----
    print(f"splitting {args.key} into {n} chunks...")
    split, t_split = call(
        args.splitter, "/split",
        {"bucket": args.bucket, "key": args.key, "chunks": n},
    )
    print(f"  {t_split:.2f}s  chunks={split['chunks']}")
    print(f"  chunk sizes: {split['chunk_sizes']}")

    # ---- map (parallel) ----
    # Each mapper gets its own chunk, and they run concurrently. This is the
    # only phase that parallelises; everything else is serial, which is what
    # caps the overall speedup (Amdahl's Law).
    print(f"\nmapping across {n} tasks in parallel...")
    map_start = time.perf_counter()

    def run_mapper(pair):
        ip, chunk = pair
        return call(ip, "/map", {"bucket": args.bucket, "key": chunk})

    with ThreadPoolExecutor(max_workers=n) as pool:
        results = list(pool.map(run_mapper, zip(args.mappers, split["chunks"])))

    t_map_wall = time.perf_counter() - map_start

    map_times, outputs = [], []
    for i, (resp, elapsed) in enumerate(results):
        map_times.append(elapsed)
        outputs.append(resp["output"])
        print(f"  mapper {i}: {elapsed:.2f}s  "
              f"{resp['input_bytes']:,}B  {resp['words']:,} words  "
              f"server={resp['elapsed_ms']}ms")

    slowest = max(map_times)
    print(f"  wall: {t_map_wall:.2f}s   slowest mapper: {slowest:.2f}s")
    print(f"  imbalance: {(slowest - min(map_times)) / slowest * 100:.1f}% "
          f"(slowest vs fastest)")

    # ---- reduce (serial) ----
    print("\nreducing...")
    reduce_resp, t_reduce = call(
        args.reducer, "/reduce",
        {"bucket": args.bucket, "keys": ",".join(outputs)},
    )
    print(f"  {t_reduce:.2f}s  -> {reduce_resp['output']}")
    print(f"  {reduce_resp['total_words']:,} words, "
          f"{reduce_resp['unique']:,} unique")

    total = time.perf_counter() - wall_start

    print("\ntop 10 words:")
    for wf in reduce_resp["top10"]:
        print(f"  {wf['word']:12} {wf['count']:,}")

    # ---- phase breakdown ----
    serial = t_split + t_reduce
    print(f"\n{'phase':<10} {'seconds':>8} {'share':>7}")
    print(f"{'split':<10} {t_split:>8.2f} {t_split/total*100:>6.1f}%")
    print(f"{'map':<10} {t_map_wall:>8.2f} {t_map_wall/total*100:>6.1f}%")
    print(f"{'reduce':<10} {t_reduce:>8.2f} {t_reduce/total*100:>6.1f}%")
    print(f"{'TOTAL':<10} {total:>8.2f}")
    print(f"\nserial fraction (split+reduce): {serial/total*100:.1f}%")
    print(f"Amdahl ceiling with infinite mappers: "
          f"{total/serial:.2f}x speedup")

    record = {
        "key": args.key,
        "mappers": n,
        "input_bytes": split["bytes"],
        "chunk_sizes": split["chunk_sizes"],
        "split_s": t_split,
        "map_wall_s": t_map_wall,
        "map_times_s": map_times,
        "reduce_s": t_reduce,
        "total_s": total,
        "serial_fraction": serial / total,
        "total_words": reduce_resp["total_words"],
        "unique_words": reduce_resp["unique"],
    }
    with open(args.out, "a") as f:
        f.write(json.dumps(record) + "\n")
    print(f"\nappended to {args.out}")


if __name__ == "__main__":
    main()
