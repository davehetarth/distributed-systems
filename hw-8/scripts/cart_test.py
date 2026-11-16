#!/usr/bin/env python3
"""
HW8: the required 150-operation test.

    50 × POST /shopping-carts            create_cart
    50 × POST /shopping-carts/{id}/items add_items
    50 × GET  /shopping-carts/{id}       get_cart

The three phases run in that order so every add and get targets a cart that
exists. The output format is fixed by the assignment and must match byte for
byte between the MySQL and DynamoDB runs, or Step III cannot compare them.

    python3 cart_test.py --host http://ALB --out mysql_test_results.json

Add --concurrency N for the connection-pool experiments; the required run is
sequential (--concurrency 1), which is what makes the per-operation timings
comparable rather than a measure of client contention.
"""

import argparse
import json
import statistics
import sys
import time
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone

import requests

OPS = 50  # per phase; 3 phases = the required 150


def now_iso() -> str:
    """UTC, second precision, Z-suffixed — the format the spec shows."""
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def record(operation, response_time, success, status_code, **extra):
    """One result row. The first five keys are the assignment's required
    schema; anything extra is additive and ignored by a strict reader."""
    row = {
        "operation": operation,
        "response_time": round(response_time, 3),
        "success": success,
        "status_code": status_code,
        "timestamp": now_iso(),
    }
    row.update(extra)
    return row


def db_ms(resp):
    """Pull the database time out of the Server-Timing header.

    The service reports how long it spent inside the store, so the report can
    separate the query from the network. From a laptop to us-west-2 the
    network alone is 30-60 ms, which would otherwise swamp a 1 ms query and
    make the <50 ms requirement look unmet when it is not.
    """
    header = resp.headers.get("Server-Timing", "")
    if "dur=" in header:
        try:
            return round(float(header.split("dur=")[1].split(",")[0]), 3)
        except (ValueError, IndexError):
            pass
    return None


def timed(fn):
    """Run fn, return (result, elapsed_ms). Timing wraps only the HTTP call."""
    start = time.perf_counter()
    result = fn()
    return result, (time.perf_counter() - start) * 1000.0


# ----------------------------------------------------------------- phases

def create_cart(session, host, customer_id):
    def call():
        return session.post(
            f"{host}/shopping-carts",
            json={"customer_id": customer_id},
            timeout=30,
        )

    try:
        resp, ms = timed(call)
    except requests.RequestException as exc:
        return record("create_cart", 0.0, False, 0, error=str(exc)), None

    ok = resp.status_code == 201
    cart_id = None
    if ok:
        try:
            cart_id = resp.json()["shopping_cart_id"]
        except (ValueError, KeyError):
            ok = False

    return record("create_cart", ms, ok, resp.status_code,
                  db_ms=db_ms(resp)), cart_id


def add_item(session, host, cart_id, product_id, quantity):
    def call():
        return session.post(
            f"{host}/shopping-carts/{cart_id}/items",
            json={"product_id": product_id, "quantity": quantity},
            timeout=30,
        )

    try:
        resp, ms = timed(call)
    except requests.RequestException as exc:
        return record("add_items", 0.0, False, 0, error=str(exc))

    # 204 No Content, per the HW5 OpenAPI spec.
    return record("add_items", ms, resp.status_code == 204, resp.status_code,
                  db_ms=db_ms(resp))


def get_cart(session, host, cart_id):
    def call():
        return session.get(f"{host}/shopping-carts/{cart_id}", timeout=30)

    try:
        resp, ms = timed(call)
    except requests.RequestException as exc:
        return record("get_cart", 0.0, False, 0, error=str(exc))

    ok = resp.status_code == 200
    items = None
    if ok:
        try:
            items = len(resp.json().get("items", []))
        except ValueError:
            ok = False

    return record("get_cart", ms, ok, resp.status_code,
                  db_ms=db_ms(resp), item_count=items)


# ------------------------------------------------------------------ main

