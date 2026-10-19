# CS6650 — Homework 5: Product API

A Product API implementing the Products section of `api.yaml`, deployed to AWS
ECS Fargate with Terraform, load tested with Locust, and instrumented with
Prometheus and Grafana.

## Repository layout

```
src/
  product-service.go     Product API handlers, validation, storage
  metrics.go             Prometheus instrumentation (RED signals)
  Dockerfile             multi-stage build -> ~15 MB image
  go.mod / go.sum
terraform/
  provider.tf            AWS + Docker providers, ECR auth
  variables.tf           region, service name, container port, task count
  main.tf                wires the modules, builds and pushes the image
  outputs.tf             cluster and service names
  modules/
    network/             default VPC lookup, security group
    ecr/                 image registry
    logging/             CloudWatch log group
    ecs/                 cluster, task definition, service
observability/
  docker-compose.yml     app + Prometheus + Grafana, local only
  prometheus.yml         scrape config
  grafana-datasource.yml datasource provisioning
locust/
  locustfile.py          ProductUser and ProductUserFast
screenshots/
```

---

## Deploying on a different machine

### Prerequisites

- AWS credentials configured for **us-west-2** (`aws configure`)
- Docker Desktop running — Terraform builds the image locally before pushing
- Terraform ≥ 1.0

### Deploy

```bash
cd terraform
terraform init
terraform apply
```

One command builds the image, pushes it to ECR, and creates the cluster, task
definition, and service. Takes a few minutes; most of it is the image build
under emulation.

### Find the public IP

The service replaces tasks freely and each replacement gets a new IP, so the
address cannot be a Terraform output. Query it at runtime:

```bash
TASK=$(aws ecs list-tasks --cluster CS6650L2-cluster \
  --service-name CS6650L2 --region us-west-2 \
  --query 'taskArns[0]' --output text)

ENI=$(aws ecs describe-tasks --cluster CS6650L2-cluster --tasks $TASK \
  --region us-west-2 \
  --query "tasks[0].attachments[0].details[?name=='networkInterfaceId'].value" \
  --output text)

aws ec2 describe-network-interfaces --network-interface-ids $ENI \
  --region us-west-2 \
  --query 'NetworkInterfaces[0].Association.PublicIp' --output text
```

### Tear down

```bash
terraform destroy
```

### Redeploying after a code change

Terraform tracks the image ID it built, not the contents of `src/`, so editing
source does not register as a change. Force it:

```bash
terraform apply -replace=docker_image.app -replace=docker_registry_image.app

aws ecs update-service --cluster CS6650L2-cluster --service CS6650L2 \
  --force-new-deployment --region us-west-2
```

The second command is needed because the task definition points at
`ecr_service:latest`, an unchanged string, so ECS sees no reason to restart.
Tagging images by git SHA instead would make both steps unnecessary — the task
definition would change, and ECS would roll out automatically.

---

## Running locally

```bash
cd src
go run .                       # listens on :8080
ENABLE_CHAOS=true go run .     # also enables the 500 path
```

Or the full observability stack:

```bash
cd observability
docker compose up --build
```

| Service | URL |
|---|---|
| Product API | http://localhost:8080 |
| Prometheus | http://localhost:9090 |
| Grafana | http://localhost:3000 |

---

## API endpoints

| Method | Path | Responses |
|---|---|---|
| GET | `/products/{productId}` | 200, 400, 404, 500 |
| POST | `/products/{productId}/details` | 204, 400, 404, 500 |
| GET | `/health` | 200 |
| GET | `/metrics` | 200 (Prometheus format) |

Three products are seeded at startup (IDs 1, 2, 3). `api.yaml` defines no
endpoint that *creates* a product — `POST .../details` returns 404 for an
unknown ID, so it updates rather than creates. Without seed data every endpoint
would return 404.

### Every response code

Replace `$HOST` with `localhost:8080` or the deployed IP.

**200 — product found**

```bash
curl -i http://$HOST/products/1
```
```
HTTP/1.1 200 OK
{"product_id":1,"sku":"ABC-123-XYZ","manufacturer":"Acme Corporation",
 "category_id":456,"weight":1250,"some_other_id":789}
```

**204 — details updated**

```bash
curl -i -X POST http://$HOST/products/1/details \
  -H "Content-Type: application/json" \
  -d '{"product_id":1,"sku":"NEW-001","manufacturer":"Acme","category_id":456,"weight":1500,"some_other_id":789}'
```
```
HTTP/1.1 204 No Content
```

No body, per the spec. `c.Status(http.StatusNoContent)`, not `c.JSON(...)`.

**400 — non-integer path parameter**

