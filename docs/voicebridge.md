# voicebridge — STT и TTS для Home Assistant по протоколу Wyoming

Маленький Go-сервис (`cmd/voicebridge`, пакеты `internal/wyoming`, `internal/stt`, `internal/tts`): один TCP-порт Wyoming (`:10300`) отдаёт Home Assistant и распознавание речи, и синтез.

| Что | Чем | Зачем |
|---|---|---|
| STT | Groq `whisper-large-v3-turbo` (`/openai/v1/audio/transcriptions`) | Язык определяется автоматически (параметр `language` **не передаётся**): пайплайн HA в `ru`, а английская речь всё равно распознаётся как английская. Без перевода Gemini, ~150–300 мс |
| TTS | Microsoft Edge read-aloud (тот же эндпоинт, что у Python-проекта `edge-tts`) | Бесплатно и без лимитов Gemini TTS (~3 запроса/мин). Голос выбирается по алфавиту текста |

HA ничего не знает про Groq/Edge: он видит обычный Wyoming-сервис («groq-whisper» + «edge-tts») через штатную интеграцию **Wyoming Protocol**.

## Что важно знать про Wyoming и HA (проверено по исходникам)

Сверялось с `wyoming` 1.12.0 (Python, `event.py/info.py/asr.py/tts.py/audio.py`) и с `homeassistant/components/wyoming/{data,stt,tts}.py`, `assist_pipeline`.

- **Кадры.** Строка-заголовок JSON `{"type","version","data_length","payload_length"}\n`, затем `data_length` байт JSON-данных, затем `payload_length` байт бинарного payload. Читаем и старый формат (данные inline в заголовке), как Python. Пишем как Python 1.12.
- **describe → info.** Одна ASR-программа `groq-whisper` (модель `whisper-large-v3-turbo`, языки `["ru","en"]`, `requires_external_vad=true`, чтобы VAD делал HA и сам присылал `audio-stop`) и одна TTS-программа `edge-tts`. Остальные списки (`handle/intent/wake/mic/snd`) пустые, но присутствуют.
- **STT-поток от HA:** `transcribe{language}` → `audio-start{16000,2,1}` → `audio-chunk*` → `audio-stop`; ответ — `transcript{text, language}` (язык определённый Whisper, ISO-код). HA читает только `text`. `language` из `transcribe` игнорируется намеренно. HA берёт `info.asr[0]` и объединяет `languages` всех моделей; пайплайн `ru`/`ru-RU` матчится на `ru` по `language_util.matches`.
- **TTS без стриминга:** `synthesize{text, voice?}` → `audio-start{24000,2,1}` → `audio-chunk*` → `audio-stop`. HA собирает WAV из чанков и **завершает чтение на `audio-stop`**.
- **TTS со стримингом** (включён, если `supports_synthesize_streaming=true`, т.е. `TTS_STREAMING=1`; HA использует его только когда агент диалога отдаёт текст кусками): `synthesize-start{voice}` → `synthesize-chunk{text}`* → `synthesize{text}` (весь текст «для совместимости») → `synthesize-stop`. Ответ: `audio-start`, `audio-chunk*`, `audio-stop`, **`synthesize-stopped`** — в этом режиме HA останавливает чтение именно на `synthesize-stopped`, без него поток зависнет. Полный `synthesize` внутри потока игнорируется, если чанки с текстом были. Предложения синтезируются параллельно (до 2), а звук отдаётся строго по порядку, поэтому пауз между предложениями почти нет.
- **Голос `auto` и сортировка.** HA при создании пайплайна сам подставляет **первый** голос языка (сортировка по `description`), то есть голос всегда приходит явным. Поэтому в `info` первым идёт псевдоголос `auto` («Auto (by script of the text)», `A` < `E`): HA сохранит его, и дальше сервис выбирает голос по тексту: есть кириллица → `TTS_VOICE_RU` (Светлана), иначе → `TTS_VOICE_EN` (Ava); текст без букв — по языку пайплайна. Любое конкретное имя Edge-голоса от HA (`ru-RU-DmitryNeural`, …) используется как есть. Незнакомое имя (осталось от другого движка) трактуется как `auto`.
- **Языки голосов** объявлены и как `ru-RU`/`ru`, `en-US`/`en`, а также `en-GB`, `en-IE`: HA в `process_options` требует точного вхождения языка в `supported_languages`, а выбирает язык из этого же списка, так что лишних вариантов не нужно.
- **Ошибки.** Сбой Groq/Edge → событие `error{text, code}` (`stt-failed`, `tts-failed`, `audio-too-long`); HA превращает его в ошибку пайплайна. Если клиент отключился, запрос к бэкенду отменяется.
- `ping` → `pong`; неизвестные события игнорируются (как в Python-серверах).

