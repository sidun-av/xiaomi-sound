#!/bin/sh
# /data/spkd/run-spkd.sh -- keeps spkd alive: restart with backoff 1,2,4..30 s (reset after a run of
# more than a minute). Started by /data/init.sh through start-stop-daemon (pid in /tmp/spkd-loop.pid).
# Update procedure: copy the new binary to /data/spkd/spkd.new and `sync`, then `killall spkd` -- the
# loop moves it into place and starts it. Keep a known-good copy in spkd.prev (restored if spkd is empty). To stop everything: start-stop-daemon -K -p /tmp/spkd-loop.pid; killall spkd
SPKD=/data/spkd
LOG=/data/init.log
delay=1
while true; do
  [ "$(wc -c < $SPKD/spkd.out 2>/dev/null || echo 0)" -gt 200000 ] && : > $SPKD/spkd.out
  [ -x $SPKD/spkd.new ] && [ -s $SPKD/spkd.new ] && mv -f $SPKD/spkd.new $SPKD/spkd && sync
  # a power cut right after an update once left a 0-byte binary (UBIFS write-back): fall back to the copy
  if [ ! -s $SPKD/spkd ] && [ -s $SPKD/spkd.prev ]; then
    echo "$(date) spkd binary empty, restoring spkd.prev" >> $LOG
    cp -f $SPKD/spkd.prev $SPKD/spkd && chmod 755 $SPKD/spkd && sync
  fi
  t0=$(date +%s)
  $SPKD/spkd >> $SPKD/spkd.out 2>&1
  rc=$?
  t1=$(date +%s)
  if [ $((t1 - t0)) -gt 60 ]; then delay=1; else delay=$((delay * 2)); fi
  [ $delay -gt 30 ] && delay=30
  echo "$(date) spkd exited rc=$rc, restart in ${delay}s" >> $LOG
  sleep $delay
done
