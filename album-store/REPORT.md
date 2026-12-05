---
title: "CS 6650 Final Mastery — Album Store"
subtitle: "ChaosArena v1-album-store · 181 / 190"
date: "Hetarth Dave"
---

# Result

| | Score |
|---|---|
| Correctness (S1–S10) | **110 / 110** |
| Load (S11–S15) | **71 / 80** |
| **Total** | **181 / 190** |

| Scenario | Points | p95 |
|---|---|---|
| S11 Concurrent album creates | **15 / 15** | 49 ms |
| S12 Concurrent photo uploads | 10 / 15 | 2,929 ms |
| S13 Mixed read/write metadata | **15 / 15** | 16 ms |
| S14 Mixed metadata + uploads | **15 / 15** | 40 ms |
| S15 Large payload upload | 16 / 20 | 4,792 ms |

**Go 1.25 · ECS Fargate · RDS MySQL 8.0 · S3 · ALB · Terraform**

\

## 1. How many submissions, and the most common failure?

**Three.** The first scored 124, the second 146, the third 181.

**There was one real failure, and it appeared twice in the same run:** S10
failed outright and S12 reported a **43% error rate**. Both were the same bug —
`LAST_INSERT_ID()` is session-scoped, and Go's `sql.DB` is a connection pool,
so my `UPDATE` and the `SELECT LAST_INSERT_ID()` that read it back were landing
on different connections. **It passed every sequential test** (the pool hands
back the same idle connection) **and broke under concurrency.** Pinning both
statements to one connection with `db.Conn()` fixed S10 and took S12's error
rate to zero.

## 2. Where are the photo files stored, and why?

**S3, with a bucket policy granting public read under the `albums/` prefix.**

The contract requires the `url` on a completed photo to return 200 to an
external fetcher, and to **stop** returning 200 after a DELETE. That ruled out
two alternatives: **presigned URLs expire**, so a long run could start failing
fetches partway through; and **CloudFront caches**, so a cached object keeps
returning 200 after the S3 delete and S7–S9 would fail.

Local disk was never viable — the service runs multiple tasks behind an ALB, so
a file written by one task is invisible to the others. **That is the same
divergence I measured in an earlier assignment, where two in-memory tasks
returned different customers' data for the same ID.**

The bucket is created with the CLI rather than Terraform: the Learner Lab's
service control policy denies `s3:GetBucketObjectLockConfiguration`, which the
AWS provider calls on every refresh, so Terraform could create the bucket but
then failed to read it back.

## 3. Deployment setup

```
            Internet
               │
              ALB  (public subnets, 2 AZs)
               │
        ┌──────┴──────┐
     ECS task      ECS task          Fargate, 1024 CPU / 4096 MB
        │              │             private subnets, 2–3 tasks
   ┌────┴──────────────┴────┐
 RDS MySQL 8.0          S3 bucket
 db.t3.micro            public read on albums/*
 private subnets
```

**One VPC**, public subnets for the ALB and private subnets for everything
else. The tasks reach ECR and S3 through a NAT gateway; **RDS has no public
endpoint and accepts port 3306 only from the tasks' security group.**

Autoscaling on CPU, target 60%, 2–3 tasks, with a 60-second scale-out cooldown
— a ChaosArena scenario is short enough that the default 300 seconds would
deliver capacity after the test had finished.

Everything is Terraform except the S3 bucket, for the reason above.

## 4. Reverse proxy or load balancer?

**An Application Load Balancer**, and it does three things.

It is the **single public base URL** the contract requires, with a stable DNS
name — task IPs change on every deployment.

It **distributes requests across tasks**, which is what makes horizontal
scaling useful rather than just redundant.

It **removes unhealthy targets**, and that interacted with the contract's hint
that a health probe runs between every pair of scenarios. See question 15.

## 5. How does the worker learn there is a new photo?

**An in-process buffered channel, consumed by 32 worker goroutines per task.**
No queue, no polling.

**SQS was the obvious choice and I rejected it on the numbers.** The contract
allows photos up to 200 MB; **SQS messages cap at 256 KB**, so the file would
have to reach S3 *before* the message could be sent — putting the upload on the
accept path, which S15 scores separately and would punish.

