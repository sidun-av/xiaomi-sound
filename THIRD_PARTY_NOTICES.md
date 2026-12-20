# Third-party notices

This repository is MIT-licensed (see `LICENSE`), with the exceptions and attributions below.

| What | Where | License | Notes |
|---|---|---|---|
| Port of `edge_tts/drm.py` (Sec-MS-GEC token) from [rany2/edge-tts](https://github.com/rany2/edge-tts) | `internal/tts/drm.go` | **LGPL-3.0-or-later** (`LICENSES/LGPL-3.0.txt`, `LICENSES/GPL-3.0.txt`) | This one file is LGPL; if you distribute a binary that includes it, the LGPL terms apply to that file. The protocol in `internal/tts/edge.go` also follows edge-tts. The Edge `TrustedClientToken` constant in that file is the public token shipped inside Microsoft Edge and published by every open-source client of that endpoint; it is not a secret of this project. The endpoint is unofficial and may change or be blocked at any time. |
| ESPHome native API definition (`api.proto`, `api_options.proto`) and the Go code generated from it | `internal/esphome/pb/` | MIT, Copyright (c) 2018 Otto Winter and aioesphomeapi contributors ([esphome/aioesphomeapi](https://github.com/esphome/aioesphomeapi)) | Taken from aioesphomeapi v46.35.1. |
| three.js (bundled, tree-shaken build) | `web/vendor/three/` | MIT, Copyright (c) 2010-2026 three.js authors (`web/vendor/three/LICENSE`) | Rebuild with `web/dev/build-three.sh`. |
| AirPlay 2 on the OH2P: start scripts / config adapted from [ZhKagoo/Xiaomi-OH2P-Airplay2](https://github.com/ZhKagoo/Xiaomi-OH2P-Airplay2) | `device/airplay/` | MIT, Copyright (c) 2026 ZhKagoo | Only our modified text scripts and config are included, not the package's binaries. |
| Root / firmware-patching method for the speaker | not included | [idootop/open-xiaoai](https://github.com/idootop/open-xiaoai), MIT, Copyright (c) 2024 Del Wang | Credit for the research this project builds on. No code is copied. |

Referenced but **not** included or vendored: shairport-sync + nqptp (GPL, installed on the speaker by the
ZhKagoo package), `alsaequal` and the `caps` LADSPA plugins (GPL/LGPL, installed on the speaker from
Debian packages), ffmpeg (static build fetched by `deploy/build.sh`, pinned by SHA-256), and Xiaomi's
firmware, which is proprietary and is never part of this repository.

"Xiaomi", "XiaoAI", "Apple", "AirPlay", "HomePod", "Home Assistant", "ESPHome" and other names are
trademarks of their owners and are used only to describe compatibility.
