import json
from edge_tts.drm import generate_sec_ms_gec_v2
from edge_tts import constants

ts = [0, 1_700_000_000.0, 1_700_000_299.9, 1_700_000_300.0, 1_766_000_000.5, 1_790_000_123.0, 1_800_000_000.0]
out = {
    "version": constants.SEC_MS_GEC_VERSION,
    "token": constants.TRUSTED_CLIENT_TOKEN,
    "cases": [{"unix": t, "gec": generate_sec_ms_gec_v2(t)} for t in ts],
}
print(json.dumps(out, indent=1))