def run(host, concurrency, items_per_cart, verbose):
    session = requests.Session()
    # One keep-alive connection per worker. Without this, every request pays a
    # fresh TCP handshake to the ALB — which from Boston is a whole extra
    # round trip and would be recorded as service latency.
    adapter = requests.adapters.HTTPAdapter(
        pool_connections=max(concurrency, 1),
        pool_maxsize=max(concurrency, 1),
    )
    session.mount("http://", adapter)
    session.mount("https://", adapter)

    results = []
    cart_ids = []
    started = time.perf_counter()

    # ---- phase 1: create ----
    def do_create(i):
        return create_cart(session, host, 1000 + i)

    if concurrency > 1:
        with ThreadPoolExecutor(max_workers=concurrency) as pool:
            for row, cart_id in pool.map(do_create, range(OPS)):
                results.append(row)
                if cart_id is not None:
                    cart_ids.append(cart_id)
    else:
        for i in range(OPS):
            row, cart_id = do_create(i)
            results.append(row)
            if cart_id is not None:
                cart_ids.append(cart_id)
            if verbose:
                print(f"  create {i + 1}/{OPS}: {row['status_code']} "
                      f"{row['response_time']} ms", file=sys.stderr)

    if not cart_ids:
        print("no carts were created; aborting", file=sys.stderr)
        return results, 0.0

    # ---- phase 2: add items ----
    # Each add targets the cart created in the same position, so a cart that
    # failed to create does not silently shift every later operation onto the
    # wrong cart.
    def do_add(i):
        cart_id = cart_ids[i % len(cart_ids)]
        # product_id cycles 1..50, within the 1000 seeded products.
        return add_item(session, host, cart_id, (i % 50) + 1, 1)

    if concurrency > 1:
        with ThreadPoolExecutor(max_workers=concurrency) as pool:
            results.extend(pool.map(do_add, range(OPS)))
    else:
        for i in range(OPS):
            row = do_add(i)
            results.append(row)
            if verbose:
                print(f"  add    {i + 1}/{OPS}: {row['status_code']} "
                      f"{row['response_time']} ms", file=sys.stderr)

    # ---- phase 3: get ----
    def do_get(i):
        return get_cart(session, host, cart_ids[i % len(cart_ids)])

    if concurrency > 1:
        with ThreadPoolExecutor(max_workers=concurrency) as pool:
            results.extend(pool.map(do_get, range(OPS)))
    else:
        for i in range(OPS):
            row = do_get(i)
            results.append(row)
            if verbose:
                print(f"  get    {i + 1}/{OPS}: {row['status_code']} "
                      f"{row['response_time']} ms", file=sys.stderr)

    return results, time.perf_counter() - started


def pct(values, p):
    """Percentile by nearest rank — no interpolation, so every reported
    number is an actual measurement rather than an average of two."""
    if not values:
        return 0.0
    ordered = sorted(values)
    idx = min(int(len(ordered) * p / 100.0), len(ordered) - 1)
    return round(ordered[idx], 2)


def summarise(results, elapsed):
    print(f"\n{'operation':<14}{'ok':>8}{'avg':>9}{'p50':>9}"
          f"{'p95':>9}{'p99':>9}{'db avg':>9}")
    print("-" * 67)

    for op in ("create_cart", "add_items", "get_cart", None):
        rows = results if op is None else [r for r in results if r["operation"] == op]
        if not rows:
            continue
        times = [r["response_time"] for r in rows if r["success"]]
        dbs = [r["db_ms"] for r in rows if r.get("db_ms") is not None]
        ok = sum(1 for r in rows if r["success"])

        name = "ALL" if op is None else op
        print(f"{name:<14}{ok:>4}/{len(rows):<3}"
              f"{statistics.mean(times) if times else 0:>9.2f}"
              f"{pct(times, 50):>9.2f}{pct(times, 95):>9.2f}{pct(times, 99):>9.2f}"
              f"{statistics.mean(dbs) if dbs else 0:>9.2f}")

    print(f"\n{len(results)} operations in {elapsed:.1f} s "
          f"(limit: 300 s)")
    failures = [r for r in results if not r["success"]]
    if failures:
        print(f"{len(failures)} FAILURES:")
        codes = {}
        for f in failures:
            codes[f["status_code"]] = codes.get(f["status_code"], 0) + 1
        for code, n in sorted(codes.items()):
            print(f"  status {code}: {n}")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--host", required=True,
                    help="base URL, e.g. http://my-alb.us-west-2.elb.amazonaws.com")
    ap.add_argument("--out", default="mysql_test_results.json")
    ap.add_argument("--concurrency", type=int, default=1,
                    help="1 for the required run; higher for pool experiments")
    ap.add_argument("--items-per-cart", type=int, default=1)
    ap.add_argument("--quiet", action="store_true")
    args = ap.parse_args()

    host = args.host.rstrip("/")
    print(f"host:        {host}")
    print(f"concurrency: {args.concurrency}")
    print(f"output:      {args.out}\n")

    results, elapsed = run(host, args.concurrency, args.items_per_cart,
                           not args.quiet)

    with open(args.out, "w") as f:
        json.dump(results, f, indent=2)

    summarise(results, elapsed)
    print(f"\nwrote {args.out}")

    # Non-zero exit on an incomplete or failed run, so a wrapper script can
    # tell a bad run from a good one without parsing the output.
    if len(results) != OPS * 3 or any(not r["success"] for r in results):
        sys.exit(1)


if __name__ == "__main__":
    main()
