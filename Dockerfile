# syntax=docker/dockerfile:1.7
# One image, every role: the container's command picks it
# (serve | outbox:relay | fanout:work | queue:work | schedule:run | migrate).

FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/app . \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/chatcli ./cmd/chatcli \
 && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w" -o /out/loadtest ./cmd/loadtest \
 && mkdir -p /out/storage/app/private /out/storage/app/public /out/storage/framework/sessions /out/storage/logs

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=build /out/app /out/chatcli /out/loadtest /app/
COPY --from=build --chown=nonroot:nonroot /out/storage /app/storage
COPY public /app/public
ENV APP_ENV=production APP_DEBUG=false LOG_CHANNEL=stderr APP_BASE_PATH=/app
EXPOSE 8000 9100
USER nonroot
ENTRYPOINT ["/app/app"]
CMD ["serve", "--host=0.0.0.0", "--port=8000"]
