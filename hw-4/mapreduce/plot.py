#!/usr/bin/env python3
"""
Plots the MapReduce experiment results.

Reads results.json (one JSON record per line, appended by orchestrate.py)
and produces three figures:

  1. Phase breakdown by file size      -> how time is spent as input grows
  2. Serial fraction vs file size      -> why speedup is capped, and improving
  3. 1 mapper vs 3 mappers             -> the measured speedup, Amdahl overlaid

Usage:
    python plot.py
    python plot.py --results results.json --out plots/
"""

import argparse
import json
import os

import matplotlib.pyplot as plt
import numpy as np

BLUE = "#14638f"
ORANGE = "#e08214"
GREEN = "#4a9d5f"
GREY = "#999999"


def load(path):
    with open(path) as f:
        return [json.loads(line) for line in f if line.strip()]


def mb(nbytes):
    return nbytes / 1_000_000


def fig_phases(runs, out):
    """Stacked bars: where the time goes as the input grows."""
    runs = sorted(runs, key=lambda r: r["input_bytes"])
    labels = [f"{mb(r['input_bytes']):.1f} MB" for r in runs]
    x = np.arange(len(runs))

    split = [r["split_s"] for r in runs]
    mapw = [r["map_wall_s"] for r in runs]
    red = [r["reduce_s"] for r in runs]

    fig, ax = plt.subplots(figsize=(8, 5))
    ax.bar(x, split, label="split (serial)", color=ORANGE)
    ax.bar(x, mapw, bottom=split, label="map (parallel)", color=BLUE)
    ax.bar(x, red, bottom=np.array(split) + np.array(mapw),
           label="reduce (serial)", color=GREEN)

    ax.set_xticks(x)
    ax.set_xticklabels(labels)
    ax.set_xlabel("Input size")
    ax.set_ylabel("Seconds")
    ax.set_title("Where the time goes, by input size (3 mappers)")
    ax.legend()
    ax.grid(axis="y", alpha=0.3)

    path = os.path.join(out, "phases.png")
    fig.tight_layout()
    fig.savefig(path, dpi=140)
    print(f"wrote {path}")


def fig_serial_fraction(runs, out):
    """The serial fraction falls as compute grows relative to fixed overhead."""
    runs = sorted(runs, key=lambda r: r["input_bytes"])
    sizes = [mb(r["input_bytes"]) for r in runs]
    frac = [r["serial_fraction"] * 100 for r in runs]
    ceiling = [1 / r["serial_fraction"] for r in runs]

    fig, ax1 = plt.subplots(figsize=(8, 5))

    ax1.plot(sizes, frac, "o-", color=ORANGE, label="serial fraction")
    ax1.set_xscale("log")
    ax1.set_xlabel("Input size (MB, log scale)")
    ax1.set_ylabel("Serial fraction (%)", color=ORANGE)
    ax1.tick_params(axis="y", labelcolor=ORANGE)
    ax1.set_ylim(0, 100)
    ax1.grid(alpha=0.3)

    ax2 = ax1.twinx()
    ax2.plot(sizes, ceiling, "s--", color=BLUE, label="Amdahl ceiling")
    ax2.set_ylabel("Max speedup, infinite mappers", color=BLUE)
    ax2.tick_params(axis="y", labelcolor=BLUE)
    ax2.set_ylim(0, max(ceiling) * 1.3)

    ax1.set_title("Serial overhead shrinks as the input grows")

    lines = ax1.get_lines() + ax2.get_lines()
    ax1.legend(lines, [l.get_label() for l in lines], loc="center right")

    path = os.path.join(out, "serial_fraction.png")
    fig.tight_layout()
    fig.savefig(path, dpi=140)
    print(f"wrote {path}")


