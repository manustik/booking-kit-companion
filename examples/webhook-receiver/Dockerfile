# syntax=docker/dockerfile:1
# Build context: repository root.
#   docker build -f examples/webhook-receiver/Dockerfile -t booking-kit-companion-receiver .

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY examples/webhook-receiver ./examples/webhook-receiver
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/webhook-receiver ./examples/webhook-receiver

FROM alpine:3.22
RUN apk add --no-cache ca-certificates \
    && addgroup -S app && adduser -S -G app -u 10001 app
COPY --from=build /out/webhook-receiver /usr/local/bin/webhook-receiver
USER app
ENV LISTEN_ADDR=0.0.0.0:9000
EXPOSE 9000
HEALTHCHECK --interval=15s --timeout=3s --start-period=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:9000/healthz >/dev/null 2>&1 || exit 1
ENTRYPOINT ["/usr/local/bin/webhook-receiver"]
