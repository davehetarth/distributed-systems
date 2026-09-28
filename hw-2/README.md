# Homework 2 — Terraform, Docker, and Replicated State

Building Scalable Distributed Systems

## Contents

```
hw-2/
├── README.md                 this file
├── terraform/
│   └── main.tf               EC2 + security group (tfvars is gitignored)
├── docker/
│   ├── Dockerfile            multi-stage build
│   ├── main.go               albums server from HW1
│   ├── go.mod
│   └── go.sum
├── split_brain.py            Part IV test script
└── screenshots/
```

`terraform.tfvars` is deliberately not committed — it contains my home IP
address. `albums.tar.gz` (the exported Docker image) is also excluded as a
build artifact.

---

## Part II — Terraform

### What changed from Homework 1

In HW1 I built an EC2 instance by clicking through the console. That produced a
running instance but no record of how it was built. Terraform replaces the
clicking with a description of the desired state: `main.tf` declares what should
exist, and `terraform apply` makes reality match it.

Three things that buys:

- **Reproducibility** — the same file produces the same infrastructure.
- **Reviewability** — `main.tf` is in git, so an infrastructure change can be
  reviewed as a diff before it is applied.
- **Reliable teardown** — `terraform destroy` removes exactly what Terraform
  created, tracked in state, rather than relying on me to remember every
  resource.

### The declarative model

`main.tf` is not a script. It describes what should exist, and Terraform
computes the difference between that and what exists now. This makes `apply`
idempotent — running it twice does not create two instances.

I saw this directly when adding the second instance for Part IV. Changing
`count` from 1 to 2 produced `1 to add, 0 to change, 0 to destroy`: Terraform
adopted the existing instance as index `[0]` and created only the missing one.

### Notes on main.tf

**Region.** Changed from `us-west-2` to `us-east-1`. Key pairs are
region-scoped, and my `ds-course` key pair was created in us-east-1 during HW1.
Left unchanged, the apply would have failed with "key pair not found."

**The `data` block** looks up the latest Amazon Linux 2023 AMI rather than
hardcoding an ID, because AMI IDs differ between regions. `owners = ["amazon"]`
is a security control — anyone can publish a public AMI, and an AMI is a disk
image that boots as my instance.

**Security group.** I added a second `ingress` block for TCP 8080 so the
containerised server would be reachable. Notably, the `egress` rule allowing all
outbound traffic has no equivalent step in the console workflow — AWS adds it
silently. Writing infrastructure as code made visible something the console had
been doing on my behalf.

**References create ordering.** `vpc_security_group_ids =
[aws_security_group.ssh.id]` tells Terraform the instance depends on the
security group. I never specified an order, but the apply output shows the group
created first — and `destroy` reverses it, because a security group cannot be
deleted while an instance still uses it.

![Terraform-created instance running](screenshots/fig1-ec2-running.png)

Creation took roughly 16 seconds, against perhaps twenty clicks in HW1.

![Resources destroyed](screenshots/fig2-ec2-terminated.png)

---

## Part III — Docker

### Why containers

In HW1 I deployed by cross-compiling a static Go binary and `scp`ing it. That
worked because Go links everything statically — the dependencies were inside the
file. It does not generalise: a Python service needs an interpreter and its
packages, a Java service needs a JVM. Docker ships the filesystem too.

### Container vs VM

An EC2 instance boots a **complete OS with its own kernel**. A container
**shares the host's kernel** — it is an ordinary Linux process isolated by
namespaces (its own view of filesystem, process tree, network) and cgroups
(CPU and memory limits). No guest kernel, no boot sequence.

| | VM | Container |
|---|---|---|
| Kernel | its own | shares the host's |
| Start time | tens of seconds | tens of milliseconds |
| Overhead | hundreds of MB | megabytes |
| Isolation | hardware-level | kernel-level, weaker |

### The Dockerfile

```dockerfile
FROM golang:1.27 AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY *.go ./
RUN CGO_ENABLED=0 GOOS=linux go build -o /albums .

FROM alpine:3.20
COPY --from=builder /albums /albums
EXPOSE 8080
CMD ["/albums"]
```

