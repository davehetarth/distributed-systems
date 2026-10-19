"""
Load test for the Product API.

Two user classes with identical task mixes, so the only variable between
runs is the HTTP client:

    ProductUser      — python-requests, pure Python
    ProductUserFast  — geventhttpclient, C parser

Task weights model a product catalogue — reads dominate, because people
browse far more often than anything writes:

    85%  GET an existing product    -> 200
     5%  GET a missing product      -> 404
    10%  POST details               -> 204

The 404s are deliberate: real traffic contains bad requests, and a
flat-zero error panel demonstrates nothing.
"""

import random

from locust import FastHttpUser, HttpUser, between, task

EXISTING_IDS = [1, 2, 3]
MISSING_IDS = [900, 901, 902, 903]


def product_body(product_id):
    return {
        "product_id": product_id,
        "sku": f"SKU-{random.randint(10000, 99999)}",
        "manufacturer": "Load Test Co",
        "category_id": 456,
        "weight": random.randint(0, 5000),
        "some_other_id": 789,
    }


class ProductUser(HttpUser):
    """Baseline: python-requests."""

    wait_time = between(0, 0)

    @task(17)
    def get_existing(self):
        pid = random.choice(EXISTING_IDS)
        # name= groups every product ID under one row. Without it Locust
        # reports /products/1, /products/2 … separately — the same
        # cardinality problem as the Prometheus route label.
        self.client.get(f"/products/{pid}", name="GET /products/[id]")

    @task(1)
    def get_missing(self):
        pid = random.choice(MISSING_IDS)
        with self.client.get(
            f"/products/{pid}",
            name="GET /products/[id] (404)",
            catch_response=True,
        ) as resp:
            # A 404 here is the expected outcome, not a failure.
            if resp.status_code == 404:
                resp.success()

    @task(2)
    def post_details(self):
        pid = random.choice(EXISTING_IDS)
        self.client.post(
            f"/products/{pid}/details",
            json=product_body(pid),
            name="POST /products/[id]/details",
        )


class ProductUserFast(FastHttpUser):
    """Same tasks, C-based HTTP client."""

    wait_time = between(0, 0)

    @task(17)
    def get_existing(self):
        pid = random.choice(EXISTING_IDS)
        self.client.get(f"/products/{pid}", name="GET /products/[id]")

    @task(1)
    def get_missing(self):
        pid = random.choice(MISSING_IDS)
        with self.client.get(
            f"/products/{pid}",
            name="GET /products/[id] (404)",
            catch_response=True,
        ) as resp:
            if resp.status_code == 404:
                resp.success()

    @task(2)
    def post_details(self):
        pid = random.choice(EXISTING_IDS)
        self.client.post(
            f"/products/{pid}/details",
            json=product_body(pid),
            name="POST /products/[id]/details",
        )