## Edge TTS: что выяснилось на живом сервисе (декабрь 2026)

1. **Raw PCM не поддерживается.** Эндпоинт отвечает `Unsupported Edge output format` на все `raw-*`/`riff-*` PCM, `ogg-*`, 16 кГц MP3 и т.д.; принимает только `audio-24khz-48kbitrate-mono-mp3`, `audio-24khz-96kbitrate-mono-mp3`, `webm-24khz-16bit-mono-opus`. Поэтому звук приходит MP3 24 кГц и **декодируется на лету чистым Go** (`github.com/hajimehoshi/go-mp3`, Apache-2.0, без cgo) в PCM 24 кГц/16 бит/моно. Сверено с ffmpeg: среднеквадратичное расхождение 0.66 LSB, макс. 2 LSB. По умолчанию 96 kbps.
2. **Токен `Sec-MS-GEC`** — «v2» из `edge_tts/drm.py` (кастомный хеш, не SHA-256): порт в `internal/tts/drm.go`, сверка с токенами, сгенерированными Python (`testdata/gec_fixtures.json`). Версия клиента `143.0.3650.75` (`Sec-MS-GEC-Version=2-143.0.3650.75`). При 403 поправка часов по заголовку `Date` и один повтор, как в edge-tts.
3. **`sentenceBoundaryEnabled` должен быть `true`.** С выключенными метаданными границ сервис сбрасывает соединение для всех `ru-RU` голосов (en-US не замечают).
4. **Русские голоса сервис ломает на части текстов.** Для `ru-RU-SvetlanaNeural` и `DmitryNeural` соединение сбрасывается через ~3 с без звука для детерминированного подмножества фраз (например «свет включён.», «Какая сейчас погода на улице?», «Не понял.» — не работают; «Привет.», «Сегодня хорошая погода.» — работают). Воспроизводится эталонным Python `edge-tts`, от SSML/метаданных не зависит. Многоязычные голоса `en-US-AvaMultilingualNeural` / `EmmaMultilingualNeural` те же русские фразы читают (с лёгким акцентом, медленнее).
   Поэтому `internal/tts/speaker.go` держит цепочку голосов: основной стартует сразу; следующий — когда предыдущий упал **или молчит дольше `TTS_HEDGE`** (1 с; нормальный ответ приходит за 0.5–0.9 с); побеждает первый, кто отдал звук, остальные отменяются. Пары «голос+текст», на которых был сбой (или голос проиграл гонку), запоминаются (6 ч / 30 мин), и повторная фраза идёт сразу на рабочий голос. По умолчанию для русского: `Ava Multilingual → Emma Multilingual → Dmitry`, для английского: `Emma`. После начала звука голос не меняется. В лог пишется `tts: used fallback voice`.

## Конфигурация (переменные окружения)

| Переменная | По умолчанию | Смысл |
|---|---|---|
| `GROQ_API_KEY` | — | ключ Groq (без него STT отвечает `stt-failed`, `/healthz` = degraded) |
| `LISTEN` / `HEALTH_LISTEN` | `:10300` / `:10301` | Wyoming и `/healthz` |
| `STT_MODEL` | `whisper-large-v3-turbo` | модель Groq |
| `STT_PROMPT` | пусто | подсказка Whisper (словарь: имена, комнаты) |
| `STT_TIMEOUT` | `15s` | таймаут одного запроса к Groq (+1 повтор при сетевой ошибке, 429, 5xx) |
| `STT_MAX_AUDIO` | `120s` | длиннее — ошибка `audio-too-long` |
| `GROQ_BASE_URL` | `https://api.groq.com/openai/v1` | для тестов/прокси |
| `TTS_VOICE_RU` / `TTS_VOICE_EN` | `ru-RU-SvetlanaNeural` / `en-US-AvaNeural` | голоса для `auto` |
| `TTS_FALLBACK_RU` / `TTS_FALLBACK_EN` | см. выше | через запятую; `none` — без запасных |
| `TTS_HEDGE` | `1s` | через сколько без звука стартовать следующий голос (`0` — только после сбоя) |
| `TTS_OUTPUT_FORMAT` | `audio-24khz-96kbitrate-mono-mp3` | или `audio-24khz-48kbitrate-mono-mp3` |
| `TTS_RATE` / `TTS_PITCH` / `TTS_VOLUME` | `+0%` / `+0Hz` / `+0%` | просодия SSML |
| `TTS_STREAMING` | `1` | рекламировать потоковый ввод TTS |
| `TTS_TIMEOUT` | `20s` | ожидание очередного сообщения от Edge |
| `LOG_LEVEL` / `LOG_TEXT` | `info` / `0` | JSON-логи в stdout; `LOG_TEXT=1` добавляет тексты распознавания/синтеза (приватно) |