```bash
curl -i http://$HOST/products/abc
```
```
{"error":"INVALID_INPUT","message":"The provided input data is invalid",
 "details":"productId must be an integer, got \"abc\""}
```

**400 — path parameter below minimum**

```bash
curl -i http://$HOST/products/0
```
```
{"details":"productId must be >= 1", ...}
```

**400 — missing required field**

```bash
curl -i -X POST http://$HOST/products/1/details \
  -H "Content-Type: application/json" \
  -d '{"product_id":1,"sku":"ABC","manufacturer":"Acme","category_id":456}'
```
```
{"details":"weight is required", ...}
```

**400 — field below minimum**

```bash
curl -i -X POST http://$HOST/products/1/details \
  -H "Content-Type: application/json" \
  -d '{"product_id":1,"sku":"ABC","manufacturer":"Acme","category_id":456,"weight":-1,"some_other_id":789}'
```
```
{"details":"weight must be >= 0", ...}
```

Note `weight` allows 0 while every other integer field requires ≥ 1, so
`"weight":0` returns 204 and `"weight":-1` returns 400.

**400 — body does not match path**

```bash
curl -i -X POST http://$HOST/products/1/details \
  -H "Content-Type: application/json" \
  -d '{"product_id":99,"sku":"ABC","manufacturer":"Acme","category_id":456,"weight":100,"some_other_id":789}'
```
```
{"details":"product_id in body must match productId in path", ...}
```

The spec does not say whether these must match. Requiring it avoids an
ambiguous request.

**404 — GET unknown product**

```bash
curl -i http://$HOST/products/999
```
```
{"error":"PRODUCT_NOT_FOUND","message":"Product not found",
 "details":"no product with id 999"}
```

**404 — POST unknown product**

```bash
curl -i -X POST http://$HOST/products/500/details \
  -H "Content-Type: application/json" \
  -d '{"product_id":500,"sku":"ABC","manufacturer":"Acme","category_id":456,"weight":100,"some_other_id":789}'
```

**500 — simulated internal error**

A correct server does not fail on demand, so the 500 path is behind an
environment variable. With `ENABLE_CHAOS=true`, product ID `999999` forces it:

```bash
ENABLE_CHAOS=true go run .
curl -i http://localhost:8080/products/999999
```
```
HTTP/1.1 500 Internal Server Error
{"error":"INTERNAL_ERROR","message":"An unexpected error occurred",
 "details":"simulated failure (chaos mode)"}
```

**Not enabled on ECS** — the deployed task returns 404 for that ID, as it
should.

---

## Implementation notes

**Storage: `map[int32]Product` behind an `sync.RWMutex`.** O(1) lookup, and
read-heavy access (GET, POST ratio of roughly 9:1 in the load test) means
readers share the lock while only writers are exclusive. Without the mutex,
concurrent requests would race on the map — Go's runtime detects this and
terminates the process with `fatal error: concurrent map writes`.

**Struct fields are pointers** (`*int32`, `*string`). With plain values, a body
omitting `weight` and a body containing `"weight": 0` both arrive as `0`, and
the two cannot be distinguished. Since `weight` legitimately allows 0, this
would make the missing-field case unreportable. `nil` means absent; a pointer
to 0 means present and zero.

**Validation is hand-written** rather than using Gin's `binding` tags. The
tags are shorter but produce generic messages, and the `Error` schema has a
`details` field clearly intended for specifics.

**`ShouldBindJSON`, not `BindJSON`.** `BindJSON` writes its own 400 response on
failure, which would not match the `Error` schema. `ShouldBindJSON` reports the
error and leaves the response to the handler.

---

## Part IV — Load testing

Locust against the deployed ECS task (us-west-2, 0.25 vCPU, 0.5 GB).

Task weights model a product catalogue: **85% GET, 5% GET that 404s, 10%
POST**. Reads dominate because browsing is far more common than updating. The
404s are deliberate — real traffic contains bad requests, and a flat-zero error
panel demonstrates nothing.

### Scaling ladder (HttpUser, no think time)

| Users | RPS | vs linear | Median | p95 | p99 | Max |
|---|---|---|---|---|---|---|
| 50 | 490 | — | 98 | 110 | 130 | 400 |
| 100 | 990 | 100% | 98 | 110 | 130 | 421 |
| 200 | 1894 | 96% | 99 | 120 | 150 | 714 |
| 400 | 2659 | **67%** | 130 | 190 | 210 | 567 |
| 800 | 3092 | **39%** | 190 | 340 | 430 | 1217 |

