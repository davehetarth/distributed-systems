# Evaluating a File Transfer Service — Findings

CS6650 Midterm Mastery Part 2 · Hetarth Dave

Service under test: `dnunez02/file-transfer-playservice` (forked, unmodified).
Presentation: `file-transfer-experiments.pdf`.

---

## 0. What the service is, and what I did not change

An HTTP file-sharing service in two tiers:

```
client → ALB → gateway → (custom protocol over UDP) → NLB → backend → S3
```

The gateway accepts `GET /files?name=…` and translates it into the FTP_6650
protocol; the backend reads from S3 and answers over UDP.

**The protocol is where the interesting behaviour lives.** The client sends
`OPEN <file>`; the server splits the file into **64-byte chunks** and sends each
one **exactly once**; the client waits for silence, identifies missing chunk IDs,
and sends one `RETY` per gap. Up to 5 rounds, with a 2-second read timeout each.
The server never retransmits on its own initiative — **reliability is entirely
the client's responsibility.**

**I made no code changes to the service.** All three experiments vary only
configured parameters (`-send-loss`, file size) and the deployment environment
(local loopback vs AWS). The scripts I wrote drive the service from outside; none
of them touch its source.

### Why 64 bytes matters

| File | Datagrams |
|---|---|
| 16 KB | 256 |
| 64 KB | 1,024 |
| 256 KB | 4,096 |
| 1 MB | 16,384 |
| 4 MB (documented max) | 65,536 |

Every datagram is an independent chance to lose data, and every loss costs a
round trip to recover. That ratio drives all three results.

### Method

20 trials per data point, so an 80% success rate is distinguishable from 100%.
Experiments 1 and 2 ran locally at no cost; only experiment 3 required AWS.
Each run restarts the backend and gateway with the parameters under test and
health-checks the gateway before recording any result.

---

## 1. Where does the retry mechanism stop working?

**Fixed:** 1 MB file (16,384 chunks), default client retries, local loopback.
**Varied:** backend `-send-loss` from 0 to 20%.
**Script:** `sweep-loss.sh`, `sweep-fine.sh` · **Data:** `loss-sweep-*.csv`, `loss-fine-*.csv`

### Prediction, recorded before running

With five retry rounds each recovering ~99% of what remains, convergence should
be geometric. Chunks still missing after *r* rounds at loss *p*:
`16384 × p^(r+1)`. At 20% loss that is ≈ 1 chunk. **I predicted the cliff would
sit near 20%.**

### Result

| Send loss | Success | Time |
|---|---|---|
| 0% | 20 / 20 | 2.1 s |
| 1% | 19 / 20 | 10–12 s |
| **2%** | **0 / 20** | **12.3 s** |
| 3% | 0 / 20 | 12.3 s |
| 5% | 0 / 20 | 12.3 s |
| 10% | 0 / 20 | 12.4 s |
| 20% | 0 / 20 | 12.4 s |

**The cliff is between 1% and 2% — wrong by an order of magnitude.** One
percentage point takes the service from 95% success to zero. That is not a
degradation curve; it is a threshold.

### What the timing reveals

**Every failure took 12.3 seconds, whether loss was 2% or 20%.** If failures
were loss-dependent, higher loss should fail differently. A near-constant time
points at a fixed budget rather than slow convergence:

```
maxRetryRounds (5) × readTimeout (2 s)  = 10 s
+ the initial OPEN read                 ≈  2 s
                                        ───────
                                          12 s
```

The constant is exact. **Failures are the retry budget running out, and the
budget is identical whether 3 chunks are missing or 3,000.**

Note also that success at 1% costs **5× the latency** of 0% (10–12 s vs 2.1 s) —
it is using all five rounds and barely completing.

---

## 2. Is the limit the loss rate, or the size of the recovery burst?

**Fixed:** 2% send loss, default retries, local.
**Varied:** file size, and therefore how many chunks must be recovered at once.
**Script:** `sweep-size.sh` · **Data:** `size-sweep-*.csv`

### Result

| File | Chunks | ≈ missing at 2% | Success |
|---|---|---|---|
| 64 KB | 1,024 | 20 | 20 / 20 |
| 128 KB | 2,048 | 41 | 20 / 20 |
| 256 KB | 4,096 | 82 | 20 / 20 |
| **512 KB** | **8,192** | **164** | **15 / 20** |
| 1 MB | 16,384 | 328 | 0 / 20 |

