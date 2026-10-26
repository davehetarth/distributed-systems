# CS6650 — Homework 6

A product search service deployed to ECS Fargate, load tested to its breaking
point, then scaled horizontally behind an Application Load Balancer with auto
scaling.

**The question:** when a service slows down, do you need better code or more
servers?

**The answer, with evidence:** more servers. The workload is fixed-cost by
design, CPU saturates while memory stays flat, and four instances behind a load
balancer handled 2.3× the throughput at 55% of the latency.

---

## Repository layout

```
infra/
  src/
    product-service.go     HW5 endpoints (GET by id, POST details) + routing
    search.go              product generation and GET /products/search
    metrics.go             Prometheus instrumentation (RED signals)
    Dockerfile             multi-stage build
  terraform/               ECR, ECS, networking, logging modules
  observability/           docker-compose: app + Prometheus + Grafana
locust/
  locustfile.py            SearchUser (FastHttpUser) and MixedUser
screenshots/               evidence, see the index below
```

---

## The service

100,000 products generated at startup into a `sync.Map`, plus parallel slices
holding pre-lowercased names. `GET /products/search?q=` examines **exactly 100
products** — matched or not — testing the product name and its category name
for a case-insensitive substring match, and returns at most 20 results.

Three design decisions worth stating:

**Fixed iteration count.** A "find 100 matches" loop would scan all 100,000
products for a query matching nothing, making the cost depend on the query. A
fixed count simulates work that cannot be optimised away — running a model,
processing a frame — so **the only remaining variable is requests per second**,
which is a CPU question.

**`sync.Map` rather than `RWMutex` + map.** Products are written once at
startup and read forever, which is `sync.Map`'s documented sweet spot: its read
path is an atomic load with no lock at all. Measured 3× faster than `RWMutex`
on a comparable workload in HW3. Names live in plain slices instead — a slice
never written after startup is safe for concurrent reads and costs nothing.

**Category names in a 5-element lookup table.** A `Product` carries only
`category_id`, so searching category *names* needs a mapping. Storing the name
per product would duplicate five strings 20,000 times each, for the same reason
a database keeps a categories table rather than a name column. IDs are assigned
with modulo so the first 100 products always contain an even mix — every
request does identical work.

### Running it

```bash
cd infra/src
go run .                                  # :8080
curl "localhost:8080/products/search?q=electro"
```

```bash
cd infra/observability
docker compose up --build                 # app + Prometheus + Grafana
```

| Service | URL |
|---|---|
| app | localhost:8080 |
| Prometheus | localhost:9090 |
| Grafana | localhost:3000 |

### Deploying

```bash
cd infra/src
ECR_URL=$(aws ecr describe-repositories --repository-names ecr_service_hw6 \
  --region us-west-2 --query 'repositories[0].repositoryUri' --output text)
aws ecr get-login-password --region us-west-2 \
  | docker login --username AWS --password-stdin $(echo $ECR_URL | cut -d'/' -f1)
docker buildx build --platform linux/amd64 --push -t ${ECR_URL}:latest .

cd ../terraform
terraform apply
```

**Fargate configuration:** us-west-2, 256 CPU units (0.25 vCPU), 512 MB.

### Verification before load testing

```
$ curl ".../products/search?q=electro"
found: 20   search_time: 71.242µs

$ curl -w "connect:%{time_connect} total:%{time_total}"
connect: 0.085   total: 0.174
```

Query cost is independent of result count — `q=zzzz` (0 matches) took 55 µs,
`q=product` (20 matches, capped) took 68 µs. **`total ≈ 2 × connect`**, so the
174 ms wall clock is two Boston→Oregon round trips and the server contributes
71 µs. The assignment's "<20 ms with 1 user" gate is satisfied by `search_time`;
no server change touches the other 174 ms.

---

## Part II — Finding the bottleneck

### The assignment's tests did not break the service

