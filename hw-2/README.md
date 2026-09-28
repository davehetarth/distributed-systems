# Part IV — What's going on?!

## Setup

Two EC2 instances created from a single Terraform resource block using the
`count` meta-argument, with splat expressions
(`aws_instance.demo-instance[*].public_ip`) in the outputs to return both
addresses.

Rather than rebuilding the image on instance 2, I exported it from instance 1
with `docker save`, transferred it with `scp`, and imported it with
`docker load`. The resulting image ID was **identical on both instances**
(`7d1036a846d9`) — not a similar build, but the same bytes, verified by content
hash.


The albums live in a package-level variable:

```go
var albums = []album{...}
```

That variable exists in the heap of a single process. Instance 2's container
runs a second process with a completely separate copy. The POST appended to
instance 2's slice; instance 1's process never received the request and has no
mechanism by which it could learn of it.

Both instances run byte-identical images. The divergence is not a difference in
code, configuration, or build — **an image defines behaviour, not data**. Both
started from the same three seeded albums and diverged the instant one of them
was written to.

The consequence is that the system no longer has a single answer to "what are
the albums?" Instance 1 says three, instance 2 says four, and neither is wrong
from its own point of view. In Homework 1 there was one process and therefore
one truth. With two replicas there is no such thing as *the* state, only each
replica's view of it.

This is not a bug in the code — the server is correct for a single instance. It
is an architectural one. Running multiple copies of a stateful service with no
coordination means every write creates divergence.

A client cannot detect this. If a load balancer sat in front of both instances
and routed requests round-robin, the same client asking the same question twice
would receive different answers, apparently at random, and nothing in either
instance's logs would look wrong.

## A second observation

My screenshot shows instance 2 returning **two** copies of the Betty Carter
album, both with `"id": "4"`. This is because I ran the script twice, and the
in-memory state persisted between runs.

The POST handler is not **idempotent**: it appends unconditionally, with no
check for an existing record with the same ID. Sending the same request twice
produces two records. This matters more than it looks in a distributed context,
because a client that does not receive a response cannot tell whether the write
succeeded — so retrying a failed request, which is the natural thing to do, can
silently duplicate data. Making writes idempotent (by having the server
deduplicate on a key, or accept a client-supplied request ID) is what makes
retries safe.

## How this is actually solved

**Externalise the state.** Move the albums into a shared database that both
instances query. The instances become **stateless** — they hold no data of their
own, so any instance can serve any request interchangeably and instances can be
added or removed freely. This is by far the most common answer, and it is what
Homework 1 was pointing at when it noted that storing data in a variable on the
server was a problem. It does not eliminate the difficulty so much as relocate
it: the database becomes the single source of truth and must itself handle
concurrent writes, and replicating the database for availability reproduces the
same question one layer down.

**Replicate with coordination.** Let each instance keep its own state, but have
all instances agree on every change through a consensus protocol such as Raft or
Paxos. This is correct but expensive: every write requires a round trip to a
quorum of nodes, and Homework 1 established what round trips cost — a 47 ms
floor between Boston and us-east-1.

**Partition the data.** Split the dataset so each instance owns a disjoint
subset. No two instances own the same item, so there is nothing to conflict.
This requires routing requests to the correct owner and rebalancing when
instances join or leave.

There is no universally best answer because of the **CAP theorem**: when the
network partitions — and it will — a system must choose between consistency
(every read reflects the latest write) and availability (every request receives
a response). The current system implicitly chose availability and discarded
consistency entirely.

## Related: a concurrency bug within a single instance

A related problem exists *within* one instance. The POST handler does:

```go
albums = append(albums, newAlbum)
```

Gin serves each request in its own goroutine, so this read-modify-write is
unsynchronised. Two concurrent POSTs can interleave such that one write
overwrites the other and an album is silently lost. My Homework 1 load test
could not have detected this, because sequential requests never overlap. The fix
is a mutex around the shared state — which then becomes a throughput bottleneck
of its own, since every write serialises through it.

Between the two, this assignment produced both classes of state problem:
uncoordinated concurrent access *within* a process, and uncoordinated
replication *across* processes.