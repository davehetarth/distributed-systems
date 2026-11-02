#!/bin/bash
# Experiment 2: success rate vs file size at fixed loss.
# Fixed: -send-loss=2%, default client retries.
# Varied: file size, i.e. number of chunks and therefore retry burst size.
LOSS=${1:-2}
TRIALS=${2:-20}
OUT=size-sweep-$(date +%H%M%S).csv
echo "file,chunks,loss_pct,trial,http_code,time_s,bytes" > "$OUT"

bin/backend udp -dir=testfiles -port=8080 -health-port=8081 -send-loss=$LOSS >/dev/null 2>&1 &
BPID=$!
bin/gateway -transport=udp -upstream=localhost:8080 -listen=:8082 >/dev/null 2>&1 &
GPID=$!
sleep 2

for F in 64kb.txt 128kb.txt 256kb.txt 512kb.txt 1mb.txt; do
  SZ=$(stat -f%z testfiles/$F)
  CH=$(( (SZ + 63) / 64 ))
  OK=0
  for i in $(seq 1 $TRIALS); do
    rm -f /tmp/out.bin
    R=$(curl -s -o /tmp/out.bin -w "%{http_code} %{time_total}" "http://localhost:8082/files?name=$F")
    CODE=$(echo $R | cut -d' ' -f1); T=$(echo $R | cut -d' ' -f2)
    B=$(stat -f%z /tmp/out.bin 2>/dev/null || echo 0)
    [ "$CODE" = "200" ] && OK=$((OK+1))
    echo "$F,$CH,$LOSS,$i,$CODE,$T,$B" >> "$OUT"
  done
  printf "%-12s %6d chunks  ~%4.0f missing  success %2d/%d\n" \
    "$F" "$CH" "$(echo "$CH * $LOSS / 100" | bc -l)" "$OK" "$TRIALS"
done

kill $BPID $GPID 2>/dev/null; wait 2>/dev/null
echo "wrote $OUT"
