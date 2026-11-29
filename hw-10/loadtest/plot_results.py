#!/usr/bin/env python3
"""
HW10: graphs for the report, from the load-test results.

    python3 plot_results.py

Reads ../results/*.json and writes PNGs to ../results/figures/.

Four figures, matching the assignment's deliverables:

  fig1_read_latency.png    read latency distribution, every config × ratio
  fig2_write_latency.png   write latency distribution, every config × ratio
  fig3_read_write_gap.png  time between reading and writing the same key —
                           the evidence that the generator clusters in time
  fig4_tails.png           the long tail, on a log axis, because the W=1/R=5
                           90%-write run spans 53 ms to 10 s and a linear
                           axis makes it invisible

Latency is plotted as a CDF rather than a histogram. A histogram of these
distributions is almost useless: the W=5 writes are a spike at 1,015 ms with
nothing either side, and the interesting part of the read distributions is the
tail, which a histogram buries in a bin of height one. A CDF shows the median,
the shape and the tail on one axis, and lets four series be compared without
overplotting.
"""

import json
import os
from glob import glob

import matplotlib
matplotlib.use("Agg")
import matplotlib.pyplot as plt
import numpy as np

RESULTS = "../results"
FIGURES = os.path.join(RESULTS, "figures")

CONFIG_ORDER = ["w5r1", "w1r5", "w3r3", "llw5r1"]
CONFIG_LABEL = {
    "w5r1": "LF  W=5 R=1",
    "w1r5": "LF  W=1 R=5",
    "w3r3": "LF  W=3 R=3",
    "llw5r1": "Leaderless  W=5 R=1",
}
RATIOS = [1, 10, 50, 90]

# One colour per configuration, consistent across every figure, so a reader
# tracks a series by colour rather than re-reading the legend each time.
COLOUR = {
    "w5r1": "#1a4a52",
    "w1r5": "#c2410c",
    "w3r3": "#4a7c8c",
    "llw5r1": "#7a2e0a",
}


def load_all():
    """Returns {(config, write_pct): records}."""
    data = {}
    for path in glob(os.path.join(RESULTS, "*_w*.json")):
        name = os.path.basename(path).replace(".json", "")
        if name == "summaries":
            continue
        config, _, pct = name.rpartition("_w")
        if config not in CONFIG_LABEL:
            continue
        with open(path) as f:
            data[(config, int(pct))] = json.load(f)["records"]
    return data


def cdf(ax, values, label, colour, linestyle="-"):
    """Plot the empirical CDF of values."""
    if not values:
        return
    x = np.sort(values)
    y = np.arange(1, len(x) + 1) / len(x) * 100
    ax.plot(x, y, label=label, color=colour, linewidth=1.6, linestyle=linestyle)


def latency_figure(data, op, filename, title, logx=False):
    """One panel per write ratio; one line per configuration."""
    fig, axes = plt.subplots(2, 2, figsize=(11, 8))
    fig.suptitle(title, fontsize=13, y=0.98)

    for ax, ratio in zip(axes.flat, RATIOS):
        for config in CONFIG_ORDER:
            records = data.get((config, ratio))
            if not records:
                continue
            vals = [r["ms"] for r in records if r["op"] == op and r["ok"]]
            cdf(ax, vals, CONFIG_LABEL[config], COLOUR[config])

        ax.set_title(f"{ratio}% writes / {100 - ratio}% reads", fontsize=10)
        ax.set_xlabel("latency (ms)")
        ax.set_ylabel("percentile")
        ax.grid(alpha=0.3)
        ax.set_ylim(0, 100)
        if logx:
            ax.set_xscale("log")

    # One legend for the figure rather than four identical ones.
    handles, labels = axes.flat[0].get_legend_handles_labels()
    fig.legend(handles, labels, loc="lower center", ncol=4, frameon=False,
               bbox_to_anchor=(0.5, -0.01))

    fig.tight_layout(rect=[0, 0.04, 1, 0.96])
    out = os.path.join(FIGURES, filename)
    fig.savefig(out, dpi=150, bbox_inches="tight")
    plt.close(fig)
    print(f"  {out}")


def gap_figure(data):
    """Distribution of the interval between a read and the previous write of
    the same key.

    This is the figure that justifies the generator. If the Zipfian choice
    works, most reads fall within the replication window (~1 s); if it did not,
    the mass would sit at tens of seconds and no stale read could ever be
    sampled.
    """
    fig, axes = plt.subplots(1, 2, figsize=(12, 4.5))

    # Left: CDF by write ratio, pooled across configurations. Higher write
    # ratios should shift the curve left — more writes means a shorter wait
    # until the next one touches the same key.
    ax = axes[0]
    for ratio in RATIOS:
        gaps = []
        for config in CONFIG_ORDER:
            for r in data.get((config, ratio), []):
                if r["op"] == "read" and r.get("gap_s") is not None:
                    gaps.append(r["gap_s"])
        if gaps:
            x = np.sort(gaps)
            y = np.arange(1, len(x) + 1) / len(x) * 100
            ax.plot(x, y, linewidth=1.6, label=f"{ratio}% writes")

    ax.axvline(1.0, color="#c2410c", linestyle="--", linewidth=1.2)
    ax.text(1.05, 8, "≈ replication window", color="#c2410c", fontsize=8)
    ax.set_xscale("log")
    ax.set_xlabel("seconds since the last write to the same key")
    ax.set_ylabel("percentile")
    ax.set_title("Read-to-write interval, by write ratio", fontsize=10)
    ax.grid(alpha=0.3)
    ax.legend(fontsize=8, frameon=False)

    # Right: how often a read lands inside the window, which is the number the
    # report quotes as evidence of clustering.
    ax = axes[1]
    width = 0.2
    xs = np.arange(len(RATIOS))
    for i, config in enumerate(CONFIG_ORDER):
        shares = []
        for ratio in RATIOS:
            gaps = [r["gap_s"] for r in data.get((config, ratio), [])
                    if r["op"] == "read" and r.get("gap_s") is not None]
            shares.append(100 * sum(1 for g in gaps if g <= 1.0) / len(gaps)
                          if gaps else 0)
        ax.bar(xs + i * width, shares, width, label=CONFIG_LABEL[config],
               color=COLOUR[config])

    ax.set_xticks(xs + width * 1.5)
    ax.set_xticklabels([f"{r}%" for r in RATIOS])
    ax.set_xlabel("write ratio")
    ax.set_ylabel("% of reads within 1 s of a write")
    ax.set_title("Reads landing inside the replication window", fontsize=10)
    ax.grid(alpha=0.3, axis="y")
    ax.legend(fontsize=7, frameon=False)

    fig.tight_layout()
    out = os.path.join(FIGURES, "fig3_read_write_gap.png")
    fig.savefig(out, dpi=150, bbox_inches="tight")
    plt.close(fig)
    print(f"  {out}")