**The knee is between 200 and 400 users.** Up to 200, throughput scales almost
perfectly and latency is flat — the median of 98 ms is one round trip to
Oregon, confirmed by `curl -w` showing `time_connect: 0.096, total: 0.188`, so
`total ≈ 2 × RTT` with server processing below the measurement noise.

Past the knee, additional load becomes latency rather than throughput: doubling
from 400 to 800 users gained 16% RPS and doubled the median.

**CloudWatch confirms the cause.** Service CPU reached ~99% during the 800-user
run while memory stayed at 7%. The task is CPU-bound on its 0.25 vCPU, not
memory-bound.

### Operation mix and data structure

GET and POST showed **identical latency at every load level** — 190/340/430 for
both at 800 users. This differs from an earlier assignment where POST degraded
twice as fast as GET under the same lock, and the reason is response size: that
service serialised an entire collection into ~1 MB per GET, so the read lock was
held long enough to contend. Here a GET is one map lookup returning 116 bytes
and a POST is one map insert. Neither holds the lock long enough for contention
to appear.

So for *this* workload the data structure is not the constraint. A map is still
the right choice — O(1) rather than O(n) for the dominant operation — but the
measurement says CPU is the limit, not lock contention. The lock would become
visible with larger values, a list-all endpoint, or a far higher write ratio.

### HttpUser vs FastHttpUser

Identical conditions: 400 users, ramp 100, same weights, same target.

| | HttpUser | FastHttpUser |
|---|---|---|
| RPS | 2659 | **3102** (+17%) |
| Median | 130 ms | **110 ms** |
| p95 | 190 ms | 190 ms |
| p99 | 210 ms | 210 ms |
| **Locust CPU** | **68%** | **31%** |

**Half the client CPU for 17% more throughput.**

`HttpUser` uses python-requests, which is pure Python and constructs a
substantial object graph per request. `FastHttpUser` uses geventhttpclient,
wrapping a C HTTP parser.

Running the same comparison in a previous assignment showed **no difference at
all**. The variable is response size: that service returned ~800 KB per
request, so the client was bound by buffering and copying bytes and a faster
parser was irrelevant. Here responses are **116 bytes**, so per-request
overhead is nearly all of the client's work, and halving it shows immediately.

The 17% figure understates the gain. At 68% CPU, `HttpUser` was approaching its
own ceiling — it reached 90% at 800 users. `FastHttpUser` at 31% has
substantial headroom, so distributed workers would widen the gap further.

This also resolves an ambiguity in the ladder above: with `FastHttpUser` at 31%
CPU and the server at 99%, the 400-user knee is clearly the server's limit
rather than the client's.

---

## Part V — Observability

### Metrics

Two Prometheus metrics produce all three RED signals:

```go
http_requests_total{method, route, status}        // counter
http_request_duration_seconds{method, route, status}  // histogram
```

- **Rate** — `sum(rate(http_requests_total[1m])) by (route)`
- **Errors** — `sum(rate(http_requests_total{status=~"4..|5.."}[1m])) / sum(rate(http_requests_total[1m])) * 100`
- **Duration** — `histogram_quantile(0.95, sum(rate(http_request_duration_seconds_bucket[1m])) by (le))`

**No separate error counter is needed.** Status is a label on the request
counter, so the error rate is a query over data already collected.

**The route label is `c.FullPath()`, the route template**, not the literal URL.
`/products/:productId` is one time series; using the literal path would create
one per product ID — unbounded cardinality, which is the standard way to
exhaust a Prometheus server's memory.

**Histogram buckets are custom**, starting at 0.1 ms. Prometheus's defaults
start at 5 ms, and since a map lookup takes microseconds every request would
land in the first bucket and every percentile would read as "≤ 5 ms".

### Dashboard

`screenshots/grafana-idle-vs-loaded.png` shows all three panels across a flat
idle period, a 200-user Locust run, and the return to idle.

Observed under load: ~2,350 req/s, error rate **exactly 5%** (matching the
deliberate 404 weight of 1-in-20), p50 ~5 ms and p95 ~15 ms.

Note the p50 of 5 ms against 98 ms on ECS: the local stack has no network
latency to Oregon. **Local tests measure the server; remote tests measure
server plus network**, and the difference between them is how the two are
separated.

### Logs

One structured JSON line per request, same signals:

```json
{"client_ip":"192.168.65.1","duration_ms":0.003,"method":"GET","path":"/products/:productId","status":200,"ts":"2026-10-19T03:31:11.171975139Z"}
{"client_ip":"192.168.65.1","duration_ms":0.018,"method":"POST","path":"/products/:productId/details","status":204,"ts":"2026-10-19T03:31:11.17243568Z"}
{"client_ip":"172.18.0.3","duration_ms":18.209,"method":"GET","path":"/metrics","status":200,"ts":"2026-10-19T03:31:13.681367167Z"}
```