So the POST handler streams the multipart body to local disk, inserts the
metadata row, and pushes a struct holding the **file path, not the bytes**,
onto the channel. **If the channel is full the handler uploads on a detached
goroutine rather than dropping the photo** — a 202 is a promise that the photo
will eventually complete, and ChaosArena polls for 30 seconds before calling it
a violation.

## 6. Why must `seq` be assigned in the POST handler, and how is it correct under concurrency?

**Because the POST handler is the only place with a defined arrival order.** If
the worker assigned it, two workers draining photos from the same album could
allocate the same number, or allocate them out of upload order — and nothing
downstream could repair it.

**The obvious implementation is a race:**

```sql
SELECT MAX(seq) FROM photos WHERE album_id = ?   -- both read 3
INSERT ... seq = 4                                -- both write 4
```

**Two concurrent uploads read the same value and allocate the same seq.** So
the counter is a column on the album row, incremented atomically:

```sql
UPDATE albums SET seq_counter = LAST_INSERT_ID(seq_counter + 1) WHERE album_id = ?;
SELECT LAST_INSERT_ID();
```

`LAST_INSERT_ID(expr)` **sets and returns in one statement**, so there is no
window between reading and writing. One round trip, no `SELECT ... FOR UPDATE`,
and no lock ordering to get wrong — the row lock is released at statement end
rather than held across a transaction.

**The subtlety that broke my first submission:** `LAST_INSERT_ID()` is
per-connection, and `sql.DB` is a pool, so those two statements were landing on
different connections. `db.Conn()` now pins one for the call.

**And a `UNIQUE KEY (album_id, seq)` backs it up** — if the counter logic were
ever wrong, the database refuses the duplicate rather than silently storing two
photos with the same sequence number.

**Verified** with 30 simultaneous uploads to one album: 30 responses, 30 unique
sequence numbers, exactly 1 through 30, zero errors.

## 7. What if the worker crashes mid-photo?

**The photo is lost, and I accepted that trade knowingly.**

The staged file lives on the task's ephemeral storage, so a task replaced
mid-upload takes its queued photos with it. The row stays `processing`
indefinitely, which is worse than failing — a client polling the status
endpoint would wait forever.

**So a background sweeper marks anything processing for over ten minutes as
`failed`.** It does not recover the photo; it stops the status endpoint
reporting a lie.

**The durable alternative is to upload to S3 inside the POST handler** and let
the worker do only metadata. That survives a crash completely — but it moves
the expensive part onto the accept path, which is exactly what S15's
accept-latency sub-score penalises. **Given the contract, losing a photo to a
task restart costs less than slowing every upload.**

## 8. Database schema

**Two tables.**

```sql
albums (album_id PK, title, description, owner, seq_counter, timestamps)
photos (PRIMARY KEY (album_id, photo_id), seq, status, url, s3_key, ...)
       UNIQUE KEY (album_id, seq)
```

**`album_id` is the client-supplied UUID, not AUTO_INCREMENT.** `PUT
/albums/{id}` must be idempotent, so the client owns the identifier and the
primary key is what enforces that calling twice cannot create two rows.

**`seq_counter` lives on the album row** rather than being derived from the
photos table, for the reason in question 6: as a column it can be incremented
atomically.

**`photos` is keyed on `(album_id, photo_id)`, not `photo_id` alone.** InnoDB
stores rows in primary-key order, so every photo of one album sits physically
adjacent and any per-album query is one short range scan. Every lookup in this
API is already scoped by album, so nothing needs `photo_id` on its own.

**There is deliberately no foreign key from photos to albums.** In an earlier
assignment I measured that a foreign key takes a *shared* lock on the parent
row during insert, which then deadlocks against an *exclusive* lock from an
update — 139 deadlocks and a 64% failure rate over 100 concurrent requests.
**Here the parent row is being updated by the counter on the same code path, so
an FK would have deadlocked by construction.**

## 9. Indexes

**Two, both from the primary keys, and one explicit unique constraint.**