def tail_figure(data):
    """The long tail, which the linear CDFs cannot show.

    The W=1/R=5 run at 90% writes spans 53 ms to 10 s. On a linear axis the
    entire distribution collapses against the left edge and the tail is
    invisible; on a log axis it is the dominant feature.
    """
    fig, axes = plt.subplots(1, 2, figsize=(12, 4.5))

    # Left: read latency at 90% writes, log axis, every configuration.
    ax = axes[0]
    for config in CONFIG_ORDER:
        vals = [r["ms"] for r in data.get((config, 90), [])
                if r["op"] == "read" and r["ok"]]
        cdf(ax, vals, CONFIG_LABEL[config], COLOUR[config])
    ax.set_xscale("log")
    ax.set_xlabel("read latency (ms, log scale)")
    ax.set_ylabel("percentile")
    ax.set_title("Read latency at 90% writes — the tail", fontsize=10)
    ax.grid(alpha=0.3)
    ax.legend(fontsize=8, frameon=False, loc="lower right")

    # Right: p50 against p99 per configuration and ratio, showing how far the
    # tail departs from the median. A flat line means a predictable system.
    ax = axes[1]
    for config in CONFIG_ORDER:
        ratios_seen, spread = [], []
        for ratio in RATIOS:
            vals = sorted(r["ms"] for r in data.get((config, ratio), [])
                          if r["op"] == "read" and r["ok"])
            if len(vals) < 10:
                continue
            p50 = vals[len(vals) // 2]
            p99 = vals[min(int(len(vals) * 0.99), len(vals) - 1)]
            ratios_seen.append(ratio)
            spread.append(p99 / p50 if p50 else 0)
        ax.plot(ratios_seen, spread, "o-", label=CONFIG_LABEL[config],
                color=COLOUR[config], linewidth=1.6)

    ax.set_yscale("log")
    ax.set_xlabel("write ratio (%)")
    ax.set_ylabel("read p99 / p50")
    ax.set_title("Tail ratio: how far p99 departs from the median", fontsize=10)
    ax.grid(alpha=0.3)
    ax.legend(fontsize=8, frameon=False)

    fig.tight_layout()
    out = os.path.join(FIGURES, "fig4_tails.png")
    fig.savefig(out, dpi=150, bbox_inches="tight")
    plt.close(fig)
    print(f"  {out}")


def print_table(data):
    """The numbers behind the figures, for pasting into the report."""
    print("\nconfig          writes%   read p50   read p95   read p99   "
          "write p50  write p99   stale   n")
    print("-" * 100)
    for config in CONFIG_ORDER:
        for ratio in RATIOS:
            records = data.get((config, ratio))
            if not records:
                continue
            reads = [r for r in records if r["op"] == "read" and r["ok"]]
            writes = [r for r in records if r["op"] == "write" and r["ok"]]
            rv = sorted(r["ms"] for r in reads)
            wv = sorted(r["ms"] for r in writes)

            def p(vals, q):
                return vals[min(int(len(vals) * q / 100), len(vals) - 1)] if vals else 0

            stale = sum(1 for r in reads if r.get("stale"))
            print(f"{CONFIG_LABEL[config]:<16}{ratio:>5}   {p(rv,50):>9.2f}  "
                  f"{p(rv,95):>9.2f}  {p(rv,99):>9.2f}  {p(wv,50):>9.2f}  "
                  f"{p(wv,99):>9.2f}  {stale:>6}  {len(records):>6}")


def main():
    os.makedirs(FIGURES, exist_ok=True)
    data = load_all()
    if not data:
        raise SystemExit(f"no results in {RESULTS} — run loadtest.py --all first")

    print(f"loaded {len(data)} runs\n")

    # Log axis: the W=1/R=5 run at 90% writes spans 53 ms to 10 s, so on a
    # linear axis every curve collapses against the left edge and the only
    # visible feature is the outlier. Writes stay linear — their three bands
    # (~2 ms, ~615 ms, ~1,020 ms) are the point and a log axis would compress
    # exactly the separation worth seeing.
    latency_figure(data, "read", "fig1_read_latency.png",
                   "Read latency distribution (CDF) by configuration and write ratio",
                   logx=True)
    latency_figure(data, "write", "fig2_write_latency.png",
                   "Write latency distribution (CDF) by configuration and write ratio")
    gap_figure(data)
    tail_figure(data)

    print_table(data)


if __name__ == "__main__":
    main()
