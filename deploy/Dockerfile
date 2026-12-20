# Copy-only image for the xiaomi-sound hub .
# Nothing is compiled or downloaded here: deploy/build.sh cross-compiles the hub on the
# Mac and fetches a pinned, checksummed static ffmpeg into deploy/build/, which is the
# build context.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --chown=65532:65532 data/ /data/
COPY hub /hub
COPY ffmpeg /usr/local/bin/ffmpeg
ENV FFMPEG=/usr/local/bin/ffmpeg \
    DATA_DIR=/data \
    HTTP_ADDR=:8790 \
    ESPHOME_ADDR=:6053 \
    GOGC=50 \
    GOMEMLIMIT=64MiB
VOLUME /data
EXPOSE 8790 6053
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/hub", "healthcheck"]
ENTRYPOINT ["/hub"]
