# syntax=docker/dockerfile:1
# Multi-arch build: the Go compiler runs natively on the build host and
# cross-compiles for each target, so no QEMU emulation is needed.
#   docker buildx build --platform linux/amd64,linux/arm64 -t netcheck:latest .
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS build
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/netcheck . \
 && mkdir -p /out/data

FROM scratch
LABEL org.opencontainers.image.title="netcheck" \
      org.opencontainers.image.description="Sound Credit TV network load, latency and jitter tester (server and agent in one image)"
COPY --from=build /out/netcheck /netcheck
COPY --from=build --chown=65534:65534 /out/data /data
USER 65534:65534
ENV NETCHECK_DATA=/data
EXPOSE 8080/tcp 9201/udp 9202/udp
VOLUME ["/data"]
ENTRYPOINT ["/netcheck"]
CMD ["server"]
