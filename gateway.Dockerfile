# Build: make gateway-image (podman or Docker BuildKit)
ARG build_img=golang:1.27.4-bookworm
FROM --platform=$BUILDPLATFORM ${build_img} AS builder

ARG TARGETOS=linux
ARG TARGETARCH
ENV CGO_ENABLED=0 GOTOOLCHAIN=local

WORKDIR /app
COPY . .

# Use the committed dependency lock; tests run separately in CI.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    go mod download && go mod verify && \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath \
        -ldflags="-s -w" -o /out/gateway ./cmd/gateway

# Minimal runtime image.
FROM scratch
COPY --from=builder /out/gateway /gateway
USER 65532:65532
EXPOSE 1053/udp 1053/tcp 8080/tcp
ENTRYPOINT ["/gateway"]
