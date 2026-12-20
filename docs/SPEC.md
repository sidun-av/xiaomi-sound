# xiaomi-sound — спецификация v1 (2026-12-18)

Контракт между частями. Типы протокола — `internal/link` (Go), общие для обеих сторон.

## Компоненты
| Часть | Где | Что | Каталоги |
|---|---|---|---|
| `spkd` | колонка (`speaker.local`), `/data/spkd/spkd` | Go, `GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0`, статический. Микрофон, воспроизведение, подсветка, EQ, громкость, ИК, кнопки, AirPlay-метаданные, выключение XiaoAI | `cmd/spkd`, `internal/device/...` |
| `hub` | сервер в LAN (Docker) | Go amd64 static. Клиент spkd; ESPHome native API сервер для HA (:6053); HTTP API + веб-панель (:8790, за reverse proxy); декодирование медиа через ffmpeg | `cmd/hub`, `internal/hub/...`, `internal/esphome/...` |
| `web` | встраивается в hub (`embed`) | Панель: 3D-модель колонки (three.js) + управление | `web/` |

Один Go-модуль `github.com/sidun-av/xiaomi-sound`, Go 1.27, без cgo.

## Колонка: факты
- Запуск всего нашего: `/data/init.sh` (из `/etc/rc.local`, в фоне). Корень — read-only squashfs; писать можно только в `/data` (≈70 МБ свободно) и `/tmp` (tmpfs).
- ALSA: системный `/etc/asound.conf`: `default` → `vis`(fifo) → `Playback`(softvol `mysoftvol`) → `dmixer`(hw:0,2, 48 кГц S16). AirPlay: `ALSA_CONFIG_PATH=/data/airplay/asound.conf`, `pcm.airplay` = softvol `airplay_vol` → `dmixer`.
- Захват: `pcm.Capture` = dsnoop hw:0,3, 48 кГц, S32_LE, 4 канала: 0–2 микрофоны, **3 = опорный сигнал воспроизведения**.
- EQ: `/data/eq/{caps.so,libasound_module_pcm_equal.so,libasound_module_ctl_equal.so}`; `pcm_type.equal { lib "/data/eq/libasound_module_pcm_equal.so" }`, `ctl_type.equal {...}`, модуль **`Eq10`** (не `Eq10X2`), файл контролов `/data/eq/eq.bin`, 10 полос 31 Гц…16 кГц, ползунки `amixer -D eq` («00. 31 Hz» … «09. 16 kHz»), меняются на лету. См. `/data/eq/live.conf`.
- Усилитель ACM8625P: пресеты `echo N > /sys/bus/i2c/devices/4-002c/dsp_config_index` (читается как `current bin mode:N`), файлы `/lib/firmware/pasound{0,1,2,_bypass,_default}.bin`. Порядок индексов уточнить на устройстве.
- Подсветка AW21036: `/sys/devices/i2c-2/2-0034/led_rgb` — `echo "<idx 0..11> 0xBBGGRR"`; `led_gcc` — общий ток 0..0xff (яркость); вендорный `ledd` (ubus `led`) перерисовывает — его останавливаем, когда работает spkd.
- ubus: `mediaplayer` (громкость медиаплеера, `player_play_url`), `ir_agent` (`play {freq,code}`, `learn/read {key}`), `microphone` (`mute {src,enable}`), `nightmode`, `ultrasense` (`start/stop/status`), `mibt` (Bluetooth), `sound_effect`, `system` (`reboot`).
- Кнопки: `/dev/input/event0` (gpio_keypad), также сервис `touchpad` — разобраться, какие события дают верхние кнопки.
- AirPlay: shairport-sync 5.8.2, метаданные в pipe `/tmp/shairport-sync-metadata` (формат shairport XML-items: `ssnc`/`core` коды — `asar` артист, `minm` трек, `asal` альбом, `PICT` обложка, `pbeg/pend/prsm/pfls` состояние, `pvol` громкость).
- XiaoAI выключаем (стоп сервисов в init): `mico_aivs_lab`, `mibrain_service`, `pns`/`mipns-xiaomi`, `voip`, `mico_ai_crontab`, `micovis`? — проверить, что остаются живы: Bluetooth (`mibt`, `btplayer`), `ir_agent`, `misound_service`, `mediaplayer`, `miio` (облако Xiaomi, пока оставляем), `mdnsd`, shairport.
- Shell на колонке для разработки: SSH под root (пароль root у прошивки с патчем свой, не публикуется). Копирование: `cat file | ssh root@speaker.local 'cat > /data/...'`.