| Users | RPS | Median | p95 | p99 | **CPU** | **Memory** |
|---|---|---|---|---|---|---|
| idle | — | — | — | — | 11% | 7.8% |
| **5** | 58 | 85 ms | 93 | 100 | **11%** | **7.8%** |
| **20** | 218 | 90 ms | 100 | 120 | **31%** | **14.8%** |

Expected was ~60% CPU at 5 users and ~100% at 20. Observed: **no measurable
change at 5 users, 31% at 20.**

The cause is round-trip latency, and the arithmetic is exact. At ~85 ms per
request each user is a serial loop — send, wait, send — capped at
`1000/85 ≈ 12 req/s`. Five users can generate at most ~58 req/s, which is
precisely what was measured. At 71 µs of work per request that is **0.4% of one
core**, below the noise floor.

> **The ~60% expectation assumes the load generator sits near the service. From
> 4,000 km away, concurrency is capped by latency rather than compute.**

Rather than relocate the service or inflate the per-request cost, load was
increased until it genuinely saturated — keeping the service exactly as
specified and making the latency ceiling itself a finding.

### The ladder to saturation

| Users | RPS | vs linear | Median | p95 | p99 | Max | **CPU** | **Memory** |
|---|---|---|---|---|---|---|---|---|
| 5 | 58 | — | 85 | 93 | 100 | 131 | 11% | 7.8% |
| 20 | 218 | 94% | 90 | 100 | 120 | 428 | 31% | 14.8% |
| 100 | 966 | 89% | 97 | 130 | 210 | 481 | **81%** | 16.2% |
| **200** | **1616** | 84% | 100 | 210 | 310 | 588 | **99.8%** | 18.0% |
| 400 | 1878 | **49%** | **180** | **510** | **710** | 1012 | **99.8%** | 18.4% |

**Saturation at ~1,600 req/s, reached at 200 users.** CPU tracks request rate
almost perfectly linearly to that point — about **0.073% CPU per req/s** — then
pins. Doubling from 200 to 400 users bought 16% more throughput and 80% more
median latency.

**Degradation appeared in the tail first.** At 100 users the median had barely
moved (97 ms) but p99 had already risen from 120 to 210 ms. Only past
saturation did the median itself move.

**Memory is the control variable.** It rose once when request handling began,
then stayed within 2 points across a 32× increase in load.

> **CPU scales with load; memory does not. The bottleneck is CPU.**

### Was it really the server?

At 400 users the load generator was at **27% of one core** while the service was
at **99.8%**. The client had nearly 4× headroom and throughput still flattened,
so the attribution is unambiguous.

### Optimise or scale?

**Scale.** The per-request work is fixed at 100 checks by design, so there is no
algorithm to improve. The structured request log shows the handler taking **3 µs**
for a GET by ID and ~70 µs for a search, against a 5 ms p50 locally — the
application code is under 2% of the time spent.

The evidence is the pair of curves: **CPU rises linearly and saturates; memory
stays flat.** A leak, a lock contention problem, or an inefficient algorithm
would each produce a different signature.

### Would doubling CPU to 512 units fix it?

For this load, yes — roughly doubling capacity to ~3,200 req/s moves the knee to
~400 users. But vertical scaling is a one-time fix with a ceiling (Fargate maxes
at 16 vCPU) and does nothing for availability: a bigger single task is still a
single point of failure.

### App dashboard versus CloudWatch

Both views cover the same workload — CloudWatch against the deployed task, the
Grafana stack against a local copy of the same image, since Prometheus has no
route into a Fargate task without service discovery.

**Where they agree:** both show load arriving, rising and departing together.

**Where CPU alone misses something.** At **100 users CPU read 81%** — under most
alerting thresholds — while **p99 had already doubled** from 100 to 210 ms. Users
at the tail saw twice the latency while the infrastructure metric looked merely
busy.

> **The duration signal moved before CPU looked like a problem.**

**Where CPU is blind entirely.** A 400 response costs almost no CPU. A bad
deployment returning errors on every request would show as *lower* CPU, not
higher. The error-rate signal has no infrastructure equivalent.

