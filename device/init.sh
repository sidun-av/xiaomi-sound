#!/bin/sh
# /data/init.sh — запускается из /etc/rc.local (патч прошивки) в фоне.
# Откат: rm /data/init.sh && reboot.
LOG=/data/init.log
SPKD=/data/spkd

# ---- ОДИН ПЕРЕКЛЮЧАТЕЛЬ XiaoAI ----------------------------------------------------------
# off = голосовой стек Xiaomi (mico_aivs_lab, mibrain_service, pns/mipns, voip, mico_ai_crontab)
#       останавливается при загрузке (освобождает ~17 МБ ОЗУ), микрофон и подсветку ведёт spkd.
# on  = стоковый стек не трогаем (spkd всё равно заберёт подсветку, кнопки и громкость).
XIAOAI=off
[ -f $SPKD/xiaoai-on ] && XIAOAI=on   # то же самое без правки скрипта: touch /data/spkd/xiaoai-on
# -------------------------------------------------------------------------------------------

echo "$(date) init start (XIAOAI=$XIAOAI)" >> $LOG
sleep 10   # даём подняться сети и вендорным сервисам

# pid-файлы в /data переживают перезагрузку: после ребута их номера могут указывать на чужие процессы
rm -f /data/airplay/*.pid

# mDNS: в 1.62.41 вендорный mdnsd не запускается (central_lite выключен), а AirPlay без него не виден
if ! pidof mdnsd >/dev/null; then
  start-stop-daemon -S -b -m -p /var/run/mdnsd-ours.pid -x /usr/bin/mdnsd
  sleep 2
fi

# ---- общая цепочка громкости/эквалайзера ----
# контролы громкости создаём и ставим в безопасное значение ДО того, как что-либо заиграет
if [ -f $SPKD/asound.conf ]; then
  [ -x $SPKD/prep-audio.sh ] && sh $SPKD/prep-audio.sh >> $LOG 2>&1
  # вендорные процессы (Bluetooth, звуковые сигналы) читают /etc/asound.conf: подменяем его нашим
  if ! grep -q spk_master /etc/asound.conf 2>/dev/null; then
    mount --bind $SPKD/asound.conf /etc/asound.conf >> $LOG 2>&1 || echo "$(date) bind mount of asound.conf FAILED" >> $LOG
  fi
fi

# ---- XiaoAI ----
if [ "$XIAOAI" = off ]; then
  for s in voip mico_ai_crontab mibrain_service mico_aivs_lab pns pns_ubus_helper; do
    /etc/init.d/$s stop >> $LOG 2>&1
  done
fi

# ---- spkd под маленьким циклом перезапуска (device/spkd/run-spkd.sh) ----
# the loop itself restores spkd from spkd.prev if the binary is empty, so start it whenever it exists
if [ -f $SPKD/run-spkd.sh ]; then
  start-stop-daemon -S -b -m -p /tmp/spkd-loop.pid -x $SPKD/run-spkd.sh >> $LOG 2>&1
fi

# AirPlay 2 (shairport-sync + nqptp, github.com/ZhKagoo/Xiaomi-OH2P-Airplay2 v1.0.4, MIT)
[ -x /data/airplay/init.sh ] && sh /data/airplay/init.sh >> $LOG 2>&1
# duck.sh опирался на загрузку CPU mico_aivs_lab; ducking теперь делает spkd через spk_duck
[ "$XIAOAI" = off ] && start-stop-daemon -K -p /data/airplay/duck.pid 2>/dev/null

echo "$(date) init done" >> $LOG
