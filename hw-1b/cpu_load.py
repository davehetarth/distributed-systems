import time
import requests
from concurrent.futures import ThreadPoolExecutor

URL = "http://18.233.102.251:8080/albums"
DURATION = 300  # 5 minutes, to fill a CloudWatch window
WORKERS = 20

end = time.time() + DURATION
count = 0

def hammer():
    n = 0
    s = requests.Session()
    while time.time() < end:
        try:
            s.get(URL, timeout=10)
            n += 1
        except requests.exceptions.RequestException:
            pass
    return n

print(f"hammering with {WORKERS} workers for {DURATION}s...")
with ThreadPoolExecutor(max_workers=WORKERS) as pool:
    results = [f.result() for f in [pool.submit(hammer) for _ in range(WORKERS)]]

total = sum(results)
print(f"{total} requests in {DURATION}s = {total/DURATION:.0f} req/s")
