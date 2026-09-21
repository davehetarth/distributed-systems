import time
import json
import requests
import numpy as np
import matplotlib.pyplot as plt

EC2_URL = "http://18.233.102.251:8080/albums"
DURATION = 60


def load_test(url, duration_seconds=DURATION):
    response_times = []
    timestamps = []
    failures = 0

    start_time = time.time()
    start_perf = time.perf_counter()
    end_time = start_time + duration_seconds

    print(f"Starting load test against {url} for {duration_seconds}s...")

    while time.time() < end_time:
        try:
            t0 = time.perf_counter()
            response = requests.get(url, timeout=10)
            t1 = time.perf_counter()

            if response.status_code == 200:
                response_times.append((t1 - t0) * 1000)
                timestamps.append(t0 - start_perf)
            else:
                failures += 1
                print(f"  status {response.status_code}")

        except requests.exceptions.RequestException as e:
            failures += 1
            print(f"  request failed: {e}")

    return response_times, timestamps, failures


times, stamps, failures = load_test(EC2_URL)
arr = np.array(times)

stats = {
    "url": EC2_URL,
    "duration_s": DURATION,
    "total_requests": len(times),
    "failures": failures,
    "throughput_rps": round(len(times) / DURATION, 1),
    "min_ms": round(arr.min(), 2),
    "mean_ms": round(arr.mean(), 2),
    "median_ms": round(np.median(arr), 2),
    "p95_ms": round(np.percentile(arr, 95), 2),
    "p99_ms": round(np.percentile(arr, 99), 2),
    "max_ms": round(arr.max(), 2),
    "stdev_ms": round(arr.std(), 2),
}

print("\n--- results ---")
for k, v in stats.items():
    print(f"{k:18} {v}")

with open("results.json", "w") as f:
    json.dump({"stats": stats, "response_times_ms": times}, f, indent=2)

fig, axes = plt.subplots(3, 1, figsize=(11, 12))

axes[0].hist(arr, bins=60, color="#14638f", alpha=0.8)
axes[0].axvline(stats["median_ms"], color="green", ls="--",
                label=f"median {stats['median_ms']}ms")
axes[0].axvline(stats["p95_ms"], color="orange", ls="--",
                label=f"p95 {stats['p95_ms']}ms")
axes[0].axvline(stats["p99_ms"], color="red", ls="--",
                label=f"p99 {stats['p99_ms']}ms")
axes[0].set_xlabel("Response time (ms)")
axes[0].set_ylabel("Count")
axes[0].set_title("Distribution of response times")
axes[0].legend()

axes[1].scatter(stamps, arr, s=4, alpha=0.4, color="#14638f")
axes[1].set_xlabel("Seconds into test")
axes[1].set_ylabel("Response time (ms)")
axes[1].set_title("Response time over the test window")

srt = np.sort(arr)
pct = np.arange(1, len(srt) + 1) / len(srt) * 100
axes[2].plot(pct, srt, color="#14638f")
axes[2].set_xlabel("Percentile")
axes[2].set_ylabel("Response time (ms)")
axes[2].set_title("Latency by percentile")
axes[2].grid(alpha=0.3)

plt.tight_layout()
plt.savefig("latency.png", dpi=130)
print("\nsaved latency.png and results.json")
plt.show()
