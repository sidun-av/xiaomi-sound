#!/bin/sh
# /data/airplay/bin/start-shairport.sh (spkd edition; the stock one is kept as start-shairport.sh.orig)
# AirPlay plays through the shared spkd chain: duck -> pre-amp -> EQ -> master volume -> dmix.
# If /data/spkd is missing the stock AirPlay-only config is used, so AirPlay never depends on spkd.
export LD_LIBRARY_PATH=/data/airplay/lib
if [ -f /data/spkd/alsa-spkd.conf ] && grep -q spk_master /data/spkd/asound.conf 2>/dev/null; then
  export ALSA_CONFIG_PATH=/data/spkd/alsa-spkd.conf
  # The bundled alsa-lib 1.1.3 cannot host the system's `equal` plugin (built for the system's 1.1.5):
  # hw_params assert "!snd_interval_empty". Use the system libasound for this process.
  export LD_PRELOAD=/usr/lib/libasound.so.2
else
  export ALSA_CONFIG_PATH=/data/airplay/asound.conf
fi
exec /data/airplay/bin/shairport-sync -v -c /data/airplay/etc/shairport-sync.conf >>/data/airplay/shairport.log 2>&1
