# Build: make gateway-image (podman or Docker BuildKit)
ARG build_img=golang:1.27-bookworm
FROM --platform=$BUILDPLATFORM ${build_img} AS builder

ARG TARGETOS=linux
ARG TARGETARCH
ENV CGO_ENABLED=0 GOTOOLCHAIN=local

WORKDIR /app
COPY . .

# Prefer vendored dependencies when present, as in the reference repository.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    if [ -f vendor/modules.txt ]; then mod=vendor; else mod=mod; go mod tidy && go mod download; fi && \
    go test -mod=$mod ./... && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=$mod -trimpath \
        -ldflags="-s -w" -o /out/gateway ./cmd/gateway

# Retain the v0.3.0 runtime rather than adding reference-only debug tools.
FROM scratch
COPY --from=builder /out/gateway /gateway
USER 65532:65532
EXPOSE 1053/udp 1053/tcp 8080/tcp
ENTRYPOINT ["/gateway"]
