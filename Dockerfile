# syntax=docker/dockerfile:1
# Base images are pinned by digest; Dependabot keeps them current.

FROM golang:1.27-alpine@sha256:cf2fc05a29c7c40e7e14c6528ed5ca016d2b82daa1104c8004d9679589c7ed4d AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY . .
ARG VERSION=dev
ARG COMMIT=unknown
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags="-s -w -X github.com/drk1rd/roundhouse/internal/version.Version=${VERSION} -X github.com/drk1rd/roundhouse/internal/version.Commit=${COMMIT}" \
    -o /out/roundhouse ./cmd/roundhouse && \
    mkdir -p /out/data/spill

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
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
