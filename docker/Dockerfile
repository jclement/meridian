# Local and edge builds compile from source. Tagged releases reuse GoReleaser's binary.
FROM --platform=$BUILDPLATFORM node:26-bookworm-slim AS web
WORKDIR /src/web/admin
COPY web/admin/package*.json ./
RUN npm ci
COPY web/admin/ ./
ENV RAYON_NUM_THREADS=2 UV_THREADPOOL_SIZE=2
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27.5 AS gateway-build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-p=2 GOMAXPROCS=2
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/server/static/admin /src/internal/server/static/admin
ARG TARGETOS TARGETARCH
ARG MERIDIAN_BUILD_VERSION=dev
ARG MERIDIAN_BUILD_COMMIT=unknown
ARG MERIDIAN_BUILD_DATE=unknown
RUN --mount=type=cache,id=meridian-go-build,target=/root/.cache/go-build,sharing=locked \
    GOOS=$TARGETOS GOARCH=$TARGETARCH scripts/build /out/meridian

FROM alpine:3.24 AS runtime
RUN apk add --no-cache ca-certificates tzdata
LABEL org.opencontainers.image.source="https://github.com/jclement/meridian" \
      org.opencontainers.image.title="Meridian" \
      org.opencontainers.image.licenses="MIT"
COPY LICENSE assets/LICENSES.md /usr/share/doc/meridian/
COPY assets/fonts/OFL.txt /usr/share/doc/meridian/fonts/
COPY assets/sprites/LICENSE.txt /usr/share/doc/meridian/sprites/
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/meridian"]
CMD ["serve"]

FROM runtime AS release
ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/meridian /usr/local/bin/meridian

FROM runtime AS local
COPY --from=gateway-build /out/meridian /usr/local/bin/meridian
