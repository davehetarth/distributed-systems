"""
HW7 load tests: synchronous versus asynchronous order submission.

Two user classes, identical in every respect except which endpoint they call,
so the only variable is whether the customer waits for payment verification.

    locust -f locustfile.py --host http://ALB --headless -u 5  -r 1  -t 30s --csv normal   SyncUser
    locust -f locustfile.py --host http://ALB --headless -u 20 -r 10 -t 60s --csv flash    SyncUser
    locust -f locustfile.py --host http://ALB --headless -u 20 -r 10 -t 60s --csv async    AsyncUser

Spawn rate and wait times follow the brief: 1 user/s normal, 10 user/s flash,
and 100-500 ms of think time between requests.
"""

import random

from locust import FastHttpUser, between, task


def order_payload():
    return {
        "customer_id": random.randint(1, 10000),
        "items": [
            {"sku": f"SKU-{random.randint(100, 999)}",
             "quantity": random.randint(1, 3),
             "price": round(random.uniform(5, 200), 2)}
        ],
    }


class SyncUser(FastHttpUser):
    """Waits for payment verification. Each request takes at least 3 s."""

    wait_time = between(0.1, 0.5)
    # A sync request blocks behind the payment semaphore and can take far
    # longer than 3 s under load. Without a generous timeout Locust would
    # record its own impatience rather than the server's behaviour.
    network_timeout = 120.0
    connection_timeout = 120.0

    @task
    def submit(self):
        self.client.post("/orders/sync", json=order_payload(), name="POST /orders/sync")


class AsyncUser(FastHttpUser):
    """Acknowledged immediately. Payment happens later, in the processor."""

    wait_time = between(0.1, 0.5)
    network_timeout = 120.0
    connection_timeout = 120.0

    @task
    def submit(self):
        # 202 Accepted is the success case here, not 200.
        with self.client.post("/orders/async", json=order_payload(),
                              name="POST /orders/async",
                              catch_response=True) as resp:
            if resp.status_code == 202:
                resp.success()