def fig_speedup(runs, out):
    """1 mapper vs 3 mappers on the same file, with the Amdahl prediction."""
    # Largest file that was run with both 1 and 3 mappers.
    by_size = {}
    for r in runs:
        by_size.setdefault(r["input_bytes"], {})[r["mappers"]] = r

    pairs = [(sz, d) for sz, d in by_size.items() if 1 in d and 3 in d]
    if not pairs:
        print("skipping speedup plot: need runs with both 1 and 3 mappers "
              "on the same file")
        return

    size, d = max(pairs, key=lambda p: p[0])
    one, three = d[1], d[3]

    fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(11, 5))

    # --- left: phase breakdown, 1 vs 3 ---
    x = np.arange(2)
    split = [one["split_s"], three["split_s"]]
    mapw = [one["map_wall_s"], three["map_wall_s"]]
    red = [one["reduce_s"], three["reduce_s"]]

    ax1.bar(x, split, label="split (serial)", color=ORANGE)
    ax1.bar(x, mapw, bottom=split, label="map (parallel)", color=BLUE)
    ax1.bar(x, red, bottom=np.array(split) + np.array(mapw),
            label="reduce (serial)", color=GREEN)

    for i, r in enumerate([one, three]):
        ax1.text(i, r["total_s"] + 0.15, f"{r['total_s']:.2f}s",
                 ha="center", fontweight="bold")

    ax1.set_xticks(x)
    ax1.set_xticklabels(["1 mapper", "3 mappers"])
    ax1.set_ylabel("Seconds")
    ax1.set_title(f"Phase breakdown ({mb(size):.0f} MB input)")
    ax1.legend()
    ax1.grid(axis="y", alpha=0.3)

    # --- right: measured vs predicted speedup ---
    s = one["serial_fraction"]
    n = np.arange(1, 13)
    predicted = 1 / (s + (1 - s) / n)

    measured_total = one["total_s"] / three["total_s"]
    measured_map = one["map_wall_s"] / three["map_wall_s"]

    ax2.plot(n, predicted, "-", color=GREY,
             label=f"Amdahl (s={s:.1%})")
    ax2.plot(n, n, ":", color=GREY, alpha=0.5, label="linear (ideal)")
    ax2.plot(3, measured_total, "o", color=ORANGE, markersize=11,
             label=f"measured total: {measured_total:.2f}x")
    ax2.plot(3, measured_map, "s", color=BLUE, markersize=11,
             label=f"measured map phase: {measured_map:.2f}x")
    ax2.axhline(1 / s, ls="--", color=GREY, alpha=0.6)
    ax2.text(11.5, 1 / s + 0.12, f"ceiling {1/s:.2f}x",
             ha="right", fontsize=9, color=GREY)

    ax2.set_xlabel("Number of mappers")
    ax2.set_ylabel("Speedup")
    ax2.set_title("Measured speedup against Amdahl's Law")
    ax2.set_ylim(0, max(4, 1 / s * 1.4))
    ax2.legend(loc="upper left", fontsize=9)
    ax2.grid(alpha=0.3)

    path = os.path.join(out, "speedup.png")
    fig.tight_layout()
    fig.savefig(path, dpi=140)
    print(f"wrote {path}")

    print(f"\n  1 mapper:  {one['total_s']:.2f}s "
          f"(map {one['map_wall_s']:.2f}s)")
    print(f"  3 mappers: {three['total_s']:.2f}s "
          f"(map {three['map_wall_s']:.2f}s)")
    print(f"  total speedup:     {measured_total:.2f}x")
    print(f"  map-phase speedup: {measured_map:.2f}x")
    print(f"  Amdahl predicts:   {1/(s + (1-s)/3):.2f}x at n=3")
    print(f"  ceiling:           {1/s:.2f}x")


def fig_balance(runs, out):
    """Per-mapper times for the largest 3-mapper run."""
    three = [r for r in runs if r["mappers"] == 3]
    if not three:
        return
    r = max(three, key=lambda x: x["input_bytes"])

    times = r["map_times_s"]
    sizes = [s / 1_000_000 for s in r["chunk_sizes"]]
    x = np.arange(len(times))

    fig, (ax1, ax2) = plt.subplots(1, 2, figsize=(10, 4))

    ax1.bar(x, sizes, color=BLUE)
    ax1.set_xticks(x)
    ax1.set_xticklabels([f"chunk {i}" for i in x])
    ax1.set_ylabel("MB")
    ax1.set_title("Chunk sizes")
    ax1.grid(axis="y", alpha=0.3)

    ax2.bar(x, times, color=ORANGE)
    ax2.axhline(max(times), ls="--", color=GREY, alpha=0.7)
    ax2.text(len(times) - 0.5, max(times) * 1.01,
             "map phase waits for the slowest",
             ha="right", fontsize=8, color=GREY)
    ax2.set_xticks(x)
    ax2.set_xticklabels([f"mapper {i}" for i in x])
    ax2.set_ylabel("Seconds")
    ax2.set_title("Per-mapper time")
    ax2.grid(axis="y", alpha=0.3)

    imbalance = (max(times) - min(times)) / max(times) * 100
    fig.suptitle(f"Load balance at {mb(r['input_bytes']):.0f} MB "
                 f"(imbalance {imbalance:.1f}%)")

    path = os.path.join(out, "balance.png")
    fig.tight_layout()
    fig.savefig(path, dpi=140)
    print(f"wrote {path}")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--results", default="results.json")
    ap.add_argument("--out", default=".")
    args = ap.parse_args()

    os.makedirs(args.out, exist_ok=True)
    runs = load(args.results)
    print(f"loaded {len(runs)} runs from {args.results}\n")

    three = [r for r in runs if r["mappers"] == 3]
    if three:
        fig_phases(three, args.out)
        fig_serial_fraction(three, args.out)
        fig_balance(three, args.out)
    fig_speedup(runs, args.out)


if __name__ == "__main__":
    main()
