# HW10: Distributed Databases using Replication

Two N=5 key-value stores — Leader-Follower and Leaderless — with configurable
R and W, plus consistency tests and a Zipfian load generator.

## Running

```bash
docker compose up -d --build        # 10 containers: lf1-lf5, ll1-ll5
cd tests    && python3 -m pytest test_consistency.py -v
cd loadtest && python3 loadtest.py --all --duration 60
            && python3 plot_results.py
```

Leader-Follower on ports 8101-8105 (lf1 is the Leader); Leaderless on
8201-8205. R and W are changed at runtime via `POST /config`, so one
deployment serves all four configurations.

## Endpoints

| | |
|---|---|
| `POST /kv/{key}` | write; 201 |
| `GET /kv/{key}` | read from R nodes, newest wins; 200 or 404 |
| `GET /local/{key}` | `local_read` — this node's copy only, no fan-out |
| `GET`/`POST /config` | read or change R and W |
| `GET /stats` | replication counters |

## Report

`docs/hw10-report.pdf` — graphs, analysis, methodology, and the TurboQuant
writeup.
