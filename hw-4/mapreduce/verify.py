#!/usr/bin/env python3
"""
Verifies the distributed result by counting the same file on one machine
and diffing. The assignment asks whether the final JSON "matches with the
real results" -- this is how you show that it does.

Usage:
    aws s3 cp s3://YOUR-BUCKET/final.json .
    python verify.py --text data/hamlet.txt --result final.json
"""

import argparse
import json
import re
from collections import Counter

TOKEN = re.compile(r"[a-z']+")


def count_locally(path):
    with open(path, encoding="utf-8", errors="replace") as f:
        return Counter(TOKEN.findall(f.read().lower()))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--text", required=True)
    ap.add_argument("--result", required=True)
    args = ap.parse_args()

    local = count_locally(args.text)
    with open(args.result) as f:
        dist = Counter(json.load(f))

    print(f"local:       {sum(local.values()):,} words, {len(local):,} unique")
    print(f"distributed: {sum(dist.values()):,} words, {len(dist):,} unique")

    if local == dist:
        print("\nIDENTICAL -- distributed result matches the single-machine count")
        return

    print("\nMISMATCH")
    only_local = set(local) - set(dist)
    only_dist = set(dist) - set(local)
    if only_local:
        print(f"  {len(only_local)} words only in local, e.g. {list(only_local)[:5]}")
    if only_dist:
        print(f"  {len(only_dist)} words only in distributed, e.g. {list(only_dist)[:5]}")

    differing = [(w, local[w], dist[w]) for w in set(local) & set(dist)
                 if local[w] != dist[w]]
    if differing:
        print(f"  {len(differing)} words with different counts:")
        for w, a, b in differing[:10]:
            print(f"    {w:15} local={a} dist={b}")
        print("\n  Differences at chunk boundaries would suggest the splitter "
              "cut mid-word.")


if __name__ == "__main__":
    main()