## Протокол spkd ↔ hub (`internal/link`)
- spkd слушает `:8770`, HTTP `GET /ws` → WebSocket (библиотека `github.com/coder/websocket`). Аутентификация: заголовок `Authorization: Bearer <token>`, токен в `/data/spkd/token` (генерирует init при отсутствии) и в секретах hub. Один активный hub; новое подключение вытесняет старое.
- **Текстовые кадры** — JSON `link.Envelope`:
  - запрос hub→spkd: `{"id":7,"cmd":"led.set","args":{...}}` → ответ `{"id":7,"ok":true,"result":{...}}` или `{"id":7,"ok":false,"error":"..."}`;
  - событие spkd→hub: `{"event":"button","data":{...}}`.
- **Бинарные кадры** — 1 байт канала + PCM S16LE:
  - `0x01` spkd→hub: микрофон, **16 кГц, 2 канала** чередуются `[mic, ref]` (mic = обработанная сумма/лучший из 0–2, ref = канал 3), кадры по 20 мс (1280 байт после заголовка: 320 сэмплов × 2 канала × 2 байта). Идёт только между `mic.start` и `mic.stop`.
  - `0x02` hub→spkd: звук на воспроизведение (голос, объявления, медиа HA), **48 кГц стерео S16LE**, произвольные куски. spkd пишет в свой ALSA-выход (через EQ и общую громкость, с микшированием поверх AirPlay). При `play.start {duck:true}` AirPlay приглушается до конца `play.stop`/опустошения буфера.
- Команды (args → result), все в `internal/link/messages.go`:
  - `state.get` → `State` (полный снимок).
  - `volume.set {level 0..100}` — общая громкость всех источников; `mute {on}`.
  - `led.set LedState` — `{mode:"off"|"solid"|"effect"|"system", color:"#rrggbb", brightness 0..255, effect:"rainbow"|"breathe"|"music"|"volume"|..., leds:[12]"#rrggbb" (для mode "pixels")}`. Системные состояния голоса имеют приоритет и возвращают пользовательский режим после себя: `led.voice {phase:"idle"|"wake"|"listening"|"thinking"|"speaking"|"error"}`.
  - `eq.set {bands:[10]float dB -12..+12}`, `amp.preset {index}`.
  - `mic.start`, `mic.stop`, `mic.mute {on}` (аппаратный mute через ubus `microphone`).
  - `play.start {stream_id, duck bool}`, `play.stop {stream_id, flush bool}` (flush — оборвать сразу, иначе доиграть буфер).
  - `ir.send {freq, code}`, `ir.learn {key}` → результат кода, `bt.set {enabled}`, `night.set {...}`, `system.reboot`.
- События: `state` (полный `State` при изменениях, не чаще 5/с), `button {key, action:"press"|"long"|"release"}`, `airplay {active, title, artist, album, cover_jpeg_b64?, volume}`, `play.done {stream_id}`.
- `State`: `{volume, muted, mic_muted, led LedState, eq [10], amp_preset, airplay {...}, bt {enabled, connected, device}, night, presence?, uptime_s, mem_free_kb, firmware, spkd_version}`.

## Hub → Home Assistant (ESPHome native API, plaintext, порт 6053)
Hub выдаёт себя за ESPHome-устройство `xiaomi-sound` (friendly «Xiaomi Sound», manufacturer Xiaomi, model OH2P). Proto — из `esphome/esphome` `esphome/components/api/api.proto` (сгенерировать Go в `internal/esphome/pb`). Сущности (object_id — латиница, имена — русские):
- **Voice assistant** (DeviceInfo `voice_assistant_feature_flags`: VOICE_ASSISTANT | SPEAKER | API_AUDIO | TIMERS | ANNOUNCE | START_CONVERSATION). Wake word — на стороне HA (поток аудио постоянно при подписке, HA-пайплайн со стадии wake_word); список wake words отдать через `VoiceAssistantConfigurationResponse` если HA спросит. Аудио HA→колонка по API (`VoiceAssistantAudio`) или URL TTS (hub скачивает и декодирует ffmpeg → `0x02`).
- **media_player** «Колонка» — play_media URL (hub декодирует ffmpeg → `0x02`), announce, volume_set/mute = общая громкость, pause/stop.
- **light** «Подсветка» — RGB + яркость + эффекты (Радуга, Дыхание, Музыка, Огонь, Свеча…).
- **select** «Звуковой режим» (пресеты усилителя), «Пресет эквалайзера» (Ровно, Бас, Голос, Ночь, Свой).
- **number** ×10 «EQ 31 Гц» … «EQ 16 кГц», −12…+12 дБ, шаг 0.5.
- **switch** «Микрофон выключен», «Bluetooth», «Ночной режим».
- **sensor/text_sensor** «AirPlay: сейчас играет», «Свободная память»; **binary_sensor** «AirPlay активен», «Присутствие» (если ultrasense даёт данные).
- **button** «Перезагрузить колонку».

