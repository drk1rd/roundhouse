# syntax=docker/dockerfile:1
# Base images are pinned by digest; Dependabot keeps them current.

# The dashboard is plain static files, so it is built once on the build
# machine's platform.
FROM --platform=$BUILDPLATFORM node:24-alpine@sha256:0b019592717d952c939500c73f855a8441f7b6d0b9ad4b4cdcaf086c7de477c4 AS web
WORKDIR /web
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN npm ci --ignore-scripts
COPY web/ ./
RUN npm run build

# Go cross-compiles, so the build stage also runs on the build platform.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine@sha256:cf2fc05a29c7c40e7e14c6528ed5ca016d2b82daa1104c8004d9679589c7ed4d AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
COPY --from=web /web/dist ./web/dist
ARG VERSION=dev
ARG COMMIT=unknown
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags="-s -w -X github.com/drk1rd/roundhouse/internal/version.Version=${VERSION} -X github.com/drk1rd/roundhouse/internal/version.Commit=${COMMIT}" \
    -o /out/roundhouse ./cmd/roundhouse && \
    mkdir -p /out/data/spill

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
LABEL org.opencontainers.image.title="Roundhouse" \
      org.opencontainers.image.description="Self-hosted LLM gateway: routing, failover, keys, budgets and usage for every application" \
      org.opencontainers.image.source="https://github.com/drk1rd/roundhouse" \
      org.opencontainers.image.url="https://roundhouse.drk1rd.com" \
      org.opencontainers.image.documentation="https://github.com/drk1rd/roundhouse/tree/main/docs" \
      org.opencontainers.image.licenses="Apache-2.0"
COPY --from=build /out/roundhouse /usr/local/bin/roundhouse
# Spill files (usage records waiting for Postgres) live here; mount a volume.
COPY --from=build --chown=65532:65532 /out/data /var/lib/roundhouse
ENV ROUNDHOUSE_CONFIG=/etc/roundhouse/roundhouse.yaml \
    ROUNDHOUSE_DATA_DIR=/var/lib/roundhouse
USER nonroot:nonroot
EXPOSE 8080
HEALTHCHECK --interval=15s --timeout=5s --start-period=5s --retries=3 \
    CMD ["/usr/local/bin/roundhouse", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/roundhouse"]
CMD ["serve"]
