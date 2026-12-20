#!/bin/sh
# spkd edition (only used when XIAOAI=on in /data/init.sh; with XiaoAI off spkd ducks AirPlay itself
# when a reply plays). The stock script lowered the softvol "airplay_vol", which no longer exists in
# the spkd chain: the duck control is now "spk_duck" (0..81, 81 = not ducked, 60 = about -10 dB).
# 小爱对话时降低 AirPlay 音量（0.5 秒采样，双阈值滞回）
#   未 duck：增量 >6 进入
#   已 duck：增量 >2 保持；连续 4 次（2 秒）<2 退出
LOG=/data/airplay/duck.log
DUCK=60
NORMAL=81
prev=0
ducked=0
below=0

total_cpu() {
  t=0
  for p in $(pgrep -f "mico_aivs_lab" 2>/dev/null); do
    [ -r "/proc/$p/stat" ] || continue
    v=$(awk "{print \$14+\$15}" "/proc/$p/stat" 2>/dev/null)
    [ -n "$v" ] && t=$((t + v))
  done
  echo "$t"
}

while true; do
  cur=$(total_cpu)
  delta=$((cur - prev))
  prev=$cur

  if [ "$ducked" -eq 0 ]; then
    if [ "$delta" -gt 6 ]; then
      amixer -c 0 cset name=spk_duck "$DUCK,$DUCK" >/dev/null 2>&1
      echo "$(date "+%Y-%m-%d %H:%M:%S") duck ($delta)" >> "$LOG"
      ducked=1
      below=0
    fi
  else
    if [ "$delta" -gt 2 ]; then
      below=0
    else
      below=$((below + 1))
      if [ "$below" -ge 4 ]; then
        amixer -c 0 cset name=spk_duck "$NORMAL,$NORMAL" >/dev/null 2>&1
        echo "$(date "+%Y-%m-%d %H:%M:%S") restore" >> "$LOG"
        ducked=0
        below=0
      fi
    fi
  fi
  sleep 0.5
done