**The transition sits at roughly 164 missing chunks.**

### The control that settles it

Running the loss sweep against a 64 KB file instead of 1 MB:

| Send loss | 64 KB (1,024 chunks) | 1 MB (16,384 chunks) |
|---|---|---|
| 1% | 20 / 20 | 19 / 20 |
| 2% | **20 / 20** | **0 / 20** |
| 3% | **20 / 20** | 0 / 20 |

**A higher loss rate on a smaller file is fine.** 64 KB survives 3% perfectly
while 1 MB dies at 2%. If the limit were the loss *rate*, that could not happen.

> **The constraint is how many chunks need recovering at once, not what
> fraction are lost.**

### Mechanism

The client sends every missing `RETY` back to back with no pacing:

```go
for _, id := range missing {
    fmt.Fprintf(conn, "RETY %v %v", filename, id)
}
```

328 datagrams into a socket in a tight loop. The kernel send buffer, the
server's receive buffer and its 8 workers all have finite capacity. Past some
burst size the effective loss **during recovery** far exceeds the configured
loss.

**The recovery mechanism degrades the channel it is trying to recover on**,
which is why the transition is sharp: below the burst threshold retries work
almost perfectly, above it they collapse.

---

## 3. What happens when the same code is deployed for real?

**Fixed:** loss injector set to **zero**, default retries, 256 KB and below.
**Varied:** local loopback vs AWS (gateway and backend in separate ECS tasks,
NLB between them, files from S3).
**Script:** `experiments/aws-size-sweep.sh` · **Data:** `aws-size-*.csv`

### 3a — the real network costs loss nobody configured

| File | Chunks | Local @ 0% | **AWS @ 0%** |
|---|---|---|---|
| 16 KB | 256 | — | **20 / 20** |
| 64 KB | 1,024 | 20 / 20 | **16 / 20** |
| 128 KB | 2,048 | 20 / 20 | **3 / 20** |
| 256 KB | 4,096 | 20 / 20 | **0 / 20** |
| 1 MB | 16,384 | 20 / 20 | — |

**Same code, same `send_loss=0`, and the usable size falls from 1 MB to 16 KB.**

Working backwards from the ~164-chunk threshold established in experiment 2: if
64 KB (1,024 chunks) is marginal and 128 KB (2,048) mostly fails, roughly 164
chunks are going missing somewhere between 1,024 and 2,048 sent. **That implies
an effective loss rate of 8–15% on the real path, with the injector at zero.**

The cause is almost certainly the service's own send pattern — thousands of
64-byte datagrams fired in a tight loop with no pacing, overflowing buffers
between the backend, the NLB and the gateway.

**The documented maximum is 4 MB. The largest size that works reliably is
16 KB** — a factor of 250.

**The failure is silent.** A developer testing locally sees loss set to zero and
1 MB files working perfectly, and would ship this with no indication of a
problem.

### 3b — under load, nothing measures the real constraint

**Load:** 30 concurrent users, 16 KB files (the only size that works reliably,
so the measurement is of scaling rather than of failure), 6 minutes, FastHttpUser.
**Script:** `experiments/locustfile.py` · **Data:** `exp3b_*.csv`

| | Value |
|---|---|
| Throughput | **4.6 req/s** |
| Median latency | **6,300 ms** |
| p99 | 12,000 ms |
| **Failures** | **626 / 1,655 = 37.8%** |
| **Failure code** | **503, every one** |

**503 is the gateway's own rejection**, not a timeout. `max_inflight = 4` per
gateway task × 2 tasks = **8 concurrent transfers**, against 30 users. The other
22 are refused immediately.

#### Scaling behaviour

| Tier | Load balancer | Scales on | Observed | Scaled? |
|---|---|---|---|---|
| Gateway | ALB (layer 7) | `ALBRequestCountPerTarget`, 100/min | target crossed | **yes, 2 → 3 at 21:12:50** |
| Backend | NLB (layer 4) | `ECSServiceAverageCPUUtilization`, 60% | **13.9% peak** | **never** |