**Where the app dashboard falls short.** It cannot say *why* latency rose. Only
the infrastructure view distinguishes "CPU exhausted" from "waiting on a slow
dependency".

---

## Part III — Horizontal scaling

### The components

**Application Load Balancer** — one stable DNS name in front of a changing set
of tasks. An ECS service replaces tasks freely and each replacement gets a new
IP, so there is no address to hand a client. Listens on 80, forwards to 8080.

**Target group** — the backend pool and the health contract. Target type **IP**
is required for Fargate, since each task has its own ENI and there is no EC2
instance to register. Health checks hit `/health` every 30 s, two consecutive
successes required. ECS registers targets itself; manual registration would go
stale the moment a task was replaced.

**Auto scaling** — target tracking on average CPU across the service, min 2,
max 4, 300 s cooldowns.

Security is split: the ALB accepts port 80 from the internet, and the tasks
accept 8080 **from the ALB's security group** rather than an IP range — the
ALB's own addresses change, so a group reference is the only stable rule.

### The same load that broke Part II

| Setup | Users | RPS | Median | Avg | Max | CPU | Failures |
|---|---|---|---|---|---|---|---|
| 1 task, direct | 400 | 1878 | 180 ms | — | 1012 ms | **99.8%** | 0 |
| 2 tasks, ALB | 200 | 1823 | 100 ms | 109 ms | 1465 ms | ~50% | 0 |
| 2 tasks, ALB | 500 | 3286 | 110 ms | 153 ms | 1394 ms | **60%** | 0 |
| **4 tasks, ALB** | **500** | **4365** | **100 ms** | **112 ms** | **547 ms** | **49%** | **0** |

**The load that pinned one task at 99.8% did not trigger scaling at all.** Two
instances absorbed 200 users at roughly half the single-instance CPU — the load
balancer alone solved the Part II bottleneck.

**A less obvious result:** at 500 users across two tasks the service handled
1,643 req/s *per task* at 60% CPU, where 1,616 req/s on a single task with
direct connections had pinned it at 99.8%. The ALB maintains pooled connections
to the backends, so each task does less per-connection work. **The load balancer
made each task more efficient, not merely shared the load.**

### Observing a scale-out event

Since 500 users produced a stable 60% — below the 70% target — the target was
lowered to 50%, which the exploration section invites. Deliberate: the
alternative was pushing to ~800 users and risking the load generator becoming
the constraint again.

**CloudWatch, service-average CPU:**

```
19:41    0.09%     idle
19:42   80.39%     load starts, 2 tasks
19:43   90.87%
19:44   91.20%     scaling in progress
19:45   92.26%
19:46   49.03%     4 tasks sharing the load
19:47    1.18%     run ended
```

**Task count, sampled every 15 s:**

```
2  2  0      × 32 readings (~8 min steady state)
2  3  1      first scale-out: desired 3, one provisioning
3  3  0      third task healthy
3  4  0      second scale-out: desired 4
3  4  1      fourth provisioning
4  4  0      all four healthy
```

**When do instances get added?** Roughly 2–3 minutes after load begins — the sum
of CloudWatch's 1-minute publication delay, the alarm requiring consecutive
breaching periods, task provisioning, and two 30-second health checks.

**It scaled in two steps, not one.** Target tracking computes required capacity
proportionally — at 90% against a 50% target it needs about
`2 × (90/50) = 3.6` tasks — then re-evaluates and closes the gap. A step-scaling
policy would have added a fixed number per alarm regardless of the distance from
target.

**CPU per instance: 90% on two tasks became 49% on four** — almost exactly
halved, settling just under the 50% target.

**Response times:** median 110 → 100 ms, and **maximum 1,394 → 547 ms**. The
worst case improved nearly 3×, which matters more than the median for user
experience.

**Availability: zero failures across 465,000+ requests.** New tasks are added
without disturbing existing ones.

### CPU or a request metric as the scaling trigger?

