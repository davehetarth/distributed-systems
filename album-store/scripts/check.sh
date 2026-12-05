#!/bin/bash
# Poll a ChaosArena run and print the per-scenario breakdown.
ARENA=http://chaosarena-alb-1300766788.us-west-2.elb.amazonaws.com
curl -s "$ARENA/runs/$1" | python3 -c "
import sys, json
d = json.load(sys.stdin)
print('status:', d.get('status'), '  score:', d.get('score'),
      '  early_exit:', d.get('early_exit'))
print('correctness:', d.get('correctness_score'), '  load:', d.get('load_score'))
print()
for s in d.get('scenarios', []):
    m = s.get('metrics') or {}
    x = ''
    if m:
        x = f\"   p95={m.get('p95_ms')}ms  p99={m.get('p99_ms')}ms  err={m.get('error_rate')}\"
    print(f\"{s.get('status','?'):>8} {s.get('points_awarded',0):>4}pts  {s.get('name','')}{x}\")
    if s.get('status') == 'FAILED':
        for e in s.get('events', []):
            if e.get('type') == 'VIOLATION':
                print(f\"           ! {e.get('detail')}\")
"
