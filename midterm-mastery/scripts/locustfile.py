"""
Experiment 3b: do both tiers scale when loaded?

Gateway: ALB, scales on ALBRequestCountPerTarget (100 req/min/task).
Backend: NLB has no per-request metric, so it scales on CPU (60%).

Hypothesis: the backend's work is UDP I/O, not computation, so it saturates
on its 8-worker pool and socket throughput while CPU stays well under 60% —
and therefore never scales, however much load arrives.

16 KB files are used because larger ones fail on AWS regardless of load
(see experiment 3a), which would confound a scaling measurement.
"""
from locust import FastHttpUser, between, task


class FileUser(FastHttpUser):
    wait_time = between(0, 0)
    network_timeout = 60.0
    connection_timeout = 60.0

    @task
    def fetch(self):
        self.client.get("/files?name=16kb.txt", name="GET /files 16kb")