The clustered primary key on `(album_id, photo_id)` is doing the work described
above — it is an index, and it is the one that makes per-album access cheap.

`UNIQUE KEY (album_id, seq)` is a correctness constraint rather than a
performance one: it is the backstop that would catch a sequence bug at the
database rather than in the data.

**I deliberately did not add more.** The query patterns here are all
primary-key lookups or a full scan of `albums` for `GET /albums`, and an index
that is never used is a write cost with no read benefit. **In an earlier
assignment I measured `EXPLAIN` showing an unnecessary `ORDER BY` causing a
filesort that cost 6.0 ms against 1.1 ms** — the lesson I took was to add
indexes that a query plan actually asks for, not ones that seem prudent.

## 10. Hardest load scenario, and the bottleneck

**S15, the large-payload upload — 4 points out of 20 on the second submission,
with a p95 of 19,744 ms.** S12 was nearly as bad at 9,808 ms.

**I assumed the bottleneck was S3 and it was not.** The `/stats` endpoint
exposes Go's `db.Stats()`, and after that run it read:

```
wait_count: 59,754      wait_ms: 3,267,152
```

**Fifty-four minutes of cumulative waiting for a database connection.** Every
completing upload writes a row, and my `db.Conn()` fix had made each upload
hold a connection for several round trips instead of borrowing one per
statement — correct, and far more expensive.

**The uploads were queueing on the connection pool, not on S3.**

## 11. Single most impactful change

**Raising the connection pool and the task size together**, which took the
score from **146 to 181**.

| | Before | After |
|---|---|---|
| Task size | 256 CPU / 512 MB | **1024 CPU / 4096 MB** |
| Pool per task | 15 | 25 |
| Upload workers | 16 | 32 |
| **Pool waits** | **59,754 / 3,267 s** | **0** |

| Scenario | Before | After |
|---|---|---|
| S11 | 180 ms → 10 pts | **49 ms → 15** |
| S12 | 9,808 ms → 3 | **2,929 ms → 10** |
| S13 | 82 ms → 9 | **16 ms → 15** |
| S14 | 114 ms → 12 | **40 ms → 15** |
| S15 | 19,744 ms → 2 | **4,792 ms → 16** |

**S13's p95 dropped 5×, and S13 never touches S3 at all.** That is what
confirmed the diagnosis: pool contention was slowing *everything*, not just the
upload path.

**The pool size has a ceiling I had to respect.** `db.t3.micro` allows roughly
60–85 connections, so `pool × max_tasks` must stay under that — 25 per task
meant dropping the autoscaling maximum from 4 tasks to 3.

## 12. Concurrent writes

**Three different mechanisms, one per kind of write.**

**Album creates** — `INSERT ... ON DUPLICATE KEY UPDATE` on a client-supplied
primary key. Two simultaneous PUTs to the same `album_id` cannot create two
rows; the second updates the first. **Idempotency falls out of the schema
rather than being enforced in code.**

**Sequence allocation** — the atomic `UPDATE` in question 6, pinned to one
connection.

**Photo uploads to different albums** — these touch different album rows, so
they take different row locks and never contend. **That is the reason the
counter is per album rather than global:** a single global counter would
serialise every upload in the system through one row, which is the hot-key
problem.

**Concurrent deletes of the same photo** (S8) are handled by deleting the
metadata row first and treating "no such row" as success — a DELETE is a
request for a state, and if that state already holds, the request succeeded.

## 13. A bug I diagnosed from the logs

**The sequence bug, and the ChaosArena event log pointed straight at it.**

```
FAILED  S10_PER_ALBUM_SEQ_NUMBER
        ! album 648ad70b photo 1: expected 202, got 500
```

**"photo 1" was the clue.** The very first photo in a fresh album was returning
500, which ruled out the counter being wrong *in general* — a broken counter
would have worked for photo 1 and failed later. Something was failing on the
first insert.

**S12's 43% error rate in the same run told me it was concurrency-dependent**,
because my own sequential testing had passed every time.

