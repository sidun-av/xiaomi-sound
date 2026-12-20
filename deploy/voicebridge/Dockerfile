# Copy-only image: the binary is cross-compiled on the Mac, nothing is built here.
#
#   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
#     -ldflags "-s -w -X main.version=$(git describe --always --dirty)" \
#     -o dist/voicebridge/voicebridge ./cmd/voicebridge
#   docker build -f deploy/voicebridge/Dockerfile -t xiaomi-sound/voicebridge:latest dist/voicebridge
#
# distroless/static carries CA certificates (needed for api.groq.com and the
# Edge read-aloud endpoint) and tzdata, and nothing else.
FROM gcr.io/distroless/static:nonroot
COPY voicebridge /voicebridge
ENV LISTEN=:10300 HEALTH_LISTEN=:10301
EXPOSE 10300 10301
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 \
  CMD ["/voicebridge", "-healthcheck"]
USER nonroot
ENTRYPOINT ["/voicebridge"]
