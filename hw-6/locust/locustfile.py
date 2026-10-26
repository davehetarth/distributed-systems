"""
Load test for the product search service.

FastHttpUser throughout: HW5 measured it at half the client CPU of HttpUser
for small responses, which matters here because the point of the test is to
saturate the SERVER. A load generator near its own limit cannot prove
anything about the server's limit.

Two runs, per the assignment:

    Test 1 — baseline:        5 users,  2 minutes   (expect ~60% CPU)
    Test 2 — breaking point: 20 users,  3 minutes   (expect ~100% CPU)

Run:
    locust -f locustfile.py --host http://HOST:8080

    # or headless, which records the whole run without UI interaction:
    locust -f locustfile.py --host http://HOST:8080 \
        --headless -u 5 -r 5 -t 2m --csv baseline
    locust -f locustfile.py --host http://HOST:8080 \
        --headless -u 20 -r 20 -t 3m --csv breaking
"""

import random

from locust import FastHttpUser, between, task

# Terms chosen to exercise different match paths while costing the server
# exactly the same: the search checks 100 products regardless of how many
# match, so these differ in results returned, not in work done.
SEARCH_TERMS = [
    "electro",   # category match — Electronics
    "book",      # category match — Books
    "home",      # category match — Home
    "alpha",     # name match — brand
    "beta",      # name match — brand
    "product",   # matches every name
    "zzzz",      # matches nothing — same cost, empty result
]


class SearchUser(FastHttpUser):
    """Searches continuously with no think time."""

    # Zero wait: with think time, N users produce a fixed RPS by arithmetic
    # regardless of the server, so you measure your own configuration rather
    # than the server's capacity.
    wait_time = between(0, 0)

    @task
    def search(self):
        term = random.choice(SEARCH_TERMS)
        # name= groups every term under one row in the statistics. Without it
        # Locust reports seven separate rows and the percentiles are split
        # across them — the same cardinality problem as the Prometheus label.
        self.client.get(f"/products/search?q={term}", name="GET /products/search")


class MixedUser(FastHttpUser):
    """
    Optional variant for the exploration section: search plus the HW5
    endpoints, to show how a cheap lookup degrades alongside an expensive
    search once CPU is the constraint.
    """

    wait_time = between(0, 0)

    @task(8)
    def search(self):
        term = random.choice(SEARCH_TERMS)
        self.client.get(f"/products/search?q={term}", name="GET /products/search")

    @task(2)
    def get_one(self):
        pid = random.randint(1, 100000)
        self.client.get(f"/products/{pid}", name="GET /products/[id]")