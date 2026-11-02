#!/bin/bash
# Experiment 1: success rate vs simulated send loss.
# Fixed: 1 MB file (16,384 chunks), default client retries (5 OPEN, 5 RETY rounds).
# Varied: backend -send-loss from 0 to 20 percent.

FILE=${1:-1mb.txt}
TRIALS=${2:-10}
OUT=loss-sweep-$(date +%H%M%S).csv

echo "loss_pct,trial,http_code,time_s,bytes" > "$OUT"

for LOSS in 0 1 2 5 10 20; do
  bin/backend udp -dir=testfiles -port=8080 -health-port=8081 -send-loss=$LOSS >/dev/null 2>&1 &
  BPID=$!
  bin/gateway -transport=udp -upstream=localhost:8080 -listen=:8082 >/dev/null 2>&1 &
  GPID=$!
  sleep 2

  # confirm the gateway is actually up before trusting any result
  if ! curl -s -f -o /dev/null "http://localhost:8082/health"; then
    echo "gateway did not start at loss=$LOSS" >&2
    kill $BPID $GPID 2>/dev/null; wait 2>/dev/null
    continue
  fi

  echo "=== send-loss=${LOSS}% ==="
  for i in $(seq 1 $TRIALS); do
    rm -f /tmp/out.bin
    R=$(curl -s -o /tmp/out.bin -w "%{http_code} %{time_total}" \
        "http://localhost:8082/files?name=$FILE")
    CODE=$(echo $R | cut -d' ' -f1)
    T=$(echo $R | cut -d' ' -f2)
    B=$(stat -f%z /tmp/out.bin 2>/dev/null || echo 0)
    echo "$LOSS,$i,$CODE,$T,$B" >> "$OUT"
    printf "  %2d: %s  %ss  %s bytes\n" "$i" "$CODE" "$T" "$B"
  done

  kill $BPID $GPID 2>/dev/null
  wait 2>/dev/null
  sleep 1
done

echo "wrote $OUT"
