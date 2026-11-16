#!/usr/bin/env python3
"""
HW8 Step III, Part 0: merge the two required result files and verify them.

    python3 combine_results.py

Reads mysql_test_results.json and dynamodb_test_results.json from the current
directory, checks each has exactly 150 operations in a 50/50/50 split, writes
combined_results.json, and prints the Part 1 tables.

Why this script exists rather than two people computing their own numbers:
percentiles can be defined more than one way, and with only 50 samples per
operation the methods disagree substantially. Nearest rank and linear
interpolation gave p99 figures of 742.96 ms and 588.46 ms for the SAME
get_cart data. Every number in the report has to come from one method, or a
reader checking combined_results.json will not be able to reproduce the tables.
"""

import json
import statistics
import sys
from collections import Counter

REQUIRED_OPS = ("create_cart", "add_items", "get_cart")
PER_OP = 50


def load(path, label):
    """Read one result file, verify it, and tag every record with its database."""
    try:
        rows = json.load(open(path))
    except FileNotFoundError:
        sys.exit(f"missing {path} — put both result files in this directory")

    ops = Counter(r["operation"] for r in rows)
    problems = []
    if len(rows) != PER_OP * 3:
        problems.append(f"{len(rows)} records, expected {PER_OP * 3}")
    for op in REQUIRED_OPS:
        if ops[op] != PER_OP:
            problems.append(f"{op}: {ops[op]}, expected {PER_OP}")
    missing_db = sum(1 for r in rows if r.get("db_ms") is None)
    if missing_db:
        problems.append(f"{missing_db} records without db_ms")

    failures = sum(1 for r in rows if not r["success"])
    status = dict(Counter(r["status_code"] for r in rows))

    print(f"{label:<10} {len(rows):>3} ops   {dict(ops)}")
    print(f"{'':<10} failures: {failures}   status codes: {status}")
    if problems:
        print(f"{'':<10} PROBLEMS: {'; '.join(problems)}")
    print()

    for r in rows:
        r["database"] = label
    return rows, problems


def pct(values, p):
    """Percentile by nearest rank.

    No interpolation, so every reported number is a measurement that actually
    happened rather than an average of two that did. With 50 samples this
    matters: p99 lands on the single worst observation.
    """
    ordered = sorted(values)
    return ordered[min(int(len(ordered) * p / 100.0), len(ordered) - 1)]


def table(rows, label):
    print(f"--- {label} ---")
    print(f"{'operation':<14}{'avg':>9}{'p50':>9}{'p95':>9}{'p99':>9}{'db avg':>9}")
    print("-" * 59)
    for op in REQUIRED_OPS + (None,):
        subset = [r for r in rows if op is None or r["operation"] == op]
        times = [r["response_time"] for r in subset]
        dbs = [r["db_ms"] for r in subset if r.get("db_ms") is not None]
        print(f"{(op or 'ALL'):<14}"
              f"{statistics.mean(times):>9.2f}{pct(times, 50):>9.2f}"
              f"{pct(times, 95):>9.2f}{pct(times, 99):>9.2f}"
              f"{statistics.mean(dbs) if dbs else 0:>9.2f}")
    print()


def comparison(combined):
    """The Part 1 required table, computed rather than transcribed."""
    my = [r for r in combined if r["database"] == "mysql"]
    dd = [r for r in combined if r["database"] == "dynamodb"]

    def stat(rows, kind):
        times = [r["response_time"] for r in rows]
        if kind == "avg":
            return statistics.mean(times)
        if kind == "db":
            return statistics.mean([r["db_ms"] for r in rows if r.get("db_ms") is not None])
        return pct(times, int(kind[1:]))

    print("--- Part 1: required comparison table ---")
    print(f"{'metric':<22}{'MySQL':>10}{'DynamoDB':>11}{'winner':>11}{'margin':>20}")
    print("-" * 74)
    for kind, name in (("avg", "Avg response time"), ("p50", "P50 response time"),
                       ("p95", "P95 response time"), ("p99", "P99 response time"),
                       ("db", "Database time (avg)")):
        m, d = stat(my, kind), stat(dd, kind)
        winner = "MySQL" if m < d else "DynamoDB"
        diff = abs(d - m)
        share = diff / max(m, d) * 100
        print(f"{name:<22}{m:>10.2f}{d:>11.2f}{winner:>11}"
              f"{f'{diff:.2f} ms ({share:.1f}%)':>20}")

    ok_my = sum(1 for r in my if r["success"]) / len(my) * 100
    ok_dd = sum(1 for r in dd if r["success"]) / len(dd) * 100
    print(f"{'Success rate':<22}{ok_my:>9.1f}%{ok_dd:>10.1f}%"
          f"{('tie' if ok_my == ok_dd else 'see above'):>11}")
    print(f"{'Total operations':<22}{len(my):>10}{len(dd):>11}")
    print()

    print("--- Part 1: operation-specific breakdown ---")
    print(f"{'operation':<14}{'MySQL avg':>11}{'DDB avg':>10}{'faster by':>22}"
          f"{'MySQL db':>10}{'DDB db':>9}")
    print("-" * 76)
    for op in REQUIRED_OPS:
        m = [r for r in my if r["operation"] == op]
        d = [r for r in dd if r["operation"] == op]
        ma, da = statistics.mean([r["response_time"] for r in m]), \
                 statistics.mean([r["response_time"] for r in d])
        mdb = statistics.mean([r["db_ms"] for r in m if r.get("db_ms") is not None])
        ddb = statistics.mean([r["db_ms"] for r in d if r.get("db_ms") is not None])
        winner = "MySQL" if ma < da else "DynamoDB"
        print(f"{op.upper():<14}{ma:>11.2f}{da:>10.2f}"
              f"{f'{winner}, {abs(da - ma):.2f} ms':>22}{mdb:>10.2f}{ddb:>9.2f}")
    print()

    print("--- tail ratio (p99 / p50) ---")
    for op in REQUIRED_OPS + (None,):
        m = [r["response_time"] for r in my if op is None or r["operation"] == op]
        d = [r["response_time"] for r in dd if op is None or r["operation"] == op]
        print(f"{(op or 'ALL'):<14}MySQL {pct(m, 99) / pct(m, 50):>5.2f}x"
              f"   DynamoDB {pct(d, 99) / pct(d, 50):>5.2f}x")
    print()


def main():
    print()
    mysql, p1 = load("mysql_test_results.json", "mysql")
    dynamo, p2 = load("dynamodb_test_results.json", "dynamodb")

    combined = mysql + dynamo
    with open("combined_results.json", "w") as f:
        json.dump(combined, f, indent=2)
    print(f"wrote combined_results.json: {len(combined)} operations "
          f"({len(mysql)} mysql + {len(dynamo)} dynamodb)\n")

    table(mysql, "mysql")
    table(dynamo, "dynamodb")
    comparison(combined)

    if p1 or p2:
        sys.exit("verification found problems — see PROBLEMS above")
    print("Part 0 verification: PASSED\n")


if __name__ == "__main__":
    main()
