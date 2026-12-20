# hub — заметки реализации

Сервер xiaomi-sound (docs/SPEC.md): клиент spkd, ESPHome-устройство для HA, HTTP API + панель.

## Запуск без железа

```sh
go run ./cmd/hub -fake                      # :8790 (панель/API), :6053 (ESPHome API)
HTTP_ADDR=127.0.0.1:18790 ESPHOME_ADDR=127.0.0.1:16053 go run ./cmd/hub -fake
WEB_DIR=web go run ./cmd/hub -fake          # панель с диска, без пересборки
```

`-fake` поднимает в процессе `internal/fakespkd` (протокол `internal/link`, случайный токен), авторизация
выключена (пользователь `dev`, админ). Не-админ вид: заголовки `X-authentik-username: guest`,
`X-authentik-groups: family`. Фейк: AirPlay «Fake Artist — Fake Track» с обложкой, кадры подсветки
(~7/с), микрофон = тон 300 Гц + эхо того, что играет, `ref` = то, что играет.

## Раскладка

| Путь | Что |
|---|---|
| `cmd/hub` | env-конфиг, `-fake`, `hub healthcheck` |
| `internal/hub/spk` | WebSocket к spkd: переподключение с backoff, id/таймауты, fan-out событий и микрофона, канал 0x02 |
| `internal/hub` | ядро: состояние, действия, HTTP/SSE, ESPHome-сущности, голос, вывод звука, настройки |
| `internal/hub/aec` | эхоподавитель (PBFDAF/MDF), чистый Go |
| `internal/esphome` | сервер native API (plaintext), `pb/` — сгенерированный api.proto (aioesphomeapi v46.35.1) |
| `internal/esphome/conformance` | тест «как Home Assistant» на aioesphomeapi |
| `internal/fakespkd` | фейковая колонка |
| `deploy/` | copy-only образ, compose, README |
| `webfs.go` | `//go:embed all:web` — панель; без `web/index.html` отдаётся заглушка |

## ESPHome API — что проверено по исходникам

- Версия API 1.20 (как ESPHome 2026.12.1), отвечаем на `DeviceCapabilitiesRequest` (HA ≥1.15 читает
  флаги голоса оттуда). Hello/DeviceInfo/ListEntities/SubscribeStates/Ping/Disconnect; подписки на
  HA states/services/logs молча принимаются.
- MAC = MAC колонки с битом locally-administered (задаётся `DEVICE_MAC`): у HA esphome есть DHCP-discovery
  по зарегистрированным MAC — с настоящим MAC HA переписал бы host записи на IP колонки.
- unique_id сущностей в HA (v3) строится из **имени**, поэтому имена сущностей менять нельзя.
- `MEDIA_PLAYER_STATE_ANNOUNCING` в API не шлём (HA его не знает) — как ESPHome, отдаём PLAYING.
- media_player объявляет форматы `flac 48000/2/16` (default + announcement) → HA сам гонит URL через
  свой ffmpeg-proxy; hub всё равно декодирует любым ffmpeg. HTTP(S) hub качает сам (Go) и подаёт
  ffmpeg в stdin: статический glibc-ffmpeg не умеет DNS.
- Подписка на голос: aioesphomeapi шлёт флаг API_AUDIO как `1<<2`, а enum в proto говорит `1`;
  ESPHome флаг не смотрит — аудио всегда по API. Делаем так же.

## Голос: «wake word в Home Assistant»

Сверено с `esphome/components/voice_assistant/voice_assistant.cpp` (2026.12.1) и
`homeassistant/components/esphome/assist_satellite.py` (2026.12.2):

1. HA: `SubscribeVoiceAssistantRequest{subscribe}` → hub `mic.start` (spkd шлёт 0x01).
2. hub: `VoiceAssistantRequest{start, flags=USE_WAKE_WORD|USE_VAD, conversation_id}` → HA:
   `VoiceAssistantResponse{port:0}` → поток `VoiceAssistantAudio` (16 кГц моно S16, кадры 20 мс,
   после AEC).
3. События HA → фаза `led.voice`: `WAKE_WORD_END`→wake, `STT_START/STT_VAD_START`→listening,
   `STT_VAD_END/STT_END/INTENT_*`→thinking (на `STT_VAD_END` поток микрофона в HA прекращается),
   начало звука ответа → speaking, конец → idle, `ERROR` → error на 2 с.
4. Ответ: при флаге SPEAKER HA после `TTS_END{url}` стримит WAV по API: `TTS_STREAM_START`,
   `VoiceAssistantAudio` (16 кГц моно, ~384 мс вперёд), `TTS_STREAM_END`; hub апсемплит 16→48 кГц
   стерео (полифазный FIR) и шлёт в 0x02 с `duck:true`. Если поток не начался за 1,5 с — играет `url`.
5. `INTENT_END{continue_conversation:1}` → после ответа новый запуск **без** wake word (флаги USE_VAD).
   Иначе — снова цикл wake word. `RUN_END` чужого (уже заменённого) прогона игнорируется.
6. Ошибки `no_wake_word`/`wake-word-timeout`/`wake_word_detection_aborted` — ждём `RUN_END`;
   `wake-provider-missing`/`wake-engine-missing` — пауза цикла 60 с; прочие — stop + перезапуск с backoff.
7. `VoiceAssistantAnnounceRequest` → preannounce + media_id (ffmpeg, duck) → `VoiceAssistantAnnounceFinished`;
   `start_conversation` → запуск без wake word. Микрофон на время объявления в HA не идёт.
