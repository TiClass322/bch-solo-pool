# --- Build Stage ---
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder

ARG TARGETOS=linux
ARG TARGETARCH=amd64

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags="-s -w" -o /out/bch-solo-pool ./cmd/pool
RUN mkdir -p /data && chown 65532:65532 /data

# --- Runtime Stage (distroless, non-root, <25 MB) ---
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/bch-solo-pool /bch-solo-pool
COPY --from=builder --chown=nonroot:nonroot /data /data

VOLUME ["/data"]

EXPOSE 3333 8080 9090

USER nonroot:nonroot

ENTRYPOINT ["/bch-solo-pool"]
