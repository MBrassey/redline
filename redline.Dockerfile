# Redline field assistant as a Project NOMAD service (nomad_redline).
#
# The image holds only the redline binary and the host libraries its bundled
# runtimes need. llama.cpp, kiwix-serve, models, ZIMs, maps and the PDF library
# all come from the vault bind-mounted at /vault, exactly as on the portable
# drive, so one vault serves both the drive and this container.
FROM golang:1.27.3-trixie AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY catalog/ catalog/
COPY cmd/ cmd/
COPY internal/ internal/
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/redline ./cmd/redline

FROM debian:trixie-slim
# libgomp1: llama.cpp CPU threads. libvulkan1 + mesa: AMD and Intel GPUs through
# Vulkan (pass /dev/dri). NVIDIA libraries are injected by the NVIDIA container
# toolkit. poppler-utils gives pdftotext for `redline index`.
RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl libgomp1 libvulkan1 mesa-vulkan-drivers pciutils poppler-utils \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/redline /usr/local/bin/redline
COPY playbooks/ /opt/redline/playbooks/
COPY install/redline-entrypoint.sh /usr/local/bin/redline-entrypoint.sh
ENV XDG_CACHE_HOME=/cache
VOLUME ["/vault", "/cache"]
EXPOSE 8088
HEALTHCHECK --interval=30s --timeout=5s --start-period=120s CMD curl -fs http://127.0.0.1:8088/api/status >/dev/null || exit 1
ENTRYPOINT ["sh", "/usr/local/bin/redline-entrypoint.sh"]
