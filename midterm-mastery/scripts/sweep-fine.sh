#!/bin/bash
FILE=${1:-1mb.txt}
TRIALS=${2:-20}
OUT=loss-fine-$(date +%H%M%S).csv
echo "loss_pct,trial,http_code,time_s,bytes" > "$OUT"
for LOSS in 0 1 2 3; do
  bin/backend udp -dir=testfiles -port=8080 -health-port=8081 -send-loss=$LOSS >/dev/null 2>&1 &
  BPID=$!
  bin/gateway -transport=udp -upstream=localhost:8080 -listen=:8082 >/dev/null 2>&1 &
  GPID=$!
  sleep 2
  echo "=== send-loss=${LOSS}% ==="
  OK=0
  for i in $(seq 1 $TRIALS); do
    rm -f /tmp/out.bin
    R=$(curl -s -o /tmp/out.bin -w "%{http_code} %{time_total}" "http://localhost:8082/files?name=$FILE")
    CODE=$(echo $R | cut -d' ' -f1); T=$(echo $R | cut -d' ' -f2)
    B=$(stat -f%z /tmp/out.bin 2>/dev/null || echo 0)
    [ "$CODE" = "200" ] && OK=$((OK+1))
    echo "$LOSS,$i,$CODE,$T,$B" >> "$OUT"
  done
  echo "  success: $OK/$TRIALS"
  kill $BPID $GPID 2>/dev/null; wait 2>/dev/null; sleep 1
done
echo "wrote $OUT"