**A duration trigger would have fired earlier.** The Part II ladder is the
evidence: at 81% CPU, p99 had already doubled. Latency is the leading indicator
because queueing begins before CPU is fully consumed.

**But CPU is still the right trigger here**, for three reasons. The work is
genuinely CPU-bound and fixed-cost, so **CPU is the direct cause rather than a
symptom**. A duration trigger would also fire on causes that adding instances
cannot fix — a slow downstream dependency, or a network problem — where more
instances make things worse by adding connections. And CPU is stable and
low-cardinality, where p99 is noisy on small samples and depends on which
percentile and window you pick.

**The pragmatic answer is both:** CPU as the scaling trigger, a duration alert at
a lower threshold as the early warning that a human should look. During the
scale-out event the two dashboards showed exactly this division — CPU said *what
to do*, duration said *how much it was hurting* while scaling happened.

### Resilience: one instance stopped

| | Before | During/after |
|---|---|---|
| RPS | ~2,800 | **2,763** |
| Median | 100 ms | **100 ms** |
| Max | — | 436 ms |
| **Failures** | 0 | **0 of 301,134** |

```
4  4  0      steady
3  4  0      task stopped; running drops, DESIRED STAYS 4
3  4  1      replacement provisioning
4  4  0      healthy again   (~45–60 s)
```

**`desiredCount` never changed.** ECS's service controller exists to make reality
match the declaration, so a running count below desired triggers a replacement
automatically — no alarm, no scaling policy.

The ALB marked the stopped target **draining**, letting in-flight requests finish
while routing new ones elsewhere. That is why failures are zero rather than a
short burst.

**Contrast with Part II**, where the single task *was* the service: stopping it
would have meant total outage. **Horizontal scaling converts an outage into a
capacity dip.**

### Exploration: stress testing

**Three of four instances stopped simultaneously**, same 300-user load:

| | Single failure | **Triple failure** |
|---|---|---|
| RPS | 2,763 | 2,741 |
| Median | 100 ms | **100 ms** |
| Min | 77 ms | 47 ms |
| Max | 436 ms | **673 ms** |
| Failures | 0 / 301,134 | **1 / 469,517** |
| Recovery | ~45–60 s | **~30 s** |

```
4  4  0      steady
1  4  3      three stopped — ONE task serving everything
1  4  3
4  4  0      all three replaced
```

For ~30 seconds a single task carried ~2,800 req/s — **1.7× the rate that
saturated a single task in Part II** — and the median did not move. The degraded
window was short relative to the five-minute run, and the ALB's connection
pooling genuinely lowers per-request backend cost.

**Recovery was faster than the single-failure case** because ECS provisions
replacements in parallel rather than one at a time.

**The one failed request is not rounded away.** At 0.0002% it is operationally
irrelevant, but it is the first evidence of a boundary: the single failure was
entirely absorbed, the triple failure not quite. There exists a level of
simultaneous failure at which degradation becomes outage, and this is its
leading edge.

**Scaling-target experiment.** At a 70% target, 500 users produced a stable 60%
and never scaled. At 50%, the identical load scaled 2→4 within ~3 minutes.
**The target value determines not just how much headroom you keep, but whether a
given load is a scaling event at all.**

---

## Trade-offs

### Vertical versus horizontal

| | Vertical (bigger task) | Horizontal (more tasks) |
|---|---|---|
| Change required | one number | load balancer, health checks, policy |
| Ceiling | 16 vCPU on Fargate | effectively none |
| Failure tolerance | **none — single point** | survives instance loss |
| Granularity | fixed steps (0.25, 0.5, 1 vCPU…) | one task at a time |
| Cost when idle | pay for the large task always | scale in to minimum |
| Requires | nothing of the application | **stateless instances** |

**The requirement that matters is statelessness.** Four tasks each hold their own
copy of 100,000 generated products. Because generation is deterministic and the
workload is read-only, every task returns identical results. **A write endpoint
would diverge immediately** — a `POST /products/{id}/details` to one task would
be invisible to the other three, the same divergence demonstrated with two EC2
instances in HW2. Horizontal scaling of a stateful service requires moving the
state out first.