Ключи никогда не логируются; ошибки HTTP к Groq очищаются от значения ключа.

## `/healthz` и метрики

`GET :10301/healthz` → всегда HTTP 200 (процесс жив), тело — JSON: `status` (`ok`/`degraded`: ключ не задан или последний запрос к бэкенду провалился), `version`, `uptime_s`, `connections`, для `stt` и `tts` — `requests`, `errors`, `last_ok`, `last_first_ms`/`last_total_ms` (для TTS первый аудио-чанк), `last_error{at,message}`. `voicebridge -healthcheck` — проверка для `HEALTHCHECK` в образе (в distroless нет curl).

## Сборка и деплой (не выполнялось)

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$(git describe --always --dirty)" \
  -o dist/voicebridge/voicebridge ./cmd/voicebridge
docker build -f deploy/voicebridge/Dockerfile -t xiaomi-sound/voicebridge:latest dist/voicebridge
```

`deploy/voicebridge/compose.snippet.yml` — сервис для docker compose (`network_mode: host`, `env_file: /etc/xiaomi-sound/xiaomi-sound.env`, туда добавить `GROQ_API_KEY`). Проверьте, что порты 10300/10301 на хосте свободны (`ss -ltn`).

В HA (когда сервис поднят): Настройки → Устройства и службы → Добавить интеграцию → **Wyoming Protocol** → host/порт 10300. Должны появиться `stt.groq_whisper` и `tts.edge_tts` (имена берутся из имён программ в `info`); в пайплайне выбрать их (голос по умолчанию — `Auto`).

## Тесты

- `go test ./...` — юнит-тесты без сети: кадрирование и форма `info` против байтов, которые выдала эталонная Python-библиотека (`internal/wyoming/testdata/gen_fixtures.py`, `uv run --with wyoming`), токен Sec-MS-GEC против Python (`internal/tts/testdata/gen_gec.py`, `uv run --with edge-tts`), выбор голоса/язык, разбиение на предложения, цепочка голосов (гонки, кэш сбоев, отмена), обработчик Wyoming на фейковых бэкендах (в т.ч. сценарий потокового TTS как у HA, отключение клиента), конфиг.
- Живые бэкенды: `VOICEBRIDGE_LIVE=1 go test ./internal/tts -run Live -v`; `GROQ_API_KEY=… VOICEBRIDGE_WAV_DIR=… go test ./internal/stt -run Live -v`.
- Независимый клиент: `uv run --with wyoming python cmd/voicebridge/testdata/e2e_client.py HOST PORT OUTDIR WAVDIR` — эталонная библиотека `wyoming` ходит на запущенный сервис в том же порядке событий, что и HA (describe, STT, одноразовый и потоковый TTS), WAV пишутся только в файлы.

## Ограничения и риски

- Edge read-aloud — неофициальный эндпоинт; Microsoft может сменить токен/версию клиента. Тогда: обновить `chromiumFullVersion` и порт `drm.py` в `internal/tts/drm.go`, перегенерировать `gec_fixtures.json`.
- Запасные многоязычные голоса медленнее обычных и с акцентом; если Microsoft починит русские голоса, цепочка станет невидимой (запасной голос не стартует, пока основной отвечает за `TTS_HEDGE`).
- У бесплатного плана Groq есть лимиты запросов в минуту/сутки и секунд аудио в час (смотреть в консоли Groq); при 429 одна повторная попытка, затем ошибка `stt-failed` в HA с текстом ответа API.