8. Таймеры: список на панели (SSE `voice.timers`); по `FINISHED` — мягкий двухтональный сигнал до 30 с,
   глушится кнопкой play/action, media STOP, `/api/media stop`.
9. `VoiceAssistantConfigurationRequest` → пустой список, `max_active_wake_words=0` (так отвечает ESPHome
   без micro_wake_word; wake word выбирается в пайплайне HA).

Кнопки (события spkd): `play` press — остановить ответ/сигнал, иначе пауза медиа HA, иначе AirPlay
play/pause; `play` long и `action`/`voice`/`ai` — push-to-talk (запуск со стадии STT). Громкость и mic —
локально на spkd (предположение, см. запросы).

## AEC

Partitioned-block frequency-domain adaptive filter: блок 128 (8 мс), 16 разделов = хвост 128 мс,
нормировка шага по мощности ref в каждом бине, шаг × (мощность оценки эха / мощность остатка) после
1 с обучения — защита от двойного разговора. 51 мкс CPU на кадр 20 мс (M4). `AEC=0` выключает.

| Тест | Результат |
|---|---|
| белый шум, синт. комната 1100 отсчётов | ERLE 46,6 дБ |
| речеподобный сигнал | ERLE 35,5 дБ |
| двойной разговор (ближний говорит поверх) | эхо −19,9 дБ, ближний голос ±1,1 дБ |
| hub + fakespkd, шум −20 dBFS играет, поток в «HA» | 57,2 → 3,1 дБ, ERLE 54 дБ |

На реальной колонке не мерено: важно, чтобы `ref` (канал 3) не отставал от акустического эха.

## HTTP API (сверх SPEC)

- `GET /api/state`: ещё `eq_preset`, `eq_presets`, `media {state: idle|playing|paused|announcing, url, queue}`,
  `has_cover`. `voice` ещё `active` (HA подписан, микрофон идёт) и `timers`.
- `GET /api/me` → `{name, admin}`.
- `POST /api/led` — слияние: не переданные поля сохраняют текущее значение.
- `POST /api/media {action}` — также `playpause`, `stop`; при играющем медиа HA управляет им, иначе AirPlay (`airplay.control`).
- `POST /api/say {text, lang}`: `HA_TTS_ENGINE` → `/api/tts_get_url` и проигрывание hub-ом; иначе
  `HA_SATELLITE` → `assist_satellite.announce`.
- SSE `/api/events`: при подключении `state`, `voice`, `airplay`; далее `state` (при изменениях),
  `voice`, `airplay` (без обложки — `/api/cover`, ETag = `cover_id`), `led` (≤15/с).
- Ошибки: `{ok:false, error}`, 400 — валидация, 503 — колонка не на связи, 403 — нет секрета/не админ.

## Другие колонки (Home Assistant + Music Assistant)

- `PLAYERS` (env, JSON-массив) — список устройств панели; по умолчанию `hub.DefaultPlayersJSON` — только `xiaomi` (`kind: native`, эта колонка; MA-сущность
  `media_player.xiaomi_sound` для группировки). Пример с HomePod mini — `hub.DemoPlayersJSON` и `deploy/example.env`:
  `homepod` (`kind: ha`, `entity: media_player.homepod_ma` (Music Assistant — управление и группы),
  `meta_entity: media_player.homepod_atv` (apple_tv — метаданные), `color: space_gray`).
  Цвета: `white | space_gray | yellow | orange | blue`. Подставьте свои entity id.
- `internal/hub/ha`: клиент HA WebSocket — `auth` → `subscribe_entities` (сжатые события `a/c/r`) → ping 30 с,
  переподключение 1–30 с (5 мин при неверном токене), `call_service` по тому же сокету. `ReadOnly` — отказ в
  любых вызовах (для смоуков на живом HA). Токен уходит только на хост `HA_URL`; браузер его не видит.
- Сущность для показа: играет > пауза > ожидание; при равенстве метаданные из `meta_entity`, управление — MA.
- `GET /api/players` → `[{id, name, room, model, kind, color, online, state, volume, muted, title, artist,
  album, app, has_art, art_id, group, features, source}]`; то же в `/api/state.players` (+ `ha_players`),
  SSE-событие `players` (при подключении и при изменениях, без дублей).
- `GET /api/players/{id}/art` — обложка (native — AirPlay, ha — прокси `entity_picture` с токеном), ETag = `art_id`.
- `POST /api/players/{id}/{action}`: `volume {level 0–100}`, `mute {on}`, `play|pause|playpause|next|prev`,
  `group {with: [id]}` (MA `media_player.join`), `ungroup` (`unjoin`). Ошибки JSON: 404 нет устройства,
  503 HA не на связи / не настроен, 502 HA отказал или таймаут.
- `hub -fake` поднимает фейковый HA (`ha.NewFake` + `SeedDemo`, плееры из `DemoPlayersJSON`: HomePod играет, громкость 35)
  на 127.0.0.1 и подставляет его в `HA_URL/HA_TOKEN` — переключатель и HomePod видны без железа.
- Смоук на живом HA (только GET + подписка, клиент ReadOnly):
  `HA_SMOKE=1 HA_URL=… HA_TOKEN=… go test ./internal/hub/ha ./internal/hub -run RealHA -v`.

## Тесты

```sh
go test -race ./...                              # AEC, HTTP/авторизация, SSE, ESPHome-рукопожатие, AEC на фейке
internal/esphome/conformance/run.sh              # aioesphomeapi 46.35.1 против hub -fake: 50 проверок
```
