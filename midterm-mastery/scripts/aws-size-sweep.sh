#!/bin/bash
# Experiment 3a: success rate by file size on AWS, send_loss=0.
# Compare against the identical local sweep: the gap is the real network path.
GW=$1
TRIALS=${2:-20}
OUT=aws-size-$(date +%H%M%S).csv
echo "file,chunks,trial,http_code,time_s,bytes" > "$OUT"
for F in 16kb 64kb 128kb 256kb; do
  SZ=$(stat -f%z testfiles/$F.txt); CH=$(( (SZ + 63) / 64 )); OK=0
  for i in $(seq 1 $TRIALS); do
    rm -f /tmp/o
    R=$(curl -s -o /tmp/o -w "%{http_code} %{time_total}" "http://$GW/files?name=$F.txt")
    C=$(echo $R | cut -d' ' -f1); T=$(echo $R | cut -d' ' -f2)
    B=$(stat -f%z /tmp/o 2>/dev/null || echo 0)
    [ "$C" = "200" ] && OK=$((OK+1))
    echo "$F,$CH,$i,$C,$T,$B" >> "$OUT"
  done
  printf "%-8s %5d chunks   success %2d/%d\n" "$F" "$CH" "$OK" "$TRIALS"
done
echo "wrote $OUT"
