# syntax=docker/dockerfile:1
# Build:  docker build -t booking-kit-companion .
# Run:    docker run --rm -p 8090:8090 -v companion-data:/data \
#           -e BOOKING_URL=http://127.0.0.1:8080 -e BOOKING_API_KEY=bk_... \
#           booking-kit-companion

FROM golang:1.26-alpine AS build
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
# The `sqlite` tag compiles in the optional pure-Go SQLite state backend (STATE_BACKEND=sqlite).
RUN CGO_ENABLED=0 go build -tags sqlite -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/booking-kit-companion ./cmd/booking-kit-companion

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S app && adduser -S -G app -u 10001 app \
    && mkdir -p /data && chown app:app /data
COPY --from=build /out/booking-kit-companion /usr/local/bin/booking-kit-companion
USER app
ENV STATE_FILE=/data/companion-state.json
ENV LISTEN_ADDR=0.0.0.0:8090
VOLUME ["/data"]
EXPOSE 8090
HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8090/healthz >/dev/null 2>&1 || exit 1
ENTRYPOINT ["/usr/local/bin/booking-kit-companion"]