## HTTP API hub (для панели), префикс `/api`
- Все запросы приходят через reverse proxy с авторизацией (например authentik forward-auth); доверие — заголовок `X-Proxy-Secret` (секрет из env `PROXY_SECRET`) + `X-authentik-username`, `X-authentik-groups`. Без секрета — 403 (кроме `/healthz`). Админ = группа `authentik Admins`.
- `GET /api/state` → `State` hub-а: `{device: link.State, connected, voice: {phase, last_text, last_reply}, entities_ha: bool}`.
- `GET /api/events` → SSE: `state`, `voice`, `led` (кадры подсветки для 3D — массив 12 цветов, не чаще 15/с), `airplay`.
- `POST /api/volume {level}`, `/api/mute {on}`, `/api/led LedState`, `/api/eq {bands}`, `/api/eq/preset {name}`, `/api/amp {index}`, `/api/mic {muted}`, `/api/bt {enabled}`, `/api/night {...}`, `/api/media {action:"play"|"pause"|"next"|"prev"}` (для AirPlay — через DACP shairport или Music Assistant, см. реализацию), `/api/say {text, lang}` (TTS через HA).
- Только админ: `POST /api/reboot`, `GET /api/diag`.
- `GET /api/cover` — текущая обложка AirPlay.

## Веб-панель
- Главный экран: **реалистичная 3D-модель Xiaomi Smart Speaker Pro (2025, OH2P)**: 110×110×209 мм, тканевый корпус со скруглениями, светящаяся полоса, кнопки сверху, ИК-окно. Модель живая: подсветка на модели повторяет реальные 12 светодиодов (SSE `led`), кнопки на модели нажимаются (громкость ±, play/pause, mute), при воспроизведении — лёгкая анимация ткани/свечения, при голосе — фазы подсветки. Вращение мышью/пальцем, плавная камера.
- Вокруг модели — панели управления: громкость, сейчас играет (обложка, трек, кнопки), подсветка (цвет, яркость, эффекты), эквалайзер (кривая + 10 ползунков + пресеты + звуковой режим), голос (фаза, последний запрос/ответ), Bluetooth, ночной режим, микрофон; админу — диагностика и перезагрузка.
- Стиль: Apple-like (токены цветов, типографика, радиусы), светлая/тёмная тема авто, ru/en, телефон и десктоп, доступность.
- Всё без CDN в рантайме: three.js и шрифты — вендорить в `web/vendor`.

## Деплой
- spkd: `scp` бинаря в `/data/spkd/`, запуск из `/data/init.sh`, лог `/data/spkd/spkd.log` (ротация ≤1 МБ), watchdog/перезапуск в init.
- hub: кросс-компиляция на Mac, copy-only Docker образ (`deploy/`), `network_mode: host`, секреты `/etc/xiaomi-sound/xiaomi-sound.env`. ffmpeg — статический бинарь в образе.
- reverse proxy: хост `hub.example.com` → hub:8790, forward-auth + заголовок `X-Proxy-Secret`.
- HA: интеграция ESPHome на `<hub-host>:6053`, Music Assistant, openWakeWord, STT/LLM/TTS.

## Изменения контракта v1.1 (2026-12-18)
1. `GET /api/state` содержит `user: {name, admin}` (из заголовков Authentik) и `eq_preset` (`flat|bass|voice|night|custom`); `POST /api/eq/preset {name}` принимает эти id.
2. SSE `led`: `{"leds":[12 × "#rrggbb"]}` — реально горящие цвета в порядке драйвера (индекс 0..11).
3. SSE `state` = тот же объект, что `GET /api/state`.
4. SSE `button`: `{key, action}` — физические кнопки (для анимации модели).
5. Ошибки — JSON `{"error": "..."}`; 503, если колонка не подключена.
6. hub встраивает `web.FS` из `web/embed.go` (без `web/dev`), отдаёт с gzip, `.js` как `text/javascript`; CSP с `style-src 'self' 'unsafe-inline'`.