### Predicted behaviour under other load patterns

**Gradual ramp** — scaling tracks smoothly, one task at a time as CPU crosses the
target, latency barely degrading. The best case for target tracking.

**Sudden spike** — the ~2–3 minute scale-out lag is unavoidable, so the first
minutes are served at existing capacity regardless. This is the argument for a
minimum capacity above expected baseline: **the measured lag cannot be configured
away, only pre-provisioned around.**

**Sustained load past max** — with max 4 and demand beyond ~6,500 req/s, the
service saturates exactly as in Part II, just at a higher ceiling. Horizontal
scaling moves the knee; it does not remove it.

**Spiky, intermittent load** — the 300 s cooldowns lag in both directions,
potentially scaling in just before the next spike. The usual fix is asymmetry:
scale out eagerly, scale in reluctantly.

### What each view told us that the other did not

**CloudWatch said:** CPU is the exhausted resource, memory is not; 0.25 vCPU
saturates at ~1,600 req/s; four tasks settle at 49% against a 50% target.

**The app dashboard said:** the tail was degrading at 81% CPU, before
infrastructure metrics looked alarming; the error rate stayed at zero through
every failure test, which is how we know degradation never became outage; and
request duration is what users actually experienced, which CPU percentage never
directly reports.

> **CPU explains the cause; rate, errors and duration measure the consequence.**

---

## Screenshots

| File | What it shows |
|---|---|
| `screenshots/part2-locust-5users.png` | baseline, 58 RPS |
| `screenshots/part2-locust-20users.png` | 218 RPS, still 31% CPU |
| `screenshots/part2-locust-100users.png` | 966 RPS, p99 doubling at 81% CPU |
| `screenshots/part2-locust-200users.png` | 1,616 RPS, saturation |
| `screenshots/part2-locust-400users.png` | 1,878 RPS, plateau |
| `screenshots/part2-cloudwatch-cpu.png` | CPU pinned at 99.8%, memory flat |
| `screenshots/part2-grafana-red.png` | rate / errors / duration, idle vs loaded |
| `screenshots/part2-logs.png` | structured JSON request log excerpt |
| `screenshots/part3-tg-healthy.png` | four healthy targets across four AZs |
| `screenshots/part3-tg-draining.png` | one target draining during the resilience test |
| `screenshots/part3-alb-monitoring.png` | ALB target response time and request count |
| `screenshots/part3-cloudwatch-scaling.png` | CPU 90% → 49% across the scale-out |
| `screenshots/part3-locust-4tasks.png` | 4,365 RPS at a 100 ms median |

---

## Notes on method

**The ALB, target group and auto scaling policy were created through the AWS
console rather than Terraform.** An ECS service's load-balancer configuration is
set at creation time and cannot be added to an existing service, so adopting it
into Terraform would have meant extending the ECS module with a target-group ARN
variable and recreating the service. Given console-oriented instructions and the
need to watch the target group and task count live during the scaling test, the
console was faster. **The trade-off is that Terraform's state no longer matches
reality for the service resource**, and the ALB, target group and its security
group were deleted manually at teardown.

**The Terraform Docker provider failed** with `failed to read dockerfile:
unexpected EOF` on a Dockerfile the Docker CLI built without complaint. Rather
than spend lab credits debugging the provider, the two `docker_*` resources were
commented out and the image built and pushed manually. This had an unexpected
benefit: code changes no longer required `terraform apply -replace`, since
Terraform no longer tracked the image.

**Grafana and CloudWatch cover the same workload but not the same run.**
Prometheus has no route into a Fargate task without service discovery, so the
app-level dashboard was captured against a local copy of the same image while
CloudWatch covers the deployed service. Local RPS is far higher (~6,000 versus
1,616) because there is no 85 ms round trip and the development machine is much
faster than 0.25 vCPU — the Grafana screenshots show the *shape* of how rate,
errors and duration move together, while CloudWatch shows *capacity* on the real
deployment.