Backend CPU across the run: 6.2, 6.7, 9.0, 13.1, 8.7, **13.9**, 6.2, 4.0, 2.3,
5.9, 7.2, 5.7, 4.9, 4.6 — against a 60% target it was never remotely close.

#### Why the metrics are wrong in both directions

**The backend does all the real work** — fetching from S3, chunking, firing
thousands of datagrams — **at under 14% CPU**, because that work is syscalls and
socket I/O rather than computation. Its actual constraints are `WORKERS=8` and
socket throughput, neither of which appears in `CPUUtilization`.

The Terraform admits why:

```hcl
# Backend: a network load balancer has no per-target request metric, so scale on CPU
```

**The metric was chosen by what the load balancer could offer, not by what
limits the service.** An NLB is layer 4 and has no concept of a request, so
`ALBRequestCountPerTarget` has no equivalent; CPU was the only predefined ECS
metric left, and it happens to be blind to this workload.

**The gateway did scale — but on a metric inflated by its own failures.**
Rejections are requests, and a 503 returns in milliseconds, so the request rate
rose partly *because* the service was failing. Adding a task was the right
action for the wrong reason.

**And the binding constraint has no metric at all.** `max_inflight` is a hard
admission limit producing a 37.8% error rate, and nothing in either scaling
policy observes it.

> **A 503 rate of 37.8% is the clearest possible signal of saturation, and
> neither autoscaler is watching it.**

---

## 4. Conclusions

1. **Retry capacity is a burst size, not a loss rate.** ~164 chunks recoverable
   at once. A 64 KB file survives 3% loss; a 1 MB file dies at 2%.

2. **Failures are budget exhaustion, timed to the second.** Every failure took
   12.3 s = 5 rounds × 2 s + one read, identical whether 3 or 3,000 chunks were
   missing.

3. **The real network costs 8–15% effective loss that nobody configured.**
   Usable file size falls from 1 MB locally to 16 KB on AWS, against a
   documented 4 MB maximum.

4. **Every tier measures something other than its constraint.** The gateway
   scales on a count inflated by rejections; the backend never scales at 13.9%
   CPU; in-flight transfers — the actual limit — have no metric.

**Every experiment found the same shape of problem: what limits this service is
never what it measures.**

---

## 5. What I would do next

**Pace the retry burst.** A short sleep between `RETY` sends, or a cap on how
many are in flight, should move the ~164-chunk threshold substantially. That is
a one-line change and the single highest-value fix.

**Scale the backend on something it is actually limited by.** The NLB publishes
`ActiveFlowCount` and `NewFlowCount_UDP`; better still would be a custom metric
the backend emits for in-flight requests against its worker pool, wired in via
`customized_metric_specification`.

**Alert on error rate.** A 37.8% 503 rate was invisible to both autoscalers. An
error-rate signal has no infrastructure equivalent and would have caught this
immediately.

**Separate `recv-loss` from `send-loss`.** I varied only send loss. Dropping the
client's `RETY` requests is a different failure mode from dropping the server's
data chunks, and the two may have different thresholds.

---

## 6. Files

| File | What |
|---|---|
| `file-transfer-experiments.pdf` | **the presentation** |
| `sweep-loss.sh` | experiment 1, coarse loss sweep |
| `sweep-fine.sh` | experiment 1, 0–3% at 20 trials |
| `sweep-size.sh` | experiment 2, file size at fixed loss |
| `experiments/aws-size-sweep.sh` | experiment 3a, AWS size sweep |
| `experiments/locustfile.py` | experiment 3b, load test |
| `data/*.csv` | raw per-trial results from every run |
| `screenshots/` | ECS task counts, CloudWatch CPU, Locust summary |

### Reproducing

Local (experiments 1 and 2, no AWS):

```bash
go build -o bin/backend ./transfer-server
go build -o bin/gateway ./transfer-frontend
mkdir -p testfiles
python3 -c "import sys; sys.stdout.write('A'*1048576)" > testfiles/1mb.txt
./sweep-fine.sh 1mb.txt 20
```

AWS (experiment 3): deploy per `AUTO_SETUP.md`, upload the test files to the
bucket prefix, then run `experiments/aws-size-sweep.sh <gateway-dns> 20` and the
locustfile against the gateway.
