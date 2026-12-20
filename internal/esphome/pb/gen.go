// Package pb holds the ESPHome native API messages generated from proto/api.proto
// (aioesphomeapi v46.35.1 — the client Home Assistant 2026.12 uses; ESPHome 2026.12.1 speaks the same ids).
package pb

//go:generate protoc --plugin=protoc-gen-go=$HOME/go/bin/protoc-gen-go -I proto --go_out=. --go_opt=paths=source_relative --go_opt=Mapi.proto=github.com/sidun-av/xiaomi-sound/internal/esphome/pb --go_opt=Mapi_options.proto=github.com/sidun-av/xiaomi-sound/internal/esphome/pb api.proto api_options.proto