Two observations. A GET takes **3 microseconds** in the handler — so the 5 ms
p50 is almost entirely Go's HTTP stack and the Docker network, not application
code. And `/metrics` takes 2–18 ms, far longer than the endpoints it measures,
because every counter and bucket is serialised on each scrape: **observability
has a cost that grows with cardinality.**

Logs go to stdout, which the ECS task definition routes to CloudWatch. With no
shell on a Fargate task, that is the only way to read them.

### Dashboard or logs?

**The dashboard answers "is something wrong, and when did it start?"** It shows
aggregate behaviour over time, so a rising error rate or a p95 that climbed at
14:32 is visible at a glance — but it cannot say *which* requests failed or
why.

**The logs answer "what exactly happened to this request?"** Every line carries
the endpoint, status, duration, and client, so you can find the specific slow
or failing requests and look for a pattern. They are also still there tomorrow
when nobody had Grafana open at the time.

In practice: the dashboard to detect and localise in time, the logs to
diagnose.

---

## Part V design questions

### How would you design a scalable backend for the full `api.yaml`?

The full spec covers four domains — products, shopping carts, warehouse
inventory, and payments. They have genuinely different requirements, which is
the argument for separating them rather than one large service.

**Split by domain, one service each.** They scale differently: the product
catalogue is overwhelmingly read-heavy and highly cacheable, while payments are
write-heavy, low-volume, and must not be cached at all. Deploying them together
means scaling the whole thing for the busiest component.

**Make every service stateless, with state in a shared datastore.** The current
in-memory map means two instances of this service would diverge the moment one
received a write — the second would never learn about it, and a load balancer
routing between them would return results that changed unpredictably. Products
suit a read-replica setup behind a cache; carts suit a key-value store keyed by
cart ID; payments need a transactional database.

**Inventory is the hard part.** `POST /warehouse/reserve` must not oversell,
which requires either a transaction or a compare-and-set on the stock count.
That is a serialisation point, and it is the thing that will limit write
throughput regardless of how many service instances exist — the same Amdahl's
Law constraint as the write lock in this service, at system scale.

**Checkout spans services**, so it cannot be one database transaction. The
standard answer is a saga: reserve inventory, charge the card, confirm the
order, with a compensating action for each step if a later one fails. Each step
must be **idempotent**, because a client that does not receive a response cannot
tell whether its request succeeded, and the natural response is to retry.

**Cache aggressively where the data allows.** Product reads are the highest
volume and the most cacheable; a CDN or Redis layer would absorb most of that
traffic before it reached a service at all.

### What does "Terraform is declarative" mean?

A **declarative** language describes the desired end state. An **imperative**
one describes the steps to reach it.

`main.tf` says "a cluster, a task definition, and a service with one task
should exist." It does not say "create a cluster, then create a task
definition, then create a service." Terraform compares that description against
reality and computes the difference.

Three consequences, all observed in this assignment:

**Idempotence.** Running `apply` twice does not create two clusters. The second
run finds the description already satisfied and reports "No changes."

**Ordering is derived, not written.** `module.ecs` references
`module.network.subnet_ids`, so Terraform knows the network must exist first —
and reverses that order on destroy, because a security group cannot be deleted
while an instance uses it. No ordering appears anywhere in the configuration.

**Changes are computed, not scripted.** Changing `ecs_count` from 1 to 3 does
not require writing "add two more tasks". Terraform works out that two are
missing and creates exactly those.

The practical benefit is that the file is a complete, reviewable record of what
exists. An imperative deploy script tells you what someone intended to do once;
a declarative configuration tells you what is true now, and `terraform plan`
shows the difference before anything changes.

The limit is visible in this repo: Terraform tracks the Docker image ID it
built, not the contents of `src/`. Editing source does not register as a
change, which is why redeploying needs `-replace`. Declarative works well over
cloud resources with stable identities, less well over a build whose output
changes without its inputs being tracked.

---

## Screenshots

| File | What |
|---|---|
| `response-codes-*.png` | every response code, curl |
| `locust-50/100/200/400/800.png` | the scaling ladder |
| `locust-fasthttpuser-400.png` | FastHttpUser comparison |
| `locust-cpu-httpuser.png`, `locust-cpu-fasthttpuser.png` | client CPU, 68% vs 31% |
| `cloudwatch-cpu.png` | service CPU at ~99% under load |
| `grafana-idle-vs-loaded.png` | RED dashboard across the run |
| `ecs-service-running.png` | deployed service |