**Reading back the `NextSeq` code with "works sequentially, fails
concurrently" in mind made it obvious:** the `UPDATE` and the `SELECT
LAST_INSERT_ID()` were two separate `db` calls, and a pool hands out whichever
connection is free. Sequentially that is usually the same connection. Under
load it is not, the `SELECT` returns another session's value, and the `UNIQUE
KEY (album_id, seq)` then rejects the insert as a duplicate — which surfaces as
a 500.

**I then wrote the test that would have caught it:** 30 concurrent uploads to
one album, asserting 30 unique sequence numbers. It failed before the fix and
passed after.

## 14. Local testing

**Honestly, less than I should have.** There was no local harness — I tested
against the deployed service with shell scripts driving curl.

**What that covered well:** every endpoint, every status code, the full
lifecycle (upload → poll → fetch the URL → delete → verify 404 and that the URL
stops returning 200), and double-delete.

**What it missed is exactly what broke.** Every one of those tests was
sequential, and the sequence bug only appears under concurrency. **A test that
runs operations one at a time cannot find a race**, and that is the single
clearest lesson from this build.

**After the failure I added the concurrency test** — 30 parallel uploads
asserting unique sequence numbers — and a `/stats` endpoint exposing
`db.Stats()` and the uploader's queue depth. **The `/stats` endpoint is what
found the pool bottleneck**, and it was two hours of work that was worth more
than anything else I wrote.

## 15. With another week

**Two things, in order.**

**First, split the health check from the load path properly.** The contract
hints that a probe runs between every scenario, and the risk is cascading:
if `/health` shares a resource with the load path, saturating the service fails
the probe, the ALB pulls the target, and **every subsequent scenario fails
including correctness ones already passed.** My `/health` touches no database
and takes no lock, which was enough — but I never load-tested the probe itself
under saturation, and I would want to prove it rather than assume it.

**Second, chase the last 9 points in S12 and S15**, both of which are upload
completion time. The two experiments I would run: **more tasks with a smaller
pool each** (15 × 5 tasks is the same 75 connections but more parallel upload
capacity), and **larger S3 multipart parts** — currently 16 MB with concurrency
4, which for 200 MB payloads is probably leaving throughput on the table. **I
would measure both rather than guess**, since my one confident guess this week —
that S3 was the bottleneck — was wrong.

## 16. Value added over what Claude could do

**Claude wrote most of this code. It did not find either bug.**

**The two changes that moved the score came from measurement, not from
writing.** Claude's `NextSeq` was a genuinely good design — an atomic
single-statement counter is better than the `SELECT ... FOR UPDATE` I would
have reached for — and it was **subtly wrong in a way that passed every test
either of us ran.** What found it was reading a failure log carefully enough to
notice that "photo 1" ruled out the obvious explanation, and then writing the
concurrency test that reproduced it.

**Likewise the pool bottleneck.** Both of us assumed S15's 19-second p95 was S3
throughput, because that is the plausible story for a large-upload scenario.
**The `/stats` endpoint said otherwise** — 59,754 waits and 54 minutes of
cumulative queueing — and that number came from deciding to instrument the
connection pool in the first place, a habit from an earlier assignment where
an undersized pool produced 806 waits and 34 seconds of latency **with zero
errors**, invisible to anything that only watched status codes.

**The judgement calls were mine too:** rejecting SQS on the 256 KB limit
against 200 MB photos, leaving out the foreign key because I had measured what
its shared lock does to concurrent inserts, choosing public-read S3 over
presigned URLs because the contract requires the URL to *stop* working after a
delete, and accepting that a task crash loses in-flight photos because the
alternative costs accept latency the scoring punishes.

**Claude is very good at producing a correct-looking system quickly. What this
week needed on top of that was knowing which measurements to take, and being
willing to believe them over a plausible story.**

\

# Repository

```
src/          main.go, store.go, worker.go, schema.sql, Dockerfile
terraform/    VPC, ALB, ECS, RDS, ECR, autoscaling
scripts/      check.sh — polls a ChaosArena run and prints the breakdown
```

The S3 bucket is created outside Terraform (see question 2);
`terraform.tfvars` is gitignored because it carries the database password.
