# Build the React bundle and the static Go gateway in separate cached stages.
FROM node:26-bookworm-slim AS web
WORKDIR /src/web/admin
COPY web/admin/package*.json ./
RUN npm ci
COPY web/admin/ ./
ENV RAYON_NUM_THREADS=2 UV_THREADPOOL_SIZE=2
RUN npm run build

FROM golang:1.27.5 AS gateway-build
WORKDIR /src
ENV CGO_ENABLED=0 GOFLAGS=-p=2 GOMAXPROCS=2
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/internal/server/static/admin /src/internal/server/static/admin
ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_DATE=unknown
RUN --mount=type=cache,id=mapsrv-go-build,target=/root/.cache/go-build,sharing=locked scripts/build /out/mapsrv

FROM alpine:3.24
RUN apk add --no-cache ca-certificates tzdata
COPY --from=gateway-build /out/mapsrv /usr/local/bin/mapsrv
WORKDIR /data
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/mapsrv"]
CMD ["serve"]