**The two `COPY` instructions are ordered deliberately.** Docker invalidates a
layer's cache when its inputs change, and every layer after it. `main.go`
changes constantly; `go.mod` almost never does. Copying the manifests first
means editing source code does not force a re-download of all 29 transitive
dependencies. General principle: order from least-frequently-changed to
most-frequently-changed.

**`CGO_ENABLED=0` is required, not decorative.** Some stdlib packages use cgo by
default, producing a binary dynamically linked against glibc. Alpine uses
**musl**, so such a binary fails with a confusing "no such file or directory" —
the binary exists, but the dynamic linker it names does not.

**The second `FROM` is the whole point.** `COPY --from=builder` extracts one
file from the previous stage. The Go toolchain, module cache, source, and 29
dependencies are all discarded. `golang:1.27` is ~800 MB; the final image is
**39.3 MB**.

**`EXPOSE 8080` does nothing functional** — it is metadata. Publishing happens at
run time with `-p`.

**`CMD ["/albums"]`** — the container lives exactly as long as this process. Exec
form (brackets) runs the binary as PID 1 so signals reach it directly.

### Three layers had to align

| Layer | If wrong | Symptom |
|---|---|---|
| Security group allows TCP 8080 | dropped at AWS edge | **timeout** |
| `-p 8080:8080` publishes the port | container port unreachable | connection refused |
| Server binds `:8080` not `localhost` | refuses delivered traffic | connection refused |

Timeout vs connection refused is the fastest way to tell which layer failed.

![Container running on EC2](screenshots/fig3-docker-ps.png)

![Reaching it from my laptop](screenshots/fig4-curl-mac.png)

### An unplanned finding: the build did not fit

Building the image on the `t2.micro` hung, and the instance became unresponsive
enough that new SSH connections hung too. The cause was memory exhaustion — 961
MB of RAM, and the Go linker exceeded it, so the kernel thrashed and `sshd`
could not be scheduled.

A 2 GB swap file let the build complete, but `top` then showed **82.4% I/O
wait** with near-zero user CPU: the processor was idle, waiting on disk. The
compile took 390 s instead of the 63 s it had reached before stalling.

This contradicts, usefully, my HW1 conclusion that the `t2.micro` was not a
bottleneck. For *serving* requests that was true — CPU under 3%, latency
entirely network-bound. For *compiling* the same instance is severely
constrained. **The limiting resource depends on the workload, and a conclusion
from one does not transfer to another.**

Practical consequence: deploying instance 2 took 20 seconds instead of 6.5
minutes, because I moved the built image rather than rebuilding it.

---

## Part IV — What's going on?!

### Setup

Used Terraform's `count` to create two instances from one resource block, with
splat expressions (`aws_instance.demo-instance[*].public_ip`) in the outputs.

Rather than rebuilding on instance 2, I exported the image with `docker save`,
transferred it with `scp`, and imported it with `docker load`. The image ID was
**identical on both instances** (`7d1036a846d9`) — not a similar build, the same
bytes, verified by content hash.

### What the script shows

![Both instances return the same three albums](screenshots/fig5-split-start.png)

![The POST succeeds on instance 2; instance 1 is unchanged](screenshots/fig6-split-post.png)

![Instance 2 holds an album instance 1 has never heard of](screenshots/fig7-split-diverged.png)

### What happened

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
started from the same three seeded albums and diverged the instant one was
written to.

The consequence: the system no longer has a single answer to "what are the
albums?" Instance 1 says three, instance 2 says four, and neither is wrong from
its own point of view. In HW1 there was one process and therefore one truth.
With two replicas there is no such thing as *the* state, only each replica's
view of it.

This is not a bug in the code — the server is correct for a single instance. It
is an architectural one. Running multiple copies of a stateful service with no
coordination means every write creates divergence.

A client cannot detect this. With a load balancer routing round-robin, the same
client asking twice would get different answers, apparently at random, and
nothing in either instance's logs would look wrong.

