#!/bin/sh
# /data/spkd/prep-audio.sh -- run by /data/init.sh before AirPlay/spkd start.
# 1. creates the spkd softvol controls (alsa-lib creates them when a pcm is first opened, and a new
#    control starts at its MAXIMUM = 0 dB, which is far too loud),
# 2. immediately sets the master to the last value spkd recorded in master.ctl (196 = level 60 =
#    about -14 dB, the loudest the old AirPlay-only setup could get, when there is none), the
#    pre-amp to 0 dB and the duck control to "not ducked".
export ALSA_CONFIG_PATH=/data/spkd/alsa-spkd.conf
for p in spk_music spk_play; do
  aplay -q -D $p -t raw -f S16_LE -r 48000 -c 2 /dev/null >/dev/null 2>&1
done
unset ALSA_CONFIG_PATH
v=$(cat /data/spkd/master.ctl 2>/dev/null)
case "$v" in ''|*[!0-9]*) v=196 ;; esac
[ "$v" -gt 255 ] && v=196
amixer -c 0 -q cset name=spk_master "$v,$v"
amixer -c 0 -q cset name=spk_pre 60,60
amixer -c 0 -q cset name=spk_duck 81,81
echo "$(date) prep-audio: spk_master=$v"