### A second observation

My screenshot shows instance 2 returning **two** Betty Carter albums, both with
`"id": "4"` — because I ran the script twice and the in-memory state persisted.

The POST handler is not **idempotent**: it appends unconditionally, with no check
for an existing record with the same ID. This matters more than it looks in a
distributed context, because a client that does not receive a response cannot
tell whether the write succeeded. Retrying a failed request — the natural thing
to do — silently duplicates data. Making writes idempotent is what makes retries
safe.

### How this is actually solved

**Externalise the state.** Move the albums into a shared database both instances
query. The instances become **stateless** — any instance can serve any request,
and instances can be added or removed freely. This is the most common answer, and
what HW1 was pointing at when it noted that storing data in a variable was a
problem. It relocates the difficulty rather than eliminating it: the database
becomes the single source of truth and must handle concurrent writes, and
replicating it for availability reproduces the same question one layer down.

**Replicate with coordination.** Each instance keeps state, but all agree on
every change via a consensus protocol (Raft, Paxos). Correct but expensive —
every write needs a round trip to a quorum, and HW1 established what round trips
cost (a 47 ms floor from Boston to us-east-1).

**Partition the data.** Split the dataset so each instance owns a disjoint
subset. Nothing to conflict, but requires routing and rebalancing.

No universally best answer, because of the **CAP theorem**: when the network
partitions — and it will — a system must choose between consistency (every read
reflects the latest write) and availability (every request gets a response). This
system implicitly chose availability and discarded consistency entirely.

### Related: a concurrency bug within one instance

```go
albums = append(albums, newAlbum)
```

Gin serves each request in its own goroutine, so this read-modify-write is
unsynchronised. Two concurrent POSTs can interleave such that one write
overwrites the other and an album is silently lost. My HW1 load test could not
have detected this, because sequential requests never overlap. The fix is a
mutex — which then becomes a throughput bottleneck of its own.

So this assignment produced both classes of state problem: uncoordinated
concurrent access *within* a process, and uncoordinated replication *across*
processes.

---

## Mock interview notes

**Why don't you need Go installed on the instance?**
Two mechanisms stacked. The multi-stage build compiles inside a container that
does have Go, then copies only the binary into a minimal Alpine image — the
toolchain never ships. And `CGO_ENABLED=0` makes that binary fully static, so it
has no runtime dependencies at all. The instance needs Docker and nothing else.

**Pros and cons of containers? What differs from running the server directly?**

*Pros.* Environment declared in a file and identical everywhere. The image is a
portable, content-addressed artifact — I moved mine between instances and the ID
was byte-identical. Millisecond startup. Services with conflicting dependencies
coexist on one host.

*Cons.* Another layer to debug. Weaker isolation than a VM (shared kernel). Disk
usage. Architecture still matters — an image built on my ARM Mac needs
`--platform` to run on x86-64. Containers are ephemeral, so state inside one is
lost on stop.

*Versus running directly.* For my case, honestly very little — the Go binary was
already static, so it already ran anywhere with a Linux kernel. Docker adds
packaging and consistency, not capability. The benefit would be larger for a
runtime with real dependencies. What it bought me concretely was moving a built
artifact between instances instead of rebuilding: six minutes to twenty seconds.

**AMI vs Docker image?**

Both are images at different layers. An **AMI** is a VM disk image including a
kernel and init system — it boots a machine. A **Docker image** is an
application filesystem with no kernel — it runs a process using the host's
kernel. 39 MB against several GB; milliseconds against tens of seconds; portable
across any Docker host rather than tied to one provider's hypervisor.

They compose rather than compete: the standard pattern is a custom AMI carrying
the container runtime, running application images on top. The AMI I used here
was already an ECS-optimised Amazon Linux with Docker preinstalled — exactly
this pattern.

The Terraform-native version is `user_data`, a script AWS runs on first boot.
Putting the Docker install and container startup there would make the whole
deployment reproducible from `terraform apply` with no manual steps — the same
reproducibility argument that motivated Terraform, applied one layer up.
